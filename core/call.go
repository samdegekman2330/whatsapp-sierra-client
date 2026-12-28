package main

// 1:1 audio/video calls via meowcaller, user-only from the GUI.
// Video is H.264 Annex-B access units both ways (meowcaller carries,
// GUI encodes/decodes with AVFoundation/VideoToolbox on Sierra).
// PCM bridge: GUI <-> core JSON-lines, base64 s16le mono 16 kHz,
// 60 ms frames (960 samples = 1920 bytes), matching meowcaller framing.
// No extra bridge/server: everything stays inside the local .app.

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/polymorfa/hypermeow/types"
	"github.com/purpshell/meowcaller"
)

// micSource is a non-blocking AudioSource fed by GUI audio_in commands.
// ReadFrame returns an empty frame (silence) when nothing is ready yet,
// which meowcaller's Player treats as "send silence, keep the relay".
type micSource struct {
	mu        sync.Mutex
	frames    [][]float32
	closed    bool
	pushed    int64 // GUI audio_in frames accepted
	readReal  int64 // frames handed to meowcaller
	readEmpty int64 // silence ticks (no GUI frame ready)
	peakMilli int64
}

func newMicSource() *micSource { return &micSource{} }

func (m *micSource) pushPCM(s16 []byte) {
	n := len(s16) / 2
	if n == 0 {
		return
	}
	frame := make([]float32, n)
	for i := 0; i < n; i++ {
		frame[i] = float32(int16(binary.LittleEndian.Uint16(s16[2*i:]))) / 32768.0
	}
	peak := 0.0
	for _, v := range frame {
		if v < 0 {
			v = -v
		}
		if float64(v) > peak {
			peak = float64(v)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.pushed++
	if pm := int64(peak * 1000); pm > m.peakMilli {
		m.peakMilli = pm
	}
	// Cap queue at ~1.2 s; drop oldest on overflow (live audio, not a file).
	if len(m.frames) >= 20 {
		m.frames = m.frames[1:]
	}
	m.frames = append(m.frames, frame)
}

func (m *micSource) ReadFrame() ([]float32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.frames) == 0 {
		m.readEmpty++
		return nil, nil // silence this tick
	}
	m.readReal++
	f := m.frames[0]
	m.frames = m.frames[1:]
	return f, nil
}

func (m *micSource) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.frames = nil
	return nil
}

func pcmToBase64(frame []float32) string {
	buf := make([]byte, len(frame)*2)
	for i, s := range frame {
		if s > 1 {
			s = 1
		} else if s < -1 {
			s = -1
		}
		binary.LittleEndian.PutUint16(buf[2*i:], uint16(int16(s*32767)))
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func callPhaseName(p meowcaller.CallPhase) string {
	switch p {
	case meowcaller.CallPhaseCalling:
		return "calling"
	case meowcaller.CallPhaseRinging:
		return "ringing"
	case meowcaller.CallPhaseConnecting:
		return "connecting"
	case meowcaller.CallPhaseActive:
		return "active"
	case meowcaller.CallPhaseEnded:
		return "ended"
	case meowcaller.CallPhaseWaitingRoom:
		return "waiting"
	default:
		return "idle"
	}
}

// callState lives on realCore (fields declared in main.go).
func (rc *realCore) emitCall(state string, jid types.JID, errText string) {
	name := ""
	if !jid.IsEmpty() {
		name = rc.displayName(jid, "")
		if jid.IsBot() {
			name = "Muse"
		}
	}
	rc.callMu.Lock()
	video := rc.callVideo
	rc.callMu.Unlock()
	emit(Event{Type: "call", State: state, JID: jid.String(), Text: name,
		Error: errText, Video: video})
}

var (
	audioOutFrames int64
	audioOutPeak   int64 // milli-units
	audioInFrames  int64 // GUI audio_in commands decoded
	audioInBad     int64
	audioInNoMic   int64
)

func (rc *realCore) flushAudioDiag(mic *micSource) {
	rc.setDiag("audioOutFramesTotal", atomic.LoadInt64(&audioOutFrames))
	rc.setDiag("audioOutPeakMilli", atomic.LoadInt64(&audioOutPeak))
	rc.setDiag("audioInFramesTotal", atomic.LoadInt64(&audioInFrames))
	rc.setDiag("audioInBadTotal", atomic.LoadInt64(&audioInBad))
	rc.setDiag("audioInNoMicTotal", atomic.LoadInt64(&audioInNoMic))
	if mic != nil {
		mic.mu.Lock()
		rc.setDiag("micPushedTotal", mic.pushed)
		rc.setDiag("micReadRealTotal", mic.readReal)
		rc.setDiag("micReadSilenceTotal", mic.readEmpty)
		rc.setDiag("micPeakMilli", mic.peakMilli)
		mic.mu.Unlock()
	}
}

func (rc *realCore) attachCallAudio(call *meowcaller.Call) *micSource {
	mic := newMicSource()
	call.Play(mic)
	call.Receive(meowcaller.SinkFunc(func(frame []float32) {
		n := atomic.AddInt64(&audioOutFrames, 1)
		for _, v := range frame {
			if v < 0 {
				v = -v
			}
			pm := int64(v * 1000)
			for {
				old := atomic.LoadInt64(&audioOutPeak)
				if pm <= old || atomic.CompareAndSwapInt64(&audioOutPeak, old, pm) {
					break
				}
			}
		}
		if n%100 == 0 {
			rc.flushAudioDiag(mic)
		}
		emit(Event{Type: "audio_out", PCM: pcmToBase64(frame)})
	}))
	return mic
}


var (
	videoOutFrames int64 // peer AUs forwarded to GUI
	videoOutBytes  int64
	videoInFrames  int64 // GUI AUs handed to meowcaller
	videoInBad     int64
	videoInDropped int64 // no active call / SendVideo error (gated etc.)
)

// attachCallVideo forwards peer H.264 Annex-B access units to the GUI
// (base64 JSON-lines, same local pipe as audio) and surfaces peer video
// state + keyframe requests. Safe to call once per call.
func (rc *realCore) attachCallVideo(call *meowcaller.Call, peer types.JID) {
	call.ReceiveVideo(meowcaller.VideoSinkFunc(func(au []byte) {
		n := atomic.AddInt64(&videoOutFrames, 1)
		atomic.AddInt64(&videoOutBytes, int64(len(au)))
		if n%100 == 0 {
			rc.setDiag("videoOutFramesTotal", n)
			rc.setDiag("videoOutBytesTotal", atomic.LoadInt64(&videoOutBytes))
		}
		emit(Event{Type: "video_out",
			AU: base64.StdEncoding.EncodeToString(au)})
	}))
	call.OnVideoState(func(vs meowcaller.VideoState) {
		rc.bumpDiag("peerVideoState", 1)
		switch {
		case vs.Upgrade:
			rc.emitCall("peer-video-upgrade", peer, "")
		case vs.Active:
			rc.callMu.Lock()
			rc.callVideo = true
			rc.callMu.Unlock()
			rc.emitCall("peer-video-on", peer, "")
		default:
			rc.emitCall("peer-video-off", peer, "")
		}
	})
	call.OnVideoKeyframeRequest(func() {
		rc.bumpDiag("videoKeyframeRequest", 1)
		rc.emitCall("keyframe-request", peer, "")
	})
}

func (rc *realCore) pushVideoAU(b64 string) {
	if strings.TrimSpace(b64) == "" {
		return
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(data) == 0 {
		atomic.AddInt64(&videoInBad, 1)
		return
	}
	rc.callMu.Lock()
	call, on := rc.activeCall, rc.callVideoOn
	rc.callMu.Unlock()
	if call == nil || !on {
		atomic.AddInt64(&videoInDropped, 1)
		return
	}
	if err := call.SendVideoWithDuration(data, 50*time.Millisecond); err != nil {
		// Gated until peer acks an upgrade, or media not up yet: drop
		// the frame (live video), count it, never block the GUI pipe.
		atomic.AddInt64(&videoInDropped, 1)
		return
	}
	n := atomic.AddInt64(&videoInFrames, 1)
	if n%100 == 0 {
		rc.setDiag("videoInFramesTotal", n)
		rc.setDiag("videoInDroppedTotal", atomic.LoadInt64(&videoInDropped))
	}
}

// setCallVideo is the user toggling his camera in the GUI. Enabling on an
// audio call requests the WhatsApp audio->video upgrade; enabling on a
// video call just unmutes the camera flow. Disabling mutes our camera
// only -- peer video and audio keep flowing.
func (rc *realCore) setCallVideo(on bool) {
	rc.callMu.Lock()
	call, peer, wasVideo := rc.activeCall, rc.callPeer, rc.callVideo
	rc.callMu.Unlock()
	if call == nil {
		return
	}
	var err error
	if on {
		if wasVideo || call.IsVideo() {
			err = call.SetVideoEnabled(true)
		} else {
			err = call.StartVideo()
		}
	} else {
		err = call.SetVideoEnabled(false)
	}
	if err != nil {
		rc.bumpDiag("callVideoToggleFailed", 1)
		rc.emitCall("video-error", peer, "camera schakelen mislukt: "+err.Error())
		return
	}
	rc.callMu.Lock()
	rc.callVideoOn = on
	if on {
		rc.callVideo = true
	}
	rc.callMu.Unlock()
	rc.bumpDiag("callVideoToggle", 1)
	st := "video-off"
	if on {
		st = "video-on"
	}
	rc.emitCall(st, peer, "")
}

func (rc *realCore) acceptCallVideo() {
	rc.callMu.Lock()
	call, peer := rc.activeCall, rc.callPeer
	rc.callMu.Unlock()
	if call == nil {
		return
	}
	if err := call.AcceptVideo(); err != nil {
		rc.emitCall("video-error", peer, "video accepteren mislukt: "+err.Error())
		return
	}
	rc.callMu.Lock()
	rc.callVideo = true
	rc.callMu.Unlock()
	rc.emitCall("peer-video-on", peer, "")
}

func (rc *realCore) wireCall(call *meowcaller.Call, peer types.JID, direction string) {
	call.OnStateChange(func(p meowcaller.CallPhase) {
		st := callPhaseName(p)
		if direction == "in" && st == "ringing" {
			st = "incoming"
		}
		rc.bumpDiag("callState_"+st, 1)
		rc.emitCall(st, peer, "")
		if p == meowcaller.CallPhaseEnded {
			rc.clearCall(call)
		}
	})
	call.OnReady(func() {
		rc.bumpDiag("callReady", 1)
		rc.emitCall("active", peer, "")
	})
	call.OnPeerAccept(func() {
		rc.bumpDiag("callPeerAccept", 1)
		rc.emitCall("connecting", peer, "")
	})
	call.OnEnd(func(reason string) {
		rc.bumpDiag("callEnded", 1)
		rc.emitCall("ended", peer, reason)
		rc.clearCall(call)
	})
	call.OnMuteState(func(muted bool) {
		st := "peer-unmuted"
		if muted {
			st = "peer-muted"
		}
		rc.emitCall(st, peer, "")
	})
}

func (rc *realCore) clearCall(call *meowcaller.Call) {
	rc.callMu.Lock()
	defer rc.callMu.Unlock()
	if rc.activeCall == call {
		rc.activeCall = nil
		if rc.callMic != nil {
			mic := rc.callMic
			rc.callMic = nil
			// flush after unlocking would deadlock diag? bumpDiag is
			// independent; do it inline before close.
			go rc.flushAudioDiag(mic)
			_ = mic.Close()
		}
		rc.callPeer = types.EmptyJID
		rc.callVideo = false
		rc.callVideoOn = false
	}
}

func (rc *realCore) setupCalls() {
	if rc.calls == nil {
		return
	}
	if err := rc.calls.HookError(); err != nil {
		rc.bumpDiag("callHookError", 1)
	}
	rc.calls.OnIncomingCall(func(call *meowcaller.Call) {
		peer := call.Peer()
		rc.callMu.Lock()
		if rc.activeCall != nil {
			rc.callMu.Unlock()
			_ = call.Reject() // busy: one call at a time
			rc.bumpDiag("callIncomingBusyRejected", 1)
			return
		}
		rc.activeCall = call
		rc.callPeer = peer
		rc.callVideo = call.IsVideo()
		rc.callVideoOn = call.IsVideo()
		rc.callMu.Unlock()
		rc.bumpDiag("callIncoming", 1)
		rc.attachCallVideo(call, peer)
		rc.wireCall(call, peer, "in")
		rc.emitCall("incoming", peer, "")
	})
}

// startCall is only reached from the user pressing the call button in the GUI.
func (rc *realCore) startCall(rawJID string, video bool) {
	jid, err := validateRecipient(rawJID)
	if err != nil {
		rc.emitCall("error", types.EmptyJID, err.Error())
		return
	}
	if jid.Server == types.GroupServer || jid.Server == types.NewsletterServer {
		rc.emitCall("error", jid, "groepsbellen wordt nog niet ondersteund in deze client")
		return
	}
	rc.callMu.Lock()
	busy := rc.activeCall != nil
	rc.callMu.Unlock()
	if busy {
		rc.emitCall("error", jid, "a call is already in progress")
		return
	}
	if rc.calls == nil {
		rc.emitCall("error", jid, "meowcaller niet geïnitialiseerd")
		return
	}
	rc.callMu.Lock()
	rc.callVideo = video
	rc.callVideoOn = video
	rc.callMu.Unlock()
	rc.emitCall("calling", jid, "")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		// Exact JID is passed through (@bot/@lid/@s.whatsapp.net preserved).
		// meowcaller resolves phone/bot targets to a LID internally; if
		// WhatsApp exposes no LID/devices for the target (possible for
		// @bot), that error is surfaced to the GUI verbatim.
		call, err := rc.calls.CallWithOptions(ctx, jid.String(),
			meowcaller.CallOptions{Video: video})
		if err != nil {
			rc.bumpDiag("callStartFailed", 1)
			rc.emitCall("error", jid, "bellen mislukt: "+err.Error())
			return
		}
		rc.callMu.Lock()
		rc.activeCall = call
		rc.callPeer = jid
		rc.callMic = rc.attachCallAudio(call)
		rc.callMu.Unlock()
		rc.attachCallVideo(call, jid)
		rc.bumpDiag("callStartedByUser", 1)
		rc.wireCall(call, jid, "out")
		rc.emitCall("calling", jid, "")
	}()
}

func (rc *realCore) answerCall() {
	rc.callMu.Lock()
	call, peer := rc.activeCall, rc.callPeer
	if call != nil && rc.callMic == nil {
		rc.callMic = rc.attachCallAudio(call)
	}
	if call != nil {
		defer rc.attachCallVideo(call, peer)
	}
	rc.callMu.Unlock()
	if call == nil {
		rc.emitCall("error", types.EmptyJID, "no incoming call")
		return
	}
	if err := call.Answer(); err != nil {
		rc.emitCall("error", peer, "opnemen mislukt: "+err.Error())
		return
	}
	rc.bumpDiag("callAnsweredByUser", 1)
	rc.emitCall("connecting", peer, "")
}

func (rc *realCore) rejectCall() {
	rc.callMu.Lock()
	call, peer := rc.activeCall, rc.callPeer
	rc.callMu.Unlock()
	if call == nil {
		return
	}
	_ = call.Reject()
	rc.bumpDiag("callRejectedByUser", 1)
	rc.emitCall("ended", peer, "geweigerd")
	rc.clearCall(call)
}

func (rc *realCore) hangupCall() {
	rc.callMu.Lock()
	call, peer := rc.activeCall, rc.callPeer
	rc.callMu.Unlock()
	if call == nil {
		return
	}
	_ = call.Hangup()
	rc.bumpDiag("callHangupByUser", 1)
	rc.emitCall("ended", peer, "")
	rc.clearCall(call)
}

func (rc *realCore) setCallMuted(muted bool) {
	rc.callMu.Lock()
	call, peer := rc.activeCall, rc.callPeer
	rc.callMu.Unlock()
	if call == nil {
		return
	}
	if err := call.SetMuted(muted); err != nil {
		// Local mute still applies in GUI (mic tap stops); report softly.
		rc.emitCall("error", peer, fmt.Sprintf("mute melden mislukt: %v", err))
		return
	}
	st := "unmuted"
	if muted {
		st = "muted"
	}
	rc.emitCall(st, peer, "")
}

func (rc *realCore) pushMicPCM(b64 string) {
	if strings.TrimSpace(b64) == "" {
		return
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		atomic.AddInt64(&audioInBad, 1)
		return
	}
	atomic.AddInt64(&audioInFrames, 1)
	rc.callMu.Lock()
	mic := rc.callMic
	rc.callMu.Unlock()
	if mic != nil {
		mic.pushPCM(data)
	} else {
		atomic.AddInt64(&audioInNoMic, 1)
	}
}

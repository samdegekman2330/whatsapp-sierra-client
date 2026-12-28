package main

import (
	"encoding/base64"
	"encoding/binary"
	"testing"

	"github.com/purpshell/meowcaller"
)

func TestMicSourceSilenceAndFrames(t *testing.T) {
	m := newMicSource()
	f, err := m.ReadFrame()
	if err != nil || f != nil {
		t.Fatalf("empty mic should be silence, got %v %v", f, err)
	}
	buf := make([]byte, 960*2)
	for i := 0; i < 960; i++ {
		binary.LittleEndian.PutUint16(buf[2*i:], uint16(int16(16384)))
	}
	m.pushPCM(buf)
	f, err = m.ReadFrame()
	if err != nil || len(f) != 960 || f[0] != 0.5 {
		t.Fatalf("frame mismatch len=%d first=%v err=%v", len(f), f[0], err)
	}
	// overflow cap
	for i := 0; i < 30; i++ {
		m.pushPCM(buf)
	}
	m.mu.Lock()
	n := len(m.frames)
	m.mu.Unlock()
	if n > 20 {
		t.Fatalf("queue not capped: %d", n)
	}
	_ = m.Close()
	m.pushPCM(buf)
	f, _ = m.ReadFrame()
	if f != nil && len(f) > 0 {
		// after close+push, no new frames accepted (queue was cleared)
		t.Fatalf("closed mic accepted PCM")
	}
}

func TestPCMBase64RoundTrip(t *testing.T) {
	frame := make([]float32, meowcaller.FrameSamples)
	frame[0] = 1
	frame[1] = -1
	frame[2] = 0.5
	s := pcmToBase64(frame)
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(data) != 1920 {
		t.Fatalf("b64 len=%d err=%v", len(data), err)
	}
	if got := int16(binary.LittleEndian.Uint16(data[0:])); got != 32767 {
		t.Fatalf("max sample %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(data[2:])); got != -32767 {
		t.Fatalf("min sample %d", got)
	}
}

func TestCallPhaseNames(t *testing.T) {
	if callPhaseName(meowcaller.CallPhaseActive) != "active" {
		t.Fatal("active phase name")
	}
	if callPhaseName(meowcaller.CallPhaseEnded) != "ended" {
		t.Fatal("ended phase name")
	}
}

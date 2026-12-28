// wacore: local WhatsApp core for the Sierra client. Runs as a helper inside
// the .app bundle (no external bridge, no server). GUI talks JSON-lines over
// stdin/stdout.
//
// Modes:
//
//	--mock  no account, no WhatsApp network (fallback / GUI demo)
//	--real  separate linked device, sqlstore session DB local on the Mac.
//	        Pairing QR is emitted only over the local GUI pipe, never logged.
//	        Sending happens only on an explicit "send" command from the GUI
//	        (i.e. the user pressing send); this process never sends on its own
//	        and never places calls.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/appstate"
	"github.com/polymorfa/hypermeow/proto/waCommon"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/proto/waSyncAction"
	"github.com/polymorfa/hypermeow/store"
	"github.com/polymorfa/hypermeow/store/sqlstore"
	"github.com/polymorfa/hypermeow/types"
	"github.com/polymorfa/hypermeow/types/events"
	waLog "github.com/polymorfa/hypermeow/util/log"
	"github.com/purpshell/meowcaller"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite" // pure-Go SQLite driver (no cgo on Sierra)
)

type Chat struct {
	JID           string `json:"jid"`
	Name          string `json:"name"`
	Preview       string `json:"preview"`
	Time          string `json:"time"`
	Unread        int    `json:"unread"`
	Bot           bool   `json:"bot,omitempty"`
	Muse          bool   `json:"muse,omitempty"` // exact Muse @bot chat only
	TS            int64  `json:"ts,omitempty"`
	Avatar        string `json:"avatar,omitempty"`
	Pinned        bool   `json:"pinned,omitempty"`
	PinOrder      int64  `json:"pinOrder,omitempty"`
	Archived      bool   `json:"archived,omitempty"`
	MutedUntil    int64  `json:"mutedUntil,omitempty"`
	UnreadSet     bool   `json:"-"`
	Known         bool   `json:"known,omitempty"` // real conversation, not a seeded contact/group
	LastMsgID     string `json:"lastMsgId,omitempty"`
	LastMsgFromMe bool   `json:"lastMsgFromMe,omitempty"`
}

type Msg struct {
	JID        string   `json:"jid"`
	Text       string   `json:"text"`
	Time       string   `json:"time"`
	Outgoing   bool     `json:"outgoing,omitempty"`
	Sender     string   `json:"sender,omitempty"`
	SenderName string   `json:"senderName,omitempty"`
	TS         int64    `json:"ts,omitempty"`
	ID         string   `json:"id,omitempty"`
	Seq        int64    `json:"seq,omitempty"`
	Media      string   `json:"media,omitempty"` // local cached image path
	MediaKind  string   `json:"mediaKind,omitempty"`
	MediaURL   string   `json:"mediaUrl,omitempty"` // rich-media source URL, cache-only so restart can requeue
	Reactions  []string `json:"reactions,omitempty"` // attached reaction emojis
	ReactTo    string   `json:"-"`                   // transient: target message ID for a reaction
	ReactEmoji string   `json:"-"`
}

type Event struct {
	Type       string `json:"type"`
	JID        string `json:"jid,omitempty"`
	State      string `json:"state,omitempty"`
	Text       string `json:"text,omitempty"`
	Error      string `json:"error,omitempty"`
	QR         string `json:"qr,omitempty"`
	Chats      []Chat `json:"chats,omitempty"`
	Messages   []Msg  `json:"messages,omitempty"`
	Outgoing   bool   `json:"outgoing,omitempty"`
	Sender     string `json:"sender,omitempty"`
	SenderName string `json:"senderName,omitempty"`
	TS         int64  `json:"ts,omitempty"`
	ID         string `json:"id,omitempty"`
	Media      string `json:"media,omitempty"`
	MediaKind  string `json:"mediaKind,omitempty"`
	PCM        string `json:"pcm,omitempty"` // base64 s16le 16kHz mono, call audio_out
	Video      bool   `json:"video,omitempty"`
	AU         string `json:"au,omitempty"` // base64 H.264 Annex-B access unit, video_out
}

type Command struct {
	Cmd   string `json:"cmd"`
	JID   string `json:"jid,omitempty"`
	Text  string `json:"text,omitempty"`
	Path  string `json:"path,omitempty"` // attachment file path (the user picked it)
	PCM    string `json:"pcm,omitempty"` // base64 s16le 16kHz mono, call audio_in
	Muted  bool   `json:"muted,omitempty"`
	Action string `json:"action,omitempty"` // chat_action: pin/archive/read/mute
	Value  bool   `json:"value,omitempty"`
	Video  bool   `json:"video,omitempty"` // call_start: video call
	AU     string `json:"au,omitempty"`    // video_in: base64 H.264 Annex-B
}

var (
	outMu sync.Mutex
	out   = json.NewEncoder(os.Stdout)
)

func emit(e Event) {
	outMu.Lock()
	defer outMu.Unlock()
	_ = out.Encode(e)
}

// validateRecipient is the anti-"Invalid recipient" guard (the S4 client bug):
// never construct a recipient from a phone number for bot chats, never strip
// or rewrite the server part. The exact JID from history sync / chat list is
// preserved, including @bot and @lid servers.
func validateRecipient(raw string) (types.JID, error) {
	jid, err := types.ParseJID(strings.TrimSpace(raw))
	if err != nil {
		return types.EmptyJID, fmt.Errorf("ongeldige JID %q: %w", raw, err)
	}
	switch jid.Server {
	case types.DefaultUserServer, types.BotServer, types.HiddenUserServer,
		types.GroupServer, types.NewsletterServer:
	default:
		return types.EmptyJID, fmt.Errorf("onbekende JID-server %q in %q", jid.Server, raw)
	}
	if jid.User == "" {
		return types.EmptyJID, fmt.Errorf("lege JID-user in %q", raw)
	}
	return jid.ToNonAD(), nil
}

func buildTextMessage(text string) *waE2E.Message {
	return &waE2E.Message{Conversation: proto.String(text)}
}

// Transient send failures deserve one retry with a fresh, longer
// context instead of surfacing "context deadline exceeded" right away.
func isRetryableSendErr(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, p := range []string{"context deadline exceeded", "deadline exceeded",
		"timeout", "timed out", "connection reset", "broken pipe",
		"not connected", "websocket", "eof"} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

func isMuseBotChat(jid types.JID) bool { return jid.IsBot() }

// isSMU8Name: SMU8 is the pushname WhatsApp exposes for the Muse bot
// account in some sync paths. It must never surface as a separate chat.
func isSMU8Name(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "SMU8")
}

// isMuseVariantJID reports whether a JID is a proven identity form of
// the Muse bot: the exact Muse @bot JID, or that same (16-digit, not a
// phone number) user id on phone/LID servers. A pushname like SMU8, a
// Bot flag, or any other @bot JID is NOT proof: other numbers and other
// bots are separate chats/senders and must never merge into Muse.
func (rc *realCore) isMuseVariantJID(jid types.JID) bool {
	jid = jid.ToNonAD()
	if jid == types.MuseJID {
		return true
	}
	return jid.User == types.MuseJID.User &&
		(jid.Server == types.DefaultUserServer || jid.Server == types.HiddenUserServer)
}

func (rc *realCore) canonGet(k string) string {
	rc.canonMu.RLock()
	defer rc.canonMu.RUnlock()
	return rc.canon[k]
}
func (rc *realCore) canonSet(k, v string) bool {
	rc.canonMu.Lock()
	defer rc.canonMu.Unlock()
	if rc.canon == nil {
		rc.canon = map[string]string{}
	}
	changed := rc.canon[k] != v
	rc.canon[k] = v
	return changed
}
func (rc *realCore) canonSnapshot() map[string]string {
	rc.canonMu.RLock()
	defer rc.canonMu.RUnlock()
	out := make(map[string]string, len(rc.canon))
	for k, v := range rc.canon {
		out[k] = v
	}
	return out
}

// learnMuseVariant maps a proven Muse variant (same user id on
// phone/LID) to the Muse @bot chat. Anything else is rejected: a
// SMU8 pushname alone once poisoned another number into Muse.
func (rc *realCore) learnMuseVariant(jid types.JID) {
	jid = jid.ToNonAD()
	if jid.IsEmpty() || jid == types.MuseJID {
		return
	}
	if !rc.isMuseVariantJID(jid) {
		rc.bumpDiag("museVariantRejected", 1)
		return
	}
	changed := rc.canonSet(jid.String(), types.MuseJID.String())
	rc.mu.Lock()
	if rc.names == nil {
		rc.names = map[string]string{}
	}
	rc.names[jid.String()] = "Muse"
	rc.names[types.MuseJID.String()] = "Muse"
	rc.mu.Unlock()
	if changed {
		rc.bumpDiag("museVariantLearned", 1)
		rc.mergeDuplicateChats()
		rc.scheduleSave()
		rc.emitChatsSoon()
	}
}

// extractText pulls display text out of a message; media becomes a label.
func reactionInfo(m *waE2E.Message) (emoji, targetID string) {
	m = unwrapMessage(m)
	if m == nil {
		return "", ""
	}
	if r := m.GetReactionMessage(); r != nil {
		return r.GetText(), r.GetKey().GetID()
	}
	return "", ""
}

func extractText(m *waE2E.Message) string {
	if m == nil {
		return ""
	}
	if t := m.GetConversation(); t != "" {
		return t
	}
	if t := m.GetExtendedTextMessage().GetText(); t != "" {
		return t
	}
	if img := m.GetImageMessage(); img != nil {
		if c := img.GetCaption(); c != "" {
			return "📷 " + c
		}
		return "📷 Foto"
	}
	if v := m.GetVideoMessage(); v != nil {
		if c := v.GetCaption(); c != "" {
			return "🎥 " + c
		}
		return "🎥 Video"
	}
	if a := m.GetAudioMessage(); a != nil {
		if a.GetPTT() {
			return "🎤 Voice message"
		}
		return "🎵 Audio"
	}
	if d := m.GetDocumentMessage(); d != nil {
		if n := d.GetFileName(); n != "" {
			return "📄 " + n
		}
		return "📄 Document"
	}
	if m.GetStickerMessage() != nil {
		return "Sticker"
	}
	if loc := m.GetLocationMessage(); loc != nil {
		return "📍 Locatie"
	}
	if r := m.GetReactionMessage(); r != nil {
		return "Reactie: " + r.GetText()
	}
	if b := m.GetButtonsResponseMessage(); b != nil {
		return b.GetSelectedDisplayText()
	}
	if l := m.GetListResponseMessage(); l != nil {
		return l.GetTitle()
	}

	if r := m.GetRichResponseMessage(); r != nil {
		var parts []string
		for _, sub := range r.GetSubmessages() {
			if t := strings.TrimSpace(sub.GetMessageText()); t != "" {
				parts = append(parts, t)
			}
			if cm := sub.GetCodeMetadata(); cm != nil {
				for _, b := range cm.GetCodeBlocks() {
					if t := strings.TrimSpace(b.GetCodeContent()); t != "" {
						parts = append(parts, t)
					}
				}
			}
			if tm := sub.GetTableMetadata(); tm != nil {
				if t := strings.TrimSpace(tm.GetTitle()); t != "" {
					parts = append(parts, t)
				}
				for _, row := range tm.GetRows() {
					if t := strings.TrimSpace(strings.Join(row.GetItems(), " | ")); t != "" {
						parts = append(parts, t)
					}
				}
			}
			if lm := sub.GetLatexMetadata(); lm != nil {
				if t := strings.TrimSpace(lm.GetText()); t != "" {
					parts = append(parts, t)
				}
			}
			if im := sub.GetImageMetadata(); im != nil {
				t := strings.TrimSpace(im.GetImageText())
				if isMediaFallbackText(t) {
					t = ""
				}
				if t != "" {
					parts = append([]string{"📷 " + t}, parts...)
				} else if len(parts) == 0 || !strings.HasPrefix(parts[0], "📷") {
					parts = append([]string{"📷 Foto"}, parts...)
				}
			}
			if gm := sub.GetGridImageMetadata(); gm != nil {
				if len(parts) == 0 || !strings.HasPrefix(parts[0], "📷") {
					parts = append([]string{"📷 Foto"}, parts...)
				}
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
		if u := r.GetUnifiedResponse(); u != nil {
			if t := extractUnifiedText(u.GetData()); t != "" {
				return t
			}
		}
		return ""
	}
	if pm := m.GetProtocolMessage(); pm != nil {
		if t := extractText(pm.GetEditedMessage()); t != "" {
			return t
		}
	}
	// Wrapped messages (ephemeral / view-once / device-sent / bot-invoke).
	for _, inner := range []*waE2E.Message{
		m.GetEphemeralMessage().GetMessage(),
		m.GetViewOnceMessage().GetMessage(),
		m.GetViewOnceMessageV2().GetMessage(),
		m.GetDeviceSentMessage().GetMessage(),
		m.GetBotInvokeMessage().GetMessage(),
		m.GetEditedMessage().GetMessage(),
	} {
		if t := extractText(inner); t != "" {
			return t
		}
	}
	return ""
}

// unwrapMessage strips ephemeral/view-once/device-sent/bot-invoke/
// edited/protocol wrappers so media lookup sees the inner message.
func unwrapMessage(m *waE2E.Message) *waE2E.Message {
	for m != nil {
		switch {
		case m.GetImageMessage() != nil || m.GetVideoMessage() != nil ||
			m.GetStickerMessage() != nil:
			return m
		case m.GetEphemeralMessage().GetMessage() != nil:
			m = m.GetEphemeralMessage().GetMessage()
		case m.GetViewOnceMessage().GetMessage() != nil:
			m = m.GetViewOnceMessage().GetMessage()
		case m.GetViewOnceMessageV2().GetMessage() != nil:
			m = m.GetViewOnceMessageV2().GetMessage()
		case m.GetDeviceSentMessage().GetMessage() != nil:
			m = m.GetDeviceSentMessage().GetMessage()
		case m.GetBotInvokeMessage().GetMessage() != nil:
			m = m.GetBotInvokeMessage().GetMessage()
		case m.GetEditedMessage().GetMessage() != nil:
			m = m.GetEditedMessage().GetMessage()
		case m.GetProtocolMessage().GetEditedMessage() != nil:
			m = m.GetProtocolMessage().GetEditedMessage()
		default:
			return m
		}
	}
	return m
}

func imageMessageOf(m *waE2E.Message) *waE2E.ImageMessage {
	u := unwrapMessage(m)
	if u == nil {
		return nil
	}
	return u.GetImageMessage()
}

// isMediaFallbackText: English placeholder Muse rich media carries in
// imageText ("Photo/Media can be viewed…"); never show it, render the
// thumbnail instead.
func isMediaFallbackText(t string) bool {
	lt := strings.ToLower(strings.TrimSpace(t))
	return strings.Contains(lt, "can be viewed") ||
		strings.Contains(lt, "photo/media") ||
		strings.Contains(lt, "media can be") ||
		strings.HasPrefix(lt, "photo:") ||
		strings.HasPrefix(lt, "media:") ||
		strings.HasPrefix(lt, "foto:") ||
		lt == "photo" || lt == "media"
}

func stripMediaFallback(text string) string {
	lt := strings.ToLower(text)
	if !strings.Contains(lt, "can be viewed") &&
		!strings.Contains(lt, "photo/media") &&
		!strings.Contains(lt, "\nphoto:") && !strings.HasPrefix(lt, "photo:") &&
		!strings.Contains(lt, "\nmedia:") && !strings.HasPrefix(lt, "media:") {
		return text
	}
	var keep []string
	for _, line := range strings.Split(text, "\n") {
		clean := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "📷"))
		if isMediaFallbackText(clean) || clean == "" {
			continue
		}
		keep = append(keep, line)
	}
	if len(keep) == 0 {
		return "📷 Foto"
	}
	if !strings.HasPrefix(keep[0], "📷") {
		keep[0] = "📷 " + keep[0]
	}
	return strings.Join(keep, "\n")
}

// richImageURLs extracts downloadable image URLs from Muse rich-response
// metadata: inline/grid imageMetadata, dynamicMetadata, content-item
// thumbnails, and unified-response JSON (image/preview/thumbnail URL
// fields). Preview URLs first. Muse media often arrives ONLY as unified
// JSON + fallback text ("Photo: ... / Media can be viewed..."), with no
// imageMetadata submessage at all.
func richImageURLs(m *waE2E.Message) []string {
	u := unwrapMessage(m)
	if u == nil {
		return nil
	}
	r := u.GetRichResponseMessage()
	if r == nil {
		// Secret-decrypted / wrapped rich may nest one level deeper.
		for _, inner := range []*waE2E.Message{
			u.GetProtocolMessage().GetEditedMessage(),
		} {
			if urls := richImageURLs(inner); len(urls) > 0 {
				return urls
			}
		}
		return nil
	}
	var out []string
	add := func(url string) {
		url = strings.TrimSpace(url)
		if !strings.HasPrefix(url, "https://") {
			return
		}
		for _, e := range out {
			if e == url {
				return
			}
		}
		out = append(out, url)
	}
	addImageURL := func(url interface {
		GetImagePreviewURL() string
		GetImageHighResURL() string
		GetSourceURL() string
	}) {
		if url == nil {
			return
		}
		add(url.GetImagePreviewURL())
		add(url.GetImageHighResURL())
		add(url.GetSourceURL())
	}
	for _, sub := range r.GetSubmessages() {
		if im := sub.GetImageMetadata(); im != nil {
			addImageURL(im.GetImageURL())
		}
		if gm := sub.GetGridImageMetadata(); gm != nil {
			addImageURL(gm.GetGridImageURL())
			for _, url := range gm.GetImageURLs() {
				addImageURL(url)
			}
		}
		if dm := sub.GetDynamicMetadata(); dm != nil {
			add(dm.GetURL())
		}
		if cm := sub.GetContentItemsMetadata(); cm != nil {
			for _, item := range cm.GetItemsMetadata() {
				if reel := item.GetReelItem(); reel != nil {
					add(reel.GetThumbnailURL())
					add(reel.GetProfileIconURL())
				}
			}
		}
	}
	if ur := r.GetUnifiedResponse(); ur != nil {
		for _, url := range unifiedImageURLs(ur.GetData()) {
			add(url)
		}
	}
	return out
}

func richImageURL(m *waE2E.Message) string {
	if urls := richImageURLs(m); len(urls) > 0 {
		return urls[0]
	}
	return ""
}

// unifiedImageURLs walks unified-response JSON for https image URLs.
// Keys hinting preview/thumbnail rank first; plain url/link keys only
// count when the value itself looks like an image/CDN URL.
func unifiedImageURLs(data []byte) []string {
	if len(data) == 0 || !utf8.Valid(data) {
		return nil
	}
	var v any
	if json.Unmarshal(data, &v) != nil {
		return nil
	}
	type cand struct {
		url  string
		rank int
	}
	var cands []cand
	seen := map[string]bool{}
	var walk func(x any, key string)
	walk = func(x any, key string) {
		switch t := x.(type) {
		case map[string]any:
			for k, val := range t {
				walk(val, strings.ToLower(k))
			}
		case []any:
			for _, val := range t {
				walk(val, key)
			}
		case string:
			s := strings.TrimSpace(t)
			if !strings.HasPrefix(s, "https://") || seen[s] {
				return
			}
			ls := strings.ToLower(s)
			looksImage := strings.Contains(ls, ".jpg") || strings.Contains(ls, ".jpeg") ||
				strings.Contains(ls, ".png") || strings.Contains(ls, ".webp") ||
				strings.Contains(ls, ".gif") || strings.Contains(ls, "fbcdn") ||
				strings.Contains(ls, "cdninstagram") || strings.Contains(ls, "/media") ||
				strings.Contains(ls, "image")
			rank := -1
			switch {
			case strings.Contains(key, "preview") || strings.Contains(key, "thumbnail") || strings.Contains(key, "thumb"):
				rank = 0
			case strings.Contains(key, "image") || strings.Contains(key, "photo") || strings.Contains(key, "media"):
				rank = 1
			case (strings.Contains(key, "url") || strings.Contains(key, "src") || strings.Contains(key, "link")) && looksImage:
				rank = 2
			case looksImage && (strings.Contains(ls, ".jpg") || strings.Contains(ls, ".png") || strings.Contains(ls, ".webp")):
				rank = 3
			}
			if rank >= 0 {
				seen[s] = true
				cands = append(cands, cand{s, rank})
			}
		}
	}
	walk(v, "")
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].rank < cands[j].rank })
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.url)
	}
	return out
}

// extractUnifiedText handles AI unified-response payloads that are JSON or
// plain UTF-8. Opaque/binary payloads are not guessed at.
func extractUnifiedText(data []byte) string {
	if len(data) == 0 || !utf8.Valid(data) {
		return ""
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return ""
	}
	var v any
	if json.Unmarshal(data, &v) == nil {
		var parts []string
		var walk func(any, string)
		walk = func(x any, key string) {
			switch t := x.(type) {
			case map[string]any:
				for k, val := range t {
					walk(val, strings.ToLower(k))
				}
			case []any:
				for _, val := range t {
					walk(val, key)
				}
			case string:
				if key == "text" || key == "message" || key == "content" || key == "body" || key == "markdown" {
					if s := strings.TrimSpace(t); s != "" {
						parts = append(parts, s)
					}
				}
			}
		}
		walk(v, "")
		return strings.Join(parts, "\n")
	}
	// Plain text only if it contains no control bytes.
	for _, r := range trimmed {
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' {
			return ""
		}
	}
	return trimmed
}

// extractBotStatus pulls Muse's live activity text ("Startt subagent"
// style) out of BotMetadata progress-indicator fields, if WhatsApp
// exposes them to this linked device. Returns "" when absent; callers
// count seen/empty in diag (types/counts only, never the text).
func extractBotStatus(m *waE2E.Message) string {
	if m == nil {
		return ""
	}
	if pi := m.GetMessageContextInfo().GetBotMetadata().GetProgressIndicatorMetadata(); pi != nil {
		// Prefer the currently executing planning step's title.
		for _, step := range pi.GetStepsMetadata() {
			if step.GetStatus() == 2 { // EXECUTING
				if t := strings.TrimSpace(step.GetStatusTitle()); t != "" {
					return t
				}
			}
		}
		for _, step := range pi.GetStepsMetadata() {
			if t := strings.TrimSpace(step.GetStatusTitle()); t != "" {
				return t
			}
		}
		if t := strings.TrimSpace(pi.GetProgressDescription()); t != "" {
			return t
		}
	}
	for _, inner := range []*waE2E.Message{
		m.GetEphemeralMessage().GetMessage(),
		m.GetViewOnceMessage().GetMessage(),
		m.GetViewOnceMessageV2().GetMessage(),
		m.GetDeviceSentMessage().GetMessage(),
		m.GetBotInvokeMessage().GetMessage(),
		m.GetEditedMessage().GetMessage(),
		m.GetProtocolMessage().GetEditedMessage(),
	} {
		if t := extractBotStatus(inner); t != "" {
			return t
		}
	}
	return ""
}

func messageKind(m *waE2E.Message) string {
	if m == nil {
		return "nil"
	}
	switch {
	case m.GetRichResponseMessage() != nil:
		return "rich-response"
	case m.GetSecretEncryptedMessage() != nil:
		return "secret-encrypted"
	case m.GetProtocolMessage() != nil:
		return "protocol"
	case m.GetEditedMessage() != nil:
		return "edited"
	case m.GetConversation() != "" || m.GetExtendedTextMessage() != nil:
		return "text"
	case m.GetImageMessage() != nil:
		return "image"
	case m.GetReactionMessage() != nil:
		return "reaction"
	default:
		return "other"
	}
}

func fmtTime(ts int64) string {
	if ts <= 0 {
		return ""
	}
	t := time.Unix(ts, 0)
	now := time.Now()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	if t.Year() == now.Year() {
		return t.Format("02-01")
	}
	return t.Format("02-01-2006")
}

// ---------------- mock mode (fallback, unchanged behaviour) ----------------

func runMock() {
	emit(Event{Type: "ready", State: "mock"})
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var cmd Command
		if err := json.Unmarshal(sc.Bytes(), &cmd); err != nil {
			emit(Event{Type: "error", Error: "bad json"})
			continue
		}
		switch cmd.Cmd {
		case "validate_jid":
			jid, err := validateRecipient(cmd.JID)
			if err != nil {
				emit(Event{Type: "error", Error: err.Error()})
			} else {
				emit(Event{Type: "jid_ok", JID: jid.String(),
					State: fmt.Sprintf("bot=%v", isMuseBotChat(jid))})
			}
		case "mock_send", "send":
			jid := cmd.JID
			if jid == "" {
				jid = "867051314767696@bot" // placeholder shape only, mock
			}
			emit(Event{Type: "presence", JID: jid, State: "composing"})
			go func() {
				time.Sleep(3 * time.Second)
				emit(Event{Type: "presence", JID: jid, State: "paused"})
				emit(Event{Type: "message", JID: jid,
					Text: "Mock-antwoord van Muse (lokaal prototype, niks verzonden)."})
			}()
		case "mock_call", "call_start":
			jid := cmd.JID
			if jid == "" {
				jid = "867051314767696@bot"
			}
			emit(Event{Type: "call", State: "calling", JID: jid, Text: "Mock", Video: cmd.Video})
			go func() {
				time.Sleep(2 * time.Second)
				emit(Event{Type: "call", State: "active", JID: jid, Text: "Mock"})
			}()
		case "call_hangup", "call_reject":
			emit(Event{Type: "call", State: "ended", JID: cmd.JID})
		case "call_answer":
			emit(Event{Type: "call", State: "active", JID: cmd.JID})
		case "call_mute":
			st := "unmuted"
			if cmd.Muted {
				st = "muted"
			}
			emit(Event{Type: "call", State: st, JID: cmd.JID})
		case "send_attachment":
			name := cmd.Path
			if i := len(name) - 1; i >= 0 {
				for i >= 0 && name[i] != '/' {
					i--
				}
				name = name[i+1:]
			}
			emit(Event{Type: "attachment", State: "uploading", JID: cmd.JID, Text: name})
			go func() {
				time.Sleep(800 * time.Millisecond)
				emit(Event{Type: "attachment", State: "sent", JID: cmd.JID, Text: name})
			}()
		case "refresh":
			emit(Event{Type: "refresh", State: "refreshing", Text: "refreshing…"})
			go func() {
				time.Sleep(600 * time.Millisecond)
				emit(Event{Type: "refresh", State: "done",
					Text: "bijgewerkt " + time.Now().Format("15:04:05")})
			}()
		case "chat_action":
			emit(Event{Type: "chat_action", JID: cmd.JID, State: "done",
				Text: cmd.Action})
		case "call_video_toggle":
			st := "video-off"
			if cmd.Value {
				st = "video-on"
			}
			emit(Event{Type: "call", State: st, JID: cmd.JID, Video: cmd.Value})
		case "call_video_accept":
			emit(Event{Type: "call", State: "peer-video-on", JID: cmd.JID, Video: true})
		case "video_in":
			// mock: discard encoded camera frames
		case "audio_in":
			// mock: discard mic PCM
		default:
			emit(Event{Type: "error", Error: "unknown cmd " + cmd.Cmd})
		}
	}
}

// ---------------- real mode ----------------

type realCore struct {
	cli            *whatsmeow.Client
	container      *sqlstore.Container
	canon          map[string]string // lid/bot-variant JID -> canonical JID
	canonMu        sync.RWMutex      // guards canon only; canonJID must never take mu (self-deadlock in app-state handlers)
	selectedJID    string
	dbPath         string
	calls          *meowcaller.Client // constructed before connect; calls not placed here
	mu             sync.Mutex
	chats          map[string]*Chat
	order          []string
	messages       map[string][]Msg
	names          map[string]string
	seq            int64
	seen           map[string]bool
	emitTimer      *time.Timer
	cachePath      string
	diagPath       string
	saveTimer      *time.Timer
	diag           map[string]int64
	diagKinds      map[string]int64
	diagMu         sync.Mutex // serializes diag.json writes
	cacheMu        sync.Mutex // serializes cache.json writes
	peerOnline     bool
	peerLastSeen   int64
	peerAbout      string
	peerTyping     bool
	typingSource   string // "chatstate" (real composing) or "activity" (bot streaming events)
	typingTimer    *time.Timer
	presenceOnce   sync.Once
	avatarDir      string
	mediaDir       string
	mediaSem       chan struct{}
	mediaSeen      map[string]bool
	historyReqAt   map[string]int64
	avatarOnce     sync.Once
	refreshing     bool
	refreshCancel  bool
	lastRefreshAt  int64
	avatarFetching bool
	lastAvatarAt   int64
	// 1:1 audio call state (user-only via GUI commands, see call.go)
	callMu     sync.Mutex
	activeCall   *meowcaller.Call
	callMic      *micSource
	callPeer     types.JID
	callVideo    bool // call negotiated with video (out or in)
	callVideoOn  bool // the user's camera currently enabled
}

func (rc *realCore) upsertChat(c Chat) {
	if jid, err := types.ParseJID(c.JID); err == nil {
		if isSMU8Name(c.Name) {
			rc.learnMuseVariant(jid)
		}
		c.JID = rc.canonJID(jid).String()
	}
	c.Muse = c.JID == types.MuseJID.String()
	if c.Muse {
		c.Bot = true
		c.Name = "Muse"
	} else if strings.HasSuffix(c.JID, "@"+types.BotServer) {
		c.Bot = true // another bot: separate chat, own name
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if c.TS > 0 || c.Preview != "" || c.LastMsgID != "" || c.UnreadSet {
		c.Known = true
	}
	if old, ok := rc.chats[c.JID]; ok {
		if c.Known {
			old.Known = true
		}
		if c.Name != "" && !isSMU8Name(c.Name) &&
			(!isNumberName(c.Name) || isNumberName(old.Name) || isSMU8Name(old.Name)) {
			old.Name = c.Name
		}
		if old.Muse {
			old.Name = "Muse"
			old.Bot = true
		}
		// TS is last real activity and only moves forward: an older
		// history batch or a seed must never demote a chat or replace
		// its preview with an older message.
		if c.TS > old.TS {
			old.TS = c.TS
			old.Time = fmtTime(c.TS)
			if c.Preview != "" {
				old.Preview = c.Preview
			}
			if c.LastMsgID != "" {
				old.LastMsgID = c.LastMsgID
				old.LastMsgFromMe = c.LastMsgFromMe
			}
		} else if c.TS == old.TS && c.TS > 0 {
			if c.Preview != "" && old.Preview == "" {
				old.Preview = c.Preview
			}
			if c.LastMsgID != "" && old.LastMsgID == "" {
				old.LastMsgID = c.LastMsgID
				old.LastMsgFromMe = c.LastMsgFromMe
			}
		}
		if c.UnreadSet {
			old.Unread = c.Unread
		}
		old.Bot = c.Bot
		old.Muse = c.Muse
		if c.Avatar != "" {
			old.Avatar = c.Avatar
		}
		return
	}
	cp := c
	if cp.TS > 0 {
		cp.Time = fmtTime(cp.TS)
	} else {
		cp.Time = ""
	}
	rc.chats[c.JID] = &cp
	rc.order = append(rc.order, c.JID)
}

// sortChats is the WhatsApp order: pinned first (pin order, then
// activity), then unarchived by last real activity desc, archived last.
// Chats without known activity (TS=0, seeded contacts/groups) sink to
// the bottom alphabetically instead of faking a timestamp.
func sortChats(list []Chat) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Archived != b.Archived {
			return !a.Archived
		}
		if a.Pinned != b.Pinned {
			return a.Pinned
		}
		if a.Pinned && b.Pinned && a.PinOrder != b.PinOrder &&
			a.PinOrder > 0 && b.PinOrder > 0 {
			return a.PinOrder < b.PinOrder
		}
		if a.TS != b.TS {
			return a.TS > b.TS
		}
		if a.Known != b.Known {
			return a.Known
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
}

func (rc *realCore) emitChats() {
	rc.mu.Lock()
	list := make([]Chat, 0, len(rc.chats))
	for _, c := range rc.chats {
		if strings.HasSuffix(c.JID, "@"+types.NewsletterServer) {
			continue // channels live in their own tab on the phone
		}
		// Hide unresolved LID artifacts (raw long number, no
		// messages/activity): they are not real sidebar chats.
		if strings.HasSuffix(c.JID, "@"+types.HiddenUserServer) &&
			isNumberName(c.Name) && c.TS == 0 &&
			len(rc.messages[c.JID]) == 0 {
			continue
		}
		cp := *c
		if strings.HasSuffix(cp.JID, "@"+types.HiddenUserServer) &&
			isNumberName(cp.Name) {
			cp.Name = "Onbekend contact"
		}
		cp.Muse = cp.JID == types.MuseJID.String()
		if cp.Muse {
			cp.Bot = true
			cp.Name = "Muse"
		} else if strings.HasSuffix(cp.JID, "@"+types.BotServer) {
			cp.Bot = true
		}
		// Never emit two Muse rows, whatever variant slipped in.
		dup := false
		for i := range list {
			if list[i].JID == cp.JID {
				if cp.TS > list[i].TS {
					list[i] = cp
				}
				dup = true
				break
			}
		}
		if !dup {
			list = append(list, cp)
		}
	}
	rc.mu.Unlock()
	sortChats(list)
	if len(list) > 150 {
		list = list[:150]
	}
	emit(Event{Type: "chats", Chats: list})
}

// emitChatsSoon coalesces chat-list floods (history sync / live events)
// into at most one GUI rebuild per 300ms.
func (rc *realCore) emitChatsSoon() {
	rc.mu.Lock()
	if rc.emitTimer != nil {
		rc.mu.Unlock()
		return
	}
	rc.emitTimer = time.AfterFunc(300*time.Millisecond, func() {
		rc.mu.Lock()
		rc.emitTimer = nil
		rc.mu.Unlock()
		rc.emitChats()
	})
	rc.mu.Unlock()
}

func sortMsgs(msgs []Msg) {
	sort.SliceStable(msgs, func(i, j int) bool {
		if msgs[i].TS != msgs[j].TS {
			return msgs[i].TS < msgs[j].TS
		}
		return msgs[i].Seq < msgs[j].Seq
	})
}

func normalizeMsgText(t string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(t))), " ")
}
func isPlaceholderText(t string) bool {
	n := normalizeMsgText(t)
	return n == "muse-antwoord" || n == "message could not be decrypted"
}
func textsDuplicate(a, b string, bot bool) bool {
	na, nb := normalizeMsgText(a), normalizeMsgText(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	if isPlaceholderText(a) || isPlaceholderText(b) {
		return true
	}
	// Streaming/truncated variants: one is a prefix of the other.
	// Threshold is low (short first chunks like "Slim idee, alleen")
	// but the full variant must be substantially longer, so distinct
	// short follow-ups ("ja" -> "ja hoor, morgen") do not merge.
	short, long := na, nb
	if len(short) > len(long) {
		short, long = long, short
	}
	short = strings.TrimRight(short, " .,;:!?…")
	// Muse streaming can start with a very short chunk ("Ik zie");
	// only for the bot chat do we merge those, never for human chats.
	minShort := 10
	if bot {
		minShort = 5
	}
	return len(short) >= minShort && (len(long) >= len(short)+16 || len(short) >= 24) &&
		strings.HasPrefix(long, short)
}
func dedupeMsgList(list []Msg, bot bool) []Msg {
	sortMsgs(list)
	out := list[:0]
	for _, m := range list {
		if isPlaceholderText(m.Text) {
			// Drop placeholder if any real message nearby; otherwise drop too
			// (unknown Muse messages should not render as fake bubbles).
			continue
		}
		merged := false
		for i := range out {
			if out[i].Outgoing == m.Outgoing && out[i].Sender == m.Sender && abs64(out[i].TS-m.TS) <= 180 && textsDuplicate(out[i].Text, m.Text, bot && !m.Outgoing) {
				if len(m.Text) > len(out[i].Text) {
					seq := out[i].Seq
					media, kind := out[i].Media, out[i].MediaKind
					out[i] = m
					out[i].Seq = seq
					if out[i].Media == "" {
						out[i].Media, out[i].MediaKind = media, kind
					}
				} else if out[i].Media == "" && m.Media != "" {
					out[i].Media, out[i].MediaKind = m.Media, m.MediaKind
				}
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, m)
		}
	}
	sortMsgs(out)
	return out
}
func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// addMessage returns "added", "updated" (streaming/edit of same ID), or "duplicate".
func (rc *realCore) addMessage(m Msg) string {
	if jid, err := types.ParseJID(m.JID); err == nil {
		if isSMU8Name(m.SenderName) {
			rc.learnMuseVariant(jid)
		}
		m.JID = rc.canonJID(jid).String()
	}
	if isSMU8Name(m.SenderName) && m.JID == types.MuseJID.String() {
		m.SenderName = "Muse"
	}
	if m.ReactEmoji != "" || strings.HasPrefix(m.Text, "Reactie: ") {
		emoji := m.ReactEmoji
		if emoji == "" {
			emoji = strings.TrimSpace(strings.TrimPrefix(m.Text, "Reactie: "))
		}
		if emoji == "" {
			return "duplicate" // reaction removed
		}
		rc.mu.Lock()
		defer rc.mu.Unlock()
		msgs := rc.messages[m.JID]
		idx := -1
		for i := range msgs {
			if m.ReactTo != "" && msgs[i].ID == m.ReactTo {
				idx = i
				break
			}
		}
		if idx < 0 { // unknown target: attach to latest earlier message
			for i := len(msgs) - 1; i >= 0; i-- {
				if m.TS == 0 || msgs[i].TS <= m.TS {
					idx = i
					break
				}
			}
		}
		if idx < 0 {
			return "duplicate"
		}
		for _, e := range msgs[idx].Reactions {
			if e == emoji {
				return "duplicate"
			}
		}
		rc.messages[m.JID][idx].Reactions = append(rc.messages[m.JID][idx].Reactions, emoji)
		rc.scheduleSaveLocked()
		return "updated"
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if m.ID != "" {
		key := m.JID + "|" + m.ID
		if rc.seen[key] {
			for i := range rc.messages[m.JID] {
				if rc.messages[m.JID][i].ID == m.ID {
					if m.Sender != "" {
						rc.messages[m.JID][i].Sender = m.Sender
					}
					if m.SenderName != "" {
						rc.messages[m.JID][i].SenderName = m.SenderName
					}
					if m.Media != "" && rc.messages[m.JID][i].Media != m.Media {
						rc.messages[m.JID][i].Media = m.Media
						rc.messages[m.JID][i].MediaKind = m.MediaKind
						rc.scheduleSaveLocked()
						return "updated"
					}
					if rc.messages[m.JID][i].Text != m.Text && m.Text != "" {
						rc.messages[m.JID][i].Text = m.Text
						if m.TS > 0 {
							rc.messages[m.JID][i].TS = m.TS
							rc.messages[m.JID][i].Time = m.Time
						}
						sortMsgs(rc.messages[m.JID])
						rc.scheduleSaveLocked()
						return "updated"
					}
					return "duplicate"
				}
			}
			return "duplicate"
		}
		rc.seen[key] = true
	}
	if isPlaceholderText(m.Text) {
		return "duplicate"
	}
	for i := range rc.messages[m.JID] {
		old := &rc.messages[m.JID][i]
		if old.Outgoing == m.Outgoing && old.Sender == m.Sender && abs64(old.TS-m.TS) <= 180 && textsDuplicate(old.Text, m.Text, !m.Outgoing && strings.HasSuffix(m.JID, "@"+types.BotServer)) {
			if m.ID != "" {
				rc.seen[m.JID+"|"+m.ID] = true
			}
			if len(m.Text) > len(old.Text) || isPlaceholderText(old.Text) {
				seq := old.Seq
				media, kind := old.Media, old.MediaKind
				reactions := old.Reactions
				*old = m
				old.Seq = seq
				if len(old.Reactions) == 0 {
					old.Reactions = reactions
				}
				if old.Media == "" {
					old.Media, old.MediaKind = media, kind
				}
				sortMsgs(rc.messages[m.JID])
				rc.scheduleSaveLocked()
				return "updated"
			}
			return "duplicate"
		}
	}
	rc.seq++
	m.Seq = rc.seq
	rc.messages[m.JID] = append(rc.messages[m.JID], m)
	sortMsgs(rc.messages[m.JID]) // chronological, seq breaks same-second ties
	if len(rc.messages[m.JID]) > 120 {
		rc.messages[m.JID] = rc.messages[m.JID][len(rc.messages[m.JID])-120:]
	}
	rc.scheduleSaveLocked()
	return "added"
}

// canonJID maps variant identities of the same chat to one canonical
// JID: only proven Muse forms become the Muse chat, and @lid chats
// map to their phone JID when the LID mapping is known (following the
// chain, so a LID proven to belong to the Muse user id also lands in
// Muse, while every other number stays its own chat).
func (rc *realCore) canonJID(jid types.JID) types.JID {
	jid = jid.ToNonAD()
	for i := 0; i < 4; i++ {
		if rc.isMuseVariantJID(jid) {
			return types.MuseJID
		}
		c := rc.canonGet(jid.String())
		if c == "" || c == jid.String() {
			break
		}
		cj, err := types.ParseJID(c)
		if err != nil {
			break
		}
		jid = cj.ToNonAD()
	}
	if rc.isMuseVariantJID(jid) {
		return types.MuseJID
	}
	return jid
}

func isNumberName(n string) bool {
	n = strings.TrimSpace(n)
	if n == "" {
		return true
	}
	for _, r := range n {
		if (r < '0' || r > '9') && r != '+' && r != ' ' && r != '-' {
			return false
		}
	}
	return true
}

func (rc *realCore) displayName(jid types.JID, fallback string) string {
	jid = rc.canonJID(jid)
	if jid == types.MuseJID {
		return "Muse"
	}
	if fallback != "" && !isNumberName(fallback) {
		return fallback
	}
	canonMap := rc.canonSnapshot()
	rc.mu.Lock()
	n := rc.names[jid.String()]
	if n == "" {
		// Try every known variant of this chat (lid <-> phone).
		for variant, canon := range canonMap {
			if canon == jid.String() && rc.names[variant] != "" {
				n = rc.names[variant]
				break
			}
		}
	}
	rc.mu.Unlock()
	if n != "" && !isNumberName(n) && n != "Muse" {
		return n // "Muse" in names for a non-Muse JID is old poison
	}
	if jid.Server == types.GroupServer {
		return "Groep"
	}
	if jid.Server == types.NewsletterServer {
		return "Kanaal"
	}
	if fallback != "" {
		return fallback
	}
	return "+" + jid.User
}

// senderDisplayName resolves a group participant to a human name:
// contact/app-state/history name (incl. LID<->phone variants), then
// pushname, else "Onbekend" (never a raw number/LID).
func (rc *realCore) senderDisplayName(sender, pushname string) string {
	jid, err := types.ParseJID(strings.TrimSpace(sender))
	if err != nil || jid.IsEmpty() {
		if pushname != "" && !isNumberName(pushname) {
			return pushname
		}
		return "Onbekend"
	}
	jid = jid.ToNonAD()
	if rc.isMuseVariantJID(jid) {
		return "Muse"
	}
	canonMap := rc.canonSnapshot()
	rc.mu.Lock()
	candidates := []string{jid.String()}
	if c := canonMap[jid.String()]; c != "" {
		candidates = append(candidates, c)
	}
	for variant, canon := range canonMap {
		if canon == jid.String() || (len(candidates) > 1 && canon == candidates[1]) {
			candidates = append(candidates, variant)
		}
	}
	name := ""
	for _, c := range candidates {
		if n := rc.names[c]; n != "" && !isNumberName(n) {
			name = n
			break
		}
		if ch, ok := rc.chats[c]; ok && ch.Name != "" && !isNumberName(ch.Name) {
			name = ch.Name
			break
		}
	}
	rc.mu.Unlock()
	if name != "" && name != "Muse" {
		return name
	}
	if pushname != "" && !isNumberName(pushname) {
		return pushname
	}
	return "Onbekend"
}

// decorateMsgs fills SenderName for incoming group messages at emit
// time, so cached messages gain names once contacts/LID mappings load.
func (rc *realCore) decorateMsgs(msgs []Msg) []Msg {
	out := append([]Msg(nil), msgs...)
	for i := range out {
		out[i].Text = stripMediaFallback(out[i].Text)
		if out[i].Outgoing || !strings.HasSuffix(out[i].JID, "@"+types.GroupServer) {
			continue
		}
		out[i].SenderName = rc.senderDisplayName(out[i].Sender, out[i].SenderName)
	}
	return out
}

// mergeDuplicateChats folds chats that canonicalize to the same JID
// (lid+phone, bot variants) into one entry with merged messages.
func (rc *realCore) mergeDuplicateChats() {
	rc.mu.Lock()
	jids := make([]string, 0, len(rc.chats))
	for jid := range rc.chats {
		jids = append(jids, jid)
	}
	rc.mu.Unlock()
	merged := 0
	for _, jidStr := range jids {
		jid, err := types.ParseJID(jidStr)
		if err != nil {
			continue
		}
		canon := rc.canonJID(jid).String()
		if canon == jidStr {
			continue
		}
		rc.mu.Lock()
		old, ok := rc.chats[jidStr]
		if !ok {
			rc.mu.Unlock()
			continue
		}
		msgs := append([]Msg(nil), rc.messages[jidStr]...)
		delete(rc.chats, jidStr)
		delete(rc.messages, jidStr)
		rc.mu.Unlock()
		for _, m := range msgs {
			m.JID = canon
			rc.addMessage(m)
		}
		oc := *old
		oc.JID = canon
		if canon == types.MuseJID.String() {
			oc.Bot = true
			oc.Muse = true
			oc.Name = "Muse"
		}
		rc.upsertChat(oc)
		rc.mu.Lock()
		if c, ok := rc.chats[canon]; ok {
			c.Known = c.Known || old.Known
			c.Pinned = c.Pinned || old.Pinned
			c.Archived = c.Archived || old.Archived
			if old.Unread > c.Unread {
				c.Unread = old.Unread
			}
			if isNumberName(c.Name) && !isNumberName(old.Name) {
				c.Name = old.Name
			}
		}
		rc.mu.Unlock()
		merged++
	}
	if merged > 0 {
		rc.bumpDiag("chatsMerged", int64(merged))
		rc.scheduleSave()
		rc.emitChatsSoon()
	}
}

// buildCanonMap fills lid->phone mappings from sqlstore for all known
// chats/contacts, then merges duplicates and re-resolves names.
func (rc *realCore) buildCanonMap(ctx context.Context) {
	if rc.cli == nil || rc.cli.Store.LIDs == nil {
		return
	}
	rc.mu.Lock()
	var lids []types.JID
	seen := map[string]bool{}
	add := func(jidStr string) {
		jid, err := types.ParseJID(jidStr)
		if err == nil && jid.Server == types.HiddenUserServer && !seen[jidStr] {
			seen[jidStr] = true
			lids = append(lids, jid.ToNonAD())
		}
	}
	for jid := range rc.chats {
		add(jid)
	}
	for jid := range rc.names {
		add(jid)
	}
	// Group participants too, so sender names resolve LID -> phone -> contact.
	for _, list := range rc.messages {
		for _, m := range list {
			add(m.Sender)
		}
	}
	rc.mu.Unlock()
	if len(lids) == 0 {
		return
	}
	mappings := map[types.JID]types.JID{}
	if batch, ok := rc.cli.Store.LIDs.(store.LIDBatchReverseStore); ok {
		if m, err := batch.GetManyPNsForLIDs(ctx, lids); err == nil {
			mappings = m
		}
	}
	if len(mappings) == 0 {
		for _, lid := range lids {
			if pn, err := rc.cli.Store.LIDs.GetPNForLID(ctx, lid); err == nil &&
				!pn.IsEmpty() {
				mappings[lid] = pn
			}
		}
	}
	for lid, pn := range mappings {
		rc.canonSet(lid.ToNonAD().String(), pn.ToNonAD().String())
	}
	rc.mu.Lock()
	for lid, pn := range mappings {
		if n := rc.names[pn.ToNonAD().String()]; n != "" {
			rc.names[lid.ToNonAD().String()] = n
		}
	}
	rc.mu.Unlock()
	rc.bumpDiag("lidMappings", int64(len(mappings)))
	rc.mergeDuplicateChats()
	// Re-resolve raw-number names now that variants are known.
	rc.mu.Lock()
	var fix []string
	for jid, c := range rc.chats {
		if isNumberName(c.Name) && !c.Bot {
			fix = append(fix, jid)
		}
	}
	rc.mu.Unlock()
	for _, jidStr := range fix {
		if jid, err := types.ParseJID(jidStr); err == nil {
			name := rc.displayName(jid, "")
			rc.mu.Lock()
			if c, ok := rc.chats[jidStr]; ok && !isNumberName(name) {
				c.Name = name
			}
			rc.mu.Unlock()
		}
	}
}

type cacheFile struct {
	Chats    []Chat            `json:"chats"`
	Messages map[string][]Msg  `json:"messages"`
	Names    map[string]string `json:"names"`
	Seq      int64             `json:"seq"`
}

func (rc *realCore) bumpDiag(key string, n int64) {
	rc.mu.Lock()
	if rc.diag == nil {
		rc.diag = map[string]int64{}
	}
	rc.diag[key] += n
	rc.mu.Unlock()
	rc.writeDiag()
}
func (rc *realCore) bumpKind(kind string) {
	rc.mu.Lock()
	if rc.diagKinds == nil {
		rc.diagKinds = map[string]int64{}
	}
	rc.diagKinds[kind]++
	rc.mu.Unlock()
	rc.writeDiag()
}
func (rc *realCore) writeDiag() {
	if rc.diagPath == "" {
		return
	}
	// bumpDiag/bumpKind are called from many event goroutines at once
	// (history sync + open_chat). Serialize the file write and copy the
	// counter maps before marshaling: marshaling the live maps after
	// unlocking panicked with "index out of range" when a concurrent
	// bump inserted a key mid-marshal, killing the core.
	rc.diagMu.Lock()
	defer rc.diagMu.Unlock()
	rc.mu.Lock()
	chats := len(rc.chats)
	msgs := 0
	botMsgs := 0
	for jid, list := range rc.messages {
		msgs += len(list)
		if strings.HasSuffix(jid, "@"+types.BotServer) {
			botMsgs += len(list)
		}
	}
	empty, withActivity, pinned, archived, known := 0, 0, 0, 0, 0
	for jid, c := range rc.chats {
		if len(rc.messages[jid]) == 0 && !c.Bot {
			empty++
		}
		if c.TS > 0 {
			withActivity++
		}
		if c.Pinned {
			pinned++
		}
		if c.Archived {
			archived++
		}
		if c.Known || c.Bot {
			known++
		}
	}
	counters := make(map[string]int64, len(rc.diag))
	for k, v := range rc.diag {
		counters[k] = v
	}
	kinds := make(map[string]int64, len(rc.diagKinds))
	for k, v := range rc.diagKinds {
		kinds[k] = v
	}
	out := map[string]any{"chats": chats, "messages": msgs, "botMessages": botMsgs,
		"emptyChats": empty, "chatsWithActivity": withActivity,
		"pinnedChats": pinned, "archivedChats": archived, "knownChats": known,
		"counters": counters, "kinds": kinds, "updated": time.Now().Unix()}
	rc.mu.Unlock()
	data, err := json.Marshal(out)
	if err != nil {
		return
	}
	tmp := rc.diagPath + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Chmod(tmp, 0o600)
		_ = os.Rename(tmp, rc.diagPath)
		_ = os.Chmod(rc.diagPath, 0o600)
	}
}

func (rc *realCore) loadCache() {
	if rc.cachePath == "" {
		return
	}
	data, err := os.ReadFile(rc.cachePath)
	if err != nil {
		rc.bumpDiag("cacheLoadMiss", 1)
		return
	}
	var cf cacheFile
	if json.Unmarshal(data, &cf) != nil {
		rc.bumpDiag("cacheLoadBad", 1)
		return
	}
	// Cache migration (strict): only proven Muse forms (exact @bot,
	// same user id on phone/LID) fold into Muse. Bot flag / SMU8 name /
	// "Muse" in names are NOT proof -- an earlier build learned any
	// SMU8-named JID as Muse and merged another number's messages in.
	// Unmerge those: incoming Muse-chat messages whose sender is a
	// non-variant phone/LID move back to that sender's own chat
	// (identifiable from the stored sender; counts only in diag).
	{
		variants := map[string]bool{}
		for _, c := range cf.Chats {
			if jid, err := types.ParseJID(c.JID); err == nil && rc.isMuseVariantJID(jid) {
				variants[c.JID] = true
			}
		}
		for jid := range cf.Messages {
			if j, err := types.ParseJID(jid); err == nil && rc.isMuseVariantJID(j) {
				variants[jid] = true
			}
		}
		// Drop poisoned "Muse" names for non-variant JIDs.
		for k, v := range cf.Names {
			if v == "Muse" && !variants[k] {
				delete(cf.Names, k)
			}
		}
		for v := range variants {
			if v != types.MuseJID.String() {
				rc.canonSet(v, types.MuseJID.String())
			}
		}
		var chats []Chat
		var muse *Chat
		for _, c := range cf.Chats {
			if variants[c.JID] {
				c.JID = types.MuseJID.String()
				c.Bot, c.Muse, c.Name, c.Known = true, true, "Muse", true
				if muse == nil {
					cp := c
					muse = &cp
				} else {
					if c.TS > muse.TS {
						muse.TS, muse.Time, muse.Preview = c.TS, c.Time, c.Preview
						muse.LastMsgID, muse.LastMsgFromMe = c.LastMsgID, c.LastMsgFromMe
					}
					if c.Unread > muse.Unread {
						muse.Unread = c.Unread
					}
					muse.Pinned = muse.Pinned || c.Pinned
					muse.Archived = muse.Archived || c.Archived
					if muse.Avatar == "" {
						muse.Avatar = c.Avatar
					}
				}
				continue
			}
			c.Muse = false
			if strings.HasSuffix(c.JID, "@"+types.BotServer) {
				c.Bot = true // other bot stays separate
			}
			chats = append(chats, c)
		}
		if muse != nil {
			chats = append(chats, *muse)
		}
		cf.Chats = chats
		msgs := map[string][]Msg{}
		for jid, list := range cf.Messages {
			dst := jid
			if variants[jid] {
				dst = types.MuseJID.String()
			}
			for _, m := range list {
				m.JID = dst
				if dst == types.MuseJID.String() && isSMU8Name(m.SenderName) {
					m.SenderName = "Muse"
				}
				msgs[dst] = append(msgs[dst], m)
			}
		}
		// Unmerge wrongly merged incoming messages from Muse chat.
		if list, ok := msgs[types.MuseJID.String()]; ok {
			var keep []Msg
			moved, movedChats := 0, map[string]bool{}
			for _, m := range list {
				sender, err := types.ParseJID(m.Sender)
				if !m.Outgoing && err == nil && !sender.IsEmpty() &&
					!rc.isMuseVariantJID(sender) &&
					(sender.Server == types.DefaultUserServer ||
						sender.Server == types.HiddenUserServer) {
					dst := sender.ToNonAD().String()
					m.JID = dst
					if m.SenderName == "Muse" || isSMU8Name(m.SenderName) {
						m.SenderName = ""
					}
					msgs[dst] = append(msgs[dst], m)
					moved++
					movedChats[dst] = true
					continue
				}
				keep = append(keep, m)
			}
			if moved > 0 {
				msgs[types.MuseJID.String()] = keep
				rc.bumpDiag("cacheUnmergedWrongMsgs", int64(moved))
				rc.bumpDiag("cacheUnmergedWrongChats", int64(len(movedChats)))
				// Ensure a chat row exists for each restored sender and
				// refresh previews from the restored messages.
				have := map[string]bool{}
				for _, c := range cf.Chats {
					have[c.JID] = true
				}
				for dst := range movedChats {
					sortMsgs(msgs[dst])
					last := msgs[dst][len(msgs[dst])-1]
					if !have[dst] {
						name := cf.Names[dst]
						if name == "" || name == "Muse" {
							name = "Onbekend contact"
						}
						cf.Chats = append(cf.Chats, Chat{
							JID: dst, Name: name, Preview: last.Text,
							Time: fmtTime(last.TS), TS: last.TS, Known: true,
							LastMsgID: last.ID, LastMsgFromMe: last.Outgoing,
						})
					}
				}
				// Muse preview must not keep pointing at a moved message.
				if muse != nil && len(keep) > 0 {
					sorted := append([]Msg(nil), keep...)
					sortMsgs(sorted)
					last := sorted[len(sorted)-1]
					for i := range cf.Chats {
						if cf.Chats[i].JID == types.MuseJID.String() &&
							cf.Chats[i].LastMsgID != last.ID {
							cf.Chats[i].TS = last.TS
							cf.Chats[i].Time = fmtTime(last.TS)
							cf.Chats[i].Preview = last.Text
							cf.Chats[i].LastMsgID = last.ID
							cf.Chats[i].LastMsgFromMe = last.Outgoing
						}
					}
				}
			}
		}
		cf.Messages = msgs
		if len(variants) > 0 {
			rc.bumpDiag("cacheMuseVariantsMerged", int64(len(variants)))
		}
	}
	rc.mu.Lock()
	rc.seq = cf.Seq
	for k, v := range cf.Names {
		rc.names[k] = v
	}
	for _, c := range cf.Chats {
		c.Muse = c.JID == types.MuseJID.String()
		if c.Muse {
			c.Bot = true
			c.Name = "Muse"
		} else if strings.HasSuffix(c.JID, "@"+types.BotServer) {
			c.Bot = true
		}
		// Older builds seeded contacts with TS=1, groups with their
		// creation time and Muse with "now". A chat with no messages,
		// no preview and no real message anchor has unknown activity:
		// reset it so it sinks instead of faking the order. Real
		// activity is restored by app-state/history/live events.
		if !c.Bot && len(cf.Messages[c.JID]) == 0 && c.Preview == "" &&
			c.LastMsgID == "" {
			c.TS = 0
			c.Time = ""
		}
		if c.TS <= 1 {
			c.TS = 0
			c.Time = ""
		}
		if c.Bot || len(cf.Messages[c.JID]) > 0 || c.Preview != "" ||
			c.LastMsgID != "" || c.TS > 0 || c.Pinned || c.Archived {
			c.Known = true
		}
		cp := c
		rc.chats[c.JID] = &cp
		rc.order = append(rc.order, c.JID)
	}
	for jid, list := range cf.Messages {
		// Fold cached standalone reaction bubbles onto the preceding
		// message; reactions render as a small attached pill.
		folded := list[:0]
		for _, m := range list {
			if strings.HasPrefix(m.Text, "Reactie: ") && len(folded) > 0 {
				emoji := strings.TrimSpace(strings.TrimPrefix(m.Text, "Reactie: "))
				if emoji != "" {
					last := &folded[len(folded)-1]
					found := false
					for _, e := range last.Reactions {
						if e == emoji {
							found = true
						}
					}
					if !found {
						last.Reactions = append(last.Reactions, emoji)
					}
				}
				continue
			}
			folded = append(folded, m)
		}
		for i := range folded {
			folded[i].Text = stripMediaFallback(folded[i].Text)
		}
		list = dedupeMsgList(folded, strings.HasSuffix(jid, "@"+types.BotServer))
		if len(list) > 120 {
			list = list[len(list)-120:]
		}
		rc.messages[jid] = list
		for _, m := range list {
			if m.ID != "" {
				rc.seen[jid+"|"+m.ID] = true
			}
			if m.Seq > rc.seq {
				rc.seq = m.Seq
			}
		}
	}
	for jid, list := range rc.messages {
		c, ok := rc.chats[jid]
		if !ok || len(list) == 0 {
			continue
		}
		sortMsgs(list)
		last := list[len(list)-1]
		if last.TS > c.TS {
			c.TS = last.TS
			c.Time = fmtTime(last.TS)
			c.Preview = last.Text
			if last.ID != "" {
				c.LastMsgID = last.ID
				c.LastMsgFromMe = last.Outgoing
			}
			c.Known = true
		}
	}
	rc.mu.Unlock()
	rc.mergeDuplicateChats()
	rc.scheduleSave() // persist strict migration / unmerge
	rc.bumpDiag("cacheLoaded", 1)
	rc.writeDiag()
}

func (rc *realCore) scheduleSaveLocked() {
	if rc.cachePath == "" {
		return
	}
	if rc.saveTimer != nil {
		return
	}
	rc.saveTimer = time.AfterFunc(500*time.Millisecond, func() {
		rc.mu.Lock()
		rc.saveTimer = nil
		rc.mu.Unlock()
		rc.saveCache()
	})
}
func (rc *realCore) scheduleSave() {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.scheduleSaveLocked()
}
func (rc *realCore) saveCache() {
	if rc.cachePath == "" {
		return
	}
	rc.cacheMu.Lock()
	defer rc.cacheMu.Unlock()
	rc.mu.Lock()
	cf := cacheFile{Messages: map[string][]Msg{}, Names: map[string]string{}, Seq: rc.seq}
	for _, c := range rc.chats {
		cp := *c
		cp.Muse = cp.JID == types.MuseJID.String()
		if cp.Muse {
			cp.Bot = true
			cp.Name = "Muse"
		}
		seenChat := false
		for i := range cf.Chats {
			if cf.Chats[i].JID == cp.JID {
				if cp.TS > cf.Chats[i].TS {
					cf.Chats[i] = cp
				}
				seenChat = true
				break
			}
		}
		if !seenChat {
			cf.Chats = append(cf.Chats, cp)
		}
	}
	sortChats(cf.Chats)
	if len(cf.Chats) > 300 {
		cf.Chats = cf.Chats[:300]
	}
	keep := map[string]bool{}
	for _, c := range cf.Chats {
		keep[c.JID] = true
	}
	for jid, list := range rc.messages {
		if keep[jid] {
			cf.Messages[jid] = dedupeMsgList(append([]Msg(nil), list...), strings.HasSuffix(jid, "@"+types.BotServer))
		}
	}
	for k, v := range rc.names {
		if v == "Muse" {
			if jid, err := types.ParseJID(k); err != nil || !rc.isMuseVariantJID(jid) {
				continue // never persist poisoned Muse names
			}
		}
		cf.Names[k] = v
	}
	rc.mu.Unlock()
	data, err := json.Marshal(cf)
	if err != nil {
		return
	}
	tmp := rc.cachePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	_ = os.Chmod(tmp, 0o600)
	if os.Rename(tmp, rc.cachePath) == nil {
		_ = os.Chmod(rc.cachePath, 0o600)
		rc.bumpDiag("cacheSaved", 1)
	}
}

func (rc *realCore) seedChat(jid types.JID, name string, ts int64) {
	if isSMU8Name(name) {
		rc.learnMuseVariant(jid) // guarded: proven variants only
		if rc.isMuseVariantJID(jid) {
			name = "Muse"
		}
	}
	jid = rc.canonJID(jid)
	if _, err := validateRecipient(jid.String()); err != nil {
		return
	}
	rc.mu.Lock()
	_, exists := rc.chats[jid.String()]
	rc.mu.Unlock()
	if exists {
		if name != "" {
			rc.upsertChat(Chat{JID: jid.String(), Name: name, Bot: jid.IsBot()})
		}
		return
	}
	rc.upsertChat(Chat{JID: jid.String(), Name: rc.displayName(jid, name),
		TS: ts, Bot: jid.IsBot()})
	rc.scheduleSave()
}

func (rc *realCore) lastMsgTS(jid string) int64 {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	var ts int64
	for _, m := range rc.messages[jid] {
		if m.TS > ts {
			ts = m.TS
		}
	}
	if c, ok := rc.chats[jid]; ok && c.TS > ts && c.LastMsgID != "" {
		ts = c.TS
	}
	return ts
}

// appStateActivity records real last-activity + message anchor from an
// app-state MessageRange (archive/mark-read mutations). This is the
// main source of correct chat order for chats whose messages never
// reached this linked device, and the anchor makes on-demand history
// requests well-formed instead of empty.
func (rc *realCore) appStateActivity(jid types.JID, rng *waSyncAction.SyncActionMessageRange) {
	if rng == nil {
		return
	}
	ts := rng.GetLastMessageTimestamp()
	if ts > 1_000_000_000_000 { // milliseconds in some actions
		ts /= 1000
	}
	var lastID string
	var lastFromMe bool
	for _, m := range rng.GetMessages() {
		if m.GetTimestamp() >= ts || lastID == "" {
			if k := m.GetKey(); k != nil && k.GetID() != "" {
				lastID = k.GetID()
				lastFromMe = k.GetFromMe()
			}
		}
		if m.GetTimestamp() > ts {
			ts = m.GetTimestamp()
			if ts > 1_000_000_000_000 {
				ts /= 1000
			}
		}
	}
	if ts <= 0 && lastID == "" {
		return
	}
	rc.seedChat(jid, "", 0)
	rc.upsertChat(Chat{JID: jid.ToNonAD().String(), TS: ts,
		LastMsgID: lastID, LastMsgFromMe: lastFromMe, Bot: jid.IsBot()})
	rc.bumpDiag("appStateActivity", 1)
	if lastID != "" {
		rc.bumpDiag("appStateAnchor", 1)
	}
}

// seedFromStoreAndAppState repopulates the chat list after restart even
// though WhatsApp does not resend initial history sync to an already
// paired linked device. Sources: durable cache (loaded earlier), contacts
// already in sqlstore, joined groups, app-state chat mutations, and the
// Muse bot chat. Message bodies come from cache/live/history events.

// setPeerTyping is the single path that drives the GUI typing overlay.
// source is "chatstate" for a real WhatsApp composing stanza, or
// "activity" for the fallback below. Every transition is counted in
// diag (counts only) so we can prove which path fired on the Mac.
func (rc *realCore) setPeerTyping(on bool, source string) {
	rc.mu.Lock()
	changed := rc.peerTyping != on
	rc.peerTyping = on
	if on {
		rc.typingSource = source
	} else {
		rc.typingSource = ""
		if rc.typingTimer != nil {
			rc.typingTimer.Stop()
			rc.typingTimer = nil
		}
	}
	rc.mu.Unlock()
	if changed {
		if on {
			rc.bumpDiag("typingOn_"+source, 1)
		} else {
			rc.bumpDiag("typingOff", 1)
		}
	}
	state := "paused"
	if on {
		state = "composing"
	}
	emit(Event{Type: "presence", JID: types.MuseJID.String(), State: state})
	rc.emitPeerStatus()
}

// botActivity is the evidence-based fallback for the typing animation:
// diagnostics on the Mac showed presenceSubscribed=1 but zero
// chatPresence/presence events while Muse replies streamed in as
// protocol/secret/rich/edited messages, i.e. WhatsApp does not deliver
// a composing stanza for the bot to this linked device. So the overlay
// is driven by real incoming bot activity (streaming precursors and
// edits), and clears after a short inactivity gap. It is never started
// by the user sending, and never by a bare timer alone.
func (rc *realCore) botActivity(kind string) {
	rc.bumpDiag("botActivity_"+kind, 1)
	rc.mu.Lock()
	if rc.typingSource == "chatstate" && rc.peerTyping {
		rc.mu.Unlock()
		return // real composing wins; paused stanza will clear it
	}
	if rc.typingTimer != nil {
		rc.typingTimer.Stop()
	}
	rc.typingTimer = time.AfterFunc(6*time.Second, func() {
		rc.setPeerTyping(false, "activity")
	})
	rc.mu.Unlock()
	rc.setPeerTyping(true, "activity")
}

// botActivitySettle shortens the activity overlay once a real reply
// bubble has landed, so it does not linger after the answer is complete.
func (rc *realCore) botActivitySettle() {
	rc.mu.Lock()
	if !rc.peerTyping || rc.typingSource != "activity" {
		rc.mu.Unlock()
		return
	}
	if rc.typingTimer != nil {
		rc.typingTimer.Stop()
	}
	rc.typingTimer = time.AfterFunc(2500*time.Millisecond, func() {
		rc.setPeerTyping(false, "activity")
	})
	rc.mu.Unlock()
}

// announcePresence marks this linked device available and subscribes to
// Muse presence. Both are required before WhatsApp delivers chatstate
// stanzas. Errors are counted in diag instead of silently ignored
// (SendPresence fails outright when the store has no push name).
func (rc *realCore) announcePresence() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if rc.cli.Store.PushName != "" {
		rc.bumpDiag("pushNamePresent", 1)
	} else {
		rc.bumpDiag("pushNameEmpty", 1)
	}
	if err := rc.cli.SendPresence(ctx, types.PresenceAvailable); err == nil {
		rc.bumpDiag("presenceAvailableOk", 1)
	} else {
		rc.bumpDiag("presenceAvailableFailed", 1)
	}
	if err := rc.cli.SubscribePresence(ctx, types.MuseJID); err == nil {
		rc.bumpDiag("presenceSubscribed", 1)
	} else {
		rc.bumpDiag("presenceSubscribeFailed", 1)
	}
}

func (rc *realCore) emitPeerStatus() {
	rc.mu.Lock()
	online, last, about, typing := rc.peerOnline, rc.peerLastSeen, rc.peerAbout, rc.peerTyping
	rc.mu.Unlock()
	state := "offline"
	if typing {
		state = "composing"
	} else if online {
		state = "online"
	} else if last > 0 {
		state = "last-seen"
	}
	// Text is the actual WhatsApp about/profile status only (may be empty
	// if the protocol does not expose one for the bot). Presence is State.
	emit(Event{Type: "peer_status", JID: types.MuseJID.String(), State: state, Text: about, TS: last})
}

// fetchMuseStatus subscribes to Muse presence and fetches about/profile
// status if the protocol exposes it. All failures are non-fatal; only
// counts/types go to diagnostics, never status text.
func (rc *realCore) fetchMuseStatus() {
	defer func() {
		if recover() != nil {
			rc.bumpDiag("museStatusPanic", 1)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := rc.cli.SubscribePresence(ctx, types.MuseJID); err == nil {
		rc.bumpDiag("presenceSubscribed", 1)
	} else {
		rc.bumpDiag("presenceSubscribeFailed", 1)
	}
	if infos, err := rc.cli.GetUserInfo(ctx, []types.JID{types.MuseJID}); err == nil {
		for _, info := range infos {
			if strings.TrimSpace(info.Status) != "" {
				rc.mu.Lock()
				rc.peerAbout = strings.TrimSpace(info.Status)
				rc.mu.Unlock()
				rc.bumpDiag("aboutFromUserInfo", 1)
			}
		}
	} else {
		rc.bumpDiag("userInfoFailed", 1)
	}
	// Bot profile description/attributes as about fallback.
	var botInfos []types.BotListInfo
	if list, err := rc.cli.GetBotListV2(ctx); err == nil {
		rc.bumpDiag("botListCount", int64(len(list)))
		for _, b := range list {
			if b.BotJID.ToNonAD() == types.MuseJID {
				botInfos = append(botInfos, b)
			}
		}
	} else {
		rc.bumpDiag("botListFailed", 1)
	}
	if len(botInfos) == 0 {
		botInfos = []types.BotListInfo{{BotJID: types.MuseJID, PersonaID: "hatch"}}
	}
	if profiles, err := rc.cli.GetBotProfiles(ctx, botInfos); err == nil {
		rc.bumpDiag("botProfilesCount", int64(len(profiles)))
		for _, prof := range profiles {
			about := strings.TrimSpace(prof.Description)
			if about == "" {
				about = strings.TrimSpace(prof.Attributes)
			}
			rc.mu.Lock()
			if rc.peerAbout == "" && about != "" {
				rc.peerAbout = about
			}
			rc.mu.Unlock()
			if about != "" {
				rc.bumpDiag("aboutFromBotProfile", 1)
			}
		}
	} else {
		rc.bumpDiag("botProfilesFailed", 1)
	}
	rc.emitPeerStatus()
}

// requestHistory asks the primary device for on-demand history for a chat
// whose messages we do not have locally (initial sync only carries a
// limited set; seeded contacts/groups have no messages at all). The
// response arrives as a HistorySync ON_DEMAND event and is merged by
// handleHistorySync. Throttled per chat.
func (rc *realCore) requestHistory(jid types.JID) { rc.requestHistoryForce(jid, false) }

func (rc *realCore) requestHistoryForce(jid types.JID, force bool) {
	if jid.IsBot() {
		return
	}
	rc.mu.Lock()
	if rc.historyReqAt == nil {
		rc.historyReqAt = map[string]int64{}
	}
	now := time.Now().Unix()
	if !force && now-rc.historyReqAt[jid.String()] < 60 {
		rc.mu.Unlock()
		return
	}
	rc.historyReqAt[jid.String()] = now
	msgs := append([]Msg(nil), rc.messages[jid.String()]...)
	chat := rc.chats[jid.String()]
	rc.mu.Unlock()
	anchor := &types.MessageInfo{}
	anchor.Chat = jid
	anchor.Timestamp = time.Now()
	if len(msgs) > 0 {
		sortMsgs(msgs)
		oldest := msgs[0]
		anchor.ID = oldest.ID
		anchor.IsFromMe = oldest.Outgoing
		anchor.Timestamp = time.Unix(oldest.TS, 0)
	} else if chat != nil && chat.LastMsgID != "" {
		anchor.ID = chat.LastMsgID
		anchor.IsFromMe = chat.LastMsgFromMe
		if chat.TS > 1 {
			anchor.Timestamp = time.Unix(chat.TS, 0)
		}
	}
	if anchor.ID != "" {
		rc.bumpDiag("historyAnchorKnown", 1)
	} else {
		rc.bumpDiag("historyAnchorEmpty", 1)
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		req := rc.cli.BuildHistorySyncRequest(anchor, 50)
		if _, err := rc.cli.SendPeerMessage(ctx, req); err != nil {
			rc.bumpDiag("historyRequestFailed", 1)
		} else {
			rc.bumpDiag("historyRequestSent", 1)
		}
	}()
}

// requestRecentConversations asks the primary device for the most recent
// conversations with messages (RECENT_CONVERSATIONS_ON_DEMAND). This is
// the legitimate bootstrap for other chats' messages/previews/order when
// initial history sync did not carry them to this linked device.

func (rc *realCore) setDiag(key string, v int64) {
	rc.mu.Lock()
	if rc.diag == nil {
		rc.diag = map[string]int64{}
	}
	rc.diag[key] = v
	rc.mu.Unlock()
	rc.writeDiag()
}
func (rc *realCore) diagCount(key string) int64 {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.diag[key]
}
func (rc *realCore) diagKindCount(key string) int64 {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.diagKinds[key]
}
func (rc *realCore) countsSnapshot() (chats, msgs int) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	chats = len(rc.chats)
	for _, list := range rc.messages {
		msgs += len(list)
	}
	return
}

// requestHistoryNewer asks the phone for the newest messages in a chat.
// HistorySyncOnDemand returns messages immediately BEFORE the anchor, so
// anchoring on the oldest known message (requestHistory, for paging
// back) can never fetch anything new. For refresh the anchor is "now"
// with no message ID, i.e. the latest 50 messages in the chat; merges
// dedupe by message ID, so already-known messages do not duplicate.
func (rc *realCore) requestHistoryNewer(jid types.JID) {
	rc.mu.Lock()
	if rc.historyReqAt == nil {
		rc.historyReqAt = map[string]int64{}
	}
	rc.historyReqAt[jid.String()+"|newer"] = time.Now().Unix()
	rc.mu.Unlock()
	anchor := &types.MessageInfo{}
	anchor.Chat = jid
	anchor.Timestamp = time.Now().Add(time.Minute)
	rc.bumpDiag("historyNewerRequest", 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		req := rc.cli.BuildHistorySyncRequest(anchor, 50)
		if _, err := rc.cli.SendPeerMessage(ctx, req); err != nil {
			rc.bumpDiag("historyNewerFailed", 1)
		} else {
			rc.bumpDiag("historyNewerSent", 1)
		}
	}()
}

// missingNewerChats compares phone-side activity (app-state MessageRange
// timestamps/anchors stored on chats) against the local cache: a chat
// is behind when its last-activity is newer than every cached message,
// or its last-message anchor is not in the cache at all.
func (rc *realCore) missingNewerChats() (count int, maxLag int64, jids []string) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	type cand struct {
		jid string
		lag int64
		ts  int64
	}
	var cands []cand
	for jid, c := range rc.chats {
		if c.Archived || strings.HasSuffix(jid, "@"+types.NewsletterServer) {
			continue
		}
		var newest int64
		for _, m := range rc.messages[jid] {
			if m.TS > newest {
				newest = m.TS
			}
		}
		lag := c.TS - newest
		anchorMissing := c.LastMsgID != "" && !rc.seen[jid+"|"+c.LastMsgID]
		if (c.TS > 0 && lag > 60) || anchorMissing {
			if lag < 0 {
				lag = 0
			}
			cands = append(cands, cand{jid, lag, c.TS})
			if lag > maxLag {
				maxLag = lag
			}
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].ts > cands[j].ts })
	for _, cd := range cands {
		jids = append(jids, cd.jid)
	}
	return len(cands), maxLag, jids
}

func (rc *realCore) newestMsgTS() int64 {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	var newest int64
	for _, list := range rc.messages {
		for _, m := range list {
			if m.TS > newest {
				newest = m.TS
			}
		}
	}
	return newest
}

func (rc *realCore) refreshCancelled() bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.refreshCancel
}

func (rc *realCore) requestRecentConversations() { rc.requestRecentConversationsForce(false) }

func (rc *realCore) requestRecentConversationsForce(force bool) {
	rc.mu.Lock()
	if rc.historyReqAt == nil {
		rc.historyReqAt = map[string]int64{}
	}
	now := time.Now().Unix()
	if !force && now-rc.historyReqAt["__recent__"] < 120 {
		rc.mu.Unlock()
		return
	}
	rc.historyReqAt["__recent__"] = now
	rc.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// hypermeow's generated Go proto predates
		// RECENT_CONVERSATIONS_ON_DEMAND_REQUEST (=15, field 13), so the
		// request submessage is encoded as protobuf unknown fields:
		// { conversationCount: 50, messagesPerConversation: 20 }.
		var inner []byte
		inner = protowire.AppendTag(inner, 1, protowire.VarintType)
		inner = protowire.AppendVarint(inner, 50)
		inner = protowire.AppendTag(inner, 2, protowire.VarintType)
		inner = protowire.AppendVarint(inner, 20)
		var unknown []byte
		unknown = protowire.AppendTag(unknown, 13, protowire.BytesType)
		unknown = protowire.AppendBytes(unknown, inner)
		peerReq := &waE2E.PeerDataOperationRequestMessage{
			PeerDataOperationRequestType: waE2E.PeerDataOperationRequestType(15).Enum(),
		}
		peerReq.ProtoReflect().SetUnknown(unknown)
		req := &waE2E.Message{
			ProtocolMessage: &waE2E.ProtocolMessage{
				Type:                            waE2E.ProtocolMessage_PEER_DATA_OPERATION_REQUEST_MESSAGE.Enum(),
				PeerDataOperationRequestMessage: peerReq,
			},
		}
		if _, err := rc.cli.SendPeerMessage(ctx, req); err != nil {
			rc.bumpDiag("recentConvRequestFailed", 1)
		} else {
			rc.bumpDiag("recentConvRequestSent", 1)
		}
	}()
}

// requestFullHistory asks the primary device for a full history sync
// (FULL_HISTORY_SYNC_ON_DEMAND, 90 days). Sent once per run after seeding
// when other chats still have no messages locally.
func (rc *realCore) requestFullHistory() {
	rc.mu.Lock()
	if rc.historyReqAt == nil {
		rc.historyReqAt = map[string]int64{}
	}
	now := time.Now().Unix()
	if now-rc.historyReqAt["__full__"] < 600 {
		rc.mu.Unlock()
		return
	}
	rc.historyReqAt["__full__"] = now
	empty := 0
	for jid, c := range rc.chats {
		if !c.Bot && len(rc.messages[jid]) == 0 {
			empty++
		}
	}
	rc.mu.Unlock()
	if empty == 0 {
		return
	}
	rc.bumpDiag("emptyChatsAtFullRequest", int64(empty))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		reqID := fmt.Sprintf("sierra-%d", time.Now().UnixNano())
		days := uint32(90)
		req := &waE2E.Message{
			ProtocolMessage: &waE2E.ProtocolMessage{
				Type: waE2E.ProtocolMessage_PEER_DATA_OPERATION_REQUEST_MESSAGE.Enum(),
				PeerDataOperationRequestMessage: &waE2E.PeerDataOperationRequestMessage{
					PeerDataOperationRequestType: waE2E.PeerDataOperationRequestType_FULL_HISTORY_SYNC_ON_DEMAND.Enum(),
					FullHistorySyncOnDemandRequest: &waE2E.PeerDataOperationRequestMessage_FullHistorySyncOnDemandRequest{
						RequestMetadata: &waE2E.FullHistorySyncOnDemandRequestMetadata{
							RequestID: &reqID,
						},
						FullHistorySyncOnDemandConfig: &waE2E.FullHistorySyncOnDemandConfig{
							HistoryDurationDays: &days,
						},
					},
				},
			},
		}
		if _, err := rc.cli.SendPeerMessage(ctx, req); err != nil {
			rc.bumpDiag("fullHistoryRequestFailed", 1)
		} else {
			rc.bumpDiag("fullHistoryRequestSent", 1)
		}
	}()
}

// ---- media images: download + local cache + GUI thumbnails ----

func imageExt(data []byte) string {
	switch {
	case len(data) > 3 && data[0] == 0xff && data[1] == 0xd8:
		return ".jpg"
	case len(data) > 8 && string(data[1:4]) == "PNG":
		return ".png"
	case len(data) > 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return ".gif"
	case len(data) > 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return ".webp"
	}
	return ""
}

func (rc *realCore) mediaPathFor(chatJID, msgID string, thumb bool) string {
	sum := sha256.Sum256([]byte(chatJID + "|" + msgID))
	name := hex.EncodeToString(sum[:12])
	if thumb {
		name += "-thumb"
	}
	return filepath.Join(rc.mediaDir, name+".jpg")
}

func writeMediaFile(path string, data []byte) bool {
	if imageExt(data) == "" || len(data) < 100 {
		return false
	}
	// Keep the real extension so NSImage sniffs correctly.
	if ext := imageExt(data); ext != ".jpg" {
		path = strings.TrimSuffix(path, ".jpg") + ext
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) != nil {
		return false
	}
	if os.Rename(tmp, path) != nil {
		return false
	}
	_ = os.Chmod(path, 0o600)
	return true
}

func existingMedia(path string) string {
	for _, cand := range []string{path,
		strings.TrimSuffix(path, ".jpg") + ".png",
		strings.TrimSuffix(path, ".jpg") + ".gif",
		strings.TrimSuffix(path, ".jpg") + ".webp"} {
		if st, err := os.Stat(cand); err == nil && st.Size() > 100 {
			return cand
		}
	}
	return ""
}

// queueImageDownload saves the embedded JPEG thumbnail immediately (so
// history photos render at once) and downloads the full image in the
// background via hypermeow, updating the stored message + GUI when it
// lands. Fallback stays the Foto label if the protocol refuses.
func (rc *realCore) queueImageDownload(chatJID, msgID string, ts int64, img *waE2E.ImageMessage) {
	if img == nil || rc.mediaDir == "" || msgID == "" {
		return
	}
	_ = os.MkdirAll(rc.mediaDir, 0o700)
	full := rc.mediaPathFor(chatJID, msgID, false)
	if p := existingMedia(full); p != "" {
		rc.setMessageMedia(chatJID, msgID, ts, p)
		return
	}
	thumb := rc.mediaPathFor(chatJID, msgID, true)
	if p := existingMedia(thumb); p != "" {
		rc.setMessageMedia(chatJID, msgID, ts, p)
	} else if t := img.GetJPEGThumbnail(); len(t) > 100 {
		if writeMediaFile(thumb, t) {
			if p := existingMedia(thumb); p != "" {
				rc.setMessageMedia(chatJID, msgID, ts, p)
				rc.bumpDiag("mediaThumbSaved", 1)
			}
		}
	}
	rc.mu.Lock()
	if rc.mediaSeen == nil {
		rc.mediaSeen = map[string]bool{}
	}
	key := chatJID + "|" + msgID
	if rc.mediaSeen[key] {
		rc.mu.Unlock()
		return
	}
	rc.mediaSeen[key] = true
	if rc.mediaSem == nil {
		rc.mediaSem = make(chan struct{}, 3)
	}
	sem := rc.mediaSem
	rc.mu.Unlock()
	go func() {
		sem <- struct{}{}
		defer func() { <-sem }()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		data, err := rc.cli.Download(ctx, img)
		if err != nil || len(data) < 100 || len(data) > 20*1024*1024 ||
			imageExt(data) == "" {
			rc.bumpDiag("mediaDownloadFailed", 1)
			return
		}
		if !writeMediaFile(full, data) {
			rc.bumpDiag("mediaDownloadFailed", 1)
			return
		}
		if p := existingMedia(full); p != "" {
			rc.setMessageMedia(chatJID, msgID, ts, p)
			rc.bumpDiag("mediaDownloaded", 1)
		}
	}()
}

// queueRichImageDownload fetches a Muse rich-response image (https URLs
// from imageMetadata/dynamic/unified JSON) into the local media cache.
// Tries preview, then high-res/source URLs; counts only in diag.
func (rc *realCore) queueRichImageDownload(chatJID, msgID string, ts int64, urls []string) {
	if len(urls) == 0 || rc.mediaDir == "" || msgID == "" {
		rc.bumpDiag("richMediaNoURL", 1)
		return
	}
	_ = os.MkdirAll(rc.mediaDir, 0o700)
	full := rc.mediaPathFor(chatJID, msgID, false)
	if p := existingMedia(full); p != "" {
		rc.setMessageMedia(chatJID, msgID, ts, p)
		rc.bumpDiag("richMediaCached", 1)
		return
	}
	rc.mu.Lock()
	if rc.mediaSeen == nil {
		rc.mediaSeen = map[string]bool{}
	}
	key := chatJID + "|" + msgID + "|rich"
	if rc.mediaSeen[key] {
		rc.mu.Unlock()
		return
	}
	rc.mediaSeen[key] = true
	if rc.mediaSem == nil {
		rc.mediaSem = make(chan struct{}, 3)
	}
	sem := rc.mediaSem
	// Persist first URL on the stored/merged message so a restart can
	// requeue even if this download fails or the app closes mid-flight.
	for i := range rc.messages[chatJID] {
		m := &rc.messages[chatJID][i]
		if m.ID == msgID || (m.Media == "" && strings.HasPrefix(m.Text, "📷") &&
			ts > 0 && abs64(m.TS-ts) <= 600) {
			if m.MediaURL == "" {
				m.MediaURL = urls[0]
			}
			break
		}
	}
	rc.mu.Unlock()
	rc.bumpDiag("richMediaQueued", 1)
	rc.scheduleSave()
	go func() {
		sem <- struct{}{}
		defer func() { <-sem }()
		for _, url := range urls {
			if !strings.HasPrefix(url, "https://") {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err == nil {
				req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_12_6) AppleWebKit/602.3.12")
				var resp *http.Response
				resp, err = http.DefaultClient.Do(req)
				if err == nil && resp.StatusCode == 200 {
					data, rerr := io.ReadAll(io.LimitReader(resp.Body, 20*1024*1024))
					resp.Body.Close()
					cancel()
					if rerr == nil && len(data) >= 100 && imageExt(data) != "" &&
						writeMediaFile(full, data) {
						if p := existingMedia(full); p != "" {
							rc.setMessageMedia(chatJID, msgID, ts, p)
							rc.bumpDiag("richMediaDownloaded", 1)
							return
						}
					}
					rc.bumpDiag("richMediaBadImage", 1)
					continue
				}
				if resp != nil {
					resp.Body.Close()
					rc.bumpDiag("richMediaHTTPFailed", 1)
				} else {
					rc.bumpDiag("richMediaFailed", 1)
				}
			} else {
				rc.bumpDiag("richMediaFailed", 1)
			}
			cancel()
		}
		rc.bumpDiag("richMediaAllFailed", 1)
		// Allow a later history/open_chat retry in this run.
		rc.mu.Lock()
		delete(rc.mediaSeen, key)
		rc.mu.Unlock()
	}()
}

// queueMediaForMessage: WhatsApp image proto or Muse rich image.
func (rc *realCore) queueMediaForMessage(chatJID, msgID string, ts int64, m *waE2E.Message) {
	if img := imageMessageOf(m); img != nil {
		rc.queueImageDownload(chatJID, msgID, ts, img)
		return
	}
	if urls := richImageURLs(m); len(urls) > 0 {
		rc.queueRichImageDownload(chatJID, msgID, ts, urls)
		return
	}
	// Rich/bot message whose text claims a photo but carries no URL we
	// can extract: count it (never log content) so diag proves the gap.
	if strings.HasSuffix(chatJID, "@"+types.BotServer) {
		if t := extractText(m); strings.HasPrefix(t, "📷") {
			rc.bumpDiag("richMediaNoURL", 1)
		}
	}
}

// requeueCachedRichMedia: after restart, stored MediaURLs requeue;
// bot photo-placeholder messages without any URL trigger one newest-
// history request (requestHistory skips @bot, requestHistoryNewer
// does not) so the phone resends the proto incl. unified/image URLs.
func (rc *realCore) requeueCachedRichMedia() {
	rc.mu.Lock()
	type item struct {
		jid, id, url string
		ts           int64
	}
	var items []item
	botMissing := 0
	for jid, list := range rc.messages {
		for _, m := range list {
			if m.Media != "" || !strings.HasPrefix(m.Text, "📷") {
				continue
			}
			if m.MediaURL != "" && m.ID != "" {
				items = append(items, item{jid, m.ID, m.MediaURL, m.TS})
			} else if strings.HasSuffix(jid, "@"+types.BotServer) {
				botMissing++
			}
		}
	}
	rc.mu.Unlock()
	for _, it := range items {
		rc.queueRichImageDownload(it.jid, it.id, it.ts, []string{it.url})
	}
	if len(items) > 0 {
		rc.bumpDiag("richMediaRequeued", int64(len(items)))
	}
	if botMissing > 0 {
		rc.bumpDiag("botMediaMissingURL", int64(botMissing))
		rc.requestHistoryNewer(types.MuseJID)
	}
}

// setMessageMedia attaches a cached image path to a stored message and
// refreshes the open conversation if it is the selected chat. History
// variants can carry a different message ID than the cached bubble
// (dedupe merged them), so fall back to the closest photo-placeholder
// message by timestamp instead of dropping the thumbnail.
func (rc *realCore) setMessageMedia(chatJID, msgID string, ts int64, path string) {
	rc.mu.Lock()
	changed := false
	fallback := false
	idx := -1
	for i := range rc.messages[chatJID] {
		if rc.messages[chatJID][i].ID == msgID {
			idx = i
			break
		}
	}
	if idx < 0 && ts > 0 {
		best := int64(1 << 62)
		for i := range rc.messages[chatJID] {
			m := rc.messages[chatJID][i]
			if m.Media == "" && strings.HasPrefix(m.Text, "📷") {
				if d := abs64(m.TS - ts); d <= 600 && d < best {
					best = d
					idx = i
				}
			}
		}
		fallback = idx >= 0
	}
	if idx >= 0 && rc.messages[chatJID][idx].Media != path {
		rc.messages[chatJID][idx].Media = path
		rc.messages[chatJID][idx].MediaKind = "image"
		changed = true
	}
	selected := rc.selectedJID
	msgs := append([]Msg(nil), rc.messages[chatJID]...)
	rc.mu.Unlock()
	if fallback && changed {
		rc.bumpDiag("mediaAttachedFallback", 1)
	}
	if !changed {
		return
	}
	rc.scheduleSave()
	if selected == chatJID {
		sortMsgs(msgs)
		emit(Event{Type: "messages", JID: chatJID, Messages: rc.decorateMsgs(msgs)})
	}
}

// fetchAvatars downloads profile-picture previews for the most recent
// chats into a local 0600 cache; GUI falls back to gradient initials.
// Counts only in diag, never URLs or JIDs.
func (rc *realCore) fetchAvatars() { rc.fetchAvatarsMaxAge(7*24*time.Hour, 0) }

// fetchAvatarsMaxAge re-checks profile pictures older than maxAge.
// Concurrent runs are coalesced and refresh-triggered runs are throttled
// (throttleSeconds) so hammering the refresh button cannot flood WhatsApp.
func (rc *realCore) fetchAvatarsMaxAge(maxAge time.Duration, throttleSeconds int64) {
	if rc.avatarDir == "" || rc.cli == nil {
		return
	}
	rc.mu.Lock()
	if rc.avatarFetching ||
		(throttleSeconds > 0 && time.Now().Unix()-rc.lastAvatarAt < throttleSeconds) {
		rc.mu.Unlock()
		rc.bumpDiag("avatarRefreshThrottled", 1)
		return
	}
	rc.avatarFetching = true
	rc.lastAvatarAt = time.Now().Unix()
	rc.mu.Unlock()
	defer func() {
		rc.mu.Lock()
		rc.avatarFetching = false
		rc.mu.Unlock()
	}()
	_ = os.MkdirAll(rc.avatarDir, 0o700)
	rc.mu.Lock()
	list := make([]Chat, 0, len(rc.chats))
	for _, c := range rc.chats {
		list = append(list, *c)
	}
	rc.mu.Unlock()
	sortChats(list)
	if len(list) > 80 {
		list = list[:80]
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, c := range list {
		if c.Bot || strings.HasSuffix(c.JID, "@newsletter") {
			continue
		}
		jid, err := validateRecipient(c.JID)
		if err != nil {
			continue
		}
		sum := sha256.Sum256([]byte(c.JID))
		path := filepath.Join(rc.avatarDir, hex.EncodeToString(sum[:8])+"-v2.jpg")
		if st, err := os.Stat(path); err == nil && time.Since(st.ModTime()) < maxAge {
			if c.Avatar != path {
				rc.upsertChat(Chat{JID: c.JID, Avatar: path, TS: c.TS})
			}
			rc.bumpDiag("avatarCached", 1)
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(jid types.JID, jidStr, path string, ts int64) {
			defer wg.Done()
			defer func() { <-sem }()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			info, err := rc.cli.GetProfilePictureInfo(ctx, jid,
				&whatsmeow.GetProfilePictureParams{Preview: false})
			if err != nil || info == nil || info.URL == "" {
				rc.bumpDiag("avatarFailed", 1)
				return
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL, nil)
			if err != nil {
				rc.bumpDiag("avatarFailed", 1)
				return
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil || resp.StatusCode != 200 {
				if resp != nil {
					resp.Body.Close()
				}
				rc.bumpDiag("avatarFailed", 1)
				return
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
			if err != nil || len(data) < 500 || data[0] != 0xff || data[1] != 0xd8 {
				rc.bumpDiag("avatarFailed", 1)
				return
			}
			tmp := path + ".tmp"
			if os.WriteFile(tmp, data, 0o600) != nil || os.Rename(tmp, path) != nil {
				rc.bumpDiag("avatarFailed", 1)
				return
			}
			_ = os.Chmod(path, 0o600)
			rc.upsertChat(Chat{JID: jidStr, Avatar: path, TS: ts})
			rc.bumpDiag("avatarFetched", 1)
			rc.emitChatsSoon()
			rc.scheduleSave()
		}(jid, c.JID, path, c.TS)
	}
	wg.Wait()
	rc.emitChats()
	rc.scheduleSave()
}

// applyChatSettings reads persisted pin/archive/mute state from
// sqlstore (written by app-state sync) for every known chat.
func (rc *realCore) applyChatSettings(ctx context.Context) {
	if rc.cli.Store.ChatSettings == nil {
		return
	}
	rc.mu.Lock()
	jids := make([]string, 0, len(rc.chats))
	for jid := range rc.chats {
		jids = append(jids, jid)
	}
	rc.mu.Unlock()
	n := 0
	for _, jidStr := range jids {
		jid, err := validateRecipient(jidStr)
		if err != nil {
			continue
		}
		st, err := rc.cli.Store.ChatSettings.GetChatSettings(ctx, jid)
		if err != nil || !st.Found {
			continue
		}
		rc.mu.Lock()
		if c, ok := rc.chats[jidStr]; ok {
			c.Known = true
			c.Pinned = st.Pinned
			c.Archived = st.Archived
			if !st.MutedUntil.IsZero() {
				c.MutedUntil = st.MutedUntil.Unix()
			}
			n++
		}
		rc.mu.Unlock()
	}
	rc.bumpDiag("chatSettingsApplied", int64(n))
}

// refreshChats is the user's manual refresh (button / Cmd-R): full app-state
// sync (pin/archive/mute/read + activity anchors), chat-settings and
// LID-canon rebuild, chat-list reload, on-demand history for the open
// chat with its real anchor, recent-conversations request, and a
// throttled avatar re-check. It never re-pairs, never sends a chat
// message and never calls; history/app-state merges go through the
// existing dedupe (message ID + semantic), so no duplicates, and the
// cache/session/order are preserved (activity only moves forward).
func (rc *realCore) refreshChats(selected string) {
	now := time.Now().Unix()
	rc.mu.Lock()
	if rc.refreshing {
		rc.mu.Unlock()
		emit(Event{Type: "refresh", State: "refreshing", Text: "refreshing…"})
		return
	}
	if now-rc.lastRefreshAt < 10 {
		rc.mu.Unlock()
		rc.bumpDiag("refreshThrottled", 1)
		emit(Event{Type: "refresh", State: "done",
			Text: "net ververst " + time.Now().Format("15:04:05")})
		return
	}
	rc.refreshing = true
	rc.refreshCancel = false
	rc.lastRefreshAt = now
	rc.mu.Unlock()
	rc.bumpDiag("refreshStarted", 1)
	emit(Event{Type: "refresh", State: "refreshing", Text: "refreshing…"})
	finish := func(state, text string) {
		rc.mu.Lock()
		rc.refreshing = false
		rc.mu.Unlock()
		if state == "done" {
			rc.bumpDiag("refreshDone", 1)
		} else if state == "cancelled" {
			rc.bumpDiag("refreshCancelled", 1)
		} else {
			rc.bumpDiag("refreshFailed", 1)
		}
		rc.writeDiag()
		emit(Event{Type: "refresh", State: state, Text: text})
	}
	if rc.cli == nil || rc.cli.Store == nil || rc.cli.Store.ID == nil {
		finish("error", "verversen mislukt: nog niet gekoppeld")
		return
	}
	chatsBefore, msgsBefore := rc.countsSnapshot()
	histBefore := rc.diagCount("historySyncEvents")
	addedBefore := rc.diagCount("historySyncMsg_added")
	updatedBefore := rc.diagCount("historySyncMsg_updated")
	newestBefore := rc.newestMsgTS()
	fullErrBefore := rc.diagKindCount("fullHistoryResponse-ERROR_REQUEST_ON_NON_SMB_PRIMARY")
	rc.setDiag("refreshChatsBefore", int64(chatsBefore))
	rc.setDiag("refreshMsgsBefore", int64(msgsBefore))
	if !rc.cli.IsConnected() {
		rc.bumpDiag("refreshReconnect", 1)
		if err := rc.cli.Connect(); err != nil {
			finish("error", "verversen mislukt: opnieuw verbinden faalde")
			return
		}
		// Give the socket a moment to deliver the offline queue.
		time.Sleep(3 * time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	ok, failed := 0, 0
	for _, name := range appstate.AllPatchNames {
		if err := rc.cli.FetchAppState(ctx, name, true, false); err == nil {
			ok++
		} else {
			failed++
		}
	}
	rc.bumpDiag("refreshAppStateOk", int64(ok))
	rc.bumpDiag("refreshAppStateFailed", int64(failed))
	rc.applyChatSettings(ctx)
	// New chats: contacts from store (kept fresh by app-state/contact
	// sync) and joined groups straight from the server.
	rc.seedChat(types.MuseJID, "Muse", rc.lastMsgTS(types.MuseJID.String()))
	if rc.cli.Store.Contacts != nil {
		if contacts, err := rc.cli.Store.Contacts.GetAllContacts(ctx); err == nil {
			for jid, info := range contacts {
				name := info.FullName
				if name == "" {
					name = info.FirstName
				}
				if name == "" {
					name = info.PushName
				}
				if name == "" {
					continue
				}
				if isSMU8Name(name) {
					rc.learnMuseVariant(jid) // guarded
					if rc.isMuseVariantJID(jid) {
						name = "Muse"
					}
				}
				rc.mu.Lock()
				rc.names[jid.ToNonAD().String()] = name
				rc.mu.Unlock()
				rc.seedChat(jid, name, 0)
			}
			rc.bumpDiag("refreshSeedContacts", int64(len(contacts)))
		}
	}
	if groups, err := rc.cli.GetJoinedGroups(ctx); err == nil {
		for _, g := range groups {
			rc.seedChat(g.JID, g.Name, 0)
		}
		rc.bumpDiag("refreshSeedGroups", int64(len(groups)))
	} else {
		rc.bumpDiag("refreshGroupsFailed", 1)
	}
	rc.buildCanonMap(ctx)
	rc.mergeDuplicateChats()
	go rc.announcePresence()
	go rc.fetchMuseStatus()
	// Open chat: re-emit current messages immediately (rendered, deduped)
	// and ask the phone for on-demand history with the real anchor.
	if strings.TrimSpace(selected) != "" {
		if jid, err := validateRecipient(selected); err == nil {
			jid = rc.canonJID(jid)
			rc.mu.Lock()
			rc.selectedJID = jid.String()
			msgs := append([]Msg(nil), rc.messages[jid.String()]...)
			rc.mu.Unlock()
			sortMsgs(msgs)
			emit(Event{Type: "messages", JID: jid.String(),
				Messages: rc.decorateMsgs(msgs)})
			rc.requestHistoryNewer(jid)
		}
	}
	rc.requestRecentConversationsForce(true)
	rc.requestFullHistory() // throttled 10 min; phone may refuse, see feedback
	// Fetch newest messages: chats the phone says are ahead of our
	// cache first (app-state timestamp/anchor vs cached messages),
	// then the most recently active chats. Staggered, cancellable.
	missBefore, maxLag, missJIDs := rc.missingNewerChats()
	rc.setDiag("refreshMissingBefore", int64(missBefore))
	rc.setDiag("refreshMissingMaxLagSec", maxLag)
	rc.mu.Lock()
	type cand struct {
		jid string
		ts  int64
	}
	var recent []cand
	for jid, c := range rc.chats {
		if !c.Archived && c.TS > 0 {
			recent = append(recent, cand{jid, c.TS})
		}
	}
	rc.mu.Unlock()
	sort.Slice(recent, func(i, j int) bool { return recent[i].ts > recent[j].ts })
	seenCand := map[string]bool{}
	var candJIDs []string
	for _, jid := range missJIDs {
		if !seenCand[jid] {
			seenCand[jid] = true
			candJIDs = append(candJIDs, jid)
		}
	}
	for _, cd := range recent {
		if !seenCand[cd.jid] {
			seenCand[cd.jid] = true
			candJIDs = append(candJIDs, cd.jid)
		}
	}
	if len(candJIDs) > 24 {
		candJIDs = candJIDs[:24]
	}
	rc.bumpDiag("refreshHistoryCandidates", int64(len(candJIDs)))
	for _, jidStr := range candJIDs {
		if rc.refreshCancelled() {
			break
		}
		if jid, err := validateRecipient(jidStr); err == nil {
			rc.requestHistoryNewer(jid)
		}
		time.Sleep(300 * time.Millisecond)
	}
	rc.emitChats()
	// Wait for the phone's history-sync answers to actually merge
	// (async events), instead of declaring success immediately.
	deadline := time.Now().Add(12 * time.Second)
	lastHist := rc.diagCount("historySyncEvents")
	quietSince := time.Now()
	for time.Now().Before(deadline) && !rc.refreshCancelled() {
		time.Sleep(500 * time.Millisecond)
		h := rc.diagCount("historySyncEvents")
		if h != lastHist {
			lastHist = h
			quietSince = time.Now()
		} else if h > histBefore && time.Since(quietSince) > 2*time.Second {
			break
		}
	}
	chatsAfter, msgsAfter := rc.countsSnapshot()
	histAfter := rc.diagCount("historySyncEvents")
	rc.setDiag("refreshChatsAfter", int64(chatsAfter))
	rc.setDiag("refreshMsgsAfter", int64(msgsAfter))
	rc.setDiag("refreshHistEventsDelta", histAfter-histBefore)
	rc.emitChats()
	if strings.TrimSpace(selected) != "" {
		if jid, err := validateRecipient(selected); err == nil {
			jid = rc.canonJID(jid)
			rc.mu.Lock()
			msgs := append([]Msg(nil), rc.messages[jid.String()]...)
			rc.mu.Unlock()
			sortMsgs(msgs)
			emit(Event{Type: "messages", JID: jid.String(),
				Messages: rc.decorateMsgs(msgs)})
		}
	}
	rc.scheduleSave()
	go rc.fetchAvatarsMaxAge(time.Hour, 300)
	if ok == 0 && failed > 0 {
		finish("error", "verversen mislukt: app-state sync faalde")
		return
	}
	dChats := chatsAfter - chatsBefore
	rc.setDiag("refreshMsgsTotalDelta", int64(msgsAfter-msgsBefore))
	addedDelta := rc.diagCount("historySyncMsg_added") - addedBefore
	updatedDelta := rc.diagCount("historySyncMsg_updated") - updatedBefore
	missAfter, _, _ := rc.missingNewerChats()
	rc.setDiag("refreshAddedDelta", addedDelta)
	rc.setDiag("refreshUpdatedDelta", updatedDelta)
	rc.setDiag("refreshMissingAfter", int64(missAfter))
	rc.setDiag("refreshNewestDeltaSec", rc.newestMsgTS()-newestBefore)
	switch {
	case rc.refreshCancelled():
		finish("cancelled", "refresh stopped")
	case addedDelta > 0 || dChats > 0:
		// Total can stay flat: per-chat cache cap evicts oldest.
		msg := fmt.Sprintf("updated %s · +%d messages fetched, +%d chats",
			time.Now().Format("15:04:05"), addedDelta, dChats)
		if missAfter > 0 {
			msg += fmt.Sprintf(" · %d chats nog achter", missAfter)
		}
		finish("done", msg)
	case missAfter > 0:
		finish("error", fmt.Sprintf("telefoon gaf niet alles vrij · %d chats lopen nog achter",
			missAfter))
	case histAfter > histBefore:
		finish("done", "bijgewerkt "+time.Now().Format("15:04:05")+
			" · telefoon antwoordde, cache was al bij")
	case rc.diagKindCount("fullHistoryResponse-ERROR_REQUEST_ON_NON_SMB_PRIMARY") > fullErrBefore:
		finish("error", "telefoon weigert volledige history voor dit apparaat")
	default:
		finish("error", "geen antwoord van telefoon · probeer opnieuw")
	}
}

func (rc *realCore) seedFromStoreAndAppState() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rc.seedChat(types.MuseJID, "Muse", rc.lastMsgTS(types.MuseJID.String()))
	if rc.cli.Store.Contacts != nil {
		if contacts, err := rc.cli.Store.Contacts.GetAllContacts(ctx); err == nil {
			n := 0
			for jid, info := range contacts {
				name := info.FullName
				if name == "" {
					name = info.FirstName
				}
				if name == "" {
					name = info.PushName
				}
				if name == "" {
					name = info.BusinessName
				}
				if name == "" {
					continue
				}
				if isSMU8Name(name) {
					rc.learnMuseVariant(jid) // guarded
					if rc.isMuseVariantJID(jid) {
						name = "Muse"
					}
				}
				rc.mu.Lock()
				rc.names[jid.ToNonAD().String()] = name
				rc.mu.Unlock()
				rc.seedChat(jid, name, 0)
				n++
			}
			rc.bumpDiag("seedContacts", int64(n))
		}
	}
	if groups, err := rc.cli.GetJoinedGroups(ctx); err == nil {
		for _, g := range groups {
			// Group creation time is not last activity; unknown = 0.
			rc.seedChat(g.JID, g.Name, 0)
		}
		rc.bumpDiag("seedGroups", int64(len(groups)))
	}
	rc.buildCanonMap(ctx)
	// Full app-state sync once per run: incremental sync only emits
	// new mutations, but chat order needs every pin/archive/mute/
	// mark-read mutation with its MessageRange last-message timestamp
	// and anchor. Also ensures WASA secret is present.
	for _, name := range appstate.AllPatchNames {
		if err := rc.cli.FetchAppState(ctx, name, true, false); err == nil {
			rc.bumpDiag("appStateFullSync", 1)
		} else {
			rc.bumpDiag("appStateFullSyncFailed", 1)
		}
	}
	rc.applyChatSettings(ctx)
	rc.buildCanonMap(ctx)
	rc.mergeDuplicateChats()
	rc.ensureWASA()
	rc.fetchMuseStatus()
	rc.emitChats()
	rc.scheduleSave()
	rc.writeDiag()
	go rc.fetchAvatars()
	rc.requestRecentConversations()
	rc.requestFullHistory()
	// Prefetch messages for the most recent empty chats that have a
	// real anchor (from app-state/history), staggered so the phone
	// is not flooded with peer requests at once.
	rc.mu.Lock()
	type cand struct {
		jid string
		ts  int64
	}
	var cands []cand
	for jid, c := range rc.chats {
		if !c.Bot && c.TS > 0 && c.LastMsgID != "" &&
			len(rc.messages[jid]) == 0 {
			cands = append(cands, cand{jid, c.TS})
		}
	}
	rc.mu.Unlock()
	sort.Slice(cands, func(i, j int) bool { return cands[i].ts > cands[j].ts })
	if len(cands) > 40 {
		cands = cands[:40]
	}
	rc.bumpDiag("historyPrefetchCandidates", int64(len(cands)))
	go func() {
		for _, cd := range cands {
			if jid, err := validateRecipient(cd.jid); err == nil {
				rc.requestHistory(jid)
			}
			time.Sleep(2 * time.Second)
		}
	}()
}

func (rc *realCore) handleHistorySync(evt *events.HistorySync) {
	data := evt.Data
	if data == nil {
		return
	}
	rc.mu.Lock()
	for _, pn := range data.GetPushnames() {
		if pn.GetID() != "" && pn.GetPushname() != "" {
			name := pn.GetPushname()
			if jid, err := types.ParseJID(pn.GetID()); err == nil &&
				rc.isMuseVariantJID(jid) {
				name = "Muse"
			}
			rc.names[pn.GetID()] = name
		}
	}
	rc.mu.Unlock()
	for _, pn := range data.GetPushnames() {
		if isSMU8Name(pn.GetPushname()) {
			if jid, err := types.ParseJID(pn.GetID()); err == nil {
				rc.learnMuseVariant(jid)
			}
		}
	}
	for _, conv := range data.GetConversations() {
		rawID := conv.GetID()
		jid, err := validateRecipient(rawID)
		if err != nil {
			continue // status broadcast etc.: skip, never rewrite
		}
		name := conv.GetName()
		if name == "" {
			name = conv.GetDisplayName()
		}
		if isSMU8Name(name) {
			rc.learnMuseVariant(jid)
		}
		jid = rc.canonJID(jid)
		jidStr := jid.String()
		name = rc.displayName(jid, name)
		var preview string
		var lastTS int64
		msgs := conv.GetMessages()
		// History batches are NOT reliably ordered; sort chronologically.
		sort.SliceStable(msgs, func(i, j int) bool {
			return msgs[i].GetMessage().GetMessageTimestamp() <
				msgs[j].GetMessage().GetMessageTimestamp()
		})
		start := 0
		if len(msgs) > 120 {
			start = len(msgs) - 120
		}
		var nAdded, nUpdated, nDup int64
		for _, hm := range msgs[start:] {
			wm := hm.GetMessage()
			if wm == nil {
				continue
			}
			text := extractText(wm.GetMessage())
			ts := int64(wm.GetMessageTimestamp())
			if ts > lastTS {
				lastTS = ts
			}
			if text == "" {
				continue
			}
			msgID := wm.GetKey().GetID()
			rEmoji, rTarget := reactionInfo(wm.GetMessage())
			res := rc.addMessage(Msg{
				ReactEmoji: rEmoji, ReactTo: rTarget,
				JID:      jidStr,
				Text:     text,
				Time:     fmtTime(ts),
				TS:       ts,
				Outgoing: wm.GetKey().GetFromMe(),
				Sender:   wm.GetParticipant(),
				ID:       msgID,
			})
			switch res {
			case "added":
				nAdded++
			case "updated":
				nUpdated++
			default:
				nDup++
			}
			rc.queueMediaForMessage(jidStr, msgID, ts, wm.GetMessage())
			if ts >= lastTS || preview == "" {
				preview = text
			}
		}
		if nAdded > 0 {
			rc.bumpDiag("historySyncMsg_added", nAdded)
		}
		if nUpdated > 0 {
			rc.bumpDiag("historySyncMsg_updated", nUpdated)
		}
		if nDup > 0 {
			rc.bumpDiag("historySyncMsg_duplicate", nDup)
		}
		if lastTS == 0 {
			lastTS = int64(conv.GetConversationTimestamp())
			if lastTS == 0 {
				lastTS = int64(conv.GetLastMsgTimestamp())
			}
		}
		var lastID string
		var lastFromMe bool
		if n := len(msgs); n > 0 {
			wm := msgs[n-1].GetMessage()
			lastID = wm.GetKey().GetID()
			lastFromMe = wm.GetKey().GetFromMe()
		}
		rc.upsertChat(Chat{
			JID: jidStr, Name: name, Preview: preview,
			TS:     lastTS,
			Unread: int(conv.GetUnreadCount()), UnreadSet: true,
			Bot:       jid.IsBot(),
			LastMsgID: lastID, LastMsgFromMe: lastFromMe,
		})
		rc.mu.Lock()
		if c, ok := rc.chats[jidStr]; ok {
			if conv.Pinned != nil {
				c.Pinned = conv.GetPinned() > 0
				c.PinOrder = int64(conv.GetPinned())
			}
			if conv.Archived != nil {
				c.Archived = conv.GetArchived()
			}
			if conv.MuteEndTime != nil {
				c.MutedUntil = int64(conv.GetMuteEndTime())
			}
		}
		rc.mu.Unlock()
	}
	rc.bumpDiag("historySyncEvents", 1)
	rc.bumpKind("historySync-" + data.GetSyncType().String())
	rc.scheduleSave()
	rc.emitChatsSoon()
	// Refresh the open conversation if this sync carried its messages
	// (GUI ignores events for non-selected chats).
	for _, conv := range data.GetConversations() {
		jid, err := validateRecipient(conv.GetID())
		if err != nil {
			continue
		}
		jid = rc.canonJID(jid)
		rc.mu.Lock()
		msgs := append([]Msg(nil), rc.messages[jid.String()]...)
		rc.mu.Unlock()
		if len(msgs) > 0 {
			sortMsgs(msgs)
			emit(Event{Type: "messages", JID: jid.String(), Messages: rc.decorateMsgs(msgs)})
		}
	}
	emit(Event{Type: "status", State: "history-synced"})
}

func (rc *realCore) handleEvent(raw any) {
	switch evt := raw.(type) {
	case *events.Connected:
		emit(Event{Type: "status", State: "connected"})
		rc.emitChats()
		go func() {
			// Announce + subscribe immediately (before the slow seeding /
			// app-state fetch), then keep presence fresh: WhatsApp only
			// delivers chatstate stanzas to devices it sees as available.
			rc.announcePresence()
			rc.presenceOnce.Do(func() {
				go func() {
					t := time.NewTicker(3 * time.Minute)
					defer t.Stop()
					for range t.C {
						rc.announcePresence()
					}
				}()
			})
			rc.seedFromStoreAndAppState()
			rc.requeueCachedRichMedia()
		}()
	case *events.Disconnected:
		emit(Event{Type: "status", State: "disconnected"})
	case *events.PairSuccess:
		emit(Event{Type: "status", State: "paired"})
	case *events.LoggedOut:
		emit(Event{Type: "status", State: "logged-out",
			Error: "uitgelogd op telefoon; koppel opnieuw"})
	case *events.HistorySync:
		rc.handleHistorySync(evt)
	case *events.Message:
		chatJID := evt.Info.Chat.ToNonAD()
		if isSMU8Name(evt.Info.PushName) {
			rc.learnMuseVariant(chatJID)
			rc.learnMuseVariant(evt.Info.Sender.ToNonAD())
		}
		// Chat identity decides the conversation, never the sender:
		// a message from another number/bot in its own chat (or a
		// group) must not be rerouted into the Muse chat.
		chatJID = rc.canonJID(chatJID)
		kind := messageKind(evt.Message)
		rc.bumpKind(kind)
		if pm := evt.Message.GetProtocolMessage(); pm != nil {
			rc.bumpKind("protocol-" + pm.GetType().String())
			if resp := pm.GetPeerDataOperationRequestResponseMessage(); resp != nil {
				rc.bumpKind("peerResponseType-" + resp.GetPeerDataOperationRequestType().String())
				for _, res := range resp.GetPeerDataOperationResult() {
					if fh := res.GetFullHistorySyncOnDemandRequestResponse(); fh != nil {
						rc.bumpKind("fullHistoryResponse-" + fh.GetResponseCode().String())
					}
				}
			}
		}
		botIncoming := chatJID == types.MuseJID && !evt.Info.IsFromMe
		if botIncoming {
			status := extractBotStatus(evt.Message)
			if status != "" {
				rc.bumpDiag("botStatusSeen", 1)
				emit(Event{Type: "bot_status", JID: chatJID.String(), Text: status})
				rc.botActivity("status")
			} else {
				rc.bumpDiag("botStatusEmpty", 1)
			}
		}
		text := extractText(evt.Message)
		var decMsg *waE2E.Message
		if evt.Message.GetSecretEncryptedMessage() != nil && (text == "" || strings.HasPrefix(text, "📷")) {
			if dec, err := rc.cli.DecryptSecretEncryptedMessage(context.Background(), evt); err == nil {
				decMsg = dec
				if text == "" {
					text = extractText(dec)
				}
				if botIncoming {
					if status := extractBotStatus(dec); status != "" {
						rc.bumpDiag("botStatusSeenDecrypted", 1)
						emit(Event{Type: "bot_status", JID: chatJID.String(), Text: status})
					}
				}
				rc.bumpDiag("secretDecrypted", 1)
			} else {
				rc.bumpDiag("secretDecryptFailed", 1)
			}
		}
		if text == "" {
			rc.bumpDiag("messageDroppedEmpty", 1)
			if botIncoming {
				// Streaming precursor / bot protocol traffic: Muse is
				// working, even though there is no bubble to render yet.
				rc.botActivity(kind)
			}
			return
		}
		ts := evt.Info.Timestamp.Unix()
		if evt.Info.PushName != "" && !evt.Info.IsFromMe {
			push := evt.Info.PushName
			if isSMU8Name(push) && rc.isMuseVariantJID(evt.Info.Sender.ToNonAD()) {
				push = "Muse"
			}
			rc.mu.Lock()
			if rc.names[evt.Info.Sender.ToNonAD().String()] == "" ||
				isSMU8Name(rc.names[evt.Info.Sender.ToNonAD().String()]) {
				rc.names[evt.Info.Sender.ToNonAD().String()] = push
			}
			rc.mu.Unlock()
		}
		rEmoji, rTarget := reactionInfo(evt.Message)
		m := Msg{
			ReactEmoji: rEmoji, ReactTo: rTarget,
			JID: chatJID.String(), Text: text, Time: fmtTime(ts), TS: ts,
			Outgoing: evt.Info.IsFromMe, Sender: evt.Info.Sender.String(),
			SenderName: rc.senderDisplayName(evt.Info.Sender.String(), evt.Info.PushName),
			ID:         evt.Info.ID,
		}
		addStatus := rc.addMessage(m)
		if imageMessageOf(evt.Message) != nil || len(richImageURLs(evt.Message)) > 0 || decMsg != nil || strings.HasPrefix(text, "📷") {
			rc.queueMediaForMessage(m.JID, m.ID, ts, evt.Message)
			if decMsg != nil {
				rc.queueMediaForMessage(m.JID, m.ID, ts, decMsg)
			}
			// Thumbnail may already be attached synchronously.
			rc.mu.Lock()
			for _, sm := range rc.messages[m.JID] {
				if sm.ID == m.ID {
					m.Media, m.MediaKind = sm.Media, sm.MediaKind
				}
			}
			rc.mu.Unlock()
		}
		rc.bumpDiag("liveMessage_"+addStatus, 1)
		if botIncoming {
			if addStatus == "updated" || kind == "rich-response" || kind == "edited" || kind == "secret-encrypted" {
				rc.botActivity(kind)
			}
			rc.botActivitySettle()
		}
		name := rc.displayName(chatJID, evt.Info.PushName)
		rc.mu.Lock()
		unread := 0
		if old, ok := rc.chats[m.JID]; ok {
			unread = old.Unread
			if old.Name != "" {
				name = old.Name
			}
		}
		rc.mu.Unlock()
		rc.mu.Lock()
		selected := rc.selectedJID
		rc.mu.Unlock()
		if !evt.Info.IsFromMe && m.JID != selected {
			unread++
		}
		if m.JID == selected {
			unread = 0
		}
		rc.upsertChat(Chat{
			JID: m.JID, Name: name, Preview: text, TS: ts,
			Unread: unread, UnreadSet: true, Bot: chatJID.IsBot(),
			LastMsgID: m.ID, LastMsgFromMe: m.Outgoing,
		})
		if chatJID == types.MuseJID {
			rc.emitChats() // ensure GUI selects Muse before live bubble arrives
		} else {
			rc.emitChatsSoon()
		}
		if addStatus == "updated" {
			rc.mu.Lock()
			msgs := append([]Msg(nil), rc.messages[m.JID]...)
			rc.mu.Unlock()
			sortMsgs(msgs)
			emit(Event{Type: "messages", JID: m.JID, Messages: rc.decorateMsgs(msgs)})
		} else if addStatus == "added" {
			emit(Event{Type: "message", JID: m.JID, Text: text, Outgoing: m.Outgoing, Sender: m.Sender, SenderName: m.SenderName, TS: ts, ID: m.ID, Media: m.Media, MediaKind: m.MediaKind})
		}
		rc.scheduleSave()
		rc.writeDiag()
	case *events.ChatPresence:
		chatJID := evt.Chat.ToNonAD()
		chatJID = rc.canonJID(chatJID)
		rc.bumpDiag("chatPresence_"+string(evt.State), 1)
		if chatJID == types.MuseJID {
			// Real composing/paused stanza from WhatsApp: best evidence.
			rc.setPeerTyping(evt.State == types.ChatPresenceComposing, "chatstate")
		} else {
			emit(Event{Type: "presence", JID: chatJID.String(),
				State: string(evt.State)})
		}
	case *events.Contact:
		if evt.Action != nil {
			name := evt.Action.GetFullName()
			if name == "" {
				name = evt.Action.GetFirstName()
			}
			rc.seedChat(evt.JID, name, 0)
		}
	case *events.LIDContact:
		if evt.Action != nil {
			name := evt.Action.GetFullName()
			if name == "" {
				name = evt.Action.GetFirstName()
			}
			rc.seedChat(evt.JID, name, 0)
		}
	case *events.Archive:
		rc.seedChat(evt.JID, "", 0)
		if evt.Action != nil {
			rc.appStateActivity(evt.JID, evt.Action.GetMessageRange())
			canon := rc.canonJID(evt.JID).String()
			rc.mu.Lock()
			if c, ok := rc.chats[canon]; ok {
				c.Known = true
				c.Archived = evt.Action.GetArchived()
			}
			rc.mu.Unlock()
		}
		rc.bumpDiag("appStateArchive", 1)
		rc.emitChatsSoon()
		rc.scheduleSave()
	case *events.Pin:
		rc.seedChat(evt.JID, "", 0)
		canon := rc.canonJID(evt.JID).String()
		rc.mu.Lock()
		if c, ok := rc.chats[canon]; ok && evt.Action != nil {
			c.Known = true
			c.Pinned = evt.Action.GetPinned()
			if !c.Pinned {
				c.PinOrder = 0
			}
		}
		rc.mu.Unlock()
		rc.bumpDiag("appStatePin", 1)
		rc.emitChatsSoon()
		rc.scheduleSave()
	case *events.Mute:
		rc.seedChat(evt.JID, "", 0)
		if evt.Action != nil {
			canon := rc.canonJID(evt.JID).String()
			rc.mu.Lock()
			if c, ok := rc.chats[canon]; ok {
				c.Known = true
				if evt.Action.GetMuted() {
					c.MutedUntil = evt.Action.GetMuteEndTimestamp()
				} else {
					c.MutedUntil = 0
				}
			}
			rc.mu.Unlock()
		}
		rc.bumpDiag("appStateMute", 1)
		rc.scheduleSave()
	case *events.MarkChatAsRead:
		rc.seedChat(evt.JID, "", 0)
		if evt.Action != nil {
			rc.appStateActivity(evt.JID, evt.Action.GetMessageRange())
			if evt.Action.GetRead() {
				canon := rc.canonJID(evt.JID).String()
				rc.mu.Lock()
				if c, ok := rc.chats[canon]; ok {
					c.Known = true
					c.Unread = 0
				}
				rc.mu.Unlock()
			}
		}
		rc.bumpDiag("appStateMarkRead", 1)
		rc.emitChatsSoon()
		rc.scheduleSave()
	case *events.ClearChat:
		rc.seedChat(evt.JID, "", 0)
		rc.bumpDiag("appStateClear", 1)
	case *events.DeleteChat:
		canon := rc.canonJID(evt.JID).String()
		rc.mu.Lock()
		delete(rc.chats, canon)
		rc.mu.Unlock()
		rc.bumpDiag("appStateDelete", 1)
		rc.emitChatsSoon()
		rc.scheduleSave()
	case *events.Star:
		rc.seedChat(evt.ChatJID, "", 0)
	case *events.UndecryptableMessage:
		rc.bumpDiag("undecryptable", 1)
		if rc.isMuseVariantJID(evt.Info.Chat.ToNonAD()) && !evt.Info.IsFromMe {
			rc.botActivity("undecryptable")
		}
		// No placeholder bubble; a later decrypted/history copy renders once.
	case *events.Presence:
		if rc.isMuseVariantJID(evt.From.ToNonAD()) {
			rc.mu.Lock()
			rc.peerOnline = !evt.Unavailable
			if !evt.LastSeen.IsZero() {
				rc.peerLastSeen = evt.LastSeen.Unix()
			}
			rc.mu.Unlock()
			rc.bumpDiag("presenceEvent", 1)
			rc.emitPeerStatus()
		}
	case *events.UserAbout:
		if rc.isMuseVariantJID(evt.JID.ToNonAD()) {
			rc.mu.Lock()
			rc.peerAbout = strings.TrimSpace(evt.Status)
			rc.mu.Unlock()
			rc.bumpDiag("aboutEvent", 1)
			rc.emitPeerStatus()
		}
	case *events.Receipt:
		// Delivery/read receipts: no GUI action yet.
	}
}

// ensureWASA: Muse (@bot) messages must be WASA-encrypted with a root
// secret delivered via app-state sync. Older hypermeow sent plain bot
// messages: server accepted (single check, synced to phone) but Muse
// could not read them. Fetch app state (full sync once if secret absent)
// so SendMessage can encrypt correctly. Secret itself is never logged.
func (rc *realCore) ensureWASA() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	has := func() bool {
		if rc.cli.Store.ChatSettings == nil {
			return false
		}
		id, err := rc.cli.Store.ChatSettings.GetWASARootSecretID(ctx, types.MuseJID)
		return err == nil && id != ""
	}
	if has() {
		emit(Event{Type: "status", State: "wasa-ready"})
		return
	}
	for _, name := range appstate.AllPatchNames {
		_ = rc.cli.FetchAppState(ctx, name, true, false)
		if has() {
			emit(Event{Type: "status", State: "wasa-ready"})
			return
		}
	}
	emit(Event{Type: "status", State: "wasa-missing",
		Error: "Muse-sleutel nog niet gesynchroniseerd; probeer zo opnieuw te versturen"})
}

func sessionDBPath() (string, error) {
	if p := os.Getenv("WA_SIERRA_DB"); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "Library", "Application Support", "WhatsApp Sierra")
	return filepath.Join(dir, "session.db"), nil
}

func chmod600(path string) {
	_ = os.Chmod(path, 0o600)
	_ = os.Chmod(path+"-wal", 0o600)
	_ = os.Chmod(path+"-shm", 0o600)
}

// stderrLogger is opt-in via WA_SIERRA_DEBUG=1; QR payloads are redacted.
type stderrLogger struct{ mod string }

func (l *stderrLogger) logf(level, msg string, args ...any) {
	line := fmt.Sprintf(msg, args...)
	if strings.Contains(line, "QR code") || strings.Contains(line, "2@") {
		line = "[redacted QR/pairing log]"
	}
	fmt.Fprintf(os.Stderr, "[%s %s] %s\n", l.mod, level, line)
}
func (l *stderrLogger) Errorf(m string, a ...any)   { l.logf("ERROR", m, a...) }
func (l *stderrLogger) Warnf(m string, a ...any)    { l.logf("WARN", m, a...) }
func (l *stderrLogger) Infof(m string, a ...any)    { l.logf("INFO", m, a...) }
func (l *stderrLogger) Debugf(m string, a ...any)   { l.logf("DEBUG", m, a...) }
func (l *stderrLogger) Sub(mod string) waLog.Logger { return &stderrLogger{mod: l.mod + "/" + mod} }
func coreLogger() waLog.Logger {
	if os.Getenv("WA_SIERRA_DEBUG") == "1" {
		return &stderrLogger{mod: "wacore"}
	}
	return nil
}

// attachClient (re)creates the whatsmeow + meowcaller clients for a
// device and connects. Unpaired devices go through QR pairing; the QR
// payload is emitted only over the local GUI pipe, never logged.
func (rc *realCore) attachClient(device *store.Device) error {
	cli := whatsmeow.NewClient(device, coreLogger())
	// Chat order needs every pin/archive/mark-read mutation from the
	// full app-state sync, not just incremental ones.
	cli.EmitAppStateEventsOnFullSync = true
	rc.cli = cli
	rc.calls = meowcaller.NewClient(cli)
	rc.setupCalls()
	cli.AddEventHandler(rc.handleEvent)
	if device.ID != nil {
		rc.seedChat(types.MuseJID, "Muse", rc.lastMsgTS(types.MuseJID.String()))
		emit(Event{Type: "status", State: "connecting"})
		return cli.Connect()
	}
	emit(Event{Type: "status", State: "pairing"})
	qrChan, err := cli.GetQRChannel(context.Background())
	if err != nil {
		return err
	}
	if err := cli.Connect(); err != nil {
		return err
	}
	go func() {
		for item := range qrChan {
			switch item.Event {
			case whatsmeow.QRChannelEventCode:
				emit(Event{Type: "qr", QR: item.Code})
			case "success":
				emit(Event{Type: "status", State: "paired"})
			case "timeout":
				emit(Event{Type: "status", State: "qr-timeout",
					Error: "QR verlopen; klik op Opnieuw proberen"})
			default:
				if item.Error != nil {
					emit(Event{Type: "error", Error: "pairing: " + item.Error.Error()})
				} else {
					emit(Event{Type: "status", State: item.Event})
				}
			}
		}
	}()
	return nil
}

func copyFile600(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(dst, 0o600)
}

// chatAction applies a real WhatsApp app-state patch (pin/archive/read/
// mute) for the selected chat. Only ever triggered by the user choosing the
// menu item in the GUI. Local state is updated only after WhatsApp
// accepts the patch; failures are reported honestly to the GUI.
func (rc *realCore) chatAction(rawJID, action string, value bool) {
	jid, err := validateRecipient(rawJID)
	if err != nil {
		emit(Event{Type: "chat_action", State: "error", Error: err.Error()})
		return
	}
	jid = rc.canonJID(jid)
	if jid.IsBot() || jid.Server == types.NewsletterServer {
		emit(Event{Type: "chat_action", JID: jid.String(), State: "error",
			Error: "deze actie kan niet voor deze chat"})
		return
	}
	rc.mu.Lock()
	var chatCopy *Chat
	if c, ok := rc.chats[jid.String()]; ok {
		cc := *c
		chatCopy = &cc
	}
	rc.mu.Unlock()
	var lastTS time.Time
	var lastKey *waCommon.MessageKey
	if chatCopy != nil && chatCopy.TS > 0 {
		lastTS = time.Unix(chatCopy.TS, 0)
		if chatCopy.LastMsgID != "" {
			remote := jid.String()
			id := chatCopy.LastMsgID
			fromMe := chatCopy.LastMsgFromMe
			lastKey = &waCommon.MessageKey{
				RemoteJID: &remote, FromMe: &fromMe, ID: &id}
		}
	}
	var patch appstate.PatchInfo
	switch action {
	case "pin":
		patch = appstate.BuildPin(jid, value)
	case "archive":
		patch = appstate.BuildArchive(jid, value, lastTS, lastKey)
	case "read":
		patch = appstate.BuildMarkChatAsRead(jid, value, lastTS, lastKey)
	case "mute":
		// Menu offers 8 hours; unmute clears it.
		patch = appstate.BuildMute(jid, value, 8*time.Hour)
	default:
		emit(Event{Type: "chat_action", JID: jid.String(), State: "error",
			Error: "onbekende chat-actie"})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := rc.cli.SendAppState(ctx, patch); err != nil {
		rc.bumpDiag("chatActionFailed", 1)
		emit(Event{Type: "chat_action", JID: jid.String(), State: "error",
			Error: "WhatsApp weigerde de actie: " + err.Error()})
		return
	}
	rc.mu.Lock()
	if c, ok := rc.chats[jid.String()]; ok {
		c.Known = true
		switch action {
		case "pin":
			c.Pinned = value
			if !value {
				c.PinOrder = 0
			}
		case "archive":
			c.Archived = value
			if value {
				c.Pinned = false
				c.PinOrder = 0
			}
		case "read":
			if value {
				c.Unread = 0
			} else if c.Unread == 0 {
				c.Unread = 1
			}
		case "mute":
			if value {
				c.MutedUntil = time.Now().Add(8 * time.Hour).Unix()
			} else {
				c.MutedUntil = 0
			}
		}
	}
	rc.mu.Unlock()
	rc.bumpDiag("chatActionOk", 1)
	rc.scheduleSave()
	rc.emitChatsSoon()
	emit(Event{Type: "chat_action", JID: jid.String(), State: "done",
		Text: action})
}

// resyncChats is the safe re-pair flow, only ever triggered by the user
// confirming in the GUI: timestamped 0600 backup of session/cache/diag,
// then the old linked-device session is removed and a fresh QR pairing
// starts so WhatsApp sends initial history sync again. The local chat
// cache stays in place and merges with the new sync (dedupe by ID).
// The old linked device may be logged out on the phone.
func (rc *realCore) resyncChats() {
	dir := filepath.Dir(rc.dbPath)
	stamp := time.Now().Format("20060102-150405")
	backupDir := filepath.Join(dir, "backups", stamp)
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		emit(Event{Type: "error", Error: "backup mislukt: " + err.Error()})
		return
	}
	_ = os.Chmod(filepath.Join(dir, "backups"), 0o700)
	_ = os.Chmod(backupDir, 0o700)
	rc.saveCache()
	for _, name := range []string{"session.db", "session.db-wal",
		"session.db-shm", "cache.json", "diag.json"} {
		src := filepath.Join(dir, name)
		if _, err := os.Stat(src); err == nil {
			if err := copyFile600(src, filepath.Join(backupDir, name)); err != nil {
				emit(Event{Type: "error",
					Error: "backup van " + name + " mislukt; niks verwijderd"})
				return
			}
		}
	}
	rc.bumpDiag("resyncBackup", 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = rc.cli.Logout(ctx)
	rc.cli.Disconnect()
	if rc.cli.Store.ID != nil {
		if err := rc.container.DeleteDevice(ctx, rc.cli.Store); err != nil {
			emit(Event{Type: "error",
				Error: "oude sessie verwijderen mislukt: " + err.Error()})
			return
		}
	}
	rc.mu.Lock()
	rc.historyReqAt = map[string]int64{}
	rc.mu.Unlock()
	rc.bumpDiag("resyncStarted", 1)
	emit(Event{Type: "status", State: "pairing",
		Error: "backup gemaakt; scan de nieuwe QR-code"})
	if err := rc.attachClient(rc.container.NewDevice()); err != nil {
		emit(Event{Type: "error", Error: "re-pair: " + err.Error()})
	}
}

func runReal() {
	ctx := context.Background()
	dbPath, err := sessionDBPath()
	if err != nil {
		emit(Event{Type: "error", Error: err.Error()})
		os.Exit(2)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		emit(Event{Type: "error", Error: err.Error()})
		os.Exit(2)
	}
	// Pre-create with 600 so the session DB is never world-readable.
	if f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		_ = f.Close()
	}
	chmod600(dbPath)
	dsn := "file:" + dbPath + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	container, err := sqlstore.New(ctx, "sqlite", dsn, coreLogger())
	if err != nil {
		emit(Event{Type: "error", Error: "sqlstore: " + err.Error()})
		os.Exit(2)
	}
	defer container.Close()
	chmod600(dbPath)
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		emit(Event{Type: "error", Error: "device: " + err.Error()})
		os.Exit(2)
	}
	// WhatsApp rejects old web-client versions with 405; fetch current revision.
	vctx, vcancel := context.WithTimeout(ctx, 20*time.Second)
	if latest, verr := whatsmeow.GetLatestVersion(vctx, nil); verr == nil && latest != nil {
		store.SetWAVersion(*latest)
		if lg := coreLogger(); lg != nil {
			lg.Infof("Using WhatsApp web version %s", latest.String())
		}
	} else if lg := coreLogger(); lg != nil {
		lg.Warnf("Could not fetch latest WhatsApp web version: %v", verr)
	}
	vcancel()
	rc := &realCore{
		container: container,
		dbPath:    dbPath,
		chats:     map[string]*Chat{},
		messages:  map[string][]Msg{},
		names:     map[string]string{},
		seen:      map[string]bool{},
		cachePath: filepath.Join(filepath.Dir(dbPath), "cache.json"),
		avatarDir: filepath.Join(filepath.Dir(dbPath), "avatars"),
		mediaDir:  filepath.Join(filepath.Dir(dbPath), "media"),
		diagPath:  filepath.Join(filepath.Dir(dbPath), "diag.json"),
		diag:      map[string]int64{}, diagKinds: map[string]int64{},
	}
	rc.loadCache()
	if err := rc.attachClient(device); err != nil {
		emit(Event{Type: "error", Error: "connect: " + err.Error()})
		os.Exit(2)
	}
	emit(Event{Type: "ready", State: "real"})
	rc.emitChats()
	rc.writeDiag()

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var cmd Command
		if err := json.Unmarshal(sc.Bytes(), &cmd); err != nil {
			emit(Event{Type: "error", Error: "bad json"})
			continue
		}
		switch cmd.Cmd {
		case "validate_jid":
			jid, err := validateRecipient(cmd.JID)
			if err != nil {
				emit(Event{Type: "error", Error: err.Error()})
			} else {
				emit(Event{Type: "jid_ok", JID: jid.String(),
					State: fmt.Sprintf("bot=%v", isMuseBotChat(jid))})
			}
		case "open_chat":
			rc.bumpDiag("openChatReceived", 1)
			jid, err := validateRecipient(cmd.JID)
			if err != nil {
				emit(Event{Type: "error", Error: err.Error()})
				continue
			}
			jid = rc.canonJID(jid)
			rc.mu.Lock()
			rc.selectedJID = jid.String()
			msgs := append([]Msg(nil), rc.messages[jid.String()]...)
			if c, ok := rc.chats[jid.String()]; ok {
				c.Unread = 0
			}
			rc.mu.Unlock()
			sortMsgs(msgs)
			emit(Event{Type: "messages", JID: jid.String(), Messages: rc.decorateMsgs(msgs)})
			rc.bumpDiag("openChatEmitted", 1)
			// Cached photo messages have no media keys stored; ask the
			// phone for history again so image protos arrive and the
			// download queue can fill thumbnails/full images.
			needMedia := false
			for _, m := range msgs {
				if m.Media == "" && strings.HasPrefix(m.Text, "📷") {
					needMedia = true
					break
				}
			}
			if needMedia {
				if jid.IsBot() {
					// requestHistory() skips @bot entirely; newest-
					// history resends recent protos incl. rich URLs.
					rc.requeueCachedRichMedia()
				} else {
					rc.requestHistory(jid)
				}
			}
			if len(msgs) < 10 {
				rc.requestHistory(jid)
				rc.requestRecentConversations()
			}
			rc.scheduleSave()
			rc.emitChatsSoon()
		case "send":
			// Only reached when the user presses send in the GUI.
			jid, err := validateRecipient(cmd.JID)
			if err != nil {
				emit(Event{Type: "error", Error: err.Error()})
				continue
			}
			jid = rc.canonJID(jid) // proven Muse variant sends as Muse @bot; other numbers stay separate
			text := strings.TrimSpace(cmd.Text)
			if text == "" {
				continue
			}
			go func(jid types.JID, text string) {
				var sendErr error
				for attempt := 0; attempt < 2; attempt++ {
					if attempt > 0 {
						emit(Event{Type: "status", JID: jid.String(),
							State: "retrying", Text: "retrying send…"})
						time.Sleep(2 * time.Second)
					}
					sctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
					_, sendErr = rc.cli.SendMessage(sctx, jid, buildTextMessage(text))
					cancel()
					if sendErr == nil || !isRetryableSendErr(sendErr) {
						break
					}
					rc.bumpDiag("sendRetry", 1)
				}
				if sendErr != nil {
					emit(Event{Type: "error", JID: jid.String(),
						Error: "send failed: " + sendErr.Error()})
					return
				}
				ts := time.Now().Unix()
				rc.addMessage(Msg{JID: jid.String(), Text: text,
					Time: fmtTime(ts), TS: ts, Outgoing: true})
				rc.upsertChat(Chat{JID: jid.String(), Name: rc.displayName(jid, ""),
					Preview: text, TS: ts, Bot: jid.IsBot()})
				rc.bumpDiag("sentByUser", 1)
				rc.emitChatsSoon()
				emit(Event{Type: "sent", JID: jid.String(), Text: text})
			}(jid, text)
		case "send_attachment":
			// Only reached when the user picks a file and confirms in the GUI.
			jid, err := validateRecipient(cmd.JID)
			if err != nil {
				emit(Event{Type: "attachment", State: "error", Error: err.Error()})
				continue
			}
			jid = rc.canonJID(jid)
			go rc.sendAttachment(jid, cmd.Path, strings.TrimSpace(cmd.Text))
		case "refresh":
			// the user pressed refresh / Cmd-R. No re-pair, no sending.
			go rc.refreshChats(cmd.JID)
		case "refresh_cancel":
			rc.mu.Lock()
			rc.refreshCancel = true
			rc.mu.Unlock()
			rc.bumpDiag("refreshCancelRequested", 1)
		case "chat_action":
			// Only reached when the user picks pin/archive/read/mute in a menu.
			go rc.chatAction(cmd.JID, cmd.Action, cmd.Value)
		case "resync_chats":
			// Only reached after the user confirms the warning dialog.
			go rc.resyncChats()
		case "call_start":
			rc.startCall(cmd.JID, cmd.Video) // the user pressed the call button
		case "call_answer":
			rc.answerCall()
		case "call_reject":
			rc.rejectCall()
		case "call_hangup":
			rc.hangupCall()
		case "call_mute":
			rc.setCallMuted(cmd.Muted)
		case "audio_in":
			rc.pushMicPCM(cmd.PCM)
		case "video_in":
			rc.pushVideoAU(cmd.AU)
		case "call_video_toggle":
			rc.setCallVideo(cmd.Value)
		case "call_video_accept":
			rc.acceptCallVideo()
		case "mock_call":
			emit(Event{Type: "call", State: "not-yet",
				Error: "gebruik de belknop (call_start)"})
		default:
			emit(Event{Type: "error", Error: "unknown cmd " + cmd.Cmd})
		}
	}
	rc.cli.Disconnect()
	chmod600(dbPath)
}

func main() {
	mode := "--mock"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	switch mode {
	case "--mock":
		runMock()
	case "--real":
		runReal()
	default:
		fmt.Fprintln(os.Stderr, "usage: wacore [--mock|--real]")
		os.Exit(2)
	}
}

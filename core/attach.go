package main

// Attachment sending (user-only, via GUI file picker + send confirmation).
// Images -> ImageMessage, mp4/mov -> VideoMessage, everything else ->
// DocumentMessage. Upload via hypermeow Upload (encrypted media), then
// SendMessage, so @bot chats take the same WASA/bot-mode path as text.

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/gif"
	_ "image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
	"google.golang.org/protobuf/proto"
)

const maxAttachmentBytes = 100 << 20 // 100 MB; Mac has 4 GB RAM

type attachmentKind int

const (
	attachDocument attachmentKind = iota
	attachImage
	attachVideo
)

var mimeByExt = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".gif": "image/gif", ".webp": "image/webp",
	".mp4": "video/mp4", ".mov": "video/quicktime", ".m4v": "video/mp4",
	".pdf": "application/pdf", ".txt": "text/plain", ".md": "text/markdown",
	".zip": "application/zip", ".mp3": "audio/mpeg", ".ogg": "audio/ogg",
	".m4a": "audio/mp4", ".wav": "audio/wav",
	".doc": "application/msword",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xls": "application/vnd.ms-excel",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".ppt": "application/vnd.ms-powerpoint",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
}

func classifyAttachment(path string, data []byte) (attachmentKind, string) {
	ext := strings.ToLower(filepath.Ext(path))
	mime := mimeByExt[ext]
	if mime == "" && len(data) > 0 {
		mime = http.DetectContentType(data)
		if i := strings.Index(mime, ";"); i >= 0 {
			mime = mime[:i]
		}
	}
	if mime == "" || mime == "application/octet-stream" {
		mime = "application/octet-stream"
	}
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif":
		return attachImage, mime
	case ".mp4", ".mov", ".m4v":
		return attachVideo, mime
	}
	// webp/heic/tiff etc. go as document: WhatsApp image pipeline may
	// reject them, document always arrives intact.
	return attachDocument, mime
}

func (k attachmentKind) mediaType() whatsmeow.MediaType {
	switch k {
	case attachImage:
		return whatsmeow.MediaImage
	case attachVideo:
		return whatsmeow.MediaVideo
	default:
		return whatsmeow.MediaDocument
	}
}

func (k attachmentKind) label() string {
	switch k {
	case attachImage:
		return "📷"
	case attachVideo:
		return "🎥"
	default:
		return "📎"
	}
}

// jpegThumbnail decodes jpeg/png/gif and returns a small JPEG + dimensions.
func jpegThumbnail(data []byte) ([]byte, uint32, uint32) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, 0, 0
	}
	const maxDim = 240
	scale := 1.0
	if w > maxDim || h > maxDim {
		if w >= h {
			scale = float64(maxDim) / float64(w)
		} else {
			scale = float64(maxDim) / float64(h)
		}
	}
	tw, th := int(float64(w)*scale), int(float64(h)*scale)
	if tw < 1 {
		tw = 1
	}
	if th < 1 {
		th = 1
	}
	thumb := image.NewRGBA(image.Rect(0, 0, tw, th))
	for y := 0; y < th; y++ {
		for x := 0; x < tw; x++ {
			thumb.Set(x, y, img.At(b.Min.X+x*w/tw, b.Min.Y+y*h/th))
		}
	}
	var buf bytes.Buffer
	if jpeg.Encode(&buf, thumb, &jpeg.Options{Quality: 70}) != nil {
		return nil, uint32(w), uint32(h)
	}
	return buf.Bytes(), uint32(w), uint32(h)
}

func buildAttachmentMessage(kind attachmentKind, mime, fileName, caption string,
	resp whatsmeow.UploadResponse, data []byte) *waE2E.Message {
	capPtr := (*string)(nil)
	if strings.TrimSpace(caption) != "" {
		capPtr = proto.String(caption)
	}
	switch kind {
	case attachImage:
		thumb, w, h := jpegThumbnail(data)
		m := &waE2E.ImageMessage{
			Mimetype: proto.String(mime), Caption: capPtr,
			URL: &resp.URL, DirectPath: &resp.DirectPath,
			MediaKey: resp.MediaKey, FileEncSHA256: resp.FileEncSHA256,
			FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
			JPEGThumbnail: thumb,
		}
		if w > 0 {
			m.Width, m.Height = &w, &h
		}
		return &waE2E.Message{ImageMessage: m}
	case attachVideo:
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Mimetype: proto.String(mime), Caption: capPtr,
			URL: &resp.URL, DirectPath: &resp.DirectPath,
			MediaKey: resp.MediaKey, FileEncSHA256: resp.FileEncSHA256,
			FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
			StreamingSidecar: resp.StreamingSidecar,
		}}
	default:
		return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
			Mimetype: proto.String(mime), Caption: capPtr,
			Title: proto.String(fileName), FileName: proto.String(fileName),
			URL: &resp.URL, DirectPath: &resp.DirectPath,
			MediaKey: resp.MediaKey, FileEncSHA256: resp.FileEncSHA256,
			FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
		}}
	}
}

// sendAttachment runs only on the user's explicit GUI action.
func (rc *realCore) sendAttachment(jid types.JID, path, caption string) {
	name := filepath.Base(path)
	fail := func(err error) {
		emit(Event{Type: "attachment", State: "error", JID: jid.String(),
			Text: name, Error: "bijlage mislukt: " + err.Error()})
		rc.bumpDiag("attachmentFailed", 1)
	}
	if jid.Server == types.NewsletterServer {
		fail(fmt.Errorf("bijlagen naar nieuwsbrieven worden niet ondersteund"))
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		fail(err)
		return
	}
	if info.IsDir() || info.Size() == 0 {
		fail(fmt.Errorf("leeg bestand of map"))
		return
	}
	if info.Size() > maxAttachmentBytes {
		fail(fmt.Errorf("bestand te groot (%d MB, max 100 MB)", info.Size()>>20))
		return
	}
	emit(Event{Type: "attachment", State: "uploading", JID: jid.String(), Text: name})
	data, err := os.ReadFile(path)
	if err != nil {
		fail(err)
		return
	}
	kind, mime := classifyAttachment(path, data)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	resp, err := rc.cli.Upload(ctx, data, kind.mediaType())
	if err != nil {
		fail(fmt.Errorf("upload: %w", err))
		return
	}
	msg := buildAttachmentMessage(kind, mime, name, caption, resp, data)
	if _, err := rc.cli.SendMessage(ctx, jid, msg); err != nil {
		if jid.IsBot() {
			fail(fmt.Errorf("versturen naar Muse (@bot/WASA) geweigerd: %w", err))
		} else {
			fail(fmt.Errorf("versturen: %w", err))
		}
		return
	}
	ts := time.Now().Unix()
	text := kind.label() + " " + name
	if strings.TrimSpace(caption) != "" {
		text = kind.label() + " " + caption
	}
	m := Msg{JID: jid.String(), Text: text, Time: fmtTime(ts), TS: ts,
		Outgoing: true, MediaKind: mime}
	if kind == attachImage {
		m.Media = path // local preview from the user's own file
	}
	rc.addMessage(m)
	rc.upsertChat(Chat{JID: jid.String(), Name: rc.displayName(jid, ""),
		Preview: text, TS: ts, Bot: jid.IsBot()})
	rc.bumpDiag("attachmentSent", 1)
	rc.emitChatsSoon()
	emit(Event{Type: "attachment", State: "sent", JID: jid.String(), Text: name})
}

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	whatsmeow "github.com/polymorfa/hypermeow"
)

func TestClassifyAttachment(t *testing.T) {
	cases := []struct {
		path string
		kind attachmentKind
		mime string
	}{
		{"foto.JPG", attachImage, "image/jpeg"},
		{"a.png", attachImage, "image/png"},
		{"clip.mp4", attachVideo, "video/mp4"},
		{"doc.pdf", attachDocument, "application/pdf"},
		{"x.webp", attachDocument, "image/webp"},
		{"y.unknownext", attachDocument, "application/octet-stream"},
	}
	for _, c := range cases {
		k, m := classifyAttachment(c.path, nil)
		if k != c.kind || m != c.mime {
			t.Fatalf("%s: got %v %s want %v %s", c.path, k, m, c.kind, c.mime)
		}
	}
}

func TestBuildAttachmentMessages(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.RGBA{0, 120, 200, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	resp := whatsmeow.UploadResponse{URL: "u", DirectPath: "/d", FileLength: 123}
	m := buildAttachmentMessage(attachImage, "image/png", "a.png", "hoi", resp, buf.Bytes())
	if m.ImageMessage == nil || m.ImageMessage.GetCaption() != "hoi" ||
		m.ImageMessage.GetWidth() != 40 || len(m.ImageMessage.JPEGThumbnail) == 0 {
		t.Fatalf("image msg bad: %+v", m.ImageMessage)
	}
	d := buildAttachmentMessage(attachDocument, "application/pdf", "x.pdf", "", resp, nil)
	if d.DocumentMessage == nil || d.DocumentMessage.GetFileName() != "x.pdf" ||
		d.DocumentMessage.Caption != nil {
		t.Fatalf("doc msg bad: %+v", d.DocumentMessage)
	}
	v := buildAttachmentMessage(attachVideo, "video/mp4", "c.mp4", "cap", resp, nil)
	if v.VideoMessage == nil || v.VideoMessage.GetCaption() != "cap" {
		t.Fatalf("video msg bad")
	}
}

func TestStripMediaFallback(t *testing.T) {
	if got := stripMediaFallback("📷 Photo/Media can be viewed in the app"); got != "📷 Foto" {
		t.Fatalf("got %q", got)
	}
	if got := stripMediaFallback("📷 echte caption"); got != "📷 echte caption" {
		t.Fatalf("got %q", got)
	}
}

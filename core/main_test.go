package main

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/polymorfa/hypermeow/proto/waAICommon"
	"github.com/polymorfa/hypermeow/proto/waAICommonDeprecated"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/proto/waSyncAction"
	"github.com/polymorfa/hypermeow/types"
	"github.com/polymorfa/hypermeow/types/events"
)

func TestValidateRecipientBot(t *testing.T) {
	jid, err := validateRecipient("867051314767696@bot")
	if err != nil {
		t.Fatal(err)
	}
	if !jid.IsBot() || jid.Server != "bot" {
		t.Fatalf("bot JID not preserved: %s", jid)
	}
	if !isMuseBotChat(jid) {
		t.Fatal("isMuseBotChat false for @bot")
	}
}

func TestValidateRecipientUserAndGroup(t *testing.T) {
	for _, raw := range []string{"31612345678@s.whatsapp.net", "123456789@g.us", "123456789@lid"} {
		if _, err := validateRecipient(raw); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
}

func TestValidateRecipientRejectsGarbage(t *testing.T) {
	for _, raw := range []string{"", "geen-jid", "123@voorbeeld.invalid", "@bot"} {
		if _, err := validateRecipient(raw); err == nil {
			t.Fatalf("%q had moeten falen", raw)
		}
	}
}

func TestBuildTextMessage(t *testing.T) {
	m := buildTextMessage("hoi Muse")
	if m.GetConversation() != "hoi Muse" {
		t.Fatalf("unexpected message: %v", m)
	}
}

func TestExtractRichResponse(t *testing.T) {
	text := "antwoord"
	m := &waE2E.Message{RichResponseMessage: &waE2E.AIRichResponseMessage{
		Submessages: []*waAICommonDeprecated.AIRichResponseSubMessage{{MessageText: &text}},
	}}
	if got := extractText(m); got != "antwoord" {
		t.Fatalf("rich text = %q", got)
	}
}

func TestBotDisplayNameForced(t *testing.T) {
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{}, names: map[string]string{}, seen: map[string]bool{}}
	if got := rc.displayName(types.MuseJID, "SMU8"); got != "Muse" {
		t.Fatalf("bot name = %q", got)
	}
	rc.upsertChat(Chat{JID: types.MuseJID.String(), Name: "SMU8", Bot: true})
	if rc.chats[types.MuseJID.String()].Name != "Muse" {
		t.Fatal("upsert did not force Muse name")
	}
}

func TestCacheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/cache.json"
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{}, names: map[string]string{}, seen: map[string]bool{}, cachePath: path}
	rc.upsertChat(Chat{JID: types.MuseJID.String(), Name: "SMU8", Bot: true, TS: 10})
	rc.addMessage(Msg{JID: types.MuseJID.String(), Text: "hoi", TS: 10, ID: "1"})
	rc.saveCache()
	rc2 := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{}, names: map[string]string{}, seen: map[string]bool{}, cachePath: path}
	rc2.loadCache()
	if len(rc2.chats) != 1 || len(rc2.messages[types.MuseJID.String()]) != 1 {
		t.Fatalf("cache chats=%d msgs=%d", len(rc2.chats), len(rc2.messages[types.MuseJID.String()]))
	}
	if rc2.chats[types.MuseJID.String()].Name != "Muse" {
		t.Fatal("cached bot name not Muse")
	}
}

func TestSemanticDedupeAndPlaceholder(t *testing.T) {
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{}, names: map[string]string{}, seen: map[string]bool{}}
	jid := types.MuseJID.String()
	if got := rc.addMessage(Msg{JID: jid, Text: "Muse-antwoord", TS: 100, ID: "a"}); got != "duplicate" {
		t.Fatalf("placeholder status %s", got)
	}
	rc.addMessage(Msg{JID: jid, Text: "Dit is een lang antwoord van Muse", TS: 100, ID: "b"})
	if got := rc.addMessage(Msg{JID: jid, Text: "Dit is een lang antwoord", TS: 101, ID: "c"}); got != "duplicate" {
		t.Fatalf("truncated status %s", got)
	}
	if got := rc.addMessage(Msg{JID: jid, Text: "Dit is een lang antwoord van Muse met extra", TS: 102, ID: "d"}); got != "updated" {
		t.Fatalf("longer status %s", got)
	}
	if len(rc.messages[jid]) != 1 {
		t.Fatalf("messages %d", len(rc.messages[jid]))
	}
}

func TestTypingActivityFallback(t *testing.T) {
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{},
		names: map[string]string{}, seen: map[string]bool{},
		diag: map[string]int64{}, diagKinds: map[string]int64{}}
	rc.botActivity("protocol")
	if !rc.peerTyping || rc.typingSource != "activity" {
		t.Fatalf("activity typing not on: %v %q", rc.peerTyping, rc.typingSource)
	}
	// Real chatstate takes over and activity must not override it.
	rc.setPeerTyping(true, "chatstate")
	rc.botActivity("rich-response")
	if rc.typingSource != "chatstate" {
		t.Fatalf("chatstate overridden by activity: %q", rc.typingSource)
	}
	rc.setPeerTyping(false, "chatstate")
	if rc.peerTyping || rc.typingTimer != nil {
		t.Fatal("typing not cleared")
	}
	if rc.diag["typingOn_activity"] != 1 || rc.diag["typingOn_chatstate"] != 0 {
		t.Fatalf("diag typing counters: %v", rc.diag)
	}
}

func TestExtractBotStatus(t *testing.T) {
	title := "Startt subagent"
	desc := "Bezig met werken"
	m := &waE2E.Message{MessageContextInfo: &waE2E.MessageContextInfo{
		BotMetadata: &waAICommon.BotMetadata{
			ProgressIndicatorMetadata: &waAICommon.BotProgressIndicatorMetadata{
				ProgressDescription: &desc,
				StepsMetadata: []*waAICommon.BotProgressIndicatorMetadata_BotPlanningStepMetadata{
					{StatusTitle: &title},
				},
			},
		},
	}}
	if got := extractBotStatus(m); got != title {
		t.Fatalf("status = %q", got)
	}
	if got := extractBotStatus(&waE2E.Message{}); got != "" {
		t.Fatalf("empty status = %q", got)
	}
}

func TestShortStreamingPrefixDedupe(t *testing.T) {
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{},
		names: map[string]string{}, seen: map[string]bool{}}
	jid := types.MuseJID.String()
	rc.addMessage(Msg{JID: jid, Text: "Slim idee, alleen", TS: 100, ID: "a"})
	got := rc.addMessage(Msg{JID: jid,
		Text: "Slim idee, alleen heeft de Muse-app daar geen openbare API voor",
		TS:   101, ID: "b"})
	if got != "updated" || len(rc.messages[jid]) != 1 {
		t.Fatalf("short prefix dedupe: %s msgs=%d", got, len(rc.messages[jid]))
	}
	// Distinct short follow-up must not merge.
	rc.addMessage(Msg{JID: jid, Text: "ja hoor", TS: 200, ID: "c", Outgoing: true})
	rc.addMessage(Msg{JID: jid, Text: "ja hoor, morgen om tien uur", TS: 201, ID: "d", Outgoing: true})
	if len(rc.messages[jid]) != 3 {
		t.Fatalf("distinct follow-up merged: msgs=%d", len(rc.messages[jid]))
	}
}

func TestSortChatsWhatsAppOrder(t *testing.T) {
	list := []Chat{
		{Name: "oud", TS: 100},
		{Name: "gearchiveerd nieuw", TS: 9999, Archived: true},
		{Name: "nieuw", TS: 500},
		{Name: "vastgepind oud", TS: 50, Pinned: true, PinOrder: 2},
		{Name: "vastgepind eerst", TS: 10, Pinned: true, PinOrder: 1},
		{Name: "onbekend B", TS: 0},
		{Name: "onbekend A", TS: 0},
	}
	sortChats(list)
	want := []string{"vastgepind eerst", "vastgepind oud", "nieuw", "oud",
		"onbekend A", "onbekend B", "gearchiveerd nieuw"}
	for i, w := range want {
		if list[i].Name != w {
			t.Fatalf("positie %d = %q, wil %q (%v)", i, list[i].Name, w, list)
		}
	}
}

func TestUpsertChatMonotonicActivity(t *testing.T) {
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{},
		names: map[string]string{}, seen: map[string]bool{}}
	jid := "123@s.whatsapp.net"
	rc.upsertChat(Chat{JID: jid, Name: "X", TS: 500, Preview: "nieuw",
		LastMsgID: "b", Unread: 3, UnreadSet: true})
	// Older history batch + seed/avatar upserts must not demote or
	// clear preview/unread.
	rc.upsertChat(Chat{JID: jid, TS: 100, Preview: "oud", LastMsgID: "a"})
	rc.upsertChat(Chat{JID: jid, Avatar: "/tmp/a.jpg", TS: 500})
	c := rc.chats[jid]
	if c.TS != 500 || c.Preview != "nieuw" || c.LastMsgID != "b" || c.Unread != 3 {
		t.Fatalf("chat gedegradeerd: %+v", c)
	}
}

func TestConcurrentDiagBumpsDoNotPanic(t *testing.T) {
	dir := t.TempDir()
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{},
		names: map[string]string{}, seen: map[string]bool{},
		diag: map[string]int64{}, diagKinds: map[string]int64{},
		diagPath: dir + "/diag.json"}
	done := make(chan struct{}, 8)
	for g := 0; g < 8; g++ {
		go func(g int) {
			for i := 0; i < 200; i++ {
				// New keys while other goroutines marshal diag.json:
				// this used to panic in encoding/json and kill wacore
				// when the user opened another chat during history sync.
				rc.bumpDiag("counter", 1)
				rc.bumpKind("kind")
				if i%50 == 0 {
					rc.bumpDiag("fresh-key", 1)
				}
			}
			done <- struct{}{}
		}(g)
	}
	for g := 0; g < 8; g++ {
		<-done
	}
	if rc.diag["counter"] != 1600 {
		t.Fatalf("counter = %d", rc.diag["counter"])
	}
}

func TestSenderDisplayName(t *testing.T) {
	rc := &realCore{
		names: map[string]string{"31600000000@s.whatsapp.net": "Test Contact"},
		canon: map[string]string{"123456789@lid": "31600000000@s.whatsapp.net"},
		chats: map[string]*Chat{},
	}
	if got := rc.senderDisplayName("123456789@lid", "Pushy"); got != "Test Contact" {
		t.Fatalf("lid->contact = %q", got)
	}
	if got := rc.senderDisplayName("31611111111@s.whatsapp.net", "Pushy"); got != "Pushy" {
		t.Fatalf("pushname = %q", got)
	}
	if got := rc.senderDisplayName("999999999@lid", ""); got != "Onbekend" {
		t.Fatalf("fallback = %q", got)
	}
	msgs := rc.decorateMsgs([]Msg{
		{JID: "120363000000000000@g.us", Sender: "123456789@lid", Text: "hi"},
		{JID: "120363000000000000@g.us", Sender: "123456789@lid", Text: "own", Outgoing: true},
		{JID: "31600000000@s.whatsapp.net", Sender: "31600000000@s.whatsapp.net", Text: "dm"},
	})
	if msgs[0].SenderName != "Test Contact" || msgs[1].SenderName != "" || msgs[2].SenderName != "" {
		t.Fatalf("decorate = %+v", msgs)
	}
}

func TestSMU8NameDoesNotMergeOtherNumber(t *testing.T) {
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{},
		names: map[string]string{}, seen: map[string]bool{}, canon: map[string]string{}}
	phone := "13135550000@s.whatsapp.net"
	rc.upsertChat(Chat{JID: phone, Name: "SMU8", TS: 100, Preview: "oud"})
	rc.addMessage(Msg{JID: phone, Text: "foto-bericht", TS: 100, ID: "a",
		Sender: phone, SenderName: "SMU8"})
	rc.upsertChat(Chat{JID: types.MuseJID.String(), Name: "Muse", Bot: true, TS: 200})
	// Another bot is separate too.
	rc.upsertChat(Chat{JID: "867051314767696@bot", Name: "Andere bot", Bot: true, TS: 150})
	if len(rc.chats) != 3 {
		t.Fatalf("chats = %d, want Muse + other number + other bot", len(rc.chats))
	}
	if len(rc.messages[types.MuseJID.String()]) != 0 {
		t.Fatalf("other number messages leaked into Muse: %v", rc.messages)
	}
	if len(rc.messages[phone]) != 1 {
		t.Fatalf("other number messages lost: %v", rc.messages)
	}
	jid, _ := types.ParseJID(phone)
	if rc.canonJID(jid) == types.MuseJID {
		t.Fatal("SMU8-named phone canonicalizes to Muse")
	}
	lid, _ := types.ParseJID("999888777@lid")
	rc.learnMuseVariant(lid)
	if rc.canonJID(lid) == types.MuseJID {
		t.Fatal("learned LID canonicalizes to Muse")
	}
	if got := rc.senderDisplayName(phone, "SMU8"); got == "Muse" {
		t.Fatalf("sender = %q, want not Muse", got)
	}
	// Proven variant: same user id on phone/LID does merge.
	variant := types.NewJID(types.MuseJID.User, types.HiddenUserServer)
	if rc.canonJID(variant) != types.MuseJID {
		t.Fatal("proven same-user LID variant does not canonicalize to Muse")
	}
	if got := rc.senderDisplayName(variant.String(), "SMU8"); got != "Muse" {
		t.Fatalf("variant sender = %q", got)
	}
}

func TestCacheMigrationStrictAndUnmerge(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/cache.json"
	phone := "13135550000@s.whatsapp.net"
	otherLID := "999888777@lid"
	cf := cacheFile{
		Chats: []Chat{
			{JID: phone, Name: "SMU8", TS: 100},
			{JID: types.MuseJID.String(), Name: "Muse", Bot: true, TS: 300, Preview: "yo"},
			{JID: "31600000000@s.whatsapp.net", Name: "Contact", TS: 50},
		},
		Messages: map[string][]Msg{
			phone: {{JID: phone, Text: "een", TS: 100, ID: "1", Sender: phone}},
			types.MuseJID.String(): {
				{JID: types.MuseJID.String(), Text: "muse-antwoord-echt", TS: 200, ID: "2",
					Sender: types.MuseJID.String(), SenderName: "Muse"},
				// Wrongly merged by old build: incoming from other LID.
				{JID: types.MuseJID.String(), Text: "yo", TS: 300, ID: "3",
					Sender: otherLID, SenderName: "Muse"},
				{JID: types.MuseJID.String(), Text: "eigen bericht", TS: 250, ID: "4",
					Outgoing: true, Sender: "111222333@lid"},
			},
		},
		Names: map[string]string{phone: "SMU8", otherLID: "Muse"},
	}
	data, _ := json.Marshal(cf)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{},
		names: map[string]string{}, seen: map[string]bool{}, canon: map[string]string{},
		cachePath: path}
	rc.loadCache()
	if len(rc.messages[types.MuseJID.String()]) != 2 {
		t.Fatalf("muse msgs = %d, want real + outgoing only", len(rc.messages[types.MuseJID.String()]))
	}
	if len(rc.messages[otherLID]) != 1 || rc.messages[otherLID][0].Text != "yo" {
		t.Fatalf("unmerged msgs = %v", rc.messages[otherLID])
	}
	if rc.chats[otherLID] == nil || rc.chats[otherLID].Muse {
		t.Fatalf("restored chat = %+v", rc.chats[otherLID])
	}
	if rc.chats[phone] == nil || rc.chats[phone].Muse {
		t.Fatalf("SMU8 phone chat merged: %+v", rc.chats[phone])
	}
	if rc.names[otherLID] == "Muse" {
		t.Fatal("poisoned Muse name survived")
	}
	if rc.diag["cacheUnmergedWrongMsgs"] != 1 {
		t.Fatalf("unmerge diag = %v", rc.diag)
	}
}

func TestImageExtAndUnwrap(t *testing.T) {
	if imageExt([]byte{0xff, 0xd8, 0xff, 0}) != ".jpg" {
		t.Fatal("jpeg ext")
	}
	if imageExt([]byte("notanimage")) != "" {
		t.Fatal("garbage ext")
	}
	img := &waE2E.ImageMessage{}
	m := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{ImageMessage: img}}}
	if imageMessageOf(m) != img {
		t.Fatal("unwrap image failed")
	}
}

func TestAppStateHandlersDoNotDeadlock(t *testing.T) {
	// Regression: Archive/Pin/Mute/MarkRead/Delete used to call
	// canonJID (which took mu) while already holding mu, wedging the
	// core so open_chat never answered and conversations stayed empty
	// until a live message rendered. canon now has its own RWMutex.
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{},
		names: map[string]string{}, seen: map[string]bool{}, canon: map[string]string{},
		diag: map[string]int64{}, diagKinds: map[string]int64{}}
	jid := types.NewJID("31600000000", types.DefaultUserServer)
	done := make(chan struct{})
	go func() {
		defer close(done)
		rc.handleEvent(&events.Pin{JID: jid, Action: &waSyncAction.PinAction{}})
		rc.handleEvent(&events.Archive{JID: jid, Action: &waSyncAction.ArchiveChatAction{}})
		rc.handleEvent(&events.Mute{JID: jid, Action: &waSyncAction.MuteAction{}})
		read := true
		rc.handleEvent(&events.MarkChatAsRead{JID: jid,
			Action: &waSyncAction.MarkChatAsReadAction{Read: &read}})
		rc.handleEvent(&events.DeleteChat{JID: jid})
		// Selection path must still answer afterwards.
		_ = rc.canonJID(jid)
		rc.upsertChat(Chat{JID: jid.String(), Name: "Contact", TS: 1})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("app-state handlers deadlocked")
	}
}

func TestStripPhotoCaption(t *testing.T) {
	in := "📷 Deze is geworden, glassy blauw.\nPhoto: WhatsApp Sierra icon\nMedia in this message can be viewed in WhatsApp on a device that supports it."
	got := stripMediaFallback(in)
	if got != "📷 Deze is geworden, glassy blauw." {
		t.Fatalf("strip = %q", got)
	}
	if !isMediaFallbackText("Photo: WhatsApp Sierra icon") {
		t.Fatal("Photo: caption not fallback")
	}
}

func TestUnifiedImageURLs(t *testing.T) {
	data := []byte(`{"components":[{"type":"image","imagePreviewURL":"https://cdn.example.com/preview.jpg","imageHighResURL":"https://cdn.example.com/full.png"},{"type":"text","text":"hi https://example.com/page"}]}`)
	urls := unifiedImageURLs(data)
	if len(urls) != 2 || urls[0] != "https://cdn.example.com/preview.jpg" {
		t.Fatalf("urls = %v", urls)
	}
}

func TestRichDynamicAndUnifiedURLs(t *testing.T) {
	dyn := "https://cdn.example.com/dyn.webp"
	uni := []byte(`{"image":{"thumbnailUrl":"https://cdn.example.com/thumb.jpg"}}`)
	m := &waE2E.Message{RichResponseMessage: &waE2E.AIRichResponseMessage{
		Submessages: []*waAICommonDeprecated.AIRichResponseSubMessage{
			{DynamicMetadata: &waAICommonDeprecated.AIRichResponseDynamicMetadata{URL: &dyn}},
		},
		UnifiedResponse: &waAICommon.AIRichResponseUnifiedResponse{Data: uni},
	}}
	urls := richImageURLs(m)
	if len(urls) != 2 || urls[0] != dyn {
		t.Fatalf("urls = %v", urls)
	}
}

func TestSetMessageMediaFallbackByTS(t *testing.T) {
	jid := types.MuseJID.String()
	rc := &realCore{chats: map[string]*Chat{}, messages: map[string][]Msg{
		jid: {{JID: jid, Text: "📷 icon", TS: 1000, ID: "cached-id"}},
	}, names: map[string]string{}, seen: map[string]bool{}}
	rc.setMessageMedia(jid, "history-variant-id", 1010, "/tmp/x.jpg")
	if rc.messages[jid][0].Media != "/tmp/x.jpg" {
		t.Fatalf("media not attached: %+v", rc.messages[jid][0])
	}
}

func TestIsRetryableSendErr(t *testing.T) {
	if !isRetryableSendErr(errors.New("context deadline exceeded")) {
		t.Fatal("deadline should retry")
	}
	if isRetryableSendErr(errors.New("invalid recipient")) {
		t.Fatal("invalid recipient should not retry")
	}
}

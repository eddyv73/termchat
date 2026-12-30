package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/eddyv73/termchat/internal/proto"
)

func (w *wsClient) reply(conv, to int64, text string) proto.Message {
	w.t.Helper()
	var m proto.Message
	w.ok(proto.CmdSend, proto.SendData{Conv: conv, Text: text, ReplyTo: to}, proto.EvMessage, &m)
	return m
}

func (w *wsClient) search(req proto.SearchReq) proto.SearchData {
	w.t.Helper()
	var sd proto.SearchData
	w.ok(proto.CmdSearch, req, proto.EvSearch, &sd)
	return sd
}

func (e *env) uploadReply(token string, conv int64, name string, data []byte, replyTo string) (*http.Response, []byte) {
	e.t.Helper()
	u := fmt.Sprintf("%s/api/files?conv=%d&name=%s&reply_to=%s", e.ts.URL, conv, url.QueryEscape(name), url.QueryEscape(replyTo))
	req, _ := http.NewRequest(http.MethodPost, u, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	return e.do(req)
}

// readyConv opens a fresh session and returns its view of one conversation.
func (e *env) readyConv(token string, conv int64) proto.Conversation {
	e.t.Helper()
	w := e.dial(token)
	defer w.close()
	c, ok := w.conv(conv)
	if !ok {
		e.t.Fatalf("conversación %d ausente en ready", conv)
	}
	return c
}

func msgIDs(ms []proto.Message) []int64 {
	ids := make([]int64, len(ms))
	for i, m := range ms {
		ids[i] = m.ID
	}
	return ids
}

func TestReplies(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	gen := x.wAna.general()
	grp := x.wAna.create(proto.KindGroup, "equipo", x.beto.User.ID)

	long := strings.Repeat("ñ", 200) + "\nsegunda línea"
	orig := x.wAna.sendText(gen, long)
	if orig.Reply != nil {
		t.Fatalf("un mensaje normal no lleva Reply: %+v", orig.Reply)
	}
	settleAll([]string{proto.EvMessage}, x.wBeto, x.wCaro)

	// The answer carries a snapshot, for the sender and for everyone else.
	ans := x.wBeto.reply(gen, orig.ID, "de acuerdo")
	var got proto.Message
	x.wCaro.expect(proto.EvMessage).Unpack(&got)
	for _, m := range []proto.Message{ans, got} {
		r := m.Reply
		if r == nil || r.ID != orig.ID || r.From != x.ana.User.ID || r.FromName != "ana" || r.File || r.Gone {
			t.Fatalf("Reply: %+v", r)
		}
		if utf8.RuneCountInString(r.Text) != proto.ReplySnippetLen || r.Text != strings.Repeat("ñ", proto.ReplySnippetLen) {
			t.Fatalf("recorte del Reply: %d runas %q", utf8.RuneCountInString(r.Text), r.Text)
		}
	}
	// Newlines are flattened in the snippet.
	two := x.wAna.sendText(gen, "uno\ndos\n\ntres")
	if r := x.wBeto.reply(gen, two.ID, "ok").Reply; r == nil || r.Text != "uno dos tres" {
		t.Fatalf("Reply de varias líneas: %+v", r)
	}

	// The target must exist in the same conversation.
	inGroup := x.wAna.sendText(grp.ID, "solo del grupo")
	x.wBeto.fail(proto.CmdSend, proto.SendData{Conv: gen, Text: "x", ReplyTo: inGroup.ID}, proto.ErrNotFound)
	x.wBeto.fail(proto.CmdSend, proto.SendData{Conv: gen, Text: "x", ReplyTo: 999999}, proto.ErrNotFound)
	x.wBeto.fail(proto.CmdSend, proto.SendData{Conv: gen, Text: "x", ReplyTo: -1}, proto.ErrNotFound)
	if h := x.wBeto.history(gen, 0, 1); h.Messages[0].Text != "ok" {
		t.Fatalf("una respuesta rechazada se guardó: %+v", h.Messages)
	}

	// Files: a file can answer a message, and a message can answer a file.
	resp, body := e.uploadReply(x.caro.Token, gen, "foto.png", []byte("png"), fmt.Sprint(orig.ID))
	var fm proto.Message
	if json.Unmarshal(body, &fm); resp.StatusCode != 200 || fm.File == nil || fm.Reply == nil || fm.Reply.ID != orig.ID || fm.Reply.Text == "" {
		t.Fatalf("subida con reply_to: %d %s", resp.StatusCode, body)
	}
	for _, bad := range []struct {
		v    string
		code int
	}{{fmt.Sprint(inGroup.ID), 404}, {"999999", 404}, {"abc", 400}} {
		if resp, body := e.uploadReply(x.caro.Token, gen, "f.txt", []byte("x"), bad.v); resp.StatusCode != bad.code {
			t.Fatalf("subida con reply_to=%s: %d %s", bad.v, resp.StatusCode, body)
		}
	}
	toFile := x.wAna.reply(gen, fm.ID, "linda foto")
	if r := toFile.Reply; r == nil || !r.File || r.Text != "foto.png" || r.FromName != "caro" {
		t.Fatalf("Reply a un archivo: %+v", r)
	}

	// History and Last carry the snapshot, and it follows edits of the original.
	x.wAna.ok(proto.CmdEdit, proto.EditData{Msg: fm.ID, Text: "x"}, proto.EvError, nil) // not ana's, and a file
	x.wCaro.ok(proto.CmdDelete, proto.MsgRef{Msg: fm.ID}, proto.EvDeleted, nil)
	x.wAna.ok(proto.CmdEdit, proto.EditData{Msg: orig.ID, Text: "texto corregido"}, proto.EvEdited, nil)
	h := x.wCaro.history(gen, 0, 0)
	byID := map[int64]proto.Message{}
	for _, m := range h.Messages {
		byID[m.ID] = m
	}
	if r := byID[ans.ID].Reply; r == nil || r.Text != "texto corregido" {
		t.Fatalf("el Reply del historial no sigue la edición: %+v", r)
	}
	if byID[orig.ID].Reply != nil || byID[two.ID].Reply != nil {
		t.Fatal("mensajes sin respuesta con Reply")
	}
	// Deleted original: only ID and Gone.
	if r := byID[toFile.ID].Reply; r == nil || *r != (proto.Reply{ID: fm.ID, Gone: true}) {
		t.Fatalf("Reply a un mensaje borrado: %+v", r)
	}
	if c := e.readyConv(x.beto.Token, gen); c.Last == nil || c.Last.ID != toFile.ID || c.Last.Reply == nil || !c.Last.Reply.Gone {
		t.Fatalf("Last con Reply: %+v", c.Last)
	}
	// Search results too.
	sd := x.wCaro.search(proto.SearchReq{Query: "de acuerdo"})
	if len(sd.Messages) != 1 || sd.Messages[0].Reply == nil || sd.Messages[0].Reply.Text != "texto corregido" {
		t.Fatalf("Reply en la búsqueda: %+v", sd.Messages)
	}
	// Answers survive a restart (the link is persisted, not the snapshot).
	var stored int64
	e.srv.db.QueryRow(`SELECT reply_to FROM messages WHERE id = ?`, ans.ID).Scan(&stored)
	if stored != orig.ID {
		t.Fatalf("reply_to guardado: %d", stored)
	}
}

func TestEdit(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	gen := x.wAna.general()
	grp := x.wAna.create(proto.KindGroup, "equipo", x.beto.User.ID)
	m1 := x.wAna.sendText(gen, "primero")
	m2 := x.wAna.sendText(gen, "segndo")
	secret := x.wAna.sendText(grp.ID, "secreto")
	settleAll([]string{proto.EvMessage, proto.EvConv}, x.wAna, x.wBeto, x.wCaro)

	var ed proto.Message
	x.wAna.ok(proto.CmdEdit, proto.EditData{Msg: m2.ID, Text: "  segundo\r\ncon otra línea  "}, proto.EvEdited, &ed)
	if ed.ID != m2.ID || ed.Text != "segundo\ncon otra línea" || ed.Edited == 0 || ed.At != m2.At || ed.From != x.ana.User.ID || ed.FromName != "ana" || ed.Conv != gen {
		t.Fatalf("EvEdited: %+v", ed)
	}
	for _, w := range []*wsClient{x.wBeto, x.wCaro} {
		var got proto.Message
		ev := w.expect(proto.EvEdited)
		ev.Unpack(&got)
		if ev.Ref != "" || got.Text != ed.Text || got.Edited != ed.Edited || got.ID != m2.ID {
			t.Fatalf("EvEdited a los demás: %+v", got)
		}
	}
	x.wAna.never(proto.EvEdited) // only the one with Ref

	// Not the author, not a member, missing, file message, bad text.
	x.wBeto.fail(proto.CmdEdit, proto.EditData{Msg: m1.ID, Text: "hackeado"}, proto.ErrForbidden)
	x.wCaro.fail(proto.CmdEdit, proto.EditData{Msg: secret.ID, Text: "x"}, proto.ErrNotFound)
	x.wAna.fail(proto.CmdEdit, proto.EditData{Msg: 999999, Text: "x"}, proto.ErrNotFound)
	x.wAna.fail(proto.CmdEdit, proto.EditData{Msg: m1.ID, Text: " \n "}, proto.ErrBadRequest)
	x.wAna.fail(proto.CmdEdit, proto.EditData{Msg: m1.ID, Text: strings.Repeat("a", 4001)}, proto.ErrBadRequest)
	resp, body := e.upload(x.ana.Token, gen, "a.txt", []byte("datos"))
	var fm proto.Message
	if json.Unmarshal(body, &fm); resp.StatusCode != 200 {
		t.Fatalf("subida: %d", resp.StatusCode)
	}
	x.wAna.fail(proto.CmdEdit, proto.EditData{Msg: fm.ID, Text: "x"}, proto.ErrBadRequest)
	// Even the server admin cannot edit someone else's message.
	mb := x.wBeto.sendText(gen, "de beto")
	x.wAna.fail(proto.CmdEdit, proto.EditData{Msg: mb.ID, Text: "x"}, proto.ErrForbidden)
	settleAll([]string{proto.EvMessage}, x.wAna, x.wBeto, x.wCaro)
	x.wBeto.never(proto.EvEdited)

	h := x.wBeto.history(gen, 0, 0)
	if h.Messages[0].Text != "primero" || h.Messages[0].Edited != 0 || h.Messages[1].Text != ed.Text || h.Messages[1].Edited != ed.Edited {
		t.Fatalf("historial tras editar: %+v", h.Messages)
	}
	if fmsg := h.Messages[2]; fmsg.File == nil || fmsg.File.Name != "a.txt" || fmsg.Edited != 0 {
		t.Fatalf("el mensaje de archivo cambió: %+v", fmsg)
	}

	// Editing to the same text changes nothing and tells nobody else.
	var same proto.Message
	x.wAna.ok(proto.CmdEdit, proto.EditData{Msg: m1.ID, Text: " primero "}, proto.EvEdited, &same)
	if same.Edited != 0 || same.Text != "primero" {
		t.Fatalf("edición sin cambios: %+v", same)
	}
	x.wBeto.never(proto.EvEdited)

	// Editing the newest message: later previews show the new text, and no
	// EvConv is needed.
	x.wBeto.ok(proto.CmdEdit, proto.EditData{Msg: mb.ID, Text: "de beto, corregido"}, proto.EvEdited, &ed)
	x.wCaro.expect(proto.EvEdited)
	x.wCaro.never(proto.EvConv)
	if c := e.readyConv(x.caro.Token, gen); c.Last == nil || c.Last.Text != "de beto, corregido" || c.Last.Edited != ed.Edited {
		t.Fatalf("Last tras editar: %+v", c.Last)
	}
	// The new text is sealed like any other: not in the database file.
	e.stop()
	if scanDir(t, e.dir, map[string][]byte{"edit": []byte("corregido")}) == 0 {
		t.Fatal("no se revisó ningún archivo")
	}
}

func TestMultilineText(t *testing.T) {
	e := newEnv(t, nil)
	ana := e.register("ana", nil)
	w := e.dial(ana.Token)
	gen := w.general()
	for in, want := range map[string]string{
		"uno\ndos":                       "uno\ndos",
		"uno\r\ndos\rtres":               "uno\ndos\ntres",
		"  \n\n con bordes \n\t ":        "con bordes",
		"a\x00b\x07c\x1b[31md\u0085e\tf": "abc[31mdef",
		"línea\n\n\nseparada":            "línea\n\n\nseparada",
		"\r\n\r\nx\r\n":                  "x",
	} {
		if m := w.sendText(gen, in); m.Text != want {
			t.Fatalf("texto %q: llegó %q, se esperaba %q", in, m.Text, want)
		}
		if h := w.history(gen, 0, 1); h.Messages[0].Text != want {
			t.Fatalf("texto %q guardado como %q", in, h.Messages[0].Text)
		}
	}
	// The limit applies after cleaning.
	ok := "\r\n" + strings.Repeat("ñ", 1999) + "\r\n" + strings.Repeat("x", 2000) + "\x00 \n"
	if m := w.sendText(gen, ok); utf8.RuneCountInString(m.Text) != 4000 {
		t.Fatalf("mensaje de 4000: %d", utf8.RuneCountInString(m.Text))
	}
	for _, bad := range []string{"", " \r\n\t ", "\x00\x01", strings.Repeat("a", 4001), "a" + strings.Repeat("\n", 3999) + "b"} {
		w.fail(proto.CmdSend, proto.SendData{Conv: gen, Text: bad}, proto.ErrBadRequest)
	}
}

func TestReadEvents(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	gen := x.wAna.general()
	grp := x.wAna.create(proto.KindGroup, "equipo", x.beto.User.ID)
	m1 := x.wAna.sendText(gen, "uno")
	m2 := x.wAna.sendText(gen, "dos")
	m3 := x.wAna.sendText(gen, "tres")
	x.wAna.sendText(grp.ID, "en el grupo")
	wBeto2 := e.dial(x.beto.Token)
	all := []*wsClient{x.wAna, x.wBeto, x.wCaro, wBeto2}
	settleAll([]string{proto.EvMessage, proto.EvConv}, all...)

	readEv := func(w *wsClient) proto.ReadEvent {
		t.Helper()
		var re proto.ReadEvent
		ev := w.expect(proto.EvRead)
		if ev.Unpack(&re); ev.Ref != "" {
			t.Fatalf("EvRead con Ref: %+v", ev)
		}
		return re
	}
	// sync makes sure beto's fire-and-forget read was processed.
	sync := func() { t.Helper(); settleAll(nil, all...) }

	x.wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: gen, Msg: m2.ID})
	want := proto.ReadEvent{Conv: gen, User: x.beto.User.ID, Msg: m2.ID}
	for _, w := range []*wsClient{x.wAna, x.wCaro, wBeto2} {
		if re := readEv(w); re != want {
			t.Fatalf("EvRead: %+v", re)
		}
	}
	sync()
	x.wBeto.never(proto.EvRead) // not to the connection that read

	// Never backwards, and nothing is announced when it does not move.
	x.wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: gen, Msg: m1.ID})
	x.wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: gen, Msg: m2.ID})
	x.wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: gen, Msg: 0})
	x.wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: gen, Msg: -5})
	sync()
	for _, w := range all {
		w.never(proto.EvRead)
	}
	// Beyond the newest message: clamped to it.
	x.wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: gen, Msg: m3.ID + 1000})
	if re := readEv(x.wAna); re.Msg != m3.ID {
		t.Fatalf("marca sin acotar: %+v", re)
	}
	readEv(x.wCaro)
	readEv(wBeto2)
	// The group's newest message has a higher ID than m3, but the clamp is
	// per conversation.
	x.wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: gen, Msg: m3.ID + 1})
	sync()
	x.wAna.never(proto.EvRead)

	// Only members hear about it; non-members cannot set marks.
	x.wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: grp.ID, Msg: 1 << 40})
	if re := readEv(x.wAna); re.Conv != grp.ID || re.User != x.beto.User.ID {
		t.Fatalf("EvRead del grupo: %+v", re)
	}
	readEv(wBeto2)
	sync()
	x.wCaro.never(proto.EvRead)
	x.wCaro.fail(proto.CmdRead, proto.ReadData{Conv: grp.ID, Msg: 1}, proto.ErrForbidden)

	// Reads: every other member's mark, never your own.
	marks := func(c proto.Conversation) map[int64]int64 {
		out := map[int64]int64{}
		for _, r := range c.Reads {
			if _, dup := out[r.User]; dup {
				t.Fatalf("marca repetida: %+v", c.Reads)
			}
			out[r.User] = r.Msg
		}
		return out
	}
	// caro registered before any message and has read nothing since.
	got := marks(e.readyConv(x.ana.Token, gen))
	if len(got) != 2 || got[x.beto.User.ID] != m3.ID || got[x.caro.User.ID] != 0 {
		t.Fatalf("Reads para ana: %+v", got)
	}
	got = marks(e.readyConv(x.beto.Token, gen))
	if _, own := got[x.beto.User.ID]; own || len(got) != 2 || got[x.caro.User.ID] != 0 {
		t.Fatalf("Reads para beto: %+v", got)
	}
	if _, mine := got[x.ana.User.ID]; !mine {
		t.Fatalf("falta la marca de ana: %+v", got)
	}
	if got := marks(e.readyConv(x.ana.Token, grp.ID)); len(got) != 1 || got[x.beto.User.ID] == 0 {
		t.Fatalf("Reads del grupo: %+v", got)
	}
	// EvConv carries them too; listings of channels you are not in do not.
	ch := x.wAna.create(proto.KindChannel, "avisos")
	x.wAna.sendText(ch.ID, "aviso")
	var joinedView proto.Conversation
	var cd proto.ChannelsData
	x.wBeto.ok(proto.CmdChannels, nil, proto.EvChannels, &cd)
	for _, c := range cd.Channels {
		switch c.ID {
		case ch.ID:
			if c.Joined || c.Reads != nil || c.Last != nil || c.Muted {
				t.Fatalf("canal ajeno con datos de miembro: %+v", c)
			}
		case gen:
			if len(c.Reads) != 2 {
				t.Fatalf("canal propio sin Reads: %+v", c)
			}
		}
	}
	x.wBeto.ok(proto.CmdJoin, proto.ConvRef{Conv: ch.ID}, proto.EvConv, &joinedView)
	if got := marks(joinedView); len(got) != 1 || got[x.ana.User.ID] != 0 {
		// ana wrote the only message but never sent CmdRead for it.
		t.Fatalf("Reads en EvConv: %+v", joinedView.Reads)
	}
	if got := marks(x.wAna.convEv(ch.ID)); len(got) != 1 {
		t.Fatalf("Reads en el EvConv de ana: %+v", got)
	}
}

func TestSearch(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	gen := x.wAna.general()
	grp := x.wAna.create(proto.KindGroup, "equipo", x.beto.User.ID)

	a := x.wAna.sendText(gen, "Me encanta esta CANCIÓN")
	b := x.wBeto.sendText(gen, "que cancion?")
	x.wAna.sendText(gen, "nada que ver")
	c := x.wAna.sendText(grp.ID, "la canción secreta\ndel equipo, mañana")
	resp, body := e.upload(x.beto.Token, gen, "Canción-Ñandú.mp3", []byte("mp3"))
	var f proto.Message
	if json.Unmarshal(body, &f); resp.StatusCode != 200 {
		t.Fatalf("subida: %d", resp.StatusCode)
	}

	// Case and accents are ignored, in the query and in the text; newest first.
	for _, q := range []string{"cancion", "CANCIÓN", "  Canción ", "cancio\u0301n", "canciòn"} {
		sd := x.wBeto.search(proto.SearchReq{Query: q})
		if !sameOrder(msgIDs(sd.Messages), f.ID, c.ID, b.ID, a.ID) || sd.More || sd.Next != 0 {
			t.Fatalf("búsqueda %q: %v more=%v next=%d", q, msgIDs(sd.Messages), sd.More, sd.Next)
		}
		if sd.Query != strings.TrimSpace(q) || sd.Conv != 0 {
			t.Fatalf("eco de la búsqueda: %+v", sd)
		}
		if sd.Messages[0].File == nil || sd.Messages[0].File.Name != "Canción-Ñandú.mp3" || sd.Messages[3].FromName != "ana" || sd.Messages[1].Conv != grp.ID {
			t.Fatalf("mensajes encontrados: %+v", sd.Messages)
		}
	}
	if sd := x.wBeto.search(proto.SearchReq{Query: "nandu"}); !sameOrder(msgIDs(sd.Messages), f.ID) {
		t.Fatalf("búsqueda por nombre de archivo: %v", msgIDs(sd.Messages))
	}
	if sd := x.wBeto.search(proto.SearchReq{Query: "secreta del EQUIPO, manana"}); !sameOrder(msgIDs(sd.Messages), c.ID) {
		t.Fatalf("búsqueda a través de un salto de línea: %v", msgIDs(sd.Messages))
	}
	if sd := x.wBeto.search(proto.SearchReq{Query: "no existe esto"}); sd.Messages == nil || len(sd.Messages) != 0 || sd.More {
		t.Fatalf("búsqueda vacía: %+v", sd)
	}

	// Only your conversations: caro is not in the group.
	if sd := x.wCaro.search(proto.SearchReq{Query: "cancion"}); !sameOrder(msgIDs(sd.Messages), f.ID, b.ID, a.ID) {
		t.Fatalf("caro encontró mensajes ajenos: %v", msgIDs(sd.Messages))
	}
	if sd := x.wCaro.search(proto.SearchReq{Query: "secreta"}); len(sd.Messages) != 0 {
		t.Fatalf("caro encontró el secreto: %+v", sd.Messages)
	}
	x.wCaro.fail(proto.CmdSearch, proto.SearchReq{Query: "secreta", Conv: grp.ID}, proto.ErrForbidden)
	x.wCaro.fail(proto.CmdSearch, proto.SearchReq{Query: "secreta", Conv: 999999}, proto.ErrNotFound)
	// One conversation.
	if sd := x.wBeto.search(proto.SearchReq{Query: "cancion", Conv: grp.ID}); !sameOrder(msgIDs(sd.Messages), c.ID) || sd.Conv != grp.ID {
		t.Fatalf("búsqueda en el grupo: %+v", sd)
	}
	if sd := x.wBeto.search(proto.SearchReq{Query: "cancion", Conv: gen}); !sameOrder(msgIDs(sd.Messages), f.ID, b.ID, a.ID) {
		t.Fatalf("búsqueda en #general: %v", msgIDs(sd.Messages))
	}
	// After leaving, the group is out of reach.
	x.wBeto.ok(proto.CmdLeave, proto.ConvRef{Conv: grp.ID}, proto.EvConvGone, nil)
	if sd := x.wBeto.search(proto.SearchReq{Query: "cancion"}); !sameOrder(msgIDs(sd.Messages), f.ID, b.ID, a.ID) {
		t.Fatalf("búsqueda tras salir del grupo: %v", msgIDs(sd.Messages))
	}

	// Query length.
	for _, bad := range []string{"", " a ", "\u0301\u0301", strings.Repeat("a", 101)} {
		x.wAna.fail(proto.CmdSearch, proto.SearchReq{Query: bad}, proto.ErrBadRequest)
	}
	x.wAna.search(proto.SearchReq{Query: strings.Repeat("ñ", 100)})
	x.wAna.search(proto.SearchReq{Query: "ñu"})

	// Edited text is what gets searched; deleted messages disappear.
	x.wBeto.ok(proto.CmdEdit, proto.EditData{Msg: b.ID, Text: "que tema?"}, proto.EvEdited, nil)
	x.wAna.ok(proto.CmdDelete, proto.MsgRef{Msg: a.ID}, proto.EvDeleted, nil)
	if sd := x.wAna.search(proto.SearchReq{Query: "cancion", Conv: gen}); !sameOrder(msgIDs(sd.Messages), f.ID) {
		t.Fatalf("búsqueda tras editar y borrar: %v", msgIDs(sd.Messages))
	}
}

func sameOrder(got []int64, want ...int64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestSearchPaging(t *testing.T) {
	e := newEnv(t, nil)
	ana := e.register("ana", nil)
	w := e.dial(ana.Token)
	gen := w.general()
	// 30 messages; every third one matches (10 matches).
	var all, hits []int64
	for i := 0; i < 30; i++ {
		text := fmt.Sprintf("relleno %d", i)
		if i%3 == 0 {
			text = fmt.Sprintf("aguja %d", i)
		}
		m := w.sendText(gen, text)
		all = append(all, m.ID)
		if i%3 == 0 {
			hits = append([]int64{m.ID}, hits...) // newest first
		}
	}

	// collect follows More/Next to the end and returns what it found.
	collect := func(limit int) (found []int64, pages int) {
		t.Helper()
		var before int64
		for {
			sd := w.search(proto.SearchReq{Query: "aguja", Before: before, Limit: limit})
			pages++
			if limit > 0 && len(sd.Messages) > limit {
				t.Fatalf("página de %d con límite %d", len(sd.Messages), limit)
			}
			found = append(found, msgIDs(sd.Messages)...)
			if !sd.More {
				if sd.Next != 0 {
					t.Fatalf("Next sin More: %+v", sd)
				}
				return found, pages
			}
			if sd.Next <= 0 || (before != 0 && sd.Next >= before) {
				t.Fatalf("Next no avanza: before=%d next=%d", before, sd.Next)
			}
			if n := len(sd.Messages); n > 0 && sd.Next > sd.Messages[n-1].ID {
				t.Fatalf("Next %d por encima del último resultado %d", sd.Next, sd.Messages[n-1].ID)
			}
			before = sd.Next
			if pages > 100 {
				t.Fatal("la paginación no termina")
			}
		}
	}

	// Paging by result limit: no duplicates, nothing skipped.
	if found, pages := collect(4); !sameOrder(found, hits...) || pages != 3 {
		t.Fatalf("paginación por límite: %v en %d páginas", found, pages)
	}
	if found, pages := collect(0); !sameOrder(found, hits...) || pages != 1 {
		t.Fatalf("una sola página: %v en %d páginas", found, pages)
	}
	// Exactly as many matches as the limit, with only non-matching rows left.
	sd := w.search(proto.SearchReq{Query: "aguja", Limit: 10})
	if len(sd.Messages) != 10 || sd.More {
		// all[0] is the oldest match, so nothing is left after it.
		t.Fatalf("límite exacto: %d more=%v", len(sd.Messages), sd.More)
	}
	sd = w.search(proto.SearchReq{Query: "aguja", Limit: 9})
	if len(sd.Messages) != 9 || !sd.More || sd.Next != sd.Messages[8].ID {
		t.Fatalf("límite 9: %d more=%v next=%d", len(sd.Messages), sd.More, sd.Next)
	}
	if sd = w.search(proto.SearchReq{Query: "aguja", Before: sd.Next}); !sameOrder(msgIDs(sd.Messages), all[0]) || sd.More {
		t.Fatalf("continuación: %+v", sd)
	}
	// The limit is capped at 100 and Before is exclusive.
	if sd = w.search(proto.SearchReq{Query: "relleno", Limit: 100000, Before: all[2]}); !sameOrder(msgIDs(sd.Messages), all[1]) {
		t.Fatalf("Before exclusivo: %v", msgIDs(sd.Messages))
	}

	// Paging by scan budget: a page can come back short or empty with More
	// set, and Next lower than its last match.
	e.srv.mu.Lock()
	e.srv.searchScan = 7
	e.srv.mu.Unlock()
	sd = w.search(proto.SearchReq{Query: "aguja"})
	if len(sd.Messages) != 2 || !sd.More || sd.Next != all[23] || sd.Next >= sd.Messages[1].ID {
		// Scanned all[29..23]; matches are all[27] and all[24].
		t.Fatalf("primera página acotada: %v more=%v next=%d", msgIDs(sd.Messages), sd.More, sd.Next)
	}
	if found, pages := collect(0); !sameOrder(found, hits...) || pages != 5 {
		t.Fatalf("paginación por presupuesto: %v en %d páginas", found, pages)
	}
	if found, _ := collect(1); !sameOrder(found, hits...) {
		t.Fatalf("presupuesto y límite juntos: %v", found)
	}
	// A page with no match at all still lets the client continue.
	sd = w.search(proto.SearchReq{Query: "aguja 0"})
	if len(sd.Messages) != 0 || !sd.More || sd.Next != all[23] {
		t.Fatalf("página vacía: %+v", sd)
	}
	// The budget ending exactly on the last row is the end, not "more".
	e.srv.mu.Lock()
	e.srv.searchScan = 30
	e.srv.mu.Unlock()
	if sd = w.search(proto.SearchReq{Query: "aguja"}); len(sd.Messages) != 10 || sd.More || sd.Next != 0 {
		t.Fatalf("presupuesto exacto: %d more=%v next=%d", len(sd.Messages), sd.More, sd.Next)
	}
}

func TestMute(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	gen := x.wAna.general()
	grp := x.wAna.create(proto.KindGroup, "equipo", x.beto.User.ID)
	wBeto2 := e.dial(x.beto.Token)
	settleAll([]string{proto.EvConv}, x.wAna, x.wBeto, x.wCaro, wBeto2)
	if c, _ := wBeto2.conv(gen); c.Muted {
		t.Fatalf("silenciada de entrada: %+v", c)
	}

	var c proto.Conversation
	x.wBeto.ok(proto.CmdMute, proto.MuteData{Conv: gen, On: true}, proto.EvConv, &c)
	if c.ID != gen || !c.Muted || !c.Joined || c.Members != 3 {
		t.Fatalf("EvConv tras silenciar: %+v", c)
	}
	// The other session of the same user learns it; nobody else does.
	if other := wBeto2.convEv(gen); !other.Muted {
		t.Fatalf("la otra sesión no se enteró: %+v", other)
	}
	x.wBeto.never(proto.EvConv) // just the reply
	x.wAna.never(proto.EvConv)
	x.wCaro.never(proto.EvConv)

	// It is per member and per conversation, and it is persisted.
	if c := e.readyConv(x.beto.Token, gen); !c.Muted {
		t.Fatalf("ready sin Muted: %+v", c)
	}
	if c := e.readyConv(x.beto.Token, grp.ID); c.Muted {
		t.Fatalf("se silenció otra conversación: %+v", c)
	}
	if c := e.readyConv(x.ana.Token, gen); c.Muted {
		t.Fatalf("se silenció para otro usuario: %+v", c)
	}
	// A muted conversation still counts unread, and later EvConv keep the flag.
	x.wAna.sendText(gen, "hola")
	if c := e.readyConv(x.beto.Token, gen); !c.Muted || c.Unread != 1 {
		t.Fatalf("no leídos en una conversación silenciada: %+v", c)
	}
	var cd proto.ChannelsData
	x.wBeto.ok(proto.CmdChannels, nil, proto.EvChannels, &cd)
	if len(cd.Channels) != 1 || !cd.Channels[0].Muted {
		t.Fatalf("canales: %+v", cd.Channels)
	}

	// Members only.
	x.wCaro.fail(proto.CmdMute, proto.MuteData{Conv: grp.ID, On: true}, proto.ErrForbidden)
	x.wCaro.fail(proto.CmdMute, proto.MuteData{Conv: 999999, On: true}, proto.ErrNotFound)

	// Off again; repeating is harmless.
	wBeto2.drain(proto.EvConv)
	var off proto.Conversation // a fresh value: omitted fields would keep the old ones
	x.wBeto.ok(proto.CmdMute, proto.MuteData{Conv: gen, On: false}, proto.EvConv, &off)
	if off.Muted || off.ID != gen {
		t.Fatalf("EvConv tras reactivar: %+v", off)
	}
	if other := wBeto2.convEv(gen); other.Muted {
		t.Fatalf("la otra sesión: %+v", other)
	}
	x.wBeto.ok(proto.CmdMute, proto.MuteData{Conv: gen, On: false}, proto.EvConv, nil)
	if c := e.readyConv(x.beto.Token, gen); c.Muted {
		t.Fatalf("ready tras reactivar: %+v", c)
	}

	// Survives a restart.
	x.wBeto.ok(proto.CmdMute, proto.MuteData{Conv: grp.ID, On: true}, proto.EvConv, nil)
	e.stop()
	e2 := newEnvAt(t, e.dir, nil)
	if c := e2.readyConv(x.beto.Token, grp.ID); !c.Muted {
		t.Fatalf("Muted tras reiniciar: %+v", c)
	}
	if c := e2.readyConv(x.ana.Token, grp.ID); c.Muted {
		t.Fatalf("Muted de otro tras reiniciar: %+v", c)
	}
}

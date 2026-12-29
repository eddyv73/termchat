package server

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eddyv73/termchat/internal/proto"
)

func TestRegisterLoginInvite(t *testing.T) {
	e := newEnv(t, nil)

	// The first user needs no invite and becomes admin.
	ana, st, _ := e.tryRegister("Ana", "")
	if st != 200 || !ana.User.Admin || ana.User.Name != "ana" || ana.Token == "" {
		t.Fatalf("primer registro: %d %+v", st, ana)
	}
	wAna := e.dial(ana.Token)
	if !wAna.ready.Me.Admin || wAna.ready.Me.ID != ana.User.ID {
		t.Fatalf("ready.me: %+v", wAna.ready.Me)
	}

	// After that an invite is mandatory.
	if _, st, ed := e.tryRegister("beto", ""); st != 403 || ed.Code != proto.ErrInvite {
		t.Fatalf("sin invitación: %d %+v", st, ed)
	}
	if _, st, ed := e.tryRegister("beto", "AAAA-BBBB-CCCC-DDDD"); st != 403 || ed.Code != proto.ErrInvite {
		t.Fatalf("invitación falsa: %d %+v", st, ed)
	}

	code := wAna.mkInvite()
	beto, st, ed := e.tryRegister("beto", strings.ToLower(code))
	if st != 200 || beto.User.Admin {
		t.Fatalf("registro con invitación: %d %+v %+v", st, ed, beto)
	}
	// Everyone already connected hears about the newcomer.
	var nu proto.User
	wAna.expect(proto.EvUser).Unpack(&nu)
	if nu.ID != beto.User.ID || nu.Name != "beto" {
		t.Fatalf("EvUser: %+v", nu)
	}
	// Single use.
	if _, st, ed := e.tryRegister("caro", code); st != 403 || ed.Code != proto.ErrInvite {
		t.Fatalf("invitación reutilizada: %d %+v", st, ed)
	}
	// A taken name is a conflict and must not burn the invite.
	code2 := wAna.mkInvite()
	if _, st, ed := e.tryRegister("BETO", code2); st != 409 || ed.Code != proto.ErrConflict {
		t.Fatalf("nombre repetido: %d %+v", st, ed)
	}
	if _, st, ed := e.tryRegister("caro", code2); st != 200 {
		t.Fatalf("la invitación debía seguir viva: %d %+v", st, ed)
	}

	// Validation.
	for _, name := range []string{"a", "con espacio", "ñandú", strings.Repeat("x", 25)} {
		if _, st, ed := e.tryRegister(name, wAna.mkInvite()); st != 400 || ed.Code != proto.ErrBadRequest {
			t.Fatalf("usuario %q: %d %+v", name, st, ed)
		}
	}
	var a proto.AuthResp
	if st, ed := e.postJSON("/api/register", proto.RegisterReq{Username: "dani", Password: "corta", Invite: wAna.mkInvite()}, &a); st != 400 || ed.Code != proto.ErrBadRequest {
		t.Fatalf("contraseña corta: %d %+v", st, ed)
	}

	// A non-admin cannot mint invites.
	wBeto := e.dial(beto.Token)
	wBeto.fail(proto.CmdMkInvite, nil, proto.ErrForbidden)

	// Login.
	if st, ed := e.postJSON("/api/login", proto.LoginReq{Username: " Beto ", Password: testPass}, &a); st != 200 || a.User.ID != beto.User.ID || a.Token == "" || a.Token == beto.Token {
		t.Fatalf("login: %d %+v %+v", st, ed, a)
	}
	e.dial(a.Token) // the new token works
	if st, ed := e.postJSON("/api/login", proto.LoginReq{Username: "beto", Password: "equivocada1"}, &a); st != 401 || ed.Code != proto.ErrAuth {
		t.Fatalf("contraseña mala: %d %+v", st, ed)
	}
	if st, ed := e.postJSON("/api/login", proto.LoginReq{Username: "nadie", Password: testPass}, &a); st != 401 || ed.Code != proto.ErrAuth {
		t.Fatalf("usuario inexistente: %d %+v", st, ed)
	}

	// Tokens and passwords are stored only as hashes.
	raw, _ := os.ReadFile(filepath.Join(e.dir, "termchat.db"))
	wal, _ := os.ReadFile(filepath.Join(e.dir, "termchat.db-wal"))
	raw = append(raw, wal...)
	for _, secret := range []string{ana.Token, beto.Token, testPass, code} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("secreto en claro en la base de datos: %q", secret)
		}
	}
}

func TestOpenRegistration(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.OpenRegistration = true })
	e.register("ana", nil)
	b, st, ed := e.tryRegister("beto", "")
	if st != 200 || b.User.Admin {
		t.Fatalf("registro abierto: %d %+v %+v", st, ed, b)
	}
}

func TestAuthRequired(t *testing.T) {
	e := newEnv(t, nil)
	e.register("ana", nil)
	for _, tok := range []string{"", "no-es-un-token"} {
		req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/ws", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, body := e.do(req)
		if resp.StatusCode != 401 || errCode(t, body) != proto.ErrAuth {
			t.Fatalf("/ws con token %q: %d %s", tok, resp.StatusCode, body)
		}
		if resp, body := e.download(tok, 1); resp.StatusCode != 401 {
			t.Fatalf("descarga con token %q: %d %s", tok, resp.StatusCode, body)
		}
		if resp, body := e.upload(tok, 1, "a.txt", []byte("x")); resp.StatusCode != 401 {
			t.Fatalf("subida con token %q: %d %s", tok, resp.StatusCode, body)
		}
	}
}

func TestSendFanoutPresenceTyping(t *testing.T) {
	e := newEnv(t, nil)
	ana := e.register("ana", nil)
	wAna := e.dial(ana.Token)
	beto := e.register("beto", wAna)
	wAna.expect(proto.EvUser)

	// Presence: online on the first connection only.
	wBeto := e.dial(beto.Token)
	var p proto.PresenceData
	wAna.expect(proto.EvPresence).Unpack(&p)
	if p.User != beto.User.ID || !p.Online {
		t.Fatalf("presencia: %+v", p)
	}
	wBeto2 := e.dial(beto.Token)
	wAna.never(proto.EvPresence)

	// Ready carries everyone with presence, and #general with 2 members.
	if len(wBeto.ready.Users) != 2 {
		t.Fatalf("usuarios en ready: %+v", wBeto.ready.Users)
	}
	for _, u := range wBeto.ready.Users {
		if !u.Online {
			t.Fatalf("%s debería estar en línea", u.Name)
		}
	}
	gen := wBeto.general()
	if c, _ := wBeto.conv(gen); c.Members != 2 || !c.Joined {
		t.Fatalf("#general: %+v", c)
	}
	if wBeto.ready.MaxFileBytes != defaultMaxFileBytes {
		t.Fatalf("max_file_bytes: %d", wBeto.ready.MaxFileBytes)
	}

	// Send: the sender gets the echo with Ref, everyone else without.
	m := wAna.sendText(gen, "  hola a todos  ")
	if m.Text != "hola a todos" || m.From != ana.User.ID || m.FromName != "ana" || m.Conv != gen || m.ID == 0 || m.At == 0 {
		t.Fatalf("mensaje: %+v", m)
	}
	for _, w := range []*wsClient{wBeto, wBeto2} {
		ev := w.expect(proto.EvMessage)
		var got proto.Message
		ev.Unpack(&got)
		if ev.Ref != "" || got != m {
			t.Fatalf("fan-out: ref=%q %+v", ev.Ref, got)
		}
	}
	wAna.never(proto.EvMessage) // exactly one copy for the sender

	// Validation.
	wAna.fail(proto.CmdSend, proto.SendData{Conv: gen, Text: "   "}, proto.ErrBadRequest)
	wAna.fail(proto.CmdSend, proto.SendData{Conv: gen, Text: strings.Repeat("x", 4001)}, proto.ErrBadRequest)
	wAna.sendText(gen, strings.Repeat("ñ", 4000))
	wAna.fail(proto.CmdSend, proto.SendData{Conv: 9999, Text: "hola"}, proto.ErrNotFound)
	wAna.fail("no-existe", nil, proto.ErrBadRequest)

	// Typing goes to the other members only.
	wAna.send(proto.CmdTyping, "", proto.ConvRef{Conv: gen})
	var ty proto.TypingData
	wBeto.expect(proto.EvTyping).Unpack(&ty)
	if ty.User != ana.User.ID || ty.Conv != gen {
		t.Fatalf("typing: %+v", ty)
	}
	wAna.never(proto.EvTyping)

	// Offline only when the last connection goes away.
	wBeto2.close()
	wAna.never(proto.EvPresence)
	wBeto.close()
	wAna.expect(proto.EvPresence).Unpack(&p)
	if p.User != beto.User.ID || p.Online {
		t.Fatalf("presencia al salir: %+v", p)
	}
}

func TestPrivacy(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()

	group := x.wAna.create(proto.KindGroup, "equipo", x.beto.User.ID)
	var dm proto.Conversation
	x.wAna.ok(proto.CmdDM, proto.UserRef{User: x.beto.User.ID}, proto.EvConv, &dm)
	channel := x.wAna.create(proto.KindChannel, "dev")

	// A file in the group, to try to steal it.
	resp, body := e.upload(x.ana.Token, group.ID, "plan.txt", []byte("plan secreto"))
	if resp.StatusCode != 200 {
		t.Fatalf("subida: %d %s", resp.StatusCode, body)
	}
	var fm proto.Message
	json.Unmarshal(body, &fm)

	for _, conv := range []int64{group.ID, dm.ID, channel.ID} {
		secret := x.wAna.sendText(conv, "solo para miembros")

		x.wCaro.fail(proto.CmdSend, proto.SendData{Conv: conv, Text: "me cuelo"}, proto.ErrForbidden)
		x.wCaro.fail(proto.CmdHistory, proto.HistoryReq{Conv: conv}, proto.ErrForbidden)
		x.wCaro.fail(proto.CmdMembers, proto.ConvRef{Conv: conv}, proto.ErrForbidden)
		x.wCaro.fail(proto.CmdTyping, proto.ConvRef{Conv: conv}, proto.ErrForbidden)
		x.wCaro.fail(proto.CmdRead, proto.ReadData{Conv: conv, Msg: secret.ID}, proto.ErrForbidden)
		x.wCaro.fail(proto.CmdLeave, proto.ConvRef{Conv: conv}, proto.ErrForbidden)
		x.wCaro.fail(proto.CmdInvite, proto.InviteData{Conv: conv, User: x.caro.User.ID}, proto.ErrForbidden)
		x.wCaro.fail(proto.CmdDelete, proto.MsgRef{Msg: secret.ID}, proto.ErrNotFound)
		if resp, body := e.upload(x.caro.Token, conv, "x.txt", []byte("x")); resp.StatusCode != 403 || errCode(t, body) != proto.ErrForbidden {
			t.Fatalf("subida de no miembro a %d: %d %s", conv, resp.StatusCode, body)
		}
	}
	// Private conversations cannot be joined.
	x.wCaro.fail(proto.CmdJoin, proto.ConvRef{Conv: group.ID}, proto.ErrNotFound)
	x.wCaro.fail(proto.CmdJoin, proto.ConvRef{Conv: dm.ID}, proto.ErrNotFound)

	if resp, body := e.download(x.caro.Token, fm.File.ID); resp.StatusCode != 403 || bytes.Contains(body, []byte("plan secreto")) {
		t.Fatalf("descarga de no miembro: %d %s", resp.StatusCode, body)
	}
	if resp, body := e.download(x.beto.Token, fm.File.ID); resp.StatusCode != 200 || string(body) != "plan secreto" {
		t.Fatalf("descarga de miembro: %d %s", resp.StatusCode, body)
	}

	// Caro received none of it: no messages, no typing, no conversations.
	x.wCaro.never(proto.EvMessage)
	x.wCaro.never(proto.EvConv)
	x.wCaro.never(proto.EvTyping)

	// A fresh session shows Caro only #general.
	w := e.dial(x.caro.Token)
	if len(w.ready.Convs) != 1 || w.ready.Convs[0].Name != proto.GeneralChannel {
		t.Fatalf("convs de caro: %+v", w.ready.Convs)
	}

	// The channel opens up once joined; earlier history is then visible.
	var joined proto.Conversation
	x.wCaro.ok(proto.CmdJoin, proto.ConvRef{Conv: channel.ID}, proto.EvConv, &joined)
	if !joined.Joined || joined.Members != 2 || joined.Unread != 0 {
		t.Fatalf("join: %+v", joined)
	}
	if h := x.wCaro.history(channel.ID, 0, 0); len(h.Messages) != 1 {
		t.Fatalf("historial tras unirse: %+v", h)
	}
	x.wCaro.sendText(channel.ID, "ya entré")
}

func TestConversations(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	gen := x.wAna.general()

	// Channels: unique names, listable by everyone with Joined set.
	dev := x.wAna.create(proto.KindChannel, "Dev")
	if dev.Name != "dev" || dev.Kind != proto.KindChannel || !dev.Joined || dev.Members != 1 {
		t.Fatalf("canal: %+v", dev)
	}
	x.wBeto.fail(proto.CmdCreate, proto.CreateData{Kind: proto.KindChannel, Name: "dev"}, proto.ErrConflict)
	x.wBeto.fail(proto.CmdCreate, proto.CreateData{Kind: proto.KindChannel, Name: proto.GeneralChannel}, proto.ErrConflict)
	x.wBeto.fail(proto.CmdCreate, proto.CreateData{Kind: proto.KindChannel, Name: "x"}, proto.ErrBadRequest)
	x.wBeto.fail(proto.CmdCreate, proto.CreateData{Kind: proto.KindDM, Name: "hola"}, proto.ErrBadRequest)
	var cd proto.ChannelsData
	x.wBeto.ok(proto.CmdChannels, nil, proto.EvChannels, &cd)
	if len(cd.Channels) != 2 {
		t.Fatalf("canales: %+v", cd.Channels)
	}
	for _, c := range cd.Channels {
		if want := c.Name == proto.GeneralChannel; c.Joined != want {
			t.Fatalf("joined de %s: %+v", c.Name, c)
		}
	}

	// Joining refreshes the member count for those already inside.
	x.wBeto.ok(proto.CmdJoin, proto.ConvRef{Conv: dev.ID}, proto.EvConv, nil)
	upd := x.wAna.convEv(dev.ID)
	if upd.Members != 2 {
		t.Fatalf("EvConv tras join: %+v", upd)
	}
	// Leaving: the leaver gets conv_gone, the rest a new count.
	var gone proto.ConvRef
	x.wBeto.ok(proto.CmdLeave, proto.ConvRef{Conv: dev.ID}, proto.EvConvGone, &gone)
	upd = x.wAna.convEv(dev.ID)
	if gone.Conv != dev.ID || upd.Members != 1 {
		t.Fatalf("leave: %+v %+v", gone, upd)
	}
	x.wBeto.fail(proto.CmdSend, proto.SendData{Conv: dev.ID, Text: "ya no"}, proto.ErrForbidden)
	x.wBeto.fail(proto.CmdLeave, proto.ConvRef{Conv: gen}, proto.ErrForbidden)

	// Groups: initial members are told; only members can invite.
	grp := x.wAna.create(proto.KindGroup, "equipo", x.beto.User.ID)
	if grp.Members != 2 || grp.Kind != proto.KindGroup {
		t.Fatalf("grupo: %+v", grp)
	}
	upd = x.wBeto.convEv(grp.ID)
	if !upd.Joined || upd.Name != "equipo" || upd.Members != 2 {
		t.Fatalf("EvConv del invitado inicial: %+v", upd)
	}
	x.wAna.fail(proto.CmdCreate, proto.CreateData{Kind: proto.KindGroup, Name: "otro", Members: []int64{9999}}, proto.ErrNotFound)
	x.wAna.fail(proto.CmdInvite, proto.InviteData{Conv: gen, User: x.caro.User.ID}, proto.ErrBadRequest)
	x.wBeto.ok(proto.CmdInvite, proto.InviteData{Conv: grp.ID, User: x.caro.User.ID}, proto.EvOK, nil)
	upd = x.wCaro.convEv(grp.ID)
	if !upd.Joined || upd.Members != 3 {
		t.Fatalf("EvConv del invitado: %+v", upd)
	}
	upd = x.wAna.convEv(grp.ID)
	if upd.Members != 3 {
		t.Fatalf("conteo tras invitar: %+v", upd)
	}
	var md proto.MembersData
	x.wCaro.ok(proto.CmdMembers, proto.ConvRef{Conv: grp.ID}, proto.EvMembers, &md)
	if len(md.Users) != 3 || md.Users[0].Name != "ana" || !md.Users[0].Online || !md.Users[0].Admin {
		t.Fatalf("miembros: %+v", md)
	}
	x.wCaro.sendText(grp.ID, "gracias por invitar")

	// DMs: one per pair, whoever asks; the peer is told on creation.
	var dm1, dm2 proto.Conversation
	x.wAna.ok(proto.CmdDM, proto.UserRef{User: x.beto.User.ID}, proto.EvConv, &dm1)
	peer := x.wBeto.convEv(dm1.ID)
	x.wBeto.ok(proto.CmdDM, proto.UserRef{User: x.ana.User.ID}, proto.EvConv, &dm2)
	if dm1.ID != dm2.ID || dm1.Kind != proto.KindDM || dm1.Peer != x.beto.User.ID || dm2.Peer != x.ana.User.ID || dm1.Members != 2 || dm1.Name != "" {
		t.Fatalf("dm: %+v %+v", dm1, dm2)
	}
	if peer.Peer != x.ana.User.ID || !peer.Joined {
		t.Fatalf("EvConv del par: %+v", peer)
	}
	x.wAna.fail(proto.CmdDM, proto.UserRef{User: x.ana.User.ID}, proto.ErrBadRequest)
	x.wAna.fail(proto.CmdDM, proto.UserRef{User: 9999}, proto.ErrNotFound)
	x.wAna.fail(proto.CmdLeave, proto.ConvRef{Conv: dm1.ID}, proto.ErrBadRequest)

	// A group nobody is left in disappears with its contents.
	for _, w := range []*wsClient{x.wAna, x.wBeto, x.wCaro} {
		w.ok(proto.CmdLeave, proto.ConvRef{Conv: grp.ID}, proto.EvConvGone, nil)
	}
	x.wAna.fail(proto.CmdHistory, proto.HistoryReq{Conv: grp.ID}, proto.ErrNotFound)
}

func TestHistoryPaging(t *testing.T) {
	e := newEnv(t, nil)
	ana := e.register("ana", nil)
	w := e.dial(ana.Token)
	gen := w.general()

	const total = 120
	ids := make([]int64, total)
	for i := range ids {
		ids[i] = w.sendText(gen, "mensaje "+string(rune('a'+i%26))).ID
		if i > 0 && ids[i] <= ids[i-1] {
			t.Fatalf("los IDs no crecen: %d luego %d", ids[i-1], ids[i])
		}
	}

	var got []int64
	before := int64(0)
	for page := 0; ; page++ {
		h := w.history(gen, before, 0)
		wantLen, wantMore := 50, true
		if page == 2 {
			wantLen, wantMore = 20, false
		}
		if len(h.Messages) != wantLen || h.More != wantMore || h.Conv != gen {
			t.Fatalf("página %d: %d mensajes, more=%v", page, len(h.Messages), h.More)
		}
		for i := 1; i < len(h.Messages); i++ {
			if h.Messages[i].ID <= h.Messages[i-1].ID {
				t.Fatalf("página %d fuera de orden", page)
			}
		}
		page := make([]int64, len(h.Messages))
		for i, m := range h.Messages {
			page[i] = m.ID
			if m.FromName != "ana" || !strings.HasPrefix(m.Text, "mensaje ") {
				t.Fatalf("mensaje del historial: %+v", m)
			}
		}
		got = append(page, got...)
		if !h.More {
			break
		}
		before = h.Messages[0].ID
	}
	if len(got) != total {
		t.Fatalf("se recuperaron %d de %d", len(got), total)
	}
	for i := range got {
		if got[i] != ids[i] {
			t.Fatalf("posición %d: %d != %d", i, got[i], ids[i])
		}
	}
	// Explicit limit, the exact boundary, and the cap.
	if h := w.history(gen, 0, 120); len(h.Messages) != 120 || h.More {
		t.Fatalf("límite exacto: %d more=%v", len(h.Messages), h.More)
	}
	if h := w.history(gen, 0, 10); len(h.Messages) != 10 || !h.More || h.Messages[9].ID != ids[total-1] {
		t.Fatalf("límite 10: %d more=%v", len(h.Messages), h.More)
	}
	for i := 0; i < 90; i++ {
		w.sendText(gen, "relleno")
	}
	if h := w.history(gen, 0, 5000); len(h.Messages) != maxHistory || !h.More {
		t.Fatalf("tope: %d more=%v", len(h.Messages), h.More)
	}
}

func TestUnread(t *testing.T) {
	e := newEnv(t, nil)
	ana := e.register("ana", nil)
	wAna := e.dial(ana.Token)
	gen := wAna.general()
	wAna.sendText(gen, "antes de que llegue beto")
	beto := e.register("beto", wAna)

	unread := func(token string, conv int64) int {
		t.Helper()
		w := e.dial(token)
		defer w.close()
		c, ok := w.conv(conv)
		if !ok {
			t.Fatalf("conversación %d ausente en ready", conv)
		}
		return c.Unread
	}
	// History from before joining is not unread.
	if n := unread(beto.Token, gen); n != 0 {
		t.Fatalf("no leídos al registrarse: %d", n)
	}
	m1 := wAna.sendText(gen, "uno")
	m2 := wAna.sendText(gen, "dos")
	m3 := wAna.sendText(gen, "tres")
	if n := unread(beto.Token, gen); n != 3 {
		t.Fatalf("no leídos: %d, se esperaban 3", n)
	}
	// Your own messages never count.
	if n := unread(ana.Token, gen); n != 0 {
		t.Fatalf("no leídos propios: %d", n)
	}

	wBeto := e.dial(beto.Token)
	wBeto2 := e.dial(beto.Token)
	wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: gen, Msg: m2.ID})
	// The other session of the same user learns the new count.
	upd := wBeto2.convEv(gen)
	if upd.Unread != 1 {
		t.Fatalf("EvConv tras leer: %+v", upd)
	}
	wBeto.never(proto.EvConv) // no reply to the reader itself
	if n := unread(beto.Token, gen); n != 1 {
		t.Fatalf("no leídos tras leer hasta m2: %d", n)
	}
	// The mark never moves backwards.
	wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: gen, Msg: m1.ID})
	wBeto.history(gen, 0, 1) // round trip: the read above has been processed
	if n := unread(beto.Token, gen); n != 1 {
		t.Fatalf("la marca retrocedió: %d", n)
	}
	// A mark beyond the newest message does not hide future ones.
	wBeto.send(proto.CmdRead, "", proto.ReadData{Conv: gen, Msg: m3.ID + 1000})
	wBeto.history(gen, 0, 1)
	if n := unread(beto.Token, gen); n != 0 {
		t.Fatalf("no leídos tras leer todo: %d", n)
	}
	wAna.sendText(gen, "cuatro")
	if n := unread(beto.Token, gen); n != 1 {
		t.Fatalf("no leídos tras mensaje nuevo: %d", n)
	}
	// Channel listings carry unread too.
	var cd proto.ChannelsData
	wBeto.ok(proto.CmdChannels, nil, proto.EvChannels, &cd)
	if len(cd.Channels) != 1 || cd.Channels[0].Unread != 1 {
		t.Fatalf("no leídos en canales: %+v", cd.Channels)
	}
}

func TestFileRoundTrip(t *testing.T) {
	const limit = 64 << 10
	e := newEnv(t, func(c *Config) { c.MaxFileBytes = limit })
	ana := e.register("ana", nil)
	wAna := e.dial(ana.Token)
	beto := e.register("beto", wAna)
	wBeto := e.dial(beto.Token)
	gen := wAna.general()
	if wAna.ready.MaxFileBytes != limit {
		t.Fatalf("max_file_bytes: %d", wAna.ready.MaxFileBytes)
	}

	data := make([]byte, limit) // exactly at the limit is allowed
	rand.Read(data)
	const name = "informe año 2026 (final).pdf"
	resp, body := e.upload(ana.Token, gen, "../../etc/"+name, data)
	if resp.StatusCode != 200 {
		t.Fatalf("subida: %d %s", resp.StatusCode, body)
	}
	var m proto.Message
	if err := json.Unmarshal(body, &m); err != nil || m.File == nil {
		t.Fatalf("respuesta de subida: %s", body)
	}
	if m.File.Name != name || m.File.Size != limit || m.From != ana.User.ID || m.Conv != gen || m.Text != "" {
		t.Fatalf("mensaje de archivo: %+v %+v", m, m.File)
	}
	// Members get it as a normal message, uploader included.
	for _, w := range []*wsClient{wAna, wBeto} {
		var got proto.Message
		w.expect(proto.EvMessage).Unpack(&got)
		if got.ID != m.ID || got.File == nil || *got.File != *m.File {
			t.Fatalf("EvMessage de archivo: %+v", got)
		}
	}
	// And it is in history.
	h := wBeto.history(gen, 0, 0)
	if last := h.Messages[len(h.Messages)-1]; last.File == nil || *last.File != *m.File {
		t.Fatalf("archivo en historial: %+v", last)
	}

	resp, got := e.download(beto.Token, m.File.ID)
	if resp.StatusCode != 200 || !bytes.Equal(got, data) {
		t.Fatalf("descarga: %d, %d bytes", resp.StatusCode, len(got))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") || !strings.Contains(cd, "filename") {
		t.Fatalf("Content-Disposition: %q", cd)
	}
	if resp, _ := e.download(beto.Token, m.File.ID+50); resp.StatusCode != 404 {
		t.Fatalf("archivo inexistente: %d", resp.StatusCode)
	}

	// One byte over: rejected with a declared length...
	big := make([]byte, limit+1)
	resp, body = e.upload(ana.Token, gen, "grande.bin", big)
	if resp.StatusCode != 413 || errCode(t, body) != proto.ErrTooLarge {
		t.Fatalf("archivo grande: %d %s", resp.StatusCode, body)
	}
	// ...and when streamed without one.
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/api/files?conv=1&name=grande.bin", io.NopCloser(bytes.NewReader(big)))
	req.Header.Set("Authorization", "Bearer "+ana.Token)
	resp, body = e.do(req)
	if resp.StatusCode != 413 || errCode(t, body) != proto.ErrTooLarge {
		t.Fatalf("archivo grande por partes: %d %s", resp.StatusCode, body)
	}
	wBeto.never(proto.EvMessage)

	// Bad parameters.
	if resp, _ := e.upload(ana.Token, gen, "", []byte("x")); resp.StatusCode != 400 {
		t.Fatalf("sin nombre: %d", resp.StatusCode)
	}
	if resp, _ := e.upload(ana.Token, 9999, "a.txt", []byte("x")); resp.StatusCode != 404 {
		t.Fatalf("conversación inexistente: %d", resp.StatusCode)
	}
	// Rejected uploads leave nothing behind.
	if entries, _ := os.ReadDir(filepath.Join(e.dir, "files")); len(entries) != 1 {
		t.Fatalf("archivos en disco: %d, se esperaba 1", len(entries))
	}
}

func TestDeletePermissions(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio() // ana is admin
	gen := x.wAna.general()

	mBeto := x.wBeto.sendText(gen, "mensaje de beto")
	mBeto2 := x.wBeto.sendText(gen, "otro de beto")
	mAna := x.wAna.sendText(gen, "mensaje de ana")

	// Neither author nor admin: refused, and nothing is deleted.
	x.wCaro.fail(proto.CmdDelete, proto.MsgRef{Msg: mBeto.ID}, proto.ErrForbidden)
	x.wBeto.fail(proto.CmdDelete, proto.MsgRef{Msg: mAna.ID}, proto.ErrForbidden)
	x.wBeto.fail(proto.CmdDelete, proto.MsgRef{Msg: 99999}, proto.ErrNotFound)
	x.wAna.never(proto.EvDeleted)

	// The author can; every member is told.
	var d proto.DeletedData
	x.wBeto.ok(proto.CmdDelete, proto.MsgRef{Msg: mBeto.ID}, proto.EvDeleted, &d)
	if d.Msg != mBeto.ID || d.Conv != gen {
		t.Fatalf("EvDeleted: %+v", d)
	}
	for _, w := range []*wsClient{x.wAna, x.wCaro} {
		var got proto.DeletedData
		w.expect(proto.EvDeleted).Unpack(&got)
		if got != d {
			t.Fatalf("EvDeleted a miembros: %+v", got)
		}
	}
	// The admin can delete someone else's.
	x.wAna.ok(proto.CmdDelete, proto.MsgRef{Msg: mBeto2.ID}, proto.EvDeleted, nil)
	x.wBeto.fail(proto.CmdDelete, proto.MsgRef{Msg: mBeto2.ID}, proto.ErrNotFound)

	h := x.wCaro.history(gen, 0, 0)
	if len(h.Messages) != 1 || h.Messages[0].ID != mAna.ID {
		t.Fatalf("historial tras borrar: %+v", h.Messages)
	}

	// Deleting a file message removes the stored file as well.
	resp, body := e.upload(x.beto.Token, gen, "nota.txt", []byte("contenido"))
	if resp.StatusCode != 200 {
		t.Fatalf("subida: %d %s", resp.StatusCode, body)
	}
	var fm proto.Message
	json.Unmarshal(body, &fm)
	path := e.srv.filePath(fm.File.ID)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("el archivo debería existir: %v", err)
	}
	x.wCaro.fail(proto.CmdDelete, proto.MsgRef{Msg: fm.ID}, proto.ErrForbidden)
	x.wBeto.ok(proto.CmdDelete, proto.MsgRef{Msg: fm.ID}, proto.EvDeleted, nil)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("el archivo sigue en disco: %v", err)
	}
	if resp, _ := e.download(x.beto.Token, fm.File.ID); resp.StatusCode != 404 {
		t.Fatalf("descarga tras borrar: %d", resp.StatusCode)
	}
}

// scanDir fails if any needle appears in any file under dir.
func scanDir(t *testing.T, dir string, needles map[string][]byte) (files int) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		for what, n := range needles {
			if bytes.Contains(raw, n) {
				t.Errorf("%s aparece en claro en %s", what, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestEncryptionAtRest(t *testing.T) {
	e := newEnv(t, nil)
	ana := e.register("ana", nil)
	w := e.dial(ana.Token)
	gen := w.general()

	const text = "PLAINTEXT-MARKER-el-zorro-cruza-a-medianoche"
	const fileName = "FILENAME-MARKER-nominas.xlsx"
	content := []byte(strings.Repeat("FILE-CONTENT-MARKER-saldo-secreto;", 200))
	sent := w.sendText(gen, text)
	resp, body := e.upload(ana.Token, gen, fileName, content)
	if resp.StatusCode != 200 {
		t.Fatalf("subida: %d %s", resp.StatusCode, body)
	}
	var fm proto.Message
	json.Unmarshal(body, &fm)

	needles := map[string][]byte{
		"el texto del mensaje":     []byte(text),
		"el nombre del archivo":    []byte(fileName),
		"el contenido del archivo": []byte("FILE-CONTENT-MARKER"),
		"la llave maestra":         testKey(),
	}
	// While running (the data is partly in the WAL)...
	if n := scanDir(t, e.dir, needles); n < 2 {
		t.Fatalf("solo se revisaron %d archivos", n)
	}
	// Sanity: the scan does find things that are stored in the clear.
	raw, _ := os.ReadFile(filepath.Join(e.dir, "termchat.db"))
	wal, _ := os.ReadFile(filepath.Join(e.dir, "termchat.db-wal"))
	if !bytes.Contains(append(raw, wal...), []byte(proto.GeneralChannel)) {
		t.Fatal("el escaneo no ve ni el nombre del canal; la prueba no está midiendo nada")
	}
	// The stored blob is ciphertext of the expected size, not the content.
	blob, err := os.ReadFile(e.srv.filePath(fm.File.ID))
	if err != nil || len(blob) != len(content)+24+16 {
		t.Fatalf("blob en disco: %d bytes, err=%v", len(blob), err)
	}

	// ...and after a clean shutdown, when everything is in the main file.
	e.srv.Close()
	scanDir(t, e.dir, needles)

	// Reopening with the same key gives everything back.
	srv2, err := New(Config{DataDir: e.dir, MasterKey: testKey(), Argon: cheapArgon})
	if err != nil {
		t.Fatalf("reabrir: %v", err)
	}
	h, _, err := srv2.history(gen, 0, 10)
	if err != nil || len(h) != 2 || h[0].ID != sent.ID || h[0].Text != text || h[1].File == nil || h[1].File.Name != fileName {
		t.Fatalf("historial tras reabrir: %+v err=%v", h, err)
	}
	// Ciphertext is bound to its row: a body moved to another row is rejected.
	if _, err := srv2.db.Exec(`UPDATE messages SET body = (SELECT body FROM messages WHERE id = ?) WHERE id = ?`, h[0].ID, h[1].ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv2.history(gen, 0, 10); err == nil {
		t.Fatal("un cuerpo cifrado movido a otra fila se descifró")
	}
	srv2.Close()

	// A different master key is refused outright.
	if _, err := New(Config{DataDir: e.dir, MasterKey: bytes.Repeat([]byte{9}, 32)}); err == nil {
		t.Fatal("se aceptó una llave maestra distinta")
	}
	if _, err := New(Config{DataDir: t.TempDir(), MasterKey: []byte("corta")}); err == nil {
		t.Fatal("se aceptó una llave maestra de tamaño incorrecto")
	}
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.AuthPerMinute = 3 })
	var a proto.AuthResp
	for i := 0; i < 3; i++ {
		if st, _ := e.postJSON("/api/login", proto.LoginReq{Username: "nadie", Password: testPass}, &a); st != 401 {
			t.Fatalf("intento %d: %d", i, st)
		}
	}
	if st, ed := e.postJSON("/api/login", proto.LoginReq{Username: "nadie", Password: testPass}, &a); st != 429 || ed.Code != proto.ErrRateLimit || ed.Message == "" {
		t.Fatalf("cuarto intento: %d %+v", st, ed)
	}
	if _, st, ed := e.tryRegister("ana", ""); st != 429 || ed.Code != proto.ErrRateLimit {
		t.Fatalf("registro tras el límite: %d %+v", st, ed)
	}

	// The bucket refills with time.
	now := time.Now()
	l := newRateLimiter(2)
	l.now = func() time.Time { return now }
	if !l.allow("a") || !l.allow("a") || l.allow("a") {
		t.Fatal("la ráfaga debía ser de 2")
	}
	if !l.allow("b") {
		t.Fatal("las claves no son independientes")
	}
	now = now.Add(31 * time.Second)
	if !l.allow("a") || l.allow("a") {
		t.Fatal("la recarga debía dar exactamente 1")
	}
}

func TestSlowClientIsDropped(t *testing.T) {
	cancelled := false
	c := &conn{out: make(chan []byte, 2), cancel: func() { cancelled = true }}
	c.enqueue(nil)
	c.enqueue(nil)
	if cancelled {
		t.Fatal("se cortó antes de llenar la cola")
	}
	c.enqueue(nil) // must not block
	if !cancelled {
		t.Fatal("una cola llena debía cortar la conexión")
	}
}

func TestShutdownClosesClients(t *testing.T) {
	e := newEnv(t, nil)
	ana := e.register("ana", nil)
	w := e.dial(ana.Token)
	done := make(chan struct{})
	go func() { e.srv.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close no terminó")
	}
	select {
	case <-w.done:
	case <-time.After(5 * time.Second):
		t.Fatal("el cliente siguió conectado tras Close")
	}
}

func TestMasterKeyAndCert(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(MasterKeyEnv, "")
	k1, created, err := LoadOrCreateMasterKey(dir)
	if err != nil || !created || len(k1) != 32 {
		t.Fatalf("crear llave: %v created=%v len=%d", err, created, len(k1))
	}
	if fi, err := os.Stat(filepath.Join(dir, "master.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("permisos de master.key: %v %v", fi.Mode().Perm(), err)
	}
	k2, created, err := LoadOrCreateMasterKey(dir)
	if err != nil || created || !bytes.Equal(k1, k2) {
		t.Fatalf("releer llave: %v created=%v", err, created)
	}
	envKey := bytes.Repeat([]byte{3}, 32)
	t.Setenv(MasterKeyEnv, base64.StdEncoding.EncodeToString(envKey))
	k3, created, err := LoadOrCreateMasterKey(dir)
	if err != nil || created || !bytes.Equal(k3, envKey) {
		t.Fatalf("llave por entorno: %v", err)
	}
	t.Setenv(MasterKeyEnv, "abcd")
	if _, _, err := LoadOrCreateMasterKey(dir); err == nil {
		t.Fatal("se aceptó una llave de entorno inválida")
	}

	c1, created, err := LoadOrCreateCert(dir, "", "")
	if err != nil || !created {
		t.Fatalf("crear certificado: %v created=%v", err, created)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "key.pem")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("permisos de key.pem: %v", fi.Mode().Perm())
	}
	c2, created, err := LoadOrCreateCert(dir, "", "")
	if err != nil || created {
		t.Fatalf("releer certificado: %v created=%v", err, created)
	}
	fp := Fingerprint(c1)
	if len(fp) != 64 || fp != Fingerprint(c2) || fp != strings.ToLower(fp) {
		t.Fatalf("huella: %q vs %q", fp, Fingerprint(c2))
	}
	c3, _, err := LoadOrCreateCert(t.TempDir(), filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
	if err != nil || Fingerprint(c3) != fp {
		t.Fatalf("certificado provisto: %v", err)
	}
	if _, _, err := LoadOrCreateCert(dir, "solo-cert.pem", ""); err == nil {
		t.Fatal("se aceptó -cert sin -key")
	}
	if TLSConfig(c1).MinVersion != 0x0304 {
		t.Fatal("la versión mínima debe ser TLS 1.3")
	}
}

func TestPasswordHash(t *testing.T) {
	h1, err := hashPassword(*cheapArgon, testPass)
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := hashPassword(*cheapArgon, testPass)
	if h1 == h2 {
		t.Fatal("dos hashes iguales: falta la sal por usuario")
	}
	if !strings.HasPrefix(h1, "$argon2id$") || !verifyPassword(h1, testPass) || verifyPassword(h1, testPass+"x") || verifyPassword("basura", testPass) {
		t.Fatalf("verificación de contraseña incorrecta: %s", h1)
	}
}

func TestConversationLast(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	gen := x.wAna.general()

	// Empty conversations have no Last: in ready, on create, in listings.
	if c, _ := x.wAna.conv(gen); c.Last != nil {
		t.Fatalf("#general vacío con Last: %+v", c.Last)
	}
	dev := x.wAna.create(proto.KindChannel, "dev")
	if dev.Last != nil {
		t.Fatalf("canal nuevo con Last: %+v", dev.Last)
	}

	m1 := x.wAna.sendText(gen, "primero")
	m2 := x.wBeto.sendText(gen, "segundo")
	secret := x.wAna.sendText(dev.ID, "solo en dev")

	// Ready carries the newest message of each joined conversation.
	w := e.dial(x.caro.Token)
	c, _ := w.conv(gen)
	if c.Last == nil || *c.Last != m2 {
		t.Fatalf("Last en ready: %+v, se esperaba %+v", c.Last, m2)
	}
	if len(w.ready.Convs) != 1 {
		t.Fatalf("convs de caro: %+v", w.ready.Convs)
	}
	w.close()

	// The channel list shows Last only for joined channels.
	var cd proto.ChannelsData
	x.wCaro.ok(proto.CmdChannels, nil, proto.EvChannels, &cd)
	if len(cd.Channels) != 2 {
		t.Fatalf("canales: %+v", cd.Channels)
	}
	for _, ch := range cd.Channels {
		switch {
		case ch.ID == dev.ID && (ch.Joined || ch.Last != nil):
			t.Fatalf("canal no unido con Last: %+v %+v", ch, ch.Last)
		case ch.ID == gen && (ch.Last == nil || *ch.Last != m2):
			t.Fatalf("Last de #general en la lista: %+v", ch.Last)
		}
	}
	// The raw frame must not carry the text either.
	ev := x.wCaro.req(proto.CmdChannels, nil)
	if bytes.Contains(ev.Data, []byte(secret.Text)) {
		t.Fatalf("la lista de canales filtra el mensaje: %s", ev.Data)
	}
	// Joining reveals it.
	var joined proto.Conversation
	x.wCaro.ok(proto.CmdJoin, proto.ConvRef{Conv: dev.ID}, proto.EvConv, &joined)
	if joined.Last == nil || *joined.Last != secret {
		t.Fatalf("Last tras unirse: %+v", joined.Last)
	}

	// Deleting an older message does not re-send the conversation...
	m3 := x.wAna.sendText(gen, "tercero")
	x.wAna.drain(proto.EvConv)      // member-count updates from the registrations
	x.wBeto.expect(proto.EvMessage) // m1
	x.wBeto.expect(proto.EvMessage) // m3
	x.wAna.ok(proto.CmdDelete, proto.MsgRef{Msg: m1.ID}, proto.EvDeleted, nil)
	x.wBeto.expect(proto.EvDeleted)
	x.wBeto.never(proto.EvConv)
	// ...deleting the newest one does, with the previous message as Last.
	x.wAna.ok(proto.CmdDelete, proto.MsgRef{Msg: m3.ID}, proto.EvDeleted, nil)
	for _, cl := range []*wsClient{x.wAna, x.wBeto, x.wCaro} {
		if got := cl.convEv(gen); got.Last == nil || *got.Last != m2 {
			t.Fatalf("Last tras borrar el más nuevo: %+v", got.Last)
		}
	}
	// And when nothing is left, Last goes away.
	x.wBeto.ok(proto.CmdDelete, proto.MsgRef{Msg: m2.ID}, proto.EvDeleted, nil)
	for _, cl := range []*wsClient{x.wAna, x.wBeto, x.wCaro} {
		if got := cl.convEv(gen); got.Last != nil {
			t.Fatalf("Last en conversación vaciada: %+v", got.Last)
		}
	}

	// A file message as Last keeps its file metadata.
	resp, body := e.upload(x.ana.Token, gen, "nota.txt", []byte("hola"))
	if resp.StatusCode != 200 {
		t.Fatalf("subida: %d %s", resp.StatusCode, body)
	}
	w = e.dial(x.beto.Token)
	c, _ = w.conv(gen)
	if c.Last == nil || c.Last.File == nil || c.Last.File.Name != "nota.txt" || c.Last.File.Size != 4 || c.Last.FromName != "ana" {
		t.Fatalf("Last con archivo: %+v", c.Last)
	}
}

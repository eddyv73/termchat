package client

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"termchat/internal/proto"
)

// TestAgainstRealServer exercises the client against a running
// termchat-server. It is skipped unless TERMCHAT_TEST_SERVER=host:port
// points at a server with an EMPTY data directory (the test registers the
// first user, who becomes admin).
func TestAgainstRealServer(t *testing.T) {
	addr := os.Getenv("TERMCHAT_TEST_SERVER")
	if addr == "" {
		t.Skip("define TERMCHAT_TEST_SERVER=host:puerto para correr contra un servidor real")
	}
	connect := func(name, invite string) (*Client, chan Event, proto.ReadyData) {
		t.Helper()
		c := New(addr, Options{ConfigDir: t.TempDir(), Backoff: func(int) time.Duration { return 50 * time.Millisecond }})
		t.Cleanup(func() { c.Close(); c.Wait() })
		err := c.Check(ctxT(t))
		var unk *UnknownCertError
		if !errors.As(err, &unk) {
			t.Fatalf("%s: se esperaba un certificado desconocido en el primer contacto: %v", name, err)
		}
		t.Logf("%s: huella del servidor %s", name, FormatFingerprint(unk.Fingerprint))
		if err := c.Trust(unk.Fingerprint); err != nil {
			t.Fatal(err)
		}
		resp, err := c.Register(ctxT(t), name, "secreto-"+name, invite)
		if err != nil {
			t.Fatalf("%s: registro: %v", name, err)
		}
		if resp.Token == "" || resp.User.Name != name {
			t.Fatalf("%s: respuesta de registro inesperada: %+v", name, resp.User)
		}
		ch := make(chan Event, 256)
		c.Start(func(ev Event) { ch <- ev })
		return c, ch, next(t, ch, proto.EvReady).Data.(proto.ReadyData)
	}
	general := func(r proto.ReadyData) int64 {
		for _, c := range r.Convs {
			if c.Kind == proto.KindChannel && c.Name == proto.GeneralChannel {
				return c.ID
			}
		}
		t.Fatalf("el ready no trae #general: %+v", r.Convs)
		return 0
	}

	// First user: admin. Creates the invite for the second.
	eddy, chE, readyE := connect("eddy", "")
	if !readyE.Me.Admin {
		t.Fatalf("el primer usuario debía ser admin: %+v", readyE.Me)
	}
	if readyE.MaxFileBytes <= 0 {
		t.Fatalf("MaxFileBytes = %d", readyE.MaxFileBytes)
	}
	gen := general(readyE)

	// Without an invite a closed server refuses.
	nope := New(addr, Options{ConfigDir: eddy.Dir()})
	_, err := nope.Register(ctxT(t), "colado", "secreto-colado", "")
	var api *APIError
	if !errors.As(err, &api) || api.Code != proto.ErrInvite {
		t.Logf("registro sin invitación: %v (¿servidor en modo abierto?)", err)
	}

	if _, err := eddy.MkInvite(); err != nil {
		t.Fatal(err)
	}
	code := next(t, chE, proto.EvInviteCode).Data.(proto.InviteCodeData).Code
	if code == "" {
		t.Fatal("código de invitación vacío")
	}
	ana, chA, readyA := connect("ana", code)
	if readyA.Me.Admin || general(readyA) != gen {
		t.Fatalf("ready de ana inesperado: %+v", readyA.Me)
	}
	if u := next(t, chE, proto.EvUser).Data.(proto.User); u.Name != "ana" {
		t.Fatalf("eddy debía enterarse del usuario nuevo: %+v", u)
	}

	// Text both ways in #general.
	ref, err := eddy.Send(gen, "hola ana")
	if err != nil {
		t.Fatal(err)
	}
	evE := next(t, chE, proto.EvMessage)
	if evE.Ref != ref || evE.Data.(proto.Message).Text != "hola ana" {
		t.Fatalf("eco a quien envía inesperado: %+v", evE)
	}
	got := next(t, chA, proto.EvMessage)
	msg := got.Data.(proto.Message)
	if got.Ref != "" || msg.Text != "hola ana" || msg.FromName != "eddy" || msg.Conv != gen || msg.At == 0 {
		t.Fatalf("ana recibió algo inesperado: %+v", got)
	}

	// Typing and read marks.
	ana.Typing(gen)
	if ty := next(t, chE, proto.EvTyping).Data.(proto.TypingData); ty.Conv != gen || ty.User != readyA.Me.ID {
		t.Fatalf("typing inesperado: %+v", ty)
	}
	if _, err := ana.Read(gen, msg.ID); err != nil {
		t.Fatal(err)
	}

	// Direct message.
	if _, err := ana.DM(readyE.Me.ID); err != nil {
		t.Fatal(err)
	}
	dm := next(t, chA, proto.EvConv).Data.(proto.Conversation)
	if dm.Kind != proto.KindDM || dm.Peer != readyE.Me.ID {
		t.Fatalf("directo inesperado: %+v", dm)
	}
	ana.Send(dm.ID, "en privado")
	for {
		m := next(t, chE, proto.EvMessage).Data.(proto.Message)
		if m.Conv == dm.ID {
			if m.Text != "en privado" {
				t.Fatalf("directo recibido: %+v", m)
			}
			break
		}
	}

	// Group with ana, created by eddy.
	ref, _ = eddy.Create(proto.KindGroup, "equipo", []int64{readyA.Me.ID})
	var grp proto.Conversation
	for {
		ev := next(t, chE, proto.EvConv)
		if ev.Ref == ref {
			grp = ev.Data.(proto.Conversation)
			break
		}
	}
	if grp.Kind != proto.KindGroup || grp.Name != "equipo" || !grp.Joined {
		t.Fatalf("grupo inesperado: %+v", grp)
	}
	for {
		if c := next(t, chA, proto.EvConv).Data.(proto.Conversation); c.ID == grp.ID {
			break
		}
	}
	eddy.Members(grp.ID)
	if mem := next(t, chE, proto.EvMembers).Data.(proto.MembersData); len(mem.Users) != 2 {
		t.Fatalf("miembros del grupo: %+v", mem)
	}

	// File: upload by eddy, download by ana.
	content := bytes.Repeat([]byte("termchat \x00\xff binario "), 4096)
	src := filepath.Join(t.TempDir(), "notas del día.bin")
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	up, err := eddy.UploadFile(ctxT(t), grp.ID, src)
	if err != nil {
		t.Fatalf("subida: %v", err)
	}
	if up.File == nil || up.File.Name != "notas del día.bin" || up.File.Size != int64(len(content)) {
		t.Fatalf("mensaje de archivo inesperado: %+v", up)
	}
	var fileMsg proto.Message
	for fileMsg.File == nil {
		fileMsg = next(t, chA, proto.EvMessage).Data.(proto.Message)
	}
	if fileMsg.File.ID != up.File.ID || fileMsg.Conv != grp.ID {
		t.Fatalf("ana no recibió el archivo esperado: %+v", fileMsg)
	}
	dest := t.TempDir()
	path, err := ana.DownloadFile(ctxT(t), fileMsg.File.ID, dest)
	if err != nil {
		t.Fatalf("descarga: %v", err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, content) || filepath.Base(path) != "notas del día.bin" {
		t.Fatalf("archivo descargado distinto (%s, %d bytes)", path, len(b))
	}

	// History, then delete, seen by the other side.
	ana.History(gen, 0, 50)
	h := next(t, chA, proto.EvHistory).Data.(proto.HistoryData)
	if len(h.Messages) == 0 || h.Messages[len(h.Messages)-1].Text != "hola ana" {
		t.Fatalf("historial inesperado: %+v", h)
	}
	eddy.Delete(msg.ID)
	if d := next(t, chA, proto.EvDeleted).Data.(proto.DeletedData); d.Msg != msg.ID || d.Conv != gen {
		t.Fatalf("borrado inesperado: %+v", d)
	}

	// Channels: create, list, join, leave.
	eddy.Create(proto.KindChannel, "dev", nil)
	ana.Channels()
	var dev proto.Conversation
	for dev.ID == 0 {
		for _, c := range next(t, chA, proto.EvChannels).Data.(proto.ChannelsData).Channels {
			if c.Name == "dev" && !c.Joined {
				dev = c
			}
		}
		if dev.ID == 0 {
			time.Sleep(50 * time.Millisecond)
			ana.Channels()
		}
	}
	ref, _ = ana.Join(dev.ID)
	for {
		if ev := next(t, chA, proto.EvConv); ev.Ref == ref {
			break
		}
	}
	ana.Leave(dev.ID)
	if g := next(t, chA, proto.EvConvGone).Data.(proto.ConvRef); g.Conv != dev.ID {
		t.Fatalf("conv_gone inesperado: %+v", g)
	}
	// A non-admin cannot create invites: EvError with the request's Ref.
	ref, _ = ana.MkInvite()
	for {
		ev := next(t, chA, proto.EvError)
		if ev.Ref == ref {
			if e := ev.Data.(proto.ErrorData); e.Code != proto.ErrForbidden || e.Message == "" {
				t.Fatalf("error inesperado: %+v", e)
			}
			break
		}
	}

	// Presence: ana leaves, eddy is told.
	ana.Close()
	for {
		if p := next(t, chE, proto.EvPresence).Data.(proto.PresenceData); p.User == readyA.Me.ID && !p.Online {
			break
		}
	}

	// Saved session: a new client resumes with the stored token, and a
	// password login works with the pin already in place.
	sess, err := LoadSession(eddy.Dir())
	if err != nil || sess == nil {
		t.Fatalf("no hay sesión guardada: %v", err)
	}
	again := New(sess.Server, Options{ConfigDir: eddy.Dir()})
	again.Resume(*sess)
	ch2 := make(chan Event, 64)
	again.Start(func(ev Event) { ch2 <- ev })
	defer func() { again.Close(); again.Wait() }()
	if r := next(t, ch2, proto.EvReady).Data.(proto.ReadyData); r.Me.Name != "eddy" {
		t.Fatalf("la sesión guardada no sirvió: %+v", r.Me)
	}
	if _, err := again.Login(ctxT(t), "eddy", "mala-contraseña"); !errors.As(err, &api) || api.Code != proto.ErrAuth {
		t.Fatalf("contraseña mala: %v", err)
	}
	if _, err := again.Login(ctxT(t), "eddy", "secreto-eddy"); err != nil {
		t.Fatalf("login: %v", err)
	}
}

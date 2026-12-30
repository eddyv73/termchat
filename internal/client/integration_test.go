package client

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/eddyv73/termchat/internal/proto"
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
	ref, err := eddy.Send(gen, "hola ana", 0)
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
	ana.Send(dm.ID, "en privado", 0)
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
	up, err := eddy.UploadFile(ctxT(t), grp.ID, src, 0)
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

	// ---- Replies, edits, read marks, search and mute ----

	// waitFor reads events until pred accepts one.
	waitFor := func(who string, ch <-chan Event, pred func(Event) bool) Event {
		t.Helper()
		timeout := time.After(15 * time.Second)
		for {
			select {
			case ev := <-ch:
				if pred(ev) {
					return ev
				}
			case <-timeout:
				t.Fatalf("%s: timeout esperando un evento", who)
			}
		}
	}
	answer := func(who string, ch <-chan Event, ref string, err error) Event {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: no se pudo enviar: %v", who, err)
		}
		return waitFor(who, ch, func(ev Event) bool { return ev.Ref == ref })
	}
	failed := func(what string, ev Event, codes ...string) {
		t.Helper()
		e, ok := ev.Data.(proto.ErrorData)
		if !ok || ev.Type != proto.EvError {
			t.Fatalf("%s: se esperaba un error, llegó %+v", what, ev)
		}
		for _, c := range codes {
			if e.Code == c {
				return
			}
		}
		t.Fatalf("%s: código de error inesperado: %+v", what, e)
	}
	eddyUser, anaUser := readyE.Me.ID, readyA.Me.ID

	// Multi-line text survives; ana answers it and both sides get the quote.
	ref, err = eddy.Send(grp.ID, "  ¿Quién trae el café?\nsegunda línea  ", 0)
	orig, ok := answer("eddy", chE, ref, err).Data.(proto.Message)
	if !ok || orig.Text != "¿Quién trae el café?\nsegunda línea" || orig.Reply != nil || orig.Edited != 0 {
		t.Fatalf("mensaje de varias líneas inesperado: %+v", orig)
	}
	waitFor("ana", chA, func(ev Event) bool {
		m, ok := ev.Data.(proto.Message)
		return ok && ev.Type == proto.EvMessage && m.ID == orig.ID
	})
	ref, err = ana.Send(grp.ID, "yo lo llevo", orig.ID)
	ans, ok := answer("ana", chA, ref, err).Data.(proto.Message)
	if !ok || ans.Reply == nil || ans.Reply.ID != orig.ID || ans.Reply.From != eddyUser || ans.Reply.FromName != "eddy" ||
		ans.Reply.Gone || ans.Reply.File || ans.Reply.Text == "" {
		t.Fatalf("la respuesta debía traer la cita del original: %+v (reply %+v)", ans, ans.Reply)
	}
	seen := waitFor("eddy", chE, func(ev Event) bool {
		m, ok := ev.Data.(proto.Message)
		return ok && ev.Type == proto.EvMessage && m.ID == ans.ID
	}).Data.(proto.Message)
	if seen.Reply == nil || seen.Reply.ID != orig.ID {
		t.Fatalf("eddy debía recibir la respuesta con su cita: %+v", seen)
	}
	// Only messages of the same conversation can be answered.
	ref, err = ana.Send(gen, "cruzado", orig.ID)
	failed("respuesta a un mensaje de otro chat", answer("ana", chA, ref, err), proto.ErrNotFound)
	// A file can be the answer.
	upReply, err := ana.UploadFile(ctxT(t), grp.ID, src, orig.ID)
	if err != nil || upReply.File == nil || upReply.Reply == nil || upReply.Reply.ID != orig.ID {
		t.Fatalf("subida como respuesta: %+v %v", upReply, err)
	}

	// Edit: only the author, only text; everyone gets EvEdited.
	ref, err = eddy.Edit(ans.ID, "no es mío")
	failed("editar un mensaje ajeno", answer("eddy", chE, ref, err), proto.ErrForbidden)
	ref, err = ana.Edit(upReply.ID, "un archivo no se edita")
	failed("editar un mensaje de archivo", answer("ana", chA, ref, err), proto.ErrForbidden, proto.ErrBadRequest)
	ref, err = ana.Edit(ans.ID, "yo llevo el café\ny el pan")
	evEd := answer("ana", chA, ref, err)
	edited, ok := evEd.Data.(proto.Message)
	if !ok || evEd.Type != proto.EvEdited || edited.ID != ans.ID || edited.Text != "yo llevo el café\ny el pan" || edited.Edited == 0 ||
		edited.Reply == nil || edited.Reply.ID != orig.ID {
		t.Fatalf("edición inesperada: %+v", evEd)
	}
	waitFor("eddy", chE, func(ev Event) bool {
		m, ok := ev.Data.(proto.Message)
		return ok && ev.Type == proto.EvEdited && m.ID == ans.ID && m.Text == edited.Text && m.Edited != 0
	})

	// Read marks: eddy reads the group, ana is told; the mark shows up in
	// the conversation ana gets next.
	if _, err := eddy.Read(grp.ID, upReply.ID); err != nil {
		t.Fatal(err)
	}
	waitFor("ana", chA, func(ev Event) bool {
		r, ok := ev.Data.(proto.ReadEvent)
		return ok && ev.Type == proto.EvRead && r.Conv == grp.ID && r.User == eddyUser && r.Msg == upReply.ID
	})

	// Mute: the user's own setting, answered with the conversation.
	ref, err = ana.Mute(grp.ID, true)
	mutedConv, ok := answer("ana", chA, ref, err).Data.(proto.Conversation)
	if !ok || mutedConv.ID != grp.ID || !mutedConv.Muted {
		t.Fatalf("conv tras silenciar: %+v", mutedConv)
	}
	readByEddy := false
	for _, r := range mutedConv.Reads {
		if r.User == anaUser {
			t.Fatalf("Reads no debe traer la marca propia: %+v", mutedConv.Reads)
		}
		readByEddy = readByEddy || (r.User == eddyUser && r.Msg >= upReply.ID)
	}
	if !readByEddy {
		t.Fatalf("la conversación debía traer la marca de lectura de eddy: %+v", mutedConv.Reads)
	}
	ref, err = ana.Mute(grp.ID, false)
	if cv, ok := answer("ana", chA, ref, err).Data.(proto.Conversation); !ok || cv.Muted {
		t.Fatalf("conv tras quitar el silencio: %+v", cv)
	}

	// Search: case and accents are ignored, newest first, paged with Next.
	ref, err = eddy.Search("CAFE", grp.ID, 0, 10)
	found, ok := answer("eddy", chE, ref, err).Data.(proto.SearchData)
	if !ok || len(found.Messages) != 2 || found.Messages[0].ID != ans.ID || found.Messages[1].ID != orig.ID {
		t.Fatalf("búsqueda en el grupo: %+v", found)
	}
	if found.Messages[0].Text != edited.Text || found.Messages[0].Edited == 0 {
		t.Fatalf("la búsqueda devuelve el texto editado: %+v", found.Messages[0])
	}
	// A file is found by its name, in every conversation of the user.
	ref, err = eddy.Search("notas del", 0, 0, 10)
	if sd, ok := answer("eddy", chE, ref, err).Data.(proto.SearchData); !ok || len(sd.Messages) < 2 || sd.Messages[0].File == nil || sd.Messages[0].ID != upReply.ID {
		t.Fatalf("búsqueda por nombre de archivo: %+v", sd)
	}
	// One result per page: the rest comes with Before = Next.
	ref, err = eddy.Search("café", 0, 0, 1)
	page, ok := answer("eddy", chE, ref, err).Data.(proto.SearchData)
	if !ok || len(page.Messages) != 1 || page.Messages[0].ID != ans.ID || !page.More || page.Next == 0 {
		t.Fatalf("primera página de la búsqueda: %+v", page)
	}
	for rounds := 0; ; rounds++ {
		if rounds > 20 || !page.More {
			t.Fatalf("la búsqueda paginada no llegó al mensaje original: %+v", page)
		}
		ref, err = eddy.Search("café", 0, page.Next, 1)
		page = answer("eddy", chE, ref, err).Data.(proto.SearchData)
		if len(page.Messages) == 1 && page.Messages[0].ID == orig.ID {
			break
		}
	}
	ref, err = eddy.Search("x", 0, 0, 10)
	failed("búsqueda demasiado corta", answer("eddy", chE, ref, err), proto.ErrBadRequest)
	// Not in conversations the user does not belong to.
	ref, err = ana.Search("café", dm.ID+100000, 0, 10)
	if ev := answer("ana", chA, ref, err); ev.Type != proto.EvError {
		if sd, _ := ev.Data.(proto.SearchData); len(sd.Messages) != 0 {
			t.Fatalf("búsqueda en un chat ajeno: %+v", sd)
		}
	}

	// A deleted original leaves the answer with a quote marked as gone.
	ref, err = eddy.Delete(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitFor("ana", chA, func(ev Event) bool {
		d, ok := ev.Data.(proto.DeletedData)
		return ok && d.Msg == orig.ID
	})
	ref, err = ana.History(grp.ID, 0, 50)
	hist := answer("ana", chA, ref, err).Data.(proto.HistoryData)
	goneSeen := false
	for _, m := range hist.Messages {
		if m.ID == ans.ID {
			goneSeen = m.Reply != nil && m.Reply.ID == orig.ID && m.Reply.Gone && m.Reply.Text == "" && m.Edited != 0
		}
	}
	if !goneSeen {
		t.Fatalf("la respuesta a un mensaje borrado debía traer la cita marcada como eliminada: %+v", hist.Messages)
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

	// ---- Accounts, sessions and administration ----

	// await reads events until pred accepts one.
	await := func(who string, ch <-chan Event, pred func(Event) bool) Event {
		t.Helper()
		timeout := time.After(15 * time.Second)
		for {
			select {
			case ev := <-ch:
				if pred(ev) {
					return ev
				}
			case <-timeout:
				t.Fatalf("%s: timeout esperando un evento", who)
			}
		}
	}
	// reply waits for the direct answer to a request.
	reply := func(who string, ch <-chan Event, ref string, err error) Event {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: no se pudo enviar: %v", who, err)
		}
		return await(who, ch, func(ev Event) bool { return ev.Ref == ref })
	}
	refused := func(who string, ev Event, codes ...string) {
		t.Helper()
		e, ok := ev.Data.(proto.ErrorData)
		if !ok || ev.Type != proto.EvError || e.Message == "" {
			t.Fatalf("%s: se esperaba un error, llegó %+v", who, ev)
		}
		for _, c := range codes {
			if e.Code == c {
				t.Logf("%s: rechazado con %s: %s", who, e.Code, e.Message)
				return
			}
		}
		t.Fatalf("%s: código de error inesperado: %+v", who, e)
	}
	// device is another client of an existing account, with its own config dir.
	device := func(user, pass string) (*Client, proto.AuthResp, error) {
		t.Helper()
		c := New(addr, Options{ConfigDir: t.TempDir(), Backoff: func(int) time.Duration { return 50 * time.Millisecond }})
		t.Cleanup(func() { c.Close(); c.Wait() })
		var unk *UnknownCertError
		if err := c.Check(ctxT(t)); errors.As(err, &unk) {
			if err := c.Trust(unk.Fingerprint); err != nil {
				t.Fatal(err)
			}
		}
		resp, err := c.Login(ctxT(t), user, pass)
		return c, resp, err
	}
	start := func(c *Client) chan Event {
		ch := make(chan Event, 256)
		c.Start(func(ev Event) { ch <- ev })
		return ch
	}
	current := func(list []proto.Session) int64 {
		t.Helper()
		var id int64
		for _, s := range list {
			if s.ID == 0 || s.Created == 0 || s.LastSeen == 0 {
				t.Fatalf("sesión incompleta: %+v", s)
			}
			if s.Current {
				if id != 0 {
					t.Fatalf("más de una sesión actual: %+v", list)
				}
				id = s.ID
			}
		}
		if id == 0 {
			t.Fatalf("ninguna sesión marcada como actual: %+v", list)
		}
		return id
	}
	anaID, eddyID := readyA.Me.ID, readyE.Me.ID

	// Sessions: a second device of eddy lists them, the first revokes it.
	dev2, _, err := device("eddy", "secreto-eddy")
	if err != nil {
		t.Fatalf("segundo dispositivo: %v", err)
	}
	ch2b := start(dev2)
	next(t, ch2b, proto.EvReady)
	ref, err = dev2.Sessions()
	list2 := reply("dev2", ch2b, ref, err).Data.(proto.SessionsData).Sessions
	id2 := current(list2)
	if len(list2) < 2 {
		t.Fatalf("eddy debía tener varias sesiones: %+v", list2)
	}
	t.Logf("sesiones de eddy: %+v", list2)
	ref, err = eddy.Sessions()
	idE := current(reply("eddy", chE, ref, err).Data.(proto.SessionsData).Sessions)
	if idE == id2 {
		t.Fatal("cada dispositivo debía ver como actual su propia sesión")
	}
	ref, err = eddy.Revoke(id2)
	for _, s := range reply("eddy", chE, ref, err).Data.(proto.SessionsData).Sessions {
		if s.ID == id2 {
			t.Fatalf("la sesión revocada sigue en la lista: %+v", s)
		}
	}
	next(t, ch2b, EvAuthFailed) // its socket is closed and the token no longer works
	ref, err = eddy.Revoke(0)
	if left := reply("eddy", chE, ref, err).Data.(proto.SessionsData).Sessions; len(left) != 1 || current(left) != idE {
		t.Fatalf("tras cerrar las demás debía quedar solo la actual: %+v", left)
	}

	// Change password: the other sessions die, this one gets a fresh token
	// (saved) and its connection keeps working.
	dev3, _, err := device("eddy", "secreto-eddy")
	if err != nil {
		t.Fatalf("tercer dispositivo: %v", err)
	}
	ch3 := start(dev3)
	next(t, ch3, proto.EvReady)
	oldToken := eddy.Token()
	if _, err := eddy.ChangePassword(ctxT(t), "no-es-esta", "clave-nueva-eddy"); !errors.As(err, &api) || api.Code != proto.ErrForbidden {
		t.Fatalf("contraseña actual equivocada: %v", err)
	}
	if _, err := eddy.ChangePassword(ctxT(t), "secreto-eddy", "corta"); !errors.As(err, &api) || api.Code != proto.ErrBadRequest {
		t.Fatalf("contraseña nueva demasiado corta: %v", err)
	}
	if eddy.Token() != oldToken {
		t.Fatal("un cambio rechazado no debe tocar el token")
	}
	auth, err := eddy.ChangePassword(ctxT(t), "secreto-eddy", "clave-nueva-eddy")
	if err != nil {
		t.Fatalf("cambio de contraseña: %v", err)
	}
	if auth.Token == "" || auth.Token == oldToken || eddy.Token() != auth.Token || auth.MustChangePassword {
		t.Fatalf("el cambio debía dar un token nuevo: %+v", auth.User)
	}
	if s, err := LoadSession(eddy.Dir()); err != nil || s == nil || s.Token != auth.Token || s.MustChange {
		t.Fatalf("la sesión guardada debía tener el token nuevo: %+v %v", s, err)
	}
	next(t, ch3, EvAuthFailed)
	// Whether or not the server dropped the socket of the old token, the
	// client must end up connected with the new one, never logged out.
	deadline := time.Now().Add(15 * time.Second)
	for alive := false; !alive; {
		if time.Now().After(deadline) {
			t.Fatal("la conexión de eddy no siguió funcionando tras cambiar la contraseña")
		}
		ref, err := eddy.Send(gen, "sigo aquí", 0)
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		wait := time.After(2 * time.Second)
		for waiting := true; waiting && !alive; {
			select {
			case ev := <-chE:
				if ev.Type == EvAuthFailed {
					t.Fatal("eddy quedó fuera tras cambiar su contraseña")
				}
				alive = ev.Ref == ref && ev.Type == proto.EvMessage
			case <-wait:
				waiting = false
			}
		}
	}
	if _, _, err := device("eddy", "secreto-eddy"); !errors.As(err, &api) || api.Code != proto.ErrAuth {
		t.Fatalf("la contraseña vieja debía fallar: %v", err)
	}
	zombie := New(addr, Options{ConfigDir: eddy.Dir()})
	zombie.Resume(Session{Token: oldToken})
	chZ := start(zombie)
	next(t, chZ, EvAuthFailed)
	zombie.Wait()

	// Reset password: ana gets a temporary one and must change it before
	// anything else.
	ref, err = eddy.ResetPassword(anaID)
	temp := reply("eddy", chE, ref, err).Data.(proto.TempPasswordData)
	if temp.User != anaID || len(temp.Password) < 8 {
		t.Fatalf("contraseña temporal inesperada: usuario %d, %d caracteres", temp.User, len(temp.Password))
	}
	if _, _, err := device("ana", "secreto-ana"); !errors.As(err, &api) || api.Code != proto.ErrAuth {
		t.Fatalf("tras el restablecimiento la contraseña vieja debía fallar: %v", err)
	}
	ana2, auth, err := device("ana", temp.Password)
	if err != nil || !auth.MustChangePassword {
		t.Fatalf("login con la temporal: must_change=%v %v", auth.MustChangePassword, err)
	}
	if s, _ := LoadSession(ana2.Dir()); s == nil || !s.MustChange {
		t.Fatalf("la sesión guardada debía recordar el cambio pendiente: %+v", s)
	}
	chA2 := start(ana2)
	next(t, chA2, EvAuthFailed) // nothing but the password change is allowed
	ana2.Wait()
	if _, err := ana2.ChangePassword(ctxT(t), temp.Password, "secreto-ana-2"); err != nil {
		t.Fatalf("cambio obligatorio: %v", err)
	}
	if s, _ := LoadSession(ana2.Dir()); s == nil || s.MustChange || s.Token != ana2.Token() {
		t.Fatalf("tras el cambio la sesión queda normal: %+v", s)
	}
	chA2 = start(ana2)
	if r := next(t, chA2, proto.EvReady).Data.(proto.ReadyData); r.Me.ID != anaID {
		t.Fatalf("ready de ana tras el cambio: %+v", r.Me)
	}

	// Server admin flag: EvOK to the admin, EvUser to everyone.
	ref, err = eddy.SetAdmin(anaID, true)
	if ev := reply("eddy", chE, ref, err); ev.Type != proto.EvOK {
		refused("set_admin", ev)
	}
	await("ana", chA2, func(ev Event) bool {
		u, ok := ev.Data.(proto.User)
		return ok && ev.Type == proto.EvUser && u.ID == anaID && u.Admin
	})
	ref, err = eddy.SetAdmin(anaID, false)
	if ev := reply("eddy", chE, ref, err); ev.Type != proto.EvOK {
		refused("set_admin", ev)
	}
	await("ana", chA2, func(ev Event) bool {
		u, ok := ev.Data.(proto.User)
		return ok && ev.Type == proto.EvUser && u.ID == anaID && !u.Admin
	})
	// Not on oneself, and not by someone who is not an admin.
	ref, err = eddy.SetAdmin(eddyID, false)
	refused("set_admin propio", reply("eddy", chE, ref, err), proto.ErrForbidden, proto.ErrBadRequest, proto.ErrConflict)
	ref, err = ana2.SetDisabled(eddyID, true)
	refused("set_disabled sin permiso", reply("ana", chA2, ref, err), proto.ErrForbidden)
	ref, err = ana2.ResetPassword(eddyID)
	refused("reset_password sin permiso", reply("ana", chA2, ref, err), proto.ErrForbidden)

	// Group administration: eddy created "equipo", so he is its admin.
	ref, err = ana2.Rename(grp.ID, "de-ana")
	refused("rename sin permiso", reply("ana", chA2, ref, err), proto.ErrForbidden)
	ref, err = eddy.Rename(grp.ID, "Nombre Malo")
	refused("rename inválido", reply("eddy", chE, ref, err), proto.ErrBadRequest)
	ref, err = eddy.Rename(grp.ID, "equipo-2")
	if cv, ok := reply("eddy", chE, ref, err).Data.(proto.Conversation); !ok || cv.ID != grp.ID || cv.Name != "equipo-2" || !cv.Admin {
		t.Fatalf("conv tras renombrar: %+v", cv)
	}
	await("ana", chA2, func(ev Event) bool {
		cv, ok := ev.Data.(proto.Conversation)
		if ok && ev.Type == proto.EvConv && cv.ID == grp.ID && cv.Name == "equipo-2" {
			if cv.Admin {
				t.Fatalf("ana no administra el grupo: %+v", cv)
			}
			return true
		}
		return false
	})
	has := func(ids []int64, id int64) bool {
		for _, x := range ids {
			if x == id {
				return true
			}
		}
		return false
	}
	ref, err = eddy.Members(grp.ID)
	if md := reply("eddy", chE, ref, err).Data.(proto.MembersData); len(md.Users) != 2 || !has(md.Admins, eddyID) || has(md.Admins, anaID) {
		t.Fatalf("miembros y admins del grupo: %+v", md)
	}
	ref, err = eddy.SetGroupAdmin(grp.ID, anaID, true)
	if md, ok := reply("eddy", chE, ref, err).Data.(proto.MembersData); !ok || md.Conv != grp.ID || !has(md.Admins, anaID) || !has(md.Admins, eddyID) {
		t.Fatalf("admins tras nombrar a ana: %+v", md)
	}
	await("ana", chA2, func(ev Event) bool {
		cv, ok := ev.Data.(proto.Conversation)
		return ok && ev.Type == proto.EvConv && cv.ID == grp.ID && cv.Admin
	})
	ref, err = eddy.SetGroupAdmin(grp.ID, anaID, false)
	if md, ok := reply("eddy", chE, ref, err).Data.(proto.MembersData); !ok || has(md.Admins, anaID) || !has(md.Admins, eddyID) {
		t.Fatalf("admins tras quitar a ana: %+v", md)
	}
	// A group always keeps one admin.
	ref, err = eddy.SetGroupAdmin(grp.ID, eddyID, false)
	refused("último admin del grupo", reply("eddy", chE, ref, err), proto.ErrForbidden, proto.ErrBadRequest, proto.ErrConflict)
	ref, err = ana2.Kick(grp.ID, eddyID)
	refused("kick sin permiso", reply("ana", chA2, ref, err), proto.ErrForbidden)
	ref, err = eddy.Kick(grp.ID, anaID)
	if ev := reply("eddy", chE, ref, err); ev.Type != proto.EvOK {
		refused("kick", ev)
	}
	await("ana", chA2, func(ev Event) bool {
		g, ok := ev.Data.(proto.ConvRef)
		return ok && ev.Type == proto.EvConvGone && g.Conv == grp.ID
	})
	ref, err = eddy.Members(grp.ID)
	if md := reply("eddy", chE, ref, err).Data.(proto.MembersData); len(md.Users) != 1 {
		t.Fatalf("tras quitar a ana queda uno: %+v", md)
	}
	// Nobody is removed from the general group, and it is not renamed.
	ref, err = eddy.Kick(gen, anaID)
	refused("kick en general", reply("eddy", chE, ref, err), proto.ErrForbidden, proto.ErrBadRequest)
	ref, err = eddy.Rename(gen, "otro-nombre")
	refused("rename de general", reply("eddy", chE, ref, err), proto.ErrForbidden, proto.ErrBadRequest)

	// Disable: sessions die, login is refused with its own code.
	ref, err = eddy.SetDisabled(anaID, true)
	var gotOK, gotUser bool
	await("eddy", chE, func(ev Event) bool {
		if ev.Ref == ref {
			if ev.Type != proto.EvOK {
				refused("set_disabled", ev)
			}
			gotOK = true
		}
		if u, ok := ev.Data.(proto.User); ok && ev.Type == proto.EvUser && u.ID == anaID && u.Disabled {
			gotUser = true
		}
		return gotOK && gotUser
	})
	if err != nil {
		t.Fatal(err)
	}
	next(t, chA2, EvAuthFailed)
	if _, _, err := device("ana", "secreto-ana-2"); !errors.As(err, &api) || api.Code != proto.ErrDisabled || api.Message == "" {
		t.Fatalf("una cuenta desactivada no entra: %v", err)
	}
	ref, err = eddy.SetDisabled(anaID, false)
	if ev := reply("eddy", chE, ref, err); ev.Type != proto.EvOK {
		refused("set_disabled", ev)
	}
	ana3, auth, err := device("ana", "secreto-ana-2")
	if err != nil || auth.MustChangePassword {
		t.Fatalf("la cuenta reactivada debía entrar: %+v %v", auth, err)
	}
	chA3 := start(ana3)
	next(t, chA3, proto.EvReady)

	// Logout revokes the token on the server, not only locally.
	token := ana3.Token()
	if err := ana3.Logout(ctxT(t)); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if s, _ := LoadSession(ana3.Dir()); s != nil || ana3.Token() != "" {
		t.Fatal("logout no borró la sesión local")
	}
	ghost := New(addr, Options{ConfigDir: ana3.Dir()})
	ghost.Resume(Session{Token: token})
	chG := start(ghost)
	next(t, chG, EvAuthFailed)
	ghost.Wait()

	// Rate limit, last because it locks this address out for a while.
	limited := false
	for i := 0; i < 40 && !limited; i++ {
		_, err := again.Login(ctxT(t), "eddy", "ni-de-lejos")
		if !errors.As(err, &api) {
			t.Fatalf("login fallido %d: %v", i, err)
		}
		limited = api.Code == proto.ErrRateLimit && api.Status == 429 && api.Message != ""
	}
	if !limited {
		t.Fatal("tras muchos intentos fallidos se esperaba rate_limit")
	}
}

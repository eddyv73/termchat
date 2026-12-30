package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/proto"
)

// ---- Fake backend ----

type fakeBackend struct {
	server     string
	calls      []string
	refN       int
	started    int
	closed     int
	loggedOut  int
	trusted    []string
	loginErr   []error // consumed one per Login/Register call
	offline    bool
	uploads    []string
	blobs      map[int64][]byte // what Fetch returns per file ID
	fetchErr   error
	mustChange bool    // what Login answers in AuthResp.MustChangePassword
	passErr    []error // consumed one per ChangePassword call
	passwords  []string
}

func (f *fakeBackend) Fetch(id int64) ([]byte, error) {
	f.calls = append(f.calls, fmt.Sprintf("fetch %d", id))
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	data, ok := f.blobs[id]
	if !ok {
		return nil, errors.New("no existe ese archivo")
	}
	return data, nil
}

func (f *fakeBackend) call(format string, a ...any) (string, error) {
	if f.offline {
		return "", client.ErrNotConnected
	}
	f.refN++
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
	return fmt.Sprintf("r%d", f.refN), nil
}

func (f *fakeBackend) auth(name string) (proto.AuthResp, error) {
	if len(f.loginErr) > 0 {
		err := f.loginErr[0]
		f.loginErr = f.loginErr[1:]
		if err != nil {
			return proto.AuthResp{}, err
		}
	}
	return proto.AuthResp{Token: "t", User: proto.User{ID: 1, Name: name}, MustChangePassword: f.mustChange}, nil
}

func (f *fakeBackend) ChangePassword(old, new string) (proto.AuthResp, error) {
	f.calls = append(f.calls, "password")
	f.passwords = append(f.passwords, old+" -> "+new)
	if len(f.passErr) > 0 {
		err := f.passErr[0]
		f.passErr = f.passErr[1:]
		if err != nil {
			return proto.AuthResp{}, err
		}
	}
	f.mustChange = false
	return proto.AuthResp{Token: "t2", User: proto.User{ID: 1, Name: "eddy"}}, nil
}
func (f *fakeBackend) Sessions() (string, error)      { return f.call("sessions") }
func (f *fakeBackend) Revoke(s int64) (string, error) { return f.call("revoke %d", s) }
func (f *fakeBackend) SetAdmin(u int64, on bool) (string, error) {
	return f.call("set_admin %d %v", u, on)
}
func (f *fakeBackend) SetDisabled(u int64, on bool) (string, error) {
	return f.call("set_disabled %d %v", u, on)
}
func (f *fakeBackend) ResetPassword(u int64) (string, error) { return f.call("reset_password %d", u) }
func (f *fakeBackend) Rename(c int64, n string) (string, error) {
	return f.call("rename %d %s", c, n)
}
func (f *fakeBackend) Kick(c, u int64) (string, error) { return f.call("kick %d %d", c, u) }
func (f *fakeBackend) SetGroupAdmin(c, u int64, on bool) (string, error) {
	return f.call("set_group_admin %d %d %v", c, u, on)
}

func (f *fakeBackend) Server() string { return f.server }
func (f *fakeBackend) Login(u, p string) (proto.AuthResp, error) {
	f.calls = append(f.calls, "login "+u)
	return f.auth(u)
}
func (f *fakeBackend) Register(u, p, inv string) (proto.AuthResp, error) {
	f.calls = append(f.calls, "register "+u+" "+inv)
	return f.auth(u)
}
func (f *fakeBackend) Trust(fp string) error    { f.trusted = append(f.trusted, fp); return nil }
func (f *fakeBackend) Start(func(client.Event)) { f.started++ }
func (f *fakeBackend) Close()                   { f.closed++ }
func (f *fakeBackend) Logout() error            { f.loggedOut++; return nil }
func (f *fakeBackend) Send(c int64, t string, reply int64) (string, error) {
	if reply != 0 {
		return f.call("send %d %s reply=%d", c, t, reply)
	}
	return f.call("send %d %s", c, t)
}
func (f *fakeBackend) Edit(id int64, t string) (string, error) { return f.call("edit %d %s", id, t) }
func (f *fakeBackend) Search(q string, c, before int64, limit int) (string, error) {
	return f.call("search %q conv=%d before=%d limit=%d", q, c, before, limit)
}
func (f *fakeBackend) Mute(c int64, on bool) (string, error) { return f.call("mute %d %v", c, on) }
func (f *fakeBackend) History(c, b int64, l int) (string, error) {
	return f.call("history %d before=%d limit=%d", c, b, l)
}
func (f *fakeBackend) Create(k, n string, mem []int64) (string, error) {
	return f.call("create %s %s %v", k, n, mem)
}
func (f *fakeBackend) Leave(c int64) (string, error)     { return f.call("leave %d", c) }
func (f *fakeBackend) DM(u int64) (string, error)        { return f.call("dm %d", u) }
func (f *fakeBackend) Invite(c, u int64) (string, error) { return f.call("invite %d %d", c, u) }
func (f *fakeBackend) Members(c int64) (string, error)   { return f.call("members %d", c) }
func (f *fakeBackend) Typing(c int64) (string, error)    { return f.call("typing %d", c) }
func (f *fakeBackend) Read(c, id int64) (string, error)  { return f.call("read %d %d", c, id) }
func (f *fakeBackend) Delete(id int64) (string, error)   { return f.call("delete %d", id) }
func (f *fakeBackend) MkInvite() (string, error)         { return f.call("mkinvite") }
func (f *fakeBackend) Upload(c int64, p string, reply int64) (proto.Message, error) {
	f.uploads = append(f.uploads, p)
	if reply != 0 {
		f.calls = append(f.calls, fmt.Sprintf("upload %d reply=%d", c, reply))
	}
	return proto.Message{}, nil
}
func (f *fakeBackend) Download(id int64) (string, error) {
	f.calls = append(f.calls, fmt.Sprintf("download %d", id))
	return fmt.Sprintf("/descargas/archivo-%d", id), nil
}

func (f *fakeBackend) has(call string) bool {
	for _, c := range f.calls {
		if c == call {
			return true
		}
	}
	return false
}

func (f *fakeBackend) last(prefix string) string {
	for i := len(f.calls) - 1; i >= 0; i-- {
		if strings.HasPrefix(f.calls[i], prefix) {
			return f.calls[i]
		}
	}
	return ""
}

// ---- Harness ----

var testNow = time.Date(2026, 12, 23, 14, 5, 0, 0, time.Local)

func at(h, min int) int64 {
	return time.Date(2026, 12, 23, h, min, 0, 0, time.Local).UnixMilli()
}

type harness struct {
	t   *testing.T
	m   *Model
	fb  *fakeBackend
	now time.Time
	// patience is how long run waits for a command (default 40ms). Tests
	// whose commands do real work (decoding a large image) raise it so they
	// do not depend on the machine's speed or on the race detector.
	patience time.Duration
	// notices are the desktop notifications raised so far ("title | body").
	notices []string
}

// notifier stands in for the system's notifications: nothing leaves the test.
func (hs *harness) notifier(title, body string) tea.Cmd {
	hs.notices = append(hs.notices, title+" | "+body)
	return nil
}

// newMain returns a model already past login, sized w x h, with EvReady
// applied: general(1) and dev(2) (protocol channels), group equipo(3), DMs
// with ana(4) and luis(5). The user is eddy (ID 1). The chat list reads
// GRUPOS general, dev, equipo; DMS ana, luis.
func newMain(t *testing.T, w, h int, admin bool) *harness {
	t.Helper()
	hs := &harness{t: t, fb: &fakeBackend{server: "localhost:8443"}, now: testNow}
	hs.m = New(Options{
		Resume: hs.fb, ResumeUser: "eddy",
		Connect:  func(string) Backend { return hs.fb },
		Now:      func() time.Time { return hs.now },
		Notifier: hs.notifier,
	})
	hs.m.Init()
	hs.send(tea.WindowSizeMsg{Width: w, Height: h})
	hs.ev(proto.EvReady, "", readyData(admin))
	return hs
}

func readyData(admin bool) proto.ReadyData {
	return proto.ReadyData{
		Me: proto.User{ID: 1, Name: "eddy", Admin: admin, Online: true},
		Convs: []proto.Conversation{
			{ID: 1, Kind: proto.KindChannel, Name: "general", Members: 12, Joined: true,
				Last: &proto.Message{ID: 12, Conv: 1, From: 3, FromName: "luis", File: &proto.File{ID: 7, Name: "notas.pdf", Size: 225280}, At: at(14, 3)}},
			{ID: 2, Kind: proto.KindChannel, Name: "dev", Members: 4, Joined: true, Unread: 3,
				Last: &proto.Message{ID: 9, Conv: 2, From: 2, FromName: "ana", Text: "listo el deploy", At: at(13, 0)}},
			{ID: 3, Kind: proto.KindGroup, Name: "equipo", Members: 3, Joined: true},
			{ID: 4, Kind: proto.KindDM, Peer: 2, Members: 2, Joined: true,
				Last: &proto.Message{ID: 8, Conv: 4, From: 1, FromName: "eddy", Text: "va", At: at(12, 30)}},
			{ID: 5, Kind: proto.KindDM, Peer: 3, Members: 2, Joined: true},
		},
		Users: []proto.User{
			{ID: 1, Name: "eddy", Admin: admin, Online: true},
			{ID: 2, Name: "ana", Online: true},
			{ID: 3, Name: "luis"},
		},
		MaxFileBytes: 1 << 20,
	}
}

func sampleMessages() []proto.Message {
	return []proto.Message{
		{ID: 10, Conv: 1, From: 2, FromName: "ana", Text: "ya quedó el servidor?", At: at(14, 1)},
		{ID: 11, Conv: 1, From: 1, FromName: "eddy", Text: "sí, corriendo en local", At: at(14, 2)},
		{ID: 12, Conv: 1, From: 3, FromName: "luis", File: &proto.File{ID: 7, Name: "notas.pdf", Size: 225280}, At: at(14, 3)},
	}
}

// send feeds one message and then, like Bubble Tea, renders.
func (hs *harness) send(msg tea.Msg) tea.Cmd {
	hs.t.Helper()
	_, cmd := hs.m.Update(msg)
	hs.m.View()
	return cmd
}

// run executes a command (and the parts of a batch) and feeds the results
// back. Slow commands such as cursor blinks and ticks are skipped.
func (hs *harness) run(cmd tea.Cmd) {
	hs.t.Helper()
	if cmd == nil {
		return
	}
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	select {
	case msg := <-ch:
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				hs.run(c)
			}
			return
		}
		if msg != nil {
			hs.run(hs.send(msg))
		}
	case <-time.After(max(hs.patience, 40*time.Millisecond)):
	}
}

func (hs *harness) ev(typ, ref string, data any) {
	hs.t.Helper()
	hs.run(hs.send(backendMsg{gen: hs.m.gen, ev: client.Event{Type: typ, Ref: ref, Data: data}}))
}

func (hs *harness) history(conv int64, more bool, msgs ...proto.Message) {
	hs.t.Helper()
	ref := ""
	for r, p := range hs.m.pending {
		if p.kind == "history" && p.conv == conv {
			ref = r
		}
	}
	hs.ev(proto.EvHistory, ref, proto.HistoryData{Conv: conv, Messages: msgs, More: more})
}

var keyCodes = map[string]tea.KeyPressMsg{
	"tab":         {Code: tea.KeyTab},
	"shift+tab":   {Code: tea.KeyTab, Mod: tea.ModShift},
	"enter":       {Code: tea.KeyEnter},
	"esc":         {Code: tea.KeyEscape},
	"up":          {Code: tea.KeyUp},
	"down":        {Code: tea.KeyDown},
	"left":        {Code: tea.KeyLeft},
	"right":       {Code: tea.KeyRight},
	"pgup":        {Code: tea.KeyPgUp},
	"pgdown":      {Code: tea.KeyPgDown},
	"f1":          {Code: tea.KeyF1},
	"f3":          {Code: tea.KeyF3},
	"home":        {Code: tea.KeyHome},
	"end":         {Code: tea.KeyEnd},
	"shift+enter": {Code: tea.KeyEnter, Mod: tea.ModShift},
	"backspace":   {Code: tea.KeyBackspace},
	"space":       {Code: tea.KeySpace, Text: " "},
}

func keyMsg(name string) tea.KeyPressMsg {
	if k, ok := keyCodes[name]; ok {
		return k
	}
	if rest, ok := strings.CutPrefix(name, "ctrl+"); ok {
		return tea.KeyPressMsg{Code: rune(rest[0]), Mod: tea.ModCtrl}
	}
	if rest, ok := strings.CutPrefix(name, "alt+"); ok {
		k := keyCodes[rest]
		k.Mod = tea.ModAlt
		return k
	}
	r := []rune(name)
	return tea.KeyPressMsg{Code: r[0], Text: name}
}

func (hs *harness) key(names ...string) {
	hs.t.Helper()
	for _, n := range names {
		k := keyMsg(n)
		if got := k.String(); got != n {
			hs.t.Fatalf("la tecla de prueba %q se llama %q en Bubble Tea", n, got)
		}
		hs.run(hs.send(k))
	}
}

func (hs *harness) typeText(s string) {
	hs.t.Helper()
	for _, r := range s {
		hs.run(hs.send(tea.KeyPressMsg{Code: r, Text: string(r)}))
	}
}

func (hs *harness) click(x, y int) {
	hs.t.Helper()
	hs.run(hs.send(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}))
}
func (hs *harness) rightClick(x, y int) {
	hs.t.Helper()
	hs.run(hs.send(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseRight}))
}
func (hs *harness) wheel(x, y int, up bool) {
	hs.t.Helper()
	b := tea.MouseWheelDown
	if up {
		b = tea.MouseWheelUp
	}
	hs.send(tea.MouseWheelMsg{X: x, Y: y, Button: b})
}

// region finds a drawn region or fails.
func (hs *harness) region(kind regionKind, id int64, idx int) region {
	hs.t.Helper()
	r, ok := hs.m.find(kind, id, idx)
	if !ok {
		hs.t.Fatalf("no se dibujó la región %d (id %d, idx %d)\n%s", kind, id, idx, hs.screen())
	}
	return r
}

func (hs *harness) clickRegion(kind regionKind, id int64, idx int) {
	hs.t.Helper()
	r := hs.region(kind, id, idx)
	hs.click(r.x+r.w/2, r.y)
}

func (hs *harness) screen() string { return ansi.Strip(strings.Join(hs.m.render(), "\n")) }

func (hs *harness) menuLabels() []string {
	hs.t.Helper()
	if hs.m.menu == nil {
		hs.t.Fatalf("no hay menú abierto\n%s", hs.screen())
	}
	var out []string
	for _, it := range hs.m.menu.items {
		out = append(out, it.label)
	}
	return out
}

func (hs *harness) clickMenu(label string) {
	hs.t.Helper()
	for i, l := range hs.menuLabels() {
		if l == label {
			hs.clickRegion(rgMenuItem, 0, i)
			return
		}
	}
	hs.t.Fatalf("el menú no tiene %q: %v", label, hs.menuLabels())
}

func (hs *harness) clickButton(label string) {
	hs.t.Helper()
	if hs.m.dialog == nil {
		hs.t.Fatalf("no hay diálogo abierto\n%s", hs.screen())
	}
	for i, b := range hs.m.dialog.buttons {
		if b.label == label {
			hs.clickRegion(rgDlgButton, 0, i)
			return
		}
	}
	hs.t.Fatalf("el diálogo no tiene el botón %q", label)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// checkFrame asserts the invariants every frame must hold.
func checkFrame(t *testing.T, m *Model, what string) {
	t.Helper()
	lines := m.render()
	if len(lines) != m.h {
		t.Fatalf("%s %dx%d: %d líneas, se esperaban %d", what, m.w, m.h, len(lines), m.h)
	}
	for i, l := range lines {
		if strings.Contains(l, "\n") {
			t.Fatalf("%s %dx%d: la línea %d contiene un salto", what, m.w, m.h, i)
		}
		if w := ansi.StringWidth(l); w > m.w {
			t.Fatalf("%s %dx%d: la línea %d mide %d celdas\n%q", what, m.w, m.h, i, w, ansi.Strip(l))
		}
	}
	for _, r := range m.regions {
		if r.x < 0 || r.y < 0 || r.x+r.w > m.w || r.y+r.h > m.h {
			t.Fatalf("%s %dx%d: región fuera de la ventana: %+v", what, m.w, m.h, r)
		}
	}
}

// ---- Tests ----

func TestSampleScreen(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.history(1, false, sampleMessages()...)
	scr := hs.screen()
	for _, want := range []string{
		"termchat", "eddy", "en línea", "GRUPOS", "DMS", "◆ general", "◆ dev", "◆ equipo", "● ana", "○ luis", "[+ nuevo]",
		"general · 12 miembros", "[archivos]", "ya quedó el servidor?  14:01",
		"sí, corriendo en local  14:02 ✓", "▤ notas.pdf · 220 KB  14:03",
		"luis: ▤ notas.pdf", "ana: listo el deploy", "Tú: va", "Sin mensajes todavía", "13:00", "12:30",
		"Escribe un mensaje", "[adjuntar]", "ctrl+n nuevo",
	} {
		if !strings.Contains(scr, want) {
			t.Errorf("falta %q en la pantalla", want)
		}
	}
	hs.ev(proto.EvTyping, "", proto.TypingData{Conv: 1, User: 2})
	scr = hs.screen()
	t.Log("\n" + scr)
	if strings.Count(scr, "ana está escribiendo…") != 2 {
		t.Errorf("'está escribiendo' debe verse en la lista y bajo los mensajes")
	}
	// Nothing IRC-like anywhere.
	for _, bad := range []string{"#", "CANALES", "DIRECTOS", "anal"} {
		if strings.Contains(scr, bad) {
			t.Errorf("la pantalla no debe contener %q", bad)
		}
	}
	lines := strings.Split(scr, "\n")
	for i, l := range lines {
		// The unread badge of dev sits on the second line of its row.
		if strings.Contains(l, "◆ dev") && !strings.Contains(strings.SplitN(lines[i+1], "│", 2)[0], " 3 ") {
			t.Errorf("la fila de dev no muestra sus 3 no leídos: %q", lines[i+1])
		}
		// Own messages are on the right, others on the left.
		if k := strings.Index(l, "sí, corriendo en local"); k >= 0 {
			if j := strings.Index(l, "│"); ansi.StringWidth(l[j:k]) < 15 {
				t.Errorf("el mensaje propio no está alineado a la derecha: %q", l)
			}
		}
		if k := strings.Index(l, "ya quedó el servidor?"); k >= 0 {
			if j := strings.Index(l, "│"); ansi.StringWidth(l[j:k]) > 5 {
				t.Errorf("el mensaje ajeno no está a la izquierda: %q", l)
			}
		}
	}
}

func TestChatListOrderPreviewAndHitTesting(t *testing.T) {
	hs := newMain(t, 100, 30, false)
	order := func() string { return fmt.Sprint(hs.m.convOrder()) }
	side := func() string {
		g := hs.m.geom()
		var out []string
		for _, l := range strings.Split(hs.screen(), "\n") {
			out = append(out, ansi.Truncate(l, g.sideW, ""))
		}
		return strings.Join(out, "\n")
	}
	if g := hs.m.geom(); g.sideW < 28 || g.sideW > 32 {
		t.Fatalf("la lista debe medir 28–32 columnas: %d", g.sideW)
	}
	// Groups, then direct chats; in each, newest activity first and the
	// chats without messages last, by name.
	if order() != "[1 2 3 4 5]" {
		t.Fatalf("orden inicial: %s", order())
	}
	// Each chat is two rows tall: name + time, then preview + badge.
	rows := strings.Split(side(), "\n")
	dev := hs.region(rgSideConv, 2, 0)
	if dev.h != 2 || !strings.Contains(rows[dev.y], "◆ dev") || !strings.HasSuffix(strings.TrimRight(rows[dev.y], " "), "13:00") {
		t.Fatalf("primera línea de dev: %q (%+v)", rows[dev.y], dev)
	}
	if !strings.Contains(rows[dev.y+1], "ana: listo el deploy") || !strings.HasSuffix(strings.TrimRight(rows[dev.y+1], " "), " 3") {
		t.Fatalf("segunda línea de dev: %q", rows[dev.y+1])
	}

	// A message in the last chat moves it to the top. The open chat stays
	// open and the keyboard selection stays on the same chat.
	hs.key("tab", "down")
	if hs.m.sideSel != 2 {
		t.Fatalf("↓ debía avanzar un chat: %d", hs.m.sideSel)
	}
	hs.ev(proto.EvMessage, "", proto.Message{ID: 30, Conv: 5, From: 3, FromName: "luis", Text: "hola\n  eddy,   ¿estás?", At: at(14, 4)})
	if order() != "[1 2 3 5 4]" || hs.m.current != 1 || hs.m.sideSel != 2 {
		t.Fatalf("tras el mensaje: orden %s, abierto %d, elegido %d", order(), hs.m.current, hs.m.sideSel)
	}
	luis := hs.region(rgSideConv, 5, 0)
	rows = strings.Split(side(), "\n")
	if luis.y > hs.region(rgSideConv, 4, 0).y || !strings.Contains(rows[luis.y], "○ luis") || !strings.Contains(rows[luis.y], "14:04") {
		t.Fatalf("luis debía quedar primero entre los directos: %q", rows[luis.y])
	}
	// DM preview: just the text, on one line; badge 1.
	if !strings.Contains(rows[luis.y+1], "   hola eddy, ¿estás?") || !strings.Contains(rows[luis.y+1], " 1 ") {
		t.Fatalf("vista previa del directo: %q", rows[luis.y+1])
	}
	hs.key("down") // one chat down from dev is still equipo
	if hs.m.sideSel != 3 {
		t.Fatalf("↓ tras reordenar: %d", hs.m.sideSel)
	}
	hs.key("esc")

	// Preview variants.
	hs.ev(proto.EvMessage, "", proto.Message{ID: 31, Conv: 3, From: 2, FromName: "ana", Text: strings.Repeat("larguísimo ", 20), At: at(14, 5)})
	hs.ev(proto.EvMessage, "", proto.Message{ID: 32, Conv: 4, From: 1, FromName: "eddy", File: &proto.File{ID: 3, Name: "foto.png", Size: 10}, At: at(14, 6)})
	hs.ev(proto.EvMessage, "", proto.Message{ID: 33, Conv: 2, From: 2, FromName: "ana", Text: "de ayer", At: at(14, 0) - 86400000})
	scr := side()
	for _, want := range []string{"ana: larguísimo larguí", "…", "Tú: ▣ foto.png", "ana: de ayer", "22/12"} {
		if !strings.Contains(scr, want) {
			t.Fatalf("falta la vista previa %q\n%s", want, scr)
		}
	}
	if order() != "[3 1 2 4 5]" {
		t.Fatalf("orden tras varios mensajes: %s", order())
	}
	hs.ev(proto.EvTyping, "", proto.TypingData{Conv: 4, User: 2})
	hs.ev(proto.EvTyping, "", proto.TypingData{Conv: 3, User: 2})
	if scr = side(); !strings.Contains(scr, "   escribiendo…") || !strings.Contains(scr, "ana está escribiendo…") {
		t.Fatalf("falta 'escribiendo' en la lista\n%s", scr)
	}
	checkFrame(t, hs.m, "lista de chats")

	// Deleting the newest message: the preview falls back to the newest one
	// loaded, then the server's EvConv has the last word.
	hs.history(1, false, sampleMessages()...)
	hs.ev(proto.EvDeleted, "", proto.DeletedData{Conv: 1, Msg: 12})
	if l := hs.m.convs[1].Last; l == nil || l.ID != 11 || !strings.Contains(side(), "Tú: sí, corriendo en") {
		t.Fatalf("tras borrar el último la vista previa debe retroceder: %+v", l)
	}
	hs.ev(proto.EvDeleted, "", proto.DeletedData{Conv: 5, Msg: 30}) // not loaded: nothing to fall back to
	if hs.m.convs[5].Last != nil {
		t.Fatal("sin mensajes cargados la vista previa queda vacía")
	}
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 5, Kind: proto.KindDM, Peer: 3, Members: 2, Joined: true,
		Last: &proto.Message{ID: 29, Conv: 5, From: 3, FromName: "luis", Text: "anterior", At: at(9, 0)}})
	if !strings.Contains(side(), "   anterior") || hs.m.current != 1 {
		t.Fatalf("EvConv debía traer la vista previa real\n%s", side())
	}

	// Mouse: both lines of a row belong to the chat.
	r := hs.region(rgSideConv, 3, 0)
	hs.rightClick(r.x+r.w-2, r.y+1)
	if hs.m.menu == nil || hs.m.menu.title != "equipo" {
		t.Fatal("el clic derecho en la segunda línea debía abrir el menú del chat")
	}
	hs.key("esc")
	hs.click(r.x+r.w-2, r.y+1)
	if hs.m.current != 3 {
		t.Fatalf("el clic en la segunda línea debía abrir el chat: %d", hs.m.current)
	}
	// The open chat is highlighted on both lines (same background run).
	hs.m.render()
	raw := hs.m.render()
	for _, y := range []int{r.y, r.y + 1} {
		if !strings.Contains(raw[y], "58;58;60") {
			t.Fatalf("la línea %d del chat abierto no está resaltada: %q", y, raw[y])
		}
	}
	r = hs.region(rgSideConv, 5, 0)
	hs.click(r.x+1, r.y)
	if hs.m.current != 5 {
		t.Fatal("el clic en la primera línea debía abrir el chat")
	}
	// Opening a chat does not reorder the list.
	if order() != "[3 1 2 4 5]" {
		t.Fatalf("abrir un chat no debe reordenar: %s", order())
	}
}

func TestSidebarClickSwitchesConversation(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	if hs.m.current != 1 || !hs.fb.has("history 1 before=0 limit=50") {
		t.Fatalf("al entrar debía abrirse general y pedirse su historial: %v", hs.fb.calls)
	}
	hs.clickRegion(rgSideConv, 2, 0)
	if hs.m.current != 2 {
		t.Fatalf("el clic en dev no cambió de conversación (actual %d)", hs.m.current)
	}
	if !hs.fb.has("history 2 before=0 limit=50") {
		t.Fatalf("no se pidió el historial de dev: %v", hs.fb.calls)
	}
	if hs.m.focus != focusInput || !hs.m.input.Focused() {
		t.Fatal("tras abrir una conversación el foco debe quedar en la escritura")
	}
	// Seeing its messages marks them read.
	hs.history(2, false, proto.Message{ID: 40, Conv: 2, From: 2, FromName: "ana", Text: "hola", At: at(13, 0)})
	if !hs.fb.has("read 2 40") || hs.m.convs[2].Unread != 0 {
		t.Fatalf("no se marcó como leída: %v unread=%d", hs.fb.calls, hs.m.convs[2].Unread)
	}
	// A DM row works the same.
	hs.clickRegion(rgSideConv, 4, 0)
	if hs.m.current != 4 || !strings.Contains(hs.screen(), "ana · en línea") {
		t.Fatalf("el clic en el directo con ana falló\n%s", hs.screen())
	}
}

func TestRightClickMessageMenu(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.history(1, false, sampleMessages()...)

	// Someone else's text message: copy, DM; no delete for a non-admin.
	r := hs.region(rgMsg, 0, 0)
	hs.rightClick(r.x+5, r.y)
	labels := hs.menuLabels()
	if !contains(labels, "Copiar texto") || contains(labels, "Borrar") || contains(labels, "Descargar") {
		t.Fatalf("menú de mensaje ajeno incorrecto: %v", labels)
	}
	if hs.m.cur().sel != 0 || hs.m.focus != focusMessages {
		t.Fatal("el clic derecho debía seleccionar el mensaje")
	}
	hs.key("esc")
	if hs.m.menu != nil {
		t.Fatal("Esc debía cerrar el menú")
	}

	// A file: download offered.
	r = hs.region(rgFileRow, 0, 2)
	hs.rightClick(r.x+1, r.y)
	if labels = hs.menuLabels(); !contains(labels, "Descargar") || contains(labels, "Borrar") {
		t.Fatalf("menú de archivo incorrecto: %v", labels)
	}
	hs.clickMenu("Descargar")
	if !hs.fb.has("download 7") || hs.m.menu != nil {
		t.Fatalf("Descargar no descargó: %v", hs.fb.calls)
	}
	if !strings.Contains(hs.screen(), "Descargado en /descargas/archivo-7") {
		t.Fatalf("falta el aviso de descarga\n%s", hs.screen())
	}

	// My own message: copy and delete; clicking the item runs the action.
	r = hs.region(rgMsg, 0, 1)
	hs.rightClick(r.x+r.w-6, r.y)
	if labels = hs.menuLabels(); !contains(labels, "Copiar texto") || !contains(labels, "Borrar") {
		t.Fatalf("menú de mensaje propio incorrecto: %v", labels)
	}
	hs.clickMenu("Copiar texto")
	if hs.m.menu != nil || !strings.Contains(hs.screen(), "Copiado al portapapeles") {
		t.Fatalf("Copiar texto no actuó\n%s", hs.screen())
	}

	hs.rightClick(r.x+r.w-6, r.y)
	hs.clickMenu("Borrar")
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgConfirm {
		t.Fatal("Borrar debía pedir confirmación")
	}
	if hs.fb.has("delete 11") {
		t.Fatal("no debía borrarse sin confirmar")
	}
	hs.clickButton("borrar")
	if !hs.fb.has("delete 11") || hs.m.dialog != nil {
		t.Fatalf("confirmar no borró: %v", hs.fb.calls)
	}
	hs.ev(proto.EvDeleted, "", proto.DeletedData{Conv: 1, Msg: 11})
	if len(hs.m.cur().msgs) != 2 || strings.Contains(hs.screen(), "corriendo en local") {
		t.Fatal("el mensaje borrado sigue en pantalla")
	}
}

func TestAdminCanDeleteOthers(t *testing.T) {
	hs := newMain(t, 80, 24, true)
	hs.history(1, false, sampleMessages()...)
	r := hs.region(rgMsg, 0, 0)
	hs.rightClick(r.x+5, r.y)
	if !contains(hs.menuLabels(), "Borrar") {
		t.Fatalf("un admin debe poder borrar: %v", hs.menuLabels())
	}
}

func TestMenuHoverBoundsAndDismiss(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.history(1, false, sampleMessages()...)

	// Open a conversation menu at the far bottom-right corner via the model
	// (the pointer can be anywhere): it must be moved inside the window.
	hs.m.openConvMenu(3, 79, 23)
	hs.m.View()
	checkFrame(t, hs.m, "menú en la esquina")
	box := hs.region(rgMenu, 0, 0)
	if box.x+box.w > 80 || box.y+box.h > 24 {
		t.Fatalf("el menú se sale de la ventana: %+v", box)
	}
	labels := hs.menuLabels()
	for _, want := range []string{"Abrir", "Marcar como leída", "Ver miembros", "Invitar a alguien…", "Salir"} {
		if !contains(labels, want) {
			t.Fatalf("al menú de grupo le falta %q: %v", want, labels)
		}
	}

	// Hover highlights.
	it := hs.region(rgMenuItem, 0, 2)
	hs.send(tea.MouseMotionMsg{X: it.x + 1, Y: it.y})
	if hs.m.menu.sel != 2 {
		t.Fatalf("pasar el puntero no resaltó el elemento: sel=%d", hs.m.menu.sel)
	}
	// Arrow keys move, Enter activates.
	hs.key("up")
	if hs.m.menu.sel != 1 {
		t.Fatalf("↑ no movió la selección: %d", hs.m.menu.sel)
	}

	// A left click outside closes it and does nothing else.
	cur := hs.m.current
	side := hs.region(rgSideConv, 2, 0)
	hs.click(side.x+2, side.y)
	if hs.m.menu != nil || hs.m.current != cur {
		t.Fatal("el clic fuera debía solo cerrar el menú")
	}

	// A right click outside closes it and opens the menu of the new target.
	hs.rightClick(side.x+2, side.y)
	first := hs.m.menu
	if first == nil || first.title != "dev" {
		t.Fatalf("el clic derecho en #dev debía abrir su menú")
	}
	gen := hs.region(rgSideConv, 1, 0)
	hs.rightClick(gen.x+2, gen.y)
	if hs.m.menu == nil || hs.m.menu == first || hs.m.menu.title != "general" {
		t.Fatalf("el clic derecho con un menú abierto debía abrir el del nuevo destino")
	}
	// #general cannot be left.
	if contains(hs.menuLabels(), "Salir") {
		t.Fatal("no se puede salir de #general")
	}
	hs.key("esc")

	// DM entry: message / invite to group.
	dm := hs.region(rgSideConv, 4, 0)
	hs.rightClick(dm.x+2, dm.y)
	if labels = hs.menuLabels(); !contains(labels, "Invitar a grupo…") || contains(labels, "Salir") {
		t.Fatalf("menú de directo incorrecto: %v", labels)
	}
	hs.clickMenu("Invitar a grupo…")
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgPickGroup || len(hs.m.dialog.items) != 1 {
		t.Fatal("debía abrirse la lista de grupos")
	}
	hs.clickRegion(rgDlgItem, 0, 0)
	if !hs.fb.has("invite 3 2") {
		t.Fatalf("no se invitó a ana al grupo: %v", hs.fb.calls)
	}
	hs.ev(proto.EvOK, hs.fb.lastRef(), nil)
	if hs.m.dialog != nil || !strings.Contains(hs.screen(), "ana ya está en equipo") {
		t.Fatalf("la invitación aceptada debía cerrar el diálogo\n%s", hs.screen())
	}
}

func (f *fakeBackend) lastRef() string { return fmt.Sprintf("r%d", f.refN) }

func TestMarkReadAndLeaveFromMenu(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	// The chat's Last gives the newest ID: no history page needed.
	r := hs.region(rgSideConv, 2, 0)
	hs.rightClick(r.x+2, r.y)
	hs.clickMenu("Marcar como leída")
	if !hs.fb.has("read 2 9") || hs.m.convs[2].Unread != 0 || hs.fb.last("history 2") != "" {
		t.Fatalf("marcar como leída debía usar Last: %v", hs.fb.calls)
	}
	// Without Last (older server, or empty chat) a one-message page is fetched.
	r3 := hs.region(rgSideConv, 3, 0)
	hs.rightClick(r3.x+2, r3.y)
	hs.clickMenu("Marcar como leída")
	if !hs.fb.has("history 3 before=0 limit=1") {
		t.Fatalf("debía pedirse el último mensaje: %v", hs.fb.calls)
	}
	hs.ev(proto.EvHistory, hs.fb.lastRef(), proto.HistoryData{Conv: 3, Messages: []proto.Message{{ID: 77, Conv: 3}}, More: true})
	if !hs.fb.has("read 3 77") || hs.m.convs[3].Unread != 0 || hs.m.convs[3].loaded {
		t.Fatalf("marcar como leída falló: %v", hs.fb.calls)
	}

	r = hs.region(rgSideConv, 2, 0)
	hs.rightClick(r.x+2, r.y)
	hs.clickMenu("Salir")
	hs.clickButton("salir")
	if !hs.fb.has("leave 2") {
		t.Fatalf("no se envió leave: %v", hs.fb.calls)
	}
	hs.ev(proto.EvConvGone, hs.fb.lastRef(), proto.ConvRef{Conv: 2})
	if hs.m.convs[2] != nil || strings.Contains(hs.screen(), "◆ dev") {
		t.Fatal("dev debía desaparecer de la lista")
	}
}

func manyMessages(n int, firstID int64) []proto.Message {
	var out []proto.Message
	for i := 0; i < n; i++ {
		from, name := int64(2), "ana"
		if i%3 == 0 {
			from, name = 1, "eddy"
		}
		out = append(out, proto.Message{ID: firstID + int64(i), Conv: 1, From: from, FromName: name,
			Text: fmt.Sprintf("mensaje número %d", firstID+int64(i)), At: at(10, i%60)})
	}
	return out
}

func TestWheelScrollsWhatIsUnderThePointer(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.history(1, true, manyMessages(50, 100)...)
	c := hs.m.cur()
	area := hs.region(rgMsgArea, 0, 0)
	mx, my := area.x+10, area.y+3

	if !strings.Contains(hs.screen(), "mensaje número 149") {
		t.Fatal("al abrir debía verse el último mensaje")
	}
	hs.wheel(mx, my, true)
	if c.scroll != 3 {
		t.Fatalf("la rueda arriba debía subir 3 líneas: scroll=%d", c.scroll)
	}
	if hs.m.sideScroll != 0 {
		t.Fatal("la rueda sobre los mensajes no debe mover la barra lateral")
	}
	hs.wheel(mx, my, false)
	if c.scroll != 0 {
		t.Fatalf("la rueda abajo debía volver al final: scroll=%d", c.scroll)
	}

	// While scrolled up, new messages count as unread and do not move the view.
	hs.wheel(mx, my, true)
	before := hs.screen()
	nRead := len(hs.fb.calls)
	hs.ev(proto.EvMessage, "", proto.Message{ID: 500, Conv: 1, From: 2, FromName: "ana", Text: "nuevo abajo", At: at(14, 4)})
	if c.Unread != 1 || len(hs.fb.calls) != nRead {
		t.Fatalf("con el historial subido no debe marcarse leído: unread=%d", c.Unread)
	}
	if after := hs.screen(); messagesPart(after) != messagesPart(before) {
		t.Fatalf("la vista se movió al llegar un mensaje\nantes:\n%s\ndespués:\n%s", before, after)
	}
	for c.scroll > 0 {
		hs.wheel(mx, my, false)
	}
	hs.send(tickMsg{})
	if c.Unread != 0 || !hs.fb.has("read 1 500") {
		t.Fatalf("al volver al final debe marcarse leído: %v", hs.fb.last("read"))
	}

	// Reaching the top asks for the previous page, once.
	for i := 0; i < 200 && !c.loading; i++ {
		hs.wheel(mx, my, true)
	}
	if !hs.fb.has("history 1 before=100 limit=50") {
		t.Fatalf("al llegar arriba debía pedirse la página anterior: %v", hs.fb.last("history"))
	}
	n := len(hs.fb.calls)
	hs.wheel(mx, my, true)
	if len(hs.fb.calls) != n {
		t.Fatal("no debe pedirse dos veces la misma página")
	}
	top := messagesPart(hs.screen())
	hs.history(1, false, manyMessages(50, 50)...)
	if len(c.msgs) != 101 || c.more {
		t.Fatalf("la página anterior no se integró: %d mensajes, more=%v", len(c.msgs), c.more)
	}
	// Same messages stay on screen (only the note on the first row changes).
	if got := messagesPart(hs.screen()); tail(got, 10) != tail(top, 10) {
		t.Fatalf("la vista saltó al cargar mensajes anteriores\nantes:\n%s\ndespués:\n%s", top, got)
	}
	hs.wheel(mx, my, true)
	if !strings.Contains(hs.screen(), "mensaje número 99") {
		t.Fatalf("no se ven los mensajes anteriores\n%s", hs.screen())
	}

	// Chat list: only scrolls when it overflows; the pointer decides the target.
	for i := int64(20); i < 60; i++ {
		hs.ev(proto.EvConv, "", proto.Conversation{ID: i, Kind: proto.KindGroup, Name: fmt.Sprintf("grupo-%02d", i), Joined: true, Members: 1})
	}
	scroll := c.scroll
	hs.wheel(3, 5, false)
	hs.wheel(3, 6, false)
	if hs.m.sideScroll != 3 || c.scroll != scroll { // rows: the header and one chat
		t.Fatalf("la rueda sobre la lista debía moverla solo a ella, un chat por paso: lista=%d msgs=%d", hs.m.sideScroll, c.scroll)
	}
	if !strings.Contains(hs.screen(), "↑ 1 más · ↓ ") {
		t.Fatalf("falta el indicador de desplazamiento\n%s", hs.screen())
	}
	if _, ok := hs.m.find(rgSideConv, 1, 0); ok {
		t.Fatal("el primer chat debía quedar fuera de la vista")
	}
	checkFrame(t, hs.m, "lista desplazada")
	// Keyboard selection scrolls the list to stay visible.
	hs.key("tab")
	for i := 0; i < 30; i++ {
		hs.key("down")
	}
	if _, ok := hs.m.find(rgSideConv, hs.m.sideSel, 0); !ok || hs.m.sideScroll < 10 {
		t.Fatalf("el chat elegido debe seguir visible: scroll=%d", hs.m.sideScroll)
	}
	hs.key("esc")
	for i := 0; i < 50; i++ {
		hs.wheel(3, 5, true)
	}
	if hs.m.sideScroll != 0 {
		t.Fatalf("la lista debía volver arriba: %d", hs.m.sideScroll)
	}

	// Dialog list.
	for i := int64(100); i < 160; i++ {
		hs.ev(proto.EvUser, "", proto.User{ID: i, Name: fmt.Sprintf("persona-%d", i)})
	}
	hs.key("ctrl+n", "down", "enter")
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgDM {
		t.Fatal("debía abrirse 'mensaje directo'")
	}
	item := hs.region(rgDlgItem, 0, 0)
	hs.wheel(item.x+2, item.y, false)
	if hs.m.dialog.scroll != 2 {
		t.Fatalf("la rueda debía mover la lista del diálogo: %d", hs.m.dialog.scroll)
	}
	checkFrame(t, hs.m, "diálogo con lista larga")
}

// messagesPart keeps only the message area columns/rows of an 80x24 screen.
func messagesPart(scr string) string {
	lines := strings.Split(scr, "\n")
	var out []string
	for _, l := range lines[3 : len(lines)-4] {
		if i := strings.Index(l, "│"); i >= 0 {
			l = l[i:]
		}
		out = append(out, strings.TrimRight(l, " "))
	}
	return strings.Join(out, "\n")
}

func tail(s string, n int) string {
	lines := strings.Split(s, "\n")
	return strings.Join(lines[max(len(lines)-n, 0):], "\n")
}

func TestKeyboardOnlyFlow(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.history(1, false, sampleMessages()...)

	// Typing and sending.
	hs.typeText("hola a todos")
	if !hs.fb.has("typing 1") {
		t.Fatal("no se avisó que está escribiendo")
	}
	typings := 0
	for _, c := range hs.fb.calls {
		if c == "typing 1" {
			typings++
		}
	}
	if typings != 1 {
		t.Fatalf("el aviso de escritura debe limitarse: %d envíos", typings)
	}
	hs.now = hs.now.Add(3 * time.Second)
	hs.typeText("!")
	if n := strings.Count(strings.Join(hs.fb.calls, "\n"), "typing 1"); n != 2 {
		t.Fatalf("pasado el intervalo debía avisarse otra vez: %d", n)
	}
	hs.key("enter")
	if !hs.fb.has("send 1 hola a todos!") || hs.m.input.Value() != "" {
		t.Fatalf("Enter no envió: %v", hs.fb.calls)
	}

	// Tab: input -> sidebar -> messages -> input.
	hs.key("tab")
	if hs.m.focus != focusSidebar || hs.m.sideSel != 1 {
		t.Fatalf("Tab debía ir a la barra lateral: focus=%d sel=%d", hs.m.focus, hs.m.sideSel)
	}
	hs.key("down", "down") // general, dev, equipo
	if hs.m.sideSel != 3 {
		t.Fatalf("↓↓ debía elegir el grupo: %d", hs.m.sideSel)
	}
	// Context menu from the keyboard, next to the row.
	hs.key("ctrl+x")
	if hs.m.menu == nil || hs.m.menu.title != "equipo" {
		t.Fatal("ctrl+x debía abrir el menú del grupo")
	}
	row := hs.region(rgSideConv, 3, 0)
	if hs.m.menu.y != row.y+1 {
		t.Fatalf("el menú debía abrirse junto a la fila: y=%d fila=%d", hs.m.menu.y, row.y)
	}
	hs.key("down", "down", "enter") // Abrir, Marcar…, Ver miembros
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgMembers || !hs.fb.has("members 3") {
		t.Fatalf("'Ver miembros' no abrió el panel: %v", hs.fb.calls)
	}
	hs.key("esc")
	if hs.m.dialog != nil {
		t.Fatal("Esc debía cerrar el panel")
	}
	hs.key("enter")
	if hs.m.current != 3 || hs.m.focus != focusInput {
		t.Fatalf("Enter debía abrir el grupo y volver a escribir: current=%d", hs.m.current)
	}

	// Messages panel: select, menu, copy.
	hs.key("alt+up", "alt+up") // back to general through dev
	if hs.m.current != 1 {
		t.Fatalf("alt+↑ debía volver a general: %d", hs.m.current)
	}
	hs.key("shift+tab")
	if hs.m.focus != focusMessages || hs.m.cur().sel != 2 {
		t.Fatalf("shift+tab debía ir a los mensajes con el último elegido: focus=%d sel=%d", hs.m.focus, hs.m.cur().sel)
	}
	hs.key("enter") // a file: Enter downloads
	if !hs.fb.has("download 7") {
		t.Fatal("Enter sobre un archivo debía descargarlo")
	}
	hs.key("up")
	hs.key("m")
	if !contains(hs.menuLabels(), "Borrar") {
		t.Fatalf("menú del mensaje propio por teclado: %v", hs.menuLabels())
	}
	hs.key("esc", "esc")
	if hs.m.focus != focusInput {
		t.Fatal("Esc debía volver a la escritura")
	}

	// New group, all by keyboard. There is nothing about channels to pick.
	hs.key("ctrl+n")
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgChoice {
		t.Fatal("ctrl+n debía abrir 'nuevo'")
	}
	if n := len(hs.m.dialog.items); n != 2 || hs.m.dialog.items[0].label != "Nuevo grupo" || hs.m.dialog.items[1].label != "Mensaje directo" {
		t.Fatalf("'nuevo' solo ofrece grupo y directo: %+v", hs.m.dialog.items)
	}
	hs.key("enter")
	hs.typeText("Mal Nombre")
	hs.key("tab", "tab", "enter") // members list, buttons, [crear]
	if hs.m.dialog.err == "" || hs.fb.last("create") != "" {
		t.Fatal("un nombre inválido debía rechazarse en el diálogo")
	}
	hs.key("shift+tab", "shift+tab")
	for range "Mal Nombre" {
		hs.run(hs.send(tea.KeyPressMsg{Code: tea.KeyBackspace}))
	}
	hs.typeText("amigos")
	hs.key("down", "space", "down", "space", "space", "tab", "enter")
	if hs.fb.last("create") != "create group amigos [2]" {
		t.Fatalf("grupo mal creado: %q", hs.fb.last("create"))
	}
	// The server refuses: shown inside the dialog, which stays open.
	hs.ev(proto.EvError, hs.fb.lastRef(), proto.ErrorData{Code: proto.ErrBadRequest, Message: "no se pudo crear"})
	if hs.m.dialog == nil || hs.m.dialog.err != "no se pudo crear" {
		t.Fatal("el error del servidor debía mostrarse en el diálogo")
	}
	hs.key("enter")
	hs.ev(proto.EvConv, hs.fb.lastRef(), proto.Conversation{ID: 9, Kind: proto.KindGroup, Name: "amigos", Members: 2, Joined: true})
	if hs.m.dialog != nil || hs.m.current != 9 || !strings.Contains(hs.screen(), "amigos · 2 miembros") {
		t.Fatalf("el grupo creado debía abrirse\n%s", hs.screen())
	}

	// Direct message.
	hs.key("ctrl+n", "down", "enter", "down", "enter")
	if hs.fb.last("dm") != "dm 3" {
		t.Fatalf("directo mal creado: %q", hs.fb.last("dm"))
	}
	hs.ev(proto.EvConv, hs.fb.lastRef(), proto.Conversation{ID: 5, Kind: proto.KindDM, Peer: 3, Members: 2, Joined: true})
	if hs.m.current != 5 || hs.m.dialog != nil {
		t.Fatal("el directo debía abrirse")
	}

	// Help and quit.
	hs.key("f1")
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgHelp || !strings.Contains(hs.screen(), "Cambiar de panel: chats, mensajes, escritura") {
		t.Fatalf("F1 debía mostrar la ayuda\n%s", hs.screen())
	}
	// The list is longer than a small window: the end is reached by scrolling.
	hs.key("end")
	if !strings.Contains(hs.screen(), "Seleccionar texto del terminal") {
		t.Fatalf("el final de la ayuda debía alcanzarse con el teclado\n%s", hs.screen())
	}
	hs.key("esc")
	_, cmd := hs.m.Update(keyMsg("ctrl+q"))
	if cmd == nil || hs.fb.closed == 0 {
		t.Fatal("ctrl+q debía salir y cerrar la conexión")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("ctrl+q debía devolver tea.Quit")
	}
}

func TestMembersPanelAndUserMenu(t *testing.T) {
	hs := newMain(t, 80, 24, true)
	hs.clickRegion(rgSideConv, 3, 0)
	hs.clickRegion(rgHeader, 0, 0)
	d := hs.m.dialog
	if d == nil || d.kind != dlgMembers || !hs.fb.has("members 3") {
		t.Fatalf("el clic en el encabezado debía abrir miembros: %v", hs.fb.calls)
	}
	hs.ev(proto.EvMembers, hs.fb.lastRef(), proto.MembersData{Conv: 3, Users: []proto.User{{ID: 1, Name: "eddy"}, {ID: 2, Name: "ana"}}})
	scr := hs.screen()
	if !strings.Contains(scr, "● ana") || !strings.Contains(scr, "tú") || !strings.Contains(scr, "Miembros · 2") {
		t.Fatalf("panel de miembros incompleto\n%s", scr)
	}
	// Presence updates live.
	hs.ev(proto.EvPresence, "", proto.PresenceData{User: 2, Online: false})
	if !strings.Contains(hs.screen(), "○ ana") {
		t.Fatal("la presencia no se actualizó en el panel")
	}

	// Right click on a user: DM / invite to group.
	var anaIdx int
	for i, it := range d.items {
		if it.id == 2 {
			anaIdx = i
		}
	}
	r := hs.region(rgDlgItem, 0, anaIdx)
	hs.rightClick(r.x+3, r.y)
	if labels := hs.menuLabels(); len(labels) != 2 || labels[0] != "Mensaje directo" || labels[1] != "Invitar a grupo…" {
		t.Fatalf("menú de usuario incorrecto: %v", labels)
	}
	hs.clickMenu("Mensaje directo")
	if !hs.fb.has("dm 2") {
		t.Fatalf("no se pidió el directo: %v", hs.fb.calls)
	}
	hs.ev(proto.EvConv, hs.fb.lastRef(), proto.Conversation{ID: 4, Kind: proto.KindDM, Peer: 2, Members: 2, Joined: true})
	if hs.m.current != 4 || hs.m.dialog != nil {
		t.Fatal("el directo debía abrirse y cerrar el panel")
	}
	// No menu on myself.
	hs.clickRegion(rgSideConv, 3, 0)
	hs.key("ctrl+g")
	hs.ev(proto.EvMembers, "", proto.MembersData{Conv: 3, Users: []proto.User{{ID: 1, Name: "eddy"}}})
	hs.key("ctrl+x")
	if hs.m.menu != nil {
		t.Fatal("no hay menú sobre uno mismo")
	}

	// Invite button: lists who is not in yet.
	hs.clickButton("invitar")
	if hs.m.dialog.kind != dlgInviteUser || len(hs.m.dialog.items) != 2 {
		t.Fatalf("lista para invitar incorrecta: %+v", hs.m.dialog.items)
	}
	// Clicking outside the dialog closes it.
	hs.click(0, 0)
	if hs.m.dialog != nil {
		t.Fatal("el clic fuera debía cerrar el diálogo")
	}

	// Admin: create an invitation from the session menu.
	hs.clickRegion(rgTopUser, 0, 0)
	hs.clickMenu("Crear invitación")
	if !hs.fb.has("mkinvite") {
		t.Fatal("no se pidió la invitación")
	}
	hs.ev(proto.EvInviteCode, hs.fb.lastRef(), proto.InviteCodeData{Code: "K7Q2-ZZ91"})
	if hs.m.dialog == nil || !strings.Contains(hs.screen(), "K7Q2-ZZ91") {
		t.Fatalf("no se mostró el código\n%s", hs.screen())
	}
	hs.clickButton("copiar")
	if !strings.Contains(hs.screen(), "K7Q2-ZZ91") {
		t.Fatal("copiar no debe cerrar el diálogo del código")
	}
}

func TestFilesAttachAndButtons(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.history(1, false, sampleMessages()...)

	// Clicking the file row downloads it.
	hs.clickRegion(rgFileRow, 0, 2)
	if !hs.fb.has("download 7") {
		t.Fatalf("el clic en el archivo no lo descargó: %v", hs.fb.calls)
	}
	// [archivos] lists them.
	hs.clickRegion(rgFilesBtn, 0, 0)
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgFiles || len(hs.m.dialog.items) != 1 {
		t.Fatal("[archivos] debía listar un archivo")
	}
	hs.fb.calls = nil
	hs.clickRegion(rgDlgItem, 0, 0)
	if !hs.fb.has("download 7") {
		t.Fatal("el clic en la lista de archivos debía descargar")
	}
	hs.key("esc")

	// [adjuntar]: errors inline, then a real upload.
	dir := t.TempDir()
	small := filepath.Join(dir, "chico con espacio.txt")
	big := filepath.Join(dir, "grande.bin")
	os.WriteFile(small, []byte("hola"), 0o644)
	os.WriteFile(big, make([]byte, 2<<20), 0o644)

	hs.clickRegion(rgAttachBtn, 0, 0)
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgAttach {
		t.Fatal("[adjuntar] debía abrir su diálogo")
	}
	hs.key("enter")
	if hs.m.dialog.err == "" {
		t.Fatal("una ruta vacía debía dar error")
	}
	hs.run(hs.send(tea.PasteMsg{Content: big}))
	hs.key("enter")
	if !strings.Contains(hs.m.dialog.err, "límite") || len(hs.fb.uploads) != 0 {
		t.Fatalf("un archivo sobre el límite debía rechazarse: %q", hs.m.dialog.err)
	}
	if !strings.Contains(hs.screen(), "El archivo pesa 2 MB y el límite es 1 MB") {
		t.Fatalf("el error no se ve en el diálogo\n%s", hs.screen())
	}
	hs.key("ctrl+u")
	hs.run(hs.send(tea.PasteMsg{Content: strings.ReplaceAll(small, " ", `\ `)}))
	hs.key("enter")
	if len(hs.fb.uploads) != 1 || hs.fb.uploads[0] != small {
		t.Fatalf("no se subió el archivo: %v", hs.fb.uploads)
	}
	if hs.m.dialog != nil || !strings.Contains(hs.screen(), "Archivo enviado: chico con espacio.txt") {
		t.Fatalf("tras subir debía cerrarse el diálogo\n%s", hs.screen())
	}

	// ~ expansion.
	if home, err := os.UserHomeDir(); err == nil {
		if _, err := hs.m.checkUpload("~"); err == nil || !strings.Contains(err.Error(), "carpeta") {
			t.Fatalf("~ debía expandirse a %s (una carpeta): %v", home, err)
		}
	}

	// Clicking the input focuses it; clicking a message selects it.
	hs.clickRegion(rgMsg, 0, 0)
	if hs.m.focus != focusMessages || hs.m.cur().sel != 0 {
		t.Fatal("el clic en un mensaje debía seleccionarlo")
	}
	hs.clickRegion(rgInput, 0, 0)
	if hs.m.focus != focusInput {
		t.Fatal("el clic en la escritura debía enfocarla")
	}
	hs.clickRegion(rgSideNew, 0, 0)
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgChoice {
		t.Fatal("[+ nuevo] debía abrir su diálogo")
	}
	// Mouse in the choice dialog.
	hs.clickRegion(rgDlgItem, 0, 1)
	if hs.m.dialog.kind != dlgDM {
		t.Fatal("el clic en 'Mensaje directo' debía abrir la lista de usuarios")
	}
}

func TestUnreadPresenceAndResync(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.history(1, false, sampleMessages()...)
	if !hs.fb.has("read 1 12") {
		t.Fatalf("lo visto debía marcarse leído: %v", hs.fb.calls)
	}
	// A message elsewhere bumps that conversation's count.
	hs.ev(proto.EvMessage, "", proto.Message{ID: 20, Conv: 3, From: 2, FromName: "ana", Text: "ey", At: at(14, 4)})
	if hs.m.convs[3].Unread != 1 {
		t.Fatalf("no leídos del grupo = %d", hs.m.convs[3].Unread)
	}
	// One in the open conversation is read at once.
	hs.ev(proto.EvMessage, "", proto.Message{ID: 21, Conv: 1, From: 2, FromName: "ana", Text: "aquí", At: at(14, 4)})
	if hs.m.convs[1].Unread != 0 || !hs.fb.has("read 1 21") {
		t.Fatalf("el mensaje visible debía marcarse leído: %v", hs.fb.last("read"))
	}
	// My own echo never counts as unread, and duplicates are ignored.
	mine := proto.Message{ID: 22, Conv: 1, From: 1, FromName: "eddy", Text: "yo", At: at(14, 4)}
	hs.ev(proto.EvMessage, "r1", mine)
	hs.ev(proto.EvMessage, "", mine)
	if n := len(hs.m.convs[1].msgs); n != 5 {
		t.Fatalf("mensajes duplicados: %d", n)
	}

	hs.ev(proto.EvPresence, "", proto.PresenceData{User: 3, Online: true})
	if !strings.Contains(hs.screen(), "● luis") {
		t.Fatal("la presencia de luis no cambió en la barra lateral")
	}
	hs.ev(proto.EvUser, "", proto.User{ID: 8, Name: "nueva"})
	if hs.m.users[8].Name != "nueva" {
		t.Fatal("el usuario nuevo no se registró")
	}
	// Invited to a group by someone else.
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 30, Kind: proto.KindGroup, Name: "sorpresa", Members: 2, Joined: true})
	if hs.m.current != 1 || !strings.Contains(hs.screen(), "◆ sorpresa") || !strings.Contains(hs.screen(), "Te agregaron al grupo sorpresa") {
		t.Fatalf("el grupo nuevo debía aparecer sin cambiar de conversación\n%s", hs.screen())
	}

	// Connection drops: state shown, sending keeps the text.
	hs.ev(client.EvDisconnected, "", nil)
	if !strings.Contains(hs.screen(), "sin conexión") {
		t.Fatal("falta el estado sin conexión")
	}
	hs.fb.offline = true
	hs.typeText("no se pierde")
	hs.key("enter")
	if hs.m.input.Value() != "no se pierde" || !strings.Contains(hs.screen(), "sin conexión con el servidor") {
		t.Fatalf("sin conexión el texto debe quedarse\n%s", hs.screen())
	}
	hs.fb.offline = false

	// Reconnect: a new ready resyncs conversations and reloads the open one.
	hs.fb.calls = nil
	rd := readyData(false)
	rd.Convs = rd.Convs[:1] // only general is left
	hs.ev(proto.EvReady, "", rd)
	if len(hs.m.convs) != 1 || hs.m.conn != connOnline || !hs.fb.has("history 1 before=0 limit=50") {
		t.Fatalf("la resincronización falló: %d convs, %v", len(hs.m.convs), hs.fb.calls)
	}
	hs.history(1, false, sampleMessages()[:1]...)
	if n := len(hs.m.convs[1].msgs); n != 1 {
		t.Fatalf("tras reconectar el historial debe reemplazarse: %d mensajes", n)
	}

	// Token rejected: back to login, session dropped.
	hs.ev(client.EvAuthFailed, "", nil)
	if hs.m.screen != screenLogin || hs.fb.loggedOut != 1 || !strings.Contains(hs.screen(), "La sesión ya no es válida") {
		t.Fatalf("la sesión inválida debía volver al login\n%s", hs.screen())
	}
}

func TestLoginRegisterAndFingerprint(t *testing.T) {
	fb := &fakeBackend{server: "chat.local:8443"}
	var servers []string
	hs := &harness{t: t, fb: fb, now: testNow}
	hs.m = New(Options{Server: "chat.local:8443", Now: func() time.Time { return hs.now },
		Connect: func(s string) Backend { servers = append(servers, s); return fb }})
	hs.m.Init()
	hs.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	scr := hs.screen()
	for _, want := range []string{"termchat", "Servidor", "chat.local:8443", "Usuario", "Contraseña", "[ entrar ]", "[ crear una cuenta ]"} {
		if !strings.Contains(scr, want) {
			t.Fatalf("falta %q en el login\n%s", want, scr)
		}
	}
	if strings.Contains(scr, "Invitación") {
		t.Fatal("la invitación solo aparece al registrarse")
	}

	// Empty form: inline error, nothing sent.
	hs.key("enter")
	if hs.m.login.err == "" || len(fb.calls) != 0 {
		t.Fatal("un formulario vacío debía dar error")
	}

	// First contact: unknown certificate -> fingerprint dialog.
	fp := strings.Repeat("ab12", 16)
	fb.loginErr = []error{&client.UnknownCertError{Server: "chat.local:8443", Fingerprint: fp}, errors.New("usuario o contraseña incorrectos")}
	hs.typeText("eddy")
	hs.key("tab")
	hs.typeText("secreto123")
	if strings.Contains(hs.screen(), "secreto123") {
		t.Fatal("la contraseña no debe verse")
	}
	hs.key("enter")
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgTrust {
		t.Fatalf("debía pedirse confirmar la huella\n%s", hs.screen())
	}
	if !strings.Contains(hs.screen(), "ab12 ab12 ab12") || len(fb.trusted) != 0 {
		t.Fatalf("la huella debe mostrarse antes de confiar\n%s", hs.screen())
	}
	checkFrame(t, hs.m, "huella")
	// Cancel is the default: Enter does not trust.
	hs.key("enter")
	if len(fb.trusted) != 0 || hs.m.dialog != nil || hs.m.screen != screenLogin {
		t.Fatal("cancelar no debía confiar")
	}
	// Again, and accept with the mouse this time.
	fb.loginErr = append([]error{&client.UnknownCertError{Server: "chat.local:8443", Fingerprint: fp}}, fb.loginErr...)
	hs.key("enter")
	hs.clickButton("confiar y continuar")
	if len(fb.trusted) != 1 || fb.trusted[0] != fp {
		t.Fatalf("no se fijó la huella: %v", fb.trusted)
	}
	// The retry hit a wrong password: inline error, still on login.
	if hs.m.screen != screenLogin || !strings.Contains(hs.screen(), "usuario o contraseña incorrectos") {
		t.Fatalf("el error de login debía verse en el formulario\n%s", hs.screen())
	}

	// Switch to register with the mouse; the invite field appears.
	hs.clickRegion(rgLoginToggle, 0, 0)
	if !hs.m.login.register || !strings.Contains(hs.screen(), "Invitación") || !strings.Contains(hs.screen(), "[ registrarme ]") {
		t.Fatalf("no cambió a registro\n%s", hs.screen())
	}
	hs.clickRegion(rgLoginField, 0, lfInvite)
	hs.typeText("K7Q2")
	hs.clickRegion(rgLoginSubmit, 0, 0)
	if !contains(fb.calls, "register eddy K7Q2") {
		t.Fatalf("no se registró: %v", fb.calls)
	}
	if hs.m.screen != screenMain || fb.started != 1 || hs.m.me.Name != "eddy" {
		t.Fatalf("tras registrarse debía entrar: screen=%d started=%d", hs.m.screen, fb.started)
	}
	if servers[len(servers)-1] != "chat.local:8443" {
		t.Fatalf("servidor inesperado: %v", servers)
	}
	if !strings.Contains(hs.screen(), "Conectando con el servidor…") {
		t.Fatalf("antes del ready debe verse 'conectando'\n%s", hs.screen())
	}
	hs.ev(proto.EvReady, "", readyData(false))
	if hs.m.current != 1 {
		t.Fatal("tras el ready debía abrirse general")
	}

	// Logout from the session menu (ctrl+s).
	hs.key("ctrl+s")
	hs.clickMenu("Cerrar sesión")
	if hs.m.screen != screenLogin || fb.loggedOut != 1 || len(hs.m.convs) != 0 {
		t.Fatal("cerrar sesión debía volver al login y borrar la sesión")
	}
	// Events from the old connection are ignored.
	hs.send(backendMsg{gen: hs.m.gen - 1, ev: client.Event{Type: proto.EvReady, Data: readyData(false)}})
	if len(hs.m.convs) != 0 {
		t.Fatal("un evento de la conexión anterior no debe aplicarse")
	}
}

func TestSmallAndOddWindows(t *testing.T) {
	sizes := [][2]int{{40, 12}, {80, 24}, {140, 40}, {59, 10}, {60, 8}, {20, 8}, {24, 9}, {19, 30}, {80, 7}, {10, 3}, {1, 1}, {200, 60}, {33, 14}}
	long := strings.Repeat("nombre-larguísimo-", 6)
	wide := "日本語のチャンネル名はとても長いです"
	steps := []struct {
		name string
		do   func(hs *harness)
	}{
		{"principal", func(hs *harness) {}},
		{"mensajes", func(hs *harness) {
			msgs := sampleMessages()
			msgs = append(msgs,
				proto.Message{ID: 13, Conv: 1, From: 2, FromName: long, Text: strings.Repeat("palabra ", 80), At: at(14, 4)},
				proto.Message{ID: 14, Conv: 1, From: 1, FromName: "eddy", Text: strings.Repeat("x", 300), At: at(14, 4)},
				proto.Message{ID: 15, Conv: 1, From: 2, FromName: wide, Text: strings.Repeat(wide, 5) + " 한국어 텍스트 ✓ àéîõü", At: at(14, 4)},
				proto.Message{ID: 16, Conv: 1, From: 3, FromName: "luis", File: &proto.File{ID: 9, Name: wide + long + ".pdf", Size: 3 << 30}, At: at(9, 0) - 86400000},
				proto.Message{ID: 17, Conv: 1, From: 2, FromName: "ana", Text: "con\x1b[31m escape\x07 y\ttab\r\nsalto", At: at(14, 4)},
			)
			hs.history(1, true, msgs...)
			hs.ev(proto.EvTyping, "", proto.TypingData{Conv: 1, User: 2})
		}},
		{"nombres largos", func(hs *harness) {
			hs.ev(proto.EvConv, "", proto.Conversation{ID: 50, Kind: proto.KindChannel, Name: long, Members: 1234, Joined: true, Unread: 250})
			hs.ev(proto.EvConv, "", proto.Conversation{ID: 51, Kind: proto.KindGroup, Name: wide, Members: 2, Joined: true, Unread: 7})
			hs.ev(proto.EvUser, "", proto.User{ID: 60, Name: wide, Online: true})
			hs.ev(proto.EvConv, "", proto.Conversation{ID: 52, Kind: proto.KindDM, Peer: 60, Members: 2, Joined: true})
			hs.m.openConv(51)
		}},
		{"barra lateral", func(hs *harness) { hs.send(keyMsg("tab")); hs.send(keyMsg("down")) }},
		{"menú de conversación", func(hs *harness) { hs.send(keyMsg("ctrl+x")) }},
		{"mensajes con foco", func(hs *harness) {
			hs.send(keyMsg("esc"))
			hs.m.openConv(1)
			hs.send(keyMsg("shift+tab"))
			hs.send(keyMsg("up"))
			hs.send(keyMsg("up"))
		}},
		{"menú de mensaje", func(hs *harness) { hs.send(keyMsg("ctrl+x")) }},
		{"nuevo", func(hs *harness) { hs.send(keyMsg("esc")); hs.send(keyMsg("ctrl+n")) }},
		{"grupo nuevo", func(hs *harness) { hs.m.dialog = groupDialog(hs.m) }},
		{"adjuntar con error", func(hs *harness) {
			hs.m.dialog = attachDialog(hs.m, hs.m.cur())
			hs.m.dialog.err = "No existe: /una/ruta/" + long
		}},
		{"miembros", func(hs *harness) {
			hs.m.showMembers(1)
			var us []proto.User
			for i := int64(1); i < 80; i++ {
				us = append(us, proto.User{ID: i, Name: fmt.Sprintf("%s%d", wide, i), Online: i%2 == 0})
			}
			hs.m.dialog.fillMembers(hs.m, us, []int64{1, 2})
		}},
		{"ayuda", func(hs *harness) { hs.m.dialog = helpDialog("v1.2.3") }},
		{"imagen cargando", func(hs *harness) {
			hs.fb.blobs = map[int64][]byte{70: pngBytes(quadrants(300, 120))}
			hs.m.viewImage(imageMsg(60, 70, wide+long+".png"))
		}},
		{"imagen", func(hs *harness) {
			pic, _ := decodePicture(hs.fb.blobs[70])
			pic.fileID = 70
			hs.m.dialog.img.pic = pic
			hs.m.dialog.title = hs.m.imageTitle(hs.m.dialog.img)
		}},
		{"imagen alta", func(hs *harness) {
			pic, _ := decodePicture(pngBytes(quadrants(40, 900)))
			pic.fileID = 71
			hs.m.dialog.img.pic = pic
		}},
		{"imagen con error", func(hs *harness) {
			hs.m.dialog.img.pic, hs.m.dialog.img.loadErr = nil, "no se pudo conectar con "+long
		}},
		{"código", func(hs *harness) { hs.m.dialog = inviteCodeDialog(long) }},
		{"huella", func(hs *harness) {
			hs.m.dialog = trustDialog("servidor.ejemplo.com:8443", strings.Repeat("0f", 32), closeDialog)
		}},
		{"cambiar contraseña", func(hs *harness) {
			hs.m.menu = nil
			hs.m.showPassword()
			hs.m.dialog.err = "La contraseña nueva debe tener al menos 8 caracteres. " + long
		}},
		{"cambio obligatorio", func(hs *harness) {
			hs.m.dialog = passwordDialog(hs.m, true, long)
			hs.m.dialog.busy = "cambiando…"
		}},
		{"sesiones", func(hs *harness) {
			hs.m.dialog = nil
			hs.m.showSessions()
			var ss []proto.Session
			for i := int64(1); i < 40; i++ {
				ss = append(ss, proto.Session{ID: i, Created: at(9, 0) - i*86400000*20, LastSeen: at(14, 0) - i*3600000,
					Addr: "2001:0db8:85a3:0000:0000:8a2e:0370:7334", Current: i == 1})
			}
			hs.m.dialog.fillSessions(hs.m, ss)
			hs.m.dialog.note = "Sesión cerrada. " + long
		}},
		{"confirmar sobre sesiones", func(hs *harness) { hs.m.confirmRevoke(hs.m.dialog.items[3]) }},
		{"usuarios", func(hs *harness) {
			hs.m.dialog = nil
			for i := int64(100); i < 160; i++ {
				hs.m.users[i] = proto.User{ID: i, Name: fmt.Sprintf("%s%d", wide, i), Online: i%2 == 0, Admin: i%3 == 0, Disabled: i%4 == 0}
			}
			hs.m.showUsers()
			hs.m.dialog.setFocus(dfList)
			hs.m.dialog.sel = 7
		}},
		{"menú de cuenta", func(hs *harness) { hs.send(keyMsg("enter")) }},
		{"contraseña temporal", func(hs *harness) {
			hs.m.menu = nil
			hs.m.onTempPassword(proto.TempPasswordData{User: 100, Password: long}, "")
		}},
		{"miembros como admin", func(hs *harness) {
			hs.m.dialog = nil
			hs.ev(proto.EvConv, "", proto.Conversation{ID: 51, Kind: proto.KindGroup, Name: wide, Members: 2, Joined: true, Admin: true})
			hs.m.showMembers(51)
			hs.m.dialog.fillMembers(hs.m, []proto.User{{ID: 1, Name: "eddy"}, {ID: 60, Name: wide}, {ID: 2, Name: "ana", Disabled: true}}, []int64{1, 60})
			hs.m.dialog.sel = 1
		}},
		{"menú de miembro", func(hs *harness) { hs.send(keyMsg("enter")) }},
		{"renombrar", func(hs *harness) {
			hs.m.menu = nil
			hs.m.showRename(51)
			hs.m.dialog.err = "Usa de 2 a 32 caracteres: a-z, 0-9, _ o -"
		}},
		{"expulsado", func(hs *harness) {
			hs.ev(proto.EvConvGone, "", proto.ConvRef{Conv: 51})
		}},
		{"sin conexión", func(hs *harness) {
			hs.m.dialog = nil
			hs.ev(client.EvDisconnected, "", client.Event{}.Err)
			hs.m.connErr = "no se pudo conectar con " + long
		}},
		{"login", func(hs *harness) { hs.m.toLogin("La sesión ya no es válida. Vuelve a entrar.") }},
		{"registro", func(hs *harness) { hs.m.login.toggle(); hs.m.login.err = long }},
	}
	for _, size := range sizes {
		w, h := size[0], size[1]
		hs := newMain(t, w, h, true)
		for _, st := range steps {
			st.do(hs)
			what := st.name
			checkFrame(t, hs.m, what)
			// Resizing at any point must be safe too, and so must stray clicks.
			for _, other := range sizes {
				hs.send(tea.WindowSizeMsg{Width: other[0], Height: other[1]})
				checkFrame(t, hs.m, what+" (redimensionado)")
			}
			hs.send(tea.WindowSizeMsg{Width: w, Height: h})
			saved, savedMenu := hs.m.dialog, hs.m.menu
			hs.send(tea.MouseMotionMsg{X: w / 2, Y: h / 2})
			hs.send(tea.MouseWheelMsg{X: w / 2, Y: h / 2, Button: tea.MouseWheelUp})
			hs.send(tea.MouseClickMsg{X: w + 5, Y: h + 5, Button: tea.MouseRight})
			hs.send(tea.MouseClickMsg{X: -1, Y: -1, Button: tea.MouseLeft})
			checkFrame(t, hs.m, what+" (tras clics perdidos)")
			hs.m.dialog, hs.m.menu = saved, savedMenu
		}
	}
}

func TestNarrowWindowHidesSidebar(t *testing.T) {
	hs := newMain(t, 50, 16, false)
	hs.history(1, false, sampleMessages()...)
	scr := hs.screen()
	if strings.Contains(scr, "[+ nuevo]") || !strings.Contains(scr, "ya quedó el servidor?") || !strings.Contains(scr, "[≡]") {
		t.Fatalf("en una ventana angosta solo debe verse la conversación\n%s", scr)
	}
	t.Log("\n" + scr)
	// The [≡] button (or Tab) shows the list full width; picking returns.
	hs.clickRegion(rgSideToggle, 0, 0)
	scr = hs.screen()
	t.Log("\n" + scr)
	if !strings.Contains(scr, "[+ nuevo]") || !strings.Contains(scr, "luis: ▤ notas.pdf") || strings.Contains(scr, "ya quedó el servidor?") {
		t.Fatalf("[≡] debía mostrar la lista\n%s", scr)
	}
	hs.clickRegion(rgSideConv, 3, 0)
	if hs.m.current != 3 || !strings.Contains(hs.screen(), "equipo · 3 miembros") || strings.Contains(hs.screen(), "[+ nuevo]") {
		t.Fatalf("elegir debía volver a la conversación\n%s", hs.screen())
	}
	hs.key("tab", "up", "enter") // the chat above equipo is dev
	if hs.m.current != 2 {
		t.Fatalf("por teclado también: current=%d", hs.m.current)
	}
	// Tiny window: a message instead of a broken layout.
	hs.send(tea.WindowSizeMsg{Width: 18, Height: 5})
	if !strings.Contains(hs.screen(), "ventana muy peque") {
		t.Fatalf("falta el aviso de ventana pequeña\n%s", hs.screen())
	}
}

func TestViewSettings(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	v := hs.m.View()
	if !v.AltScreen || v.MouseMode != tea.MouseModeCellMotion {
		t.Fatal("la vista debe usar pantalla alterna y capturar el mouse")
	}
	hs.key("ctrl+x")
	if hs.m.menu == nil || hs.m.View().MouseMode != tea.MouseModeAllMotion {
		t.Fatal("con un menú abierto debe reportarse el movimiento (resaltado al pasar)")
	}
	hs.key("esc")
	if strings.Count(v.Content, "\n") != 23 {
		t.Fatalf("la vista debe tener 24 líneas: %d", strings.Count(v.Content, "\n")+1)
	}
}

func TestSectionsHeadersNavigationAndScroll(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	rowOf := func(text string) int {
		t.Helper()
		g := hs.m.geom()
		for y, l := range strings.Split(hs.screen(), "\n") {
			if strings.Contains(ansi.Truncate(l, g.sideW, ""), text) {
				return y
			}
		}
		t.Fatalf("no se ve %q en la lista\n%s", text, hs.screen())
		return -1
	}
	hasRow := func(text string) bool {
		g := hs.m.geom()
		for _, l := range strings.Split(hs.screen(), "\n") {
			if strings.Contains(ansi.Truncate(l, g.sideW, ""), text) {
				return true
			}
		}
		return false
	}

	// GRUPOS first (channels included), then DMS; each header right above
	// the first chat of its section.
	gy, dy := rowOf("GRUPOS"), rowOf("DMS")
	if gy != 1 || hs.region(rgSideConv, 1, 0).y != gy+1 || hs.region(rgSideConv, 4, 0).y != dy+1 || dy != hs.region(rgSideConv, 3, 0).y+2 {
		t.Fatalf("encabezados mal colocados: GRUPOS=%d DMS=%d\n%s", gy, dy, hs.screen())
	}

	// A click on a header selects nothing; the row right below it works.
	hs.click(3, dy)
	if hs.m.current != 1 || hs.m.menu != nil || hs.m.dialog != nil {
		t.Fatal("el clic en un encabezado no debe abrir nada")
	}
	hs.rightClick(3, dy)
	if hs.m.menu != nil {
		t.Fatal("el clic derecho en un encabezado no debe abrir menú")
	}
	hs.click(3, dy+1)
	if hs.m.current != 4 {
		t.Fatalf("el clic bajo el encabezado DMS debía abrir a ana: %d", hs.m.current)
	}
	hs.click(3, dy+4) // second line of the second DM
	if hs.m.current != 5 {
		t.Fatalf("el clic en la segunda fila tras el encabezado debía abrir a luis: %d", hs.m.current)
	}
	hs.click(3, gy+2)
	if hs.m.current != 1 {
		t.Fatal("el clic bajo GRUPOS debía abrir general")
	}

	// Keyboard: ↓ goes from the last group straight to the first DM and
	// back; headers are never selected.
	hs.key("tab", "down", "down")
	if hs.m.sideSel != 3 {
		t.Fatalf("selección: %d", hs.m.sideSel)
	}
	hs.key("down")
	if hs.m.sideSel != 4 {
		t.Fatalf("↓ desde el último grupo debía ir al primer directo: %d", hs.m.sideSel)
	}
	hs.key("up")
	if hs.m.sideSel != 3 {
		t.Fatalf("↑ desde el primer directo debía volver al último grupo: %d", hs.m.sideSel)
	}
	hs.key("down", "down", "down")
	if hs.m.sideSel != sideNew {
		t.Fatalf("tras el último chat va [+ nuevo]: %d", hs.m.sideSel)
	}
	hs.key("esc")

	// A section without chats has no header.
	only := readyData(false)
	only.Convs = only.Convs[:3]
	hs.ev(proto.EvReady, "", only)
	if !hasRow("GRUPOS") || hasRow("DMS") {
		t.Fatalf("sin directos no debe verse DMS\n%s", hs.screen())
	}
	only = readyData(false)
	only.Convs = only.Convs[3:]
	hs.ev(proto.EvReady, "", only)
	if hasRow("GRUPOS") || !hasRow("DMS") || hs.region(rgSideConv, 4, 0).y != 2 {
		t.Fatalf("sin grupos no debe verse GRUPOS\n%s", hs.screen())
	}
	// A new group brings its header back, above the DMs.
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 3, Kind: proto.KindGroup, Name: "equipo", Members: 3, Joined: true})
	if rowOf("GRUPOS") != 1 || rowOf("DMS") != 4 {
		t.Fatalf("el encabezado GRUPOS debía volver\n%s", hs.screen())
	}

	// A long list with both sections.
	rd := readyData(false)
	for i := int64(0); i < 12; i++ {
		rd.Convs = append(rd.Convs, proto.Conversation{ID: 100 + i, Kind: proto.KindGroup, Name: fmt.Sprintf("grupo-%02d", i), Members: 2, Joined: true})
		rd.Users = append(rd.Users, proto.User{ID: 300 + i, Name: fmt.Sprintf("persona-%02d", i)})
		rd.Convs = append(rd.Convs, proto.Conversation{ID: 200 + i, Kind: proto.KindDM, Peer: 300 + i, Members: 2, Joined: true})
	}
	hs.ev(proto.EvReady, "", rd)
	total := len(rd.Convs)
	g := hs.m.geom()
	listH := sideListH(g)
	// check asserts no chat is cut in half or drawn over the footer, and
	// that the hint accounts for every chat that is not visible.
	check := func(what string) (visible int) {
		t.Helper()
		checkFrame(t, hs.m, what)
		lines := strings.Split(hs.screen(), "\n")
		for _, r := range hs.m.regions {
			if r.kind != rgSideConv {
				continue
			}
			visible++
			if r.h != 2 || r.y < g.bodyY || r.y+2 > g.bodyY+listH {
				t.Fatalf("%s: chat cortado o fuera de la lista: %+v", what, r)
			}
			name := hs.m.convName(hs.m.convs[r.id])
			if !strings.Contains(lines[r.y], name) || strings.Contains(lines[r.y+1], "GRUPOS") || strings.Contains(lines[r.y+1], "DMS") {
				t.Fatalf("%s: las filas de %s no coinciden con su región\n%s", what, name, hs.screen())
			}
		}
		hidden := 0
		for _, f := range strings.Fields(ansi.Truncate(lines[g.bodyY+g.bodyH-2], g.sideW, "")) {
			var n int
			if _, err := fmt.Sscanf(f, "%d", &n); err == nil {
				hidden += n
			}
		}
		if visible+hidden != total {
			t.Fatalf("%s: %d visibles + %d ocultos según el aviso, de %d chats\n%s", what, visible, hidden, total, hs.screen())
		}
		return visible
	}
	check("lista larga arriba")
	sawDMS := false
	prev := -1
	for i := 0; i < 80 && hs.m.sideScroll != prev; i++ {
		prev = hs.m.sideScroll
		hs.wheel(3, 6, false)
		check(fmt.Sprintf("rueda abajo %d", i))
		sawDMS = sawDMS || hasRow("DMS")
	}
	if !sawDMS {
		t.Fatal("al desplazar debía pasar el encabezado DMS")
	}
	// At the bottom the last DM is visible and nothing is below.
	last := hs.m.convOrder()[total-1]
	if _, ok := hs.m.find(rgSideConv, last, 0); !ok || strings.Contains(hs.screen(), "↓") {
		t.Fatalf("al final debe verse el último chat\n%s", hs.screen())
	}
	for i := 0; i < 80; i++ {
		hs.wheel(3, 6, true)
	}
	if hs.m.sideScroll != 0 || rowOf("GRUPOS") != 1 {
		t.Fatalf("la lista debía volver arriba: %d", hs.m.sideScroll)
	}

	// Keyboard through the whole list: the selection is always fully
	// visible, and entering DMS shows its header.
	hs.key("tab")
	hs.run(hs.send(tea.KeyPressMsg{Code: tea.KeyHome}))
	order := hs.m.convOrder()
	for i := 1; i < total; i++ {
		hs.key("down")
		if hs.m.sideSel != order[i] {
			t.Fatalf("↓ %d: elegido %d, se esperaba %d", i, hs.m.sideSel, order[i])
		}
		check(fmt.Sprintf("↓ %d", i))
		if _, ok := hs.m.find(rgSideConv, hs.m.sideSel, 0); !ok {
			t.Fatalf("↓ %d: el chat elegido no está visible\n%s", i, hs.screen())
		}
		if c := hs.m.convs[order[i]]; !isGroup(c) && isGroup(hs.m.convs[order[i-1]]) {
			if rowOf("DMS") != hs.region(rgSideConv, c.ID, 0).y-1 {
				t.Fatalf("al entrar a los directos debe verse su encabezado\n%s", hs.screen())
			}
		}
	}
	for i := total - 2; i >= 0; i-- {
		hs.key("up")
		check(fmt.Sprintf("↑ %d", i))
		if _, ok := hs.m.find(rgSideConv, order[i], 0); !ok || hs.m.sideSel != order[i] {
			t.Fatalf("↑ %d: el chat elegido no está visible\n%s", i, hs.screen())
		}
	}
	if rowOf("GRUPOS") != 1 {
		t.Fatal("al volver al primer chat debe verse GRUPOS")
	}
	// Small heights too.
	for _, h := range []int{8, 9, 10, 11, 13} {
		hs.send(tea.WindowSizeMsg{Width: 70, Height: h})
		g, listH = hs.m.geom(), sideListH(hs.m.geom())
		hs.run(hs.send(tea.KeyPressMsg{Code: tea.KeyHome}))
		for i := 0; i < h; i++ { // start somewhere different in each size
			hs.key("down")
		}
		for i := 0; i < 6; i++ {
			hs.key("down")
			check(fmt.Sprintf("alto %d ↓ %d", h, i))
			if _, ok := hs.m.find(rgSideConv, hs.m.sideSel, 0); !ok {
				t.Fatalf("alto %d: el chat elegido no está visible\n%s", h, hs.screen())
			}
			hs.wheel(3, 2, i%2 == 0)
			check(fmt.Sprintf("alto %d rueda %d", h, i))
		}
	}
}

package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/proto"
)

// ---- Helpers ----

func (hs *harness) dlg(kind dlgKind) *dialog {
	hs.t.Helper()
	if hs.m.dialog == nil || hs.m.dialog.kind != kind {
		hs.t.Fatalf("se esperaba el diálogo %d\n%s", kind, hs.screen())
	}
	return hs.m.dialog
}

// item returns the index of the dialog row for id.
func (hs *harness) item(id int64) int {
	hs.t.Helper()
	for i, it := range hs.m.dialog.items {
		if it.id == id {
			return i
		}
	}
	hs.t.Fatalf("el diálogo no lista %d: %+v", id, hs.m.dialog.items)
	return 0
}

func (hs *harness) rightClickItem(id int64) {
	hs.t.Helper()
	r := hs.region(rgDlgItem, 0, hs.item(id))
	hs.rightClick(r.x+3, r.y)
}

func (hs *harness) want(parts ...string) string {
	hs.t.Helper()
	scr := hs.screen()
	for _, p := range parts {
		if !strings.Contains(scr, p) {
			hs.t.Fatalf("falta %q en la pantalla\n%s", p, scr)
		}
	}
	return scr
}

func (hs *harness) wantNot(parts ...string) {
	hs.t.Helper()
	scr := hs.screen()
	for _, p := range parts {
		if strings.Contains(scr, p) {
			hs.t.Fatalf("no debía verse %q\n%s", p, scr)
		}
	}
}

func sessionList() []proto.Session {
	return []proto.Session{
		{ID: 9, Created: at(9, 0), LastSeen: testNow.Add(-5 * time.Minute).UnixMilli(), Addr: "192.168.1.20", Current: true},
		{ID: 8, Created: at(9, 0) - 10*86400000, LastSeen: testNow.Add(-72 * time.Hour).UnixMilli(), Addr: "10.0.0.7"},
		{ID: 7, Created: at(9, 0) - 400*86400000, LastSeen: testNow.Add(-3 * time.Hour).UnixMilli()},
	}
}

// groupAdmin makes eddy the administrator of equipo (3).
func (hs *harness) groupAdmin() {
	hs.t.Helper()
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 3, Kind: proto.KindGroup, Name: "equipo", Members: 3, Joined: true, Admin: true})
}

func equipoMembers(admins ...int64) proto.MembersData {
	return proto.MembersData{Conv: 3, Admins: admins,
		Users: []proto.User{{ID: 1, Name: "eddy"}, {ID: 2, Name: "ana"}, {ID: 3, Name: "luis"}}}
}

// ---- Session menu ----

func TestSessionMenuEntries(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.key("ctrl+s")
	got := strings.Join(hs.menuLabels(), "|")
	if got != "Cambiar contraseña|Sesiones abiertas|Buscar mensajes…|Desactivar notificaciones de escritorio|Atajos de teclado|Cerrar sesión|Salir de termchat" {
		t.Fatalf("menú de sesión de un usuario normal: %s", got)
	}
	t.Log("\n" + hs.screen())
	hs.key("esc")

	hs = newMain(t, 80, 24, true)
	hs.clickRegion(rgTopUser, 0, 0)
	got = strings.Join(hs.menuLabels(), "|")
	if got != "Cambiar contraseña|Sesiones abiertas|Usuarios|Crear invitación|Buscar mensajes…|Desactivar notificaciones de escritorio|Atajos de teclado|Cerrar sesión|Salir de termchat" {
		t.Fatalf("menú de sesión de un admin: %s", got)
	}
	checkFrame(t, hs.m, "menú de sesión")

	// Becoming an administrator shows up at once, and so does losing it.
	hs = newMain(t, 80, 24, false)
	hs.ev(proto.EvUser, "", proto.User{ID: 1, Name: "eddy", Admin: true})
	hs.want("eddy (admin)", "Ahora eres administrador del servidor.")
	hs.key("ctrl+s")
	if !contains(hs.menuLabels(), "Usuarios") {
		t.Fatalf("un admin recién nombrado debe ver Usuarios: %v", hs.menuLabels())
	}
	hs.key("esc")
	hs.ev(proto.EvUser, "", proto.User{ID: 1, Name: "eddy"})
	hs.key("ctrl+s")
	if contains(hs.menuLabels(), "Usuarios") || strings.Contains(hs.screen(), "eddy (admin)") {
		t.Fatalf("sin permiso no debe verse Usuarios: %v", hs.menuLabels())
	}
}

func TestHelpShowsVersionAndNewShortcuts(t *testing.T) {
	hs := newMain(t, 100, 30, false)
	hs.m.opts.Version = "v1.4.0"
	hs.key("f1")
	scr := hs.want("termchat v1.4.0", "Menú de sesión: contraseña, sesiones, usuarios", "Buscar mensajes", "Mensaje elegido: responder",
		"Editar tu último mensaje", "Salto de línea al escribir", "Silenciar el chat")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "ayuda")
	hs.key("esc")
	// From the menu too; without a version it says "dev".
	hs.m.opts.Version = ""
	hs.key("ctrl+s")
	hs.clickMenu("Atajos de teclado")
	hs.want("termchat dev")
}

// ---- Change password ----

func TestChangePasswordDialog(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	// By keyboard: ctrl+s, first entry.
	hs.key("ctrl+s", "enter")
	d := hs.dlg(dlgPassword)
	scr := hs.want("Cambiar contraseña", "Actual", "Nueva", "Repetir", "[ cambiar ]", "[ cancelar ]")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "cambiar contraseña")
	if d.focus != dfInput || d.field != pfOld {
		t.Fatalf("el foco debía empezar en la contraseña actual: focus=%d field=%d", d.focus, d.field)
	}

	// Validation, in order, each with its inline error and nothing sent.
	hs.key("enter", "enter", "enter") // walks the fields, then submits
	hs.want("Escribe tu contraseña actual.")
	if d.field != pfOld {
		t.Fatalf("el error debía devolver el foco al campo actual: %d", d.field)
	}
	hs.typeText("vieja-clave")
	if d.err != "" {
		t.Fatal("escribir debía limpiar el error")
	}
	hs.wantNot("vieja-clave")
	hs.key("tab")
	hs.typeText("corta")
	hs.key("tab")
	hs.typeText("corta")
	hs.key("enter")
	hs.want("La contraseña nueva debe tener al menos 8 caracteres.")
	for range "corta" {
		hs.key("backspace")
	}
	hs.typeText("vieja-clave")
	hs.clickButton("cambiar")
	hs.want("La contraseña nueva debe ser distinta de la actual.")
	for range "vieja-clave" {
		hs.key("backspace")
	}
	hs.typeText("nueva-clave-1")
	hs.key("enter", "enter") // Nueva -> Repetir -> submit
	hs.want("Las dos contraseñas nuevas no coinciden.")
	if d.field != pfRepeat || hs.fb.has("password") {
		t.Fatalf("no debía enviarse nada todavía: field=%d %v", d.field, hs.fb.calls)
	}
	checkFrame(t, hs.m, "cambiar contraseña con error")

	// Mouse: clicking a field focuses it.
	hs.clickRegion(rgDlgInput, 0, pfNew)
	if d.focus != dfInput || d.field != pfNew {
		t.Fatalf("el clic debía enfocar 'Nueva': %d", d.field)
	}
	hs.clickRegion(rgDlgInput, 0, pfRepeat)
	for range "corta" {
		hs.key("backspace")
	}
	hs.typeText("nueva-clave-1")

	// Server refusals stay in the dialog: rate limit (no message of its
	// own), forbidden and disabled.
	hs.fb.passErr = []error{
		&client.APIError{Status: 429, Code: proto.ErrRateLimit},
		&client.APIError{Status: 403, Code: proto.ErrForbidden, Message: "la contraseña actual no es correcta"},
		&client.APIError{Status: 403, Code: proto.ErrDisabled},
	}
	hs.key("enter")
	hs.want("Demasiados intentos. Espera un momento")
	if hs.m.dialog != d || d.busy != "" {
		t.Fatal("un rechazo deja el diálogo abierto y editable")
	}
	hs.clickButton("cambiar")
	hs.want("la contraseña actual no es correcta")
	hs.clickButton("cambiar")
	hs.want("Esta cuenta está desactivada.")

	// Success.
	hs.clickButton("cambiar")
	if hs.m.dialog != nil {
		t.Fatalf("tras cambiarla el diálogo se cierra\n%s", hs.screen())
	}
	hs.want("Contraseña cambiada.")
	if n := len(hs.fb.passwords); n != 4 || hs.fb.passwords[n-1] != "vieja-clave -> nueva-clave-1" {
		t.Fatalf("lo enviado: %v", hs.fb.passwords)
	}
	if hs.m.screen != screenMain || hs.fb.loggedOut != 0 {
		t.Fatal("cambiar la contraseña no cierra esta sesión")
	}

	// By mouse; Esc and a click outside dismiss the normal dialog.
	hs.clickRegion(rgTopUser, 0, 0)
	hs.clickMenu("Cambiar contraseña")
	hs.dlg(dlgPassword)
	hs.key("esc")
	if hs.m.dialog != nil {
		t.Fatal("esc debía cerrar")
	}
	hs.key("ctrl+s", "enter")
	hs.click(0, 0)
	if hs.m.dialog != nil {
		t.Fatal("el clic fuera debía cerrar")
	}
	// Tab walks fields and buttons in order; shift+tab goes back.
	hs.key("ctrl+s", "enter")
	d = hs.dlg(dlgPassword)
	hs.key("tab", "tab", "tab")
	if d.focus != dfButtons {
		t.Fatalf("tras tres tab el foco va a los botones: %d", d.focus)
	}
	hs.key("shift+tab")
	if d.focus != dfInput || d.field != pfRepeat {
		t.Fatalf("shift+tab vuelve al último campo: focus=%d field=%d", d.focus, d.field)
	}
	hs.key("up", "up", "down")
	if d.field != pfNew {
		t.Fatalf("las flechas recorren los campos: %d", d.field)
	}
}

func TestForcedPasswordChange(t *testing.T) {
	fb := &fakeBackend{server: "chat.local:8443", mustChange: true}
	hs := &harness{t: t, fb: fb, now: testNow}
	hs.m = New(Options{Server: "chat.local:8443", Now: func() time.Time { return hs.now },
		Connect: func(string) Backend { return fb }})
	hs.m.Init()
	hs.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	hs.typeText("eddy")
	hs.key("tab")
	hs.typeText("temporal-9")
	hs.key("enter")

	d := hs.dlg(dlgPassword)
	scr := hs.want("Elige una contraseña nueva", "Un administrador restableció tu contraseña", "[ cambiar ]", "[ cerrar sesión ]", "[ salir ]")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "cambio obligatorio")
	if hs.m.screen != screenLogin || fb.started != 0 {
		t.Fatalf("antes de cambiarla no se entra ni se conecta: screen=%d started=%d", hs.m.screen, fb.started)
	}
	if strings.Contains(scr, "temporal-9") || strings.Contains(scr, "Escribe un mensaje") {
		t.Fatalf("ni la contraseña ni la pantalla principal deben verse\n%s", scr)
	}
	// It cannot be dismissed: not with Esc, not clicking outside, not with
	// the shortcuts of the main screen.
	hs.key("esc")
	hs.click(0, 0)
	hs.rightClick(0, 0)
	hs.key("ctrl+s", "ctrl+n", "f1")
	if hs.m.dialog != d || hs.m.menu != nil {
		t.Fatalf("el cambio obligatorio no se puede cerrar\n%s", hs.screen())
	}
	// The password typed at the login is already in "Actual": the focus is
	// on the new one.
	if d.field != pfNew || d.fields[pfOld].input.Value() != "temporal-9" {
		t.Fatalf("la temporal debía venir puesta: field=%d", d.field)
	}
	hs.typeText("mi-clave-nueva")
	hs.key("enter")
	hs.typeText("mi-clave-nuevx")
	hs.key("enter")
	hs.want("Las dos contraseñas nuevas no coinciden.")
	hs.key("backspace")
	hs.typeText("a")
	fb.passErr = []error{errors.New("no se pudo conectar con chat.local:8443")}
	hs.key("enter")
	hs.want("no se pudo conectar con chat.local:8443")
	if hs.m.screen != screenLogin || hs.m.dialog != d {
		t.Fatal("un fallo deja el cambio obligatorio en pantalla")
	}
	hs.key("enter")
	if hs.m.dialog != nil || hs.m.screen != screenMain || fb.started != 1 {
		t.Fatalf("tras cambiarla se entra: screen=%d started=%d\n%s", hs.m.screen, fb.started, hs.screen())
	}
	if fb.passwords[len(fb.passwords)-1] != "temporal-9 -> mi-clave-nueva" {
		t.Fatalf("lo enviado: %v", fb.passwords)
	}
	hs.ev(proto.EvReady, "", readyData(false))
	hs.want("eddy", "general · 12 miembros")

	// The way out without changing it: quit, or close the session.
	fb.mustChange = true
	hs.key("ctrl+s")
	hs.clickMenu("Cerrar sesión")
	hs.typeText("temporal-9")
	hs.key("enter")
	hs.dlg(dlgPassword)
	hs.clickButton("cerrar sesión")
	if hs.m.screen != screenLogin || hs.m.dialog != nil || fb.loggedOut != 2 {
		t.Fatalf("cerrar sesión desde el cambio obligatorio: loggedOut=%d", fb.loggedOut)
	}
	hs.typeText("temporal-9")
	hs.key("enter")
	hs.dlg(dlgPassword)
	r := hs.region(rgDlgButton, 0, 2) // not through run: tea.Quit would loop
	hs.send(tea.MouseClickMsg{X: r.x + 1, Y: r.y, Button: tea.MouseLeft})
	if !hs.m.quit {
		t.Fatal("salir debía terminar la aplicación")
	}
}

func TestForcedPasswordChangeOnResume(t *testing.T) {
	fb := &fakeBackend{server: "localhost:8443"}
	hs := &harness{t: t, fb: fb, now: testNow}
	hs.m = New(Options{Resume: fb, ResumeUser: "eddy", ResumeMustChange: true,
		Connect: func(string) Backend { return fb }, Now: func() time.Time { return hs.now }})
	hs.m.Init()
	hs.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	d := hs.dlg(dlgPassword)
	if !d.locked || fb.started != 0 || hs.m.screen != screenLogin {
		t.Fatalf("una sesión guardada con cambio pendiente no entra: started=%d", fb.started)
	}
	hs.key("esc")
	if hs.m.dialog != d {
		t.Fatal("no se puede cerrar")
	}
	// Here the temporary password is not known: it has to be typed.
	hs.key("enter", "enter", "enter")
	hs.want("Escribe tu contraseña actual.")
	hs.typeText("temporal-9")
	hs.key("tab")
	hs.typeText("otra-clave-22")
	hs.key("tab")
	hs.typeText("otra-clave-22")
	hs.key("enter")
	if hs.m.screen != screenMain || fb.started != 1 || !fb.has("password") {
		t.Fatalf("tras cambiarla se entra: %v", fb.calls)
	}
	for _, size := range [][2]int{{20, 8}, {40, 12}, {33, 14}, {200, 60}} {
		hs2 := &harness{t: t, fb: fb, now: testNow}
		hs2.m = New(Options{Resume: fb, ResumeUser: "eddy", ResumeMustChange: true,
			Connect: func(string) Backend { return fb }, Now: func() time.Time { return hs.now }})
		hs2.m.Init()
		hs2.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		checkFrame(t, hs2.m, "cambio obligatorio")
		// Every field and the submit button stay reachable at any size.
		for i := 0; i < 3; i++ {
			hs2.region(rgDlgInput, 0, i)
		}
		hs2.region(rgDlgButton, 0, 0)
	}
}

// ---- Sessions ----

func TestSessionsDialog(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.clickRegion(rgTopUser, 0, 0)
	hs.clickMenu("Sesiones abiertas")
	d := hs.dlg(dlgSessions)
	if !hs.fb.has("sessions") {
		t.Fatalf("no se pidieron las sesiones: %v", hs.fb.calls)
	}
	hs.want("cargando sesiones…")
	hs.ev(proto.EvSessions, hs.fb.lastRef(), proto.SessionsData{Sessions: sessionList()})
	scr := hs.want("Sesiones · 3", "● 192.168.1.20 · actual", "desde 09:00 · uso hace 5 min",
		"○ 10.0.0.7", "desde 13/12 · uso hace 3 días", "○ dirección desconocida", "desde 18/11/25 · uso hace 3 h",
		"[ cerrar todas las demás ]", "[ cerrar ]")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "sesiones")

	// Enter on another session: confirmation; cancelling returns to the list.
	hs.key("up", "up", "up") // from the buttons into the list, to the top
	hs.key("down", "enter")
	c := hs.dlg(dlgConfirm)
	hs.want("¿Cerrar la sesión de 10.0.0.7 (desde 13/12 · uso hace 3", "[ cerrar sesión ]")
	checkFrame(t, hs.m, "confirmar cierre de sesión")
	if c.btn != 1 {
		t.Fatal("cancelar es la opción por defecto")
	}
	hs.key("enter")
	if hs.m.dialog != d || hs.fb.has("revoke 8") {
		t.Fatalf("cancelar vuelve a la lista sin cerrar nada: %v", hs.fb.calls)
	}
	// Esc on the confirmation also returns to the list.
	hs.key("enter", "esc")
	if hs.m.dialog != d {
		t.Fatal("esc en la confirmación vuelve a la lista")
	}
	// Accept, by mouse.
	hs.clickRegion(rgDlgItem, 0, 1)
	hs.clickButton("cerrar sesión")
	if hs.m.dialog != d || !hs.fb.has("revoke 8") || d.busy == "" {
		t.Fatalf("debía pedirse el cierre: %v", hs.fb.calls)
	}
	// A refusal is shown in the dialog.
	hs.ev(proto.EvError, hs.fb.lastRef(), proto.ErrorData{Code: proto.ErrForbidden})
	hs.want("No tienes permiso para hacer eso.")
	if d.busy != "" {
		t.Fatal("el error debía quitar el 'cerrando…'")
	}
	// Again, through the right-click menu; this time it works.
	hs.rightClickItem(8)
	if labels := hs.menuLabels(); len(labels) != 1 || labels[0] != "Cerrar esta sesión" {
		t.Fatalf("menú de una sesión: %v", labels)
	}
	hs.clickMenu("Cerrar esta sesión")
	hs.clickButton("cerrar sesión")
	left := []proto.Session{sessionList()[0], sessionList()[2]}
	hs.ev(proto.EvSessions, hs.fb.lastRef(), proto.SessionsData{Sessions: left})
	hs.want("Sesiones · 2", "Sesión cerrada.")
	hs.wantNot("10.0.0.7")

	// Close all the others.
	hs.clickButton("cerrar todas las demás")
	hs.dlg(dlgConfirm)
	hs.want("¿Cerrar la otra sesión?")
	hs.key("left", "enter")
	if hs.m.dialog != d || !hs.fb.has("revoke 0") {
		t.Fatalf("debía pedirse cerrar las demás: %v", hs.fb.calls)
	}
	hs.ev(proto.EvSessions, hs.fb.lastRef(), proto.SessionsData{Sessions: left[:1]})
	hs.want("Sesiones · 1", "Las demás sesiones se cerraron.")
	n := len(hs.fb.calls)
	hs.clickButton("cerrar todas las demás")
	hs.want("No hay otras sesiones abiertas.")
	if hs.m.dialog != d || len(hs.fb.calls) != n {
		t.Fatal("sin otras sesiones no hay nada que confirmar ni enviar")
	}

	// The current one: closing it is a logout.
	hs.rightClickItem(9)
	hs.clickMenu("Cerrar esta sesión (salir)")
	hs.want("Esta es la sesión que estás usando")
	hs.clickButton("cerrar sesión")
	if hs.m.screen != screenLogin || hs.fb.loggedOut != 1 {
		t.Fatal("cerrar la sesión actual vuelve a la entrada")
	}

	// Offline: the reason is shown instead of the list.
	hs = newMain(t, 80, 24, false)
	hs.fb.offline = true
	hs.key("ctrl+s", "down", "enter")
	hs.dlg(dlgSessions)
	hs.want("sin conexión con el servidor")
}

// A session closed from somewhere else (or expired, or the account disabled)
// arrives as client.EvAuthFailed.
func TestRevokedSessionReturnsToLogin(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.key("ctrl+s", "down", "enter")
	hs.dlg(dlgSessions)
	hs.ev(client.EvAuthFailed, "", nil)
	scr := hs.want("La sesión ya no es válida", "se cerró desde", "la cuenta fue desactivada", "[ entrar ]", "[ entrar ]")
	t.Log("\n" + scr)
	if hs.m.screen != screenLogin || hs.m.dialog != nil || hs.fb.loggedOut != 1 || len(hs.m.convs) != 0 {
		t.Fatalf("debía volver a la entrada y olvidar la sesión: loggedOut=%d", hs.fb.loggedOut)
	}
	checkFrame(t, hs.m, "sesión revocada")
}

func TestLoginErrorsByCode(t *testing.T) {
	fb := &fakeBackend{server: "localhost:8443"}
	hs := &harness{t: t, fb: fb, now: testNow}
	hs.m = New(Options{Now: func() time.Time { return hs.now }, Connect: func(string) Backend { return fb }})
	hs.m.Init()
	hs.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	fb.loginErr = []error{
		&client.APIError{Status: 429, Code: proto.ErrRateLimit},
		&client.APIError{Status: 403, Code: proto.ErrDisabled},
		&client.APIError{Status: 403, Code: proto.ErrDisabled, Message: "la cuenta está desactivada"},
	}
	hs.typeText("eddy")
	hs.key("tab")
	hs.typeText("secreto123")
	hs.key("enter")
	hs.want("Demasiados intentos. Espera un momento y vuelve a")
	hs.key("enter")
	hs.want("Esta cuenta está desactivada. Habla con un")
	hs.key("enter")
	hs.want("la cuenta está desactivada")
	if hs.m.screen != screenLogin || fb.started != 0 {
		t.Fatal("con error no se entra")
	}
}

// ---- Users ----

func TestUsersDialogIsAdminOnly(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.key("ctrl+s")
	if contains(hs.menuLabels(), "Usuarios") {
		t.Fatal("solo un admin ve Usuarios")
	}
	hs.key("esc")
	hs.m.showUsers()
	if hs.m.dialog != nil {
		t.Fatal("sin ser admin el panel no se abre")
	}
}

func TestUsersDialog(t *testing.T) {
	hs := newMain(t, 80, 24, true)
	hs.ev(proto.EvUser, "", proto.User{ID: 4, Name: "marta", Admin: true})
	hs.ev(proto.EvUser, "", proto.User{ID: 5, Name: "pepe", Disabled: true})
	hs.key("ctrl+s")
	hs.clickMenu("Usuarios")
	d := hs.dlg(dlgUsers)
	scr := hs.want("Usuarios", "Cuentas · 5 · 2 admin · 1 desactivadas", "● eddy", "tú · admin", "● ana", "○ luis",
		"○ marta", "○ pepe (desactivada)", "[ crear invitación ]", "[ cerrar ]")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "usuarios")
	if !d.items[hs.item(5)].dim || d.items[hs.item(2)].dim {
		t.Fatal("solo las cuentas desactivadas van atenuadas")
	}
	if it := d.items[hs.item(4)]; it.hint != "admin" {
		t.Fatalf("insignia de marta: %q", it.hint)
	}

	// On oneself: nothing the server forbids.
	hs.rightClickItem(1)
	if labels := hs.menuLabels(); len(labels) != 1 || labels[0] != "Cambiar mi contraseña" {
		t.Fatalf("menú sobre uno mismo: %v", labels)
	}
	hs.clickMenu("Cambiar mi contraseña")
	hs.dlg(dlgPassword)
	hs.key("esc")
	if hs.m.dialog != d {
		t.Fatal("al cerrar se vuelve al panel de usuarios")
	}

	// A normal account, by keyboard: Enter opens its menu.
	d.setFocus(dfList)
	d.sel = hs.item(2)
	hs.key("enter")
	got := strings.Join(hs.menuLabels(), "|")
	if got != "Mensaje directo|Hacer administrador|Desactivar cuenta|Restablecer contraseña…" {
		t.Fatalf("menú de ana: %s", got)
	}
	t.Log("\n" + hs.screen())
	checkFrame(t, hs.m, "menú de cuenta")

	// Make admin: confirm, then the panel stays and reports.
	hs.key("down", "enter")
	hs.dlg(dlgConfirm)
	hs.want("¿Hacer a ana administrador del servidor?")
	hs.key("enter") // default: cancel
	if hs.m.dialog != d || hs.fb.has("set_admin 2 true") {
		t.Fatal("cancelar no cambia nada")
	}
	hs.rightClickItem(2)
	hs.clickMenu("Hacer administrador")
	hs.clickButton("hacer admin")
	if hs.m.dialog != d || !hs.fb.has("set_admin 2 true") || d.busy == "" {
		t.Fatalf("debía enviarse: %v", hs.fb.calls)
	}
	hs.ev(proto.EvOK, hs.fb.lastRef(), nil)
	hs.ev(proto.EvUser, "", proto.User{ID: 2, Name: "ana", Admin: true})
	hs.want("ana ahora es administrador.", "Cuentas · 5 · 3 admin")
	if hs.m.dialog != d || d.busy != "" || d.items[hs.item(2)].hint != "admin" || d.items[hs.item(2)].dot != 1 {
		t.Fatalf("el panel debía seguir abierto con la insignia nueva: %+v", d.items[hs.item(2)])
	}
	hs.rightClickItem(2)
	if !contains(hs.menuLabels(), "Quitar administrador") || contains(hs.menuLabels(), "Hacer administrador") {
		t.Fatalf("ahora se ofrece quitar: %v", hs.menuLabels())
	}
	hs.clickMenu("Quitar administrador")
	hs.clickButton("quitar")
	if !hs.fb.has("set_admin 2 false") {
		t.Fatalf("debía enviarse: %v", hs.fb.calls)
	}
	// The server refuses: inline, in the panel.
	hs.ev(proto.EvError, hs.fb.lastRef(), proto.ErrorData{Code: proto.ErrForbidden, Message: "debe quedar al menos un administrador"})
	hs.want("debe quedar al menos un administrador")
	if hs.m.dialog != d || d.busy != "" {
		t.Fatal("el error se queda en el panel")
	}

	// Disable / enable.
	hs.rightClickItem(3)
	hs.clickMenu("Desactivar cuenta")
	hs.want("¿Desactivar la cuenta de luis?")
	hs.clickButton("desactivar")
	if !hs.fb.has("set_disabled 3 true") {
		t.Fatalf("debía enviarse: %v", hs.fb.calls)
	}
	hs.ev(proto.EvOK, hs.fb.lastRef(), nil)
	hs.ev(proto.EvUser, "", proto.User{ID: 3, Name: "luis", Disabled: true})
	hs.want("La cuenta de luis quedó desactivada.", "luis (desactivada)", "2 desactivadas")
	hs.rightClickItem(3)
	if !contains(hs.menuLabels(), "Activar cuenta") || contains(hs.menuLabels(), "Desactivar cuenta") {
		t.Fatalf("una cuenta desactivada ofrece activarla: %v", hs.menuLabels())
	}
	hs.clickMenu("Activar cuenta")
	if !hs.fb.has("set_disabled 3 false") {
		t.Fatalf("activar no pide confirmación: %v", hs.fb.calls)
	}
	hs.ev(proto.EvOK, hs.fb.lastRef(), nil)
	hs.ev(proto.EvUser, "", proto.User{ID: 3, Name: "luis"})
	hs.want("La cuenta de luis está activa otra vez.")
	hs.wantNot("luis (desactivada)")
	// The DM with a disabled account says so in the list and the header.
	hs.ev(proto.EvUser, "", proto.User{ID: 3, Name: "luis", Disabled: true})
	hs.key("esc")
	hs.clickRegion(rgSideConv, 5, 0)
	hs.want("luis (desactivada)", "luis · cuenta desactivada")

	// Reset password: the temporary one is shown once.
	hs.key("ctrl+s")
	hs.clickMenu("Usuarios")
	d = hs.dlg(dlgUsers)
	hs.rightClickItem(2)
	hs.clickMenu("Restablecer contraseña…")
	hs.want("¿Restablecer la contraseña de ana?")
	hs.clickButton("restablecer")
	if !hs.fb.has("reset_password 2") || d.busy == "" {
		t.Fatalf("debía enviarse: %v", hs.fb.calls)
	}
	hs.ev(proto.EvTempPassword, hs.fb.lastRef(), proto.TempPasswordData{User: 2, Password: "Xk4-92Lm-pQ7z"})
	tp := hs.dlg(dlgTempPassword)
	scr = hs.want("Contraseña temporal de ana:", "Xk4-92Lm-pQ7z", "Solo se muestra esta vez", "[ copiar ]", "[ cerrar ]")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "contraseña temporal")
	hs.click(0, 0) // a stray click outside must not lose it
	if hs.m.dialog != tp {
		t.Fatal("un clic fuera no debe cerrar la contraseña temporal")
	}
	hs.clickButton("copiar")
	hs.want("Xk4-92Lm-pQ7z")
	if hs.m.dialog != tp {
		t.Fatal("copiar no la cierra")
	}
	hs.clickButton("cerrar")
	if hs.m.dialog != d || d.busy != "" {
		t.Fatal("al cerrar se vuelve al panel de usuarios, ya sin 'restableciendo…'")
	}
	hs.wantNot("Xk4-92Lm-pQ7z")

	// Invitation from the panel; closing the code returns to it.
	hs.clickButton("crear invitación")
	if !hs.fb.has("mkinvite") {
		t.Fatal("no se pidió la invitación")
	}
	hs.ev(proto.EvInviteCode, hs.fb.lastRef(), proto.InviteCodeData{Code: "K7Q2-ZZ91"})
	hs.want("K7Q2-ZZ91")
	hs.clickButton("cerrar")
	if hs.m.dialog != d {
		t.Fatal("al cerrar el código se vuelve al panel")
	}

	// Direct message.
	hs.rightClickItem(2)
	hs.clickMenu("Mensaje directo")
	if !hs.fb.has("dm 2") {
		t.Fatalf("no se pidió el directo: %v", hs.fb.calls)
	}
	hs.ev(proto.EvConv, hs.fb.lastRef(), proto.Conversation{ID: 4, Kind: proto.KindDM, Peer: 2, Members: 2, Joined: true})
	if hs.m.dialog != nil || hs.m.current != 4 {
		t.Fatal("el directo se abre y cierra el panel")
	}

	// Losing the permission while the panel is open closes it.
	hs.key("ctrl+s")
	hs.clickMenu("Usuarios")
	hs.ev(proto.EvUser, "", proto.User{ID: 1, Name: "eddy"})
	if hs.m.dialog != nil {
		t.Fatal("sin permiso el panel se cierra")
	}
}

// ---- Group administration ----

func TestGroupAdminBadgesAndHiddenActions(t *testing.T) {
	// Not an administrator of the group: badges are shown, actions are not.
	hs := newMain(t, 80, 24, false)
	hs.clickRegion(rgSideConv, 3, 0)
	hs.key("ctrl+g")
	d := hs.dlg(dlgMembers)
	hs.ev(proto.EvMembers, hs.fb.lastRef(), equipoMembers(2))
	scr := hs.want("Miembros · 3", "● ana", "admin", "tú", "[ invitar ]", "[ cerrar ]")
	t.Log("\n" + scr)
	if d.items[hs.item(2)].hint != "admin" || d.items[hs.item(1)].hint != "tú" || d.items[hs.item(3)].hint != "" {
		t.Fatalf("insignias: %+v", d.items)
	}
	hs.wantNot("[ renombrar ]", "Lo administras tú")
	hs.rightClickItem(2)
	if got := strings.Join(hs.menuLabels(), "|"); got != "Mensaje directo|Invitar a grupo…" {
		t.Fatalf("sin permiso solo lo de siempre: %s", got)
	}
	hs.key("esc")
	hs.rightClickItem(1)
	if hs.m.menu != nil {
		t.Fatal("sin permiso no hay menú sobre uno mismo")
	}
	hs.key("esc")
	hs.rightClick(hs.region(rgSideConv, 3, 0).x+2, hs.region(rgSideConv, 3, 0).y)
	if contains(hs.menuLabels(), "Renombrar grupo…") {
		t.Fatalf("sin permiso no se ofrece renombrar: %v", hs.menuLabels())
	}
	hs.key("esc")

	// Being made administrator while the panel is open: it updates itself.
	hs.key("ctrl+g")
	d = hs.dlg(dlgMembers)
	hs.ev(proto.EvMembers, hs.fb.lastRef(), equipoMembers(2))
	n := len(hs.fb.calls)
	hs.groupAdmin()
	hs.want("Ahora administras equipo", "[ renombrar ]", "Lo administras tú")
	if hs.fb.last("members") != "members 3" || len(hs.fb.calls) != n+1 {
		t.Fatalf("debían pedirse otra vez los miembros: %v", hs.fb.calls[n:])
	}
	hs.ev(proto.EvMembers, hs.fb.lastRef(), equipoMembers(1, 2))
	if d.items[hs.item(1)].hint != "tú · admin" {
		t.Fatalf("mi insignia: %q", d.items[hs.item(1)].hint)
	}
	checkFrame(t, hs.m, "miembros como admin")

	// The general group: a server admin manages it, but it cannot be renamed
	// and nobody can be removed from it.
	hs = newMain(t, 80, 24, true)
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 1, Kind: proto.KindChannel, Name: "general", Members: 12, Joined: true, Admin: true})
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 2, Kind: proto.KindChannel, Name: "dev", Members: 4, Joined: true, Admin: true})
	hs.key("ctrl+g")
	hs.ev(proto.EvMembers, hs.fb.lastRef(), proto.MembersData{Conv: 1, Admins: []int64{1}, Users: []proto.User{{ID: 1, Name: "eddy"}, {ID: 2, Name: "ana"}}})
	hs.wantNot("[ renombrar ]")
	hs.rightClickItem(2)
	if got := strings.Join(hs.menuLabels(), "|"); got != "Mensaje directo|Invitar a grupo…" {
		t.Fatalf("en general no se quita a nadie: %s", got)
	}
	hs.key("esc", "esc")
	// Another shared group (a protocol channel): rename and remove, but its
	// administrators are the server's, so no group-admin toggle.
	hs.clickRegion(rgSideConv, 2, 0)
	hs.key("ctrl+g")
	hs.ev(proto.EvMembers, hs.fb.lastRef(), proto.MembersData{Conv: 2, Admins: []int64{1}, Users: []proto.User{{ID: 1, Name: "eddy"}, {ID: 2, Name: "ana"}}})
	hs.want("[ renombrar ]")
	hs.rightClickItem(2)
	if got := strings.Join(hs.menuLabels(), "|"); got != "Mensaje directo|Invitar a grupo…|Quitar del grupo" {
		t.Fatalf("menú en un grupo compartido: %s", got)
	}
	// A DM has no admins and nothing to manage.
	hs.key("esc", "esc")
	hs.clickRegion(rgSideConv, 4, 0)
	hs.key("ctrl+g")
	hs.wantNot("admin ", "[ renombrar ]")
}

func TestGroupAdminActions(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.groupAdmin()
	hs.clickRegion(rgSideConv, 3, 0)
	hs.clickRegion(rgHeader, 0, 0)
	d := hs.dlg(dlgMembers)
	hs.ev(proto.EvMembers, hs.fb.lastRef(), equipoMembers(1))
	scr := hs.want("equipo", "Lo administras tú", "tú · admin", "[ invitar ]", "[ renombrar ]", "[ cerrar ]")
	t.Log("\n" + scr)

	// Member menu, by keyboard (Enter on the row).
	d.setFocus(dfList)
	d.sel = hs.item(2)
	hs.key("enter")
	got := strings.Join(hs.menuLabels(), "|")
	if got != "Mensaje directo|Invitar a grupo…|Hacer administrador del grupo|Quitar del grupo" {
		t.Fatalf("menú de un miembro: %s", got)
	}
	t.Log("\n" + hs.screen())
	checkFrame(t, hs.m, "menú de miembro")

	// Make group admin: the reply is the new member list.
	hs.key("down", "down", "enter")
	if !hs.fb.has("set_group_admin 3 2 true") || d.busy == "" {
		t.Fatalf("debía enviarse: %v", hs.fb.calls)
	}
	hs.ev(proto.EvMembers, hs.fb.lastRef(), equipoMembers(1, 2))
	hs.want("ana ahora administra equipo")
	if d.busy != "" || d.items[hs.item(2)].hint != "admin" {
		t.Fatalf("ana debía quedar con la insignia: %+v", d.items[hs.item(2)])
	}
	hs.rightClickItem(2)
	got = strings.Join(hs.menuLabels(), "|")
	if got != "Mensaje directo|Invitar a grupo…|Quitar administrador del grupo|Quitar del grupo" {
		t.Fatalf("menú de una admin del grupo: %s", got)
	}
	hs.clickMenu("Quitar administrador del grupo")
	if !hs.fb.has("set_group_admin 3 2 false") {
		t.Fatalf("debía enviarse: %v", hs.fb.calls)
	}
	// Refused: inline.
	hs.ev(proto.EvError, hs.fb.lastRef(), proto.ErrorData{Code: proto.ErrForbidden, Message: "no eres administrador de este grupo"})
	hs.want("no eres administrador de este grupo")
	if hs.m.dialog != d || d.busy != "" {
		t.Fatal("el error se queda en el panel de miembros")
	}
	// On myself: only stepping down, with confirmation.
	hs.rightClickItem(1)
	if got = strings.Join(hs.menuLabels(), "|"); got != "Dejar de administrar el grupo" {
		t.Fatalf("menú sobre uno mismo: %s", got)
	}
	hs.clickMenu("Dejar de administrar el grupo")
	hs.dlg(dlgConfirm)
	hs.key("esc")
	if hs.m.dialog != d || hs.fb.has("set_group_admin 3 1 false") {
		t.Fatal("cancelar no cambia nada")
	}

	// Remove a member: confirmation, then the list is asked again.
	hs.rightClickItem(3)
	hs.clickMenu("Quitar del grupo")
	hs.dlg(dlgConfirm)
	scr = hs.want("¿Quitar a luis de equipo?", "[ quitar ]", "[ cancelar ]")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "confirmar quitar")
	hs.key("enter")
	if hs.fb.has("kick 3 3") || hs.m.dialog != d {
		t.Fatal("cancelar es la opción por defecto")
	}
	hs.rightClickItem(3)
	hs.clickMenu("Quitar del grupo")
	hs.clickButton("quitar")
	if !hs.fb.has("kick 3 3") || hs.m.dialog != d {
		t.Fatalf("debía enviarse: %v", hs.fb.calls)
	}
	n := len(hs.fb.calls)
	hs.ev(proto.EvOK, hs.fb.lastRef(), nil)
	hs.want("luis ya no está en equipo")
	if hs.m.dialog != d || len(hs.fb.calls) != n+1 || hs.fb.last("members") != "members 3" {
		t.Fatalf("tras quitar se piden otra vez los miembros: %v", hs.fb.calls[n:])
	}
	hs.ev(proto.EvMembers, hs.fb.lastRef(), proto.MembersData{Conv: 3, Admins: []int64{1, 2},
		Users: []proto.User{{ID: 1, Name: "eddy"}, {ID: 2, Name: "ana"}}})
	hs.want("Miembros · 2")
	if len(d.items) != 2 || d.note != "luis ya no está en equipo" {
		t.Fatalf("la lista debía quedar con dos miembros y la nota: %+v %q", d.items, d.note)
	}

	// Rename from the panel: validation, then the live update.
	hs.clickButton("renombrar")
	r := hs.dlg(dlgRename)
	scr = hs.want("Renombrar grupo", "Nombre nuevo para equipo", "equipo", "[ renombrar ]")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "renombrar")
	if r.input.Value() != "equipo" {
		t.Fatalf("el nombre actual viene puesto: %q", r.input.Value())
	}
	hs.key("enter")
	hs.want("Ese ya es el nombre del grupo.")
	hs.typeText(" X!")
	hs.key("enter")
	hs.want("Usa de 2 a 32 caracteres: a-z, 0-9, _ o -")
	for range "equipo X!" {
		hs.key("backspace")
	}
	hs.key("enter")
	hs.want("Usa de 2 a 32 caracteres")
	if hs.fb.has("rename 3 ") || hs.fb.last("rename") != "" {
		t.Fatalf("un nombre inválido no se envía: %v", hs.fb.calls)
	}
	hs.typeText("Equipo-2") // lowercased, like group creation
	hs.clickButton("renombrar")
	if !hs.fb.has("rename 3 equipo-2") || r.busy == "" {
		t.Fatalf("debía enviarse: %v", hs.fb.calls)
	}
	// Taken: inline.
	hs.ev(proto.EvError, hs.fb.lastRef(), proto.ErrorData{Code: proto.ErrConflict, Message: "ya existe un grupo con ese nombre"})
	hs.want("ya existe un grupo con ese nombre")
	if hs.m.dialog != r {
		t.Fatal("el error se queda en el diálogo de renombrar")
	}
	hs.typeText("b")
	hs.key("enter")
	hs.ev(proto.EvConv, hs.fb.lastRef(), proto.Conversation{ID: 3, Kind: proto.KindGroup, Name: "equipo-2b", Members: 2, Joined: true, Admin: true})
	if hs.m.dialog != d || d.title != "equipo-2b" {
		t.Fatalf("tras renombrar se vuelve a los miembros con el título nuevo: %+v", hs.m.dialog)
	}
	hs.want("El grupo ahora se llama equipo-2b")
	hs.key("esc")
	hs.want("◆ equipo-2b", "equipo-2b · 2 miembros")

	// From the chat-list menu and the header menu.
	r3 := hs.region(rgSideConv, 3, 0)
	hs.rightClick(r3.x+2, r3.y)
	if !contains(hs.menuLabels(), "Renombrar grupo…") {
		t.Fatalf("el menú del chat ofrece renombrar: %v", hs.menuLabels())
	}
	hs.clickMenu("Renombrar grupo…")
	hs.dlg(dlgRename)
	hs.key("esc")
	if hs.m.dialog != nil {
		t.Fatal("abierto desde el menú, esc cierra del todo")
	}
	hs.key("ctrl+x") // focus in the input: menu of the open chat
	if !contains(hs.menuLabels(), "Renombrar grupo…") {
		t.Fatalf("ctrl+x ofrece renombrar: %v", hs.menuLabels())
	}
	hs.key("esc")

	// From a message of someone else: remove them from the group.
	hs.history(3, false, proto.Message{ID: 30, Conv: 3, From: 2, FromName: "ana", Text: "hola", At: at(14, 0)},
		proto.Message{ID: 31, Conv: 3, From: 1, FromName: "eddy", Text: "qué tal", At: at(14, 1)})
	hs.key("shift+tab", "up")
	hs.key("ctrl+x")
	if !contains(hs.menuLabels(), "Quitar del grupo a ana") {
		t.Fatalf("el menú del mensaje ofrece quitar a su autor: %v", hs.menuLabels())
	}
	hs.clickMenu("Quitar del grupo a ana")
	hs.clickButton("quitar")
	if !hs.fb.has("kick 3 2") || hs.m.dialog != nil {
		t.Fatalf("debía enviarse: %v", hs.fb.calls)
	}
	// With no panel open the refusal goes to the status line.
	hs.ev(proto.EvError, hs.fb.lastRef(), proto.ErrorData{Code: proto.ErrForbidden})
	hs.want("No tienes permiso para hacer eso.")
	hs.key("down", "ctrl+x")
	if contains(hs.menuLabels(), "Quitar del grupo a eddy") {
		t.Fatal("no se ofrece quitarse a uno mismo")
	}
}

// ---- Live events ----

func TestLiveRenameKickAndFlags(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	// Someone renames a group I am in: list, header and a notice.
	hs.clickRegion(rgSideConv, 3, 0)
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 3, Kind: proto.KindGroup, Name: "amigos", Members: 3, Joined: true})
	scr := hs.want("◆ amigos", "amigos · 3 miembros", "El grupo equipo ahora se llama amigos")
	if strings.Contains(scr, "◆ equipo") {
		t.Fatalf("el nombre viejo no debe quedar\n%s", scr)
	}
	// The members panel follows too.
	hs.key("ctrl+g")
	d := hs.dlg(dlgMembers)
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 3, Kind: proto.KindGroup, Name: "amigas", Members: 3, Joined: true})
	if d.title != "amigas" {
		t.Fatalf("título del panel: %q", d.title)
	}

	// Removed from the group while looking at its members.
	hs.ev(proto.EvConvGone, "", proto.ConvRef{Conv: 3})
	scr = hs.want("Te quitaron de amigas")
	t.Log("\n" + scr)
	if hs.m.dialog != nil || hs.m.convs[3] != nil || hs.m.current == 3 || strings.Contains(scr, "◆ amigas") {
		t.Fatalf("el grupo debía desaparecer y el panel cerrarse\n%s", scr)
	}
	checkFrame(t, hs.m, "expulsado")

	// Leaving on my own is not announced as a removal.
	r := hs.region(rgSideConv, 2, 0)
	hs.rightClick(r.x+2, r.y)
	hs.clickMenu("Salir")
	hs.clickButton("salir")
	hs.ev(proto.EvConvGone, hs.fb.lastRef(), proto.ConvRef{Conv: 2})
	hs.wantNot("Te quitaron de dev", "◆ dev")

	// A disabled account is faded and labelled, wherever it shows.
	hs.ev(proto.EvUser, "", proto.User{ID: 2, Name: "ana", Disabled: true})
	hs.ev(proto.EvPresence, "", proto.PresenceData{User: 2, Online: false})
	hs.want("○ ana (desactivada)")
	hs.clickRegion(rgSideConv, 4, 0)
	hs.want("ana · cuenta desactivada")
	hs.clickRegion(rgSideConv, 1, 0)
	hs.key("ctrl+g")
	d = hs.dlg(dlgMembers)
	hs.ev(proto.EvMembers, hs.fb.lastRef(), proto.MembersData{Conv: 1, Users: []proto.User{{ID: 1, Name: "eddy"}, {ID: 2, Name: "ana"}, {ID: 3, Name: "luis"}}})
	hs.want("○ ana (desactivada)")
	if !d.items[hs.item(2)].dim {
		t.Fatal("ana debía ir atenuada")
	}
	// Re-enabled while the panel is open.
	hs.ev(proto.EvUser, "", proto.User{ID: 2, Name: "ana"})
	if d.items[hs.item(2)].dim || strings.Contains(hs.screen(), "(desactivada)") {
		t.Fatal("al reactivarla deja de marcarse")
	}
	// New-group dialog lists her as disabled as well.
	hs.ev(proto.EvUser, "", proto.User{ID: 2, Name: "ana", Disabled: true})
	hs.key("esc")
	hs.m.dialog = groupDialog(hs.m)
	hs.want("ana (desactivada)")
}

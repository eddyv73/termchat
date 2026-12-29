package ui

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/proto"
)

// Account management (password, sessions), server administration (users)
// and group administration (rename, remove, group admins).

// ---- Errors ----

// codeText is what is shown for an error code when the server sent no
// message of its own.
func codeText(code string) string {
	switch code {
	case proto.ErrRateLimit:
		return "Demasiados intentos. Espera un momento y vuelve a probar."
	case proto.ErrDisabled:
		return "Esta cuenta está desactivada. Habla con un administrador."
	case proto.ErrForbidden:
		return "No tienes permiso para hacer eso."
	case proto.ErrAuth:
		return "Usuario o contraseña incorrectos."
	}
	return ""
}

// errText is the message to show for a failed blocking call.
func errText(err error) string {
	var api *client.APIError
	if errors.As(err, &api) && api.Message == "" {
		if t := codeText(api.Code); t != "" {
			return t
		}
	}
	return clean(err.Error(), false)
}

// errorDataText is the message to show for a server EvError.
func errorDataText(d proto.ErrorData) string {
	if text := clean(d.Message, false); text != "" {
		return text
	}
	if t := codeText(d.Code); t != "" {
		return t
	}
	return "El servidor rechazó la operación (" + clean(d.Code, false) + ")."
}

// request registers a command sent from the open dialog (or from a menu,
// with no dialog): the dialog shows busy until the reply arrives, and an
// error replying to ref lands in it. It reports whether the command went out.
func (m *Model) request(busy string, req pendingReq, ref string, err error) bool {
	d := m.dialog
	if err != nil {
		if d != nil {
			d.err, d.busy, d.note = err.Error(), "", ""
		} else {
			m.warn(err.Error())
		}
		return false
	}
	if d != nil {
		d.ref, d.err, d.note, d.busy = ref, "", "", busy
	}
	m.pending[ref] = req
	return true
}

// confirmOver asks for confirmation on top of the open dialog. Cancelling
// returns to it; accepting returns to it and then runs act.
func (m *Model) confirmOver(title, text, yes string, act func(m *Model) tea.Cmd) {
	parent := m.dialog
	d := confirmDialog(title, text, yes, func(m *Model) tea.Cmd {
		m.dialog = parent
		return tea.Batch(parent.focusCmd(), act(m))
	})
	d.parent = parent
	m.dialog = d
}

// itemMenuPos is where a keyboard-opened menu for the selected item goes.
func (m *Model) itemMenuPos(d *dialog) (int, int) {
	if r, ok := m.find(rgDlgItem, 0, d.sel); ok {
		return r.x + 4, r.y + 1
	}
	return m.w / 2, m.h / 2
}

// userName is a user's display name for sentences.
func (m *Model) userName(id int64) string {
	if u, ok := m.users[id]; ok {
		return clean(u.Name, false)
	}
	return "usuario"
}

// ---- Change password ----

func passwordField(label string) dlgField {
	in := textinput.New()
	in.Prompt = ""
	in.EchoMode = textinput.EchoPassword
	in.EchoCharacter = '•'
	in.CharLimit = 256
	return dlgField{label: label, input: in}
}

const (
	pfOld = iota
	pfNew
	pfRepeat
)

// passwordDialog is the change-password form. forced is the one shown after
// logging in with a temporary password: it cannot be dismissed. old, when
// known (it was just typed at the login), is filled in.
func passwordDialog(m *Model, forced bool, old string) *dialog {
	d := &dialog{kind: dlgPassword, title: "Cambiar contraseña", hasInput: true,
		text:   []string{"Al cambiarla se cierran tus sesiones en otros dispositivos."},
		fields: []dlgField{passwordField("Actual"), passwordField("Nueva"), passwordField("Repetir")},
	}
	submit := func(m *Model) tea.Cmd { return m.submitPassword() }
	d.onSubmit = func(m *Model, _ *dialog) tea.Cmd { return m.submitPassword() }
	d.buttons = []dlgButton{{label: "cambiar", act: submit}, cancelBtn}
	if forced {
		d.locked = true
		d.title = "Elige una contraseña nueva"
		d.text = []string{"Un administrador restableció tu contraseña. Antes de continuar tienes que elegir una nueva; la actual es la temporal que te dieron."}
		d.buttons = []dlgButton{
			{label: "cambiar", act: submit},
			{label: "cerrar sesión", act: func(m *Model) tea.Cmd { return m.toLogin("") }},
			{label: "salir", act: func(m *Model) tea.Cmd { m.quit = true; return nil }},
		}
	}
	d.start()
	if old != "" {
		d.fields[pfOld].input.SetValue(old)
		d.field = pfNew
	}
	d.setFocus(dfInput)
	return d
}

func (m *Model) showPassword() tea.Cmd {
	d := passwordDialog(m, false, "")
	d.parent = m.dialog
	return m.setDialog(d)
}

func (m *Model) submitPassword() tea.Cmd {
	d := m.dialog
	if d == nil || d.kind != dlgPassword || d.busy != "" || m.backend == nil {
		return nil
	}
	old, nw, again := d.fields[pfOld].input.Value(), d.fields[pfNew].input.Value(), d.fields[pfRepeat].input.Value()
	bad := func(field int, text string) tea.Cmd {
		d.err, d.note = text, ""
		return d.setField(field)
	}
	switch {
	case old == "":
		return bad(pfOld, "Escribe tu contraseña actual.")
	case len(nw) < 8:
		return bad(pfNew, "La contraseña nueva debe tener al menos 8 caracteres.")
	case nw == old:
		return bad(pfNew, "La contraseña nueva debe ser distinta de la actual.")
	case nw != again:
		return bad(pfRepeat, "Las dos contraseñas nuevas no coinciden.")
	}
	d.err, d.note, d.busy = "", "", "cambiando…"
	b, gen := m.backend, m.gen
	return func() tea.Msg {
		_, err := b.ChangePassword(old, nw)
		return passwordResultMsg{gen: gen, err: err}
	}
}

func (m *Model) onPasswordResult(msg passwordResultMsg) tea.Cmd {
	d := m.dialog.find(dlgPassword)
	if msg.err != nil {
		if d == nil {
			m.warn("No se pudo cambiar la contraseña: " + errText(msg.err))
			return nil
		}
		d.busy, d.err = "", errText(msg.err)
		return nil
	}
	const done = "Contraseña cambiada."
	if d != nil && d.locked {
		// The forced change is done: now the application opens.
		cmd := m.enterMain()
		m.say(done)
		return cmd
	}
	if d != nil && m.dialog == d {
		m.dialog = d.parent
	}
	m.say(done)
	if m.dialog != nil {
		m.dialog.note = done
	}
	return m.dialog.focusCmd()
}

// ---- Open sessions ----

// dateStamp is a short absolute date: the hour today, the day before that, with
// the year when it is not this one.
func (m *Model) dateStamp(at int64) string {
	if at <= 0 {
		return "—"
	}
	t := time.UnixMilli(at).In(m.now().Location())
	if t.Year() != m.now().Year() {
		return t.Format("02/01/06")
	}
	return m.listStamp(at)
}

// ago is a short relative date ("ahora", "hace 5 min", "hace 3 h", "ayer",
// "hace 4 días"); older than a month it is the date.
func (m *Model) ago(at int64) string {
	if at <= 0 {
		return "—"
	}
	d := m.now().Sub(time.UnixMilli(at))
	switch {
	case d < time.Minute:
		return "ahora"
	case d < time.Hour:
		return fmt.Sprintf("hace %d min", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("hace %d h", int(d/time.Hour))
	case d < 48*time.Hour:
		return "ayer"
	case d < 31*24*time.Hour:
		return fmt.Sprintf("hace %d días", int(d/(24*time.Hour)))
	}
	return "el " + m.dateStamp(at)
}

func (m *Model) showSessions() tea.Cmd {
	d := &dialog{kind: dlgSessions, title: "Sesiones abiertas", hasList: true,
		text:      []string{fmt.Sprintf("Una por cada dispositivo donde entraste (● es este). Caducan tras %d días sin uso.", proto.SessionIdleDays)},
		listTitle: "Sesiones", emptyText: "cargando sesiones…",
		parent: m.dialog,
	}
	d.buttons = []dlgButton{
		{label: "cerrar todas las demás", act: func(m *Model) tea.Cmd { m.confirmRevokeOthers(); return nil }},
		{label: "cerrar", act: closeDialog},
	}
	d.onPick = func(m *Model, d *dialog, it dlgItem) tea.Cmd { m.confirmRevoke(it); return nil }
	d.onMenu = func(m *Model, d *dialog, it dlgItem, x, y int) {
		label := "Cerrar esta sesión"
		if it.checked {
			label = "Cerrar esta sesión (salir)"
		}
		m.openMenu(x, y, "", []menuItem{{label: label, danger: true, act: func(m *Model) tea.Cmd { m.confirmRevoke(it); return nil }}})
	}
	d.start()
	d.focus, d.btn = dfButtons, len(d.buttons)-1
	m.dialog = d
	ref, err := m.backend.Sessions()
	if err != nil {
		d.emptyText = err.Error()
		return nil
	}
	d.ref = ref
	return nil
}

// fillSessions lists the sessions; the current one is marked (and kept in
// the item's checked flag, which a single-choice list does not draw).
func (d *dialog) fillSessions(m *Model, list []proto.Session) {
	var selID int64
	if d.sel >= 0 && d.sel < len(d.items) {
		selID = d.items[d.sel].id
	}
	d.items = nil
	for _, s := range list {
		addr := clean(s.Addr, false)
		if addr == "" {
			addr = "dirección desconocida"
		}
		// The address may be cut when it is long; the dates never are.
		it := dlgItem{id: s.ID, label: addr, dot: 2,
			hint: "desde " + m.dateStamp(s.Created) + " · uso " + m.ago(s.LastSeen)}
		if s.Current {
			it.label += " · actual"
			it.dot, it.checked = 1, true
		}
		d.items = append(d.items, it)
	}
	d.sel = 0
	for i, it := range d.items {
		if it.id == selID {
			d.sel = i
		}
	}
	d.listTitle = "Sesiones · " + strconv.Itoa(len(list))
	d.emptyText = "No hay sesiones abiertas."
	if len(d.items) == 0 && d.focus == dfList {
		d.focus = dfButtons
	}
}

func (m *Model) confirmRevoke(it dlgItem) {
	if it.checked {
		m.confirmOver("Cerrar sesión", "Esta es la sesión que estás usando: al cerrarla vuelves a la pantalla de entrada.", "cerrar sesión",
			func(m *Model) tea.Cmd { return m.toLogin("") })
		return
	}
	m.confirmOver("Cerrar sesión", "¿Cerrar la sesión de "+it.label+" ("+it.hint+")? Ese dispositivo tendrá que volver a entrar.", "cerrar sesión",
		func(m *Model) tea.Cmd {
			ref, err := m.backend.Revoke(it.id)
			m.request("cerrando…", pendingReq{kind: "note", note: "Sesión cerrada."}, ref, err)
			return nil
		})
}

func (m *Model) confirmRevokeOthers() {
	d := m.dialog
	others := 0
	for _, it := range d.items {
		if !it.checked {
			others++
		}
	}
	if others == 0 {
		d.err, d.note = "", "No hay otras sesiones abiertas."
		return
	}
	text := fmt.Sprintf("¿Cerrar las otras %d sesiones? Esos dispositivos tendrán que volver a entrar.", others)
	if others == 1 {
		text = "¿Cerrar la otra sesión? Ese dispositivo tendrá que volver a entrar."
	}
	m.confirmOver("Cerrar las demás sesiones", text, "cerrar todas", func(m *Model) tea.Cmd {
		ref, err := m.backend.Revoke(0)
		m.request("cerrando…", pendingReq{kind: "note", note: "Las demás sesiones se cerraron."}, ref, err)
		return nil
	})
}

func (m *Model) onSessions(d proto.SessionsData, ref string, req pendingReq) {
	dlg := m.dialog.find(dlgSessions)
	if dlg == nil {
		return
	}
	dlg.fillSessions(m, d.Sessions)
	if dlg.ref == ref {
		dlg.ref, dlg.busy, dlg.err, dlg.note = "", "", "", req.note
	}
}

// ---- Users (server administration) ----

func (m *Model) showUsers() tea.Cmd {
	if !m.me.Admin {
		return nil
	}
	d := &dialog{kind: dlgUsers, title: "Usuarios", hasList: true, parent: m.dialog,
		text:      []string{"Enter o clic derecho sobre una cuenta para administrarla."},
		emptyText: "No hay usuarios."}
	d.buttons = []dlgButton{
		{label: "crear invitación", act: func(m *Model) tea.Cmd { return m.makeInvite() }},
		{label: "cerrar", act: closeDialog},
	}
	d.onMenu = func(m *Model, d *dialog, it dlgItem, x, y int) { m.openAccountMenu(it.id, x, y) }
	d.onPick = func(m *Model, d *dialog, it dlgItem) tea.Cmd {
		x, y := m.itemMenuPos(d)
		m.openAccountMenu(it.id, x, y)
		return nil
	}
	d.start()
	d.fillUsers(m)
	m.dialog = d
	return nil
}

// fillUsers lists every account with its presence and flags.
func (d *dialog) fillUsers(m *Model) {
	var selID int64
	if d.sel >= 0 && d.sel < len(d.items) {
		selID = d.items[d.sel].id
	}
	d.items = nil
	admins, disabled := 0, 0
	for _, u := range m.sortedUsers(nil) {
		d.items = append(d.items, userItem(m, u))
		if u.Admin {
			admins++
		}
		if u.Disabled {
			disabled++
		}
	}
	d.sel = min(d.sel, max(len(d.items)-1, 0))
	for i, it := range d.items {
		if it.id == selID {
			d.sel = i
		}
	}
	d.listTitle = fmt.Sprintf("Cuentas · %d", len(d.items))
	if admins > 0 {
		d.listTitle += fmt.Sprintf(" · %d admin", admins)
	}
	if disabled > 0 {
		d.listTitle += fmt.Sprintf(" · %d desactivadas", disabled)
	}
}

// refreshUsers keeps an open users dialog in step with the user table.
func (m *Model) refreshUsers() {
	d := m.dialog.find(dlgUsers)
	if d == nil {
		return
	}
	if !m.me.Admin {
		m.dialog = nil // no longer an administrator: the panel goes away
		return
	}
	d.fillUsers(m)
}

// openAccountMenu is the administration menu of one account. The server
// refuses changes to one's own flags, so they are not offered.
func (m *Model) openAccountMenu(id int64, x, y int) {
	u, ok := m.users[id]
	if !ok || !m.me.Admin {
		return
	}
	name := clean(u.Name, false)
	if id == m.me.ID {
		m.openMenu(x, y, name, []menuItem{{label: "Cambiar mi contraseña", act: (*Model).showPassword}})
		return
	}
	items := []menuItem{{label: "Mensaje directo", act: func(m *Model) tea.Cmd { m.startDM(id); return nil }}}
	if u.Admin {
		items = append(items, menuItem{label: "Quitar administrador", act: func(m *Model) tea.Cmd {
			m.confirmOver("Quitar administrador", "¿Quitar a "+name+" de los administradores del servidor?", "quitar",
				func(m *Model) tea.Cmd { return m.setAdmin(id, false) })
			return nil
		}})
	} else {
		items = append(items, menuItem{label: "Hacer administrador", act: func(m *Model) tea.Cmd {
			m.confirmOver("Hacer administrador", "¿Hacer a "+name+" administrador del servidor? Podrá gestionar cuentas, invitaciones y grupos.", "hacer admin",
				func(m *Model) tea.Cmd { return m.setAdmin(id, true) })
			return nil
		}})
	}
	if u.Disabled {
		items = append(items, menuItem{label: "Activar cuenta", act: func(m *Model) tea.Cmd { return m.setDisabled(id, false) }})
	} else {
		items = append(items, menuItem{label: "Desactivar cuenta", danger: true, act: func(m *Model) tea.Cmd {
			m.confirmOver("Desactivar cuenta", "¿Desactivar la cuenta de "+name+"? Se cierran sus sesiones y no podrá entrar hasta que la actives.", "desactivar",
				func(m *Model) tea.Cmd { return m.setDisabled(id, true) })
			return nil
		}})
	}
	items = append(items, menuItem{label: "Restablecer contraseña…", danger: true, act: func(m *Model) tea.Cmd {
		m.confirmOver("Restablecer contraseña", "¿Restablecer la contraseña de "+name+"? Se cierran sus sesiones y se genera una contraseña temporal que tendrás que entregarle.", "restablecer",
			func(m *Model) tea.Cmd {
				ref, err := m.backend.ResetPassword(id)
				m.request("restableciendo…", pendingReq{kind: "note", keep: true}, ref, err)
				return nil
			})
		return nil
	}})
	m.openMenu(x, y, name, items)
}

func (m *Model) setAdmin(id int64, on bool) tea.Cmd {
	note := m.userName(id) + " ya no es administrador."
	if on {
		note = m.userName(id) + " ahora es administrador."
	}
	ref, err := m.backend.SetAdmin(id, on)
	m.request("guardando…", pendingReq{kind: "note", note: note, keep: true}, ref, err)
	return nil
}

func (m *Model) setDisabled(id int64, on bool) tea.Cmd {
	note := "La cuenta de " + m.userName(id) + " está activa otra vez."
	if on {
		note = "La cuenta de " + m.userName(id) + " quedó desactivada."
	}
	ref, err := m.backend.SetDisabled(id, on)
	m.request("guardando…", pendingReq{kind: "note", note: note, keep: true}, ref, err)
	return nil
}

// tempPasswordDialog shows a freshly generated temporary password. It is the
// only time it can be seen, so a stray click outside does not close it.
func tempPasswordDialog(name, password string) *dialog {
	password = clean(password, false)
	d := &dialog{kind: dlgTempPassword, title: "Contraseña temporal", sticky: true,
		text: []string{
			"Contraseña temporal de " + name + ":",
			"",
			password,
			"",
			"Solo se muestra esta vez: cópiala ahora y entrégasela por un medio seguro. Al entrar con ella tendrá que elegir una nueva.",
		},
		buttons: []dlgButton{
			{label: "copiar", act: func(m *Model) tea.Cmd { return m.copyText(password) }},
			{label: "cerrar", act: closeDialog},
		}}
	return d.start()
}

func (m *Model) onTempPassword(d proto.TempPasswordData, ref string) {
	if from := m.dialog.byRef(ref); from != nil {
		from.ref, from.busy = "", ""
	}
	dlg := tempPasswordDialog(m.userName(d.User), d.Password)
	dlg.parent = m.dialog
	m.dialog = dlg
}

// ---- Group administration ----

// canRename reports whether the user may rename c; canKick, whether members
// can be removed from it. The general group allows neither.
func canRename(c *conv) bool {
	return c != nil && c.Admin && isGroup(c) && !(c.Kind == proto.KindChannel && c.Name == proto.GeneralChannel)
}

func canKick(c *conv) bool { return canRename(c) }

// canSetGroupAdmin: only real groups have admins of their own.
func canSetGroupAdmin(c *conv) bool { return c != nil && c.Admin && c.Kind == proto.KindGroup }

func renameDialog(m *Model, c *conv) *dialog {
	id := c.ID
	d := &dialog{kind: dlgRename, title: "Renombrar grupo", conv: id, hasInput: true, parent: m.dialog,
		text:       []string{"Nombre nuevo para " + m.convLabel(c) + ". Lo verán todos los miembros."},
		inputLabel: "Nombre del grupo (2 a 32: a-z, 0-9, _ o -)",
		input:      newInput("por-ejemplo"),
	}
	d.input.CharLimit = 32
	d.input.SetValue(c.Name)
	d.input.CursorEnd()
	submit := func(m *Model) tea.Cmd {
		d := m.dialog
		c := m.convs[id]
		if d.busy != "" || c == nil {
			return nil
		}
		name, ok := convNameOf(d)
		if !ok {
			return nil
		}
		if name == c.Name {
			d.err = "Ese ya es el nombre del grupo."
			return nil
		}
		ref, err := m.backend.Rename(id, name)
		m.request("renombrando…", pendingReq{kind: "rename", conv: id}, ref, err)
		return nil
	}
	d.onSubmit = func(m *Model, _ *dialog) tea.Cmd { return submit(m) }
	d.buttons = []dlgButton{{label: "renombrar", act: submit}, cancelBtn}
	return d.start()
}

func (m *Model) showRename(id int64) tea.Cmd {
	c := m.convs[id]
	if !canRename(c) {
		return nil
	}
	return m.setDialog(renameDialog(m, c))
}

// confirmKick asks before removing user from group id.
func (m *Model) confirmKick(id, user int64) {
	c := m.convs[id]
	if !canKick(c) {
		return
	}
	name := m.userName(user)
	m.confirmOver("Quitar del grupo", "¿Quitar a "+name+" de "+m.convLabel(c)+"? Para volver, alguien tendrá que invitarle.", "quitar",
		func(m *Model) tea.Cmd {
			note := name + " ya no está en " + m.convLabel(c)
			ref, err := m.backend.Kick(id, user)
			m.request("quitando…", pendingReq{kind: "kick", conv: id, note: note, keep: true}, ref, err)
			return nil
		})
}

func (m *Model) setGroupAdmin(id, user int64, on bool) tea.Cmd {
	c := m.convs[id]
	if c == nil {
		return nil
	}
	who := m.userName(user)
	note := who + " ya no administra " + m.convLabel(c)
	if on {
		note = who + " ahora administra " + m.convLabel(c)
	}
	if user == m.me.ID && !on {
		note = "Ya no administras " + m.convLabel(c)
	}
	ref, err := m.backend.SetGroupAdmin(id, user, on)
	m.request("guardando…", pendingReq{kind: "note", conv: id, note: note, keep: true}, ref, err)
	return nil
}

// openMemberMenu is the menu for a person in the members panel of conv.
func (m *Model) openMemberMenu(convID, id int64, x, y int) {
	u, ok := m.users[id]
	if !ok {
		return
	}
	c := m.convs[convID]
	var items []menuItem
	if id != m.me.ID {
		items = append(items,
			menuItem{label: "Mensaje directo", act: func(m *Model) tea.Cmd { m.startDM(id); return nil }},
			menuItem{label: "Invitar a grupo…", act: func(m *Model) tea.Cmd { m.dialog = pickGroupDialog(m, id); return nil }},
		)
	}
	if canSetGroupAdmin(c) {
		isAdmin := false
		if d := m.dialog.find(dlgMembers); d != nil && d.conv == convID {
			isAdmin = d.admins[id]
		}
		switch {
		case isAdmin && id == m.me.ID:
			items = append(items, menuItem{label: "Dejar de administrar el grupo", act: func(m *Model) tea.Cmd {
				m.confirmOver("Dejar de administrar", "¿Dejar de ser administrador de "+m.convLabel(c)+"? Otro administrador tendrá que devolverte el permiso.", "dejar",
					func(m *Model) tea.Cmd { return m.setGroupAdmin(convID, id, false) })
				return nil
			}})
		case isAdmin:
			items = append(items, menuItem{label: "Quitar administrador del grupo", act: func(m *Model) tea.Cmd { return m.setGroupAdmin(convID, id, false) }})
		case id != m.me.ID:
			items = append(items, menuItem{label: "Hacer administrador del grupo", act: func(m *Model) tea.Cmd { return m.setGroupAdmin(convID, id, true) }})
		}
	}
	if canKick(c) && id != m.me.ID {
		items = append(items, menuItem{label: "Quitar del grupo", danger: true, act: func(m *Model) tea.Cmd { m.confirmKick(convID, id); return nil }})
	}
	m.openMenu(x, y, clean(u.Name, false), items)
}

// membersChrome sets what in the members panel depends on the group itself:
// title, description and buttons. It runs again when the group changes.
func (d *dialog) membersChrome(m *Model, c *conv) {
	id := c.ID
	d.title = m.convLabel(c)
	d.buttons = nil
	switch c.Kind {
	case proto.KindChannel:
		d.text = []string{"Grupo."}
		if c.Name == proto.GeneralChannel {
			d.text = []string{"Grupo general: están todos los del servidor."}
		}
	case proto.KindGroup:
		d.text = []string{"Grupo: se entra por invitación de un miembro."}
		d.buttons = append(d.buttons, dlgButton{label: "invitar", act: func(m *Model) tea.Cmd {
			var in []int64
			for _, it := range m.dialog.items {
				in = append(in, it.id)
			}
			return m.setDialog(inviteUserDialog(m, id, in))
		}})
	default:
		d.text = []string{"Conversación directa."}
	}
	if canKick(c) {
		d.text = append(d.text, "Lo administras tú: Enter sobre un miembro para gestionarlo.")
	}
	if canRename(c) {
		d.buttons = append(d.buttons, dlgButton{label: "renombrar", act: func(m *Model) tea.Cmd { return m.showRename(id) }})
	}
	d.buttons = append(d.buttons, dlgButton{label: "cerrar", act: closeDialog})
	d.btn = min(d.btn, len(d.buttons)-1)
}

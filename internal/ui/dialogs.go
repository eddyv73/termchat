package ui

import (
	"regexp"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/proto"
)

var cancelBtn = dlgButton{label: "cancelar", act: closeDialog}

// personItem is the list row of a user: presence dot, "tú" and admin
// badges, and disabled accounts faded with "(desactivada)".
func personItem(m *Model, u proto.User, admin bool) dlgItem {
	it := dlgItem{id: u.ID, label: clean(u.Name, false), dot: 2}
	if u.Online {
		it.dot = 1
	}
	if u.Disabled {
		it.label += " (desactivada)"
		it.dim = true
	}
	var badges []string
	if u.ID == m.me.ID {
		badges = append(badges, "tú")
	}
	if admin {
		badges = append(badges, "admin")
	}
	it.hint = strings.Join(badges, " · ")
	return it
}

// userItem badges the server administrators.
func userItem(m *Model, u proto.User) dlgItem { return personItem(m, u, u.Admin) }

// newChoiceDialog is what [+ nuevo] opens.
func newChoiceDialog(m *Model) *dialog {
	d := &dialog{kind: dlgChoice, title: "Nuevo", hasList: true}
	d.items = []dlgItem{
		{label: "Nuevo grupo", hint: "varias personas", act: func(m *Model) tea.Cmd { return m.setDialog(groupDialog(m)) }},
		{label: "Mensaje directo", hint: "1 a 1", act: func(m *Model) tea.Cmd { return m.setDialog(dmDialog(m)) }},
	}
	if m.me.Admin {
		d.items = append(d.items, dlgItem{label: "Crear invitación", hint: "admin", act: func(m *Model) tea.Cmd {
			m.dialog = nil
			return m.makeInvite()
		}})
	}
	return d.start()
}

// setDialog swaps the open dialog and focuses its input, if any.
func (m *Model) setDialog(d *dialog) tea.Cmd {
	m.dialog = d
	return d.focusCmd()
}

var nameRe = regexp.MustCompile(`^[a-z0-9_-]{2,32}$`)

// convNameOf validates and normalizes a group name.
func convNameOf(d *dialog) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(d.input.Value()))
	if !nameRe.MatchString(name) {
		d.err = "Usa de 2 a 32 caracteres: a-z, 0-9, _ o -"
		return "", false
	}
	return name, true
}

func (m *Model) createConv(d *dialog, kind string, members []int64) tea.Cmd {
	name, ok := convNameOf(d)
	if !ok {
		return nil
	}
	ref, err := m.backend.Create(kind, name, members)
	if err != nil {
		d.err = err.Error()
		return nil
	}
	d.ref, d.err, d.busy = ref, "", "creando…"
	m.pending[ref] = pendingReq{kind: "open"}
	return nil
}

func groupDialog(m *Model) *dialog {
	d := &dialog{kind: dlgGroup, title: "Nuevo grupo", hasInput: true, hasList: true, multi: true,
		text:       []string{"Los grupos son privados: solo se entra por invitación."},
		inputLabel: "Nombre del grupo",
		input:      newInput("por-ejemplo"),
		listTitle:  "Miembros (espacio o clic para marcar)",
		emptyText:  "Todavía no hay nadie más en el servidor.",
	}
	d.input.CharLimit = 32
	for _, u := range m.sortedUsers(map[int64]bool{m.me.ID: true}) {
		d.items = append(d.items, userItem(m, u))
	}
	create := func(m *Model) tea.Cmd { return m.createConv(m.dialog, proto.KindGroup, m.dialog.checkedIDs()) }
	d.buttons = []dlgButton{{label: "crear", act: create}, cancelBtn}
	return d.start()
}

func dmDialog(m *Model) *dialog {
	d := &dialog{kind: dlgDM, title: "Mensaje directo", hasList: true,
		listTitle: "¿Con quién?", emptyText: "Todavía no hay nadie más en el servidor.",
		buttons: []dlgButton{cancelBtn}}
	for _, u := range m.sortedUsers(map[int64]bool{m.me.ID: true}) {
		d.items = append(d.items, userItem(m, u))
	}
	d.onPick = func(m *Model, _ *dialog, it dlgItem) tea.Cmd { m.startDM(it.id); return nil }
	d.start()
	if len(d.items) == 0 {
		d.focus = dfButtons
	}
	return d
}

func attachDialog(m *Model, c *conv) *dialog {
	limit := ""
	if m.maxFile > 0 {
		limit = " Límite: " + client.HumanSize(m.maxFile) + "."
	}
	d := &dialog{kind: dlgAttach, title: "Adjuntar archivo", conv: c.ID, hasInput: true,
		text:       []string{"Se enviará a " + m.convLabel(c) + "." + limit},
		inputLabel: "Ruta del archivo (puedes pegarla o arrastrar el archivo; ~ funciona)",
		input:      newInput("~/Documentos/notas.pdf"),
	}
	send := func(m *Model) tea.Cmd {
		d := m.dialog
		if d.busy != "" {
			return nil
		}
		path, err := m.checkUpload(d.input.Value())
		if err != nil {
			d.err = err.Error()
			return nil
		}
		d.err, d.busy = "", "enviando…"
		return m.upload(d.conv, path)
	}
	d.onSubmit = func(m *Model, _ *dialog) tea.Cmd { return send(m) }
	d.buttons = []dlgButton{{label: "enviar", act: send}, cancelBtn}
	return d.start()
}

func membersDialog(m *Model, c *conv) *dialog {
	id := c.ID
	d := &dialog{kind: dlgMembers, conv: id, hasList: true,
		listTitle: "Miembros", emptyText: "cargando miembros…"}
	d.membersChrome(m, c)
	menu := func(m *Model, d *dialog, it dlgItem, x, y int) { m.openMemberMenu(id, it.id, x, y) }
	d.onMenu = menu
	d.onPick = func(m *Model, d *dialog, it dlgItem) tea.Cmd {
		x, y := m.itemMenuPos(d)
		menu(m, d, it, x, y)
		return nil
	}
	d.start()
	d.focus = dfButtons
	d.btn = len(d.buttons) - 1
	return d
}

// fillMembers lists the members; admins are the ones who manage the group
// (badge "admin").
func (d *dialog) fillMembers(m *Model, users []proto.User, admins []int64) {
	d.members = append([]proto.User(nil), users...)
	d.admins = map[int64]bool{}
	for _, id := range admins {
		d.admins[id] = true
	}
	d.relistMembers(m)
	if len(d.items) > 0 && d.focus != dfList {
		d.focus = dfList
	}
}

// relistMembers rebuilds the rows from the last list received and the live
// user table (presence, disabled accounts).
func (d *dialog) relistMembers(m *Model) {
	var selID int64
	if d.sel >= 0 && d.sel < len(d.items) {
		selID = d.items[d.sel].id
	}
	users := append([]proto.User(nil), d.members...)
	for i, u := range users {
		if known, ok := m.users[u.ID]; ok {
			users[i].Online, users[i].Disabled = known.Online, known.Disabled
		}
	}
	sortUsers(users)
	d.items = nil
	for _, u := range users {
		d.items = append(d.items, personItem(m, u, d.admins[u.ID]))
	}
	d.listTitle = "Miembros · " + strconv.Itoa(len(users))
	d.emptyText = "Sin miembros."
	d.sel = min(d.sel, max(len(d.items)-1, 0))
	for i, it := range d.items {
		if it.id == selID {
			d.sel = i
		}
	}
}

// inviteUserDialog picks someone to add to group conv. members (optional)
// are already in and left out.
func inviteUserDialog(m *Model, conv int64, members []int64) *dialog {
	skip := map[int64]bool{m.me.ID: true}
	for _, id := range members {
		skip[id] = true
	}
	title := "Invitar"
	if c := m.convs[conv]; c != nil {
		title = "Invitar a " + m.convLabel(c)
	}
	d := &dialog{kind: dlgInviteUser, title: title, conv: conv, hasList: true,
		listTitle: "¿A quién?", emptyText: "No queda nadie por invitar.",
		buttons: []dlgButton{cancelBtn}}
	for _, u := range m.sortedUsers(skip) {
		d.items = append(d.items, userItem(m, u))
	}
	d.onPick = func(m *Model, d *dialog, it dlgItem) tea.Cmd {
		m.invite(d, conv, it.id)
		return nil
	}
	d.start()
	if len(d.items) == 0 {
		d.focus = dfButtons
	}
	return d
}

// pickGroupDialog picks which of my groups a user gets invited to.
func pickGroupDialog(m *Model, user int64) *dialog {
	d := &dialog{kind: dlgPickGroup, title: "Invitar a " + clean(m.users[user].Name, false) + " a un grupo", hasList: true,
		listTitle: "¿A cuál?", emptyText: "No estás en ningún grupo al que puedas invitar. Crea uno con [+ nuevo].",
		buttons: []dlgButton{cancelBtn}}
	for _, c := range m.groups() {
		d.items = append(d.items, dlgItem{id: c.ID, label: m.convName(c), hint: m.convInfo(c)})
	}
	d.onPick = func(m *Model, d *dialog, it dlgItem) tea.Cmd {
		m.invite(d, it.id, user)
		return nil
	}
	d.start()
	if len(d.items) == 0 {
		d.focus = dfButtons
	}
	return d
}

func (m *Model) invite(d *dialog, conv, user int64) {
	ref, err := m.backend.Invite(conv, user)
	if err != nil {
		d.err = err.Error()
		return
	}
	d.ref, d.err, d.busy = ref, "", "invitando…"
	note := "Invitación enviada"
	if c := m.convs[conv]; c != nil {
		note = clean(m.users[user].Name, false) + " ya está en " + m.convLabel(c)
	}
	m.pending[ref] = pendingReq{kind: "note", note: note}
}

func filesDialog(m *Model, c *conv) *dialog {
	d := &dialog{kind: dlgFiles, title: "Archivos de " + m.convLabel(c), conv: c.ID, hasList: true,
		listTitle: "Enter o clic: ver la imagen, o descargar a ~/Downloads/termchat",
		emptyText: "No hay archivos en los mensajes cargados.",
		buttons:   []dlgButton{{label: "cerrar", act: closeDialog}}}
	for i := len(c.msgs) - 1; i >= 0; i-- {
		msg := c.msgs[i]
		if msg.File == nil {
			continue
		}
		d.items = append(d.items, dlgItem{id: msg.ID, label: fileMark(msg.File.Name) + " " + clean(msg.File.Name, false),
			hint: client.HumanSize(msg.File.Size) + " · " + clean(msg.FromName, false),
			act:  func(m *Model) tea.Cmd { return m.openFileFrom(msg) }})
	}
	if c.more {
		d.text = []string{"Solo se listan los mensajes ya cargados; sube en el historial para ver más."}
	}
	d.start()
	if len(d.items) == 0 {
		d.focus = dfButtons
	}
	return d
}

func inviteCodeDialog(code string) *dialog {
	code = clean(code, false)
	d := &dialog{kind: dlgCode, title: "Invitación creada",
		text: []string{"Comparte este código con quien quieras invitar. Sirve una sola vez.", "", code},
		buttons: []dlgButton{
			{label: "copiar", act: func(m *Model) tea.Cmd { return m.copyText(code) }},
			{label: "cerrar", act: closeDialog},
		}}
	return d.start()
}

func confirmDialog(title, text, yes string, act func(m *Model) tea.Cmd) *dialog {
	d := &dialog{kind: dlgConfirm, title: title, text: []string{text},
		buttons: []dlgButton{{label: yes, act: act}, cancelBtn}}
	d.start()
	d.btn = 1 // the safe choice is the default
	return d
}

func trustDialog(server, fingerprint string, accept func(m *Model) tea.Cmd) *dialog {
	fp := client.FormatFingerprint(fingerprint)
	half := len(fp) / 2
	d := &dialog{kind: dlgTrust, title: "Servidor desconocido",
		text: []string{
			"Es la primera vez que te conectas a " + server + " y su certificado no lo avala ninguna autoridad (normal si es autofirmado).",
			"",
			"Huella SHA-256:",
			strings.TrimSpace(fp[:half]),
			strings.TrimSpace(fp[half:]),
			"",
			"Compárala con la que muestra el servidor al arrancar. Si confías, se guarda y no se vuelve a preguntar.",
		},
		buttons: []dlgButton{{label: "confiar y continuar", act: accept}, cancelBtn}}
	d.start()
	d.btn = 1
	return d
}

// helpDialog is the F1 reference; it also says which termchat this is.
func helpDialog(version string) *dialog {
	if version == "" {
		version = "dev"
	}
	d := &dialog{kind: dlgHelp, title: "Atajos de teclado", hasList: true, wide: true,
		text:    []string{"termchat " + clean(version, false)},
		buttons: []dlgButton{{label: "cerrar", act: closeDialog}}}
	for _, kv := range Shortcuts {
		d.items = append(d.items, dlgItem{label: kv[1], hint: kv[0]})
	}
	return d.start()
}

// Shortcuts is the keyboard reference shown by F1: {keys, what they do}.
var Shortcuts = [][2]string{
	{"tab / shift+tab", "Cambiar de panel: chats, mensajes, escritura"},
	{"↑ ↓", "Moverse por los chats o los mensajes"},
	{"enter", "Enviar, abrir, aceptar; en un archivo: ver o descargar"},
	{"alt+enter / ctrl+j", "Salto de línea al escribir (o shift+enter, si el terminal lo informa)"},
	{"ctrl+x  (o m)", "Menú contextual del elemento elegido"},
	{"esc", "Cerrar menú o panel; cancelar respuesta o edición; volver a escribir"},
	{"r / e / o", "Mensaje elegido: responder, editar (si es tuyo), ir al original"},
	{"ctrl+e", "Editar tu último mensaje"},
	{"ctrl+f", "Buscar mensajes (ctrl+t: este chat o todos)"},
	{"f3  (o s en la lista)", "Silenciar el chat o quitarle el silencio"},
	{"ctrl+n", "Nuevo grupo o mensaje directo"},
	{"ctrl+o", "Adjuntar un archivo"},
	{"ctrl+g", "Miembros del chat; administrar el grupo"},
	{"ctrl+l", "Archivos del chat"},
	{"f2", "Encender o apagar el sonido y los avisos de mensajes nuevos"},
	{"ctrl+s", "Menú de sesión: contraseña, sesiones, usuarios, notificaciones"},
	{"alt+↑ / alt+↓", "Chat anterior o siguiente"},
	{"pgup / pgdn", "Desplazar el historial"},
	{"c", "Copiar el mensaje elegido"},
	{"f1", "Esta ayuda"},
	{"ctrl+c / ctrl+q", "Salir"},
	{"shift/option+arrastrar", "Seleccionar texto del terminal"},
}

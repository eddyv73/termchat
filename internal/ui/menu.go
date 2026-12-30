package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/proto"
)

type menuItem struct {
	label  string
	danger bool
	act    func(m *Model) tea.Cmd
}

// menu is a context menu anchored at a screen position.
type menu struct {
	x, y        int
	title       string
	items       []menuItem
	sel         int
	regionStart int // index of the first region belonging to the menu
}

func (m *Model) openMenu(x, y int, title string, items []menuItem) {
	if len(items) == 0 {
		return
	}
	m.menu = &menu{x: x, y: y, title: title, items: items}
}

func (m *Model) runMenuItem(i int) tea.Cmd {
	mn := m.menu
	m.menu = nil
	if mn == nil || i < 0 || i >= len(mn.items) || mn.items[i].act == nil {
		return nil
	}
	return mn.items[i].act(m)
}

func (m *Model) menuKey(msg tea.KeyPressMsg) tea.Cmd {
	mn := m.menu
	switch msg.String() {
	case "esc", "ctrl+x", "left":
		m.menu = nil
	case "up", "k", "shift+tab":
		mn.sel = (mn.sel + len(mn.items) - 1) % len(mn.items)
	case "down", "j", "tab":
		mn.sel = (mn.sel + 1) % len(mn.items)
	case "home":
		mn.sel = 0
	case "end":
		mn.sel = len(mn.items) - 1
	case "enter", "space", " ":
		return m.runMenuItem(mn.sel)
	case "ctrl+c":
		m.quit = true
	}
	return nil
}

// renderMenu draws the menu over lines, moved as needed to stay inside the
// window, and records its regions.
func (m *Model) renderMenu(lines []string) {
	mn := m.menu
	iw := width(mn.title) + 2
	for _, it := range mn.items {
		iw = max(iw, width(it.label)+2)
	}
	iw = min(iw, m.w-2)
	bw, bh := iw+2, len(mn.items)+2
	x := max(min(mn.x, m.w-bw), 0)
	y := max(min(mn.y, m.h-bh), 0)

	title := ""
	if mn.title != "" {
		title = " " + trunc(mn.title, iw-2) + " "
	}
	box := make([]string, 0, bh)
	box = append(box, stPanelDim.Render("╭"+title+strings.Repeat("─", iw-width(title))+"╮"))
	mn.regionStart = len(m.regions)
	m.add(region{x: 0, y: 0, w: m.w, h: m.h, kind: rgBackdrop, id: 2})
	m.add(region{x: x, y: y, w: bw, h: bh, kind: rgMenu})
	for i, it := range mn.items {
		st := stPanel
		switch {
		case i == mn.sel:
			st = stPanelHi
		case it.danger:
			st = stPanel.Foreground(cRed)
		}
		box = append(box, stPanelDim.Render("│")+st.Render(fit(" "+trunc(it.label, iw-2), iw))+stPanelDim.Render("│"))
		m.add(region{x: x + 1, y: y + 1 + i, w: iw, h: 1, kind: rgMenuItem, idx: i})
	}
	box = append(box, stPanelDim.Render("╰"+strings.Repeat("─", iw)+"╯"))
	overlay(lines, box, x, y)
}

// ---- The menus ----

func (m *Model) openAppMenu(x, y int) {
	notify := "Activar notificaciones de escritorio"
	switch {
	case m.opts.NotifyLocked:
		notify = "Notificaciones: apagadas por TERMCHAT_NOTIFY"
	case m.notifyOn:
		notify = "Desactivar notificaciones de escritorio"
	}
	items := []menuItem{
		{label: "Cambiar contraseña", act: (*Model).showPassword},
		{label: "Sesiones abiertas", act: (*Model).showSessions},
	}
	if m.me.Admin {
		items = append(items,
			menuItem{label: "Usuarios", act: (*Model).showUsers},
			menuItem{label: "Crear invitación", act: (*Model).makeInvite},
		)
	}
	items = append(items,
		menuItem{label: "Buscar mensajes…", act: func(m *Model) tea.Cmd { return m.showSearch(m.current) }},
		menuItem{label: notify, act: (*Model).toggleNotify},
		menuItem{label: "Atajos de teclado", act: func(m *Model) tea.Cmd { m.dialog = helpDialog(m.opts.Version); return nil }},
		menuItem{label: "Cerrar sesión", act: func(m *Model) tea.Cmd { return m.toLogin("") }},
		menuItem{label: "Salir de termchat", act: func(m *Model) tea.Cmd { m.quit = true; return nil }},
	)
	m.openMenu(x, y, clean(m.me.Name, false), items)
}

func (m *Model) canDelete(msg proto.Message) bool {
	return msg.From == m.me.ID || m.me.Admin
}

func (m *Model) openMessageMenu(c *conv, i, x, y int) {
	msg := c.msgs[i]
	items := []menuItem{{label: "Responder", act: func(m *Model) tea.Cmd { return m.startReply(msg) }}}
	if m.canEdit(msg) {
		items = append(items, menuItem{label: "Editar", act: func(m *Model) tea.Cmd { return m.startEdit(msg) }})
	}
	if msg.Reply != nil && !msg.Reply.Gone {
		items = append(items, menuItem{label: "Ir al mensaje original", act: func(m *Model) tea.Cmd { return m.jumpToQuoted(msg) }})
	}
	if msg.File != nil {
		if isImageName(msg.File.Name) {
			items = append(items, menuItem{label: "Ver imagen", act: func(m *Model) tea.Cmd { return m.viewImage(msg) }})
		}
		items = append(items,
			menuItem{label: "Descargar", act: func(m *Model) tea.Cmd { return m.download(msg) }},
			menuItem{label: "Copiar nombre", act: func(m *Model) tea.Cmd { return m.copyText(msg.File.Name) }},
		)
	} else {
		items = append(items, menuItem{label: "Copiar texto", act: func(m *Model) tea.Cmd { return m.copyText(msg.Text) }})
	}
	if msg.From != m.me.ID {
		if _, ok := m.users[msg.From]; ok {
			items = append(items, menuItem{label: "Mensaje directo a " + clean(msg.FromName, false),
				act: func(m *Model) tea.Cmd { m.startDM(msg.From); return nil }})
		}
	}
	if m.canDelete(msg) {
		items = append(items, menuItem{label: "Borrar", danger: true, act: func(m *Model) tea.Cmd {
			m.confirmDelete(msg)
			return nil
		}})
	}
	if _, ok := m.users[msg.From]; ok && msg.From != m.me.ID && canKick(c) {
		conv := c.ID
		items = append(items, menuItem{label: "Quitar del grupo a " + clean(msg.FromName, false), danger: true,
			act: func(m *Model) tea.Cmd { m.confirmKick(conv, msg.From); return nil }})
	}
	m.openMenu(x, y, "", items)
}

func (m *Model) openConvMenu(id int64, x, y int) {
	c := m.convs[id]
	if c == nil {
		return
	}
	var items []menuItem
	if id != m.current {
		items = append(items, menuItem{label: "Abrir", act: func(m *Model) tea.Cmd { return m.openConv(id) }})
	}
	mute := "Silenciar"
	if c.Muted {
		mute = "Quitar silencio"
	}
	items = append(items,
		menuItem{label: "Marcar como leída", act: func(m *Model) tea.Cmd { m.markConvRead(id); return nil }},
		menuItem{label: "Ver miembros", act: func(m *Model) tea.Cmd { return m.showMembers(id) }},
		menuItem{label: mute, act: func(m *Model) tea.Cmd { return m.toggleMute(id) }},
		menuItem{label: "Buscar en este chat…", act: func(m *Model) tea.Cmd { return m.showSearch(id) }},
	)
	switch {
	case c.Kind == proto.KindGroup:
		items = append(items, menuItem{label: "Invitar a alguien…", act: func(m *Model) tea.Cmd {
			m.dialog = inviteUserDialog(m, id, nil)
			return nil
		}})
	case c.Kind == proto.KindDM:
		peer := c.Peer
		items = append(items, menuItem{label: "Invitar a grupo…", act: func(m *Model) tea.Cmd {
			m.dialog = pickGroupDialog(m, peer)
			return nil
		}})
	}
	if canRename(c) {
		items = append(items, menuItem{label: "Renombrar grupo…", act: func(m *Model) tea.Cmd { return m.showRename(id) }})
	}
	if c.Kind == proto.KindGroup || (c.Kind == proto.KindChannel && c.Name != proto.GeneralChannel) {
		items = append(items, menuItem{label: "Salir", danger: true, act: func(m *Model) tea.Cmd {
			m.confirmLeave(id)
			return nil
		}})
	}
	m.openMenu(x, y, m.convLabel(c), items)
}

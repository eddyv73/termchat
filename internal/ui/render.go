package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/eddyv73/termchat/internal/proto"
)

// geom is where each part of the main screen goes for the current size.
type geom struct {
	ok                 bool // the window is large enough to draw anything
	showSide, showMain bool
	sideW              int
	mainX, mainW       int
	bodyY, bodyH       int // rows between the top bar and the help line
	msgY, msgH         int
	barY, barH         int // the "respondiendo / editando" row above the input
	inY, inH           int // the message input, one row per visible line
}

const (
	minW      = 20
	minH      = 8
	sideMinW  = 60 // below this width the sidebar and the chat take turns
	btnFiles  = "[archivos]"
	btnSearch = "[buscar]"
	btnCancel = "[x]"
	markMuted = "ø" // in front of the time of a muted chat
	btnAttach = "[adjuntar]"
	btnNew    = "[+ nuevo]"
	btnSide   = "[≡]"
)

func (m *Model) geom() geom {
	g := geom{}
	if m.w < minW || m.h < minH {
		return g
	}
	g.ok = true
	g.bodyY, g.bodyH = 1, m.h-2
	switch {
	case m.w >= sideMinW:
		g.showSide, g.showMain = true, true
		g.sideW = min(max(m.w/3+2, 24), 32)
		g.mainX = g.sideW + 1
		g.mainW = m.w - g.mainX
	case m.focus == focusSidebar:
		g.showSide = true
		g.sideW = m.w
	default:
		g.showMain = true
		g.mainW = m.w
	}
	// Below the messages: the status line, a rule, the composing bar when
	// answering or editing, and the input, which grows with its text. The
	// messages always keep at least one row.
	room := g.bodyH - 5
	if m.composing() && room >= 2 {
		g.barH = 1
		room--
	}
	g.inH = m.layoutInput(m.paneW(g), min(max(room, 1), maxInputRows))
	g.msgY, g.msgH = g.bodyY+2, g.bodyH-4-g.barH-g.inH
	g.barY = g.msgY + g.msgH + 2
	g.inY = g.barY + g.barH
	return g
}

// inputW is the width of the message input in a pane w cells wide.
func inputW(w int) int {
	inW := w - 1
	if w >= 34 {
		inW -= width(btnAttach) + 2
	}
	return inW
}

// layoutInput sizes the message input for a pane w cells wide and at most
// maxH rows tall, and returns how many rows it takes.
func (m *Model) layoutInput(w, maxH int) int {
	// One cell is kept free for the cursor at the end of a full line.
	if tw := max(inputW(w)-1, 3); m.inW != tw || m.input.MaxHeight != maxH {
		m.inW, m.input.MaxHeight = tw, maxH
		m.input.SetWidth(tw)
	}
	return min(max(m.input.Height(), 1), maxH)
}

// composing reports whether a message is being answered or edited.
func (m *Model) composing() bool { return m.replyTo != nil || m.editing != nil }

// View implements tea.Model.
func (m *Model) View() tea.View {
	v := tea.NewView(strings.Join(m.render(), "\n"))
	v.AltScreen = true
	// Clicks, wheel and drags always; plain pointer movement only while a
	// menu or dialog is open (hover highlight), to avoid a redraw per cell
	// the pointer crosses the rest of the time.
	v.MouseMode = tea.MouseModeCellMotion
	if m.menu != nil || m.dialog != nil {
		v.MouseMode = tea.MouseModeAllMotion
	}
	v.ReportFocus = true // to know whether the user is looking (see ring)
	v.WindowTitle = "termchat"
	if n := m.unreadTotal(); n > 0 && m.screen == screenMain {
		v.WindowTitle = fmt.Sprintf("(%d) termchat", n)
	}
	return v
}

// render draws the whole screen as m.h lines and records the clickable
// regions of everything it draws.
func (m *Model) render() []string {
	m.regions = m.regions[:0]
	m.stale = false
	if m.w <= 0 || m.h <= 0 {
		return nil
	}
	lines := make([]string, m.h)
	switch {
	case m.w < minW || m.h < minH:
		lines[0] = stDim.Render(trunc("ventana muy pequeña", m.w))
	case m.screen == screenLogin:
		m.renderLogin(lines)
	default:
		m.renderMain(lines)
	}
	if m.w >= minW && m.h >= minH {
		if m.dialog != nil {
			m.renderDialog(lines)
		}
		if m.menu != nil {
			m.renderMenu(lines)
		}
	}
	for i, l := range lines {
		if width(l) > m.w {
			lines[i] = ansi.Truncate(l, m.w, "") + "\x1b[0m"
		}
	}
	return lines
}

func (m *Model) renderMain(lines []string) {
	g := m.geom()
	lines[0] = m.topBar()
	lines[m.h-1] = stDim.Render(trunc(" "+m.helpText(), m.w))

	var side, main []string
	if g.showSide {
		side = m.renderSidebar(g)
	}
	if g.showMain {
		main = m.renderPane(g)
	}
	sep := stDim.Render("│")
	for i := 0; i < g.bodyH; i++ {
		switch {
		case g.showSide && g.showMain:
			lines[g.bodyY+i] = side[i] + sep + main[i]
		case g.showSide:
			lines[g.bodyY+i] = side[i]
		default:
			lines[g.bodyY+i] = main[i]
		}
	}
}

func (m *Model) topBar() string {
	name := clean(m.me.Name, false)
	if name == "" {
		name = "…"
	}
	if m.me.Admin {
		name += " (admin)"
	}
	app := " termchat "
	user := trunc(name, max(m.w-width(app)-8, 4)) + " ▾"
	left := stBarBold.Render(app) + stBarDim.Render("· ") + stBar.Render(user)
	m.add(region{x: width(app) + 2, y: 0, w: width(user), h: 1, kind: rgTopUser})

	var dot, text string
	switch m.conn {
	case connOnline:
		dot, text = stBar.Foreground(cGreen).Render("●"), "en línea"
		if m.backend != nil {
			text += " · " + m.backend.Server()
		}
	case connConnecting:
		dot, text = stBar.Foreground(cAmber).Render("●"), "conectando…"
	default:
		dot, text = stBar.Foreground(cRed).Render("●"), "sin conexión, reintentando…"
	}
	room := m.w - width(left) - 3
	right := dot + stBar.Render(" ")
	if room >= 6 {
		right = dot + stBarDim.Render(" "+trunc(text, room)+" ")
	}
	gap := m.w - width(left) - width(right)
	return left + stBar.Render(spaces(gap)) + right
}

func (m *Model) helpText() string {
	const sel = "shift/option+arrastrar: seleccionar texto"
	switch {
	case m.menu != nil:
		return "↑↓ elegir · enter aceptar · esc cerrar"
	case m.dialog != nil:
		return "tab cambiar · ↑↓ mover · enter aceptar · esc cerrar"
	}
	common := "ctrl+x menú · ctrl+n nuevo · f1 ayuda · ctrl+f buscar · ctrl+o adjuntar · ctrl+g miembros · ctrl+c salir · " + sel
	switch m.focus {
	case focusSidebar:
		return "↑↓ chat · enter abrir · m menú · s silenciar · tab panel · " + common
	case focusMessages:
		return "↑↓ mensaje · enter menú/ver · r responder · e editar · c copiar · tab panel · " + common
	}
	if m.composing() {
		return "enter enviar · esc cancelar · alt+enter línea · tab panel · " + common
	}
	return "enter enviar · alt+enter línea · tab panel · " + common
}

// sideItem is one entry of the chat list: a one-row section header or a
// two-row chat. start is its first row within the whole list.
type sideItem struct {
	header string
	c      *conv
	start  int
	h      int
}

// sideItems lays the list out: GRUPOS and its chats, then DMS and its
// chats. An empty section has no header. It also returns the total height.
func (m *Model) sideItems() ([]sideItem, int) {
	var items []sideItem
	row := 0
	for _, sec := range []struct {
		title  string
		groups bool
	}{{"GRUPOS", true}, {"DMS", false}} {
		chats := m.section(sec.groups)
		if len(chats) == 0 {
			continue
		}
		items = append(items, sideItem{header: sec.title, start: row, h: 1})
		row++
		for _, c := range chats {
			items = append(items, sideItem{c: c, start: row, h: 2})
			row += 2
		}
	}
	return items, row
}

// sideListH is how many rows the chat list has.
func sideListH(g geom) int { return max(g.bodyH-2, 1) }

// sideClamp snaps a row offset to the start of an item (so no chat is ever
// cut in half) and keeps it inside the list.
func sideClamp(items []sideItem, total, listH, scroll int) int {
	// The furthest useful offset: the first item start from which the rest fits.
	maxScroll := 0
	for _, it := range items {
		maxScroll = it.start
		if total-it.start <= listH {
			break
		}
	}
	scroll = min(max(scroll, 0), maxScroll)
	snapped := 0
	for _, it := range items {
		if it.start <= scroll {
			snapped = it.start
		}
	}
	return snapped
}

// scrollSide moves the chat list by n items (headers count as one).
func (m *Model) scrollSide(n int) {
	g := m.geom()
	if !g.ok {
		return
	}
	items, total := m.sideItems()
	if len(items) == 0 {
		m.sideScroll = 0
		return
	}
	listH := sideListH(g)
	m.sideScroll = sideClamp(items, total, listH, m.sideScroll)
	at := 0
	for i, it := range items {
		if it.start <= m.sideScroll {
			at = i
		}
	}
	at = min(max(at+n, 0), len(items)-1)
	m.sideScroll = sideClamp(items, total, listH, items[at].start)
}

// renderSidebar draws the chat list: section headers and one two-line row
// per chat, then a status line and the [+ nuevo] button.
func (m *Model) renderSidebar(g geom) []string {
	w := g.sideW
	out := make([]string, g.bodyH)
	for i := range out {
		out[i] = spaces(w)
	}
	m.add(region{x: 0, y: g.bodyY, w: w, h: g.bodyH, kind: rgSidebar})
	items, total := m.sideItems()
	listH := min(sideListH(g), g.bodyH-2)
	m.sideScroll = sideClamp(items, total, listH, m.sideScroll)
	above, below := 0, 0
	for _, it := range items {
		y := it.start - m.sideScroll
		switch {
		case y < 0:
			if it.c != nil {
				above++
			}
		case y+it.h > listH:
			if it.c != nil {
				below++
			}
		case it.c == nil:
			// Headers are not clickable: no region, clicks reach rgSidebar.
			out[y] = stSection.Render(fit(" "+it.header, w))
		default:
			out[y], out[y+1] = m.chatRow(it.c, w)
			m.add(region{x: 0, y: g.bodyY + y, w: w, h: 2, kind: rgSideConv, id: it.c.ID})
		}
	}
	// How many chats are hidden above and below, on the line over the button.
	hint := ""
	switch {
	case len(items) == 0 && m.conn == connOnline:
		hint = "Sin chats todavía"
	case above > 0 && below > 0:
		hint = fmt.Sprintf("↑ %d más · ↓ %d más", above, below)
	case above > 0:
		hint = fmt.Sprintf("↑ %d más", above)
	case below > 0:
		hint = fmt.Sprintf("↓ %d más", below)
	}
	out[g.bodyH-2] = stDim.Render(fit(" "+trunc(hint, w-2), w))
	label := " " + btnNew
	if m.focus == focusSidebar && m.sideSel == sideNew {
		out[g.bodyH-1] = stSelect.Render(fit(label, w))
	} else {
		out[g.bodyH-1] = stButton.Render(label) + spaces(w-width(label))
	}
	m.add(region{x: 0, y: g.bodyY + g.bodyH - 1, w: min(w, width(label)+1), h: 1, kind: rgSideNew})
	return out
}

// listStamp is the short time of a chat's last message: the hour today,
// the date before.
func (m *Model) listStamp(at int64) string {
	t := time.UnixMilli(at).In(m.now().Location())
	y1, m1, d1 := t.Date()
	y2, m2, d2 := m.now().Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return t.Format("15:04")
	}
	return t.Format("02/01")
}

// preview is the one-line summary of a chat's last message.
func (m *Model) preview(c *conv) string {
	if names := m.typingNames(c); len(names) > 0 {
		if isGroup(c) {
			return names[0] + " está escribiendo…"
		}
		return "escribiendo…"
	}
	last := c.Last
	if last == nil {
		return "Sin mensajes todavía"
	}
	text := flat(last.Text)
	if last.File != nil {
		text = fileMark(last.File.Name) + " " + clean(last.File.Name, false)
	}
	switch {
	case last.From == m.me.ID:
		return "Tú: " + text
	case isGroup(c):
		return clean(last.FromName, false) + ": " + text
	}
	return text
}

// chatRow renders the two lines of a chat: mark, name and time; then the
// preview and the unread badge.
func (m *Model) chatRow(c *conv, w int) (string, string) {
	stamp := ""
	if c.Last != nil {
		stamp = m.listStamp(c.Last.At)
	}
	badge := ""
	if c.Unread > 99 {
		badge = "99+"
	} else if c.Unread > 0 {
		badge = strconv.Itoa(c.Unread)
	}
	// " m name… [ø] hh:mm " and "   preview… [n] ".
	muted := ""
	if c.Muted {
		muted = markMuted
	}
	nameW := w - 4
	if stamp != "" {
		nameW -= width(stamp) + 1
	}
	if muted != "" {
		nameW -= width(muted) + 1
	}
	if nameW < 4 && stamp != "" { // too narrow for all: the time goes first
		nameW += width(stamp) + 1
		stamp = ""
	}
	if nameW < 4 && muted != "" {
		muted, nameW = "", w-4
	}
	prevW := w - 4
	if badge != "" {
		prevW -= width(badge) + 3
	}
	mark := m.convMark(c)
	gone := c.Kind == proto.KindDM && m.users[c.Peer].Disabled
	title := m.convName(c)
	if gone {
		title += " (desactivada)"
	}
	name := fit(trunc(title, nameW), nameW)
	prev := fit(trunc(m.preview(c), prevW), prevW)

	hi, selected := stCurrent, m.focus == focusSidebar && m.sideSel == c.ID
	if selected {
		hi = stSelect
	}
	if selected || c.ID == m.current {
		l1 := " " + mark + " " + name
		if muted != "" {
			l1 += " " + muted
		}
		if stamp != "" {
			l1 += " " + stamp
		}
		l2 := "   " + prev
		if badge != "" {
			l2 += " (" + badge + ")"
		}
		return hi.Render(fit(l1+" ", w)), hi.Bold(false).Render(fit(l2+" ", w))
	}

	// Groups in the accent tone, marker included; people in the normal
	// colour with their presence dot.
	stName := stBold
	switch {
	case isGroup(c):
		mark, stName = stGroup.Render(mark), stGroup
	case gone:
		mark, stName = stDim.Render(mark), stDim
	case m.users[c.Peer].Online:
		mark = stOnline.Render(mark)
	default:
		mark = stDim.Render(mark)
	}
	// A muted chat still counts what is unread, without calling attention.
	stStamp, stCount := stDim, stBadge
	switch {
	case c.Muted:
		stCount = stBadgeMuted
	case c.Unread > 0:
		stStamp = stOnline
	}
	l1 := " " + mark + " " + stName.Render(name)
	if muted != "" {
		l1 += " " + stDim.Render(muted)
	}
	if stamp != "" {
		l1 += " " + stStamp.Render(stamp)
	}
	l2 := "   " + stDim.Render(prev)
	if badge != "" {
		l2 += " " + stCount.Render(" "+badge+" ")
	}
	return fit(l1+" ", w), fit(l2+" ", w)
}

// renderPane draws the conversation: header, messages, typing line, input.
func (m *Model) renderPane(g geom) []string {
	w, x := g.mainW, g.mainX
	out := make([]string, g.bodyH)
	rule := stDim.Render(strings.Repeat("─", w))
	c := m.cur()

	// Header.
	head := ""
	left := 1
	if !g.showSide {
		head = " " + stButton.Render(btnSide)
		m.add(region{x: x, y: g.bodyY, w: width(btnSide) + 2, h: 1, kind: rgSideToggle})
		left += width(btnSide) + 1
	}
	if c != nil {
		// Buttons on the right, as many as fit: [buscar] [archivos].
		var btns []string
		var kinds []regionKind
		if w >= 46 {
			btns, kinds = append(btns, btnSearch), append(kinds, rgSearchBtn)
		}
		if w >= 34 {
			btns, kinds = append(btns, btnFiles), append(kinds, rgFilesBtn)
		}
		btnW := 0
		for _, b := range btns {
			btnW += width(b) + 1
		}
		titleW := w - left - 1
		if btnW > 0 {
			titleW -= btnW + 1
		}
		title := m.convName(c)
		info := " · " + m.convInfo(c)
		if c.Muted {
			info += " · silenciado"
		}
		if width(title)+width(info) > titleW {
			info = " · " + m.convInfo(c)
		}
		if width(title)+width(info) > titleW {
			info = ""
		}
		title = trunc(title, titleW)
		head += " " + stBold.Render(title) + stDim.Render(info)
		m.add(region{x: x + left, y: g.bodyY, w: max(width(title)+width(info), 1), h: 1, kind: rgHeader})
		if btnW > 0 {
			head += spaces(w - width(head) - btnW)
			bx := x + w - btnW
			for i, b := range btns {
				head += stButton.Render(b) + " "
				m.add(region{x: bx, y: g.bodyY, w: width(b), h: 1, kind: kinds[i]})
				bx += width(b) + 1
			}
		}
	}
	out[0] = fit(head, w)
	out[1] = rule

	// Messages.
	m.add(region{x: x, y: g.msgY, w: w, h: g.msgH, kind: rgMsgArea})
	body := m.renderMessages(g, c)
	copy(out[2:], body)

	// Typing / notice line.
	out[2+g.msgH] = fit(m.statusLine(c, w), w)
	out[3+g.msgH] = rule

	// What is being answered or edited.
	if g.barH > 0 {
		out[g.barY-g.bodyY] = m.composeBar(g, w)
	}

	// Input rows: the text, with [adjuntar] next to its last row.
	inW := inputW(w)
	rows := strings.Split(m.input.View(), "\n")
	m.add(region{x: x, y: g.inY, w: inW + 1, h: g.inH, kind: rgInput})
	for i := 0; i < g.inH; i++ {
		l := ""
		if i < len(rows) {
			l = rows[i]
		}
		row := " " + fit(l, inW)
		if i == g.inH-1 && w >= 34 {
			row += " " + stButton.Render(btnAttach) + " "
			m.add(region{x: x + inW + 2, y: g.inY + i, w: width(btnAttach), h: 1, kind: rgAttachBtn})
		}
		out[g.inY-g.bodyY+i] = fit(row, w)
	}
	return out
}

// composeBar is the row above the input that says which message is being
// answered or edited, with a button to cancel.
func (m *Model) composeBar(g geom, w int) string {
	label, text := "", ""
	switch {
	case m.editing != nil:
		label, text = "Editando tu mensaje", snippet(*m.editing)
	case m.replyTo != nil:
		who := clean(m.replyTo.FromName, false)
		if m.replyTo.From == m.me.ID {
			who = "ti"
		}
		label, text = "Respondiendo a "+who, snippet(*m.replyTo)
	}
	room := w - 3 - width(btnCancel) - 2
	label = trunc(label, room)
	if rest := room - width(label) - 3; rest >= 4 && text != "" {
		text = " · " + trunc(text, rest)
	} else {
		text = ""
	}
	left := " " + stAccent.Render("▎ ") + stBold.Render(label) + stDim.Render(text)
	m.add(region{x: g.mainX + w - width(btnCancel) - 1, y: g.barY, w: width(btnCancel), h: 1, kind: rgComposeCancel})
	return fit(left, w-width(btnCancel)-1) + stButton.Render(btnCancel) + " "
}

func (m *Model) convInfo(c *conv) string {
	if c.Kind == proto.KindDM {
		switch u := m.users[c.Peer]; {
		case u.Disabled:
			return "cuenta desactivada"
		case u.Online:
			return "en línea"
		}
		return "desconectado"
	}
	if c.Members == 1 {
		return "1 miembro"
	}
	return fmt.Sprintf("%d miembros", c.Members)
}

func (m *Model) statusLine(c *conv, w int) string {
	if m.notice != "" && m.now().Sub(m.noticeAt) < noticeShown {
		st := stDim
		if m.noticeWarn {
			st = stWarn
		}
		return " " + st.Render(trunc(m.notice, w-2))
	}
	if m.conn == connOffline && m.connErr != "" {
		return " " + stWarn.Render(trunc(m.connErr, w-2))
	}
	if c == nil {
		return ""
	}
	names := m.typingNames(c)
	text := ""
	switch len(names) {
	case 0:
		return ""
	case 1:
		text = names[0] + " está escribiendo…"
	case 2:
		text = names[0] + " y " + names[1] + " están escribiendo…"
	default:
		text = "varias personas están escribiendo…"
	}
	return " " + stDim.Italic(true).Render(trunc(text, w-2))
}

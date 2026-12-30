package ui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/eddyv73/termchat/internal/proto"
)

type dlgKind int

const (
	dlgChoice dlgKind = iota
	dlgGroup
	dlgDM
	dlgAttach
	dlgMembers
	dlgInviteUser
	dlgPickGroup
	dlgFiles
	dlgCode
	dlgConfirm
	dlgTrust
	dlgHelp
	dlgImage
	dlgPassword
	dlgSessions
	dlgUsers
	dlgTempPassword
	dlgRename
	dlgSearch
)

type dlgFocus int

const (
	dfInput dlgFocus = iota
	dfList
	dfButtons
)

type dlgItem struct {
	id      int64
	label   string
	hint    string // dim text on the right
	dot     int    // 0 none, 1 online, 2 offline
	checked bool
	dim     bool                   // shown faded (a disabled account)
	act     func(m *Model) tea.Cmd // optional: what Enter/click does on this item
	// rich, when set, draws the label itself in exactly w cells over st
	// (search results highlight their match).
	rich func(w int, st lipgloss.Style) string
}

type dlgButton struct {
	label string
	act   func(m *Model) tea.Cmd
}

// dlgField is one labelled input of a form dialog.
type dlgField struct {
	label string
	input textinput.Model
}

// dialog is the one modal used for every panel: optional text, optional
// text input (or a form of several), optional (multi-select) list, optional
// buttons.
type dialog struct {
	kind  dlgKind
	title string
	text  []string
	conv  int64
	ref   string // request whose reply belongs to this dialog
	err   string
	busy  string
	note  string // result of the last action, shown where errors go

	// parent is the dialog this one was opened from: closing returns to it.
	parent *dialog
	// sticky dialogs ignore clicks outside them; locked ones cannot be
	// dismissed at all (only their buttons act).
	sticky, locked bool
	// wide dialogs use more of a large window (search results).
	wide bool

	hasInput   bool
	input      textinput.Model
	inputLabel string
	// Members panel: the last list received and who administers the group.
	members []proto.User
	admins  map[int64]bool

	// fields replaces the single input with a form: one row per field.
	fields []dlgField
	field  int

	hasList   bool
	listTitle string
	emptyText string
	items     []dlgItem
	multi     bool
	sel       int
	hover     int
	scroll    int
	listH     int // visible rows, set when rendering

	buttons []dlgButton
	btn     int
	focus   dlgFocus
	// hotkeys act anywhere in the dialog except while typing in its input.
	hotkeys map[string]func(m *Model) tea.Cmd
	// keys act anywhere in the dialog, also while typing.
	keys   map[string]func(m *Model) tea.Cmd
	img    *imageView   // image preview popup
	search *searchState // search dialog

	onSubmit func(m *Model, d *dialog) tea.Cmd               // Enter in the input
	onPick   func(m *Model, d *dialog, it dlgItem) tea.Cmd   // Enter/click on an item
	onMenu   func(m *Model, d *dialog, it dlgItem, x, y int) // right click / menu key
}

// closeDialog closes the open dialog, going back to the one it was opened
// from when there is one.
func closeDialog(m *Model) tea.Cmd {
	if m.dialog == nil {
		return nil
	}
	m.dialog = m.dialog.parent
	return m.dialog.focusCmd()
}

// in is the text input that has (or would get) the focus.
func (d *dialog) in() *textinput.Model {
	if len(d.fields) > 0 {
		return &d.fields[min(max(d.field, 0), len(d.fields)-1)].input
	}
	return &d.input
}

// focusCmd makes the inputs match the dialog's focus.
func (d *dialog) focusCmd() tea.Cmd {
	if d == nil {
		return nil
	}
	return d.setFocus(d.focus)
}

// find returns the first dialog of a kind among d and the ones under it.
func (d *dialog) find(kind dlgKind) *dialog {
	for ; d != nil; d = d.parent {
		if d.kind == kind {
			return d
		}
	}
	return nil
}

// byRef returns the dialog waiting for the reply to ref.
func (d *dialog) byRef(ref string) *dialog {
	for ; d != nil && ref != ""; d = d.parent {
		if d.ref == ref {
			return d
		}
	}
	return nil
}

func newInput(placeholder string) textinput.Model {
	in := textinput.New()
	in.Prompt = "› "
	in.Placeholder = placeholder
	in.Focus()
	return in
}

// start picks the initial focus.
func (d *dialog) start() *dialog {
	d.hover = -1
	switch {
	case d.hasInput:
		d.focus = dfInput
	case d.hasList:
		d.focus = dfList
	default:
		d.focus = dfButtons
	}
	return d
}

func (d *dialog) sections() []dlgFocus {
	var s []dlgFocus
	if d.hasInput {
		s = append(s, dfInput)
	}
	if d.hasList && len(d.items) > 0 {
		s = append(s, dfList)
	}
	if len(d.buttons) > 0 {
		s = append(s, dfButtons)
	}
	return s
}

func (d *dialog) setFocus(f dlgFocus) tea.Cmd {
	d.focus = f
	if !d.hasInput {
		return nil
	}
	d.input.Blur()
	for i := range d.fields {
		d.fields[i].input.Blur()
	}
	if f == dfInput {
		return d.in().Focus()
	}
	return nil
}

// setField focuses field i of a form.
func (d *dialog) setField(i int) tea.Cmd {
	d.field = min(max(i, 0), max(len(d.fields)-1, 0))
	return d.setFocus(dfInput)
}

func (d *dialog) cycle(step int) tea.Cmd {
	s := d.sections()
	if len(s) == 0 {
		return nil
	}
	at := 0
	for i, f := range s {
		if f == d.focus {
			at = i
		}
	}
	// A form is walked field by field before leaving it.
	if n := len(d.fields); n > 0 && d.focus == dfInput && d.field+step >= 0 && d.field+step < n {
		return d.setField(d.field + step)
	}
	next := s[(at+step+len(s))%len(s)]
	if next == dfInput && len(d.fields) > 0 {
		d.field = 0
		if step < 0 {
			d.field = len(d.fields) - 1
		}
	}
	return d.setFocus(next)
}

func (d *dialog) scrollBy(n int) {
	d.scroll += n // clamped when rendering
}

func (d *dialog) move(n int) {
	if len(d.items) == 0 {
		return
	}
	d.sel = min(max(d.sel+n, 0), len(d.items)-1)
	h := max(d.listH, 1)
	if d.sel < d.scroll {
		d.scroll = d.sel
	}
	if d.sel >= d.scroll+h {
		d.scroll = d.sel - h + 1
	}
}

func (d *dialog) checkedIDs() []int64 {
	var ids []int64
	for _, it := range d.items {
		if it.checked {
			ids = append(ids, it.id)
		}
	}
	return ids
}

func (d *dialog) setPresence(user int64, online bool) {
	if d.parent != nil {
		d.parent.setPresence(user, online)
	}
	for i := range d.items {
		if d.items[i].id == user && d.items[i].dot != 0 {
			d.items[i].dot = 2
			if online {
				d.items[i].dot = 1
			}
		}
	}
}

// pick runs the action of the selected item.
func (m *Model) dialogPick() tea.Cmd {
	d := m.dialog
	if d.sel < 0 || d.sel >= len(d.items) {
		return nil
	}
	it := d.items[d.sel]
	switch {
	case d.multi:
		d.items[d.sel].checked = !it.checked
	case it.act != nil:
		return it.act(m)
	case d.onPick != nil:
		return d.onPick(m, d, it)
	}
	return nil
}

func (m *Model) dialogItemMenu(x, y int) {
	d := m.dialog
	if d.onMenu == nil || d.sel < 0 || d.sel >= len(d.items) {
		return
	}
	d.onMenu(m, d, d.items[d.sel], x, y)
}

func (m *Model) dialogKey(msg tea.KeyPressMsg) tea.Cmd {
	d := m.dialog
	key := msg.String()
	switch key {
	case "esc":
		if d.locked {
			return nil
		}
		return closeDialog(m)
	case "tab":
		return d.cycle(1)
	case "shift+tab":
		return d.cycle(-1)
	}
	if act := d.keys[key]; act != nil {
		return act(m)
	}
	if act := d.hotkeys[key]; act != nil && d.focus != dfInput {
		return act(m)
	}
	switch d.focus {
	case dfInput:
		switch key {
		case "enter":
			if d.field < len(d.fields)-1 {
				return d.setField(d.field + 1)
			}
			if d.onSubmit != nil {
				return d.onSubmit(m, d)
			}
			return d.cycle(1)
		case "down":
			switch {
			case d.field < len(d.fields)-1:
				return d.setField(d.field + 1)
			case d.hasList && len(d.items) > 0:
				return d.setFocus(dfList)
			case len(d.fields) > 0 && len(d.buttons) > 0:
				return d.setFocus(dfButtons)
			}
			return nil
		case "up":
			if len(d.fields) > 0 {
				return d.setField(d.field - 1)
			}
		}
		d.err, d.note = "", ""
		var cmd tea.Cmd
		in := d.in()
		*in, cmd = in.Update(msg)
		return cmd
	case dfList:
		switch key {
		case "up", "k":
			if d.sel == 0 && d.hasInput {
				return d.setFocus(dfInput)
			}
			d.move(-1)
		case "down", "j":
			if d.sel == len(d.items)-1 && len(d.buttons) > 0 {
				return d.setFocus(dfButtons)
			}
			d.move(1)
		case "pgup":
			d.move(-max(d.listH, 1))
		case "pgdown":
			d.move(max(d.listH, 1))
		case "home":
			d.move(-len(d.items))
		case "end":
			d.move(len(d.items))
		case "enter", "space", " ":
			return m.dialogPick()
		case "m", "ctrl+x":
			x, y := m.w/2, m.h/2
			if r, ok := m.find(rgDlgItem, 0, d.sel); ok {
				x, y = r.x+4, r.y+1
			}
			m.dialogItemMenu(x, y)
		}
	case dfButtons:
		switch key {
		case "left", "h":
			d.btn = max(d.btn-1, 0)
		case "right", "l":
			d.btn = min(d.btn+1, len(d.buttons)-1)
		case "up":
			if d.hasList && len(d.items) > 0 {
				return d.setFocus(dfList)
			}
			if d.hasInput {
				return d.setFocus(dfInput)
			}
		case "enter", "space", " ":
			if d.btn < len(d.buttons) {
				return d.buttons[d.btn].act(m)
			}
		}
	}
	return nil
}

func (m *Model) dialogClick(r region, right bool, x, y int) tea.Cmd {
	d := m.dialog
	switch r.kind {
	case rgBackdrop, rgNone:
		if d.sticky || d.locked {
			return nil
		}
		return closeDialog(m)
	case rgDlgInput:
		if len(d.fields) > 0 {
			return d.setField(r.idx)
		}
		return d.setFocus(dfInput)
	case rgDlgItem:
		if r.idx >= len(d.items) {
			return nil
		}
		cmd := d.setFocus(dfList)
		d.sel = r.idx
		if right {
			m.dialogItemMenu(x, y)
			return cmd
		}
		return tea.Batch(cmd, m.dialogPick())
	case rgDlgButton:
		if right || r.idx >= len(d.buttons) {
			return nil
		}
		d.btn = r.idx
		d.setFocus(dfButtons)
		return d.buttons[r.idx].act(m)
	}
	return nil
}

// renderDialog draws the dialog centered over lines and records its regions.
func (m *Model) renderDialog(lines []string) {
	d := m.dialog
	maxW := m.w
	if m.w > 24 {
		maxW = m.w - 2
	}
	dw := min(maxW, 62)
	if d.wide {
		dw = min(maxW, 96)
	}
	var pic []string
	if d.img != nil {
		dw, pic = m.imageRows(d, maxW)
	}
	iw := dw - 4
	type row struct {
		s    string
		kind regionKind
		idx  int
	}
	var rows []row
	plain := func(s string) { rows = append(rows, row{s: stPanel.Render(fit(s, iw))}) }
	dim := func(s string) { rows = append(rows, row{s: stPanelDim.Render(fit(s, iw))}) }

	for _, t := range d.text {
		for _, l := range wrap(t, iw) {
			plain(l)
		}
	}
	for _, l := range pic {
		rows = append(rows, row{s: l})
	}
	switch {
	case len(d.fields) > 0:
		// A form: "label › value", one row per field, like the login.
		labelW := 0
		for _, f := range d.fields {
			labelW = max(labelW, width(f.label)+1)
		}
		labelW = min(labelW, max(iw/3, 2))
		for i := range d.fields {
			f := &d.fields[i]
			mark, st := "  ", stPanelDim
			if d.focus == dfInput && d.field == i {
				mark, st = "› ", stPanel.Bold(true)
			}
			f.input.SetWidth(max(iw-labelW-2-1, 1))
			label := st.Render(fit(trunc(f.label, labelW-1), labelW) + mark)
			rows = append(rows, row{s: label + stPanel.Render(fit(f.input.View(), iw-labelW-2)), kind: rgDlgInput, idx: i})
		}
	case d.hasInput:
		if d.inputLabel != "" {
			dim(d.inputLabel)
		}
		d.input.SetWidth(max(iw-width(d.input.Prompt)-1, 1))
		rows = append(rows, row{s: stPanel.Render(fit(d.input.View(), iw)), kind: rgDlgInput})
	}

	if d.hasList {
		fixed := len(rows) + 2 // borders
		if d.listTitle != "" {
			fixed++
		}
		if d.err != "" || d.busy != "" || d.note != "" {
			fixed++
		}
		if len(d.buttons) > 0 {
			fixed += 2
		}
		d.listH = min(max(len(d.items), 1), max(m.h-fixed, 1))
		d.scroll = min(max(d.scroll, 0), max(len(d.items)-d.listH, 0))
		if d.listTitle != "" {
			title := d.listTitle
			if len(d.items) > d.listH {
				title += fmt.Sprintf(" (%d–%d de %d)", d.scroll+1, d.scroll+d.listH, len(d.items))
			}
			dim(title)
		}
		if len(d.items) == 0 {
			dim(d.emptyText)
		}
		for i := d.scroll; i < min(d.scroll+d.listH, len(d.items)); i++ {
			rows = append(rows, row{s: d.itemRow(i, iw), kind: rgDlgItem, idx: i})
		}
	}
	switch {
	case d.err != "":
		rows = append(rows, row{s: stPanel.Foreground(cAmber).Render(fit(trunc(d.err, iw), iw))})
	case d.busy != "":
		dim(d.busy)
	case d.note != "":
		rows = append(rows, row{s: stPanel.Foreground(cGreen).Render(fit(trunc(d.note, iw), iw))})
	}

	btnRow := -1
	if len(d.buttons) > 0 {
		plain("")
		btnRow = len(rows)
		rows = append(rows, row{})
	}

	// Too tall for the window: the explanatory rows at the top go first, so
	// the input, the list and the buttons stay reachable.
	if over := len(rows) + 2 - m.h; over > 0 {
		rows = rows[over:]
		btnRow -= over
	}
	bh := len(rows) + 2
	x := max((m.w-dw)/2, 0)
	y := max((m.h-bh)/2, 0)
	m.add(region{x: 0, y: 0, w: m.w, h: m.h, kind: rgBackdrop, id: 1})
	m.add(region{x: x, y: y, w: dw, h: bh, kind: rgDialog})
	if d.hasList {
		m.add(region{x: x, y: y, w: dw, h: bh, kind: rgDlgList})
	}

	if btnRow >= 0 {
		var b strings.Builder
		used := 0
		for i, btn := range d.buttons {
			label := "[ " + btn.label + " ]"
			if used+width(label) > iw {
				break
			}
			st := stPanel.Foreground(cBlue).Bold(true)
			if d.focus == dfButtons && d.btn == i {
				st = stPanelHi
			}
			b.WriteString(st.Render(label))
			m.add(region{x: x + 2 + used, y: y + 1 + btnRow, w: width(label), h: 1, kind: rgDlgButton, idx: i})
			used += width(label)
			if i < len(d.buttons)-1 && used+2 <= iw {
				b.WriteString(stPanel.Render("  "))
				used += 2
			}
		}
		rows[btnRow].s = b.String() + stPanel.Render(spaces(iw-used))
	}

	title := " " + trunc(d.title, iw) + " "
	edge := stPanelDim.Render
	box := make([]string, 0, bh)
	box = append(box, edge("╭─")+stPanel.Bold(true).Render(title)+edge(strings.Repeat("─", max(dw-3-width(title), 0))+"╮"))
	for i, r := range rows {
		box = append(box, edge("│")+stPanel.Render(" ")+r.s+stPanel.Render(" ")+edge("│"))
		if r.kind != rgNone {
			m.add(region{x: x + 1, y: y + 1 + i, w: dw - 2, h: 1, kind: r.kind, idx: r.idx})
		}
	}
	box = append(box, edge("╰"+strings.Repeat("─", dw-2)+"╯"))
	overlay(lines, box, x, y)
}

func (d *dialog) itemRow(i, iw int) string {
	it := d.items[i]
	st, stD := stPanel, stPanelDim
	selected := d.focus == dfList && d.sel == i
	switch {
	case selected:
		st, stD = stPanelHi, stPanelHi
	case d.hover == i:
		st, stD = stPanel.Background(cGray), stPanelDim.Background(cGray)
	}
	stL := st
	if it.dim && !selected {
		stL = stD
	}
	lead := " "
	if d.multi {
		lead = " [ ] "
		if it.checked {
			lead = " [x] "
		}
	}
	dot := ""
	switch it.dot {
	case 1:
		if selected {
			dot = st.Render("● ")
		} else {
			dot = st.Foreground(cGreen).Render("● ")
		}
	case 2:
		dot = stD.Render("○ ")
	}
	hint := ""
	if it.hint != "" {
		hint = " " + it.hint + " "
	}
	if it.rich != nil && width(hint) > iw/2 {
		hint = " " + trunc(it.hint, max(iw/2-2, 1)) + " " // the text matters more
	}
	labelW := iw - width(lead) - width(dot) - width(hint)
	if labelW < 4 {
		hint = ""
		labelW = iw - width(lead) - width(dot)
	}
	label := stL.Render(fit(trunc(it.label, labelW), labelW))
	if it.rich != nil {
		label = it.rich(labelW, stL)
	}
	return st.Render(lead) + dot + label + stD.Render(hint)
}

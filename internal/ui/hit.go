package ui

import (
	tea "charm.land/bubbletea/v2"
)

// regionKind says what a rectangle of the screen is.
type regionKind int

const (
	rgNone regionKind = iota
	rgTopUser
	rgSidebar
	rgSideConv
	rgSideNew
	rgSideToggle
	rgHeader
	rgFilesBtn
	rgSearchBtn
	rgMsgArea
	rgMsg
	rgFileRow
	rgQuote // the quoted message inside an answer
	rgInput
	rgAttachBtn
	rgComposeCancel // [x] of the "respondiendo / editando" bar
	rgLoginField
	rgLoginSubmit
	rgLoginToggle
	rgBackdrop // everything behind a dialog or a menu
	rgDialog
	rgDlgInput
	rgDlgList
	rgDlgItem
	rgDlgButton
	rgMenu
	rgMenuItem
)

// region is a rectangle recorded while rendering. Hit-testing only ever
// looks at these, so what is clickable is exactly what was drawn.
type region struct {
	x, y, w, h int
	kind       regionKind
	id         int64
	idx        int
}

func (r region) contains(x, y int) bool {
	return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h
}

func (m *Model) add(r region) {
	if r.w > 0 && r.h > 0 {
		m.regions = append(m.regions, r)
	}
}

// fresh makes sure the regions match the current state. Bubble Tea renders
// after every update, so this only does work when driven directly (tests).
func (m *Model) fresh() {
	if m.stale || m.regions == nil {
		m.render()
	}
}

// hit returns the topmost region at x, y: regions drawn later are on top.
func (m *Model) hit(x, y int) region {
	m.fresh()
	return m.hitBelow(x, y, len(m.regions))
}

// hitBelow is hit restricted to the regions recorded before index n.
func (m *Model) hitBelow(x, y, n int) region {
	for i := min(n, len(m.regions)) - 1; i >= 0; i-- {
		if m.regions[i].contains(x, y) {
			return m.regions[i]
		}
	}
	return region{}
}

// find returns the first region of a kind matching id/idx (for placing
// keyboard-opened menus next to the selected item).
func (m *Model) find(kind regionKind, id int64, idx int) (region, bool) {
	m.fresh()
	for _, r := range m.regions {
		if r.kind == kind && r.id == id && r.idx == idx {
			return r, true
		}
	}
	return region{}, false
}

func (m *Model) onClick(msg tea.MouseClickMsg) tea.Cmd {
	if msg.Button != tea.MouseLeft && msg.Button != tea.MouseRight {
		return nil
	}
	right := msg.Button == tea.MouseRight
	r := m.hit(msg.X, msg.Y)

	if m.menu != nil {
		switch r.kind {
		case rgMenuItem:
			return m.runMenuItem(r.idx)
		case rgMenu:
			return nil
		}
		// Outside: close. A right click then opens the menu of whatever is
		// under the pointer, like a desktop would.
		start := m.menu.regionStart
		m.menu = nil
		if !right {
			return nil
		}
		r = m.hitBelow(msg.X, msg.Y, start)
	}

	if m.dialog != nil {
		return m.dialogClick(r, right, msg.X, msg.Y)
	}
	if m.screen == screenLogin {
		if right {
			return nil
		}
		return m.loginClick(r)
	}
	if right {
		return m.rightClick(r, msg.X, msg.Y)
	}
	return m.leftClick(r)
}

func (m *Model) leftClick(r region) tea.Cmd {
	switch r.kind {
	case rgTopUser:
		m.openAppMenu(r.x, r.y+1)
	case rgSideConv:
		return m.openConv(r.id)
	case rgSideNew:
		m.dialog = newChoiceDialog(m)
	case rgSidebar:
		return m.setFocus(focusSidebar)
	case rgSideToggle:
		return m.setFocus(focusSidebar)
	case rgHeader:
		return m.showMembers(m.current)
	case rgFilesBtn:
		m.showFiles(m.current)
	case rgSearchBtn:
		return m.showSearch(m.current)
	case rgComposeCancel:
		return m.cancelCompose()
	case rgQuote:
		if c := m.cur(); c != nil && r.idx < len(c.msgs) {
			c.sel = r.idx
			return m.jumpToQuoted(c.msgs[r.idx])
		}
	case rgAttachBtn:
		return m.showAttach()
	case rgInput:
		return m.setFocus(focusInput)
	case rgFileRow:
		if c := m.cur(); c != nil && r.idx < len(c.msgs) {
			c.sel = r.idx
			return m.openFile(c.msgs[r.idx])
		}
	case rgMsg:
		if c := m.cur(); c != nil && r.idx < len(c.msgs) {
			cmd := m.setFocus(focusMessages)
			c.sel = r.idx
			return cmd
		}
	case rgMsgArea:
		return m.setFocus(focusMessages)
	}
	return nil
}

func (m *Model) rightClick(r region, x, y int) tea.Cmd {
	switch r.kind {
	case rgMsg, rgFileRow, rgQuote:
		if c := m.cur(); c != nil && r.idx < len(c.msgs) {
			cmd := m.setFocus(focusMessages)
			c.sel = r.idx
			m.openMessageMenu(c, r.idx, x, y)
			return cmd
		}
	case rgSideConv:
		if m.focus == focusSidebar {
			m.sideSel = r.id
		}
		m.openConvMenu(r.id, x, y)
	case rgHeader:
		m.openConvMenu(m.current, x, y)
	case rgTopUser:
		m.openAppMenu(x, y)
	}
	return nil
}

func (m *Model) onWheel(msg tea.MouseWheelMsg) tea.Cmd {
	delta := 0
	switch msg.Button {
	case tea.MouseWheelUp:
		delta = -1
	case tea.MouseWheelDown:
		delta = 1
	default:
		return nil
	}
	if m.menu != nil {
		return nil
	}
	r := m.hit(msg.X, msg.Y)
	if m.dialog != nil {
		if r.kind != rgBackdrop && r.kind != rgNone {
			m.dialog.scrollBy(delta * 2)
		}
		return nil
	}
	switch r.kind {
	case rgSidebar, rgSideConv, rgSideNew:
		m.scrollSide(delta) // one chat (or header) per notch
	case rgMsgArea, rgMsg, rgFileRow, rgQuote:
		m.scrollMsgs(-delta * 3)
	}
	return nil
}

// onMotion highlights the menu item under the pointer.
func (m *Model) onMotion(msg tea.MouseMotionMsg) {
	switch {
	case m.menu != nil:
		if r := m.hit(msg.X, msg.Y); r.kind == rgMenuItem {
			m.menu.sel = r.idx
		}
	case m.dialog != nil:
		if r := m.hit(msg.X, msg.Y); r.kind == rgDlgItem {
			m.dialog.hover = r.idx
		} else {
			m.dialog.hover = -1
		}
	}
}

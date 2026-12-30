package ui

import (
	tea "charm.land/bubbletea/v2"
)

func (m *Model) onKey(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if m.menu != nil {
		return m.menuKey(msg)
	}
	if key == "ctrl+c" {
		m.quit = true
		return nil
	}
	if m.dialog != nil {
		return m.dialogKey(msg)
	}
	if m.screen == screenLogin {
		return m.loginKey(msg)
	}

	// Shortcuts that work from any panel.
	switch key {
	case "ctrl+q":
		m.quit = true
		return nil
	case "tab":
		return m.setFocus(map[focusArea]focusArea{focusSidebar: focusMessages, focusMessages: focusInput, focusInput: focusSidebar}[m.focus])
	case "shift+tab":
		return m.setFocus(map[focusArea]focusArea{focusSidebar: focusInput, focusMessages: focusSidebar, focusInput: focusMessages}[m.focus])
	case "ctrl+n":
		m.dialog = newChoiceDialog(m)
		return nil
	case "ctrl+o":
		return m.showAttach()
	case "ctrl+g":
		return m.showMembers(m.current)
	case "ctrl+l":
		m.showFiles(m.current)
		return nil
	case "ctrl+s":
		m.openAppMenu(1, 1)
		return nil
	case "ctrl+f":
		return m.showSearch(m.current)
	case "ctrl+e":
		return m.editLast()
	case "f3":
		return m.toggleMute(m.current)
	case "f1":
		m.dialog = helpDialog(m.opts.Version)
		return nil
	case "f2":
		m.muted = !m.muted
		if m.muted {
			m.say("Sonido de mensajes nuevos: apagado")
		} else {
			m.say("Sonido de mensajes nuevos: encendido")
		}
		return nil
	case "ctrl+x":
		m.contextMenu()
		return nil
	case "pgup":
		m.scrollMsgs(max(m.msgH()-1, 1))
		return nil
	case "pgdown":
		m.scrollMsgs(-max(m.msgH()-1, 1))
		return nil
	case "alt+up":
		return m.stepConv(-1)
	case "alt+down":
		return m.stepConv(1)
	}

	switch m.focus {
	case focusSidebar:
		return m.sidebarKey(key)
	case focusMessages:
		return m.messagesKey(key)
	}
	return m.inputKey(msg)
}

func (m *Model) inputKey(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "enter":
		m.sendInput()
		return nil
	case "up":
		if m.input.Value() == "" {
			return m.setFocus(focusMessages)
		}
	case "esc":
		return m.cancelCompose()
	}
	cmd := m.forwardToInput(msg)
	m.maybeTyping()
	return cmd
}

// sideTargets is what the sidebar selection can land on, in order.
func (m *Model) sideTargets() []int64 { return append(m.convOrder(), sideNew) }

func (m *Model) sidebarKey(key string) tea.Cmd {
	targets := m.sideTargets()
	at := 0
	for i, id := range targets {
		if id == m.sideSel {
			at = i
		}
	}
	switch key {
	case "up", "k":
		at = max(at-1, 0)
	case "down", "j":
		at = min(at+1, len(targets)-1)
	case "home":
		at = 0
	case "end":
		at = len(targets) - 1
	case "enter", "right", "l":
		if m.sideSel == sideNew {
			m.dialog = newChoiceDialog(m)
			return nil
		}
		return m.openConv(m.sideSel)
	case "m":
		m.contextMenu()
		return nil
	case "s":
		return m.toggleMute(m.sideSel)
	case "esc":
		return m.setFocus(focusInput)
	default:
		return nil
	}
	m.sideSel = targets[at]
	m.revealSide()
	return nil
}

// revealSide scrolls the chat list so the selected chat is fully visible,
// together with its section header when it is the first of its section.
func (m *Model) revealSide() {
	g := m.geom()
	if !g.ok {
		return
	}
	items, total := m.sideItems()
	listH := sideListH(g)
	m.sideScroll = sideClamp(items, total, listH, m.sideScroll)
	for i, it := range items {
		if it.c == nil || it.c.ID != m.sideSel {
			continue
		}
		top := it.start
		if i > 0 && items[i-1].c == nil {
			top = items[i-1].start
		}
		end := it.start + it.h
		switch {
		case top < m.sideScroll:
			m.sideScroll = top
		case end > m.sideScroll+listH:
			// The first item start from which the chat's last row fits.
			for _, s := range items {
				if end-s.start <= listH {
					m.sideScroll = s.start
					break
				}
			}
		}
	}
	m.sideScroll = sideClamp(items, total, listH, m.sideScroll)
}

func (m *Model) messagesKey(key string) tea.Cmd {
	c := m.cur()
	if key == "esc" {
		return m.setFocus(focusInput)
	}
	if c == nil || len(c.msgs) == 0 {
		return nil
	}
	if c.sel < 0 || c.sel >= len(c.msgs) {
		c.sel = len(c.msgs) - 1
	}
	switch key {
	case "up", "k":
		if c.sel == 0 {
			m.scrollMsgs(1 << 20) // already at the first one: reach the top, load older
			return nil
		}
		c.sel--
	case "down", "j":
		if c.sel == len(c.msgs)-1 {
			c.scroll = 0
			return nil
		}
		c.sel++
	case "home", "g":
		c.sel = 0
	case "end", "G":
		c.sel = len(c.msgs) - 1
		c.scroll = 0
	case "enter":
		if msg := c.msgs[c.sel]; msg.File != nil {
			return m.openFile(msg)
		}
		m.contextMenu()
		return nil
	case "m":
		m.contextMenu()
		return nil
	case "c":
		msg := c.msgs[c.sel]
		if msg.File != nil {
			return m.copyText(msg.File.Name)
		}
		return m.copyText(msg.Text)
	case "r":
		return m.startReply(c.msgs[c.sel])
	case "e":
		return m.startEdit(c.msgs[c.sel])
	case "o":
		if c.msgs[c.sel].Reply == nil {
			m.say("Ese mensaje no responde a otro.")
			return nil
		}
		return m.jumpToQuoted(c.msgs[c.sel])
	default:
		return nil
	}
	m.revealSel()
	return nil
}

// contextMenu opens, next to the selected item, the same menu a right click
// on it would.
func (m *Model) contextMenu() {
	g := m.geom()
	switch m.focus {
	case focusSidebar:
		if m.sideSel == sideNew || m.convs[m.sideSel] == nil {
			return
		}
		x, y := 3, g.bodyY+1
		if r, ok := m.find(rgSideConv, m.sideSel, 0); ok {
			x, y = r.x+3, r.y+1
		}
		m.openConvMenu(m.sideSel, x, y)
	case focusMessages:
		c := m.cur()
		if c == nil || c.sel < 0 || c.sel >= len(c.msgs) {
			return
		}
		m.revealSel()
		m.stale = true
		x, y := g.mainX+2, g.msgY
		if r, ok := m.find(rgMsg, 0, c.sel); ok {
			x, y = r.x+2, r.y+1
		}
		m.openMessageMenu(c, c.sel, x, y)
	default:
		if m.current != 0 {
			m.openConvMenu(m.current, g.mainX+2, g.bodyY+1)
		}
	}
}

// stepConv opens the previous or next conversation of the sidebar.
func (m *Model) stepConv(d int) tea.Cmd {
	order := m.convOrder()
	if len(order) == 0 {
		return nil
	}
	at := 0
	for i, id := range order {
		if id == m.current {
			at = i
		}
	}
	at = (at + d + len(order)) % len(order)
	focus := m.focus
	cmd := m.openConv(order[at])
	if focus != focusInput {
		m.setFocus(focus)
	}
	m.sideSel = order[at]
	m.revealSide()
	return cmd
}

package ui

import (
	"errors"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/client"
)

// Login form fields and the two controls after them.
const (
	lfServer = iota
	lfUser
	lfPass
	lfInvite
	lfSubmit
	lfToggle
)

var loginLabels = [4]string{"Servidor", "Usuario", "Contraseña", "Invitación"}

type loginState struct {
	fields   [4]textinput.Model
	focus    int
	register bool
	busy     bool
	err      string
}

func newLoginState(server string) loginState {
	var l loginState
	for i := range l.fields {
		in := textinput.New()
		in.Prompt = ""
		l.fields[i] = in
	}
	l.fields[lfServer].SetValue(server)
	l.fields[lfServer].Placeholder = client.DefaultServer
	l.fields[lfUser].CharLimit = 24
	l.fields[lfPass].EchoMode = textinput.EchoPassword
	l.fields[lfPass].EchoCharacter = '•'
	l.fields[lfInvite].Placeholder = "si el servidor la pide"
	l.focus = lfUser
	return l
}

// stops lists the focusable controls in order for the current mode.
func (l *loginState) stops() []int {
	if l.register {
		return []int{lfServer, lfUser, lfPass, lfInvite, lfSubmit, lfToggle}
	}
	return []int{lfServer, lfUser, lfPass, lfSubmit, lfToggle}
}

func (l *loginState) active() *textinput.Model {
	if l.focus < len(l.fields) {
		return &l.fields[l.focus]
	}
	return nil
}

func (l *loginState) focusCmd() tea.Cmd { return l.setFocus(l.focus) }

func (l *loginState) setFocus(f int) tea.Cmd {
	l.focus = f
	var cmd tea.Cmd
	for i := range l.fields {
		if i == f {
			cmd = l.fields[i].Focus()
		} else {
			l.fields[i].Blur()
		}
	}
	return cmd
}

func (l *loginState) step(d int) tea.Cmd {
	stops := l.stops()
	at := 0
	for i, s := range stops {
		if s == l.focus {
			at = i
		}
	}
	return l.setFocus(stops[(at+d+len(stops))%len(stops)])
}

func (l *loginState) toggle() tea.Cmd {
	l.register = !l.register
	l.err = ""
	if l.focus == lfInvite && !l.register {
		return l.setFocus(lfPass)
	}
	return nil
}

func (m *Model) loginKey(msg tea.KeyPressMsg) tea.Cmd {
	l := &m.login
	if l.busy {
		return nil
	}
	switch msg.String() {
	case "tab", "down":
		return l.step(1)
	case "shift+tab", "up":
		return l.step(-1)
	case "ctrl+r":
		return l.toggle()
	case "enter":
		if l.focus == lfToggle {
			return l.toggle()
		}
		return m.submitLogin()
	case "space", " ":
		if l.focus == lfToggle {
			return l.toggle()
		}
		if l.focus == lfSubmit {
			return m.submitLogin()
		}
	}
	if in := l.active(); in != nil {
		l.err = ""
		var cmd tea.Cmd
		*in, cmd = in.Update(msg)
		return cmd
	}
	return nil
}

func (m *Model) loginClick(r region) tea.Cmd {
	l := &m.login
	if l.busy {
		return nil
	}
	switch r.kind {
	case rgLoginField:
		return l.setFocus(r.idx)
	case rgLoginSubmit:
		l.setFocus(lfSubmit)
		return m.submitLogin()
	case rgLoginToggle:
		l.setFocus(lfToggle)
		return l.toggle()
	}
	return nil
}

// submitLogin validates the form and starts the login or registration.
func (m *Model) submitLogin() tea.Cmd {
	l := &m.login
	server := client.NormalizeServer(l.fields[lfServer].Value())
	user := strings.TrimSpace(l.fields[lfUser].Value())
	pass := l.fields[lfPass].Value()
	invite := strings.TrimSpace(l.fields[lfInvite].Value())
	switch {
	case user == "":
		l.err = "Escribe tu usuario."
		return l.setFocus(lfUser)
	case pass == "":
		l.err = "Escribe tu contraseña."
		return l.setFocus(lfPass)
	case l.register && len(pass) < 8:
		l.err = "La contraseña debe tener al menos 8 caracteres."
		return l.setFocus(lfPass)
	}
	l.fields[lfServer].SetValue(server)
	if m.backend != nil {
		m.backend.Close()
	}
	m.gen++
	m.backend = m.opts.Connect(server)
	l.busy, l.err = true, ""
	b, gen, register := m.backend, m.gen, l.register
	return func() tea.Msg {
		res := loginResultMsg{gen: gen}
		if register {
			res.resp, res.err = b.Register(user, pass, invite)
		} else {
			res.resp, res.err = b.Login(user, pass)
		}
		return res
	}
}

func (m *Model) onLoginResult(msg loginResultMsg) tea.Cmd {
	l := &m.login
	l.busy = false
	if msg.err != nil {
		var unk *client.UnknownCertError
		if errors.As(msg.err, &unk) {
			m.dialog = trustDialog(unk.Server, unk.Fingerprint, func(m *Model) tea.Cmd {
				m.dialog = nil
				if err := m.backend.Trust(unk.Fingerprint); err != nil {
					m.login.err = err.Error()
					return nil
				}
				return m.submitLogin()
			})
			return nil
		}
		l.err = errText(msg.err)
		return nil
	}
	typed := l.fields[lfPass].Value()
	l.fields[lfPass].Reset()
	l.fields[lfInvite].Reset()
	l.err = ""
	m.me = msg.resp.User
	if msg.resp.MustChangePassword {
		// Logged in with a temporary password: the main screen waits until
		// it is replaced. The connection is not opened before that.
		return m.setDialog(passwordDialog(m, true, typed))
	}
	return m.enterMain()
}

// enterMain shows the main screen and opens the connection.
func (m *Model) enterMain() tea.Cmd {
	me := m.me
	m.resetChat()
	m.me = me
	m.screen = screenMain
	m.startBackend()
	return m.setFocus(focusInput)
}

// renderLogin draws the login box centered and records its regions.
func (m *Model) renderLogin(lines []string) {
	l := &m.login
	dw := min(m.w, 56)
	if m.w > 24 {
		dw = min(m.w-2, 56)
	}
	iw := dw - 4
	labelW := 11
	if iw < 30 {
		labelW = 5
	}
	type row struct {
		s    string
		kind regionKind
		idx  int
		x, w int // region extent inside the row (w == 0: whole row)
		// A second control on the same row (the mode toggle).
		kind2  regionKind
		x2, w2 int
	}
	var rows []row
	sub := "Entra con tu cuenta"
	if l.register {
		sub = "Crea tu cuenta"
	}
	rows = append(rows, row{s: stPanelDim.Render(fit(sub, iw))})
	rows = append(rows, row{s: stPanel.Render(spaces(iw))})
	for i := range l.fields {
		if i == lfInvite && !l.register {
			continue
		}
		mark := "  "
		st := stPanelDim
		if l.focus == i {
			mark, st = "› ", stPanel.Bold(true)
		}
		in := &l.fields[i]
		in.SetWidth(max(iw-labelW-2-1, 1))
		label := st.Render(fit(trunc(loginLabels[i], labelW-1), labelW) + mark)
		rows = append(rows, row{s: label + stPanel.Render(fit(in.View(), iw-labelW-2)), kind: rgLoginField, idx: i})
	}
	switch {
	case l.err != "":
		for _, e := range wrap(l.err, iw) {
			rows = append(rows, row{s: stPanel.Foreground(cAmber).Render(fit(e, iw))})
		}
	case l.busy:
		rows = append(rows, row{s: stPanelDim.Render(fit("conectando…", iw))})
	default:
		rows = append(rows, row{s: stPanel.Render(spaces(iw))})
	}

	submit, toggle := "[ entrar ]", "[ crear una cuenta ]"
	if l.register {
		submit, toggle = "[ registrarme ]", "[ ya tengo cuenta ]"
	}
	btn := func(label string, focused bool) string {
		if focused {
			return stPanelHi.Render(label)
		}
		return stPanel.Foreground(cBlue).Bold(true).Render(label)
	}
	if width(submit)+2+width(toggle) <= iw {
		gap := iw - width(submit) - width(toggle)
		rows = append(rows, row{
			s:    btn(submit, l.focus == lfSubmit) + stPanel.Render(spaces(gap)) + btn(toggle, l.focus == lfToggle),
			kind: rgLoginSubmit, w: width(submit),
			kind2: rgLoginToggle, x2: iw - width(toggle), w2: width(toggle),
		})
	} else {
		rows = append(rows, row{s: btn(submit, l.focus == lfSubmit) + stPanel.Render(spaces(iw-width(submit))), kind: rgLoginSubmit, w: width(submit)})
		rows = append(rows, row{s: btn(trunc(toggle, iw), l.focus == lfToggle) + stPanel.Render(spaces(iw-min(width(toggle), iw))), kind: rgLoginToggle, w: min(width(toggle), iw)})
	}

	// Too tall for the window: decorative and message rows go first, so the
	// fields and buttons stay reachable.
	for len(rows)+2 > m.h {
		drop := 0
		for i, r := range rows {
			if r.kind == rgNone {
				drop = i
				break
			}
		}
		rows = append(rows[:drop:drop], rows[drop+1:]...)
	}
	bh := len(rows) + 2
	x := max((m.w-dw)/2, 0)
	y := max((m.h-bh)/2, 0)
	title := " termchat "
	edge := stPanelDim.Render
	box := make([]string, 0, bh)
	box = append(box, edge("╭─")+stPanel.Bold(true).Render(title)+edge(strings.Repeat("─", max(dw-3-width(title), 0))+"╮"))
	for i, r := range rows {
		box = append(box, edge("│")+stPanel.Render(" ")+r.s+stPanel.Render(" ")+edge("│"))
		if r.kind == rgNone {
			continue
		}
		rx, rw := x+2+r.x, r.w
		if rw == 0 {
			rx, rw = x+1, dw-2
		}
		m.add(region{x: rx, y: y + 1 + i, w: rw, h: 1, kind: r.kind, idx: r.idx})
		if r.kind2 != rgNone {
			m.add(region{x: x + 2 + r.x2, y: y + 1 + i, w: r.w2, h: 1, kind: r.kind2})
		}
	}
	box = append(box, edge("╰"+strings.Repeat("─", dw-2)+"╯"))
	overlay(lines, box, x, y)
	if m.h > bh+1 {
		lines[m.h-1] = stDim.Render(trunc(" tab siguiente · enter continuar · ctrl+r entrar/registrarse · ctrl+c salir", m.w))
	}
}

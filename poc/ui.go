package main

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type kind int

const (
	mine kind = iota
	theirs
	system
)

type chatMsg struct {
	kind  kind
	id    string
	text  string
	at    time.Time
	acked bool
}

type tickMsg struct{}

type model struct {
	name string
	link *Link

	peer      string
	peerAddr  string
	connected bool
	status    string
	notice    string

	msgs       []chatMsg
	seq        int
	peerTyping time.Time
	typingSent time.Time

	vp    viewport.Model
	in    textinput.Model
	w, h  int
	ready bool
}

var (
	cBlue  = lipgloss.Color("#2C6BED")
	cGray  = lipgloss.Color("#3A3A3C")
	cDim   = lipgloss.Color("#8E8E93")
	cGreen = lipgloss.Color("#30D158")
	cAmber = lipgloss.Color("#FFD60A")
	cBar   = lipgloss.Color("#1C1C1E")
	cWhite = lipgloss.Color("#FFFFFF")

	stMine   = lipgloss.NewStyle().Background(cBlue).Foreground(cWhite).Padding(0, 1)
	stTheirs = lipgloss.NewStyle().Background(cGray).Foreground(cWhite).Padding(0, 1)
	stDim    = lipgloss.NewStyle().Foreground(cDim)
	stBar    = lipgloss.NewStyle().Background(cBar).Foreground(cWhite)
	stName   = lipgloss.NewStyle().Background(cBar).Foreground(cWhite).Bold(true)
	stBarDim = lipgloss.NewStyle().Background(cBar).Foreground(cDim)
)

func newModel(name string, link *Link) model {
	in := textinput.New()
	in.Prompt = "› "
	in.Placeholder = "Escribe un mensaje"
	in.CharLimit = 4000
	in.Focus()
	return model{name: name, link: link, in: in, vp: viewport.New(), status: "iniciando…"}
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m model) Init() tea.Cmd { return tick() }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.vp.SetWidth(m.w)
		m.vp.SetHeight(max(m.h-5, 1))
		m.in.SetWidth(max(m.w-4, 10))
		m.ready = true
		m.refresh(true)
		return m, nil

	case tickMsg:
		return m, tick()

	case statusMsg:
		m.status = msg.text
		return m, nil

	case peerUpMsg:
		m.connected = true
		m.peerAddr = msg.addr
		m.notice = ""
		m.add(chatMsg{kind: system, text: "conectado con " + msg.addr})
		return m, nil

	case peerHelloMsg:
		m.peer = msg.name
		return m, nil

	case peerDownMsg:
		m.connected = false
		m.peerTyping = time.Time{}
		m.add(chatMsg{kind: system, text: m.peerLabel() + " se desconectó"})
		return m, nil

	case incomingMsg:
		m.peerTyping = time.Time{}
		m.add(chatMsg{kind: theirs, id: msg.id, text: msg.text})
		return m, nil

	case ackMsg:
		for i := range m.msgs {
			if m.msgs[i].id == msg.id {
				m.msgs[i].acked = true
			}
		}
		m.refresh(false)
		return m, nil

	case typingMsg:
		m.peerTyping = time.Now()
		return m, nil

	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c", "esc":
			return m, tea.Quit
		case "pgup", "pgdown":
			var cmd tea.Cmd
			m.vp, cmd = m.vp.Update(msg)
			return m, cmd
		case "enter":
			return m.send(), nil
		}
		var cmd tea.Cmd
		m.in, cmd = m.in.Update(msg)
		if m.connected && time.Since(m.typingSent) > 2*time.Second && m.in.Value() != "" {
			m.typingSent = time.Now()
			_ = m.link.Send(wire{T: "typing"})
		}
		return m, cmd
	}

	var cmd tea.Cmd
	m.in, cmd = m.in.Update(msg)
	return m, cmd
}

func (m model) send() model {
	text := strings.TrimSpace(m.in.Value())
	if text == "" {
		return m
	}
	m.seq++
	id := fmt.Sprintf("%s-%d-%d", m.name, time.Now().UnixNano(), m.seq)
	if err := m.link.Send(wire{T: "msg", ID: id, Text: text}); err != nil {
		m.notice = "no se envió: sin conexión"
		return m
	}
	m.notice = ""
	m.in.Reset()
	m.typingSent = time.Time{}
	m.add(chatMsg{kind: mine, id: id, text: text})
	return m
}

func (m *model) add(c chatMsg) {
	if c.at.IsZero() {
		c.at = time.Now()
	}
	m.msgs = append(m.msgs, c)
	m.refresh(true)
}

func (m *model) refresh(bottom bool) {
	if !m.ready {
		return
	}
	stick := bottom || m.vp.AtBottom()
	m.vp.SetContent(m.renderMsgs())
	if stick {
		m.vp.GotoBottom()
	}
}

func (m model) peerLabel() string {
	if m.peer != "" {
		return m.peer
	}
	if m.peerAddr != "" {
		return m.peerAddr
	}
	return "el otro usuario"
}

func (m model) renderMsgs() string {
	if len(m.msgs) == 0 {
		return ""
	}
	bubbleW := min(max(m.w*2/3, 16), 64)
	var b strings.Builder
	var prev kind = -1
	for _, c := range m.msgs {
		if prev != -1 {
			b.WriteString("\n")
			if c.kind != prev {
				b.WriteString("\n")
			}
		}
		prev = c.kind
		switch c.kind {
		case system:
			line := stDim.Render("— " + c.text + " —")
			b.WriteString(lipgloss.PlaceHorizontal(m.w, lipgloss.Center, line))
		case mine:
			mark := "✓"
			if c.acked {
				mark = "✓✓"
			}
			bubble := stMine.Render(wrap(c.text, bubbleW))
			meta := stDim.Render(c.at.Format("15:04") + " " + mark)
			b.WriteString(lipgloss.PlaceHorizontal(m.w, lipgloss.Right, bubble))
			b.WriteString("\n")
			b.WriteString(lipgloss.PlaceHorizontal(m.w, lipgloss.Right, meta))
		case theirs:
			bubble := stTheirs.Render(wrap(c.text, bubbleW))
			meta := stDim.Render(m.peerLabel() + " · " + c.at.Format("15:04"))
			b.WriteString(bubble + "\n" + meta)
		}
	}
	return b.String()
}

func (m model) header() string {
	dot := lipgloss.NewStyle().Background(cBar).Foreground(cAmber).Render("●")
	title := stName.Render("sin conexión")
	sub := stBarDim.Render(m.status)
	if m.connected {
		dot = lipgloss.NewStyle().Background(cBar).Foreground(cGreen).Render("●")
		title = stName.Render(m.peerLabel())
		sub = stBarDim.Render(m.peerAddr)
	}
	left := stBar.Render(" ") + dot + stBar.Render(" ") + title + stBar.Render("  ") + sub
	right := stBarDim.Render("termchat · " + m.name + " ")
	gap := max(m.w-lipgloss.Width(left)-lipgloss.Width(right), 0)
	return left + stBar.Render(strings.Repeat(" ", gap)) + right
}

func (m model) View() tea.View {
	if !m.ready {
		return tea.NewView("")
	}
	hint := ""
	switch {
	case m.notice != "":
		hint = lipgloss.NewStyle().Foreground(cAmber).Render("  " + m.notice)
	case time.Since(m.peerTyping) < 4*time.Second:
		hint = stDim.Italic(true).Render("  " + m.peerLabel() + " está escribiendo…")
	}
	rule := stDim.Render(strings.Repeat("─", m.w))
	help := stDim.Render("  enter enviar · pgup/pgdn historial · esc salir")

	v := tea.NewView(strings.Join([]string{
		m.header(),
		m.vp.View(),
		hint,
		rule,
		" " + m.in.View(),
		help,
	}, "\n"))
	v.AltScreen = true
	v.WindowTitle = "termchat"
	return v
}

// wrap breaks s into lines no wider than w cells, splitting on spaces and
// hard-breaking words that are longer than a line.
func wrap(s string, w int) string {
	var out []string
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, word := range strings.Fields(para) {
			for lipgloss.Width(word) > w {
				if line != "" {
					out = append(out, line)
					line = ""
				}
				r := []rune(word)
				n := len(r)
				for n > 1 && lipgloss.Width(string(r[:n])) > w {
					n--
				}
				out = append(out, string(r[:n]))
				word = string(r[n:])
			}
			switch {
			case line == "":
				line = word
			case lipgloss.Width(line)+1+lipgloss.Width(word) <= w:
				line += " " + word
			default:
				out = append(out, line)
				line = word
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

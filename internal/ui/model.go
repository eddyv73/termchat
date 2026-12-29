package ui

import (
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/proto"
)

type screen int

const (
	screenLogin screen = iota
	screenMain
)

type focusArea int

const (
	focusInput focusArea = iota
	focusSidebar
	focusMessages
)

type connState int

const (
	connConnecting connState = iota
	connOnline
	connOffline
)

// sideNew is the pseudo conversation ID of the sidebar's [+ nuevo] button.
const sideNew int64 = -1

const (
	historyPage    = 50
	typingThrottle = 2 * time.Second
	typingShown    = 4 * time.Second
	noticeShown    = 6 * time.Second
)

// conv is the local state of one conversation.
type conv struct {
	proto.Conversation
	msgs     []proto.Message
	loaded   bool // first history page received
	more     bool // older messages exist on the server
	loading  bool // a history request is in flight
	typing   map[int64]time.Time
	readSent int64 // last message ID acknowledged with CmdRead
	scroll   int   // lines scrolled up from the bottom
	sel      int   // selected message index (-1: none)
}

// pendingReq remembers what a request Ref was for.
type pendingReq struct {
	kind string // "open", "note", "mark", "history", "leave", "rename", "kick"
	note string
	conv int64
	// keep leaves the dialog that sent the request open when it succeeds
	// (the note is shown inside it).
	keep bool
}

// Options configure a Model.
type Options struct {
	// Server is the initial "host:port" shown in the login form.
	Server string
	// Connect creates the backend for a server. Required.
	Connect func(server string) Backend
	// Resume, when set, is a backend that already holds a saved session:
	// the login screen is skipped.
	Resume     Backend
	ResumeUser string
	// ResumeMustChange says the saved session still owes a password change
	// (it was opened with a temporary password).
	ResumeMustChange bool
	// Version is shown in the help dialog.
	Version string
	// Now replaces time.Now (tests).
	Now func() time.Time
}

// Model is the Bubble Tea model of the whole application.
type Model struct {
	opts Options
	send func(tea.Msg)
	now  func() time.Time

	w, h   int
	screen screen
	login  loginState

	backend Backend
	gen     int // bumped for each backend so stale events are dropped
	conn    connState
	connErr string

	me      proto.User
	users   map[int64]proto.User
	convs   map[int64]*conv
	current int64
	maxFile int64
	pending map[string]pendingReq

	focus      focusArea
	sideSel    int64
	sideScroll int
	input      textinput.Model
	typingSent time.Time
	notice     string
	noticeWarn bool
	noticeAt   time.Time

	// New-message bell.
	blurred     bool // the terminal window lost focus
	muted       bool
	bellPending bool
	bellAt      time.Time

	menu   *menu
	dialog *dialog

	images  []*picture   // decoded previews, most recent last (bounded)
	imgDraw imageDrawing // last rendered preview, reused until the size changes

	regions []region
	stale   bool
	quit    bool
}

// Messages produced by commands.
type (
	backendMsg struct {
		gen int
		ev  client.Event
	}
	loginResultMsg struct {
		gen  int
		resp proto.AuthResp
		err  error
	}
	passwordResultMsg struct {
		gen int
		err error
	}
	uploadDoneMsg struct {
		gen  int
		name string
		err  error
	}
	downloadDoneMsg struct {
		gen  int
		name string
		path string
		err  error
	}
	imageLoadedMsg struct {
		gen    int
		msg    proto.Message
		pic    *picture
		err    error
		broken bool // the bytes arrived but are not a usable image
	}
	tickMsg struct{}
)

// New builds the model. Call SetSender before running the program.
func New(opts Options) *Model {
	if opts.Server == "" {
		opts.Server = client.DefaultServer
	}
	m := &Model{opts: opts, now: opts.Now, send: func(tea.Msg) {}}
	if m.now == nil {
		m.now = time.Now
	}
	m.input = textinput.New()
	m.input.Prompt = "› "
	m.input.Placeholder = "Escribe un mensaje"
	m.input.CharLimit = 4000
	m.login = newLoginState(opts.Server)
	m.resetChat()
	if opts.Resume != nil {
		m.gen++
		m.backend = opts.Resume
		m.me = proto.User{Name: opts.ResumeUser}
		if opts.ResumeMustChange {
			// Nothing else until the temporary password is replaced.
			m.dialog = passwordDialog(m, true, "")
		} else {
			m.screen = screenMain
			m.input.Focus()
		}
	}
	return m
}

// SetSender installs the function used to deliver asynchronous backend
// events to the program (normally (*tea.Program).Send).
func (m *Model) SetSender(send func(tea.Msg)) { m.send = send }

func (m *Model) resetChat() {
	m.users = map[int64]proto.User{}
	m.convs = map[int64]*conv{}
	m.pending = map[string]pendingReq{}
	m.current = 0
	m.conn = connConnecting
	m.connErr = ""
	m.focus = focusInput
	m.sideSel = 0
	m.sideScroll = 0
	m.menu = nil
	m.dialog = nil
	m.notice = ""
	m.images = nil
	m.imgDraw = imageDrawing{}
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{tick()}
	if m.screen == screenMain {
		m.startBackend()
	} else {
		cmds = append(cmds, m.login.focusCmd(), m.dialog.focusCmd())
	}
	return tea.Batch(cmds...)
}

// startBackend opens the event stream of the current backend.
func (m *Model) startBackend() {
	gen, send := m.gen, m.send
	m.conn = connConnecting
	m.backend.Start(func(ev client.Event) { send(backendMsg{gen: gen, ev: ev}) })
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.update(msg)
	if m.screen == screenMain {
		m.markRead()
	}
	m.stale = true
	if m.quit {
		if m.backend != nil {
			m.backend.Close()
		}
		return m, tea.Quit
	}
	return m, cmd
}

func (m *Model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		return nil
	case tickMsg:
		return tick()
	case backendMsg:
		if msg.gen != m.gen {
			return nil
		}
		return tea.Batch(m.onEvent(msg.ev), m.takeBell())
	case tea.FocusMsg:
		m.blurred = false
		return nil
	case tea.BlurMsg:
		m.blurred = true
		return nil
	case loginResultMsg:
		if msg.gen != m.gen {
			return nil
		}
		return m.onLoginResult(msg)
	case passwordResultMsg:
		if msg.gen != m.gen {
			return nil
		}
		return m.onPasswordResult(msg)
	case uploadDoneMsg:
		if msg.gen == m.gen {
			m.onUploadDone(msg)
		}
		return nil
	case downloadDoneMsg:
		if msg.gen == m.gen {
			if msg.err != nil {
				m.warn("No se pudo descargar " + msg.name + ": " + msg.err.Error())
			} else {
				m.say("Descargado en " + msg.path)
			}
		}
		return nil
	case imageLoadedMsg:
		if msg.gen == m.gen {
			return m.onImageLoaded(msg)
		}
		return nil
	case tea.KeyPressMsg:
		return m.onKey(msg)
	case tea.PasteMsg:
		return m.onPaste(msg)
	case tea.MouseClickMsg:
		return m.onClick(msg)
	case tea.MouseWheelMsg:
		return m.onWheel(msg)
	case tea.MouseMotionMsg:
		m.onMotion(msg)
		return nil
	case tea.MouseReleaseMsg:
		return nil
	}
	// Anything else (cursor blink…) goes to the active text input.
	return m.forwardToInput(msg)
}

func (m *Model) activeInput() *textinput.Model {
	switch {
	case m.dialog != nil:
		if m.dialog.hasInput && m.dialog.focus == dfInput {
			return m.dialog.in()
		}
		return nil
	case m.screen == screenLogin:
		return m.login.active()
	case m.focus == focusInput:
		return &m.input
	}
	return nil
}

func (m *Model) forwardToInput(msg tea.Msg) tea.Cmd {
	in := m.activeInput()
	if in == nil {
		return nil
	}
	var cmd tea.Cmd
	*in, cmd = in.Update(msg)
	return cmd
}

func (m *Model) onPaste(msg tea.PasteMsg) tea.Cmd {
	if m.menu != nil {
		return nil
	}
	if m.dialog == nil && m.screen == screenMain && m.focus != focusInput {
		m.setFocus(focusInput)
	}
	cmd := m.forwardToInput(msg)
	if m.dialog == nil && m.screen == screenMain {
		m.maybeTyping()
	}
	return cmd
}

// say shows a transient informational line; warn shows an error.
func (m *Model) say(text string) {
	m.notice, m.noticeWarn, m.noticeAt = text, false, m.now()
}

func (m *Model) warn(text string) {
	m.notice, m.noticeWarn, m.noticeAt = text, true, m.now()
}

// do runs a backend command; when it cannot be sent the reason is shown.
func (m *Model) do(ref string, err error) (string, bool) {
	if err != nil {
		m.warn(err.Error())
		return "", false
	}
	return ref, true
}

func (m *Model) setFocus(f focusArea) tea.Cmd {
	m.focus = f
	if f == focusInput {
		return m.input.Focus()
	}
	m.input.Blur()
	switch f {
	case focusSidebar:
		if m.sideSel == 0 || (m.sideSel != sideNew && m.convs[m.sideSel] == nil) {
			m.sideSel = m.current
		}
		if m.sideSel == 0 {
			m.sideSel = sideNew
		}
	case focusMessages:
		if c := m.cur(); c != nil && c.sel < 0 && len(c.msgs) > 0 {
			c.sel = len(c.msgs) - 1
		}
	}
	return nil
}

func (m *Model) cur() *conv { return m.convs[m.current] }

// bellEvery is the shortest time between two bells, so a burst of messages
// rings once.
const bellEvery = 2 * time.Second

// ring asks for the terminal bell for a message in c, unless the user is
// already looking at that chat, sound is muted, or it rang a moment ago.
func (m *Model) ring(c *conv) {
	watching := c.ID == m.current && !m.blurred && m.screen == screenMain
	if m.muted || watching || m.now().Sub(m.bellAt) < bellEvery {
		return
	}
	m.bellPending, m.bellAt = true, m.now()
}

// takeBell returns the command that rings the bell if one is pending.
func (m *Model) takeBell() tea.Cmd {
	if !m.bellPending {
		return nil
	}
	m.bellPending = false
	return tea.Raw("\a")
}

// unreadTotal is the number of unread messages across all chats.
func (m *Model) unreadTotal() int {
	n := 0
	for _, c := range m.convs {
		n += c.Unread
	}
	return n
}

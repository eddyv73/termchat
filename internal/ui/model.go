package ui

import (
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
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
	jumpPage       = 200 // page size while paging back towards a message
	jumpPages      = 10  // how many of those a jump may ask for
	flashShown     = 2 * time.Second
	maxInputRows   = 5   // the input grows up to this many rows, then scrolls
	maxInputLines  = 400 // visual lines the input accepts in total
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
	kind string // "open", "note", "mark", "history", "leave", "rename", "kick", "search", "mute"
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
	// NoNotify is the saved setting that turns desktop notifications off.
	NoNotify bool
	// NotifyLocked says the environment forces notifications off: the
	// setting cannot be turned on from the interface.
	NotifyLocked bool
	// SaveNotify persists the notification setting when the user changes it.
	SaveNotify func(on bool) error
	// Notifier builds the command that raises one desktop notification. It
	// defaults to the method that suits the terminal and system (see
	// notify.go); tests replace it.
	Notifier func(title, body string) tea.Cmd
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
	input      textarea.Model
	inW        int // width the input was last laid out for
	typingSent time.Time
	// Composing: the message being answered or edited, if any. Both are
	// copies; draft is what was in the input before an edit began.
	replyTo *proto.Message
	editing *proto.Message
	draft   string
	// jump is a pending "go to message"; flash marks the one just reached.
	jump       *jumpState
	flashConv  int64
	flashMsg   int64
	flashAt    time.Time
	notice     string
	noticeWarn bool
	noticeAt   time.Time

	// New-message bell.
	blurred     bool // the terminal window lost focus
	muted       bool
	bellPending bool
	bellAt      time.Time
	// Desktop notifications.
	notifyOn      bool
	notifier      func(title, body string) tea.Cmd
	notifyPending *notice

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
		gen     int
		name    string
		replyTo int64 // the message the file answered, if any
		err     error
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
	m.input = newMessageInput()
	m.notifyOn = !opts.NoNotify && !opts.NotifyLocked
	m.notifier = opts.Notifier
	if m.notifier == nil {
		m.notifier = defaultNotifier()
	}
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
	m.replyTo, m.editing, m.draft = nil, nil, ""
	m.jump = nil
	m.flashMsg = 0
	m.notifyPending = nil
}

// newMessageInput builds the multi-line message field: Enter is handled by
// the model (it sends), so a line break is alt+enter, ctrl+j or, where the
// terminal reports it, shift+enter.
func newMessageInput() textarea.Model {
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.Prompt = ""
	ta.SetPromptFunc(2, func(p textarea.PromptInfo) string {
		if p.LineNumber == 0 {
			return "› "
		}
		return "  "
	})
	ta.Placeholder = "Escribe un mensaje"
	ta.CharLimit = 4000
	ta.DynamicHeight = true
	ta.MinHeight = 1
	ta.MaxHeight = maxInputRows
	ta.MaxContentHeight = maxInputLines
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j", "shift+enter"))
	st := ta.Styles()
	for _, s := range []*textarea.StyleState{&st.Focused, &st.Blurred} {
		s.Base, s.Text, s.CursorLine, s.Prompt, s.EndOfBuffer = stPlain, stPlain, stPlain, stPlain, stPlain
		s.Placeholder = stDim
	}
	ta.SetStyles(st)
	ta.SetWidth(40)
	return ta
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
	}
	return nil
}

// forwardToInput hands a message to whatever is being typed into: the field
// of the open dialog, the login form, or the message input.
func (m *Model) forwardToInput(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	if m.dialog == nil && m.screen == screenMain {
		if m.focus == focusInput {
			m.input, cmd = m.input.Update(msg)
		}
		return cmd
	}
	in := m.activeInput()
	if in == nil {
		return nil
	}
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
	if m.dialog == nil && m.screen == screenMain {
		// The message input keeps the line breaks of what is pasted, one
		// per line whatever the line ending.
		msg.Content = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(msg.Content)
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

// watching reports whether the user is looking at c right now: it is the
// open chat and the terminal window has the focus.
func (m *Model) watching(c *conv) bool {
	return c.ID == m.current && !m.blurred && m.screen == screenMain
}

// ring asks for the terminal bell and a desktop notification for a message
// in c from someone else, unless the user is already looking at that chat,
// the chat or everything (F2) is muted, or one went out a moment ago.
func (m *Model) ring(c *conv, msg proto.Message) {
	if m.muted || c.Muted || m.watching(c) || m.now().Sub(m.bellAt) < bellEvery {
		return
	}
	m.bellPending, m.bellAt = true, m.now()
	if m.notifyOn {
		n := m.noticeFor(c, msg)
		m.notifyPending = &n
	}
}

// takeBell returns the command that rings the bell and raises the desktop
// notification, for whichever of them is pending.
func (m *Model) takeBell() tea.Cmd {
	var cmds []tea.Cmd
	if m.bellPending {
		m.bellPending = false
		cmds = append(cmds, tea.Raw("\a"))
	}
	if n := m.notifyPending; n != nil {
		m.notifyPending = nil
		if m.notifier != nil {
			cmds = append(cmds, m.notifier(n.title, n.body))
		}
	}
	return tea.Batch(cmds...)
}

// unreadTotal is the number of unread messages across the chats that are not
// muted (it feeds the window title).
func (m *Model) unreadTotal() int {
	n := 0
	for _, c := range m.convs {
		if !c.Muted {
			n += c.Unread
		}
	}
	return n
}

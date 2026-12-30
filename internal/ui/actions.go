package ui

import (
	"errors"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/proto"
)

// openConv switches to a conversation and puts the focus in the input.
func (m *Model) openConv(id int64) tea.Cmd {
	c := m.convs[id]
	if c == nil {
		return nil
	}
	if id != m.current {
		m.cancelCompose() // an answer or an edit belongs to the chat it began in
	}
	m.current, m.sideSel = id, id
	c.scroll, c.sel = 0, -1
	m.typingSent = m.typingSent.AddDate(-1, 0, 0)
	if !c.loaded {
		m.requestHistory(c, 0)
	}
	return m.setFocus(focusInput)
}

func (m *Model) sendInput() {
	c := m.cur()
	text := m.outgoing()
	if c == nil {
		return
	}
	if m.editing != nil {
		m.sendEdit(text)
		return
	}
	if text == "" {
		return
	}
	var replyTo int64
	if m.replyTo != nil && m.replyTo.Conv == c.ID {
		replyTo = m.replyTo.ID
	}
	if _, ok := m.do(m.backend.Send(c.ID, text, replyTo)); !ok {
		return // the text stays in the input so nothing is lost
	}
	m.setInput("")
	m.replyTo = nil
	c.scroll = 0
	m.typingSent = m.typingSent.AddDate(-1, 0, 0)
}

// maybeTyping tells the others we are typing, at most every typingThrottle.
func (m *Model) maybeTyping() {
	c := m.cur()
	if c == nil || m.conn != connOnline || m.input.Value() == "" {
		return
	}
	if now := m.now(); now.Sub(m.typingSent) >= typingThrottle {
		if _, err := m.backend.Typing(c.ID); err == nil {
			m.typingSent = now
		}
	}
}

func (m *Model) copyText(text string) tea.Cmd {
	m.say("Copiado al portapapeles")
	return tea.SetClipboard(text)
}

func (m *Model) download(msg proto.Message) tea.Cmd {
	if msg.File == nil || m.backend == nil {
		return nil
	}
	name := clean(msg.File.Name, false)
	m.say("Descargando " + name + "…")
	b, gen, id := m.backend, m.gen, msg.File.ID
	return func() tea.Msg {
		path, err := b.Download(id)
		return downloadDoneMsg{gen: gen, name: name, path: path, err: err}
	}
}

func (m *Model) startDM(user int64) {
	if ref, ok := m.do(m.backend.DM(user)); ok {
		m.pending[ref] = pendingReq{kind: "open"}
		if m.dialog != nil {
			m.dialog.ref = ref
		}
	}
}

func (m *Model) makeInvite() tea.Cmd {
	m.do(m.backend.MkInvite())
	return nil
}

// markConvRead clears the unread count of any chat. The protocol needs the
// newest message ID: it comes from the loaded messages or from the chat's
// Last; only when neither is known a one-message history page is fetched.
func (m *Model) markConvRead(id int64) {
	c := m.convs[id]
	if c == nil {
		return
	}
	if c.loaded {
		c.Unread = 0
		if n := len(c.msgs); n > 0 {
			m.sendRead(c, c.msgs[n-1].ID)
		}
		return
	}
	if c.Last != nil {
		c.Unread = 0
		m.sendRead(c, c.Last.ID)
		return
	}
	if ref, ok := m.do(m.backend.History(id, 0, 1)); ok {
		m.pending[ref] = pendingReq{kind: "mark", conv: id}
	}
}

func (m *Model) confirmDelete(msg proto.Message) {
	what := "este mensaje"
	if msg.File != nil {
		what = "el archivo " + clean(msg.File.Name, false)
	}
	m.dialog = confirmDialog("Borrar", "¿Borrar "+what+" para todos? No se puede deshacer.", "borrar", func(m *Model) tea.Cmd {
		m.dialog = nil
		m.do(m.backend.Delete(msg.ID))
		return nil
	})
}

func (m *Model) confirmLeave(id int64) {
	c := m.convs[id]
	if c == nil {
		return
	}
	text := "¿Salir de " + m.convLabel(c) + "?"
	if c.Kind == proto.KindGroup {
		text += " Para volver, alguien tendrá que invitarte."
	} else {
		text += " No podrás volver a entrar desde esta aplicación."
	}
	m.dialog = confirmDialog("Salir", text, "salir", func(m *Model) tea.Cmd {
		m.dialog = nil
		if ref, ok := m.do(m.backend.Leave(id)); ok {
			m.pending[ref] = pendingReq{kind: "leave", conv: id}
		}
		return nil
	})
}

func (m *Model) showMembers(id int64) tea.Cmd {
	c := m.convs[id]
	if c == nil {
		return nil
	}
	m.dialog = membersDialog(m, c)
	if c.Kind == proto.KindDM {
		m.dialog.fillMembers(m, []proto.User{m.users[m.me.ID], m.users[c.Peer]}, nil)
		return nil
	}
	if _, err := m.backend.Members(id); err != nil {
		m.dialog.emptyText = err.Error()
	}
	return nil
}

func (m *Model) showFiles(id int64) {
	if c := m.convs[id]; c != nil {
		m.dialog = filesDialog(m, c)
	}
}

func (m *Model) showAttach() tea.Cmd {
	c := m.cur()
	if c == nil {
		return nil
	}
	m.dialog = attachDialog(m, c)
	return m.dialog.input.Focus()
}

// checkUpload validates a path before anything is sent.
func (m *Model) checkUpload(path string) (string, error) {
	path = client.ExpandPath(path)
	if path == "" {
		return "", errors.New("Escribe la ruta del archivo.")
	}
	st, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", errors.New("No existe: " + path)
	case err != nil:
		return "", errors.New("No se puede leer: " + err.Error())
	case st.IsDir():
		return "", errors.New("Es una carpeta, no un archivo.")
	case m.maxFile > 0 && st.Size() > m.maxFile:
		return "", errors.New("El archivo pesa " + client.HumanSize(st.Size()) +
			" y el límite es " + client.HumanSize(m.maxFile) + ".")
	}
	return path, nil
}

// upload sends a file; when a message of that chat is being answered, the
// file is the answer.
func (m *Model) upload(conv int64, path string) tea.Cmd {
	b, gen, name := m.backend, m.gen, filepath.Base(path)
	var replyTo int64
	if m.replyTo != nil && m.replyTo.Conv == conv {
		replyTo = m.replyTo.ID
	}
	return func() tea.Msg {
		_, err := b.Upload(conv, path, replyTo)
		return uploadDoneMsg{gen: gen, name: name, replyTo: replyTo, err: err}
	}
}

func (m *Model) onUploadDone(msg uploadDoneMsg) {
	attach := m.dialog != nil && m.dialog.kind == dlgAttach
	if msg.err != nil {
		if attach {
			m.dialog.busy, m.dialog.err = "", msg.err.Error()
		} else {
			m.warn("No se pudo enviar " + msg.name + ": " + msg.err.Error())
		}
		return
	}
	if attach {
		m.dialog = nil
	}
	if m.replyTo != nil && msg.replyTo == m.replyTo.ID {
		m.replyTo = nil // answered with the file
	}
	m.say("Archivo enviado: " + msg.name)
}

// toLogin ends the session and returns to the login screen. Revoking the
// session on the server needs the network, so it runs as a command.
func (m *Model) toLogin(reason string) tea.Cmd {
	var logout tea.Cmd
	if b := m.backend; b != nil {
		logout = func() tea.Msg { b.Logout(); return nil }
	}
	m.gen++
	m.backend = nil
	m.screen = screenLogin
	m.me = proto.User{}
	m.resetChat()
	m.setInput("")
	m.login.busy = false
	m.login.err = reason
	m.login.fields[lfPass].Reset()
	return tea.Batch(logout, m.login.focusCmd())
}

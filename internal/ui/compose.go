package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/proto"
)

// outgoing is the text of the input as it is sent. The server drops tabs
// along with the other control characters, so they become spaces here and
// pasted code keeps its indentation.
func (m *Model) outgoing() string {
	return strings.TrimSpace(strings.ReplaceAll(m.input.Value(), "\t", "    "))
}

// setInput replaces what is in the message input, cursor at the end.
func (m *Model) setInput(text string) { m.input.SetValue(text) }

// startReply makes the next message sent an answer to msg.
func (m *Model) startReply(msg proto.Message) tea.Cmd {
	if m.editing != nil {
		m.cancelCompose()
	}
	cp := msg
	m.replyTo = &cp
	return m.setFocus(focusInput)
}

// canEdit: only the author, and only the text of a text message.
func (m *Model) canEdit(msg proto.Message) bool {
	return msg.From == m.me.ID && msg.File == nil
}

// startEdit loads msg into the input; Enter then sends the correction. What
// was being typed is kept aside and comes back when the edit ends.
func (m *Model) startEdit(msg proto.Message) tea.Cmd {
	if !m.canEdit(msg) {
		m.warn("Solo puedes editar tus propios mensajes de texto.")
		return nil
	}
	if m.editing == nil {
		m.draft = m.input.Value()
	}
	cp := msg
	m.editing, m.replyTo = &cp, nil
	m.setInput(msg.Text)
	return m.setFocus(focusInput)
}

// editLast edits the newest own text message among the loaded ones.
func (m *Model) editLast() tea.Cmd {
	c := m.cur()
	if c == nil {
		return nil
	}
	for i := len(c.msgs) - 1; i >= 0; i-- {
		if m.canEdit(c.msgs[i]) {
			return m.startEdit(c.msgs[i])
		}
	}
	m.warn("No hay ningún mensaje tuyo que editar entre los cargados.")
	return nil
}

// cancelCompose leaves the answer or the edit in progress.
func (m *Model) cancelCompose() tea.Cmd {
	if m.editing != nil {
		m.editing = nil
		m.setInput(m.draft)
		m.draft = ""
	}
	m.replyTo = nil
	return nil
}

// sendEdit sends the corrected text of the message being edited.
func (m *Model) sendEdit(text string) {
	e := m.editing
	if text == "" {
		m.warn("El mensaje no puede quedar vacío. Para quitarlo, bórralo desde su menú.")
		return
	}
	if text != strings.TrimSpace(strings.ReplaceAll(e.Text, "\t", "    ")) {
		if _, ok := m.do(m.backend.Edit(e.ID, text)); !ok {
			return // the text stays in the input so nothing is lost
		}
	}
	m.cancelCompose()
}

// jumpState is a "go to message" in progress: the message may be on a
// history page that is not loaded yet.
type jumpState struct {
	conv, msg int64
	pages     int // older pages asked for so far
}

// jumpToQuoted goes to the message that msg answers.
func (m *Model) jumpToQuoted(msg proto.Message) tea.Cmd {
	switch {
	case msg.Reply == nil:
		return nil
	case msg.Reply.Gone:
		m.warn("El mensaje original fue eliminado.")
		return nil
	}
	return m.jumpTo(msg.Conv, msg.Reply.ID)
}

// jumpTo opens a conversation and selects one of its messages, paging the
// history backwards (a bounded number of pages) when it is not loaded.
func (m *Model) jumpTo(conv, msg int64) tea.Cmd {
	if m.convs[conv] == nil {
		m.warn("Ese chat ya no está en tu lista.")
		return nil
	}
	var cmd tea.Cmd
	if conv != m.current {
		cmd = m.openConv(conv)
	}
	m.jump = &jumpState{conv: conv, msg: msg}
	m.continueJump()
	return cmd
}

// continueJump runs when a jump starts and after every history page.
func (m *Model) continueJump() {
	j := m.jump
	c := m.convs[j.conv]
	if c == nil || c.ID != m.current {
		m.jump = nil
		return
	}
	fail := func(why string) {
		m.jump = nil
		m.warn("No se llegó al mensaje: " + why)
	}
	if !c.loaded {
		m.requestHistory(c, 0)
		if !c.loading {
			fail("no hay conexión.")
		}
		return
	}
	for i := range c.msgs {
		if c.msgs[i].ID != j.msg {
			continue
		}
		m.jump = nil
		m.setFocus(focusMessages)
		c.sel = i
		m.revealSel()
		m.flashConv, m.flashMsg, m.flashAt = c.ID, j.msg, m.now()
		return
	}
	if len(c.msgs) > 0 && j.msg < c.msgs[0].ID && c.more {
		if c.loading {
			return // a page is already on its way
		}
		if j.pages >= jumpPages {
			fail("es demasiado antiguo.")
			return
		}
		j.pages++
		m.requestPage(c, c.msgs[0].ID, jumpPage)
		if !c.loading {
			fail("no hay conexión.")
		}
		return
	}
	fail("ya no existe.")
}

// toggleMute silences a chat or lets it ring again. The setting lives on the
// server (it follows the user across devices): the change shows when the
// server answers with the updated conversation.
func (m *Model) toggleMute(id int64) tea.Cmd {
	c := m.convs[id]
	if c == nil || m.backend == nil {
		return nil
	}
	if ref, ok := m.do(m.backend.Mute(id, !c.Muted)); ok {
		m.pending[ref] = pendingReq{kind: "mute", conv: id}
	}
	return nil
}

// toggleNotify turns desktop notifications on or off and saves the choice.
func (m *Model) toggleNotify() tea.Cmd {
	if m.opts.NotifyLocked {
		m.warn("Están apagadas por la variable TERMCHAT_NOTIFY.")
		return nil
	}
	m.notifyOn = !m.notifyOn
	if m.notifyOn {
		m.say("Notificaciones de escritorio: encendidas")
	} else {
		m.say("Notificaciones de escritorio: apagadas")
	}
	if save := m.opts.SaveNotify; save != nil {
		if err := save(m.notifyOn); err != nil {
			m.warn("No se pudo guardar el ajuste: " + err.Error())
		}
	}
	return nil
}

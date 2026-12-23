package ui

import (
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"termchat/internal/client"
	"termchat/internal/proto"
)

// convName is the bare display name of a conversation.
func (m *Model) convName(c *conv) string {
	if c.Kind == proto.KindDM {
		if u, ok := m.users[c.Peer]; ok {
			return clean(u.Name, false)
		}
		return "usuario"
	}
	return clean(c.Name, false)
}

// isGroup reports whether c is shown as a group. Protocol channels are
// presented exactly like groups: the interface has no separate concept.
func isGroup(c *conv) bool { return c.Kind != proto.KindDM }

// convMark is the one-cell symbol in front of a chat name.
func (m *Model) convMark(c *conv) string {
	switch {
	case isGroup(c):
		return "◆"
	case m.users[c.Peer].Online:
		return "●"
	}
	return "○"
}

// convLabel names a chat inside sentences and titles.
func (m *Model) convLabel(c *conv) string { return m.convName(c) }

// groups returns the real (invitable) groups the user is in, by name.
func (m *Model) groups() []*conv {
	var out []*conv
	for _, c := range m.convs {
		if c.Kind == proto.KindGroup {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return m.nameLess(out[i], out[j]) })
	return out
}

func (m *Model) nameLess(a, b *conv) bool {
	an, bn := strings.ToLower(m.convName(a)), strings.ToLower(m.convName(b))
	if an != bn {
		return an < bn
	}
	return a.ID < b.ID
}

// activityLess orders chats by latest activity, then the ones without
// messages by name.
func (m *Model) activityLess(a, b *conv) bool {
	switch {
	case a.Last == nil && b.Last == nil:
		return m.nameLess(a, b)
	case a.Last == nil || b.Last == nil:
		return a.Last != nil
	case a.Last.At != b.Last.At:
		return a.Last.At > b.Last.At
	}
	return a.Last.ID > b.Last.ID
}

// section returns the groups (protocol channels included) or the direct
// chats, each by latest activity.
func (m *Model) section(groups bool) []*conv {
	var out []*conv
	for _, c := range m.convs {
		if isGroup(c) == groups {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return m.activityLess(out[i], out[j]) })
	return out
}

// chats returns every chat in list order: the groups, then the direct ones.
func (m *Model) chats() []*conv { return append(m.section(true), m.section(false)...) }

// convOrder lists every chat ID in sidebar order.
func (m *Model) convOrder() []int64 {
	var ids []int64
	for _, c := range m.chats() {
		ids = append(ids, c.ID)
	}
	return ids
}

// sortedUsers returns every user but the given ones, online first.
func (m *Model) sortedUsers(skip map[int64]bool) []proto.User {
	var out []proto.User
	for _, u := range m.users {
		if !skip[u.ID] {
			out = append(out, u)
		}
	}
	sortUsers(out)
	return out
}

func sortUsers(us []proto.User) {
	sort.Slice(us, func(i, j int) bool {
		if us[i].Online != us[j].Online {
			return us[i].Online
		}
		return strings.ToLower(us[i].Name) < strings.ToLower(us[j].Name)
	})
}

func (m *Model) addConv(pc proto.Conversation) *conv {
	c := m.convs[pc.ID]
	if c == nil {
		c = &conv{sel: -1, typing: map[int64]time.Time{}}
		m.convs[pc.ID] = c
	}
	c.Conversation = pc
	return c
}

// onEvent applies one backend event to the state.
func (m *Model) onEvent(ev client.Event) tea.Cmd {
	req, hasReq := m.pending[ev.Ref]
	if hasReq {
		delete(m.pending, ev.Ref)
	}
	switch ev.Type {
	case client.EvConnecting:
		if m.conn != connOnline {
			m.conn = connConnecting
		}
	case client.EvDisconnected:
		m.conn = connOffline
		m.connErr = ""
		if ev.Err != nil {
			m.connErr = ev.Err.Error()
		}
		for _, c := range m.convs {
			c.loading = false
		}
	case client.EvAuthFailed:
		return m.toLogin("La sesión ya no es válida. Vuelve a entrar.")
	}

	switch d := ev.Data.(type) {
	case proto.ReadyData:
		m.onReady(d)
	case proto.ErrorData:
		if c := m.convs[req.conv]; c != nil && (req.kind == "history" || req.kind == "mark") {
			c.loading = false
		}
		text := clean(d.Message, false)
		if text == "" {
			text = "El servidor rechazó la operación (" + d.Code + ")."
		}
		if m.dialog != nil && m.dialog.ref != "" && m.dialog.ref == ev.Ref {
			m.dialog.err = text
			m.dialog.busy = ""
		} else {
			m.warn(text)
		}
	case proto.Message:
		m.onMessage(d)
	case proto.HistoryData:
		m.onHistory(d, req)
	case proto.Conversation:
		if ev.Type != proto.EvConv {
			break
		}
		if !d.Joined {
			// Defensive: a conversation we are not in does not belong in the sidebar.
			m.dropConv(d.ID)
			break
		}
		_, known := m.convs[d.ID]
		c := m.addConv(d)
		if hasReq && req.kind == "open" {
			if m.dialog != nil && m.dialog.ref == ev.Ref {
				m.dialog = nil
			}
			return m.openConv(c.ID)
		}
		if !known && !hasReq {
			if c.Kind == proto.KindDM {
				m.say("Nueva conversación directa con " + m.convName(c))
			} else {
				m.say("Te agregaron al grupo " + m.convLabel(c))
			}
		}
	case proto.ConvRef:
		if ev.Type == proto.EvConvGone {
			m.dropConv(d.Conv)
		}
	case proto.MembersData:
		if m.dialog != nil && m.dialog.kind == dlgMembers && m.dialog.conv == d.Conv {
			m.dialog.fillMembers(m, d.Users)
		}
		if c := m.convs[d.Conv]; c != nil {
			c.Members = len(d.Users)
		}
	case proto.PresenceData:
		if u, ok := m.users[d.User]; ok {
			u.Online = d.Online
			m.users[d.User] = u
		}
		if m.dialog != nil {
			m.dialog.setPresence(d.User, d.Online)
		}
	case proto.User:
		if old, ok := m.users[d.ID]; ok && !d.Online {
			d.Online = old.Online
		}
		m.users[d.ID] = d
	case proto.TypingData:
		if c := m.convs[d.Conv]; c != nil && d.User != m.me.ID {
			c.typing[d.User] = m.now()
		}
	case proto.DeletedData:
		m.onDeleted(d)
	case proto.InviteCodeData:
		m.dialog = inviteCodeDialog(d.Code)
	}

	if ev.Type == proto.EvOK && hasReq {
		if m.dialog != nil && m.dialog.ref == ev.Ref {
			m.dialog = nil
		}
		if req.note != "" {
			m.say(req.note)
		}
	}
	return nil
}

// onReady (re)synchronizes everything from the server's snapshot. It runs
// after every connection, so local message caches are dropped and reloaded.
func (m *Model) onReady(d proto.ReadyData) {
	m.conn = connOnline
	m.connErr = ""
	m.me = d.Me
	m.maxFile = d.MaxFileBytes
	m.pending = map[string]pendingReq{}
	m.users = map[int64]proto.User{}
	for _, u := range d.Users {
		m.users[u.ID] = u
	}
	if _, ok := m.users[d.Me.ID]; !ok {
		me := d.Me
		me.Online = true
		m.users[me.ID] = me
	}
	old := m.convs
	m.convs = map[int64]*conv{}
	for _, pc := range d.Convs {
		c := m.addConv(pc)
		if o := old[pc.ID]; o != nil {
			// Keep what is on screen until the fresh page arrives.
			c.msgs, c.more, c.scroll, c.sel = o.msgs, o.more, o.scroll, o.sel
		}
	}
	if m.convs[m.current] == nil {
		m.current = 0
		for _, id := range m.convOrder() {
			m.current = id
			break
		}
	}
	if m.sideSel != sideNew && m.convs[m.sideSel] == nil {
		m.sideSel = m.current
	}
	if m.current != 0 {
		m.requestHistory(m.cur(), 0)
	}
}

func (m *Model) requestHistory(c *conv, before int64) {
	if c == nil || c.loading || m.backend == nil {
		return
	}
	ref, err := m.backend.History(c.ID, before, historyPage)
	if err != nil {
		return // offline: the next EvReady triggers it again
	}
	c.loading = true
	m.pending[ref] = pendingReq{kind: "history", conv: c.ID}
}

func (m *Model) onHistory(d proto.HistoryData, req pendingReq) {
	c := m.convs[d.Conv]
	if c == nil {
		return
	}
	if req.kind == "mark" {
		// A one-message page fetched only to learn the newest ID.
		if n := len(d.Messages); n > 0 {
			m.sendRead(c, d.Messages[n-1].ID)
		}
		c.Unread = 0
		return
	}
	c.loading = false
	var selID int64
	if c.sel >= 0 && c.sel < len(c.msgs) {
		selID = c.msgs[c.sel].ID
	}
	if !c.loaded {
		// First page after (re)connecting: it replaces whatever was cached,
		// which may hold deleted messages or miss an arbitrary number of new ones.
		c.msgs = append([]proto.Message(nil), d.Messages...)
		c.loaded = true
		c.more = d.More
		if n := len(c.msgs); n > 0 && (c.Last == nil || c.Last.ID < c.msgs[n-1].ID) {
			last := c.msgs[n-1]
			c.Last = &last
		}
	} else {
		// An older page. The scroll offset is measured from the bottom, so
		// adding messages above does not move the view.
		older := len(d.Messages) == 0 || d.Messages[0].ID <= firstID(c.msgs)
		c.msgs = mergeMsgs(c.msgs, d.Messages)
		if older {
			c.more = d.More
		}
	}
	c.sel = -1
	for i := range c.msgs {
		if selID != 0 && c.msgs[i].ID == selID {
			c.sel = i
		}
	}
}

func firstID(msgs []proto.Message) int64 {
	if len(msgs) == 0 {
		return 0
	}
	return msgs[0].ID
}

// mergeMsgs returns the union of two message lists ordered by ID.
func mergeMsgs(a, b []proto.Message) []proto.Message {
	seen := make(map[int64]bool, len(a)+len(b))
	out := make([]proto.Message, 0, len(a)+len(b))
	for _, list := range [][]proto.Message{a, b} {
		for _, msg := range list {
			if !seen[msg.ID] {
				seen[msg.ID] = true
				out = append(out, msg)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (m *Model) onMessage(msg proto.Message) {
	c := m.convs[msg.Conv]
	if c == nil {
		return
	}
	delete(c.typing, msg.From)
	mine := msg.From == m.me.ID
	if c.Last == nil || msg.ID >= c.Last.ID {
		last := msg
		c.Last = &last // preview and ordering of the chat list
	}
	if c.loaded {
		before := m.totalLines(c)
		n := len(c.msgs)
		c.msgs = mergeMsgs(c.msgs, []proto.Message{msg})
		if len(c.msgs) == n {
			return // duplicate
		}
		switch {
		case mine && c.ID == m.current:
			c.scroll = 0 // own message: jump to the bottom
		case c.scroll > 0:
			c.scroll += m.totalLines(c) - before // keep the view still
		}
	}
	if !mine && !(c.ID == m.current && c.scroll == 0 && c.loaded) {
		c.Unread++
	}
}

func (m *Model) onDeleted(d proto.DeletedData) {
	c := m.convs[d.Conv]
	if c == nil {
		return
	}
	defer func() {
		// The preview showed the deleted message: fall back to the newest
		// one loaded until the server's EvConv brings the real one.
		if c.Last != nil && c.Last.ID == d.Msg {
			c.Last = nil
			if n := len(c.msgs); n > 0 {
				last := c.msgs[n-1]
				c.Last = &last
			}
		}
	}()
	for i, msg := range c.msgs {
		if msg.ID != d.Msg {
			continue
		}
		c.msgs = append(c.msgs[:i:i], c.msgs[i+1:]...)
		switch {
		case c.sel > i:
			c.sel--
		case c.sel == i && c.sel >= len(c.msgs):
			c.sel = len(c.msgs) - 1
		}
		break
	}
}

func (m *Model) dropConv(id int64) {
	if _, ok := m.convs[id]; !ok {
		return
	}
	delete(m.convs, id)
	if m.dialog != nil && m.dialog.conv == id {
		m.dialog = nil
	}
	if m.sideSel == id {
		m.sideSel = 0
	}
	if m.current == id {
		m.current = 0
		if order := m.convOrder(); len(order) > 0 {
			m.openConv(order[0])
		}
	}
	if m.sideSel == 0 {
		m.sideSel = m.current
	}
}

func (m *Model) sendRead(c *conv, id int64) {
	if id <= c.readSent || m.backend == nil {
		return
	}
	if _, err := m.backend.Read(c.ID, id); err == nil {
		c.readSent = id
	}
}

// markRead tells the server the newest message of the open conversation was
// seen, as long as the user is actually looking at the bottom of it.
func (m *Model) markRead() {
	c := m.cur()
	if c == nil || !c.loaded || c.scroll > 0 || m.conn != connOnline || m.w == 0 {
		return
	}
	c.Unread = 0
	if n := len(c.msgs); n > 0 {
		m.sendRead(c, c.msgs[n-1].ID)
	}
}

// typingNames lists who is typing in c right now.
func (m *Model) typingNames(c *conv) []string {
	var names []string
	now := m.now()
	for id, at := range c.typing {
		if now.Sub(at) < typingShown {
			names = append(names, clean(m.users[id].Name, false))
		}
	}
	sort.Strings(names)
	return names
}

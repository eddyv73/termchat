package ui

import (
	"time"

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/proto"
)

// mline is one rendered row of the message list.
type mline struct {
	s   string
	idx int // index into conv.msgs; -1 for spacing and notes
	// When hotW > 0 the row has a clickable part at hotX: the file chip
	// (rgFileRow) or the quoted message (rgQuote).
	hot        regionKind
	hotX, hotW int
}

func (m *Model) stamp(at int64) string {
	t := time.UnixMilli(at).In(m.now().Location())
	y1, m1, d1 := t.Date()
	y2, m2, d2 := m.now().Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return t.Format("15:04")
	}
	return t.Format("02/01 15:04")
}

// fileText is the one-line description of an attachment.
func fileText(f *proto.File, w int) string {
	size := " · " + client.HumanSize(f.Size)
	return fileMark(f.Name) + " " + trunc(clean(f.Name, false), max(w-2-width(size), 4)) + size
}

// msgLines renders every loaded message of c for a pane w cells wide.
func (m *Model) msgLines(c *conv, w int) []mline {
	cw := max(w-2, 4)                  // one-cell gutter on the left, margin on the right
	bw := min(max(cw*3/4, 12), 64, cw) // widest bubble, padding included
	tw := max(bw-2, 2)                 // widest bubble text
	var out []mline

	note := "↑ hay mensajes anteriores"
	switch {
	case !c.loaded || c.loading:
		note = "cargando mensajes…"
	case !c.more && len(c.msgs) == 0:
		note = "Todavía no hay mensajes. Escribe el primero."
	case !c.more:
		note = "— inicio de la conversación —"
	}
	note = trunc(note, cw)
	out = append(out, mline{s: spaces(1+(cw-width(note))/2) + stDim.Render(note), idx: -1})

	for i, msg := range c.msgs {
		mine := msg.From == m.me.ID
		// Consecutive messages from one sender form a group: no gap between
		// them and the name only on the first.
		grouped := i > 0 && c.msgs[i-1].From == msg.From
		if !grouped {
			out = append(out, mline{idx: -1})
		}
		flash := m.flashing(c.ID, msg.ID)
		gut := " "
		switch {
		case flash:
			gut = stWarn.Render("▌")
		case m.focus == focusMessages && c.sel == i:
			gut = stAccent.Render("▌")
		}
		var body []string
		if msg.File != nil {
			body = []string{fileText(msg.File, tw)}
		} else {
			body = wrap(clean(msg.Text, true), tw)
		}
		st, stMeta, stChecks := stTheirs, stTheirsMeta, stTheirsMeta
		if mine {
			st, stMeta, stChecks = stMine, stMineMeta, stMineMeta
		}
		if flash {
			st, stMeta, stChecks = stFlash, stFlashMeta, stFlashMeta
		}
		stBody := st
		if msg.File != nil {
			stBody = st.Bold(true)
		}
		name := ""
		if !mine && !grouped && c.Kind != proto.KindDM {
			name = trunc(clean(msg.FromName, false), tw)
		}
		// The quoted message, when this one answers another.
		qName, qText := m.quoteText(msg.Reply, tw-2)
		// Time, "editado" and, on own messages, ✓ (sent) or ✓✓ (read by
		// every other member).
		meta, checks := m.stamp(msg.At), ""
		if msg.Edited != 0 {
			meta = "editado " + meta
		}
		if mine {
			checks = " ✓"
			if readByAll(c, msg.ID) {
				checks = " ✓✓"
				if !flash {
					stChecks = stRead
				}
			}
		}
		metaW := width(meta) + width(checks)
		metaR := stMeta.Render(meta) + stChecks.Render(checks)
		if metaW > tw {
			metaR = stMeta.Render(trunc(meta+checks, tw))
			metaW = tw
		}
		// The time sits at the end of the last text line when it fits,
		// otherwise on a line of its own inside the bubble.
		last := len(body) - 1
		inline := width(body[last])+2+metaW <= tw
		lw := max(width(name), metaW)
		if msg.Reply != nil {
			lw = max(lw, width(qName)+2, width(qText)+2)
		}
		for j, l := range body {
			lw = max(lw, width(l))
			if j == last && inline {
				lw = max(lw, width(l)+2+metaW)
			}
		}
		lw = min(lw, tw)
		pad := 0
		if mine {
			pad = cw - (lw + 2)
		}
		row := func(content string, hot regionKind) {
			ml := mline{s: gut + spaces(pad) + st.Render(" ") + content + st.Render(" "), idx: i}
			if hot != rgNone {
				ml.hot, ml.hotX, ml.hotW = hot, 1+pad, lw+2
			}
			out = append(out, ml)
		}
		if name != "" {
			row(st.Foreground(nameColor(msg.From)).Bold(true).Render(fit(name, lw)), rgNone)
		}
		if q := msg.Reply; q != nil {
			who := st.GetForeground()
			if !q.Gone && q.From != m.me.ID {
				who = nameColor(q.From)
			}
			bar := st.Foreground(who).Render("▎ ")
			if qName != "" {
				row(bar+st.Foreground(who).Bold(true).Render(fit(qName, lw-2)), rgQuote)
			}
			row(bar+stMeta.Italic(q.Gone).Render(fit(qText, lw-2)), rgQuote)
		}
		hot := rgNone
		if msg.File != nil {
			hot = rgFileRow
		}
		for j, l := range body {
			if j == last && inline {
				gap := lw - width(l) - metaW
				row(stBody.Render(l+spaces(gap))+metaR, hot)
				continue
			}
			row(stBody.Render(fit(l, lw)), hot)
		}
		if !inline {
			row(st.Render(spaces(lw-metaW))+metaR, rgNone)
		}
	}
	return out
}

// quoteText is what the quoted block of an answer shows: who wrote the
// original and one line of it, each at most w cells. The name is empty when
// the original no longer exists.
func (m *Model) quoteText(q *proto.Reply, w int) (name, text string) {
	if q == nil {
		return "", ""
	}
	if q.Gone {
		return "", trunc("mensaje eliminado", w)
	}
	name = clean(q.FromName, false)
	switch {
	case q.From == m.me.ID:
		name = "Tú"
	case name == "":
		name = "usuario"
	}
	text = flat(q.Text)
	switch {
	case q.File:
		text = fileMark(q.Text) + " " + text
	case text == "":
		text = "mensaje"
	}
	return trunc(name, w), trunc(text, w)
}

// snippet is the one-line summary of a message (reply bar, notifications).
func snippet(msg proto.Message) string {
	if msg.File != nil {
		return fileMark(msg.File.Name) + " " + clean(msg.File.Name, false)
	}
	return flat(msg.Text)
}

// readByAll reports whether every other member's read mark has reached
// message id. Conversation.Reads carries one mark per other member (0 when
// they have read nothing), so a missing mark counts as not read.
func readByAll(c *conv, id int64) bool {
	if c.Members < 2 || len(c.Reads) < c.Members-1 {
		return false
	}
	for _, r := range c.Reads {
		if r.Msg < id {
			return false
		}
	}
	return true
}

// flashing reports whether a message is still highlighted after a jump.
func (m *Model) flashing(conv, msg int64) bool {
	return m.flashMsg == msg && m.flashConv == conv && msg != 0 && m.now().Sub(m.flashAt) < flashShown
}

// totalLines is the height of c's message list at the current size.
func (m *Model) totalLines(c *conv) int {
	g := m.geom()
	if !g.ok || c == nil {
		return 0
	}
	return len(m.msgLines(c, m.paneW(g)))
}

// paneW is the conversation pane width even while the sidebar covers it.
func (m *Model) paneW(g geom) int {
	if g.showMain {
		return g.mainW
	}
	return m.w
}

func (m *Model) msgH() int {
	g := m.geom()
	return max(g.msgH, 1)
}

// renderMessages returns the g.msgH visible rows and records their regions.
func (m *Model) renderMessages(g geom, c *conv) []string {
	out := make([]string, g.msgH)
	w := g.mainW
	if c == nil {
		text := "Sin conversaciones todavía"
		switch m.conn {
		case connConnecting:
			text = "Conectando con el servidor…"
		case connOffline:
			text = "Sin conexión con el servidor"
		}
		text = trunc(text, w-2)
		for i := range out {
			out[i] = spaces(w)
		}
		out[g.msgH/2] = fit(spaces((w-width(text))/2)+stDim.Render(text), w)
		return out
	}
	lines := m.msgLines(c, w)
	c.scroll = min(max(c.scroll, 0), max(len(lines)-g.msgH, 0))
	end := len(lines) - c.scroll
	start := max(end-g.msgH, 0)
	top := g.msgH - (end - start) // blank rows above when the list is short
	for i := range out {
		k := start + i - top
		if i < top || k >= end {
			out[i] = spaces(w)
			continue
		}
		l := lines[k]
		out[i] = fit(l.s, w)
		if l.idx < 0 {
			continue
		}
		y := g.msgY + i
		m.add(region{x: g.mainX, y: y, w: w, h: 1, kind: rgMsg, idx: l.idx})
		if l.hotW > 0 {
			m.add(region{x: g.mainX + l.hotX, y: y, w: l.hotW, h: 1, kind: l.hot, idx: l.idx})
		}
	}
	return out
}

// scrollMsgs moves the message view by delta lines (positive: older) and
// asks for the previous page when the top is reached.
func (m *Model) scrollMsgs(delta int) {
	c := m.cur()
	if c == nil {
		return
	}
	maxScroll := max(m.totalLines(c)-m.msgH(), 0)
	c.scroll = min(max(c.scroll+delta, 0), maxScroll)
	m.maybeLoadOlder(c, maxScroll)
}

func (m *Model) maybeLoadOlder(c *conv, maxScroll int) {
	if c.scroll >= maxScroll && c.loaded && c.more && !c.loading && len(c.msgs) > 0 {
		m.requestHistory(c, c.msgs[0].ID)
	}
}

// revealSel scrolls so the selected message is fully visible.
func (m *Model) revealSel() {
	c := m.cur()
	g := m.geom()
	if c == nil || !g.ok || c.sel < 0 {
		return
	}
	lines := m.msgLines(c, m.paneW(g))
	first, last := -1, -1
	for i, l := range lines {
		if l.idx == c.sel {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	if first < 0 {
		return
	}
	h := max(g.msgH, 1)
	maxScroll := max(len(lines)-h, 0)
	c.scroll = min(max(c.scroll, 0), maxScroll)
	end := len(lines) - c.scroll
	start := max(end-h, 0)
	switch {
	case c.sel == 0:
		c.scroll = maxScroll // show the note above the first message too
	case first < start:
		c.scroll = len(lines) - (first + h)
	case last >= end:
		c.scroll = len(lines) - (last + 1)
	}
	c.scroll = min(max(c.scroll, 0), maxScroll)
	m.maybeLoadOlder(c, maxScroll)
}

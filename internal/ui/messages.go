package ui

import (
	"time"

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/proto"
)

// mline is one rendered row of the message list.
type mline struct {
	s     string
	idx   int // index into conv.msgs; -1 for spacing and notes
	fileX int // when fileW > 0 the row has a clickable file chip at fileX
	fileW int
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
		gut := " "
		if m.focus == focusMessages && c.sel == i {
			gut = stAccent.Render("▌")
		}
		var body []string
		if msg.File != nil {
			body = []string{fileText(msg.File, tw)}
		} else {
			body = wrap(clean(msg.Text, true), tw)
		}
		st, stMeta := stTheirs, stTheirsMeta
		if mine {
			st, stMeta = stMine, stMineMeta
		}
		if msg.File != nil {
			st = st.Bold(true)
		}
		name := ""
		if !mine && !grouped && c.Kind != proto.KindDM {
			name = trunc(clean(msg.FromName, false), tw)
		}
		meta := m.stamp(msg.At)
		if mine {
			meta += " ✓"
		}
		meta = trunc(meta, tw)
		// The time sits at the end of the last text line when it fits,
		// otherwise on a line of its own inside the bubble.
		last := len(body) - 1
		inline := width(body[last])+2+width(meta) <= tw
		lw := max(width(name), width(meta))
		for j, l := range body {
			lw = max(lw, width(l))
			if j == last && inline {
				lw = max(lw, width(l)+2+width(meta))
			}
		}
		lw = min(lw, tw)
		pad := 0
		if mine {
			pad = cw - (lw + 2)
		}
		row := func(content string, file bool) {
			ml := mline{s: gut + spaces(pad) + st.Render(" ") + content + st.Render(" "), idx: i}
			if file {
				ml.fileX, ml.fileW = 1+pad, lw+2
			}
			out = append(out, ml)
		}
		if name != "" {
			row(nameStyle(msg.From).Render(fit(name, lw)), false)
		}
		for j, l := range body {
			if j == last && inline {
				gap := lw - width(l) - width(meta)
				row(st.Render(l+spaces(gap))+stMeta.Render(meta), msg.File != nil)
				continue
			}
			row(st.Render(fit(l, lw)), msg.File != nil)
		}
		if !inline {
			row(st.Render(spaces(lw-width(meta)))+stMeta.Render(meta), false)
		}
	}
	return out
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
		if l.fileW > 0 {
			m.add(region{x: g.mainX + l.fileX, y: y, w: l.fileW, h: 1, kind: rgFileRow, idx: l.idx})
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

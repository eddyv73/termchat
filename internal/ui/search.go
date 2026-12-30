package ui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/eddyv73/termchat/internal/proto"
)

const (
	searchPage = 30
	// searchAuto is how many empty pages in a row are followed without
	// asking: the server scans a bounded number of messages per request, so
	// an empty page with More set is not the end.
	searchAuto = 5
)

// searchState is what the search dialog knows.
type searchState struct {
	conv int64 // the chat the dialog was opened from; 0 when there was none
	all  bool  // scope: every chat instead of that one
	// The listed results and the request they answer.
	query     string
	results   []proto.Message
	more      bool
	next      int64
	asked     string // query of the request in flight
	appending bool   // the request in flight continues the list
	auto      int    // empty pages followed on their own so far
	following bool   // the request being sent is one of those
}

// showSearch opens the search dialog, scoped to chat conv when there is one.
func (m *Model) showSearch(conv int64) tea.Cmd {
	st := &searchState{conv: conv}
	if m.convs[conv] == nil {
		st.conv, st.all = 0, true
	}
	d := &dialog{kind: dlgSearch, title: "Buscar mensajes", wide: true, hasInput: true, hasList: true,
		input: newInput("texto a buscar"), search: st}
	d.input.CharLimit = 100
	d.onSubmit = func(m *Model, d *dialog) tea.Cmd { return m.runSearch(d, false) }
	d.onPick = func(m *Model, d *dialog, it dlgItem) tea.Cmd { return m.openResult(d, it.id) }
	d.keys = map[string]func(m *Model) tea.Cmd{"ctrl+t": (*Model).toggleSearchScope}
	d.searchChrome(m)
	m.dialog = d.start()
	return d.focusCmd()
}

// searchChrome sets the texts and buttons that depend on the scope and on
// whether there are more results to ask for.
func (d *dialog) searchChrome(m *Model) {
	st := d.search
	scope := "todos"
	if c := m.convs[st.conv]; c != nil && !st.all {
		scope = "este chat"
		d.inputLabel = "Buscar en " + m.convLabel(c) + " (ctrl+t: en todos los chats)"
	} else if c != nil {
		d.inputLabel = "Buscar en todos tus chats (ctrl+t: solo en " + m.convLabel(c) + ")"
	} else {
		d.inputLabel = "Buscar en todos tus chats"
	}
	focused := ""
	if d.focus == dfButtons && d.btn < len(d.buttons) {
		focused = d.buttons[d.btn].label
	}
	d.buttons = nil
	if m.convs[st.conv] != nil {
		d.buttons = append(d.buttons, dlgButton{label: "en: " + scope, act: (*Model).toggleSearchScope})
	}
	if st.more {
		d.buttons = append(d.buttons, dlgButton{label: "cargar más", act: func(m *Model) tea.Cmd { return m.runSearch(m.dialog, true) }})
	}
	d.buttons = append(d.buttons, dlgButton{label: "cerrar", act: closeDialog})
	d.btn = min(d.btn, len(d.buttons)-1)
	for i, b := range d.buttons {
		if b.label == focused {
			d.btn = i
		}
	}
	switch {
	case st.query == "":
		d.listTitle, d.emptyText = "", "Escribe al menos 2 caracteres y pulsa enter."
	case len(st.results) == 0 && st.more:
		d.listTitle, d.emptyText = "", "Nada todavía para «"+st.query+"»; quedan mensajes más antiguos: cargar más."
	case len(st.results) == 0:
		d.listTitle, d.emptyText = "", "Sin resultados para «"+st.query+"»."
	default:
		d.listTitle = "Resultados de «" + st.query + "», del más reciente al más antiguo"
		if st.more {
			d.listTitle += " · hay más"
		}
	}
}

func (m *Model) toggleSearchScope() tea.Cmd {
	d := m.dialog
	if d == nil || d.search == nil || m.convs[d.search.conv] == nil {
		return nil
	}
	d.search.all = !d.search.all
	d.searchChrome(m)
	// The list on screen answered the other scope: ask again.
	if q := strings.TrimSpace(d.input.Value()); utf8.RuneCountInString(q) >= 2 {
		return m.runSearch(d, false)
	}
	return nil
}

// runSearch asks the server: a new search with what is typed, or (more) the
// next page of the listed one.
func (m *Model) runSearch(d *dialog, more bool) tea.Cmd {
	st := d.search
	if st == nil || d.ref != "" {
		return nil
	}
	if !st.following {
		st.auto = 0
	}
	q, before := strings.TrimSpace(d.input.Value()), int64(0)
	if more {
		if !st.more {
			return nil
		}
		q, before = st.query, st.next
	}
	if n := utf8.RuneCountInString(q); n < 2 || n > 100 {
		d.err = "Escribe entre 2 y 100 caracteres."
		return nil
	}
	var conv int64
	if !st.all {
		conv = st.conv
	}
	ref, err := m.backend.Search(q, conv, before, searchPage)
	if err != nil {
		d.err = err.Error()
		return nil
	}
	d.ref, d.err, d.note, d.busy = ref, "", "", "buscando…"
	st.asked, st.appending = q, more
	m.pending[ref] = pendingReq{kind: "search"}
	return nil
}

// onSearch lists the results of the request the open dialog is waiting for.
func (m *Model) onSearch(sd proto.SearchData, ref string) {
	d := m.dialog.byRef(ref)
	if d == nil || d.search == nil {
		return
	}
	st := d.search
	d.ref, d.busy, d.err = "", "", ""
	first := len(st.results)
	if !st.appending {
		st.results, first = nil, 0
		d.sel, d.scroll = 0, 0
	}
	st.query = st.asked
	st.results = append(st.results, sd.Messages...)
	st.more, st.next = sd.More, sd.Next
	d.items = d.items[:0]
	for _, msg := range st.results {
		d.items = append(d.items, m.resultItem(msg, st.query))
	}
	d.searchChrome(m)
	if len(sd.Messages) == 0 && st.more && st.auto < searchAuto {
		// Nothing in the stretch the server scanned: keep going.
		st.auto++
		st.following = true
		m.runSearch(d, true)
		st.following = false
		if d.ref != "" {
			return
		}
	}
	switch {
	case len(sd.Messages) > 0:
		// Straight to the results: Enter opens the first new one.
		d.sel = min(first, len(d.items)-1)
		d.setFocus(dfList)
		d.move(0)
	case len(d.items) == 0 || d.focus == dfButtons && !st.more:
		d.setFocus(dfInput)
	}
	if st.appending && len(sd.Messages) == 0 && !st.more {
		d.note = "No hay más resultados."
	}
}

// resultItem is the row of one match: the matching line with the match
// highlighted and, dimmed on the right, chat, author and time.
func (m *Model) resultItem(msg proto.Message, query string) dlgItem {
	text := msg.Text
	if msg.File != nil {
		text = fileMark(msg.File.Name) + " " + msg.File.Name
	}
	line, from, to := matchLine(text, query)
	chat := "chat"
	if c := m.convs[msg.Conv]; c != nil {
		chat = m.convName(c)
	}
	who := clean(msg.FromName, false)
	if msg.From == m.me.ID {
		who = "Tú"
	}
	return dlgItem{id: msg.ID, label: string(line), hint: chat + " · " + who + " · " + m.stamp(msg.At),
		rich: func(w int, st lipgloss.Style) string { return highlight(line, from, to, w, st) }}
}

// openResult goes to the conversation and message of a result.
func (m *Model) openResult(d *dialog, id int64) tea.Cmd {
	for _, msg := range d.search.results {
		if msg.ID == id {
			m.dialog = nil
			return m.jumpTo(msg.Conv, msg.ID)
		}
	}
	return nil
}

// fold maps a rune to what the search compares: lower case, without the
// accents of Spanish and its neighbours. It is one rune to one rune, so
// positions in the folded text are positions in the original.
func fold(r rune) rune {
	r = unicode.ToLower(r)
	switch r {
	case 'á', 'à', 'ä', 'â', 'ã', 'å':
		return 'a'
	case 'é', 'è', 'ë', 'ê':
		return 'e'
	case 'í', 'ì', 'ï', 'î':
		return 'i'
	case 'ó', 'ò', 'ö', 'ô', 'õ':
		return 'o'
	case 'ú', 'ù', 'ü', 'û':
		return 'u'
	case 'ñ':
		return 'n'
	case 'ç':
		return 'c'
	}
	return r
}

func foldRunes(s string) []rune {
	r := []rune(s)
	for i := range r {
		r[i] = fold(r[i])
	}
	return r
}

// matchLine picks the line of text to show for a search and where the match
// is in it, as rune positions [from, to). When the match cannot be located
// (the server folds more than this client does) it returns the whole text on
// one line and from = -1.
func matchLine(text, query string) (line []rune, from, to int) {
	q := foldRunes(strings.TrimSpace(clean(query, false)))
	if len(q) > 0 {
		for _, l := range strings.Split(clean(text, true), "\n") {
			l = strings.TrimSpace(l)
			lr, fr := []rune(l), foldRunes(l)
			for i := 0; i+len(q) <= len(fr); i++ {
				if string(fr[i:i+len(q)]) == string(q) {
					return lr, i, i + len(q)
				}
			}
		}
	}
	return []rune(flat(text)), -1, -1
}

// highlight renders line in exactly w cells with the runes [from, to)
// standing out. A long line is cut on the left as well, so the match is
// always in view.
func highlight(line []rune, from, to, w int, st lipgloss.Style) string {
	if from < 0 || to > len(line) || from >= to {
		return st.Render(fit(trunc(string(line), w), w))
	}
	pre, mid, post := string(line[:from]), string(line[from:to]), string(line[to:])
	if width(pre)+width(mid) > w-1 {
		// Keep about a third of the row for what comes before the match.
		r := line[:from]
		for len(r) > 0 && width(string(r)) > max(w/3-1, 0) {
			r = r[1:]
		}
		pre = "…" + string(r)
	}
	pre = trunc(pre, w)
	used := width(pre)
	mid = trunc(mid, w-used)
	used += width(mid)
	post = trunc(post, w-used)
	used += width(post)
	hi := st.Foreground(cAmber).Bold(true).Underline(true)
	return st.Render(pre) + hi.Render(mid) + st.Render(post+spaces(w-used))
}

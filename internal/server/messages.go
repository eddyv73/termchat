package server

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/eddyv73/termchat/internal/proto"
)

const (
	defaultSearch  = 30
	maxSearch      = 100
	minSearchChars = 2
	maxSearchChars = 100
	// searchScanMax bounds how many messages one CmdSearch decrypts. Bodies
	// are sealed, so searching means opening each one; the client continues
	// from SearchData.Next.
	searchScanMax = 3000
)

// cleanText applies the text rules of the protocol: line breaks become "\n",
// every other control character is dropped, the ends are trimmed, and what
// is left must be 1-4000 characters.
func cleanText(text string) (string, error) {
	if !utf8.ValidString(text) {
		return "", errBadRequest("El mensaje no es texto válido.")
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\r':
			return '\n'
		case r == '\n':
			return r
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, text)
	text = strings.TrimSpace(text)
	if n := utf8.RuneCountInString(text); n < 1 || n > maxTextChars {
		return "", errBadRequest("El mensaje debe tener entre 1 y 4000 caracteres.")
	}
	return text, nil
}

// checkReplyTarget verifies that replyTo (0 = no reply) is a message of conv.
func (s *Server) checkReplyTarget(conv, replyTo int64) error {
	if replyTo == 0 {
		return nil
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id = ? AND conv_id = ?`, replyTo, conv).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return errNotFound("El mensaje al que respondes no existe en esta conversación.")
	}
	return nil
}

func (s *Server) cmdEdit(c *conn, env proto.Envelope) error {
	d, err := decode[proto.EditData](env)
	if err != nil {
		return err
	}
	notFound := errNotFound("El mensaje no existe.")
	msg, ok, err := s.messageByID(d.Msg)
	if err != nil {
		return err
	}
	if !ok {
		return notFound
	}
	// Outside the conversation a message is invisible.
	member, err := s.isMember(msg.Conv, c.user.ID)
	if err != nil {
		return err
	}
	if !member {
		return notFound
	}
	if msg.From != c.user.ID {
		return errForbidden("Solo quien escribió el mensaje puede editarlo.")
	}
	if msg.File != nil {
		return errBadRequest("Los mensajes con archivo no se pueden editar.")
	}
	text, err := cleanText(d.Text)
	if err != nil {
		return err
	}
	if text == msg.Text {
		// Nothing changed: confirm to the sender without marking the
		// message as edited or bothering the other members.
		c.enqueue(pack(proto.EvEdited, env.Ref, msg))
		return nil
	}
	sealed, err := s.sealBody(msg.ID, msgBody{Text: text})
	if err != nil {
		return err
	}
	edited := nowMillis()
	if _, err := s.db.Exec(`UPDATE messages SET body = ?, edited = ? WHERE id = ?`, sealed, edited, msg.ID); err != nil {
		return err
	}
	msg.Text, msg.Edited = text, edited
	s.toMembers(msg.Conv, proto.EvEdited, msg, c, env.Ref)
	return nil
}

func (s *Server) cmdMute(c *conn, env proto.Envelope) error {
	d, err := decode[proto.MuteData](env)
	if err != nil {
		return err
	}
	if _, err := s.requireMember(d.Conv, c.user.ID); err != nil {
		return err
	}
	if _, err := s.db.Exec(`UPDATE members SET muted = ? WHERE conv_id = ? AND user_id = ?`, d.On, d.Conv, c.user.ID); err != nil {
		return err
	}
	view, err := s.convView(d.Conv, c.user.ID)
	if err != nil {
		return err
	}
	plain := pack(proto.EvConv, "", view)
	for oc := range s.conns[c.user.ID] {
		if oc == c && env.Ref != "" {
			oc.enqueue(pack(proto.EvConv, env.Ref, view))
		} else {
			oc.enqueue(plain)
		}
	}
	return nil
}

func (s *Server) cmdSearch(c *conn, env proto.Envelope) error {
	d, err := decode[proto.SearchReq](env)
	if err != nil {
		return err
	}
	query := strings.TrimSpace(d.Query)
	needle := foldText(query)
	if n := utf8.RuneCountInString(query); !utf8.ValidString(query) || n < minSearchChars || n > maxSearchChars || needle == "" {
		return errBadRequest("La búsqueda debe tener entre 2 y 100 caracteres.")
	}
	limit := d.Limit
	if limit <= 0 {
		limit = defaultSearch
	}
	if limit > maxSearch {
		limit = maxSearch
	}
	q := msgSelect
	var args []any
	if d.Conv != 0 {
		if _, err := s.requireMember(d.Conv, c.user.ID); err != nil {
			return err
		}
		q += `WHERE g.conv_id = ?`
		args = append(args, d.Conv)
	} else {
		q += `WHERE g.conv_id IN (SELECT conv_id FROM members WHERE user_id = ?)`
		args = append(args, c.user.ID)
	}
	if d.Before > 0 {
		q += ` AND g.id < ?`
		args = append(args, d.Before)
	}
	budget := s.searchScan
	if budget <= 0 {
		budget = searchScanMax
	}
	// One row beyond the budget tells whether anything is left after it.
	q += ` ORDER BY g.id DESC LIMIT ?`
	args = append(args, budget+1)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := proto.SearchData{Query: query, Conv: d.Conv, Messages: []proto.Message{}}
	var refs []int64
	var last int64 // the oldest message examined so far
	for scanned := 0; rows.Next(); scanned++ {
		if scanned == budget {
			out.More = true // budget spent with rows left
			break
		}
		m, replyTo, err := s.scanMessage(rows)
		if err != nil {
			if m.ID == 0 {
				return err // the row itself could not be read
			}
			last = m.ID
			// One unreadable body must not break search for everyone.
			s.log.Printf("error interno: %v", err)
			continue
		}
		last = m.ID
		hay := m.Text
		if m.File != nil {
			hay = m.File.Name
		}
		if !strings.Contains(foldText(hay), needle) {
			continue
		}
		out.Messages = append(out.Messages, m)
		refs = append(refs, replyTo)
		if len(out.Messages) == limit {
			out.More = rows.Next()
			break
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if out.More {
		out.Next = last
	}
	if err := s.attachReplies(refs, func(i int, r *proto.Reply) { out.Messages[i].Reply = r }); err != nil {
		return err
	}
	c.enqueue(pack(proto.EvSearch, env.Ref, out))
	return nil
}

// foldTable maps lower-case accented Latin letters to their base letter.
var foldTable = func() map[rune]rune {
	t := map[rune]rune{}
	for base, variants := range map[rune]string{
		'a': "áàäâãåā",
		'c': "çćč",
		'e': "éèëêēė",
		'i': "íìïîī",
		'n': "ñń",
		'o': "óòöôõō",
		'u': "úùüûū",
		'y': "ýÿ",
	} {
		for _, v := range variants {
			t[v] = base
		}
	}
	return t
}()

// foldText lower-cases s and strips accents, so "Canción" and "cancion"
// compare equal. Whitespace runs collapse into one space, which lets a
// query match across a line break.
func foldText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		if r >= 0x0300 && r <= 0x036f {
			continue // combining accents of decomposed text
		}
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		r = unicode.ToLower(r)
		if f, ok := foldTable[r]; ok {
			r = f
		}
		b.WriteRune(r)
	}
	return b.String()
}

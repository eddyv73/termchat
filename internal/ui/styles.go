package ui

import (
	"image/color"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

var (
	cBlue  = lipgloss.Color("#2C6BED")
	cGray  = lipgloss.Color("#3A3A3C")
	cDim   = lipgloss.Color("#8E8E93")
	cGreen = lipgloss.Color("#30D158")
	cAmber = lipgloss.Color("#FFD60A")
	cRed   = lipgloss.Color("#FF6961")
	cBar   = lipgloss.Color("#1C1C1E")
	cPanel = lipgloss.Color("#2C2C2E")
	cWhite = lipgloss.Color("#FFFFFF")

	stMine     = lipgloss.NewStyle().Background(cBlue).Foreground(cWhite)
	stTheirs   = lipgloss.NewStyle().Background(cGray).Foreground(cWhite)
	stMineMeta = lipgloss.NewStyle().Background(cBlue).Foreground(lipgloss.Color("#C7D8FB"))
	// stRead is the ✓✓ of a message everybody has read, on the own bubble.
	stRead = lipgloss.NewStyle().Background(cBlue).Foreground(lipgloss.Color("#7DF9AA")).Bold(true)
	// A message just reached by a jump is shown like this for a moment.
	stFlash      = lipgloss.NewStyle().Background(cAmber).Foreground(lipgloss.Color("#000000"))
	stFlashMeta  = lipgloss.NewStyle().Background(cAmber).Foreground(lipgloss.Color("#3A3A3C"))
	stTheirsMeta = lipgloss.NewStyle().Background(cGray).Foreground(cDim)
	stPlain      = lipgloss.NewStyle()
	stDim        = lipgloss.NewStyle().Foreground(cDim)
	stBold       = lipgloss.NewStyle().Bold(true)
	stBar        = lipgloss.NewStyle().Background(cBar).Foreground(cWhite)
	stBarBold    = lipgloss.NewStyle().Background(cBar).Foreground(cWhite).Bold(true)
	stBarDim     = lipgloss.NewStyle().Background(cBar).Foreground(cDim)
	stSection    = lipgloss.NewStyle().Foreground(cDim).Bold(true)
	stGroup      = lipgloss.NewStyle().Foreground(lipgloss.Color("#64D2FF")).Bold(true)
	stBadge      = lipgloss.NewStyle().Background(cGreen).Foreground(lipgloss.Color("#000000")).Bold(true)
	stBadgeMuted = lipgloss.NewStyle().Background(cGray).Foreground(cDim)
	stCurrent    = lipgloss.NewStyle().Background(cGray).Foreground(cWhite).Bold(true)
	stSelect     = lipgloss.NewStyle().Background(cBlue).Foreground(cWhite).Bold(true)
	stButton     = lipgloss.NewStyle().Foreground(cBlue).Bold(true)
	stAccent     = lipgloss.NewStyle().Foreground(cBlue)
	stWarn       = lipgloss.NewStyle().Foreground(cAmber)
	stDanger     = lipgloss.NewStyle().Foreground(cRed)
	stOnline     = lipgloss.NewStyle().Foreground(cGreen)
	stUnread     = lipgloss.NewStyle().Foreground(cAmber).Bold(true)
	stPanel      = lipgloss.NewStyle().Background(cPanel).Foreground(cWhite)
	stPanelDim   = lipgloss.NewStyle().Background(cPanel).Foreground(cDim)
	stPanelHi    = lipgloss.NewStyle().Background(cBlue).Foreground(cWhite).Bold(true)
)

// nameColors tell senders apart in channels and groups; all are readable
// on the gray bubble. The colour depends only on the user ID, so it is the
// same for everyone and stable.
var nameColors = []string{"#FF9F0A", "#30D158", "#64D2FF", "#FF6482", "#BF5AF2", "#FFD60A", "#66D4CF", "#FF8A65"}

// nameColor is the colour that stands for a user wherever their name shows.
func nameColor(user int64) color.Color {
	return lipgloss.Color(nameColors[int(uint64(user)%uint64(len(nameColors)))])
}

// flat puts text on one line: line breaks and runs of blanks become one
// space (chat-list previews, quotes, notifications).
func flat(s string) string { return strings.Join(strings.Fields(clean(s, false)), " ") }

func spaces(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat(" ", n)
}

// width is the display width of s in terminal cells, ignoring ANSI codes.
func width(s string) int { return ansi.StringWidth(s) }

// trunc shortens s to at most w cells, ending in … when it was cut.
func trunc(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return ansi.Truncate(s, w, "…")
}

// fit returns s cut or padded with spaces to exactly w cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if width(s) > w {
		s = ansi.Truncate(s, w, "")
	}
	return s + spaces(w-width(s))
}

// clean removes control characters (including escape sequences' ESC) from
// text that came from the network, so it cannot drive the terminal. Newlines
// are kept when multiline is true.
func clean(s string, multiline bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && multiline:
			return r
		case r == '\t' || r == '\n':
			return ' '
		case unicode.IsControl(r), r == '\u200e', r == '\u200f', r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069':
			return -1
		}
		return r
	}, s)
}

// wrap breaks s into lines no wider than w cells, splitting on spaces and
// hard-breaking words longer than a line.
func wrap(s string, w int) []string {
	w = max(w, 2)
	var out []string
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, word := range strings.Fields(para) {
			for width(word) > w {
				if line != "" {
					out = append(out, line)
					line = ""
				}
				head := ansi.Truncate(word, w, "")
				if head == "" { // a single cluster wider than the line
					head = word
				}
				out = append(out, head)
				word = word[len(head):]
			}
			switch {
			case word == "":
			case line == "":
				line = word
			case width(line)+1+width(word) <= w:
				line += " " + word
			default:
				out = append(out, line)
				line = word
			}
		}
		out = append(out, line)
	}
	return out
}

// overlay draws box (a block of equally wide lines) on top of base at x, y.
func overlay(base []string, box []string, x, y int) {
	if len(box) == 0 {
		return
	}
	bw := width(box[0])
	for i, line := range box {
		row := y + i
		if row < 0 || row >= len(base) {
			continue
		}
		b := base[row]
		left := fit(b, x)
		right := ""
		if width(b) > x+bw {
			right = ansi.TruncateLeft(b, x+bw, "")
		}
		base[row] = left + "\x1b[0m" + line + "\x1b[0m" + right
	}
}

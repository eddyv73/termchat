package ui

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/proto"
)

// notice is one desktop notification.
type notice struct{ title, body string }

const (
	noticeTitleLen = 60
	noticeBodyLen  = 120
)

// noticeText prepares text that came from other users for a notification:
// one line, no control characters or escape sequences, at most n runes.
func noticeText(s string, n int) string {
	s = flat(s)
	if r := []rune(s); len(r) > n {
		s = strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}

// noticeFor describes a message: who sent it (and in which group), and its
// text cut short or the name of its file.
func (m *Model) noticeFor(c *conv, msg proto.Message) notice {
	title := clean(msg.FromName, false)
	if title == "" {
		title = "termchat"
	}
	if isGroup(c) {
		title += " en " + m.convName(c)
	}
	body := msg.Text
	if msg.File != nil {
		body = msg.File.Name
	}
	return notice{title: noticeText(title, noticeTitleLen), body: noticeText(body, noticeBodyLen)}
}

// notifyMethod is how a notification reaches the desktop.
type notifyMethod int

const (
	notifyNone      notifyMethod = iota
	notifyOSC9                   // ESC ] 9 ; text BEL (iTerm2, kitty and others)
	notifyOSC777                 // ESC ] 777 ; notify ; title ; body BEL (Ghostty, WezTerm, foot, VTE, rxvt)
	notifyOsascript              // macOS: osascript, for terminals without either
	notifySend                   // Linux: notify-send
)

// pickNotify chooses the method for this terminal and system. Terminals
// known to show notifications get the escape sequence, which also works over
// SSH. Otherwise a local tool is used, unless the session is remote (it
// would notify the wrong machine).
func pickNotify(goos string, env func(string) string, has func(string) bool) notifyMethod {
	term, prog := env("TERM"), env("TERM_PROGRAM")
	// A multiplexer swallows the sequences unless told to pass them through.
	mux := env("TMUX") != "" || env("STY") != "" || strings.HasPrefix(term, "screen") || strings.HasPrefix(term, "tmux")
	if !mux {
		switch {
		case prog == "iTerm.app", env("KITTY_WINDOW_ID") != "", term == "xterm-kitty":
			return notifyOSC9
		case prog == "ghostty", term == "xterm-ghostty", prog == "WezTerm", env("VTE_VERSION") != "",
			strings.HasPrefix(term, "foot"), strings.HasPrefix(term, "rxvt"):
			return notifyOSC777
		}
	}
	remote := env("SSH_CONNECTION") != "" || env("SSH_TTY") != ""
	if !remote {
		switch {
		case goos == "darwin" && has("osascript"):
			return notifyOsascript // Apple_Terminal and others that ignore the sequences
		case goos != "darwin" && goos != "windows" && has("notify-send"):
			return notifySend
		}
	}
	if mux || goos == "windows" || term == "" || term == "dumb" || term == "linux" {
		return notifyNone
	}
	return notifyOSC9 // ignored by terminals that do not know it
}

// oscField makes text safe inside an OSC sequence: no control characters
// (so it cannot end the sequence or start another) and, for fields that are
// followed by others, no separator.
func oscField(s string, last bool) string {
	s = clean(s, false)
	if !last {
		s = strings.ReplaceAll(s, ";", ",")
	}
	return s
}

// oscNotice is the escape sequence that raises a notification.
func oscNotice(method notifyMethod, title, body string) string {
	switch method {
	case notifyOSC9:
		// One text only. The title goes first, which also keeps the payload
		// from starting with the "digit ;" of the ConEmu-style subcommands.
		return "\x1b]9;" + oscField(title, false) + ": " + oscField(body, true) + "\a"
	case notifyOSC777:
		return "\x1b]777;notify;" + oscField(title, false) + ";" + oscField(body, true) + "\a"
	}
	return ""
}

// notifyCommand is the program and arguments for the methods that run one.
// The text only ever travels as separate arguments: there is no shell, and
// for AppleScript it is read from argv, never pasted into the script.
func notifyCommand(method notifyMethod, title, body string) (string, []string) {
	title, body = clean(title, false), clean(body, false)
	switch method {
	case notifyOsascript:
		return "osascript", []string{
			"-e", "on run argv",
			"-e", "display notification (item 3 of argv) with title (item 2 of argv)",
			"-e", "end run",
			// A fixed first argument, so text starting with "-" is never
			// taken for an option.
			"termchat", title, body,
		}
	case notifySend:
		// Many notification daemons read the body as markup.
		body = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(body)
		return "notify-send", []string{"--app-name=termchat", "--", title, body}
	}
	return "", nil
}

// defaultNotifier builds the notifier of a Model that was given none (the
// tests replace it so nothing ever leaves the process).
var defaultNotifier = systemNotifier

// systemNotifier returns the function that raises notifications on this
// machine. It never blocks the interface and failures are ignored.
func systemNotifier() func(title, body string) tea.Cmd {
	method := pickNotify(runtime.GOOS, os.Getenv, func(name string) bool {
		_, err := exec.LookPath(name)
		return err == nil
	})
	return func(title, body string) tea.Cmd {
		switch method {
		case notifyOSC9, notifyOSC777:
			return tea.Raw(oscNotice(method, title, body))
		case notifyOsascript, notifySend:
			name, args := notifyCommand(method, title, body)
			return func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = exec.CommandContext(ctx, name, args...).Run()
				return nil
			}
		}
		return nil
	}
}

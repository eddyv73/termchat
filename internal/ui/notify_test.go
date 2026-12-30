package ui

import tea "charm.land/bubbletea/v2"

// No test may raise a real desktop notification: models built without a
// Notifier get one that does nothing.
func init() {
	defaultNotifier = func() func(title, body string) tea.Cmd {
		return func(string, string) tea.Cmd { return nil }
	}
}

package client

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// EnvNotify set to "0" (or "off", "false", "no") forces desktop
// notifications off whatever the saved setting says.
const EnvNotify = "TERMCHAT_NOTIFY"

// Settings are the user's preferences of this client, kept between launches
// next to the session. They are not tied to an account or a server.
type Settings struct {
	// NoNotify turns desktop notifications off (they are on by default).
	NoNotify bool `json:"no_notify,omitempty"`
}

func settingsPath(dir string) string { return filepath.Join(dir, "settings.json") }

// LoadSettings reads the saved settings from dir. A missing file gives the
// defaults; so does an unreadable one, together with the error.
func LoadSettings(dir string) (Settings, error) {
	var s Settings
	b, err := os.ReadFile(settingsPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return Settings{}, err
	}
	return s, nil
}

// SaveSettings writes the settings to dir.
func SaveSettings(dir string, s Settings) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(settingsPath(dir), b)
}

// NotifyForcedOff reports whether the environment turns notifications off.
func NotifyForcedOff() bool {
	switch os.Getenv(EnvNotify) {
	case "0", "off", "false", "no":
		return true
	}
	return false
}

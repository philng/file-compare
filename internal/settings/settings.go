// Package settings remembers the last folders and options used, in a small
// JSON file in the user's config folder.
package settings

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Settings are the values remembered between runs.
type Settings struct {
	Original         string  `json:"original,omitempty"`
	New              string  `json:"new,omitempty"`
	Output           string  `json:"output,omitempty"`
	ThresholdPercent float64 `json:"threshold_percent,omitempty"`
	CopyMissing      bool    `json:"copy_missing,omitempty"`
}

// Store reads and writes Settings at Path. A zero Path disables saving.
type Store struct {
	Path string
}

// DefaultStore uses <user config dir>/av1compare/settings.json, or
// $AV1COMPARE_CONFIG_DIR/settings.json when that is set.
func DefaultStore() *Store {
	dir := os.Getenv("AV1COMPARE_CONFIG_DIR")
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return &Store{}
		}
		dir = filepath.Join(base, "av1compare")
	}
	return &Store{Path: filepath.Join(dir, "settings.json")}
}

// Load returns the saved settings, or zero Settings if there are none.
func (s *Store) Load() (Settings, error) {
	var v Settings
	if s == nil || s.Path == "" {
		return v, nil
	}
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	err = json.Unmarshal(b, &v)
	return v, err
}

// Save writes the settings, creating the folder if needed.
func (s *Store) Save(v Settings) error {
	if s == nil || s.Path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.Path)
}

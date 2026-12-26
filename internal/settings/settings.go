// Package settings remembers the last folders and options used, in a small
// JSON file in the user's config folder.
package settings

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/philng/file-compare/engine"
)

// Settings are the values remembered between runs.
type Settings struct {
	Original string `json:"original,omitempty"`
	New      string `json:"new,omitempty"`
	Output   string `json:"output,omitempty"`
	// AutoFolders means only Original is chosen, and New and Output are
	// made beside it as <Original>-encoded and <Original>-merged.
	AutoFolders      bool    `json:"auto_folders,omitempty"`
	ThresholdPercent float64 `json:"threshold_percent,omitempty"`
	IncludeMissing   bool    `json:"include_missing,omitempty"`
	// Encode screen choices.
	EncodePreset     string  `json:"encode_preset,omitempty"`
	EncodeSearchOff  bool    `json:"encode_search_off,omitempty"`
	EncodeTargetVMAF float64 `json:"encode_target_vmaf,omitempty"`
	EncodeCRF        int     `json:"encode_crf,omitempty"`
	// Encode holds the encode settings changed from the preset's.
	Encode EncodeChanges `json:"encode,omitzero"`
}

// EncodeChanges are encode settings that differ from the preset's; nil
// keeps the preset's value.
type EncodeChanges struct {
	LowVMAFMargin    *float64 `json:"low_vmaf_margin,omitempty"`
	MaxCRF           *int     `json:"max_crf,omitempty"`
	MaxEncodeRatio   *float64 `json:"max_encode_ratio,omitempty"`
	EncodeRatioPerGB *float64 `json:"encode_ratio_per_gb,omitempty"`
	// Speed fixes every file's speed; nil picks the slowest that fits.
	Speed     *int `json:"speed,omitempty"`
	FilmGrain *int `json:"film_grain,omitempty"`
	// TemporalFilter is set when it differs from the preset (on).
	TemporalFilter *bool `json:"temporal_filter,omitempty"`
	CheckEvery     *int  `json:"check_every,omitempty"`
	CheckV1        *bool `json:"check_v1,omitempty"`
	BatchOff       bool  `json:"batch_off,omitempty"`
}

// EncodePresetOrDefault is the saved preset, or small.
func (s Settings) EncodePresetOrDefault() engine.EncodePreset {
	p := engine.EncodePreset(s.EncodePreset)
	if _, err := engine.EncodeOptionsFor(p); err != nil || p == "" {
		return engine.PresetSmall
	}
	return p
}

// EncodeOptions returns preset p's options (the saved preset if p is
// empty) with the saved changes on top.
func (s Settings) EncodeOptions(p engine.EncodePreset) engine.EncodeOptions {
	if p == "" {
		p = s.EncodePresetOrDefault()
	}
	o, err := engine.EncodeOptionsFor(p)
	if err != nil {
		o = engine.DefaultEncodeOptions()
	}
	if s.EncodeTargetVMAF > 0 {
		o.TargetVMAF = s.EncodeTargetVMAF
	}
	if s.EncodeSearchOff {
		o.TargetVMAF = 0
	}
	if s.EncodeCRF > 0 {
		o.CRF = s.EncodeCRF
	}
	c := s.Encode
	setF(&o.LowVMAFMargin, c.LowVMAFMargin)
	setI(&o.MaxCRF, c.MaxCRF)
	setF(&o.MaxEncodeRatio, c.MaxEncodeRatio)
	setF(&o.EncodeRatioPerGB, c.EncodeRatioPerGB)
	if c.Speed != nil {
		o.Preset, o.FixedSpeed = *c.Speed, true
	}
	setI(&o.FilmGrain, c.FilmGrain)
	if c.TemporalFilter != nil {
		o.TemporalFilter = *c.TemporalFilter
	}
	setI(&o.CheckEvery, c.CheckEvery)
	if c.CheckV1 != nil {
		o.CheckV1 = *c.CheckV1
	}
	o.Batch = o.Batch && !c.BatchOff
	o.MinCRF = min(o.MinCRF, o.MaxCRF)
	return o
}

// SetEncode saves preset p and the ways o differs from it.
func (s *Settings) SetEncode(p engine.EncodePreset, o engine.EncodeOptions) {
	d, err := engine.EncodeOptionsFor(p)
	if err != nil {
		p, d = engine.PresetSmall, engine.DefaultEncodeOptions()
	}
	s.EncodePreset, s.EncodeSearchOff = string(p), o.TargetVMAF == 0
	s.EncodeTargetVMAF, s.EncodeCRF = 0, 0
	if o.TargetVMAF > 0 && o.TargetVMAF != d.TargetVMAF {
		s.EncodeTargetVMAF = o.TargetVMAF
	}
	if o.CRF != d.CRF {
		s.EncodeCRF = o.CRF
	}
	c := EncodeChanges{
		LowVMAFMargin:    diff(o.LowVMAFMargin, d.LowVMAFMargin),
		MaxCRF:           diff(o.MaxCRF, d.MaxCRF),
		MaxEncodeRatio:   diff(o.MaxEncodeRatio, d.MaxEncodeRatio),
		EncodeRatioPerGB: diff(o.EncodeRatioPerGB, d.EncodeRatioPerGB),
		FilmGrain:        diff(o.FilmGrain, d.FilmGrain),
		TemporalFilter:   diff(o.TemporalFilter, d.TemporalFilter),
		CheckEvery:       diff(o.CheckEvery, d.CheckEvery),
		CheckV1:          diff(o.CheckV1, d.CheckV1),
		BatchOff:         !o.Batch,
	}
	if o.FixedSpeed {
		c.Speed = &o.Preset
	}
	s.Encode = c
}

// EncodeChanged reports whether any encode setting differs from its
// preset's.
func (s Settings) EncodeChanged() bool {
	return s.EncodeSearchOff || s.EncodeTargetVMAF > 0 || s.EncodeCRF > 0 || s.Encode != (EncodeChanges{}) ||
		(s.EncodePreset != "" && s.EncodePreset != string(engine.PresetSmall))
}

func diff[T comparable](v, def T) *T {
	if v == def {
		return nil
	}
	return &v
}

func setF(dst *float64, v *float64) {
	if v != nil {
		*dst = *v
	}
}

func setI(dst *int, v *int) {
	if v != nil {
		*dst = *v
	}
}

// Store reads and writes Settings at Path. A zero Path disables saving.
type Store struct {
	Path string
	// LegacyPath is read when Path does not exist yet (settings saved by
	// the tool's earlier name, av1compare). Saving always writes Path.
	LegacyPath string
}

// DefaultStore uses <user config dir>/filecompare/settings.json, or
// $FILECOMPARE_CONFIG_DIR/settings.json when that is set.
func DefaultStore() *Store {
	dir := os.Getenv("FILECOMPARE_CONFIG_DIR")
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return &Store{}
		}
		return &Store{
			Path:       filepath.Join(base, "filecompare", "settings.json"),
			LegacyPath: filepath.Join(base, "av1compare", "settings.json"),
		}
	}
	return &Store{Path: filepath.Join(dir, "settings.json")}
}

// QueueDir is the encoding queue's folder (see engine.Queue): "queue"
// beside the settings file, or "" when there's no settings folder.
func QueueDir() string {
	p := DefaultStore().Path
	if p == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(p), "queue")
}

// DefaultQueue is the encoding queue in QueueDir, or nil when there's no
// settings folder to keep it in.
func DefaultQueue() *engine.Queue {
	d := QueueDir()
	if d == "" {
		return nil
	}
	return engine.OpenQueue(d)
}

// Load returns the saved settings, or zero Settings if there are none.
func (s *Store) Load() (Settings, error) {
	var v Settings
	if s == nil || s.Path == "" {
		return v, nil
	}
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) && s.LegacyPath != "" {
		b, err = os.ReadFile(s.LegacyPath)
	}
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

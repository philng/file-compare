package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/philng/file-compare/engine"
)

func TestRoundTrip(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "sub", "settings.json")}
	v, err := s.Load()
	if err != nil || v != (Settings{}) {
		t.Fatalf("empty load: %+v %v", v, err)
	}
	want := Settings{Original: "/a", New: "/b", Output: "/c", ThresholdPercent: 20, IncludeMissing: true}
	if err := s.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil || got != want {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestNilAndEmptyStore(t *testing.T) {
	var s *Store
	if _, err := s.Load(); err != nil {
		t.Error(err)
	}
	if err := (&Store{}).Save(Settings{Original: "x"}); err != nil {
		t.Error(err)
	}
}

func TestCorruptFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(p, []byte("{nope"), 0o644)
	if _, err := (&Store{Path: p}).Load(); err == nil {
		t.Error("expected error")
	}
}

func TestDefaultStoreEnv(t *testing.T) {
	t.Setenv("FILECOMPARE_CONFIG_DIR", "/tmp/x")
	if got := DefaultStore().Path; got != filepath.Join("/tmp/x", "settings.json") {
		t.Error(got)
	}
}

func TestLegacySettingsAreRead(t *testing.T) {
	dir := t.TempDir()
	old := &Store{Path: filepath.Join(dir, "av1compare", "settings.json")}
	if err := old.Save(Settings{Original: "/old"}); err != nil {
		t.Fatal(err)
	}
	s := &Store{Path: filepath.Join(dir, "filecompare", "settings.json"), LegacyPath: old.Path}
	if v, _ := s.Load(); v.Original != "/old" {
		t.Errorf("legacy not read: %+v", v)
	}
	if err := s.Save(Settings{Original: "/new"}); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.Load(); v.Original != "/new" {
		t.Errorf("new path not preferred: %+v", v)
	}
}

func TestDefaultStoreUsesNewNameWithLegacyFallback(t *testing.T) {
	t.Setenv("FILECOMPARE_CONFIG_DIR", "")
	s := DefaultStore()
	if s.Path != "" && (filepath.Base(filepath.Dir(s.Path)) != "filecompare" || filepath.Base(filepath.Dir(s.LegacyPath)) != "av1compare") {
		t.Errorf("paths %s %s", s.Path, s.LegacyPath)
	}
}

// Encode settings are saved as changes from the preset and come back the
// same; a preset's own values save nothing.
func TestEncodeChanges(t *testing.T) {
	var s Settings
	s.SetEncode(engine.PresetSmall, engine.DefaultEncodeOptions())
	if s.EncodeChanged() || s.Encode != (EncodeChanges{}) || s.EncodeTargetVMAF != 0 {
		t.Errorf("defaults saved as changes: %+v", s)
	}
	o := engine.DefaultEncodeOptions()
	o.TargetVMAF, o.LowVMAFMargin, o.MaxCRF, o.MaxEncodeRatio, o.EncodeRatioPerGB = 94.5, 3, 40, 0, 0
	o.Preset, o.FixedSpeed, o.FilmGrain, o.CheckEvery, o.CheckV1, o.Batch = 4, true, engine.FilmGrainKeep, 0, true, false
	s.SetEncode(engine.PresetSmall, o)
	st := &Store{Path: filepath.Join(t.TempDir(), "settings.json")}
	if err := st.Save(s); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load()
	if err != nil || !got.EncodeChanged() {
		t.Fatal(err, got)
	}
	if back := got.EncodeOptions(""); !reflect.DeepEqual(back, o) {
		t.Errorf("got  %+v\nwant %+v", back, o)
	}
	// Search off is kept, and the target comes back when it's turned on.
	o.TargetVMAF = 0
	s.SetEncode(engine.PresetStrict, o)
	if back := s.EncodeOptions(""); back.TargetVMAF != 0 || s.EncodePresetOrDefault() != engine.PresetStrict {
		t.Errorf("search off: %+v", back)
	}
	if (Settings{EncodePreset: "fast"}).EncodePresetOrDefault() != engine.PresetSmall {
		t.Error("unknown preset not replaced")
	}
}

func TestTemporalFilterSaved(t *testing.T) {
	var s Settings
	o := engine.DefaultEncodeOptions()
	s.SetEncode(engine.PresetSmall, o)
	if s.Encode.TemporalFilter != nil || s.EncodeChanged() {
		t.Error("the default (on) was saved as a change")
	}
	o.TemporalFilter = false
	s.SetEncode(engine.PresetSmall, o)
	if s.Encode.TemporalFilter == nil || *s.Encode.TemporalFilter || !s.EncodeChanged() {
		t.Errorf("off not saved: %+v", s.Encode)
	}
	if s.EncodeOptions("").TemporalFilter {
		t.Error("off not restored")
	}
}

// The queue lives beside the settings file.
func TestDefaultQueue(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FILECOMPARE_CONFIG_DIR", dir)
	if got := QueueDir(); got != filepath.Join(dir, "queue") {
		t.Errorf("QueueDir %s", got)
	}
	if q := DefaultQueue(); q == nil || q.Dir() != filepath.Join(dir, "queue") {
		t.Errorf("DefaultQueue %+v", q)
	}
}

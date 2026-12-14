package fftools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// install fakes an installed build called name under a temp data folder.
func install(t *testing.T, name string, programs ...string) string {
	t.Helper()
	data := t.TempDir()
	t.Setenv(EnvDataDir, data)
	dir := filepath.Join(data, "ffmpeg", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range programs {
		if err := os.WriteFile(filepath.Join(dir, Exe(p)), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(data, "ffmpeg", "installed"), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDataDir(t *testing.T) {
	t.Setenv(EnvDataDir, "/somewhere/else")
	if d, err := DataDir(); err != nil || d != "/somewhere/else" {
		t.Errorf("override: %q, %v", d, err)
	}
	t.Setenv(EnvDataDir, "")
	var want string
	switch runtime.GOOS {
	case "windows":
		t.Setenv("LOCALAPPDATA", `C:\Users\me\AppData\Local`)
		want = filepath.Join(`C:\Users\me\AppData\Local`, "filecompare")
	case "darwin":
		base, _ := os.UserConfigDir()
		want = filepath.Join(base, "filecompare")
	default:
		t.Setenv("XDG_DATA_HOME", "/data/home")
		want = filepath.Join("/data/home", "filecompare")
	}
	if d, err := DataDir(); err != nil || d != want {
		t.Errorf("DataDir = %q, %v; want %q", d, err, want)
	}
	if runtime.GOOS == "linux" {
		t.Setenv("XDG_DATA_HOME", "relative/ignored")
		t.Setenv("HOME", "/home/me")
		if d, _ := DataDir(); d != "/home/me/.local/share/filecompare" {
			t.Errorf("relative XDG_DATA_HOME not ignored: %q", d)
		}
	}
}

func TestManaged(t *testing.T) {
	dir := install(t, "build-1", "ffmpeg", "ffprobe")
	got, name, ok := Managed()
	if !ok || name != "build-1" || got.FFmpeg != filepath.Join(dir, Exe("ffmpeg")) || got.FFprobe != filepath.Join(dir, Exe("ffprobe")) || got.Source != SourceManaged {
		t.Errorf("Managed = %+v %q %v", got, name, ok)
	}
}

func TestManagedIgnoresBrokenInstalls(t *testing.T) {
	install(t, "build-1", "ffmpeg") // no ffprobe
	if _, _, ok := Managed(); ok {
		t.Error("used an install without ffprobe")
	}
	dir := install(t, "build-2", "ffmpeg", "ffprobe")
	if err := os.WriteFile(filepath.Join(filepath.Dir(dir), "installed"), []byte("../build-2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := Managed(); ok {
		t.Error("followed a name outside the ffmpeg folder")
	}
	t.Setenv(EnvDataDir, t.TempDir()) // nothing installed
	if _, _, ok := Managed(); ok {
		t.Error("found an install in an empty folder")
	}
}

func TestResolveOrder(t *testing.T) {
	dir := install(t, "build-1", "ffmpeg", "ffprobe")

	// Given programs win, and the other one comes from PATH.
	if got := Resolve("/opt/ff/ffmpeg", ""); got != (Tools{"/opt/ff/ffmpeg", "ffprobe", SourceGiven}) {
		t.Errorf("given ffmpeg: %+v", got)
	}
	if got := Resolve("", "/opt/ff/ffprobe"); got != (Tools{"ffmpeg", "/opt/ff/ffprobe", SourceGiven}) {
		t.Errorf("given ffprobe: %+v", got)
	}
	// Then the installed copy.
	if got := Resolve("", ""); got.Source != SourceManaged || got.FFmpeg != filepath.Join(dir, Exe("ffmpeg")) {
		t.Errorf("managed: %+v", got)
	}
	// Then PATH.
	t.Setenv(EnvDataDir, t.TempDir())
	if got := Resolve("", ""); got != (Tools{"ffmpeg", "ffprobe", SourcePath}) {
		t.Errorf("PATH: %+v", got)
	}
}

func TestDescribe(t *testing.T) {
	for src, want := range map[Source]string{SourceGiven: "the ffmpeg you chose", SourceManaged: "the copy installed by filecompare setup-ffmpeg", SourcePath: "ffmpeg on your PATH"} {
		if got := (Tools{Source: src}).Describe(); got != want {
			t.Errorf("%s: %q", src, got)
		}
	}
}

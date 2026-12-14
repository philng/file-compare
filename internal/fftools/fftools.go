// Package fftools decides which ffmpeg and ffprobe filecompare runs: the
// ones the user named, else the copy filecompare installed for itself (see
// setup-ffmpeg), else the ones on PATH.
//
// The installed copy lives in its own folder under the user's data folder
// and is never put on PATH, so it can't change or clash with an ffmpeg the
// user already has.
package fftools

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// EnvDataDir overrides the data folder (used by tests and portable setups).
const EnvDataDir = "FILECOMPARE_DATA_DIR"

// Source says where Resolve found the programs.
type Source string

// The places ffmpeg can come from, in the order Resolve tries them.
const (
	SourceGiven   Source = "given"   // --ffmpeg/--ffprobe or a caller's setting
	SourceManaged Source = "managed" // installed by filecompare setup-ffmpeg
	SourcePath    Source = "PATH"    // whatever "ffmpeg" finds on PATH
)

// Tools are the two programs to run and where they came from.
type Tools struct {
	FFmpeg, FFprobe string
	Source          Source
}

// installedFile names the active folder under Root. It is written last, so
// a folder that isn't named in it (a half-finished install) is never used.
const installedFile = "installed"

// DataDir is filecompare's own data folder: $FILECOMPARE_DATA_DIR, else
// $XDG_DATA_HOME/filecompare or ~/.local/share/filecompare on Linux,
// ~/Library/Application Support/filecompare on macOS and
// %LOCALAPPDATA%\filecompare on Windows.
func DataDir() (string, error) {
	if d := os.Getenv(EnvDataDir); d != "" {
		return d, nil
	}
	switch runtime.GOOS {
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "filecompare"), nil
		}
		return "", errors.New("%LOCALAPPDATA% is not set")
	case "darwin":
		d, err := os.UserConfigDir() // ~/Library/Application Support
		if err != nil {
			return "", err
		}
		return filepath.Join(d, "filecompare"), nil
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" && filepath.IsAbs(d) {
		return filepath.Join(d, "filecompare"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "filecompare"), nil
}

// Root is the folder that holds installed ffmpeg builds.
func Root() (string, error) {
	d, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "ffmpeg"), nil
}

// Exe adds ".exe" to a program name on Windows.
func Exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// Managed returns the installed copy and the name of its build, if there
// is one and both programs are still there.
func Managed() (Tools, string, bool) {
	root, err := Root()
	if err != nil {
		return Tools{}, "", false
	}
	b, err := os.ReadFile(filepath.Join(root, installedFile))
	if err != nil {
		return Tools{}, "", false
	}
	name := strings.TrimSpace(string(b))
	if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
		return Tools{}, "", false
	}
	dir := filepath.Join(root, name)
	t := Tools{FFmpeg: filepath.Join(dir, Exe("ffmpeg")), FFprobe: filepath.Join(dir, Exe("ffprobe")), Source: SourceManaged}
	for _, p := range []string{t.FFmpeg, t.FFprobe} {
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			return Tools{}, "", false
		}
	}
	return t, name, true
}

// Resolve picks the programs to run. If either ffmpeg or ffprobe is given,
// both come from the caller (an empty one means that name on PATH), as
// before setup-ffmpeg existed. Otherwise the installed copy is used when
// there is one, and "ffmpeg"/"ffprobe" on PATH when there isn't.
func Resolve(ffmpeg, ffprobe string) Tools {
	if ffmpeg != "" || ffprobe != "" {
		if ffmpeg == "" {
			ffmpeg = "ffmpeg"
		}
		if ffprobe == "" {
			ffprobe = "ffprobe"
		}
		return Tools{FFmpeg: ffmpeg, FFprobe: ffprobe, Source: SourceGiven}
	}
	if t, _, ok := Managed(); ok {
		return t
	}
	return Tools{FFmpeg: "ffmpeg", FFprobe: "ffprobe", Source: SourcePath}
}

// Describe says in a few words where t came from, for messages and logs.
func (t Tools) Describe() string {
	switch t.Source {
	case SourceManaged:
		return "the copy installed by filecompare setup-ffmpeg"
	case SourceGiven:
		return "the ffmpeg you chose"
	}
	return "ffmpeg on your PATH"
}

// FixHint is printed under an error from engine.CheckTools: how to get an
// ffmpeg that works.
func FixHint() string {
	if _, ok := CurrentPin(); ok {
		return "filecompare needs an ffmpeg with SVT-AV1 and VMAF. Run \"filecompare setup-ffmpeg\" to install one just for filecompare, or pass one with --ffmpeg and --ffprobe."
	}
	return "filecompare needs an ffmpeg with SVT-AV1 and VMAF. " + UnsupportedHint(runtime.GOOS)
}

package fftools

import "runtime"

// BuildTag is the BtbN/FFmpeg-Builds release that setup-ffmpeg installs. It
// must match the tag pinned in mise.toml (a test checks), so users get the
// same ffmpeg that CI tests against. Only month-end tags are kept by BtbN
// for two years; daily ones vanish after 14 days.
const BuildTag = "autobuild-2026-11-30-12-45"

// buildName is the part of the asset names shared by every platform.
const buildName = "ffmpeg-n8.1.3-1018-g945159fc5b"

// Pin is one downloadable build: where it is and what it must hash to.
type Pin struct {
	// Name is the archive's name without its extension. It is also the
	// folder the build is installed into.
	Name   string
	URL    string
	SHA256 string
	// Format is "tar.xz" or "zip".
	Format string
}

func btbn(suffix, format, sha string) Pin {
	name := buildName + "-" + suffix
	return Pin{
		Name:   name,
		URL:    "https://github.com/BtbN/FFmpeg-Builds/releases/download/" + BuildTag + "/" + name + "." + format,
		SHA256: sha,
		Format: format,
	}
}

// pins are the static GPL builds (with SVT-AV1 and libvmaf, its VMAF
// models built in) for each GOOS/GOARCH. Hashes are from the release's
// checksums.sha256. BtbN publishes no macOS builds; Homebrew's ffmpeg
// has both SVT-AV1 and VMAF.
var pins = map[string]Pin{
	"linux/amd64":   btbn("linux64-gpl-8.1", "tar.xz", "3bd3f0fbc19de29dc1ab395ca8539cd4f202d6a95be6a7ff7a8e2ddb966f92da"),
	"linux/arm64":   btbn("linuxarm64-gpl-8.1", "tar.xz", "ecc3b94e08441bbb1d1ed4e1d27c6000d8f8e7069a74661db639b8228fce6fdd"),
	"windows/amd64": btbn("win64-gpl-8.1", "zip", "69f58130894c67902d03a475cc3faec8ed621118f803b32a954d430035762264"),
	"windows/arm64": btbn("winarm64-gpl-8.1", "zip", "2c33782b84f6f6693a6a850a0905cfe570cc49016514c72c4c20b71ae52bfdd8"),
}

// PinFor returns the build for a platform, if setup-ffmpeg supports it.
func PinFor(goos, goarch string) (Pin, bool) {
	p, ok := pins[goos+"/"+goarch]
	return p, ok
}

// CurrentPin is PinFor this machine.
func CurrentPin() (Pin, bool) { return PinFor(runtime.GOOS, runtime.GOARCH) }

// UnsupportedHint says what to do where setup-ffmpeg has no build.
func UnsupportedHint(goos string) string {
	if goos == "darwin" {
		return "On macOS, install ffmpeg with Homebrew: brew install ffmpeg (it includes SVT-AV1 and VMAF)."
	}
	return "There is no ready-made ffmpeg for this system. Install one with SVT-AV1 and VMAF and pass it with --ffmpeg and --ffprobe."
}

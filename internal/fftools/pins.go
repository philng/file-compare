package fftools

import "runtime"

// BuildTag is the BtbN/FFmpeg-Builds release that setup-ffmpeg installs. It
// must match the tag pinned in mise.toml (a test checks), so users get the
// same ffmpeg that CI tests against. Only month-end tags are kept by BtbN
// for two years; daily ones vanish after 14 days.
const BuildTag = "autobuild-2026-11-30-12-45"

// buildName is the part of the asset names shared by every platform.
const buildName = "ffmpeg-n8.1.3-1018-g945159fc5b"

// Archive is one file to download for a build.
type Archive struct {
	URL    string
	SHA256 string
	// Format is "tar.xz" or "zip".
	Format string
}

// Pin is one installable build: the archives that hold its ffmpeg and
// ffprobe, and what each must hash to.
type Pin struct {
	// Name identifies the build. It is also the folder it is installed into.
	Name     string
	Archives []Archive
	// Builder says who built it, for the licence note.
	Builder string
}

func btbn(suffix, format, sha string) Pin {
	name := buildName + "-" + suffix
	return Pin{
		Name: name,
		Archives: []Archive{{
			URL:    "https://github.com/BtbN/FFmpeg-Builds/releases/download/" + BuildTag + "/" + name + "." + format,
			SHA256: sha,
			Format: format,
		}},
		Builder: "BtbN/FFmpeg-Builds",
	}
}

// riedl is a static macOS build from ffmpeg.martin-riedl.de, which ships
// ffmpeg and ffprobe as separate zips. folder is the release's folder,
// e.g. 1795207104_9.1. Its builds are signed, with SVT-AV1 and libvmaf.
func riedl(arch, folder, ffmpegSHA, ffprobeSHA string) Pin {
	base := "https://ffmpeg.martin-riedl.de/download/macos/" + arch + "/" + folder + "/"
	return Pin{
		Name: "martin-riedl-macos-" + arch + "-" + folder,
		Archives: []Archive{
			{URL: base + "ffmpeg.zip", SHA256: ffmpegSHA, Format: "zip"},
			{URL: base + "ffprobe.zip", SHA256: ffprobeSHA, Format: "zip"},
		},
		Builder: "Martin Riedl (ffmpeg.martin-riedl.de)",
	}
}

// pins are the static GPL builds (with SVT-AV1 and libvmaf, its VMAF
// models built in) for each GOOS/GOARCH. BtbN hashes are from the release's
// checksums.sha256; the macOS ones were checked against the published
// .sha256 files by the ffmpeg-pins workflow, which also ran the arm64 build
// (SVT-AV1 and both VMAF models work).
var pins = map[string]Pin{
	"linux/amd64":   btbn("linux64-gpl-8.1", "tar.xz", "3bd3f0fbc19de29dc1ab395ca8539cd4f202d6a95be6a7ff7a8e2ddb966f92da"),
	"linux/arm64":   btbn("linuxarm64-gpl-8.1", "tar.xz", "ecc3b94e08441bbb1d1ed4e1d27c6000d8f8e7069a74661db639b8228fce6fdd"),
	"windows/amd64": btbn("win64-gpl-8.1", "zip", "69f58130894c67902d03a475cc3faec8ed621118f803b32a954d430035762264"),
	"windows/arm64": btbn("winarm64-gpl-8.1", "zip", "2c33782b84f6f6693a6a850a0905cfe570cc49016514c72c4c20b71ae52bfdd8"),
	// Release 9.1 of 20 Nov 2026. Intel builds end in January 2027, so this
	// stays the last amd64 pin.
	"darwin/arm64": riedl("arm64", "1795207104_9.1", "1f66e9a690a7f1c9e60b012379f8869c11818d1797f45b21dbb2f2564ba61ae1", "6ef2df5f575042923a28537ab37adf936f28bf3e7b85de23a1447ed447ec1dbd"),
	"darwin/amd64": riedl("amd64", "1795212433_9.1", "35b3d82cccc2c1d644d49d15f5e57eb913a08ef68f798042c90eecec62c51f1e", "41ca7b7cba7992e33f1da3f1bf54db8ec103a4d387b1bfac3162062e8b1074ad"),
}

// PinFor returns the build for a platform, if setup-ffmpeg supports it.
func PinFor(goos, goarch string) (Pin, bool) {
	p, ok := pins[goos+"/"+goarch]
	return p, ok
}

// CurrentPin is PinFor this machine.
func CurrentPin() (Pin, bool) { return PinFor(runtime.GOOS, runtime.GOARCH) }

// UnsupportedHint says what to do where setup-ffmpeg has no build.
func UnsupportedHint() string {
	return "There is no ready-made ffmpeg for this system. Install one with SVT-AV1 and VMAF and pass it with --ffmpeg and --ffprobe."
}

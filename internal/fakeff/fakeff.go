// Package fakeff is a stand-in for ffmpeg and ffprobe used by tests. A test
// binary that calls Main from TestMain can be passed as the ffmpeg and
// ffprobe path: when FILECOMPARE_FAKE_FF=1 is set it behaves like a tiny,
// instant, deterministic ffmpeg instead of running the tests.
//
// It understands only the command lines the engine builds:
//
//   - ffprobe ... -show_streams FILE: prints JSON describing FILE.
//   - ffmpeg -encoders / -filters: lists libsvtav1 and libvmaf.
//   - ffmpeg ... -c:v copy ... OUT: copies the input (sample extraction).
//   - ffmpeg ... -c:v libsvtav1 -crf N ... OUT: writes a fake AV1 file whose
//     size shrinks as the CRF rises, and reports progress on -progress.
//   - ffmpeg -i ENCODED -i REF -lavfi ...libvmaf... : prints a VMAF score of
//     BASE - FAKEFF_VMAF_SLOPE × CRF of the encoded file, where BASE is
//     FAKEFF_VMAF_BASE, or N if the source file starts with "VMAFBASE=N;".
//
// Behaviour is tuned with environment variables (see the Env constants).
package fakeff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// Environment variables that configure the fake.
const (
	EnvEnable    = "FILECOMPARE_FAKE_FF" // "1" turns the fake on
	EnvLog       = "FAKEFF_LOG"          // append each command line to this file
	EnvCodec     = "FAKEFF_CODEC"        // video codec reported by ffprobe (h264)
	EnvDuration  = "FAKEFF_DURATION"     // seconds reported by ffprobe (600)
	EnvWidth     = "FAKEFF_WIDTH"        // 1920
	EnvTransfer  = "FAKEFF_TRANSFER"     // color_transfer, e.g. smpte2084
	EnvSubCodec  = "FAKEFF_SUBCODEC"     // adds one subtitle stream of this codec
	EnvVMAFBase  = "FAKEFF_VMAF_BASE"    // 110
	EnvVMAFSlope = "FAKEFF_VMAF_SLOPE"   // 0.5
	EnvNoVMAF    = "FAKEFF_NO_VMAF"      // "1": -filters lists no libvmaf
	EnvNoSVT     = "FAKEFF_NO_SVT"       // "1": -encoders lists no libsvtav1
	EnvFail      = "FAKEFF_FAIL"         // "1": full encodes fail
	EnvSlowMS    = "FAKEFF_SLOW_MS"      // pause between progress reports
	EnvGrainPSNR = "FAKEFF_GRAIN_PSNR"   // PSNR vs. denoised copy (48 = clean)
)

// Enabled reports whether this process should act as the fake.
func Enabled() bool { return os.Getenv(EnvEnable) == "1" }

// Main runs the fake with the process arguments (without argv[0]) and
// returns the exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	if p := os.Getenv(EnvLog); p != "" {
		if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintln(f, strings.Join(args, "\x1f"))
			_ = f.Close()
		}
	}
	if has(args, "-show_streams") {
		return probe(stdout)
	}
	if has(args, "-encoders") {
		if os.Getenv(EnvNoSVT) != "1" {
			fmt.Fprintln(stdout, " V..... libsvtav1            SVT-AV1 encoder (codec av1)")
		}
		return 0
	}
	if has(args, "-filters") {
		if os.Getenv(EnvNoVMAF) != "1" {
			fmt.Fprintln(stdout, " ... libvmaf           VV->V      Calculate the VMAF between two video streams.")
		}
		return 0
	}
	inputs := values(args, "-i")
	out := args[len(args)-1]
	if lavfi := value(args, "-lavfi"); strings.Contains(lavfi, "psnr") {
		fmt.Fprintf(stderr, "[Parsed_psnr_3 @ 0x1] PSNR y:%.6f u:50.0 v:50.0 average:48.0 min:40.0 max:60.0\n", envFloat(EnvGrainPSNR, 48))
		return 0
	} else if strings.Contains(lavfi, "libvmaf") {
		b, err := os.ReadFile(inputs[0])
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		crf, base := crfOf(b)
		fmt.Fprintf(stderr, "[Parsed_libvmaf_4 @ 0x1] VMAF score: %.6f\n", base-envFloat(EnvVMAFSlope, 0.5)*float64(crf))
		return 0
	}
	if value(args, "-c:v") == "copy" {
		b, err := os.ReadFile(inputs[0])
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if t := value(args, "-t"); t != "" {
			// A sample: a slice of the file in proportion to its length.
			secs, _ := strconv.ParseFloat(t, 64)
			n := int(float64(len(b)) * secs / envFloat(EnvDuration, 600))
			if n < 1 {
				n = 1
			}
			if n < len(b) {
				b = b[:n]
			}
		}
		return write(out, b, stderr)
	}
	if value(args, "-c:v") == "libsvtav1" {
		if has(args, "-progress") && os.Getenv(EnvFail) == "1" {
			fmt.Fprintln(stderr, "Error: fake encoder failure")
			return 1
		}
		crf, _ := strconv.Atoi(value(args, "-crf"))
		info, err := os.Stat(inputs[0])
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		frac := float64(60-crf) / 50
		frac = min(max(frac, 0.02), 1.5)
		size := int(float64(info.Size()) * frac)
		src, _ := os.ReadFile(inputs[0])
		header := fmt.Sprintf("FAKEAV1 crf=%d base=%g\n", crf, baseOf(src))
		size = max(size, len(header))
		if has(args, "-progress") {
			dur := envFloat(EnvDuration, 600)
			slow := time.Duration(envFloat(EnvSlowMS, 0)) * time.Millisecond
			for i := 1; i <= 4; i++ {
				time.Sleep(slow)
				fmt.Fprintf(stdout, "frame=%d\nout_time_us=%d\nspeed=2.5x\nprogress=continue\n", i*10, int64(dur*float64(i)/4*1e6))
			}
			fmt.Fprintln(stdout, "progress=end")
		}
		buf := bytes.Repeat([]byte{'a'}, size)
		copy(buf, header)
		return write(out, buf, stderr)
	}
	fmt.Fprintf(stderr, "fakeff: unexpected command: %q\n", args)
	return 1
}

func probe(stdout io.Writer) int {
	streams := []map[string]any{
		{"index": 0, "codec_type": "video", "codec_name": "mjpeg", "disposition": map[string]int{"attached_pic": 1}},
		{
			"index": 1, "codec_type": "video", "codec_name": envStr(EnvCodec, "h264"),
			"width": int(envFloat(EnvWidth, 1920)), "height": 1080, "pix_fmt": "yuv420p",
			"avg_frame_rate": "24000/1001", "color_transfer": os.Getenv(EnvTransfer),
			"color_primaries": "bt709", "color_space": "bt709",
			"disposition": map[string]int{"attached_pic": 0},
		},
		{"index": 2, "codec_type": "audio", "codec_name": "aac"},
	}
	if c := os.Getenv(EnvSubCodec); c != "" {
		streams = append(streams, map[string]any{"index": 3, "codec_type": "subtitle", "codec_name": c})
	}
	out := map[string]any{
		"streams": streams,
		"format":  map[string]any{"duration": strconv.FormatFloat(envFloat(EnvDuration, 600), 'f', 6, 64)},
	}
	_ = json.NewEncoder(stdout).Encode(out)
	return 0
}

func crfOf(b []byte) (crf int, base float64) {
	if _, err := fmt.Sscanf(string(b), "FAKEAV1 crf=%d base=%g", &crf, &base); err != nil {
		return 0, 0
	}
	return crf, base
}

// baseOf is the VMAF at CRF 0 for a source: VMAFBASE=N at the start of the
// file sets it per file, otherwise FAKEFF_VMAF_BASE.
func baseOf(src []byte) float64 {
	var base float64
	if _, err := fmt.Sscanf(string(src), "VMAFBASE=%g;", &base); err == nil {
		return base
	}
	return envFloat(EnvVMAFBase, 110)
}

func write(path string, b []byte, stderr io.Writer) int {
	if err := os.WriteFile(path, b, 0o644); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func has(args []string, s string) bool {
	for _, a := range args {
		if a == s {
			return true
		}
	}
	return false
}

func value(args []string, flag string) string {
	v := values(args, flag)
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

func values(args []string, flag string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			out = append(out, args[i+1])
		}
	}
	return out
}

func envStr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envFloat(k string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(k), 64); err == nil {
		return v
	}
	return def
}

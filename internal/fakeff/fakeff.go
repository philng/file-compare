// Package fakeff is a stand-in for ffmpeg and ffprobe used by tests: a tiny,
// instant, deterministic ffmpeg. Tests build it with Build (cmd/fakeff) and
// pass its path as both the ffmpeg and the ffprobe program.
//
// It understands only the command lines the engine builds:
//
//   - ffprobe ... -show_streams FILE: prints JSON describing FILE.
//   - ffmpeg -version: prints a version line.
//   - ffmpeg -f lavfi -i ...: succeeds (fails for libvmaf with FAKEFF_NO_VMAF),
//     printing an SVT-AV1 version line for libsvtav1.
//   - ffmpeg -encoders / -filters: lists libsvtav1 and libvmaf.
//   - ffmpeg ... -c:v copy ... OUT: copies the input (sample extraction).
//   - ffmpeg ... -c:v libsvtav1 -crf N ... OUT: writes a fake AV1 file whose
//     size shrinks as the CRF rises, and reports progress on -progress.
//   - ffmpeg -i ENCODED -i REF -lavfi ...libvmaf...: writes a JSON log of
//     20 frame scores averaging BASE - FAKEFF_VMAF_SLOPE × CRF of the encoded file, where BASE is
//     FAKEFF_VMAF_BASE, or N if the source file starts with "VMAFBASE=N;".
//     With siti in the graph, it also writes the picture measurements
//     (traits-siti.log, traits-noise.log) for 3 pairs of frames.
//
// Behaviour is tuned with environment variables (see the Env constants).
package fakeff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Environment variables that configure the fake.
const (
	EnvEnable        = "FILECOMPARE_FAKE_FF"   // "1" turns the fake on
	EnvLog           = "FAKEFF_LOG"            // append each command line to this file
	EnvCodec         = "FAKEFF_CODEC"          // video codec reported by ffprobe (h264)
	EnvDuration      = "FAKEFF_DURATION"       // seconds reported by ffprobe (600)
	EnvHeight        = "FAKEFF_HEIGHT"         // 1080
	EnvWidth         = "FAKEFF_WIDTH"          // 1920
	EnvTransfer      = "FAKEFF_TRANSFER"       // color_transfer, e.g. smpte2084
	EnvSubCodec      = "FAKEFF_SUBCODEC"       // adds one subtitle stream of this codec
	EnvVMAFBase      = "FAKEFF_VMAF_BASE"      // 110
	EnvVMAFSlope     = "FAKEFF_VMAF_SLOPE"     // 0.5
	EnvNoVMAFV1      = "FAKEFF_NO_VMAF_V1"     // "1": VMAF v1 models are unknown, as in ffmpeg builds before libvmaf 3.2
	EnvNoVMAF        = "FAKEFF_NO_VMAF"        // "1": -filters lists no libvmaf
	EnvNoSVT         = "FAKEFF_NO_SVT"         // "1": -encoders lists no libsvtav1
	EnvFail          = "FAKEFF_FAIL"           // "1": full encodes fail
	EnvSlowMS        = "FAKEFF_SLOW_MS"        // pause between progress reports
	EnvSlowExtraMS   = "FAKEFF_SLOW_EXTRA_MS"  // encodes of extra (re-check) samples take this long
	EnvVMAFDip       = "FAKEFF_VMAF_DIP"       // worst frame is this far below the mean (2)
	EnvFrameMismatch = "FAKEFF_FRAME_MISMATCH" // "1": encodes have one frame fewer
	// "1": originals have one packet more than they decode to (and than
	// encodes have).
	EnvUndecodablePacket = "FAKEFF_UNDECODABLE_PACKET"
	EnvDovi              = "FAKEFF_DOVI"           // Dolby Vision profile of the source
	EnvMastering         = "FAKEFF_MASTERING"      // "1": first frame has HDR10 metadata
	EnvOutDuration       = "FAKEFF_OUT_DURATION"   // duration ffprobe reports for encodes
	EnvOutAudio          = "FAKEFF_OUT_AUDIO"      // audio tracks ffprobe reports for encodes (1)
	EnvExtraScale        = "FAKEFF_EXTRA_SCALE"    // encodes of extra (re-check) samples are this times the usual size (1)
	EnvFullVMAFDrop      = "FAKEFF_FULL_VMAF_DROP" // full encodes (not samples) score this much lower (0)
	EnvFullVMAFFail      = "FAKEFF_FULL_VMAF_FAIL" // "1": scoring a full encode fails
	// EnvFullVMAFGrow adds this much to a full encode's drop per CRF below
	// 40, so a lower CRF can't make up for it (0).
	EnvFullVMAFGrow = "FAKEFF_FULL_VMAF_GROW"
	// EnvFullVMAFDip sets the dip (see EnvVMAFDip) of full encodes, for a
	// whole file with a stretch harder than the samples saw.
	EnvFullVMAFDip = "FAKEFF_FULL_VMAF_DIP"
	// EnvHardVMAFDrop: samples a redo took at the hardest stretches
	// (named hard*) score this much lower (0).
	EnvHardVMAFDrop = "FAKEFF_HARD_VMAF_DROP"
	// EnvHardVMAFGrow adds this much to the hard samples' drop per CRF
	// above 20, so the hardest stretches gain more from a lower CRF (0).
	EnvHardVMAFGrow = "FAKEFF_HARD_VMAF_GROW"
	// EnvFullDipGrow adds this much to a full encode's dip per CRF above
	// 20, so its worst 5% gains more from a lower CRF than the samples' (0).
	EnvFullDipGrow = "FAKEFF_FULL_DIP_GROW"
	// EnvSampleSpread: search samples (named sampleN) score this much
	// apart, odd ones half of it higher, even ones half of it lower (0).
	EnvSampleSpread = "FAKEFF_SAMPLE_SPREAD"
	// EnvStartVMAFDrop: the start sample (named start*) scores this much
	// lower (0).
	EnvStartVMAFDrop = "FAKEFF_START_VMAF_DROP"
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
	if has(args, "-count_packets") || has(args, "-count_frames") {
		n := 100
		if os.Getenv(EnvFrameMismatch) == "1" && isFakeAV1(args[len(args)-1]) {
			n = 99
		}
		if os.Getenv(EnvUndecodablePacket) == "1" && has(args, "-count_packets") && !isFakeAV1(args[len(args)-1]) {
			n = 101 // a packet the decoder drops
		}
		fmt.Fprintln(stdout, n)
		return 0
	}
	if has(args, "-show_frames") {
		return probeFrames(stdout)
	}
	if has(args, "-show_streams") {
		return probe(args[len(args)-1], stdout)
	}
	if len(args) == 1 && args[0] == "-version" {
		fmt.Fprintln(stdout, "ffmpeg version fakeff Copyright (c) the filecompare tests")
		return 0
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
	if formats := values(args, "-f"); len(formats) > 0 && formats[0] == "lavfi" {
		// A generated test input, as in CheckVMAF.
		if os.Getenv(EnvNoVMAF) == "1" && strings.Contains(value(args, "-lavfi"), "libvmaf") {
			fmt.Fprintln(stderr, "No such filter: 'libvmaf'")
			return 1
		}
		if value(args, "-c:v") == "libsvtav1" && os.Getenv(EnvNoSVT) != "1" {
			fmt.Fprintln(stderr, "Svt[info]: SVT [version]:\tSVT-AV1 Encoder Lib v9.9.9")
		}
		return 0
	}
	inputs := values(args, "-i")
	out := args[len(args)-1]
	if lavfi := value(args, "-lavfi"); strings.Contains(lavfi, "libvmaf") {
		withV1 := strings.Contains(lavfi, "name=vmaf_v1")
		if withV1 && os.Getenv(EnvNoVMAFV1) == "1" {
			fmt.Fprintln(stderr, "could not load libvmaf model with version: vmaf_v1.0.16_3d0h")
			return 1
		}
		b, err := os.ReadFile(inputs[0])
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		crf, base := crfOf(b)
		score := base - envFloat(EnvVMAFSlope, 0.5)*float64(crf)
		if strings.HasSuffix(inputs[0], ".filecompare-partial") {
			if os.Getenv(EnvFullVMAFFail) == "1" {
				fmt.Fprintln(stderr, "fakeff: libvmaf failed")
				return 1
			}
			score -= envFloat(EnvFullVMAFDrop, 0) + envFloat(EnvFullVMAFGrow, 0)*float64(40-crf)
		}
		// 20 frames averaging score: one dips by FAKEFF_VMAF_DIP (2), one
		// rises by as much.
		dip := envFloat(EnvVMAFDip, 2)
		if strings.HasSuffix(inputs[0], ".filecompare-partial") {
			dip = envFloat(EnvFullVMAFDip, dip) + envFloat(EnvFullDipGrow, 0)*float64(crf-20)
		}
		var idx int
		if len(inputs) > 1 {
			if _, err := fmt.Sscanf(filepath.Base(inputs[1]), "sample%d.mkv", &idx); err == nil {
				score += envFloat(EnvSampleSpread, 0) * (float64(idx%2) - 0.5)
			}
		}
		if len(inputs) > 1 && strings.HasPrefix(filepath.Base(inputs[1]), "start") {
			score -= envFloat(EnvStartVMAFDrop, 0)
		}
		if len(inputs) > 1 && strings.HasPrefix(filepath.Base(inputs[1]), "hard") {
			score -= envFloat(EnvHardVMAFDrop, 0) + envFloat(EnvHardVMAFGrow, 0)*float64(crf-20)
		}
		type frame struct {
			FrameNum int                `json:"frameNum"`
			Metrics  map[string]float64 `json:"metrics"`
		}
		vmafOpts, _, _ := strings.Cut(lavfi[strings.Index(lavfi, "libvmaf=")+len("libvmaf="):], ";")
		step := 1
		for _, opt := range strings.Split(vmafOpts, ":") {
			if v, ok := strings.CutPrefix(opt, "n_subsample="); ok {
				step, _ = strconv.Atoi(v)
			}
		}
		var frames []frame
		for i := 0; i < 20; i++ {
			v := score
			switch i {
			case 7:
				v -= dip
			case 13:
				v += dip
			}
			m := map[string]float64{"vmaf": v}
			if withV1 {
				m["vmaf_v1"] = v - 1 // a different scale: always 1 lower
			}
			frames = append(frames, frame{i * max(step, 1), m})
		}
		logPath := ""
		for _, opt := range strings.Split(vmafOpts, ":") {
			if v, ok := strings.CutPrefix(opt, "log_path="); ok {
				logPath = v
			}
		}
		if strings.Contains(lavfi, "siti") {
			// The picture, measured in the same pass: 3 pairs of frames,
			// in the work folder like the VMAF log.
			var siti, noise strings.Builder
			for i := 0; i < 6; i++ {
				fmt.Fprintf(&siti, "frame:%d pts:%d\nlavfi.siti.si=%.2f\nlavfi.siti.ti=%.2f\n", i, i, 40+float64(i), 10+float64(i%2)*5)
				fmt.Fprintf(&noise, "frame:%d pts:%d\nlavfi.signalstats.YAVG=%.3f\n", i, i, 2.5)
			}
			for name, text := range map[string]string{"traits-siti.log": siti.String(), "traits-noise.log": noise.String()} {
				if code := write(name, []byte(text), stderr); code != 0 {
					return code
				}
			}
		}
		if has(args, "-progress") {
			// Like the real thing: setpts=N counts frames in microseconds,
			// so out_time barely moves while frame climbs to the 100 that
			// -count_packets reports.
			for i := 1; i <= 4; i++ {
				fmt.Fprintf(stdout, "frame=%d\nout_time_us=%d\nspeed=2.5x\nprogress=continue\n", i*25, i*25)
			}
			fmt.Fprintln(stdout, "progress=end")
		}
		data, _ := json.Marshal(map[string]any{"frames": frames})
		if logPath == "" {
			fmt.Fprintln(stderr, "fakeff: no log_path")
			return 1
		}
		return write(logPath, data, stderr)
	}
	if vf := value(args, "-vf"); strings.Contains(vf, "signalstats") {
		// Brightness depends on the window's size so tests can tell them apart.
		info, _ := os.Stat(inputs[0])
		for i := 0; i < 3; i++ {
			fmt.Fprintf(stderr, "[Parsed_metadata_1 @ 0x1] lavfi.signalstats.YAVG=%d\n", 16+info.Size()%200)
		}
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
		if has(args, "-map_chapters") && os.Getenv(EnvFail) == "1" { // full encodes only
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
		if strings.HasPrefix(filepath.Base(inputs[0]), "extra") {
			frac *= envFloat(EnvExtraScale, 1)
			time.Sleep(time.Duration(envFloat(EnvSlowExtraMS, 0)) * time.Millisecond)
		}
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

func probeFrames(stdout io.Writer) int {
	var side []map[string]any
	if os.Getenv(EnvMastering) == "1" {
		side = append(side,
			map[string]any{"side_data_type": "Mastering display metadata",
				"red_x": "34000/50000", "red_y": "16000/50000", "green_x": "13250/50000", "green_y": "34500/50000",
				"blue_x": "7500/50000", "blue_y": "3000/50000", "white_point_x": "15635/50000", "white_point_y": "16450/50000",
				"min_luminance": "50/10000", "max_luminance": "10000000/10000"},
			map[string]any{"side_data_type": "Content light level metadata", "max_content": 1000, "max_average": 400})
	}
	_ = json.NewEncoder(stdout).Encode(map[string]any{"frames": []any{map[string]any{"side_data_list": side}}})
	return 0
}

func isFakeAV1(path string) bool {
	head := make([]byte, 7)
	if f, err := os.Open(path); err == nil {
		_, _ = io.ReadFull(f, head)
		_ = f.Close()
	}
	return string(head) == "FAKEAV1"
}

func probe(path string, stdout io.Writer) int {
	if isFakeAV1(path) {
		return probeOutput(stdout)
	}
	var side []map[string]any
	if p := os.Getenv(EnvDovi); p != "" {
		n, _ := strconv.Atoi(p)
		side = append(side, map[string]any{"side_data_type": "DOVI configuration record", "dv_profile": n})
	}
	streams := []map[string]any{
		{"index": 0, "codec_type": "video", "codec_name": "mjpeg", "disposition": map[string]int{"attached_pic": 1}},
		{
			"index": 1, "codec_type": "video", "codec_name": envStr(EnvCodec, "h264"),
			"width": int(envFloat(EnvWidth, 1920)), "height": int(envFloat(EnvHeight, 1080)), "pix_fmt": "yuv420p",
			"avg_frame_rate": "24000/1001", "color_transfer": os.Getenv(EnvTransfer),
			"color_primaries": "bt709", "color_space": "bt709",
			"disposition": map[string]int{"attached_pic": 0}, "side_data_list": side,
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

// probeOutput describes a file the fake encoder wrote.
func probeOutput(stdout io.Writer) int {
	streams := []map[string]any{{"codec_type": "video", "codec_name": "av1", "width": 1920, "height": 1080}}
	for i := 0; i < int(envFloat(EnvOutAudio, 1)); i++ {
		streams = append(streams, map[string]any{"codec_type": "audio", "codec_name": "aac"})
	}
	if c := os.Getenv(EnvSubCodec); c != "" {
		streams = append(streams, map[string]any{"codec_type": "subtitle", "codec_name": "subrip"})
	}
	dur := envFloat(EnvOutDuration, envFloat(EnvDuration, 600))
	_ = json.NewEncoder(stdout).Encode(map[string]any{
		"streams": streams, "format": map[string]any{"duration": strconv.FormatFloat(dur, 'f', 6, 64)},
	})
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

package engine

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ContentTraits describe what the original's picture is like, measured
// during the quality check on the frames it decodes anyway, so the
// telemetry can show which kinds of video need which CRF. All are on
// 8-bit luma (a 10-bit source is scaled down first), so sources of any
// bit depth compare.
type ContentTraits struct {
	// SI is spatial information (ITU-T P.910): how much detail and edges
	// a frame has. TI is temporal information: how much changes from one
	// frame to the next, i.e. motion. Mean over the frames, and the most.
	SI    float64 `json:"spatial_info"`
	SIMax float64 `json:"spatial_info_max"`
	TI    float64 `json:"temporal_info"`
	TIMax float64 `json:"temporal_info_max"`
	// Noise is the mean luma difference between a frame and a lightly
	// smoothed copy (3×3 median): grain and noise show up as a high
	// value, clean animation near 0. Sharp edges add a little, so compare
	// it among similar sources.
	Noise float64 `json:"noise"`
	// Frames is how many frames were measured.
	Frames int `json:"frames"`
}

// traitsEvery: the picture is measured on a pair of consecutive frames
// out of every traitsEvery (TI needs the frame before), about 8% of
// them, which keeps it to a few seconds per file.
const traitsEvery = 24

// Where traitsBranch writes its measurements, in the work folder.
const (
	sitiLog  = "traits-siti.log"
	noiseLog = "traits-noise.log"
)

// traitsBranch is a filter graph branch that measures ContentTraits on
// the stream labelled in, writing them to sitiLog and noiseLog in the
// work folder (relative paths: a Windows drive letter would break the
// filter syntax). It consumes the stream.
func traitsBranch(in string) string {
	return fmt.Sprintf("[%s]select='lt(mod(n\\,%d)\\,2)',format=gray,siti,metadata=print:file=%s,split[tc][td];"+
		"[td]median=radius=1[tm];[tc][tm]blend=all_mode=difference,signalstats,"+
		"metadata=print:key=lavfi.signalstats.YAVG:file=%s,nullsink", in, traitsEvery, sitiLog, noiseLog)
}

var (
	siRe    = regexp.MustCompile(`lavfi\.siti\.si=([0-9.]+)`)
	tiRe    = regexp.MustCompile(`lavfi\.siti\.ti=([0-9.]+)`)
	noiseRe = regexp.MustCompile(`lavfi\.signalstats\.YAVG=([0-9.]+)`)
)

// readTraits reads what traitsBranch wrote in work, and removes it; nil
// if nothing was measured.
func readTraits(work string) *ContentTraits {
	read := func(name string) string {
		p := filepath.Join(work, name)
		b, _ := os.ReadFile(p)
		_ = os.Remove(p)
		return string(b)
	}
	siti, noiseOut := read(sitiLog), read(noiseLog)
	si := floats(siRe, siti)
	if len(si) == 0 {
		return nil
	}
	// The frames come in pairs; only the second of each has its own
	// frame before it, so only its TI is motion.
	var ti []float64
	for i, v := range floats(tiRe, siti) {
		if i%2 == 1 {
			ti = append(ti, v)
		}
	}
	noise := floats(noiseRe, noiseOut)
	return &ContentTraits{SI: round2(mean(si)), SIMax: round2(maxOf(si)), TI: round2(mean(ti)), TIMax: round2(maxOf(ti)),
		Noise: round2(mean(noise)), Frames: len(si)}
}

func floats(re *regexp.Regexp, s string) []float64 {
	var out []float64
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			out = append(out, v)
		}
	}
	return out
}

func maxOf(v []float64) float64 {
	m := 0.0
	for _, x := range v {
		m = math.Max(m, x)
	}
	return m
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// bitDepth reads the bits per sample from a pixel format name, e.g. 10
// for yuv420p10le; 8 when it names none.
func bitDepth(pixFmt string) int {
	for _, d := range []string{"16", "14", "12", "10", "9"} {
		if strings.Contains(pixFmt, "p"+d) {
			n, _ := strconv.Atoi(d)
			return n
		}
	}
	if pixFmt == "" {
		return 0
	}
	return 8
}

// MachineTelemetry is the computer and the tools a run used, so timings
// from different machines or after an upgrade aren't compared as if they
// were the same.
type MachineTelemetry struct {
	Host string `json:"host,omitempty"`
	OS   string `json:"os"`
	Arch string `json:"arch"`
	CPU  string `json:"cpu,omitempty"`
	// CPUs is how many logical CPUs the machine has: SVT-AV1 and VMAF use
	// all of them.
	CPUs   int    `json:"cpus"`
	FFmpeg string `json:"ffmpeg,omitempty"`
	SVTAV1 string `json:"svt_av1,omitempty"`
}

// machineProbeInput is the tiny generated picture encoded to read
// SVT-AV1's version.
const machineProbeInput = "color=s=64x64:d=0.1"

var svtVersionRe = regexp.MustCompile(`SVT-AV1 Encoder Lib (v?[0-9][^\s]*)`)

// machineInfo describes this computer and its ffmpeg: one tiny encode to
// read SVT-AV1's version, well under a second.
func machineInfo(ctx context.Context, ffmpeg string) *MachineTelemetry {
	m := &MachineTelemetry{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), CPU: cpuName(ctx)}
	m.Host, _ = os.Hostname()
	if ffmpeg == "" {
		return m
	}
	if v := ffmpegVersion(ctx, ffmpeg); v != "version unknown" {
		m.FFmpeg = strings.TrimPrefix(strings.SplitN(v, " Copyright", 2)[0], "ffmpeg version ")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var stderr strings.Builder
	_ = runFFmpegCapture(ctx, ffmpeg, []string{"-hide_banner", "-nostdin", "-f", "lavfi", "-i", machineProbeInput,
		"-frames:v", "1", "-c:v", "libsvtav1", "-f", "null", "-"}, nil, &stderr)
	if s := svtVersionRe.FindStringSubmatch(stderr.String()); s != nil {
		m.SVTAV1 = s[1]
	}
	return m
}

// cpuName is the processor's model name, or "" where it can't be read.
func cpuName(ctx context.Context) string {
	switch runtime.GOOS {
	case "linux":
		b, err := os.ReadFile("/proc/cpuinfo")
		if err != nil {
			return ""
		}
		for _, line := range strings.Split(string(b), "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
				return strings.TrimSpace(v)
			}
		}
	case "windows":
		return strings.TrimSpace(os.Getenv("PROCESSOR_IDENTIFIER"))
	case "darwin":
		out, err := exec.CommandContext(ctx, "sysctl", "-n", "machdep.cpu.brand_string").Output()
		if err == nil {
			return strings.TrimSpace(string(out))
		}
	}
	return ""
}

// VMAFSpread is how the finished file's frame scores are spread, from the
// quality check: whether a miss comes from one bad scene, and whether the
// samples saw the hardest parts.
type VMAFSpread struct {
	Min    float64 `json:"min"`
	P1     float64 `json:"p1"`
	P5     float64 `json:"p5"`
	Median float64 `json:"median"`
	// Worst are the worst stretches of the file, worst first.
	Worst []WorstSpot `json:"worst,omitempty"`
	// The profile: the whole file in windows of ProfileSeconds, in order
	// (window i starts at i × ProfileSeconds). ProfileVMAF is each
	// window's mean, ProfileLow its worst 5% and ProfileFrames how many
	// of its frames were scored (0: none, its scores are 0). With
	// SampleSpans, where the search's samples sat ([start, end) in
	// seconds), it lets a replay try other sample counts and spots
	// against the whole file without encoding anything.
	ProfileSeconds float64      `json:"profile_seconds,omitempty"`
	ProfileVMAF    []float64    `json:"profile_vmaf,omitempty"`
	ProfileLow     []float64    `json:"profile_low,omitempty"`
	ProfileFrames  []int        `json:"profile_frames,omitempty"`
	SampleSpans    [][2]float64 `json:"sample_spans,omitempty"`
}

// ProfileSeconds is the window length of VMAFSpread's profile.
const ProfileSeconds = 10.0

// WorstSpot is a stretch of WorstSpotSeconds where the finished file
// scores worst.
type WorstSpot struct {
	Start float64 `json:"start_seconds"`
	VMAF  float64 `json:"vmaf"` // mean over the stretch
	Min   float64 `json:"min"`
	// InSample: a search sample covered part of this stretch.
	InSample bool `json:"in_sample"`
}

// WorstSpotSeconds is the length of the stretches the worst spots are
// picked from; worstSpots is how many are kept, at least worstGap seconds
// apart so one bad scene isn't counted twice.
const (
	WorstSpotSeconds = 2.0
	worstSpots       = 5
	worstGap         = 10.0
)

// vmafSpread sums up a quality check's frame scores; frames are their
// frame numbers, fps the frame rate, and spans the samples' [start, end)
// in seconds.
func vmafSpread(scores []float64, frames []int, fps float64, spans [][2]float64) *VMAFSpread {
	if len(scores) == 0 {
		return nil
	}
	sp := &VMAFSpread{Min: round2(slicesMin(scores)), P1: round2(percentile(scores, 1)), P5: round2(percentile(scores, 5)),
		Median: round2(percentile(scores, 50))}
	if fps <= 0 || len(frames) != len(scores) {
		return sp
	}
	sp.profile(scores, frames, fps)
	for _, s := range spans {
		sp.SampleSpans = append(sp.SampleSpans, [2]float64{round2(s[0]), round2(s[1])})
	}
	type win struct {
		start    float64
		sum, min float64
		n        int
	}
	wins := map[int]*win{}
	for i, f := range frames {
		k := int(float64(f) / fps / WorstSpotSeconds)
		w := wins[k]
		if w == nil {
			w = &win{start: float64(k) * WorstSpotSeconds, min: math.Inf(1)}
			wins[k] = w
		}
		w.sum += scores[i]
		w.min = math.Min(w.min, scores[i])
		w.n++
	}
	all := make([]*win, 0, len(wins))
	for _, w := range wins {
		all = append(all, w)
	}
	sort.Slice(all, func(a, b int) bool {
		ma, mb := all[a].sum/float64(all[a].n), all[b].sum/float64(all[b].n)
		if ma != mb {
			return ma < mb
		}
		return all[a].start < all[b].start
	})
	for _, w := range all {
		if len(sp.Worst) == worstSpots {
			break
		}
		near := false
		for _, k := range sp.Worst {
			if math.Abs(k.Start-w.start) < worstGap {
				near = true
				break
			}
		}
		if near {
			continue
		}
		in := false
		for _, s := range spans {
			if w.start < s[1] && w.start+WorstSpotSeconds > s[0] {
				in = true
				break
			}
		}
		sp.Worst = append(sp.Worst, WorstSpot{Start: w.start, VMAF: round2(w.sum / float64(w.n)), Min: round2(w.min), InSample: in})
	}
	return sp
}

// profile fills in the ProfileSeconds windows from the frame scores.
func (sp *VMAFSpread) profile(scores []float64, frames []int, fps float64) {
	var byWin [][]float64
	for i, f := range frames {
		k := int(float64(f) / fps / ProfileSeconds)
		if k < 0 {
			continue
		}
		for len(byWin) <= k {
			byWin = append(byWin, nil)
		}
		byWin[k] = append(byWin[k], scores[i])
	}
	if len(byWin) == 0 {
		return
	}
	sp.ProfileSeconds = ProfileSeconds
	sp.ProfileVMAF = make([]float64, len(byWin))
	sp.ProfileLow = make([]float64, len(byWin))
	sp.ProfileFrames = make([]int, len(byWin))
	for k, v := range byWin {
		if len(v) == 0 {
			continue
		}
		sp.ProfileVMAF[k], sp.ProfileLow[k], sp.ProfileFrames[k] = round2(mean(v)), round2(percentile(v, 5)), len(v)
	}
}

func slicesMin(v []float64) float64 {
	m := math.Inf(1)
	for _, x := range v {
		m = math.Min(m, x)
	}
	return m
}

// sampleSpans are where the search's samples sit in the original, as
// [start, end) in seconds (see extractSamples). The extra samples of a
// close-call re-check are left out: they are sized, never scored.
func sampleSpans(o EncodeOptions, info *MediaInfo) [][2]float64 {
	if info == nil || info.Duration <= 0 {
		return nil
	}
	if wholeFileSample(o, info) {
		return [][2]float64{{0, info.Duration}}
	}
	n, secs := o.samplePlan(info)
	var at []float64
	for i := 0; i < n; i++ {
		at = append(at, float64(i+1)/float64(n+1))
	}
	var out [][2]float64
	for _, f := range at {
		start := math.Max(0, info.Duration*f-secs/2)
		out = append(out, [2]float64{start, math.Min(info.Duration, start+secs)})
	}
	if span, ok := o.startSampleSpan(info); ok {
		out = append(out, span)
	}
	return out
}

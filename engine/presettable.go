package engine

import (
	"fmt"
	"io"
	"text/tabwriter"
	"time"
)

// WritePresetTable writes compare-presets results as a table, with a total
// per preset. Files inside root (if set) are shown relative to it.
func WritePresetTable(w io.Writer, results []PresetResult, root string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "File\tPreset\tCRF\tVMAF\tworst 5%\tEst. size\tof original\tEst. time\t")
	type total struct {
		src, est int64
		time     time.Duration
		files    int
	}
	totals := map[EncodePreset]*total{}
	var order []EncodePreset
	var prev string
	var first *PresetResult
	for i := range results {
		r := results[i]
		name := r.File
		if rel := relTo(root, r.File); root != "" && rel != "" {
			name = rel
		}
		if r.File == prev {
			name = ""
		} else {
			first = nil
		}
		prev = r.File
		if r.Note != "" {
			fmt.Fprintf(tw, "%s\t%s\t\t\t\t\t\t\t%s\n", name, r.Preset, r.Note)
			continue
		}
		vs := ""
		if first != nil && first.EstimatedBytes() > 0 {
			vs = fmt.Sprintf("  (%+.0f%% size, %.1f× time vs %s)", (float64(r.EstimatedBytes())/float64(first.EstimatedBytes())-1)*100,
				r.EstimatedTime().Seconds()/max(first.EstimatedTime().Seconds(), 0.001), first.Preset)
		}
		if first == nil {
			first = &results[i] // the file's first preset is the baseline
		}
		if r.Settled != "" {
			vs += "  " + r.Settled
		}
		est := r.EstimatedBytes()
		fmt.Fprintf(tw, "%s\t%s\t%d\t%.2f\t%.2f\t%s\t%.0f%%\t%s\t%s\n", name, r.Preset, r.CRF, r.VMAF, r.LowVMAF,
			HumanSize(est), float64(est)/float64(max(r.FileBytes, 1))*100, RoundDuration(r.EstimatedTime()), vs)
		t := totals[r.Preset]
		if t == nil {
			t = &total{}
			totals[r.Preset] = t
			order = append(order, r.Preset)
		}
		t.src += r.FileBytes
		t.est += est
		t.time += r.EstimatedTime()
		t.files++
	}
	for _, p := range order {
		t := totals[p]
		fmt.Fprintf(tw, "Total (%d files)\t%s\t\t\t\t%s\t%.0f%%\t%s\t(from %s)\n", t.files, p,
			HumanSize(t.est), float64(t.est)/float64(max(t.src, 1))*100, RoundDuration(t.time), HumanSize(t.src))
	}
	_ = tw.Flush()
	fmt.Fprintln(w, "Estimates scale the samples to the whole file; expect them within about 10-20%, and longer times if the machine is busy.")
}

// WriteFolderEstimate writes the whole-folder estimates.
func WriteFolderEstimate(w io.Writer, original string, est []FolderEstimate) {
	fmt.Fprintf(w, "Whole folder (%s), scaled from each group's tested files:\n", original)
	for _, e := range est {
		if e.Files == 0 {
			fmt.Fprintf(w, "  %-8s no usable result\n", e.Preset)
			continue
		}
		fmt.Fprintf(w, "  %-8s %d files, %s -> about %s (%.0f%%), about %s of encoding\n", e.Preset, e.Files,
			HumanSize(e.SourceBytes), HumanSize(e.Bytes), float64(e.Bytes)/float64(max(e.SourceBytes, 1))*100, RoundDuration(e.Time))
		if e.UntestedFiles > 0 {
			fmt.Fprintf(w, "           not included: %d files (%s) in groups without a result\n", e.UntestedFiles, HumanSize(e.UntestedBytes))
		}
	}
}

// RoundDuration shows a duration to the minute once it's long.
func RoundDuration(d time.Duration) string {
	switch {
	case d >= time.Hour:
		return d.Round(time.Minute).String()
	case d >= time.Minute:
		return d.Round(time.Second).String()
	default:
		return d.Round(100 * time.Millisecond).String()
	}
}

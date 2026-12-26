package engine

import (
	"fmt"
	"html"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// DashboardFile is the dashboard written into a New folder from its
// telemetry log (see TelemetryFile).
const DashboardFile = "filecompare-dashboard.html"

// DashboardData is what the dashboard shows, worked out from a New
// folder's telemetry by AnalyzeTelemetry.
type DashboardData struct {
	Runs int
	// Time spent over every run, by stage. Other is the rest of the runs'
	// time: probing, sample extraction outside a search, moving on.
	Time TimeSplit
	// RunTimes is each run's split, oldest first.
	RunTimes []RunTime
	// Searched counts files whose search encoded at least one sample;
	// Cached the ones whose CRF came from the cache with no search.
	Searched, Cached int
	// Tries[n] counts searches that encoded n CRFs (the last bucket is
	// that many or more).
	Tries []int
	// Groups is the search time per batch group, most first.
	Groups []GroupSearch
	// Slowest are the files with the longest searches.
	Slowest []FileTelemetry

	// Savings: what searching each file saved over reusing its batch
	// group's CRF, and how often that CRF held (Savings.Same).
	Savings SearchSavings

	// Sample spread: for each CRF tried on two or more fresh samples, the
	// highest sample VMAF minus the lowest (SpreadVMAF), and the same for
	// their AV1 size as a percentage of the original (SpreadSize, in
	// points). SampleCounts[n] counts those tries by number of samples.
	SpreadVMAF, SpreadSize []float64
	SampleCounts           map[int]int
	// Fewer is what fewer samples would have said, by how many are kept.
	Fewer []FewerSamples

	// Estimates: each estimate against the encodes that followed it.
	Estimates []EstimateAccuracy
	// EstimateSize and EstimateTime are every matched file's errors, in
	// percent (predicted over actual, minus 1).
	EstimateSize, EstimateTime []float64
	// SampleSize and SampleTime are each encoded file's errors against
	// its own search's prediction, in percent.
	SampleSize, SampleTime []float64
	// VMAFGap is the samples' VMAF minus the whole file's (quality
	// check), for each checked file; LowGap the same for the worst 5%.
	VMAFGap, LowGap []float64
	CheckShort      int

	// Spreads are the checked files' frame-score spreads, latest check of
	// each file, lowest 1st percentile first.
	Spreads []FileSpread
	// Sources are the encoded files whose picture was measured, latest of
	// each, highest CRF first.
	Sources []FileTelemetry
	// V1 are the files the quality check also scored with VMAF v1, latest
	// check of each, TargetVMAF filled in.
	V1 []FileTelemetry
	// Machines are the computers and tool versions the runs used.
	Machines []MachineSummary
}

// FileSpread is one checked file's frame-score spread.
type FileSpread struct {
	Rel        string
	CRF        int
	TargetVMAF float64
	CheckVMAF  float64
	Spread     VMAFSpread
	Short      bool
}

// MachineSummary is the runs on one computer with one set of versions.
type MachineSummary struct {
	Machine  MachineTelemetry
	Versions []string
	Runs     int
	// Encoded files: their running time, and the time their full
	// encodes and searches took.
	Encoded                     int
	VideoSec, EncodeSec         float64
	Searched                    int
	SearchSec, SearchedVideoSec float64
}

// TimeSplit is time in seconds by stage. Search includes Extract,
// SampleEncode, SampleVMAF and Recheck; Other includes Probe and Verify.
type TimeSplit struct {
	Search, SampleEncode, Encode, Check, Other float64

	Probe, Extract, SampleVMAF, Recheck, Verify float64

	// The part of the time above that redos cost (see FileTelemetry's
	// redo fields): RedoSearch inside Search, RedoEncode inside Encode,
	// RedoCheck inside Check, RedoVerify inside Verify. For files recorded
	// before those fields, the encode, check and verify parts are
	// estimated by splitting the file's time evenly over its attempts
	// (RedoEstimated is how much of the redo time is such an estimate),
	// and the search part isn't known (RedoSearchUnknown counts them).
	// RedoSampleEncode is the part of RedoSearch spent encoding samples;
	// RedoSampleUnknown counts files whose redo search was recorded before
	// that was kept apart (their redo search is all in the rest).
	RedoSearch, RedoEncode, RedoCheck, RedoVerify float64
	RedoSampleEncode                              float64
	RedoEstimated                                 float64
	RedoFiles, RedoSearchUnknown                  int
	RedoSampleUnknown                             int
}

// add adds a file's times.
func (t *TimeSplit) add(f *FileTelemetry) {
	t.Search += f.SearchSec
	t.SampleEncode += f.SampleEncodeSec
	t.Encode += f.EncodeSec
	t.Check += f.CheckSec
	t.Probe += f.ProbeSec
	t.Extract += f.ExtractSec
	t.SampleVMAF += f.SampleVMAFSec
	t.Recheck += f.RecheckSec
	t.Verify += f.VerifySec
	switch {
	case f.RedoSec() > 0:
		t.RedoFiles++
		t.RedoSearch += f.RedoSearchSec
		t.RedoEncode += f.RedoEncodeSec
		t.RedoCheck += f.RedoCheckSec
		t.RedoVerify += f.RedoVerifySec
		switch {
		case f.RedoSampleEncodeSec != nil:
			t.RedoSampleEncode += *f.RedoSampleEncodeSec
		case f.RedoSearchSec > 0:
			t.RedoSampleUnknown++
		}
	case f.Redos > 0:
		// Recorded before the redo fields: each attempt is taken to
		// cost the same.
		t.RedoFiles++
		t.RedoSearchUnknown++
		frac := float64(f.Redos) / float64(f.Redos+1)
		e, c, v := f.EncodeSec*frac, f.CheckSec*frac, f.VerifySec*frac
		t.RedoEncode += e
		t.RedoCheck += c
		t.RedoVerify += v
		t.RedoEstimated += e + c + v
	}
}

// Redo is the time redos cost, as far as it is known.
func (t TimeSplit) Redo() float64 { return t.RedoSearch + t.RedoEncode + t.RedoCheck + t.RedoVerify }

// RedoSearchRest is the redo searches' time outside sample encodes:
// cutting and scoring the samples, and the size re-check.
func (t TimeSplit) RedoSearchRest() float64 { return math.Max(0, t.RedoSearch-t.RedoSampleEncode) }

// Ideal is the time without redos: every file's first pick held.
func (t TimeSplit) Ideal() float64 { return math.Max(0, t.Total()-t.Redo()) }

// sum adds another split.
func (t *TimeSplit) sum(o TimeSplit) {
	t.Search += o.Search
	t.SampleEncode += o.SampleEncode
	t.Encode += o.Encode
	t.Check += o.Check
	t.Other += o.Other
	t.Probe += o.Probe
	t.Extract += o.Extract
	t.SampleVMAF += o.SampleVMAF
	t.Recheck += o.Recheck
	t.Verify += o.Verify
	t.RedoSearch += o.RedoSearch
	t.RedoEncode += o.RedoEncode
	t.RedoCheck += o.RedoCheck
	t.RedoVerify += o.RedoVerify
	t.RedoEstimated += o.RedoEstimated
	t.RedoFiles += o.RedoFiles
	t.RedoSearchUnknown += o.RedoSearchUnknown
	t.RedoSampleEncode += o.RedoSampleEncode
	t.RedoSampleUnknown += o.RedoSampleUnknown
}

// Stage is one step and the seconds it took.
type Stage struct {
	Name, About string
	Sec         float64
	// Part is the stage it belongs to: search, encode, check or other.
	Part string
}

// Stages breaks the time down step by step, most first.
func (t TimeSplit) Stages() []Stage {
	searchRest := math.Max(0, t.Search-t.Extract-t.SampleEncode-t.SampleVMAF-t.Recheck)
	other := math.Max(0, t.Other-t.Probe-t.Verify)
	st := []Stage{
		{"Sample encodes", "SVT-AV1 encoding the samples at each CRF tried", t.SampleEncode, "search"},
		{"Sample VMAF scoring", "scoring each sample encode (every 3rd frame while searching, every frame for the pick)", t.SampleVMAF, "search"},
		{"Sample extraction", "cutting the samples out of the original", t.Extract, "search"},
		{"Close-call re-checks", "extra samples encoded when a file is near the size threshold", t.Recheck, "search"},
		{"Search, the rest", "between those steps: work folders, the cache, picking the next CRF", searchRest, "search"},
		{"Full encodes", "the whole file through SVT-AV1 (or copying in the search's encode)", t.Encode, "encode"},
		{"Quality check VMAF", "scoring the finished file against the original", t.Check, "check"},
		{"Probing", "ffprobe on each original, HDR metadata", t.Probe, "other"},
		{"Verifying encodes", "ffprobe on each finished file", t.Verify, "other"},
		{"Other", "between files, writing reports and logs", other, "other"},
	}
	sort.SliceStable(st, func(a, b int) bool { return st[a].Sec > st[b].Sec })
	return st
}

// Total is all of it.
func (t TimeSplit) Total() float64 { return t.Search + t.Encode + t.Check + t.Other }

// RunTime is one run's time split.
type RunTime struct {
	ID, Kind, Outcome, Reason string
	When                      time.Time
	Files, Encoded            int
	// Skipped: files the run skipped; SkippedBefore, files skipped
	// before it started (already done); SkipReasons, both by reason.
	Skipped, SkippedBefore int
	SkipReasons            map[string]int
	Time                   TimeSplit
}

// GroupSearch is a batch group's search time.
type GroupSearch struct {
	Group           string
	Files, Searched int
	// Started from the group's CRF: it held, the file could go higher,
	// or the file fell short of the target there.
	Held, Higher, Short    int
	SearchSec, TotalSec    float64
	VideoSec               float64 // running time of the searched files
	SavedBytes, StartBytes int64
}

// SearchSavings compares each searched file's pick with its batch
// group's CRF (where its search started), both as predicted by the same
// samples.
type SearchSavings struct {
	// Files searched from their group's CRF and measured there.
	Files int
	// Higher: the search found a higher CRF than the group's (smaller
	// file) still reaching the target; Saved is the bytes saved there.
	Higher int
	Saved  int64
	// Short: the group's CRF fell short of the target on this file, so
	// reusing it would have lost quality; Spent is the bytes the lower
	// CRF cost to reach the target.
	Short int
	Spent int64
	// Same: the search settled on the group's CRF.
	Same int
	// SourceBytes are the files' original sizes; SearchSec their search
	// time, the cost.
	SourceBytes int64
	SearchSec   float64
}

// FewerSamples compares every K-sample subset of each try's samples with
// all of them: how far the subset's VMAF (VMAFErr) and size (SizeErr,
// percentage points) land from the full set's, and how often its mean
// VMAF falls on the other side of the target (Flips of Compared).
type FewerSamples struct {
	K                 int
	VMAFErr, SizeErr  []float64
	Flips, Compared   int
	Tries, FromOfMost int // tries compared; FromOfMost: most samples among them
}

// EstimateAccuracy is one estimate scored against the encodes after it.
type EstimateAccuracy struct {
	When                time.Time
	Mode                string
	Predicted, Encoded  int // files predicted, and encoded since
	PredBytes, ActBytes int64
	// Time over the encoded files that had a predicted time.
	TimeFiles         int
	PredSec, ActSec   float64
	TotalPredBytes    int64
	TotalPredSec      float64
	TotalSourceBytes  int64
	PredictedSkipping int
}

// maxTries is the last bucket of DashboardData.Tries.
const maxTries = 8

// AnalyzeTelemetry works out the dashboard from telemetry records.
func AnalyzeTelemetry(recs []TelemetryRecord) DashboardData {
	var d DashboardData
	d.Tries = make([]int, maxTries+1)
	byRun := map[string]*RunTime{}
	var order []string
	runFor := func(r TelemetryRecord) *RunTime {
		rt := byRun[r.RunID]
		if rt == nil {
			rt = &RunTime{ID: r.RunID, Kind: r.RunKind, When: r.When}
			byRun[r.RunID] = rt
			order = append(order, r.RunID)
		}
		return rt
	}
	groups := map[string]*GroupSearch{}
	savings := map[string]FileTelemetry{}
	var savingsOrder []string
	type estimate struct {
		rec   *EstimateTelemetry
		when  time.Time
		preds map[string]FilePrediction
		acc   *EstimateAccuracy
	}
	var ests []*estimate
	targets := map[string]float64{}
	for _, r := range recs {
		if r.Kind == "run" {
			targets[r.RunID] = r.Run.TargetVMAF
		}
	}
	d.SampleCounts = map[int]int{}
	fewer := map[int]*FewerSamples{}
	spreads, sources := map[string]FileSpread{}, map[string]FileTelemetry{}
	v1 := map[string]FileTelemetry{}
	var spreadOrder, sourceOrder, v1Order []string
	machines := map[string]*MachineSummary{}
	var machineOrder []string
	machineFor := func(r TelemetryRecord) *MachineSummary {
		mt := *r.Machine
		key := strings.Join([]string{mt.Host, mt.OS, mt.Arch, mt.CPU, fmt.Sprint(mt.CPUs), mt.FFmpeg, mt.SVTAV1}, "\x00")
		m := machines[key]
		if m == nil {
			m = &MachineSummary{Machine: mt}
			machines[key] = m
			machineOrder = append(machineOrder, key)
		}
		v := r.Version
		if v == "" {
			v = "dev"
		}
		if !slices.Contains(m.Versions, v) {
			m.Versions = append(m.Versions, v)
		}
		return m
	}
	for _, r := range recs {
		switch r.Kind {
		case "try":
			if r.Try.Reused || len(r.Try.Samples) < 2 {
				continue
			}
			sampleSpread(&d, r.Try.Samples, targets[r.RunID], fewer)
		case "run":
			if r.Machine != nil {
				machineFor(r).Runs++
			}
			rt := runFor(r)
			rt.Outcome, rt.Reason, rt.Files, rt.Encoded = r.Run.Outcome, r.Run.Reason, r.Run.Files, r.Run.Encoded
			rt.Skipped, rt.SkippedBefore, rt.SkipReasons = r.Run.Skipped, r.Run.SkippedBefore, r.Run.SkipReasons
			if !r.Run.Started.IsZero() {
				rt.When = r.Run.Started
			}
			// Other is the run's time outside searches, encodes and
			// checks: probing and verifying among it.
			rt.Time.Other = math.Max(0, r.Run.Seconds-rt.Time.Search-rt.Time.Encode-rt.Time.Check)
			rt.Time.Other = math.Max(rt.Time.Other, rt.Time.Probe+rt.Time.Verify)
		case "estimate":
			e := &estimate{rec: r.Estimate, when: r.When, preds: map[string]FilePrediction{}}
			for _, p := range r.Estimate.Predictions {
				e.preds[p.Rel] = p
			}
			e.acc = &EstimateAccuracy{When: r.When, Mode: r.Estimate.Mode, Predicted: r.Estimate.Files, TotalPredBytes: r.Estimate.Bytes,
				TotalPredSec: r.Estimate.TimeSec, TotalSourceBytes: r.Estimate.SourceBytes, PredictedSkipping: r.Estimate.SkipFiles}
			ests = append(ests, e)
		case "file":
			f := r.File
			rt := runFor(r)
			rt.Time.add(f)
			if f.TriesNew > 0 {
				d.Searched++
				d.Tries[min(f.TriesNew, maxTries)]++
				d.Slowest = append(d.Slowest, *f)
			} else if f.CRFFrom == FromCache {
				d.Cached++
			}
			if f.Group != "" {
				g := groups[f.Group]
				if g == nil {
					g = &GroupSearch{Group: f.Group}
					groups[f.Group] = g
				}
				g.Files++
				g.SearchSec += f.SearchSec
				g.TotalSec += f.TotalSec
				if f.TriesNew > 0 {
					g.Searched++
					g.VideoSec += f.DurationSec
				}
			}
			// What searching saved over the group's CRF: the latest
			// search of each file counts.
			if f.StartFrom == FromBatch && f.StartBytes > 0 && f.PredictedBytes > 0 && f.CRF > 0 {
				if _, seen := savings[f.Rel]; !seen {
					savingsOrder = append(savingsOrder, f.Rel)
				}
				savings[f.Rel] = *f
			}
			if r.Machine != nil {
				m := machineFor(r)
				if f.TriesNew > 0 {
					m.Searched++
					m.SearchSec += f.SearchSec
					m.SearchedVideoSec += f.DurationSec
				}
				if r.RunKind == "encode" && f.Status == string(EncodeDone) && f.EncodeSec > 0 && !f.Remuxed {
					m.Encoded++
					m.VideoSec += f.DurationSec
					m.EncodeSec += f.EncodeSec
				}
			}
			if r.RunKind != "encode" || f.Status != string(EncodeDone) {
				continue
			}
			if f.CheckSpread != nil {
				if _, seen := spreads[f.Rel]; !seen {
					spreadOrder = append(spreadOrder, f.Rel)
				}
				target := targets[r.RunID]
				if f.TargetVMAF > 0 {
					target = f.TargetVMAF
				}
				spreads[f.Rel] = FileSpread{Rel: f.Rel, CRF: f.CRF, TargetVMAF: target, CheckVMAF: f.CheckVMAF,
					Spread: *f.CheckSpread, Short: f.CheckShort}
			}
			if f.CheckV1Model != "" {
				if _, seen := v1[f.Rel]; !seen {
					v1Order = append(v1Order, f.Rel)
				}
				c := *f
				if c.TargetVMAF <= 0 {
					c.TargetVMAF = targets[r.RunID]
				}
				v1[f.Rel] = c
			}
			if f.Traits != nil {
				if _, seen := sources[f.Rel]; !seen {
					sourceOrder = append(sourceOrder, f.Rel)
				}
				sources[f.Rel] = *f
			}
			// The search's own predictions against the finished file.
			if f.PredictedBytes > 0 && f.OutputBytes > 0 && f.Redos == 0 {
				d.SampleSize = append(d.SampleSize, pctErr(float64(f.PredictedBytes), float64(f.OutputBytes)))
			}
			if f.PredictedEncodeSec > 0 && f.EncodeSec > 0 && !f.Remuxed && f.Redos == 0 {
				d.SampleTime = append(d.SampleTime, pctErr(f.PredictedEncodeSec, f.EncodeSec))
			}
			if f.CheckEvery > 0 && f.VMAF > 0 {
				d.VMAFGap = append(d.VMAFGap, f.VMAF-f.CheckVMAF)
				d.LowGap = append(d.LowGap, f.LowVMAF-f.CheckLowVMAF)
				if f.CheckShort {
					d.CheckShort++
				}
			}
			// The latest estimate before it that predicted it.
			for i := len(ests) - 1; i >= 0; i-- {
				p, ok := ests[i].preds[f.Rel]
				if !ok || !ests[i].when.Before(r.When) {
					continue
				}
				a := ests[i].acc
				a.Encoded++
				a.PredBytes += p.Bytes
				a.ActBytes += f.OutputBytes
				if p.Bytes > 0 && f.OutputBytes > 0 {
					d.EstimateSize = append(d.EstimateSize, pctErr(float64(p.Bytes), float64(f.OutputBytes)))
				}
				if p.Seconds > 0 && f.EncodeSec > 0 && !f.Remuxed {
					a.TimeFiles++
					a.PredSec += p.Seconds
					a.ActSec += f.EncodeSec
					d.EstimateTime = append(d.EstimateTime, pctErr(p.Seconds, f.EncodeSec))
				}
				break
			}
		}
	}
	for _, id := range order {
		rt := byRun[id]
		d.RunTimes = append(d.RunTimes, *rt)
		d.Time.sum(rt.Time)
	}
	d.Runs = len(order)
	for _, rel := range savingsOrder {
		f := savings[rel]
		s := &d.Savings
		s.Files++
		s.SourceBytes += f.SourceBytes
		s.SearchSec += f.SearchSec
		diff := f.StartBytes - f.PredictedBytes
		g := groups[f.Group]
		if g == nil {
			g = &GroupSearch{Group: f.Group}
			groups[f.Group] = g
		}
		switch {
		case !f.StartPassed:
			s.Short++
			g.Short++
		case diff > 0:
			s.Higher++
			g.Higher++
			s.Saved += diff
		default:
			s.Same++
			g.Held++
		}
		if diff < 0 {
			s.Spent -= diff
		}
		g.StartBytes += f.StartBytes
		g.SavedBytes += diff
	}
	for _, g := range groups {
		d.Groups = append(d.Groups, *g)
	}
	sort.Slice(d.Groups, func(a, b int) bool {
		if d.Groups[a].SearchSec != d.Groups[b].SearchSec {
			return d.Groups[a].SearchSec > d.Groups[b].SearchSec
		}
		return d.Groups[a].Group < d.Groups[b].Group
	})
	sort.SliceStable(d.Slowest, func(a, b int) bool { return d.Slowest[a].SearchSec > d.Slowest[b].SearchSec })
	if len(d.Slowest) > 10 {
		d.Slowest = d.Slowest[:10]
	}
	for _, e := range ests {
		d.Estimates = append(d.Estimates, *e.acc)
	}
	for k := 1; k <= len(fewer); k++ {
		if f := fewer[k]; f != nil {
			d.Fewer = append(d.Fewer, *f)
		}
	}
	for _, rel := range spreadOrder {
		d.Spreads = append(d.Spreads, spreads[rel])
	}
	sort.SliceStable(d.Spreads, func(a, b int) bool { return d.Spreads[a].Spread.P1 < d.Spreads[b].Spread.P1 })
	for _, rel := range sourceOrder {
		d.Sources = append(d.Sources, sources[rel])
	}
	sort.SliceStable(d.Sources, func(a, b int) bool { return d.Sources[a].CRF > d.Sources[b].CRF })
	for _, rel := range v1Order {
		d.V1 = append(d.V1, v1[rel])
	}
	for _, k := range machineOrder {
		d.Machines = append(d.Machines, *machines[k])
	}
	return d
}

// maxSubsetSamples caps the samples whose subsets are all compared.
const maxSubsetSamples = 10

// sampleSpread adds one try's samples to the spread and the fewer-samples
// comparison. target 0: unknown, no flips counted.
func sampleSpread(d *DashboardData, ss []SampleScore, target float64, fewer map[int]*FewerSamples) {
	n := len(ss)
	d.SampleCounts[n]++
	lo, hi := ss[0].VMAF, ss[0].VMAF
	plo, phi := math.Inf(1), math.Inf(-1)
	for _, s := range ss {
		lo, hi = math.Min(lo, s.VMAF), math.Max(hi, s.VMAF)
		if s.SrcBytes > 0 {
			p := float64(s.EncBytes) / float64(s.SrcBytes) * 100
			plo, phi = math.Min(plo, p), math.Max(phi, p)
		}
	}
	d.SpreadVMAF = append(d.SpreadVMAF, hi-lo)
	if phi >= plo {
		d.SpreadSize = append(d.SpreadSize, phi-plo)
	}
	if n > maxSubsetSamples {
		return
	}
	// subset is the frame-weighted VMAF and the size percentage of the
	// samples in mask, as the search would have computed them.
	subset := func(mask int) (vmaf, pct float64) {
		var w, src, enc float64
		for i, s := range ss {
			if mask&(1<<i) == 0 {
				continue
			}
			fw := float64(max(s.Frames, 1))
			vmaf += s.VMAF * fw
			w += fw
			src += float64(s.SrcBytes)
			enc += float64(s.EncBytes)
		}
		if src > 0 {
			pct = enc / src * 100
		}
		return vmaf / w, pct
	}
	allV, allP := subset(1<<n - 1)
	seen := map[int]bool{}
	for mask := 1; mask < 1<<n-1; mask++ {
		k := bitCount(mask)
		f := fewer[k]
		if f == nil {
			f = &FewerSamples{K: k}
			fewer[k] = f
		}
		if !seen[k] {
			seen[k] = true
			f.Tries++
			f.FromOfMost = max(f.FromOfMost, n)
		}
		v, p := subset(mask)
		f.VMAFErr = append(f.VMAFErr, math.Abs(v-allV))
		f.SizeErr = append(f.SizeErr, math.Abs(p-allP))
		if target > 0 {
			f.Compared++
			if (v >= target) != (allV >= target) {
				f.Flips++
			}
		}
	}
}

func bitCount(x int) int {
	n := 0
	for ; x > 0; x &= x - 1 {
		n++
	}
	return n
}

// quantile is the q-quantile (0 to 1) of v, nearest rank; 0 if empty.
func quantile(v []float64, q float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	i := int(math.Ceil(q*float64(len(s)))) - 1
	return s[max(0, min(len(s)-1, i))]
}

// pctErr is how far pred is off actual, in percent of actual.
func pctErr(pred, actual float64) float64 { return (pred/actual - 1) * 100 }

// WriteDashboard reads newRoot's telemetry and writes the dashboard
// beside it, returning its path.
func WriteDashboard(newRoot string, when time.Time) (string, error) {
	recs, err := ReadTelemetry(newRoot)
	if err != nil {
		return "", err
	}
	path := filepath.Join(newRoot, DashboardFile)
	// Written beside it and renamed, so a browser reloading it never loads
	// half a page.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(DashboardPage(recs, newRoot, when)), 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		// Windows can refuse while something holds the page open: write
		// it in place instead.
		_ = os.Remove(tmp)
		if err := os.WriteFile(path, []byte(DashboardPage(recs, newRoot, when)), 0o644); err != nil {
			return "", err
		}
	}
	return path, nil
}

// recVersion is the filecompare version a record was written by.
func recVersion(r TelemetryRecord) string {
	if r.Version == "" {
		return "dev"
	}
	return r.Version
}

// TelemetryVersions are the versions that wrote recs, newest first (by
// when each was last used).
func TelemetryVersions(recs []TelemetryRecord) []string {
	last := map[string]time.Time{}
	var vs []string
	for _, r := range recs {
		v := recVersion(r)
		if _, ok := last[v]; !ok {
			vs = append(vs, v)
		}
		if r.When.After(last[v]) {
			last[v] = r.When
		}
	}
	sort.SliceStable(vs, func(i, j int) bool { return last[vs[i]].After(last[vs[j]]) })
	return vs
}

// RecordsOfVersion are the records version v wrote.
func RecordsOfVersion(recs []TelemetryRecord, v string) []TelemetryRecord {
	var out []TelemetryRecord
	for _, r := range recs {
		if recVersion(r) == v {
			out = append(out, r)
		}
	}
	return out
}

// VersionSummary is one version's headline figures, for comparing
// versions side by side.
type VersionSummary struct {
	Version string
	Last    time.Time
	Runs    int
	// Encoded files and their sizes before and after.
	Encoded                  int
	SourceBytes, OutputBytes int64
	// Searched files and the time their searches took.
	Searched  int
	SearchSec float64
	// Checked files, and those short in the check: the whole file scored
	// under the VMAF target, or its worst 5% under their floor.
	Checked, CheckShort int
	Data                DashboardData
}

// SummarizeVersion works out v's summary from its own records.
func SummarizeVersion(v string, recs []TelemetryRecord) VersionSummary {
	s := VersionSummary{Version: v, Data: AnalyzeTelemetry(recs)}
	s.Runs = s.Data.Runs
	for _, r := range recs {
		if r.When.After(s.Last) {
			s.Last = r.When
		}
		if r.Kind != "file" || r.File == nil {
			continue
		}
		f := r.File
		if f.TriesNew > 0 {
			s.Searched++
			s.SearchSec += f.SearchSec
		}
		if r.RunKind != "encode" || f.Status != string(EncodeDone) {
			continue
		}
		s.Encoded++
		s.SourceBytes += f.SourceBytes
		s.OutputBytes += f.OutputBytes
		if f.CheckEvery > 0 && f.CheckVMAF > 0 {
			s.Checked++
			if f.CheckShort {
				s.CheckShort++
			}
		}
	}
	return s
}

// DashboardPage is the dashboard for recs. With more than one version in
// them it has a picker: all versions together, or one at a time, plus a
// table comparing them.
func DashboardPage(recs []TelemetryRecord, newRoot string, when time.Time) string {
	return dashboardPage(recs, newRoot, when, "")
}

// dashboardPage is DashboardPage with top (HTML) under its heading.
func dashboardPage(recs []TelemetryRecord, newRoot string, when time.Time, top string) string {
	esc := html.EscapeString
	var b strings.Builder
	b.WriteString(HTMLHead("filecompare dashboard"))
	b.WriteString("<style>" + dashboardCSS + "</style>\n")
	b.WriteString("<h1>filecompare dashboard</h1>\n")
	all := AnalyzeTelemetry(recs)
	fmt.Fprintf(&b, "<div class=\"meta\">%s · New: %s · %d runs recorded in %s (raw data, one JSON record per line)</div>\n", when.Format("2006-01-02 15:04:05"), esc(newRoot), all.Runs, TelemetryFile)
	b.WriteString(top)
	if all.Runs == 0 {
		b.WriteString("<p class='empty'>No telemetry yet. Run an estimate or an encode into this folder and the dashboard fills in.</p></body></html>\n")
		return b.String()
	}
	versions := TelemetryVersions(recs)
	if len(versions) < 2 {
		renderDashboardBody(&b, all)
		b.WriteString("</body></html>\n")
		return b.String()
	}
	var sums []VersionSummary
	for _, v := range versions {
		sums = append(sums, SummarizeVersion(v, RecordsOfVersion(recs, v)))
	}
	b.WriteString("<div class='picker'><label for='ver'>Show </label><select id='ver'>")
	for i, v := range versions {
		fmt.Fprintf(&b, "<option value='v%d'>version %s%s</option>", i, esc(v), map[bool]string{true: " (latest)"}[i == 0])
	}
	b.WriteString("<option value='all'>all versions together</option></select></div>\n")
	renderVersions(&b, sums)
	for i, s := range sums {
		fmt.Fprintf(&b, "<section class='ver' id='v%d'><h2 class='vh'>Version %s</h2>\n", i, esc(s.Version))
		renderDashboardBody(&b, s.Data)
		b.WriteString("</section>\n")
	}
	b.WriteString("<section class='ver' id='all'><h2 class='vh'>All versions together</h2>\n")
	renderDashboardBody(&b, all)
	b.WriteString("</section>\n")
	// Without the script every version shows, one after another.
	b.WriteString(`<script>
(function(){var s=document.getElementById('ver');
function show(id){var secs=document.querySelectorAll('section.ver');var ok=false;
for(var i=0;i<secs.length;i++){if(secs[i].id===id){ok=true}}
if(!ok){id=secs[0].id}
for(var i=0;i<secs.length;i++){secs[i].style.display=secs[i].id===id?'':'none'}
s.value=id;if(location.hash!=='#show-'+id){history.replaceState(null,'','#show-'+id)}}
s.addEventListener('change',function(){show(s.value)});
show(location.hash.replace(/^#show-/,''));})();
</script>
`)
	b.WriteString("</body></html>\n")
	return b.String()
}

// renderVersions is the table comparing versions.
func renderVersions(b *strings.Builder, sums []VersionSummary) {
	b.WriteString("<h2>Versions side by side</h2>\n<p>Each version's own runs only, newest first. Pick a version above to see its full dashboard.</p>\n")
	b.WriteString("<table><tr><th>Version</th><th>Last used</th><th class='n'>Runs</th><th class='n'>Encoded</th><th class='n'>AV1 size</th>" +
		"<th class='n'>Search per file</th><th class='n'>Search share</th><th class='n'>Samples vs file size (median)</th>" +
		"<th class='n'>Samples vs whole-file VMAF (median)</th><th class='n'>Short in check</th><th class='n'>Redos cost</th></tr>\n")
	for _, s := range sums {
		size, perFile, below := "–", "–", "–"
		if s.SourceBytes > 0 {
			size = fmt.Sprintf("%.1f%% of original", float64(s.OutputBytes)/float64(s.SourceBytes)*100)
		}
		if s.Searched > 0 {
			perFile = secs(s.SearchSec / float64(s.Searched))
		}
		if s.Checked > 0 {
			below = fmt.Sprintf("%d of %d checked", s.CheckShort, s.Checked)
		}
		redo := redoCell(s.Data.Time)
		if s.Data.Time.RedoFiles > 0 {
			redo += " · " + share(s.Data.Time.Redo(), s.Data.Time.Total())
		}
		fmt.Fprintf(b, "<tr><td>%s</td><td class='n'>%s</td><td class='n'>%d</td><td class='n'>%d</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td></tr>\n",
			html.EscapeString(s.Version), s.Last.Format("2006-01-02 15:04"), s.Runs, s.Encoded, size, perFile,
			share(s.Data.Time.Search, s.Data.Time.Total()), medianText(s.Data.SampleSize, "%"), medianText(s.Data.VMAFGap, ""), below, redo)
	}
	b.WriteString("</table>\n")
}

// Chart colours: validated as a set on the report's dark surface.
const (
	colSearch = "#338ced"
	colEncode = "#e76624"
	colCheck  = "#00a888"
	colOther  = "#6e7681"
)

var partColor = map[string]string{"search": colSearch, "encode": colEncode, "check": colCheck, "other": colOther}

const dashboardCSS = `
.viz{background:#161b22;border:1px solid #30363d;border-radius:8px;padding:1rem;margin-bottom:1rem}
.viz h3{margin:0 0 .25rem;font-size:1rem}.viz .sub{color:#9198a1;font-size:.85rem;margin-bottom:.6rem}
.legend{display:flex;gap:1rem;flex-wrap:wrap;font-size:.85rem;color:#c9d1d9;margin-bottom:.5rem}
.legend i{display:inline-block;width:.75rem;height:.75rem;border-radius:2px;margin-right:.35rem;vertical-align:-1px}
svg text{fill:#9198a1;font-size:11px;font-family:system-ui,sans-serif}svg text.v{fill:#e6edf3}
svg rect.m:hover{opacity:.8}
details{margin:.4rem 0 0}summary{cursor:pointer;color:#9198a1;font-size:.85rem}
.grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(26rem,1fr));gap:1rem}
.answer{font-size:1.05rem;margin:.2rem 0 1rem}
.empty{color:#9198a1}
.bad{color:#f0883e;border:1px solid #f0883e;border-radius:4px;padding:0 .3rem;margin-left:.3rem;font-size:.8rem}
.viz{overflow-x:auto}
td.n{white-space:nowrap}
.picker{margin:0 0 1rem;font-size:1rem}.picker select{font-size:1rem;background:#161b22;color:#e6edf3;border:1px solid #30363d;border-radius:6px;padding:.25rem .5rem}
section.ver h2.vh{border:0;font-size:1.4rem;margin-top:2rem}
.run{background:#161b22;border:1px solid #30363d;border-radius:8px;padding:.75rem 1rem;margin-bottom:1.5rem;display:flex;gap:1rem;align-items:center;flex-wrap:wrap}
.run.paused{border-color:#9e6a03;background:#3b2e00;color:#f0d68a}.run form{margin:0}
.run button{font-size:.95rem;background:#21262d;color:#e6edf3;border:1px solid #30363d;border-radius:6px;padding:.35rem .8rem;cursor:pointer}
.run button:hover{border-color:#8b949e}.run .note{color:#9198a1;font-size:.85rem}
.queue{background:#161b22;border:1px solid #30363d;border-radius:8px;padding:.75rem 1rem;margin-bottom:1.5rem}
.queue h2{margin-top:0}.queue .note{color:#9198a1;font-size:.85rem}.queue form{margin:0}.queue tr.running td{color:#79c0ff}.queue tr.failed td{color:#ff7b72}
.queue form.add{margin-top:.75rem;display:flex;gap:.5rem;flex-wrap:wrap;align-items:center}
.queue input{background:#0d1117;color:#e6edf3;border:1px solid #30363d;border-radius:6px;padding:.3rem .5rem}
.queue button{font-size:.95rem;background:#21262d;color:#e6edf3;border:1px solid #30363d;border-radius:6px;padding:.35rem .8rem;cursor:pointer}
.queue button:hover{border-color:#8b949e}
`

// RenderDashboard is the dashboard page for one set of figures.
func RenderDashboard(d DashboardData, newRoot string, when time.Time) string {
	esc := html.EscapeString
	var b strings.Builder
	b.WriteString(HTMLHead("filecompare dashboard"))
	b.WriteString("<style>" + dashboardCSS + "</style>\n<h1>filecompare dashboard</h1>\n")
	fmt.Fprintf(&b, "<div class=\"meta\">%s · New: %s · %d runs recorded in %s (raw data, one JSON record per line)</div>\n", when.Format("2006-01-02 15:04"), esc(newRoot), d.Runs, TelemetryFile)
	if d.Runs == 0 {
		b.WriteString("<p class='empty'>No telemetry yet. Run an estimate or an encode into this folder and the dashboard fills in.</p></body></html>\n")
		return b.String()
	}
	renderDashboardBody(&b, d)
	b.WriteString("</body></html>\n")
	return b.String()
}

// renderDashboardBody is every section of the dashboard for d.
func renderDashboardBody(b *strings.Builder, d DashboardData) {
	renderTime(b, d)
	renderSavings(b, d)
	renderSamples(b, d)
	renderAccuracy(b, d)
	renderSpread(b, d)
	renderV1(b, d)
	renderSources(b, d)
	renderSkipped(b, d)
	renderMachines(b, d)
}

func secs(s float64) string {
	if s <= 0 {
		return "0s"
	}
	return shortDuration(time.Duration(s * float64(time.Second)))
}

func share(part, whole float64) string {
	if whole <= 0 {
		return "–"
	}
	return fmt.Sprintf("%.0f%%", part/whole*100)
}

func cards(b *strings.Builder, cs [][2]string) {
	b.WriteString("<div class=\"cards\">")
	for _, c := range cs {
		fmt.Fprintf(b, "<div class='card'><div class='v'>%s</div><div class='l'>%s</div></div>", html.EscapeString(c[1]), html.EscapeString(c[0]))
	}
	b.WriteString("</div>\n")
}

func legend(b *strings.Builder, items ...[2]string) {
	b.WriteString("<div class='legend'>")
	for _, it := range items {
		fmt.Fprintf(b, "<span><i style='background:%s'></i>%s</span>", it[1], html.EscapeString(it[0]))
	}
	b.WriteString("</div>")
}

func renderTime(b *strings.Builder, d DashboardData) {
	t := d.Time
	b.WriteString("<h2>Where the time goes</h2>\n")
	fmt.Fprintf(b, "<p class='answer'>Searching took <b>%s</b> of <b>%s</b> recorded (%s). Full encodes took %s (%s), quality checks %s (%s).</p>\n",
		secs(t.Search), secs(t.Total()), share(t.Search, t.Total()), secs(t.Encode), share(t.Encode, t.Total()), secs(t.Check), share(t.Check, t.Total()))
	perFile := 0.0
	if d.Searched > 0 {
		perFile = t.Search / float64(d.Searched)
	}
	cards(b, [][2]string{
		{"Searching", secs(t.Search)},
		{"Full encodes", secs(t.Encode)},
		{"Quality checks", secs(t.Check)},
		{"Other (probing, verifying, between files)", secs(t.Other)},
		{"Files searched", fmt.Sprint(d.Searched)},
		{"Average search per file", secs(perFile)},
		{"CRF from the cache, no search", fmt.Sprint(d.Cached)},
	})

	renderRedo(b, t)
	renderRedoRuns(b, d.RunTimes)

	b.WriteString("<div class='viz'><h3>What the time goes on, step by step</h3><div class='sub'>All runs together, most first. Hover a bar for what the step is.</div>")
	legend(b, [2]string{"Search", colSearch}, [2]string{"Full encode", colEncode}, [2]string{"Quality check", colCheck}, [2]string{"Other", colOther})
	var sbars []hbar
	for _, st := range t.Stages() {
		sbars = append(sbars, hbar{Label: st.Name, Value: st.Sec, Color: partColor[st.Part],
			Text: fmt.Sprintf("%s (%s of all time): %s", secs(st.Sec), share(st.Sec, t.Total()), st.About)})
	}
	b.WriteString(hbars(sbars, colSearch, func(v float64) string { return secs(v) + " · " + share(v, t.Total()) }))
	b.WriteString("<details><summary>Table</summary><table><tr><th>Step</th><th>What it is</th><th class='n'>Time</th><th class='n'>Share</th></tr>")
	for _, st := range t.Stages() {
		fmt.Fprintf(b, "<tr><td>%s</td><td>%s</td><td class='n'>%s</td><td class='n'>%s</td></tr>", html.EscapeString(st.Name), html.EscapeString(st.About), secs(st.Sec), share(st.Sec, t.Total()))
	}
	b.WriteString("</table></details></div>\n")

	b.WriteString("<div class='viz'><h3>Where each run's time went</h3><div class='sub'>Oldest at the top. Hover a bar for its figures.</div>")
	legend(b, [2]string{"Search", colSearch}, [2]string{"Full encode", colEncode}, [2]string{"Quality check", colCheck}, [2]string{"Other", colOther})
	var rows []stackRow
	for _, r := range d.RunTimes {
		label := r.When.Format("Jan 2 15:04") + " " + r.Kind
		rows = append(rows, stackRow{Label: label, Values: []float64{r.Time.Search, r.Time.Encode, r.Time.Check, r.Time.Other}})
	}
	b.WriteString(stackedBars(rows, []string{"Search", "Full encode", "Quality check", "Other"}, []string{colSearch, colEncode, colCheck, colOther}, secs))
	b.WriteString("<details><summary>Table</summary><table><tr><th>Run</th><th>Outcome</th><th class='n'>Files</th><th class='n'>Encoded</th><th class='n'>Skipped</th><th class='n'>Search</th><th class='n'>Encode</th><th class='n'>Check</th><th class='n'>Other</th><th class='n'>Search share</th><th class='n'>Redos cost</th><th class='n'>Ideal (no redos)</th></tr>")
	for _, r := range d.RunTimes {
		out := r.Outcome
		if out == "" {
			// No run record yet: still going, or it crashed.
			out = "in progress (or ended without finishing)"
		}
		if r.Reason != "" {
			out += ": " + r.Reason
		}
		fmt.Fprintf(b, "<tr><td>%s %s</td><td>%s</td><td class='n'>%d</td><td class='n'>%d</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td></tr>",
			r.When.Format("2006-01-02 15:04"), r.Kind, html.EscapeString(out), r.Files, r.Encoded, skippedCell(r), secs(r.Time.Search), secs(r.Time.Encode), secs(r.Time.Check), secs(r.Time.Other), share(r.Time.Search, r.Time.Total()),
			redoCell(r.Time), secs(r.Time.Ideal()))
	}
	b.WriteString("</table></details></div>\n")

	b.WriteString("<div class='grid'>")
	b.WriteString("<div class='viz'><h3>CRFs encoded per search</h3><div class='sub'>Each try encodes and scores every sample. Tries taken from saved measurements are free and not counted.</div>")
	var bars []bar
	for n := 1; n <= maxTries; n++ {
		l := fmt.Sprint(n)
		if n == maxTries {
			l += "+"
		}
		bars = append(bars, bar{Label: l, Value: float64(d.Tries[n]), Text: fmt.Sprintf("%s CRFs encoded: %d searches", l, d.Tries[n])})
	}
	b.WriteString(columns(bars, colSearch))
	b.WriteString("</div>")

	b.WriteString("<div class='viz'><h3>Search time by batch group</h3><div class='sub'>The groups that cost the most first. Hover for time per hour of video.</div>")
	var gbars []hbar
	for i, g := range d.Groups {
		if i == 12 || g.SearchSec <= 0 {
			break
		}
		perHour := ""
		if g.VideoSec > 0 {
			perHour = fmt.Sprintf(", %s per hour of video", secs(g.SearchSec/g.VideoSec*3600))
		}
		gbars = append(gbars, hbar{Label: g.Group, Value: g.SearchSec, Text: fmt.Sprintf("%s over %d searches (%s of the group's time)%s", secs(g.SearchSec), g.Searched, share(g.SearchSec, g.TotalSec), perHour)})
	}
	b.WriteString(hbars(gbars, colSearch, secs))
	b.WriteString("</div></div>\n")

	if len(d.Slowest) > 0 {
		b.WriteString("<h3>Slowest searches</h3><table><tr><th>File</th><th>Group</th><th class='n'>Search</th><th class='n'>Encoding samples</th><th class='n'>Scoring samples</th><th class='n'>CRFs encoded</th><th class='n'>From saved</th><th class='n'>Re-check samples</th><th class='n'>Redos</th><th class='n'>Share of the file's time</th></tr>")
		for _, f := range d.Slowest {
			fmt.Fprintf(b, "<tr><td>%s</td><td>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%d</td><td class='n'>%d</td><td class='n'>%d</td><td class='n'>%d</td><td class='n'>%s</td></tr>",
				html.EscapeString(f.Rel), html.EscapeString(f.Group), secs(f.SearchSec), secs(f.SampleEncodeSec), secs(f.SampleVMAFSec), f.TriesNew, f.TriesReused, f.ExtraSamples, f.Redos, share(f.SearchSec, f.TotalSec))
		}
		b.WriteString("</table>\n")
	}
}

// redoCell is a run's redo time for a table, marked when part of it is
// estimated or unknown.
func redoCell(t TimeSplit) string {
	if t.RedoFiles == 0 {
		return "–"
	}
	c := secs(t.Redo())
	if t.RedoEstimated > 0 {
		c = "~" + c
	}
	if t.RedoSearchUnknown > 0 {
		c += "+"
	}
	return c
}

// renderRedo is what redos cost and the time without them.
func renderRedo(b *strings.Builder, t TimeSplit) {
	b.WriteString("<div class='viz'><h3>Redos, and the time without them</h3><div class='sub'>A redo happens when a finished file falls short in the quality check: the search runs again needing more from the samples, and the file is encoded and checked again. <b>Ideal</b> is the time with every file's first pick holding, which is what the search aims for.</div>")
	if t.RedoFiles == 0 {
		fmt.Fprintf(b, "<p class='answer'>No redos: the ideal time is the time recorded, <b>%s</b>.</p></div>\n", secs(t.Total()))
		return
	}
	approx := ""
	if t.RedoEstimated > 0 {
		approx = "about "
	}
	fmt.Fprintf(b, "<p class='answer'>Redos on <b>%d</b> files cost %s<b>%s</b> (%s of all time). Without them it would have taken %s<b>%s</b>.</p>\n",
		t.RedoFiles, approx, secs(t.Redo()), share(t.Redo(), t.Total()), approx, secs(t.Ideal()))
	fmt.Fprintf(b, "<p>Of that, sample encodes took <b>%s</b>, full encodes of the attempts thrown away <b>%s</b> and their quality checks <b>%s</b>.</p>\n",
		secs(t.RedoSampleEncode), secs(t.RedoEncode), secs(t.RedoCheck))
	cards(b, [][2]string{
		{"Ideal total (no redos)", secs(t.Ideal())},
		{"Redos cost", secs(t.Redo())},
		{"Files redone", fmt.Sprint(t.RedoFiles)},
		{"Redo sample encodes", secs(t.RedoSampleEncode)},
		{"Redo full encodes", secs(t.RedoEncode)},
		{"Redo quality checks", secs(t.RedoCheck)},
	})
	parts := redoParts(t)
	b.WriteString("<h3>Where the redo time went</h3><div class='sub'>Hover a bar for what the part is.</div>")
	var bars []hbar
	for _, p := range parts {
		bars = append(bars, hbar{Label: p.name, Value: p.sec, Color: p.color,
			Text: fmt.Sprintf("%s (%s of the redo time): %s", secs(p.sec), share(p.sec, t.Redo()), p.about)})
	}
	b.WriteString(hbars(bars, colSearch, func(v float64) string { return secs(v) + " · " + share(v, t.Redo()) }))
	b.WriteString("<details><summary>Table</summary><table><tr><th>Part</th><th>What it is</th><th class='n'>Time</th><th class='n'>Share of redo time</th><th class='n'>Share of the stage</th></tr>")
	for _, p := range parts {
		fmt.Fprintf(b, "<tr><td>%s</td><td>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td></tr>",
			p.name, p.about, secs(p.sec), share(p.sec, t.Redo()), share(p.sec, p.of))
	}
	b.WriteString("</table></details>")
	if t.RedoSampleUnknown > 0 {
		fmt.Fprintf(b, "<p class='sub'>The redo searches of %d files were recorded before filecompare kept their sample encodes apart: their time is all under the rest of the search, so redo sample encodes are higher than shown.</p>", t.RedoSampleUnknown)
	}
	if t.RedoEstimated > 0 || t.RedoSearchUnknown > 0 {
		fmt.Fprintf(b, "<p class='sub'>Estimated: %s of it comes from files recorded before filecompare kept redo time apart; their encodes, checks and verifying are split evenly over their attempts (redos encode at a lower CRF, which tends to be slower, so this likely runs a little low). Their redo searches (%d files) can't be told apart from the first search and are left out, so the redo time is higher and the ideal lower than shown (marked ~ and + in the run table).</p>",
			secs(t.RedoEstimated), t.RedoSearchUnknown)
	}
	b.WriteString("</div>\n")
}

type redoPart struct {
	name, about string
	sec, of     float64 // of: the stage it is part of
	color       string
}

// redoParts is what the redo time is made of, in the order a redo runs.
func redoParts(t TimeSplit) []redoPart {
	return []redoPart{
		{"Sample encodes", "SVT-AV1 encoding samples in the redo searches (part of Sample encodes)", t.RedoSampleEncode, t.SampleEncode, colSearch},
		{"Rest of the redo searches", "cutting and scoring the samples, and predicting the size again (part of Searching)", t.RedoSearchRest(), t.Search, colSearch},
		{"Thrown-away full encodes", "full encodes of the attempts that fell short (part of Full encodes)", t.RedoEncode, t.Encode, colEncode},
		{"Their quality checks", "checking those attempts (part of Quality checks)", t.RedoCheck, t.Check, colCheck},
		{"Their verifying", "ffprobe on those attempts (part of Other)", t.RedoVerify, t.Verify, colOther},
	}
}

// renderRedoRuns is each run's redo time by part, for the runs that had
// redos.
func renderRedoRuns(b *strings.Builder, runs []RunTime) {
	var rows []stackRow
	var with []RunTime
	for _, r := range runs {
		if r.Time.RedoFiles == 0 {
			continue
		}
		t := r.Time
		rows = append(rows, stackRow{Label: r.When.Format("Jan 2 15:04") + " " + r.Kind,
			Values: []float64{t.RedoSampleEncode, t.RedoEncode, t.RedoCheck, t.RedoSearchRest() + t.RedoVerify}})
		with = append(with, r)
	}
	if len(rows) == 0 {
		return
	}
	b.WriteString("<div class='viz'><h3>Redo time by run</h3><div class='sub'>Runs with redos, oldest at the top. Hover a bar for its figures.</div>")
	names := []string{"Sample encodes", "Full encodes", "Quality checks", "Other (rest of the search, verifying)"}
	legend(b, [2]string{names[0], colSearch}, [2]string{names[1], colEncode}, [2]string{names[2], colCheck}, [2]string{names[3], colOther})
	b.WriteString(stackedBars(rows, names, []string{colSearch, colEncode, colCheck, colOther}, secs))
	b.WriteString("<details><summary>Table</summary><table><tr><th>Run</th><th class='n'>Files redone</th><th class='n'>Sample encodes</th><th class='n'>Full encodes</th><th class='n'>Quality checks</th><th class='n'>Rest of the search</th><th class='n'>Verifying</th><th class='n'>Redos cost</th><th class='n'>Share of the run</th></tr>")
	for _, r := range with {
		t := r.Time
		fmt.Fprintf(b, "<tr><td>%s %s</td><td class='n'>%d</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td></tr>",
			r.When.Format("2006-01-02 15:04"), r.Kind, t.RedoFiles, secs(t.RedoSampleEncode), secs(t.RedoEncode), secs(t.RedoCheck),
			secs(t.RedoSearchRest()), secs(t.RedoVerify), redoCell(t), share(t.Redo(), t.Total()))
	}
	b.WriteString("</table></details></div>\n")
}

func renderSavings(b *strings.Builder, d DashboardData) {
	s := d.Savings
	b.WriteString("<h2>Batch group CRF: hits, misses, and what searching saves</h2>\n")
	b.WriteString("<p>In batch mode, each file's search starts from the median CRF its batch group's files landed on. A <b>hit</b> is a file where that CRF was the answer. A miss is either a file that could go higher (smaller, still on target) or one that fell short of the target there. Sizes are as the file's own samples predicted, at the group's CRF and at the pick.</p>\n")
	if s.Files == 0 {
		b.WriteString("<p class='empty'>No data yet: this needs files searched from their group's CRF (batch mode, after the first file of a group).</p>\n")
		return
	}
	perHour := "–"
	if s.SearchSec > 0 {
		perHour = HumanSize(int64(float64(s.Saved)/s.SearchSec*3600)) + " per search hour"
	}
	fmt.Fprintf(b, "<p class='answer'>The group's CRF was a hit on <b>%d of %d</b> files (%s). The %d that could go higher saved <b>%s</b> (%s of the %d files' original size), and searching all %d took <b>%s</b> (%s). On <b>%d</b> the group's CRF would have fallen short of the VMAF target.</p>\n",
		s.Same, s.Files, share(float64(s.Same), float64(s.Files)), s.Higher, HumanSize(s.Saved), share(float64(s.Saved), float64(s.SourceBytes)), s.Files, s.Files, secs(s.SearchSec), perHour, s.Short)
	cards(b, [][2]string{
		{"Hits: the group's CRF held", fmt.Sprint(s.Same)},
		{"Misses: could go higher", fmt.Sprint(s.Higher)},
		{"Misses: short of the target", fmt.Sprint(s.Short)},
		{"Saved by going above the group's CRF", HumanSize(s.Saved)},
		{"Extra size where the search went below it", HumanSize(s.Spent)},
		{"Search time on these files", secs(s.SearchSec)},
	})
	b.WriteString("<div class='viz'><h3>Hits and misses by batch group</h3><div class='sub'>Files started from their group's CRF. Hover a segment for its count.</div>")
	legend(b, [2]string{"Hit: held", colSearch}, [2]string{"Miss: could go higher", colCheck}, [2]string{"Miss: short of the target", colEncode})
	var rows []stackRow
	for _, g := range d.Groups {
		if g.Held+g.Higher+g.Short > 0 {
			rows = append(rows, stackRow{Label: g.Group, Values: []float64{float64(g.Held), float64(g.Higher), float64(g.Short)}})
		}
	}
	b.WriteString(stackedBars(rows, []string{"Hit: held", "Miss: could go higher", "Miss: short of the target"}, []string{colSearch, colCheck, colEncode},
		func(v float64) string { return trimFloat(v) }))
	b.WriteString("<details><summary>Table</summary><table><tr><th>Group</th><th class='n'>Hits</th><th class='n'>Could go higher</th><th class='n'>Short</th><th class='n'>At the group's CRF</th><th class='n'>Saved (negative: spent to reach the target)</th><th class='n'>Search time</th></tr>")
	for _, g := range d.Groups {
		if g.Held+g.Higher+g.Short == 0 {
			continue
		}
		fmt.Fprintf(b, "<tr><td>%s</td><td class='n'>%d</td><td class='n'>%d</td><td class='n'>%d</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td></tr>",
			html.EscapeString(g.Group), g.Held, g.Higher, g.Short, HumanSize(g.StartBytes), HumanSize(g.SavedBytes), secs(g.SearchSec))
	}
	b.WriteString("</table></details></div>\n")
}

func renderSamples(b *strings.Builder, d DashboardData) {
	b.WriteString("<h2>Could fewer samples do?</h2>\n")
	b.WriteString("<p>Each CRF tried is scored on every sample of the file. This takes every smaller set of those samples and compares its VMAF and size with what all of them said. A flip is a set whose mean VMAF lands on the other side of the target. It's an approximation: with fewer samples the search would also place them differently in the file.</p>\n")
	if len(d.SpreadVMAF) == 0 {
		b.WriteString("<p class='empty'>No data yet: this needs CRFs tried on two or more fresh samples.</p>\n")
		return
	}
	var counts []string
	for n := range d.SampleCounts {
		counts = append(counts, fmt.Sprintf("%d tries on %d samples", d.SampleCounts[n], n))
	}
	sort.Strings(counts)
	cards(b, [][2]string{
		{"Tries with per-sample scores", fmt.Sprint(len(d.SpreadVMAF))},
		{"Sample VMAF spread (highest − lowest), median", fmt.Sprintf("%.2f", quantile(d.SpreadVMAF, 0.5))},
		{"…90th percentile", fmt.Sprintf("%.2f", quantile(d.SpreadVMAF, 0.9))},
		{"Sample size spread, median (points of the original)", fmt.Sprintf("%.1f", quantile(d.SpreadSize, 0.5))},
	})
	b.WriteString("<div class='viz'><h3>VMAF error of fewer samples</h3><div class='sub'>90th percentile of |subset VMAF − all samples' VMAF|, by samples kept. " + html.EscapeString(strings.Join(counts, ", ")) + ".</div>")
	var bars []bar
	for _, f := range d.Fewer {
		bars = append(bars, bar{Label: fmt.Sprintf("%d kept", f.K), Value: math.Round(quantile(f.VMAFErr, 0.9)*100) / 100,
			Text: fmt.Sprintf("%d kept: median %.2f, 90th percentile %.2f, %d of %d flips", f.K, quantile(f.VMAFErr, 0.5), quantile(f.VMAFErr, 0.9), f.Flips, f.Compared)})
	}
	b.WriteString(columns(bars, colCheck))
	b.WriteString("<table><tr><th>Samples kept</th><th class='n'>Tries</th><th class='n'>Sets compared</th><th class='n'>VMAF error, median</th><th class='n'>VMAF error, 90th pct</th><th class='n'>VMAF error, worst</th><th class='n'>Size error, median (points)</th><th class='n'>Size error, 90th pct</th><th class='n'>Pass/fail flips</th></tr>")
	for _, f := range d.Fewer {
		fmt.Fprintf(b, "<tr><td>%d (of up to %d)</td><td class='n'>%d</td><td class='n'>%d</td><td class='n'>%.2f</td><td class='n'>%.2f</td><td class='n'>%.2f</td><td class='n'>%.1f</td><td class='n'>%.1f</td><td class='n'>%d of %d (%s)</td></tr>",
			f.K, f.FromOfMost, f.Tries, len(f.VMAFErr), quantile(f.VMAFErr, 0.5), quantile(f.VMAFErr, 0.9), quantile(f.VMAFErr, 1),
			quantile(f.SizeErr, 0.5), quantile(f.SizeErr, 0.9), f.Flips, f.Compared, share(float64(f.Flips), float64(f.Compared)))
	}
	b.WriteString("</table></div>\n")
}

// errBins are the edges of the error histograms, in percent.
var errBins = []float64{-30, -20, -10, -5, 0, 5, 10, 20, 30}

// gapBins are the edges of the VMAF gap histogram, in VMAF points.
var gapBins = []float64{-1, -0.5, -0.25, 0, 0.25, 0.5, 1, 2}

func renderAccuracy(b *strings.Builder, d DashboardData) {
	b.WriteString("<h2>Estimate accuracy</h2>\n")
	b.WriteString("<p>Errors are predicted against actual: +10% means the prediction was 10% too high. Encode time leaves out the search, as the estimate does.</p>\n")
	cards(b, [][2]string{
		{"Estimate: size, median error", medianText(d.EstimateSize, "%")},
		{"Estimate: encode time, median error", medianText(d.EstimateTime, "%")},
		{"Samples: size, median error", medianText(d.SampleSize, "%")},
		{"Samples: encode time, median error", medianText(d.SampleTime, "%")},
		{"Sampled minus whole-file VMAF, median", medianText(d.VMAFGap, "")},
		{"Short of the target on the whole file", fmt.Sprintf("%d of %d checked", d.CheckShort, len(d.VMAFGap))},
	})

	b.WriteString("<div class='viz'><h3>Each estimate against the encodes after it</h3>")
	if len(d.Estimates) == 0 {
		b.WriteString("<p class='empty'>No estimates recorded yet.</p>")
	} else {
		b.WriteString("<table><tr><th>Estimate</th><th>Settings</th><th class='n'>Encoded / predicted</th><th class='n'>Predicted size</th><th class='n'>Actual size</th><th class='n'>Size error</th><th class='n'>Predicted time</th><th class='n'>Actual time</th><th class='n'>Time error</th></tr>")
		for _, e := range d.Estimates {
			sizeErr, timeErr := "–", "–"
			if e.ActBytes > 0 {
				sizeErr = fmt.Sprintf("%+.1f%%", pctErr(float64(e.PredBytes), float64(e.ActBytes)))
			}
			if e.ActSec > 0 {
				timeErr = fmt.Sprintf("%+.1f%%", pctErr(e.PredSec, e.ActSec))
			}
			fmt.Fprintf(b, "<tr><td>%s</td><td>%s</td><td class='n'>%d / %d</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td></tr>",
				e.When.Format("2006-01-02 15:04"), html.EscapeString(e.Mode), e.Encoded, e.Predicted, HumanSize(e.PredBytes), HumanSize(e.ActBytes), sizeErr, secs(e.PredSec), secs(e.ActSec), timeErr)
		}
		b.WriteString("</table>")
	}
	b.WriteString("</div>\n<div class='grid'>")
	errHist := func(title, sub string, v []float64, col string) {
		fmt.Fprintf(b, "<div class='viz'><h3>%s</h3><div class='sub'>%s · %d files · error in %%, each bar from the value under it</div>", html.EscapeString(title), html.EscapeString(sub), len(v))
		if len(v) == 0 {
			b.WriteString("<p class='empty'>No data yet.</p></div>")
			return
		}
		b.WriteString(columns(histogram(v, errBins, "%"), col))
		b.WriteString("</div>")
	}
	errHist("Estimate: size error per file", "The estimate's prediction for each file against its encode", d.EstimateSize, colSearch)
	errHist("Estimate: encode time error per file", "Predicted from the speed costs measured so far", d.EstimateTime, colEncode)
	errHist("Samples: size error per file", "Each file's own samples against its encode", d.SampleSize, colSearch)
	errHist("Samples: encode time error per file", "Each file's sample encode speed against its full encode", d.SampleTime, colEncode)
	b.WriteString("<div class='viz'><h3>Sampled VMAF minus whole-file VMAF</h3><div class='sub'>Positive: the samples scored higher than the finished file (the quality check). " +
		fmt.Sprintf("%d files checked · VMAF points, each bar from the value under it", len(d.VMAFGap)) + "</div>")
	if len(d.VMAFGap) == 0 {
		b.WriteString("<p class='empty'>No quality checks recorded yet.</p>")
	} else {
		b.WriteString(columns(histogram(d.VMAFGap, gapBins, ""), colCheck))
		fmt.Fprintf(b, "<div class='sub'>Mean gap %+.2f, worst 5%% of frames mean gap %+.2f.</div>", mean(d.VMAFGap), mean(d.LowGap))
	}
	b.WriteString("</div></div>\n")
}

func medianText(v []float64, unit string) string {
	if len(v) == 0 {
		return "–"
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	m := s[len(s)/2]
	if len(s)%2 == 0 {
		m = (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	if unit == "%" {
		return fmt.Sprintf("%+.1f%%", m)
	}
	return fmt.Sprintf("%+.2f", m)
}

// histogram counts v into the bins between edges, with an open bin at
// each end.
func histogram(v []float64, edges []float64, unit string) []bar {
	counts := make([]int, len(edges)+1)
	for _, x := range v {
		i := sort.SearchFloat64s(edges, x)
		if i < len(edges) && x == edges[i] {
			i++ // a value on an edge goes in the bin above it
		}
		counts[i]++
	}
	f := func(x float64) string { return fmt.Sprintf("%+g%s", x, unit) }
	var out []bar
	for i, c := range counts {
		// Short labels (the bin's lower edge) keep the axis readable; the
		// hover gives the range.
		var l, r string
		switch {
		case i == 0:
			l, r = fmt.Sprintf("<%+g", edges[0]), "below "+f(edges[0])
		case i == len(edges):
			l, r = fmt.Sprintf("≥%+g", edges[i-1]), f(edges[i-1])+" or more"
		default:
			l, r = fmt.Sprintf("%+g", edges[i-1]), f(edges[i-1])+" to "+f(edges[i])
		}
		out = append(out, bar{Label: l, Value: float64(c), Text: fmt.Sprintf("%s: %d files", r, c)})
	}
	return out
}

type stackRow struct {
	Label  string
	Values []float64
}

// stackedBars is a horizontal stacked bar per row, sharing one scale.
func stackedBars(rows []stackRow, names, colors []string, format func(float64) string) string {
	if len(rows) == 0 {
		return "<p class='empty'>No data yet.</p>"
	}
	const labelW, plotW, rowH, barH = 170.0, 540.0, 26.0, 16.0
	maxV := 0.0
	for _, r := range rows {
		t := 0.0
		for _, v := range r.Values {
			t += v
		}
		maxV = math.Max(maxV, t)
	}
	if maxV <= 0 {
		maxV = 1
	}
	h := float64(len(rows))*rowH + 6
	var b strings.Builder
	fmt.Fprintf(&b, "<svg viewBox='0 0 %[1]f %[2]f' style='width:100%%;max-width:%[1]fpx' role='img'>", labelW+plotW+80, h)
	for i, r := range rows {
		y := float64(i)*rowH + 4
		label := r.Label
		if rs := []rune(label); len(rs) > 28 {
			label = string(rs[:27]) + "…"
		}
		fmt.Fprintf(&b, "<text x='%.0f' y='%.1f' text-anchor='end'><title>%s</title>%s</text>", labelW-8, y+barH-4, html.EscapeString(r.Label), html.EscapeString(label))
		x, total := labelW, 0.0
		for k, v := range r.Values {
			total += v
			w := v / maxV * plotW
			if w < 0.5 {
				continue
			}
			gap := math.Min(2, w/2) // a surface gap between segments
			fmt.Fprintf(&b, "<rect class='m' x='%.1f' y='%.1f' width='%.1f' height='%.0f' rx='2' fill='%s'><title>%s: %s</title></rect>",
				x, y, math.Max(w-gap, 0.5), barH, colors[k], html.EscapeString(r.Label+" · "+names[k]), format(v))
			x += w
		}
		fmt.Fprintf(&b, "<text class='v' x='%.1f' y='%.1f'>%s</text>", x+6, y+barH-4, format(total))
	}
	b.WriteString("</svg>")
	return b.String()
}

type bar struct {
	Label string
	Value float64
	Text  string
}

// columns is a single-series vertical bar chart.
func columns(bars []bar, color string) string {
	const w, h, top, bottom = 460.0, 200.0, 16.0, 34.0
	maxV := 0.0
	for _, c := range bars {
		maxV = math.Max(maxV, c.Value)
	}
	if maxV <= 0 {
		maxV = 1
	}
	slot := w / float64(max(len(bars), 1))
	bw := math.Min(slot*0.7, 40)
	var b strings.Builder
	fmt.Fprintf(&b, "<svg viewBox='0 0 %[1]f %[2]f' style='width:100%%;max-width:%[1]fpx' role='img'>", w, h)
	fmt.Fprintf(&b, "<line x1='0' x2='%.0f' y1='%.0f' y2='%.0f' stroke='#30363d'/>", w, h-bottom, h-bottom)
	for i, c := range bars {
		x := float64(i)*slot + (slot-bw)/2
		bh := c.Value / maxV * (h - top - bottom)
		y := h - bottom - bh
		// A tall transparent hit target over the whole slot.
		fmt.Fprintf(&b, "<g><title>%s</title><rect x='%.1f' y='0' width='%.1f' height='%.0f' fill='transparent'/>", html.EscapeString(c.Text), float64(i)*slot, slot, h-bottom)
		if bh > 0 {
			fmt.Fprintf(&b, "<rect class='m' x='%.1f' y='%.1f' width='%.1f' height='%.1f' rx='3' fill='%s'/>", x, y, bw, bh, color)
			fmt.Fprintf(&b, "<text class='v' x='%.1f' y='%.1f' text-anchor='middle'>%s</text>", x+bw/2, y-4, trimFloat(c.Value))
		}
		b.WriteString("</g>")
		fmt.Fprintf(&b, "<text x='%.1f' y='%.0f' text-anchor='middle'>%s</text>", x+bw/2, h-bottom+14, html.EscapeString(c.Label))
	}
	b.WriteString("</svg>")
	return b.String()
}

type hbar struct {
	Label string
	Value float64
	Text  string
	Color string // "" for the chart's colour
}

// hbars is a single-series horizontal bar chart.
func hbars(bars []hbar, color string, format func(float64) string) string {
	if len(bars) == 0 {
		return "<p class='empty'>No searches yet.</p>"
	}
	const labelW, plotW, rowH, barH = 170.0, 230.0, 24.0, 14.0
	maxV := 0.0
	for _, c := range bars {
		maxV = math.Max(maxV, c.Value)
	}
	if maxV <= 0 {
		maxV = 1
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<svg viewBox='0 0 %[1]f %[2]f' style='width:100%%;max-width:%[1]fpx' role='img'>", labelW+plotW+110, float64(len(bars))*rowH+6)
	for i, c := range bars {
		y := float64(i)*rowH + 4
		label := c.Label
		if r := []rune(label); len(r) > 26 {
			label = string(r[:25]) + "…"
		}
		w := math.Max(c.Value/maxV*plotW, 1)
		fill := color
		if c.Color != "" {
			fill = c.Color
		}
		fmt.Fprintf(&b, "<g><title>%s: %s</title><text x='%.0f' y='%.1f' text-anchor='end'>%s</text>", html.EscapeString(c.Label), html.EscapeString(c.Text), labelW-8, y+barH-3, html.EscapeString(label))
		fmt.Fprintf(&b, "<rect class='m' x='%.0f' y='%.1f' width='%.1f' height='%.0f' rx='3' fill='%s'/>", labelW, y, w, barH, fill)
		fmt.Fprintf(&b, "<text class='v' x='%.1f' y='%.1f'>%s</text></g>", labelW+w+6, y+barH-3, format(c.Value))
	}
	b.WriteString("</svg>")
	return b.String()
}

func trimFloat(v float64) string {
	if v == math.Trunc(v) {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.1f", v)
}

// clock writes seconds into a file as h:mm:ss or m:ss.
func clock(sec float64) string {
	t := int(sec)
	if t >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", t/3600, t/60%60, t%60)
	}
	return fmt.Sprintf("%d:%02d", t/60, t%60)
}

// maxRows caps the per-file tables; the raw log has every file.
const maxRows = 30

func renderSpread(b *strings.Builder, d DashboardData) {
	esc := html.EscapeString
	b.WriteString("<h2>Do the samples see the hardest parts?</h2>\n")
	fmt.Fprintf(b, "<p>The quality check scores the finished file across its whole length. Here is how its frame scores spread: the mean the target is set on, then the 5th and 1st percentiles and the single worst frame. The worst stretch is the %g seconds with the lowest mean; \"in a sample\" means one of the search's samples covered part of it, so the search saw it.</p>\n", WorstSpotSeconds)
	if len(d.Spreads) == 0 {
		b.WriteString("<p class='empty'>No data yet: this needs encodes with the quality check, from this version on.</p>\n")
		return
	}
	in, gaps := 0, []float64{}
	for _, f := range d.Spreads {
		if len(f.Spread.Worst) > 0 && f.Spread.Worst[0].InSample {
			in++
		}
		gaps = append(gaps, f.CheckVMAF-f.Spread.P1)
	}
	cards(b, [][2]string{
		{"Files checked", fmt.Sprint(len(d.Spreads))},
		{"Worst stretch inside a sample", fmt.Sprintf("%d of %d (%s)", in, len(d.Spreads), share(float64(in), float64(len(d.Spreads))))},
		{"Mean minus 1st percentile, median", fmt.Sprintf("%.2f", quantile(gaps, 0.5))},
		{"…worst file", fmt.Sprintf("%.2f", quantile(gaps, 1))},
	})
	b.WriteString("<div class='viz'><h3>Files with the lowest 1st percentile</h3><table><tr><th>File</th><th class='n'>CRF</th><th class='n'>Mean</th><th class='n'>5th pct</th><th class='n'>1st pct</th><th class='n'>Worst frame</th><th>Worst stretch</th><th>Other bad stretches</th></tr>")
	for i, f := range d.Spreads {
		if i == maxRows {
			break
		}
		worst, others := "–", []string{}
		for k, w := range f.Spread.Worst {
			where := "not sampled"
			if w.InSample {
				where = "in a sample"
			}
			t := fmt.Sprintf("%s: %.1f (%s)", clock(w.Start), w.VMAF, where)
			if k == 0 {
				worst = t
			} else {
				others = append(others, t)
			}
		}
		short := ""
		if f.Short {
			short = " <span class='bad'>short</span>"
		}
		fmt.Fprintf(b, "<tr><td>%s%s</td><td class='n'>%d</td><td class='n'>%.2f</td><td class='n'>%.2f</td><td class='n'>%.2f</td><td class='n'>%.2f</td><td>%s</td><td>%s</td></tr>",
			esc(f.Rel), short, f.CRF, f.CheckVMAF, f.Spread.P5, f.Spread.P1, f.Spread.Min, esc(worst), esc(strings.Join(others, " · ")))
	}
	b.WriteString("</table></div>\n")
}

// v1NearTarget is how far from its target a file's whole-file VMAF may be
// for its v1 score to say what the target is worth on v1's scale.
const v1NearTarget = 1.0

// V1Match is what files that met a target scored on a VMAF v1 model.
type V1Match struct {
	Model  string
	Target float64
	// Files were scored with both; Near of them came out within
	// v1NearTarget of the target, and Scores (sorted) and LowScores are
	// those files' v1 means and worst 5%.
	Files, Near       int
	Scores, LowScores []float64
}

// V1Matches groups files by v1 model and target, most files first.
func V1Matches(files []FileTelemetry) []V1Match {
	type key struct {
		model  string
		target float64
	}
	at := map[key]int{}
	var out []V1Match
	for _, f := range files {
		if f.CheckV1Model == "" || f.TargetVMAF <= 0 {
			continue
		}
		k := key{f.CheckV1Model, f.TargetVMAF}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, V1Match{Model: k.model, Target: k.target})
		}
		m := &out[i]
		m.Files++
		if math.Abs(f.CheckVMAF-f.TargetVMAF) <= v1NearTarget {
			m.Near++
			m.Scores = append(m.Scores, f.CheckV1VMAF)
			m.LowScores = append(m.LowScores, f.CheckV1LowVMAF)
		}
	}
	for i := range out {
		sort.Float64s(out[i].Scores)
		sort.Float64s(out[i].LowScores)
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Files > out[b].Files })
	return out
}

func renderV1(b *strings.Builder, d DashboardData) {
	esc := html.EscapeString
	b.WriteString("<h2>What is the target worth on VMAF v1?</h2>\n")
	fmt.Fprintf(b, "<p>With --check-v1 (or “Also score VMAF v1” in the settings), the quality check also scores each file with VMAF v1, Netflix's newer version. It's recorded for comparison only: the search and the check still use the target's own VMAF. The scales differ and there is no fixed conversion, so this shows what files that came out within %g of their target scored on v1. The median is the v1 target that would match today's quality; the wider the range, the more a v1 target would change which files get more or fewer bits.</p>\n", v1NearTarget)
	ms := V1Matches(d.V1)
	if len(ms) == 0 {
		b.WriteString("<p class='empty'>No data yet: this needs encodes with the quality check and --check-v1, and an ffmpeg with the VMAF v1 models (setup-ffmpeg installs one). HDR files aren't scored with v1.</p>\n")
		return
	}
	b.WriteString("<div class='viz'><table><tr><th>v1 model</th><th class='n'>Target</th><th class='n'>Files scored</th><th class='n'>Near the target</th><th class='n'>v1 median</th><th class='n'>Middle half</th><th class='n'>Range</th><th class='n'>v1 worst 5%, median</th></tr>")
	for _, m := range ms {
		median, half, span, low := "–", "–", "–", "–"
		if m.Near > 0 {
			median = fmt.Sprintf("%.1f", quantile(m.Scores, 0.5))
			half = fmt.Sprintf("%.1f to %.1f", quantile(m.Scores, 0.25), quantile(m.Scores, 0.75))
			span = fmt.Sprintf("%.1f to %.1f", quantile(m.Scores, 0), quantile(m.Scores, 1))
			low = fmt.Sprintf("%.1f", quantile(m.LowScores, 0.5))
		}
		fmt.Fprintf(b, "<tr><td>%s</td><td class='n'>%g</td><td class='n'>%d</td><td class='n'>%d</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td></tr>",
			esc(m.Model), m.Target, m.Files, m.Near, median, half, span, low)
	}
	b.WriteString("</table></div>\n")
}

func renderSources(b *strings.Builder, d DashboardData) {
	esc := html.EscapeString
	b.WriteString("<h2>What the sources are like</h2>\n")
	b.WriteString("<p>Each encoded file's picture, measured during its quality check: detail (spatial information, SI), motion (temporal information, TI) and noise or grain, on 8-bit luma so every bit depth compares. Next to them, the CRF the search started at and the one it picked: if busy or grainy sources keep landing far from where their group started, the start CRF could take these into account. Highest CRF first.</p>\n")
	if len(d.Sources) == 0 {
		b.WriteString("<p class='empty'>No data yet: this needs encodes that took samples, from this version on.</p>\n")
		return
	}
	b.WriteString("<div class='viz'><table><tr><th>File</th><th>Codec</th><th class='n'>Bit depth</th><th class='n'>Bits per pixel</th><th class='n'>Detail (SI)</th><th class='n'>Motion (TI)</th><th class='n'>Noise</th><th class='n'>Start CRF</th><th class='n'>CRF</th></tr>")
	for i, f := range d.Sources {
		if i == maxRows {
			break
		}
		start := "–"
		if f.StartCRF > 0 {
			start = fmt.Sprint(f.StartCRF)
		}
		fmt.Fprintf(b, "<tr><td>%s</td><td>%s</td><td class='n'>%d</td><td class='n'>%.3f</td><td class='n'>%.1f</td><td class='n'>%.1f</td><td class='n'>%.2f</td><td class='n'>%s</td><td class='n'>%d</td></tr>",
			esc(f.Rel), esc(f.Codec), f.BitDepth, f.BitsPerPixel, f.Traits.SI, f.Traits.TI, f.Traits.Noise, start, f.CRF)
	}
	b.WriteString("</table></div>\n")
}

func renderMachines(b *strings.Builder, d DashboardData) {
	esc := html.EscapeString
	b.WriteString("<h2>Machines and versions</h2>\n")
	b.WriteString("<p>Timings only compare on the same computer and the same ffmpeg and SVT-AV1. Encode speed is minutes of video per minute of full encoding; search time is per minute of video searched.</p>\n")
	if len(d.Machines) == 0 {
		b.WriteString("<p class='empty'>No data yet: runs record this from this version on.</p>\n")
		return
	}
	b.WriteString("<div class='viz'><table><tr><th>Computer</th><th>CPU</th><th>ffmpeg</th><th>SVT-AV1</th><th>filecompare</th><th class='n'>Runs</th><th class='n'>Files encoded</th><th class='n'>Encode speed</th><th class='n'>Search per video minute</th></tr>")
	for _, m := range d.Machines {
		mt := m.Machine
		speed, search := "–", "–"
		if m.EncodeSec > 0 {
			speed = fmt.Sprintf("%.2f×", m.VideoSec/m.EncodeSec)
		}
		if m.SearchedVideoSec > 0 {
			search = secs(m.SearchSec / (m.SearchedVideoSec / 60))
		}
		fmt.Fprintf(b, "<tr><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td class='n'>%d</td><td class='n'>%d</td><td class='n'>%s</td><td class='n'>%s</td></tr>",
			esc(strings.TrimSpace(mt.Host+" ("+mt.OS+"/"+mt.Arch+")")), esc(fmt.Sprintf("%s, %d threads", mt.CPU, mt.CPUs)), esc(mt.FFmpeg), esc(mt.SVTAV1),
			esc(strings.Join(m.Versions, ", ")), m.Runs, m.Encoded, speed, search)
	}
	b.WriteString("</table></div>\n")
}

// skippedCell is a run's skipped files: "3", or "3 + 120 before" with
// the ones skipped before it started.
func skippedCell(r RunTime) string {
	if r.SkippedBefore > 0 {
		return fmt.Sprintf("%d + %d before", r.Skipped, r.SkippedBefore)
	}
	return fmt.Sprint(r.Skipped)
}

// renderSkipped shows what the latest encode skipped, by reason.
func renderSkipped(b *strings.Builder, d DashboardData) {
	b.WriteString("<h2>What was skipped</h2>\n")
	var last *RunTime
	for i := range d.RunTimes {
		if r := &d.RunTimes[i]; r.Kind == "encode" && r.SkipReasons != nil {
			last = r
		}
	}
	if last == nil {
		b.WriteString("<p class='empty'>No data yet: encodes record this from this version on.</p>\n")
		return
	}
	total := 0
	for _, n := range last.SkipReasons {
		total += n
	}
	fmt.Fprintf(b, "<p class='answer'>The latest encode (%s) skipped <b>%d</b> files: %s. Of those, %d were skipped before it started and %d while it ran.</p>\n",
		last.When.Format("Jan 2 15:04"), total, html.EscapeString(SkipText(last.SkipReasons)), last.SkippedBefore, last.Skipped)
	keys := make([]string, 0, len(last.SkipReasons))
	for k := range last.SkipReasons {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(a, c int) bool {
		if last.SkipReasons[keys[a]] != last.SkipReasons[keys[c]] {
			return last.SkipReasons[keys[a]] > last.SkipReasons[keys[c]]
		}
		return keys[a] < keys[c]
	})
	var bars []hbar
	for _, k := range keys {
		n := last.SkipReasons[k]
		bars = append(bars, hbar{Label: k, Value: float64(n), Text: fmt.Sprintf("%d files (%s of the skipped)", n, share(float64(n), float64(total)))})
	}
	b.WriteString("<div class='viz'><h3>Skipped files by reason</h3><div class='sub'>The latest encode, counting files skipped before it started.</div>")
	b.WriteString(hbars(bars, colOther, func(v float64) string { return fmt.Sprintf("%.0f", v) }))
	b.WriteString("</div>\n")
}

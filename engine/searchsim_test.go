package engine

import (
	"context"
	"math"
	"sort"
	"testing"
)

// simSearch runs the CRF search against a synthetic VMAF curve.
func simSearch(t *testing.T, o EncodeOptions, start int, mean, low func(c float64) float64) (crf int, tries []int) {
	t.Helper()
	s := &searcher{o: o, tried: map[int]sampleResult{}, emit: func(EncodeEvent) {},
		measure: func(_ EncodeOptions, c int) sampleResult {
			tries = append(tries, c)
			return sampleResult{vmaf: mean(float64(c)), low: low(float64(c))}
		}}
	crf, _, err := s.search(context.Background(), o.MinCRF, o.MaxCRF, start)
	if err != nil {
		t.Fatal(err)
	}
	return crf, tries
}

// piecewise interpolates VMAF scores measured at some CRFs, extending the
// end segments.
func piecewise(pts map[int]float64) func(c float64) float64 {
	var xs []int
	for x := range pts {
		xs = append(xs, x)
	}
	sort.Ints(xs)
	return func(c float64) float64 {
		i := 1
		for i < len(xs)-1 && c > float64(xs[i]) {
			i++
		}
		x0, x1 := float64(xs[i-1]), float64(xs[i])
		return pts[xs[i-1]] + (c-x0)*(pts[xs[i]]-pts[xs[i-1]])/(x1-x0)
	}
}

// The search finds the highest passing CRF on curves of many shapes, in
// few tries: about 4 on average over shapes chosen to be awkward, never
// more than 5 (bisection of 10–55 takes 5 or 6 every time; v0.3.0 took
// 4.84 on average, up to 7).
func TestSearchOnCurvedScores(t *testing.T) {
	// The curves below are built around VMAF 95. This tests the search
	// for the highest passing CRF, so it doesn't stop at close enough.
	o := searchDefaults()
	o.TargetVMAF, o.CloseEnoughVMAF = 95, 0
	curves := searchCurves()
	total, worst := 0, 0
	for _, cv := range curves {
		want := -1
		for c := o.MinCRF; c <= o.MaxCRF; c++ {
			if cv.mean(float64(c)) >= o.TargetVMAF && cv.low(float64(c)) >= o.TargetVMAF-o.LowVMAFMargin {
				want = c
			}
		}
		crf, tries := simSearch(t, o, o.CRF, cv.mean, cv.low)
		if crf != want {
			t.Errorf("%s: CRF %d, want %d (tries %v)", cv.name, crf, want, tries)
		}
		if cv.name == "real" { // v0.3.0 took 6: 30 24 21 15 19 20
			if len(tries) > 4 {
				t.Errorf("real scores: %d tries %v", len(tries), tries)
			}
			// From the 1080p start (37), this old file, which settles at
			// 19, is far away and still takes no more tries.
			start := SearchStartCRF(&MediaInfo{Width: 1920, Height: 1080})
			if crf, tries := simSearch(t, o, start, cv.mean, cv.low); crf != want || len(tries) > 4 {
				t.Errorf("real scores from %d: CRF %d, tries %v", start, crf, tries)
			}
			// The same curve moved to settle near 38, where 1080p files
			// settled in the telemetry up to 0.4.27, takes at most 3 from
			// the 1080p start, where it took more from the old start of 22.
			const shift = 19
			mean := func(c float64) float64 { return cv.mean(c - shift) }
			low := func(c float64) float64 { return cv.low(c - shift) }
			fromNew, newTries := simSearch(t, o, start, mean, low)
			fromOld, oldTries := simSearch(t, o, 22, mean, low)
			if fromNew != want+shift || fromOld != want+shift || len(newTries) > 3 || len(newTries) >= len(oldTries) {
				t.Errorf("shifted real scores: from %d CRF %d %v, from 22 CRF %d %v, want CRF %d", start, fromNew, newTries, fromOld, oldTries, want+shift)
			} else {
				t.Logf("shifted real scores: from %d %v, from 22 %v", start, newTries, oldTries)
			}
		}
		total += len(tries)
		worst = max(worst, len(tries))
	}
	avg := float64(total) / float64(len(curves))
	t.Logf("%d curves: average %.2f tries, worst %d", len(curves), avg, worst)
	if avg > 4.1 || worst > 5 {
		t.Errorf("average %.2f, worst %d", avg, worst)
	}
}

// searchDefaults are the defaults the synthetic-curve tests were laid out
// for: target 93, guesses aimed at the target itself, no close enough on
// the worst 5%, every pick measured (landing has its own tests).
func searchDefaults() EncodeOptions {
	o := DefaultEncodeOptions()
	o.TargetVMAF, o.SearchAim, o.CloseEnoughLow, o.LandWithin = 93, 0, 0, 0
	return o
}

type simCurve struct {
	name      string
	mean, low func(c float64) float64
}

// searchCurves are VMAF curves of many shapes, built around VMAF 95.
func searchCurves() []simCurve {
	var curves []simCurve
	// Scores from a real search of a 1080p video (fast, Windows): VMAF
	// falls more slowly at low CRFs than a straight line predicts.
	real := piecewise(map[int]float64{15: 95.91, 19: 95.15, 20: 94.83, 21: 94.65, 24: 94.07, 30: 92.12})
	curves = append(curves, simCurve{"real", real, func(c float64) float64 { return real(c) - 2 }})
	// 95 at CRF `at`, falling slope points per CRF there, bent by the
	// power p: below 1 it flattens at high CRFs, above 1 it steepens.
	for _, p := range []float64{0.5, 0.75, 1, 1.5, 2} {
		for _, slope := range []float64{0.2, 0.35, 0.5, 0.8} {
			for _, at := range []float64{12, 17, 23, 29, 34, 41, 50} {
				for _, gap := range []float64{2, 5.5} { // worst 5% close, or binding
					p, slope, at, gap := p, slope, at, gap
					amp := slope / (p * math.Pow(at, p-1))
					f := func(c float64) float64 { return 95 - amp*(math.Pow(c, p)-math.Pow(at, p)) }
					curves = append(curves, simCurve{"synthetic", f, func(c float64) float64 { return f(c) - gap - 0.03*(c-at) }})
				}
			}
		}
	}
	return curves
}

// Aiming the guesses above the target lands more close-enough picks in
// the upper part of the tolerance, for no more tries; every pick still
// passes. (Many of these curves reach the target exactly at a whole CRF,
// which no aim avoids.)
func TestSearchAimLandsHigh(t *testing.T) {
	o := searchDefaults()
	o.TargetVMAF = 95
	run := func(aim float64) (high int, avgTries float64) {
		o.SearchAim = aim
		tries := 0
		curves := searchCurves()
		for _, cv := range curves {
			crf, tr := simSearch(t, o, o.CRF, cv.mean, cv.low)
			tries += len(tr)
			if crf < 0 {
				continue
			}
			slack := math.Min(cv.mean(float64(crf)), cv.low(float64(crf))+o.LowVMAFMargin) - o.TargetVMAF
			if slack < 0 {
				t.Errorf("aim %g: CRF %d fails (%.2f)", aim, crf, slack)
			}
			if slack >= 0.2 {
				high++
			}
		}
		return high, float64(tries) / float64(len(curves))
	}
	h0, t0 := run(0)
	h3, t3 := run(0.3)
	t.Logf("picks at least 0.2 above the target: aim 0: %d (%.2f tries); aim 0.3: %d (%.2f tries)", h0, t0, h3, t3)
	if float64(h3) < 1.2*float64(h0) || t3 > t0+0.05 {
		t.Errorf("aim 0.3: %d high picks (aim 0: %d), %.2f tries (aim 0: %.2f)", h3, h0, t3, t0)
	}
}

// A real search (Philip's log, 0.4.11) where the mean was never in doubt
// but the worst 5% bound: it went on to CRF 47, 0.07 above the floor,
// and fell short in the check. With close enough on the worst 5% it stops
// at 46, its worst 5% at 89.39 (within 1.5 of 88.5), a try sooner.
func TestCloseEnoughOnWorstFramesRealSearch(t *testing.T) {
	mean := piecewise(map[int]float64{38: 97.67, 44: 95.92, 46: 95.10, 47: 94.75, 49: 93.67})
	low := piecewise(map[int]float64{38: 92.92, 44: 90.62, 46: 89.39, 47: 88.57, 49: 86.11})
	o := DefaultEncodeOptions()
	o.LandWithin = 0
	crf, tries := simSearch(t, o, 38, mean, low)
	if crf != 46 || len(tries) > 4 {
		t.Errorf("CRF %d after tries %v, want 46 in 4 at most", crf, tries)
	}
	o.CloseEnoughLow = 0
	if crf, tries := simSearch(t, o, 38, mean, low); crf != 47 {
		t.Errorf("without it: CRF %d after tries %v, want 47", crf, tries)
	}
}

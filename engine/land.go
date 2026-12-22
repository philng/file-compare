package engine

import (
	"fmt"
	"math"
)

// DefaultLandWithin is the default LandWithin. In 0.4.27's telemetry (255
// files, 612 tries) a line through the scores so far was off by ±0.13 VMAF
// one CRF away and ±0.21 two away, against the ±0.67 by which the samples
// miss the whole file anyway; three away it was ±0.29.
const DefaultLandWithin = 2

// minLandSlope is the least the slack must fall per CRF for the search to
// pick a CRF it hasn't measured: flatter, and the scores don't say where
// the target is crossed.
const minLandSlope = 0.15

// sizeSlope is how much smaller (in log bytes) a CRF higher is, until the
// search has two sizes to measure it from: the median in 0.4.27's
// telemetry.
const sizeSlope = 0.06

// predict is what the samples would score at crf, not measured: along the
// line through the tries at CRF a and b, starting from a, the size on a
// log scale. With b below 0 it follows the usual slopes from a.
func (s *searcher) predict(crf, a, b int) sampleResult {
	r := s.tried[a]
	r.perSample, r.encodes, r.scratch = nil, nil, nil
	r.predicted = true
	d := float64(crf - a)
	enc := float64(r.sizes.Enc)
	if b < 0 {
		r.vmaf -= fallbackSlope * d
		r.low -= fallbackSlope * d
		enc *= math.Exp(-sizeSlope * d)
	} else {
		o := s.tried[b]
		f := d / float64(b-a)
		r.vmaf += (o.vmaf - r.vmaf) * f
		r.low += (o.low - r.low) * f
		r.spread = max(0, r.spread+(o.spread-r.spread)*f)
		r.startLag = max(0, r.startLag+(o.startLag-r.startLag)*f)
		if r.sizes.Enc > 0 && o.sizes.Enc > 0 {
			enc *= math.Pow(float64(o.sizes.Enc)/float64(r.sizes.Enc), f)
		}
	}
	r.sizes.Enc = int64(math.Round(enc))
	r.percent = r.sizes.percent()
	return r
}

// land picks the CRF without encoding the samples there, when the scores
// so far place it within LandWithin of a CRF already measured: the
// highest one in lo..hi predicted to beat the target by half of
// SearchAim, or the best measured pass when the next CRF up is predicted
// not to. how says what the prediction is from. ok is false when the
// search must go on: the answer is further away, or the scores are too
// flat to place it.
func (s *searcher) land(lo, hi int) (crf int, r sampleResult, how string, ok bool) {
	if s.o.LandWithin <= 0 || s.o.RescorePick || s.keep || len(s.tried) == 0 {
		return 0, r, "", false
	}
	// The highest pass and the lowest fail, and the next try beyond each.
	pass, pass2, fail, fail2 := -1, -1, -1, -1
	for c := s.o.MinCRF; c <= s.o.MaxCRF; c++ {
		t, tried := s.tried[c]
		switch {
		case !tried:
		case s.passes(t):
			pass2, pass = pass, c
		case fail < 0:
			fail = c
		case fail2 < 0:
			fail2 = c
		}
	}
	if pass >= 0 && fail >= 0 && pass > fail {
		return 0, r, "", false // scores don't fall as the CRF rises
	}
	a, b := pass, fail
	switch {
	case pass < 0:
		a, b = fail, fail2
	case fail < 0:
		b = pass2
	}
	if b >= 0 {
		if (s.slack(s.tried[a])-s.slack(s.tried[b]))/float64(b-a) < minLandSlope {
			return 0, r, "", false
		}
		how = fmt.Sprintf("the scores at CRF %d and %d", min(a, b), max(a, b))
	} else {
		how = fmt.Sprintf("the score at CRF %d", a)
	}
	aim := s.o.SearchAim / 2
	near := func(c int) bool { // lo..hi lies above pass and below fail
		return pass >= 0 && c-pass <= s.o.LandWithin || fail >= 0 && fail-c <= s.o.LandWithin
	}
	for c := hi; c >= lo; c-- {
		r = s.predict(c, a, b)
		if s.slack(r) < aim {
			continue
		}
		return c, r, how, near(c)
	}
	if pass >= 0 && lo == pass+1 {
		return pass, s.tried[pass], how, true
	}
	return 0, r, "", false
}

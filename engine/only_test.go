package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOnlyMatches(t *testing.T) {
	for _, c := range []struct {
		pattern, rel string
		want         bool
	}{
		{"a.mkv", "a.mkv", true},
		{"A.MKV", "a.mkv", true},
		{"a.mkv", "Show/a.mkv", true}, // no slash: anywhere
		{"/a.mkv", "Show/a.mkv", false},
		{"/a.mkv", "a.mkv", true},
		{"./a.mkv", "a.mkv", true},
		{"a", "a.mkv", false},
		{"*.mp4", "Show/S01/e1.mp4", true},
		{"/*.mp4", "Show/e1.mp4", false},
		{"Show", "Show/S01/e1.mkv", true}, // a folder: all in it
		{"S01/", "Show/S01/e1.mkv", true},
		{"Show/S01", "Show/S01/e1.mkv", true},
		{"Show/S01", "Show/S010/e1.mkv", false},
		{"S01/e1.mkv", "Show/S01/e1.mkv", false}, // a slash: from the top
		{"Show/*/e1.mkv", "Show/S01/e1.mkv", true},
		{"[Group] x.mkv", "[Group] x.mkv", true}, // the exact name
		{"[Group x.mkv", "[Group x.mkv", true},   // a malformed pattern
		{"[Group x.mkv", "g.mkv", false},
		{OnlyFile("a.mkv"), "Show/a.mkv", false},
		{OnlyFile("[ab]*?.mkv"), "[ab]*?.mkv", true},
		{OnlyFile("[ab].mkv"), "a.mkv", false},
		{OnlyFile(`x\y.mkv`), `x\y.mkv`, true},
	} {
		if got := onlyMatches(c.pattern, c.rel); got != c.want {
			t.Errorf("onlyMatches(%q, %q) = %v", c.pattern, c.rel, got)
		}
	}
}

func planNames(p *EncodePlan) []string {
	var out []string
	for _, j := range p.Jobs {
		out = append(out, j.Name())
	}
	return out
}

func TestPlanOnly(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	for _, f := range []string{"a.mkv", "b.mp4", "dup.mkv", "dup.mp4", "Show/a.mkv", "Show/e1.mkv"} {
		makeFile(t, filepath.Join(o, filepath.FromSlash(f)), 1000)
	}
	makeFile(t, filepath.Join(n, "b.mkv"), 10)
	opts := DefaultEncodeOptions()

	opts.Only = []string{"/a.mkv", "b.mp4", "typo.mkv"}
	p, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := planNames(p); !slices.Equal(got, []string{"a.mkv", "b.mp4"}) || len(p.Queued()) != 1 {
		t.Errorf("jobs %v, queued %d", got, len(p.Queued()))
	}
	if len(p.Warnings) != 1 || p.Warnings[0].Rel != "typo.mkv" {
		t.Errorf("warnings %+v", p.Warnings)
	}

	// Picking one of two files of the same name still reports the clash.
	opts.Only = []string{"dup.mkv"}
	if p, err = BuildEncodePlan(o, n, "", opts); err != nil || len(p.Jobs) != 1 || p.Jobs[0].Status != EncodeSkipped {
		t.Errorf("dupes: %+v, %v", p, err)
	}

	opts.Only = []string{"typo.mkv"}
	if _, err = BuildEncodePlan(o, n, "", opts); err == nil || !strings.Contains(err.Error(), "typo.mkv") {
		t.Errorf("nothing picked: %v", err)
	}
	opts.Only = []string{""}
	if _, err = BuildEncodePlan(o, n, "", opts); err == nil {
		t.Error("an empty pick was accepted")
	}

	// Pick's options give the same files when the plan is built again.
	opts.Only = nil
	all, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	picked := all.Pick(func(rel string) bool { return rel == "a.mkv" || rel == "Show/e1.mkv" })
	if got := planNames(picked); len(got) != 2 || len(all.Jobs) != 5 || all.Options.Only != nil {
		t.Errorf("picked %v of %v", got, planNames(all))
	}
	again, err := BuildEncodePlan(o, n, "", picked.Options)
	if err != nil || !slices.Equal(planNames(again), planNames(picked)) {
		t.Errorf("built again: %v, %v", again, err)
	}
}

// A picked symlink says why it can't be encoded.
func TestPlanOnlySymlink(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "o")
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	if err := os.Symlink(filepath.Join(o, "a.mkv"), filepath.Join(o, "link.mkv")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	opts := DefaultEncodeOptions()
	opts.Only = []string{"link.mkv"}
	if _, err := BuildEncodePlan(o, filepath.Join(base, "n"), "", opts); err == nil || !strings.Contains(err.Error(), "Symlinked file skipped") {
		t.Errorf("err %v", err)
	}
}

func TestOnlyText(t *testing.T) {
	if s := (EncodeOptions{}).OnlyText(); s != "" {
		t.Errorf("no picks: %q", s)
	}
	o := EncodeOptions{Only: []string{OnlyFile("[a].mkv")}}
	if s := o.OnlyText(); s != "only 1 pick: [a].mkv" {
		t.Errorf("one: %q", s)
	}
	o.Only = []string{"a", "b", "c", "d", "e"}
	if s := o.OnlyText(); s != "only 5 picks: a, b, c and 2 more" {
		t.Errorf("five: %q", s)
	}
}

// The queue keeps a folder's picks, and takes the same folders again for
// files it doesn't already cover.
func TestQueueOnly(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	q := OpenQueue(filepath.Join(base, "queue"))
	add := func(only ...string) error {
		opts := DefaultEncodeOptions()
		opts.Only = only
		_, err := q.Add(QueueAdd{Original: o, New: n, Options: opts})
		return err
	}
	if err := add("a.mkv", "b.mkv"); err != nil {
		t.Fatal(err)
	}
	if err := add("a.mkv"); err == nil {
		t.Error("files already in the queue were added again")
	}
	if err := add("c.mkv"); err != nil {
		t.Errorf("other files: %v", err)
	}
	if err := add(); err != nil {
		t.Errorf("the whole folder: %v", err)
	}
	if err := add("d.mkv"); err == nil {
		t.Error("the whole folder is queued, but a file of it was added")
	}
	es, err := q.Entries()
	if err != nil || len(es) != 3 || !slices.Equal(es[0].Options.Only, []string{"a.mkv", "b.mkv"}) || es[2].Options.Only != nil {
		t.Errorf("entries %+v, %v", es, err)
	}
}

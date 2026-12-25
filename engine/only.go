package engine

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Picking files: EncodeOptions.Only limits an encode to some of
// Original's files. Each entry is a path relative to Original with forward
// slashes, or a pattern with * ? and [...] as in path.Match, compared
// without regard to case:
//
//   - without a slash it matches a file or folder of that name anywhere,
//   - with one it matches that path from the top of Original (a leading
//     slash says so for a file at the top: "/a.mkv"),
//   - naming a folder picks everything in it.
//
// An entry that is a file's exact name always matches it, so names with
// brackets need no escaping.

// OnlyFile is the Only entry for exactly the file rel (a FileEntry.Rel).
func OnlyFile(rel string) string {
	var b strings.Builder
	b.WriteByte('/')
	for _, r := range rel {
		if strings.ContainsRune(`*?[\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// onlyMatches says whether the Only entry pattern picks the file rel.
func onlyMatches(pattern, rel string) bool {
	p := strings.TrimSuffix(strings.ToLower(pattern), "/")
	p = strings.TrimPrefix(p, "./")
	anchored := strings.Contains(p, "/")
	p = strings.TrimPrefix(p, "/")
	match := func(s string) bool {
		// A malformed pattern can still be a file's exact name.
		ok, err := path.Match(p, s)
		return s == p || err == nil && ok
	}
	// The file, then each folder it is in.
	for s := strings.ToLower(rel); s != "."; s = path.Dir(s) {
		if match(s) || !anchored && match(path.Base(s)) {
			return true
		}
	}
	return false
}

// keepOnly drops scan's files that no entry of only picks (none when only
// is empty). An entry that picks nothing becomes a warning, with the
// reason if the scan skipped what it names; it is an error when no file is
// left. Files sharing a name but for the extension stay together, since
// they'd be encoded to the same file.
func keepOnly(scan *ScanResult, root string, only []string) error {
	if len(only) == 0 {
		return nil
	}
	used := make([]bool, len(only))
	picked := func(files ...*FileEntry) bool {
		any := false
		for i, p := range only {
			for _, f := range files {
				if onlyMatches(p, f.Rel) {
					used[i], any = true, true
				}
			}
		}
		return any
	}
	for k, f := range scan.Files {
		if !picked(f) {
			delete(scan.Files, k)
		}
	}
	for k, fs := range scan.Dupes {
		if !picked(fs...) {
			delete(scan.Dupes, k)
		}
	}
	var missing []string
	for i, p := range only {
		if used[i] {
			continue
		}
		why := "No video in Original matches this pick"
		for _, w := range scan.Warnings {
			if onlyMatches(p, w.Rel) {
				why = w.Message
				break
			}
		}
		missing = append(missing, p+": "+why)
		scan.Warnings = append(scan.Warnings, Warning{Folder: "Original", Path: root, Rel: p, Message: why})
	}
	if len(scan.Files)+len(scan.Dupes) == 0 {
		return fmt.Errorf("none of the picked files can be encoded from %s: %s", root, strings.Join(missing, "; "))
	}
	return nil
}

func validateOnly(only []string) error {
	for _, p := range only {
		if strings.Trim(p, "/. ") == "" {
			return errors.New("a file to pick must have a name")
		}
	}
	return nil
}

// Pick returns the plan with only the queued files whose Rel is picked,
// and Options.Only set to match, so that building the plan again with
// those options gives the same files.
func (p *EncodePlan) Pick(picked func(rel string) bool) *EncodePlan {
	out := *p
	out.Jobs, out.Options.Only = nil, nil
	for _, j := range p.Queued() {
		if picked(j.Source.Rel) {
			out.Jobs = append(out.Jobs, j)
			out.Options.Only = append(out.Options.Only, OnlyFile(j.Source.Rel))
		}
	}
	return &out
}

// OnlyText names the picked files for a list, e.g. "only 5 picks: a.mkv,
// b.mkv, c.mkv and 2 more", or "" when every file is encoded.
func (o EncodeOptions) OnlyText() string {
	const show = 3
	n := len(o.Only)
	if n == 0 {
		return ""
	}
	var names []string
	for _, p := range o.Only[:min(n, show)] {
		names = append(names, unescapeOnly(p))
	}
	picks := "picks"
	if n == 1 {
		picks = "pick"
	}
	t := fmt.Sprintf("only %d %s: %s", n, picks, strings.Join(names, ", "))
	if n > show {
		t += fmt.Sprintf(" and %d more", n-show)
	}
	return t
}

// unescapeOnly is an Only entry as people would write it.
func unescapeOnly(p string) string {
	var b strings.Builder
	esc := false
	for _, r := range strings.TrimPrefix(p, "/") {
		if r == '\\' && !esc {
			esc = true
			continue
		}
		b.WriteRune(r)
		esc = false
	}
	return b.String()
}

// coversOnly says whether an encode with the picks a does all that one
// with the picks b would.
func coversOnly(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == 0
	}
	for _, p := range b {
		if !slices.Contains(a, p) {
			return false
		}
	}
	return true
}

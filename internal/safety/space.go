package safety

import (
	"errors"
	"os"
	"path/filepath"
)

// ErrUnsupported is returned where free space or drive identity cannot be
// determined on this platform.
var ErrUnsupported = errors.New("not supported on this platform")

// existing returns path, or its nearest ancestor that exists, as an
// absolute path. A folder that a run will create sits on the drive of its
// nearest existing parent.
func existing(path string) (string, error) {
	p, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", errors.New("no existing parent folder for " + path)
		}
		p = parent
	}
}

// FreeSpace returns the space available to this user on the drive holding
// path (or the folder that would hold it).
func FreeSpace(path string) (int64, error) {
	p, err := existing(path)
	if err != nil {
		return 0, err
	}
	return freeBytes(p)
}

// SameDrive reports whether a and b are on the same drive, so that moving
// between them is a rename that needs no extra space.
func SameDrive(a, b string) (bool, error) {
	pa, err := existing(a)
	if err != nil {
		return false, err
	}
	pb, err := existing(b)
	if err != nil {
		return false, err
	}
	return sameDrive(pa, pb)
}

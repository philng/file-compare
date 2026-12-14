//go:build unix

package safety

import (
	"os"
	"syscall"
)

func sameDrive(a, b string) (bool, error) {
	ia, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	sa, ok1 := ia.Sys().(*syscall.Stat_t)
	sb, ok2 := ib.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return false, ErrUnsupported
	}
	return uint64(sa.Dev) == uint64(sb.Dev), nil //nolint:unconvert // Dev's type differs by OS
}

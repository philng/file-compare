//go:build !linux && !darwin && !freebsd && !windows

package safety

func freeBytes(string) (int64, error) { return 0, ErrUnsupported }

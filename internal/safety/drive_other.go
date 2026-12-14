//go:build !unix && !windows

package safety

func sameDrive(string, string) (bool, error) { return false, ErrUnsupported }

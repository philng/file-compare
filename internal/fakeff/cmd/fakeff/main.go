// Command fakeff is the fake ffmpeg/ffprobe used by tests; see package fakeff.
package main

import (
	"os"

	"github.com/philng/file-compare/internal/fakeff"
)

func main() {
	os.Exit(fakeff.Main(os.Args[1:], os.Stdout, os.Stderr))
}

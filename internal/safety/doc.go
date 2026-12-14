// Package safety holds the pieces that keep a run from losing or corrupting
// files: content hashes, a per-folder lock, a crash-safe journal, a
// free-space check and a per-run log. It knows nothing about comparing or
// encoding, so both the move and the encode paths can use it.
package safety

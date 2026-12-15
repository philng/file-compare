//go:build !windows

package main

// enableColor reports whether the terminal handles ANSI colours: always,
// outside Windows.
func enableColor() bool { return true }

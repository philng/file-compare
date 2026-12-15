//go:build !windows

package main

// enableConsoleColor reports whether the terminal handles ANSI colours:
// always, outside Windows.
func enableConsoleColor() bool { return true }

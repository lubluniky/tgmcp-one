//go:build windows

package tgcore

// syncDir does nothing on Windows, where a directory cannot be flushed: the
// call fails on a directory handle.
func syncDir(string) error { return nil }

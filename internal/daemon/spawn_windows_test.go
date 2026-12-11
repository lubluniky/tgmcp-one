//go:build windows

package daemon

import "os"

// killSelf ends the helper daemon without a word to whoever started it.
func killSelf() { os.Exit(1) }

//go:build !windows

package tgcore

import "os"

// syncDir writes a directory to disk, which makes a rename or a removal in it
// survive a power loss.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	return err
}

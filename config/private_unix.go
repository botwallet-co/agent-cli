//go:build !windows

package config

import "os"

// restrictToOwner has nothing to add to the mode the folder was created with.
func restrictToOwner(string) error { return nil }

func readableByOthers(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().Perm()&0077 != 0
}

func restrictHowTo(dir string) string {
	return "Run: chmod -R go-rwx '" + dir + "'"
}

// syncDir writes the folder's entries to disk, so a file just created or
// renamed in it survives a power loss. Best effort: some file systems refuse.
func syncDir(path string) {
	if d, err := os.Open(path); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

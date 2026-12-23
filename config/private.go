package config

import (
	"os"
	"path/filepath"
)

// =============================================================================
// Private Folders and Files
// =============================================================================
// Key 1 and the API keys are plain files, so only the owner's account may read
// them. Folders this package creates get 0700 on macOS and Linux, and on
// Windows an access list for the current user, SYSTEM and Administrators
// that nothing is inherited into. Files are created 0600; on Windows they
// inherit the folder's list. The access of folders that already exist is left
// as the user set it, and StorageWarning says when others can read them.

// makePrivateDir creates path and its parents if missing. Only a folder it
// creates itself is restricted.
func makePrivateDir(path string) error {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return nil
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	// The folder is usable even where its access can't be restricted (a FAT
	// or network drive); StorageWarning reports that.
	_ = restrictToOwner(path)
	return nil
}

// StorageWarning returns a warning when other accounts on this computer can
// read the wallet files, or "" when they can't or there are none.
func StorageWarning() string {
	dir, err := ResolveConfigDir()
	if err != nil {
		return ""
	}
	paths := []string{dir.ConfigFile()}
	if seeds, err := filepath.Glob(filepath.Join(dir.SeedsDir(), "*.seed")); err == nil {
		paths = append(paths, seeds...)
	}
	for _, path := range paths {
		if _, err := os.Stat(path); err == nil && readableByOthers(path) {
			return "Other accounts on this computer can read " + path + ", and with it use this wallet. " + restrictHowTo(string(dir))
		}
	}
	return ""
}

// =============================================================================
// Config Lock and Atomic Writes
// =============================================================================
// config.json is shared by every botwallet process on the machine and by the
// MCP server. Agents often run commands in parallel, so every
// load-modify-save of config.json runs under a lock file, and the file is
// replaced atomically so a crash or full disk never leaves it half-written.
//
// Lock protocol (the MCP server must follow the same one):
//   - The lock is <config dir>/config.lock, created with O_CREATE|O_EXCL
//     (Node: fs.openSync(path, 'wx')). Its content is one line: PID, RFC 3339
//     time and a random token. Only its holder needs the content.
//   - If it already exists, retry every 50 ms for up to 15 seconds. If it
//     can't be created for another reason (a read-only folder), fail at once.
//     On Windows that error is also normal for a moment while the lock is being
//     deleted, so there it counts after 2 seconds without a lock file.
//   - A lock file last modified more than 30 seconds ago is stale (its
//     process died). To remove it, first create config.lock.takeover the same
//     way, then look at the lock again: delete it only if it is still stale,
//     and delete config.lock.takeover. If that file exists, another process is
//     doing this: go on waiting (one older than 30 seconds is deleted).
//   - The holder deletes the lock when done, if it still holds its own token.
//     Never hold it across network calls.
//
// Atomic write: write config.json.<random>.tmp in the same folder (0600),
// fsync, close, then rename it over config.json.
//
// New-file write (seed and .bwlt files): create with O_EXCL (0600), so an
// existing file is never replaced, fsync, close.
// =============================================================================

package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const (
	lockFileName   = "config.lock"
	takeoverSuffix = ".takeover"
	lockWait       = 15 * time.Second
	lockStaleAfter = 30 * time.Second
	lockRetryEvery = 50 * time.Millisecond
	lockDeniedWait = 2 * time.Second // Windows only, see acquireLock
)

// ErrConfigBusy means another botwallet process held the config lock for
// longer than lockWait.
var ErrConfigBusy = errors.New("another botwallet command is updating config.json; try again in a moment")

// withConfigLock runs fn with the config folder while holding the config
// lock. fn must use the unlocked primitives (loadConfigFrom, saveConfig,
// seed writers) and must not call another function that takes the lock.
func withConfigLock(fn func(dir Dir) error) error {
	dir, err := ResolveConfigDir()
	if err != nil {
		return err
	}
	if err := makePrivateDir(string(dir)); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	release, err := acquireLock(dir.lockFile())
	if err != nil {
		return err
	}
	defer release()

	return fn(dir)
}

// acquireLock creates the lock file, waiting for other holders, and returns
// a function that removes it.
func acquireLock(path string) (func(), error) {
	content := fmt.Sprintf("%d %s %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339), lockToken())
	deadline := time.Now().Add(lockWait)
	var deniedSince time.Time // when creating it began to fail with no lock there
	for {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err == nil {
			_, _ = f.WriteString(content)
			_ = f.Close()
			held := time.Now()
			return func() { releaseLock(path, content, time.Since(held)) }, nil
		}

		if errors.Is(err, fs.ErrExist) {
			deniedSince = time.Time{}
			if isStale(path) && removeStaleLock(path) {
				continue
			}
			if time.Now().After(deadline) {
				return nil, ErrConfigBusy
			}
		} else {
			// The folder can't be written, and waiting won't change that. On
			// Windows it can also be a lock that another process is deleting:
			// creating it fails with "access denied" for a moment.
			if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
				deniedSince = time.Time{}
			} else if deniedSince.IsZero() {
				deniedSince = time.Now()
			}
			denied := !deniedSince.IsZero() && time.Since(deniedSince) > lockDeniedWait
			if runtime.GOOS != "windows" || denied || time.Now().After(deadline) {
				return nil, fmt.Errorf("failed to lock config: %w", err)
			}
		}
		time.Sleep(lockRetryEvery)
	}
}

func lockToken() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// isStale reports whether the lock file at path is older than lockStaleAfter.
func isStale(path string) bool {
	info, err := os.Stat(path)
	return err == nil && time.Since(info.ModTime()) > lockStaleAfter
}

// removeStaleLock deletes the lock at path if it is still stale, and reports
// whether it did. Only the process that holds the takeover file deletes, and
// it looks at the lock again first, so the new lock of a process that got
// there earlier is never deleted.
func removeStaleLock(path string) bool {
	takeover := path + takeoverSuffix
	f, err := os.OpenFile(takeover, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if isStale(takeover) {
			_ = os.Remove(takeover)
		}
		return false
	}
	_ = f.Close()
	defer removeWithRetry(takeover)
	return isStale(path) && os.Remove(path) == nil
}

// releaseLock deletes the lock at path if it still is the one with content.
// Until it has been held for lockStaleAfter nobody else can have taken it
// over, so only then is it worth reading (slow under a virus scanner).
func releaseLock(path, content string, held time.Duration) {
	if held >= lockStaleAfter/2 {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 && string(data) != content {
			return // it belongs to another process now
		}
	}
	removeWithRetry(path)
}

// writeFileAtomic replaces path with data. Readers see either the old file or
// the new one, never a partial write.
func writeFileAtomic(path string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp") // created 0600
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmpPath)
		}
	}()

	if err = writeSyncClose(tmp, data); err != nil {
		return err
	}
	if err = renameWithRetry(tmpPath, path); err != nil {
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

// writeNewFile creates path with 0600 permissions and writes data to disk
// (fsync). It fails if path already exists (the error wraps fs.ErrExist).
// If anything fails after the file was created, the file is removed again:
// this call created it, so it holds nothing else.
func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err := writeSyncClose(f, data); err != nil {
		_ = os.Remove(path)
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

// writeSyncClose writes data to f, flushes it to disk and closes f. f is
// closed even if writing fails; the first error is returned.
func writeSyncClose(f *os.File, data []byte) error {
	_, err := f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// renameWithRetry renames oldPath over newPath. On Windows the rename fails
// while another process (or an antivirus scanner) has newPath open, so it
// is retried for about a second.
func renameWithRetry(oldPath, newPath string) error {
	var err error
	delay := 10 * time.Millisecond
	for attempt := 0; attempt < 8; attempt++ {
		if err = os.Rename(oldPath, newPath); err == nil {
			return nil
		}
		time.Sleep(delay)
		delay *= 2
		if delay > 200*time.Millisecond {
			delay = 200 * time.Millisecond
		}
	}
	return err
}

// removeWithRetry deletes path, retrying briefly for the same Windows reason.
// If it still fails, the lock goes stale after lockStaleAfter.
func removeWithRetry(path string) {
	for attempt := 0; attempt < 10; attempt++ {
		if err := os.Remove(path); err == nil || errors.Is(err, fs.ErrNotExist) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// useTempHome points the config folder at a fresh temp home for one test.
// os.UserHomeDir reads USERPROFILE on Windows and HOME elsewhere, so both
// are set; BOTWALLET_HOME is cleared so the default ~/.botwallet is used.
func useTempHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(ConfigDirEnv, "")
	t.Setenv(WalletEnv, "")
	return filepath.Join(home, ".botwallet")
}

func TestResolveConfigDir(t *testing.T) {
	t.Run("default is ~/.botwallet", func(t *testing.T) {
		want := useTempHome(t)
		got, err := ResolveConfigDir()
		if err != nil || string(got) != want {
			t.Fatalf("ResolveConfigDir() = %q, %v; want %q", got, err, want)
		}
	})

	t.Run("BOTWALLET_HOME wins", func(t *testing.T) {
		useTempHome(t)
		override := t.TempDir()
		t.Setenv(ConfigDirEnv, override)
		got, err := ResolveConfigDir()
		if err != nil || string(got) != filepath.Clean(override) {
			t.Fatalf("ResolveConfigDir() = %q, %v; want %q", got, err, override)
		}
	})

	t.Run("relative BOTWALLET_HOME is refused", func(t *testing.T) {
		useTempHome(t)
		t.Setenv(ConfigDirEnv, "relative/keys")
		if got, err := ResolveConfigDir(); err == nil {
			t.Fatalf("ResolveConfigDir() = %q, want an error", got)
		}
	})

	t.Run("no HOME falls back to the user database", func(t *testing.T) {
		dbHome := t.TempDir()
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		t.Setenv(ConfigDirEnv, "")
		orig := userDBHome
		userDBHome = func() string { return dbHome }
		t.Cleanup(func() { userDBHome = orig })

		got, err := ResolveConfigDir()
		if err != nil || string(got) != filepath.Join(dbHome, ".botwallet") {
			t.Fatalf("ResolveConfigDir() = %q, %v; want %q", got, err, filepath.Join(dbHome, ".botwallet"))
		}
	})

	t.Run("no home anywhere is an error, never a relative path", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		t.Setenv(ConfigDirEnv, "")
		orig := userDBHome
		userDBHome = func() string { return "" }
		t.Cleanup(func() { userDBHome = orig })

		if _, err := ResolveConfigDir(); !errors.Is(err, ErrNoHomeDir) {
			t.Fatalf("ResolveConfigDir() error = %v, want ErrNoHomeDir", err)
		}
		if dir := ConfigDir(); dir != "" {
			t.Fatalf("ConfigDir() = %q, want empty", dir)
		}

		// Nothing may be read from or written to the current directory.
		cwd := t.TempDir()
		prev, _ := os.Getwd()
		if err := os.Chdir(cwd); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(prev) })

		if _, err := LoadConfig(); !errors.Is(err, ErrNoHomeDir) {
			t.Errorf("LoadConfig() error = %v, want ErrNoHomeDir", err)
		}
		if _, err := AddWalletWithInfo("my-bot", "u", "My Bot", "k", "a", testMnemonic); !errors.Is(err, ErrNoHomeDir) {
			t.Errorf("AddWalletWithInfo() error = %v, want ErrNoHomeDir", err)
		}
		if _, _, err := SaveNewSeed("my-bot", testMnemonic, "a"); !errors.Is(err, ErrNoHomeDir) {
			t.Errorf("SaveNewSeed() error = %v, want ErrNoHomeDir", err)
		}
		if err := PrepareNewWallet(); !errors.Is(err, ErrNoHomeDir) {
			t.Errorf("PrepareNewWallet() error = %v, want ErrNoHomeDir", err)
		}
		if _, err := SavePendingWallet(PendingWallet{LocalName: "my-bot"}); !errors.Is(err, ErrNoHomeDir) {
			t.Errorf("SavePendingWallet() error = %v, want ErrNoHomeDir", err)
		}
		if err := WriteBackupNonce("abcd", "my-bot"); !errors.Is(err, ErrNoHomeDir) {
			t.Errorf("WriteBackupNonce() error = %v, want ErrNoHomeDir", err)
		}
		entries, _ := os.ReadDir(cwd)
		if len(entries) != 0 {
			t.Errorf("files were written to the current directory: %v", entries)
		}
	})
}

// configDir returns the resolved config folder of the current test.
func configDir(t *testing.T) Dir {
	t.Helper()
	dir, err := ResolveConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// freeName is the local name a new wallet called name would get now.
func freeName(t *testing.T, name string) string {
	t.Helper()
	cfg, dir, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return freeLocalName(dir, cfg, name)
}

// testMnemonic is a fixed BIP39 phrase; these tests never touch a network.
const testMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

func TestConcurrentAddWalletKeepsEveryEntry(t *testing.T) {
	useTempHome(t)

	const n = 8
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			name := fmt.Sprintf("bot-%d", i)
			_, err := AddWalletWithInfo(name, name, name, "bw_bot_key_"+name, "addr-"+name, testMnemonic)
			errs <- err
		}(i)
	}
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("AddWalletWithInfo: %v", err)
		}
	}

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Wallets) != n {
		t.Fatalf("config has %d wallets, want %d", len(cfg.Wallets), n)
	}
}

// TestHelperAddWallet is not a real test: TestParallelProcessesKeepEveryEntry
// runs the test binary again with BW_TEST_HELPER_NAME set, so each child
// process adds one wallet the way a separate `botwallet` run would.
func TestHelperAddWallet(t *testing.T) {
	name := os.Getenv("BW_TEST_HELPER_NAME")
	if name == "" {
		t.Skip("helper process only")
	}
	if _, err := AddWalletWithInfo(name, name, name, "bw_bot_key_"+name, "addr-"+name, testMnemonic); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func TestParallelProcessesKeepEveryEntry(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes")
	}
	dir := t.TempDir()

	const n = 6
	cmds := make([]*exec.Cmd, n)
	for i := range cmds {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperAddWallet$", "-test.count=1")
		cmd.Env = append(os.Environ(),
			ConfigDirEnv+"="+dir,
			fmt.Sprintf("BW_TEST_HELPER_NAME=proc-%d", i),
		)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds[i] = cmd
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper process failed: %v", err)
		}
	}

	t.Setenv(ConfigDirEnv, dir)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Wallets) != n {
		t.Fatalf("config has %d wallets, want %d", len(cfg.Wallets), n)
	}
	if _, err := os.Stat(filepath.Join(dir, lockFileName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lock file left behind: %v", err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, "config.json.*.tmp"))
	if len(leftovers) != 0 {
		t.Errorf("temp files left behind: %v", leftovers)
	}
}

func TestStaleLockIsTakenOver(t *testing.T) {
	dir := useTempHome(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, lockFileName)
	if err := os.WriteFile(lock, []byte("12345 crashed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * lockStaleAfter)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}

	if _, err := AddWalletWithInfo("my-bot", "u", "My Bot", "k", "a", testMnemonic); err != nil {
		t.Fatalf("AddWalletWithInfo with a stale lock: %v", err)
	}
	if _, err := os.Stat(lock); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lock file left behind: %v", err)
	}
}

// A lock that can't be created at all is reported soon, not after the wait
// for another holder.
func TestLockInAnUnwritableFolderFailsSoon(t *testing.T) {
	start := time.Now()
	release, err := acquireLock(filepath.Join(t.TempDir(), "missing", lockFileName))
	if err == nil {
		release()
		t.Fatal("a lock was made in a folder that does not exist")
	}
	if errors.Is(err, ErrConfigBusy) {
		t.Errorf("error = %v, want the real cause", err)
	}
	if took := time.Since(start); took > lockWait/2 {
		t.Errorf("it took %v", took)
	}
}

// Several waiting processes see the same stale lock. Only one may delete it,
// and never the new lock of the one that went first, so they all still take
// turns.
func TestStaleLockTakeoverKeepsTurns(t *testing.T) {
	lock := filepath.Join(t.TempDir(), lockFileName)
	old := time.Now().Add(-2 * lockStaleAfter)
	for round := 0; round < 4; round++ {
		if err := os.WriteFile(lock, []byte("12345 crashed\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(lock, old, old); err != nil {
			t.Fatal(err)
		}
		var inside, overlaps atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				release, err := acquireLock(lock)
				if err != nil {
					t.Error(err)
					return
				}
				if inside.Add(1) != 1 {
					overlaps.Add(1)
				}
				time.Sleep(time.Millisecond)
				inside.Add(-1)
				release()
			}()
		}
		wg.Wait()
		if n := overlaps.Load(); n != 0 {
			t.Fatalf("round %d: %d processes held the lock together", round, n)
		}
	}
	if _, err := os.Stat(lock + takeoverSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("takeover file left behind: %v", err)
	}
}

// A holder that took so long that its lock was taken over leaves the new
// holder's lock alone.
func TestReleaseKeepsAnotherHoldersLock(t *testing.T) {
	lock := filepath.Join(t.TempDir(), lockFileName)
	if err := os.WriteFile(lock, []byte("another holder\n"), 0600); err != nil {
		t.Fatal(err)
	}
	releaseLock(lock, "me\n", lockStaleAfter+time.Second)
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the other holder's lock is gone: %v", err)
	}
}

// Folders the CLI creates, and the files in them, are closed to other
// accounts; files opened to them get a warning.
func TestWalletFilesArePrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "home")
	t.Setenv(ConfigDirEnv, dir)
	if w := StorageWarning(); w != "" {
		t.Errorf("warning without files: %q", w)
	}
	saved, err := AddWalletWithInfo("my-bot", "u", "My Bot", "k", "a", testMnemonic)
	if err != nil {
		t.Fatal(err)
	}
	if w := StorageWarning(); w != "" {
		t.Errorf("warning for new files: %q", w)
	}
	seed := filepath.Join(dir, "seeds", saved.LocalName+".seed")
	if runtime.GOOS == "windows" {
		// S-1-1-0 is Everyone
		if out, err := exec.Command("icacls", seed, "/grant", "*S-1-1-0:R").CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	} else if err := os.Chmod(seed, 0644); err != nil {
		t.Fatal(err)
	}
	if w := StorageWarning(); !strings.Contains(w, seed) {
		t.Errorf("warning = %q, want it to name %s", w, seed)
	}
}

func TestSaveConfigReplacesFileWholly(t *testing.T) {
	dir := useTempHome(t)
	if err := saveConfig(Dir(dir), &Config{Wallets: map[string]WalletEntry{"a": {Username: "a"}}}); err != nil {
		t.Fatal(err)
	}
	if err := saveConfig(Dir(dir), &Config{Wallets: map[string]WalletEntry{"b": {Username: "b"}}}); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Wallets["b"]; !ok || len(cfg.Wallets) != 1 {
		t.Fatalf("unexpected wallets after save: %v", cfg.Wallets)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// phrase returns a distinct 12-word phrase per wallet. Seed files are only
// checked for word count, so these do not need to be valid BIP39.
func phrase(word string) string {
	return strings.TrimSpace(strings.Repeat(word+" ", 12))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A wallet that is here already keeps its one entry and seed file. An entry
// that can't sign for it does not count.
func TestSameWalletIsNotAddedTwice(t *testing.T) {
	dir := useTempHome(t)
	add := func(apiKey, address, words string) SavedWallet {
		t.Helper()
		saved, err := AddWalletWithInfo("bot", "bot-user", "bot", apiKey, address, words)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	first := add("key-1", "addr-1", phrase("one"))
	if first.Existing != nil {
		t.Errorf("a new wallet is reported as existing: %+v", first)
	}
	again := add("key-2", "addr-1", phrase("one"))
	if again.Existing == nil || again.Existing.APIKey != "key-1" || again.LocalName != "bot" || again.SeedPath != first.SeedPath ||
		again.Default != "bot" || again.TotalWallets != 1 {
		t.Errorf("the same wallet again = %+v, want the entry that is there", again)
	}
	if files, _ := os.ReadDir(filepath.Join(dir, "seeds")); len(files) != 1 {
		t.Errorf("%d seed files, want 1", len(files))
	}

	for name, other := range map[string]SavedWallet{
		"other words":   add("key-1", "addr-1", phrase("two")),
		"other address": add("key-1", "addr-2", phrase("one")),
		"no address":    add("key-1", "", phrase("one")),
	} {
		if other.Existing != nil {
			t.Errorf("%s: taken for a wallet that is here", name)
		}
	}

	if err := os.Remove(first.SeedPath); err != nil {
		t.Fatal(err)
	}
	restored := add("key-1", "addr-1", phrase("one"))
	if words, err := LoadWalletSeed(restored.LocalName); restored.Existing != nil || err != nil || words != phrase("one") {
		t.Errorf("import of a wallet whose seed file is missing = %+v, %q, %v", restored, words, err)
	}
}

func TestSecondWalletNeverOverwritesFirstSeed(t *testing.T) {
	dir := useTempHome(t)

	first, err := AddWalletWithInfo("My Bot", "first-user", "My Bot", "key-1", "addr-1", phrase("one"))
	if err != nil {
		t.Fatal(err)
	}
	if first.LocalName != "my-bot" {
		t.Fatalf("first wallet local name = %q, want my-bot", first.LocalName)
	}
	firstSeed := readFile(t, first.SeedPath)

	// config.json lost (reset, deleted, or written by a racing process):
	// the seed file is the only trace of the first wallet.
	if err := os.Remove(filepath.Join(dir, "config.json")); err != nil {
		t.Fatal(err)
	}

	if got := freeName(t, "My Bot"); got != "my-bot-2" {
		t.Errorf("free local name with an orphaned seed file = %q, want my-bot-2", got)
	}

	second, err := AddWalletWithInfo("My Bot", "second-user", "My Bot", "key-2", "addr-2", phrase("two"))
	if err != nil {
		t.Fatal(err)
	}
	if second.LocalName != "my-bot-2" {
		t.Errorf("second wallet local name = %q, want my-bot-2", second.LocalName)
	}
	if got := readFile(t, first.SeedPath); got != firstSeed {
		t.Fatalf("first wallet's seed file changed:\n%s", got)
	}
	if words, err := LoadSeedFromPath(second.SeedPath); err != nil || words != phrase("two") {
		t.Errorf("second seed = %q, %v", words, err)
	}

	// Writing straight onto an existing seed file is refused.
	if _, err := saveSeed(Dir(dir), "my-bot", phrase("three"), ""); !errors.Is(err, fs.ErrExist) {
		t.Errorf("saveSeed onto an existing file: error = %v, want fs.ErrExist", err)
	}
	if got := readFile(t, first.SeedPath); got != firstSeed {
		t.Fatalf("saveSeed changed an existing seed file")
	}
}

func TestSameNameInParallelGetsDistinctSeeds(t *testing.T) {
	useTempHome(t)

	const n = 6
	type result struct {
		saved SavedWallet
		err   error
	}
	results := make(chan result, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			saved, err := AddWalletWithInfo("My Bot", "u", "My Bot", fmt.Sprintf("key-%d", i), "addr", phrase(fmt.Sprintf("w%d", i)))
			results <- result{saved, err}
		}(i)
	}

	names := map[string]bool{}
	phrases := map[string]bool{}
	for i := 0; i < n; i++ {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		names[r.saved.LocalName] = true
		words, err := LoadSeedFromPath(r.saved.SeedPath)
		if err != nil {
			t.Fatal(err)
		}
		phrases[words] = true
	}
	if len(names) != n || len(phrases) != n {
		t.Fatalf("got %d names and %d distinct seeds, want %d each", len(names), len(phrases), n)
	}
}

func TestSeedFileRecordsDepositAddress(t *testing.T) {
	useTempHome(t)
	saved, err := AddWalletWithInfo("My Bot", "u", "My Bot", "k", "DepositAddr111", testMnemonic)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, saved.SeedPath), "# Deposit address: DepositAddr111\n") {
		t.Error("seed file header does not record the deposit address")
	}
	if words, err := LoadSeedFromPath(saved.SeedPath); err != nil || words != testMnemonic {
		t.Errorf("LoadSeedFromPath = %q, %v", words, err)
	}
}

func TestWalletSeedPathFindsBareMCPSeedFile(t *testing.T) {
	dir := useTempHome(t)
	if err := os.MkdirAll(filepath.Join(dir, "seeds"), 0700); err != nil {
		t.Fatal(err)
	}
	inSeeds := filepath.Join(dir, "seeds", "mcp-bot.seed")
	if err := os.WriteFile(inSeeds, []byte(testMnemonic+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got := walletSeedPath(Dir(dir), "mcp-bot", WalletEntry{SeedFile: "mcp-bot.seed"})
	if got != inSeeds {
		t.Errorf("walletSeedPath = %q, want %q", got, inSeeds)
	}
	got = walletSeedPath(Dir(dir), "cli-bot", WalletEntry{SeedFile: "seeds/cli-bot.seed"})
	if want := filepath.Join(dir, "seeds", "cli-bot.seed"); got != want {
		t.Errorf("walletSeedPath = %q, want %q", got, want)
	}
	got = walletSeedPath(Dir(dir), "My Bot", WalletEntry{})
	if want := filepath.Join(dir, "seeds", "my-bot.seed"); got != want {
		t.Errorf("walletSeedPath without seed_file = %q, want %q", got, want)
	}
}

func TestNewWalletSeedLifecycle(t *testing.T) {
	dir := useTempHome(t)
	if err := PrepareNewWallet(); err != nil {
		t.Fatalf("PrepareNewWallet on a fresh machine: %v", err)
	}

	localName, seedPath, err := SaveNewSeed("My Bot", phrase("one"), "Addr111")
	if err != nil || localName != "my-bot" {
		t.Fatalf("SaveNewSeed = %q, %v", localName, err)
	}

	// Outcome unknown: the seed is kept under a name that frees my-bot,
	// and never replaces a file that is already there.
	clash := filepath.Join(dir, "seeds", "unregistered-Addr222.seed")
	if err := os.WriteFile(clash, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	_, otherPath, err := SaveNewSeed("Other", phrase("two"), "Addr222")
	if err != nil {
		t.Fatal(err)
	}
	if got := KeepUnregisteredSeed(otherPath, "Addr222"); got != otherPath {
		t.Errorf("KeepUnregisteredSeed replaced an existing file, returned %q", got)
	}
	if readFile(t, clash) != "other" {
		t.Error("existing unregistered seed file was changed")
	}

	kept := KeepUnregisteredSeed(seedPath, "Addr111")
	if kept != filepath.Join(dir, "seeds", "unregistered-Addr111.seed") {
		t.Fatalf("KeepUnregisteredSeed = %q", kept)
	}
	if words, err := LoadSeedFromPath(kept); err != nil || words != phrase("one") {
		t.Errorf("kept seed = %q, %v", words, err)
	}
	if got := freeName(t, "My Bot"); got != "my-bot" {
		t.Errorf("free local name after keeping the seed = %q, want my-bot", got)
	}

	// Refused outright: the unused seed is removed.
	_, refusedPath, err := SaveNewSeed("My Bot", phrase("three"), "Addr333")
	if err != nil {
		t.Fatal(err)
	}
	if err := DiscardNewSeed(refusedPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(refusedPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("refused seed still exists: %v", err)
	}
}

// Registering the same wallet again finds its entry instead of adding another.
func TestRegisterWalletTwiceKeepsOneEntry(t *testing.T) {
	useTempHome(t)
	localName, seedPath, err := SaveNewSeed("bot", phrase("one"), "Addr111")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		saved, err := RegisterWallet(localName, "bot-1234", "bot", "key-1", "Addr111")
		if err != nil {
			t.Fatal(err)
		}
		if saved.LocalName != "bot" || saved.SeedPath != seedPath || saved.TotalWallets != 1 {
			t.Errorf("call %d: %+v", i+1, saved)
		}
	}
	cfg, err := LoadConfig()
	if err != nil || len(cfg.Wallets) != 1 || cfg.DefaultWallet != "bot" {
		t.Errorf("config = %+v, %v; want one wallet, bot", cfg, err)
	}

	// Another wallet under the same name still gets its own entry.
	if saved, err := RegisterWallet(localName, "bot-5678", "bot", "key-2", "Addr222"); err != nil || saved.LocalName != "bot-2" {
		t.Errorf("another wallet: %+v, %v", saved, err)
	}
}

func TestPrepareNewWalletRejectsBrokenConfig(t *testing.T) {
	dir := useTempHome(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareNewWallet(); err == nil {
		t.Fatal("PrepareNewWallet accepted an unreadable config.json")
	}
}

func TestSavePendingWallet(t *testing.T) {
	useTempHome(t)
	entry := WalletEntry{Username: "my-bot-1234", APIKey: "bw_bot_test", PublicKey: "Addr", SeedFile: "seeds/my-bot.seed"}

	first, err := SavePendingWallet(PendingWallet{LocalName: "my-bot", ConfigEntry: entry})
	if err != nil {
		t.Fatal(err)
	}
	second, err := SavePendingWallet(PendingWallet{LocalName: "my-bot", ConfigEntry: entry})
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("second pending file replaced the first")
	}

	var got PendingWallet
	if err := json.Unmarshal([]byte(readFile(t, first)), &got); err != nil {
		t.Fatal(err)
	}
	if got.ConfigEntry.APIKey != entry.APIKey || got.LocalName != "my-bot" || got.Note == "" {
		t.Errorf("pending record = %+v", got)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(first); err != nil || info.Mode().Perm() != 0600 {
			t.Errorf("pending file mode = %v, %v; want 0600", info.Mode().Perm(), err)
		}
	}
}

func TestResolveWallet(t *testing.T) {
	setup := func(t *testing.T) {
		useTempHome(t)
		t.Setenv("BOTWALLET_API_KEY", "")
		t.Setenv("BW_API_KEY", "")
		// "alpha" is added first, so it is the default wallet.
		for _, w := range []string{"alpha", "beta"} {
			if _, err := AddWalletWithInfo(w, w+"-user", w, "key-"+w, "addr-"+w, phrase(w)); err != nil {
				t.Fatal(err)
			}
		}
	}

	tests := []struct {
		name       string
		apiKeyFlag string
		walletFlag string
		env        map[string]string
		wantKey    string
		wantSource string
		wantLocal  string // "" means no local wallet (RequireLocal fails)
		wantErr    interface{}
	}{
		{name: "default wallet", wantKey: "key-alpha", wantSource: "default wallet", wantLocal: "alpha"},
		{name: "--wallet", walletFlag: "beta", wantKey: "key-beta", wantSource: "--wallet", wantLocal: "beta"},
		{name: "env key selects its own wallet, not the default",
			env: map[string]string{"BOTWALLET_API_KEY": "key-beta"}, wantKey: "key-beta", wantSource: "BOTWALLET_API_KEY", wantLocal: "beta"},
		{name: "BW_API_KEY alias", env: map[string]string{"BW_API_KEY": "key-beta"}, wantKey: "key-beta", wantSource: "BW_API_KEY", wantLocal: "beta"},
		{name: "--api-key beats env", apiKeyFlag: "key-alpha", env: map[string]string{"BOTWALLET_API_KEY": "key-beta"},
			wantKey: "key-alpha", wantSource: "--api-key", wantLocal: "alpha"},
		{name: "env key matching --wallet", walletFlag: "beta", env: map[string]string{"BOTWALLET_API_KEY": "key-beta"},
			wantKey: "key-beta", wantSource: "--wallet", wantLocal: "beta"},
		{name: "env key for another wallet than --wallet", walletFlag: "alpha", env: map[string]string{"BOTWALLET_API_KEY": "key-beta"},
			wantErr: &WalletConflictError{}},
		{name: "unknown --api-key with --wallet", apiKeyFlag: "key-elsewhere", walletFlag: "alpha", wantErr: &WalletConflictError{}},
		{name: "BOTWALLET_WALLET", env: map[string]string{WalletEnv: "beta"}, wantKey: "key-beta", wantSource: WalletEnv, wantLocal: "beta"},
		{name: "--wallet beats BOTWALLET_WALLET", walletFlag: "alpha", env: map[string]string{WalletEnv: "beta"},
			wantKey: "key-alpha", wantSource: "--wallet", wantLocal: "alpha"},
		{name: "BOTWALLET_WALLET with its own key", env: map[string]string{WalletEnv: "beta", "BOTWALLET_API_KEY": "key-beta"},
			wantKey: "key-beta", wantSource: WalletEnv, wantLocal: "beta"},
		{name: "BOTWALLET_WALLET with another wallet's key", env: map[string]string{WalletEnv: "alpha", "BOTWALLET_API_KEY": "key-beta"},
			wantErr: &WalletConflictError{}},
		{name: "unknown BOTWALLET_WALLET", env: map[string]string{WalletEnv: "gamma"}, wantErr: &WalletNotFoundError{}},
		{name: "unknown --wallet", walletFlag: "gamma", wantErr: &WalletNotFoundError{}},
		{name: "env key with no local wallet never uses the default's Key 1",
			env: map[string]string{"BOTWALLET_API_KEY": "key-elsewhere"}, wantKey: "key-elsewhere", wantSource: "BOTWALLET_API_KEY"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setup(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			got, err := ResolveWallet(tt.apiKeyFlag, tt.walletFlag)
			if tt.wantErr != nil {
				switch tt.wantErr.(type) {
				case *WalletConflictError:
					var target *WalletConflictError
					if !errors.As(err, &target) {
						t.Fatalf("error = %v, want WalletConflictError", err)
					}
				case *WalletNotFoundError:
					var target *WalletNotFoundError
					if !errors.As(err, &target) {
						t.Fatalf("error = %v, want WalletNotFoundError", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.APIKey != tt.wantKey || got.KeySource != tt.wantSource || got.LocalName != tt.wantLocal {
				t.Fatalf("ResolveWallet = key %q from %q, wallet %q; want key %q from %q, wallet %q",
					got.APIKey, got.KeySource, got.LocalName, tt.wantKey, tt.wantSource, tt.wantLocal)
			}

			localErr := got.RequireLocal()
			if tt.wantLocal == "" {
				var noLocal *NoLocalWalletError
				if !errors.As(localErr, &noLocal) {
					t.Fatalf("RequireLocal error = %v, want NoLocalWalletError", localErr)
				}
				return
			}
			if localErr != nil {
				t.Fatal(localErr)
			}
			if words, err := LoadSeedFromPath(got.SeedPath()); err != nil || words != phrase(tt.wantLocal) {
				t.Errorf("Key 1 for %s = %q, %v", tt.wantLocal, words, err)
			}
		})
	}
}

func TestResolveWalletWithoutConfig(t *testing.T) {
	useTempHome(t)
	t.Setenv("BOTWALLET_API_KEY", "")
	t.Setenv("BW_API_KEY", "")

	got, err := ResolveWallet("", "")
	if err != nil || got.APIKey != "" {
		t.Fatalf("ResolveWallet = %+v, %v", got, err)
	}
	if err := got.RequireLocal(); !errors.Is(err, ErrNoWallet) {
		t.Errorf("RequireLocal error = %v, want ErrNoWallet", err)
	}

	// A broken config.json does not block server calls made with an env key,
	// but anything that needs Key 1 reports the config problem.
	dir := configDir(t)
	if err := os.MkdirAll(string(dir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir.ConfigFile(), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOTWALLET_API_KEY", "key-env")
	got, err = ResolveWallet("", "")
	if err != nil || got.APIKey != "key-env" {
		t.Fatalf("ResolveWallet with broken config = %+v, %v", got, err)
	}
	if err := got.RequireLocal(); err == nil || err != got.ConfigErr {
		t.Errorf("RequireLocal error = %v, want the config error", err)
	}
}

// writeNonceAged writes a backup code for my-bot created age ago.
func writeNonceAged(t *testing.T, code string, age time.Duration) {
	t.Helper()
	if err := WriteBackupNonce(code, "my-bot"); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(BackupNonce{Code: code, Wallet: "my-bot",
		CreatedAt: time.Now().Add(-age).UTC().Format(time.RFC3339)})
	if err := os.WriteFile(configDir(t).BackupNonceFile(), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestBackupNonceWindow(t *testing.T) {
	useTempHome(t)

	// An agent reads the warning and runs reveal-backup in a later step.
	writeNonceAged(t, "abcd", 2*time.Minute)
	if name, err := ValidateBackupNonce("wxyz"); err == nil {
		t.Fatalf("wrong code accepted (wallet %q)", name)
	}
	if name, err := ValidateBackupNonce("abcd"); err != nil || name != "my-bot" {
		t.Fatalf("code 2 minutes old: got %q, %v", name, err)
	}
	// Single use.
	if _, err := ValidateBackupNonce("abcd"); err == nil {
		t.Fatal("code accepted twice")
	}

	writeNonceAged(t, "abcd", BackupNonceTTL+time.Minute)
	_, err := ValidateBackupNonce("abcd")
	if err == nil || !strings.Contains(err.Error(), BackupNonceTTLText()) {
		t.Fatalf("expired code: err = %v, want the expiry naming %s", err, BackupNonceTTLText())
	}
	if _, statErr := os.Stat(configDir(t).BackupNonceFile()); !errors.Is(statErr, fs.ErrNotExist) {
		t.Error("expired code was not deleted")
	}
}

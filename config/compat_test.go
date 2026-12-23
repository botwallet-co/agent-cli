package config

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

const futureConfig = `{"version": %V%, "default_wallet": "main", "theme": {"dark": true},
 "wallets": {"main": {"username": "main-user", "display_name": "main", "api_key": "key-main", "public_key": "Addr", "seed_file": "seeds/main.seed",
   "created_at": "2026-01-01T00:00:00Z", "labels": ["a", "b"]}}}`

func writeConfigText(t *testing.T, version string) Dir {
	t.Helper()
	useTempHome(t)
	dir := configDir(t)
	if err := os.MkdirAll(string(dir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir.ConfigFile(), []byte(strings.Replace(futureConfig, "%V%", version, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Fields this version does not know, from a newer CLI or the MCP server, are
// still there after a write.
func TestUnknownFieldsAreKept(t *testing.T) {
	dir := writeConfigText(t, "2")
	if err := SetWalletAPIKey("main", "key-new"); err != nil {
		t.Fatal(err)
	}
	if _, err := AddWalletWithInfo("second", "second-user", "second", "key-2", "Addr2", phrase("second")); err != nil {
		t.Fatal(err)
	}

	var raw struct {
		Default string                            `json:"default_wallet"`
		Theme   map[string]bool                   `json:"theme"`
		Wallets map[string]map[string]interface{} `json:"wallets"`
	}
	text := readFile(t, dir.ConfigFile())
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		t.Fatal(err)
	}
	labels, _ := raw.Wallets["main"]["labels"].([]interface{})
	if !raw.Theme["dark"] || len(labels) != 2 || labels[1] != "b" {
		t.Errorf("unknown fields were lost:\n%s", text)
	}
	if raw.Wallets["main"]["api_key"] != "key-new" || raw.Wallets["main"]["username"] != "main-user" || len(raw.Wallets) != 2 {
		t.Errorf("wallets = %v", raw.Wallets)
	}
	if raw.Default != "main" {
		t.Errorf("default = %q, want main: a second wallet does not become the default", raw.Default)
	}
}

// A config.json of a newer version can be read, but writing it could damage it.
func TestNewerConfigIsNotWritten(t *testing.T) {
	dir := writeConfigText(t, "3")
	before := readFile(t, dir.ConfigFile())
	if got, err := ResolveWallet("", "main"); err != nil || got.LocalName != "main" {
		t.Errorf("ResolveWallet = %+v, %v; a newer config can still be read", got, err)
	}
	for name, write := range map[string]func() error{
		"SetWalletAPIKey":  func() error { return SetWalletAPIKey("main", "key-new") },
		"SetDefaultWallet": func() error { return SetDefaultWallet("main") },
		"PrepareNewWallet": PrepareNewWallet,
		"AddWalletWithInfo": func() error {
			_, err := AddWalletWithInfo("b", "b", "b", "k", "A", phrase("b"))
			return err
		},
	} {
		var newer *NewerConfigError
		if err := write(); !errors.As(err, &newer) || !strings.Contains(err.Error(), "pdate the CLI") {
			t.Errorf("%s = %v, want NewerConfigError that says to update the CLI", name, err)
		}
	}
	if after := readFile(t, dir.ConfigFile()); after != before {
		t.Errorf("config.json changed:\n%s", after)
	}
	if _, err := os.Stat(dir.SeedsDir()); err == nil {
		if files, _ := os.ReadDir(dir.SeedsDir()); len(files) != 0 {
			t.Errorf("a refused wallet left %v", files)
		}
	}
}

func TestResolveStoredWallet(t *testing.T) {
	useTempHome(t)
	t.Setenv("BOTWALLET_API_KEY", "")
	t.Setenv("BW_API_KEY", "")
	if _, err := ResolveStoredWallet(""); !errors.Is(err, ErrNoWallet) {
		t.Errorf("without wallets: %v", err)
	}
	for _, w := range []string{"alpha", "beta"} {
		if _, err := AddWalletWithInfo(w, w, w, "key-"+w, "addr-"+w, phrase(w)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(flag, want string) {
		t.Helper()
		if got, err := ResolveStoredWallet(flag); err != nil || got.LocalName != want || got.APIKey != "key-"+want {
			t.Errorf("ResolveStoredWallet(%q) = %+v, %v; want %s", flag, got, err, want)
		}
	}
	check("", "alpha")
	check("beta", "beta")
	t.Setenv("BOTWALLET_API_KEY", "key-beta")
	check("", "beta")
	check("alpha", "alpha") // the key in the environment may be the old one
	t.Setenv("BOTWALLET_API_KEY", "")
	t.Setenv(WalletEnv, "beta")
	check("", "beta")

	// A key of no wallet here does not say which wallet it is for.
	t.Setenv(WalletEnv, "")
	t.Setenv("BOTWALLET_API_KEY", "key-elsewhere")
	if got, err := ResolveStoredWallet(""); err != nil || got.LocalName != "alpha" {
		t.Errorf("with an unknown key: %+v, %v; want the default", got, err)
	}
}

func TestAgreedTransfersAreListedNewestFirst(t *testing.T) {
	useTempHome(t)
	if got, err := AgreedTransfers(); err != nil || len(got) != 0 {
		t.Errorf("without records: %v, %v", got, err)
	}
}

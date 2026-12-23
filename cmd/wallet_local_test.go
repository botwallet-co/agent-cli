package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/solana/frost"
)

// config.json can hold two entries with the same username, for example from two
// imports by an older version. wallet use tells them apart by local name.
func TestWalletUseBetweenTwoCopiesOfAWallet(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.ConfigDirEnv, home)
	for i := 0; i < 2; i++ {
		mnemonic, err := frost.GenerateShareMnemonic() // the same words would not be added again
		if err != nil {
			t.Fatal(err)
		}
		if _, err := config.AddWalletWithInfo("main", "orion-1234", "main", "bw_bot_test_orion", testAddress("orion").String(), mnemonic); err != nil {
			t.Fatal(err)
		}
	}

	// main, added first, is the default.
	run := runCLI(t, home, "http://127.0.0.1:0", nil, "wallet", "use", "main-2")
	if out := run.json(t); run.exitCode != 0 || out["default"] != "main-2" || out["already_default"] != false {
		t.Fatalf("exit %d, output %v; want main-2 as the new default", run.exitCode, out)
	}
	if out := runCLI(t, home, "http://127.0.0.1:0", nil, "wallet", "use", "main-2").json(t); out["already_default"] != true {
		t.Errorf("wallet use main-2 again: %v, want already_default", out)
	}
}

// A config.json that cannot be read is a config error, not an unknown wallet.
func TestWalletUseWithBrokenConfig(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}

	run := runCLI(t, home, "http://127.0.0.1:0", nil, "wallet", "use", "main")
	if code := run.json(t)["error"]; run.exitCode == 0 || code != "CONFIG_ERROR" {
		t.Errorf("exit %d, error = %v, want CONFIG_ERROR\n%s", run.exitCode, code, run.stdout)
	}
}

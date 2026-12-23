package cmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/solana/frost"
)

// Which wallet a command acts as, when a computer has several.

func TestSecondWalletKeepsTheDefault(t *testing.T) {
	home := t.TempDir()
	create := func(name string) map[string]interface{} {
		t.Helper()
		server := newFakeAPI(t, (&dkgServer{t: t}).handle)
		run := runCLI(t, home, server.URL, nil, "wallet", "create", "--name", name, "--owner", "human@example.com")
		if run.exitCode != 0 {
			t.Fatalf("exit %d\n%s", run.exitCode, run.stdout)
		}
		return run.json(t)
	}

	first := create("first")
	if first["is_default"] != true || first["wallet"] != "first" || first["note"] != nil {
		t.Errorf("first wallet: %v", first)
	}
	second := create("second")
	note, _ := second["note"].(string)
	for _, want := range []string{"still 'first'", "--wallet second", "BOTWALLET_WALLET=second", "wallet use second"} {
		if !strings.Contains(note, want) {
			t.Errorf("note = %q, want %q in it", note, want)
		}
	}
	if second["is_default"] != false || second["wallet"] != "second" {
		t.Errorf("second wallet: %v", second)
	}

	words, err := frost.GenerateShareMnemonic()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "w.bwlt")
	api := writeTestExport(t, file, config.BWLTPayload{Version: config.BWLTPayloadVersion, WalletName: "third", Username: "third-1",
		APIKey: "bw_bot_test_third", PublicKey: testAddress("third").String(), Seed: words})
	imported := runCLI(t, home, api.URL, nil, "wallet", "import", file).json(t)
	if note, _ := imported["note"].(string); imported["is_default"] != false || !strings.Contains(note, "still 'first'") {
		t.Errorf("imported wallet: %v", imported)
	}

	t.Setenv(config.ConfigDirEnv, home)
	if cfg, err := config.LoadConfig(); err != nil || cfg.DefaultWallet != "first" || len(cfg.Wallets) != 3 {
		t.Errorf("config = %+v, %v; want first as the default of three", cfg, err)
	}
}

func TestWalletEnvPicksTheWallet(t *testing.T) {
	home := t.TempDir()
	addTestWallet(t, home, "main")
	other := addTestWallet(t, home, "other")
	api := newFakeAPI(t, func(string, map[string]interface{}) (int, interface{}) {
		return apiOK(map[string]interface{}{"transaction_id": "tx-new", "withdrawal_id": "wd-new", "status": "pre_approved",
			"to": "payee", "to_address": payeeAddress.String(), "amount_usdc": 10.0, "fee_usdc": 0.1})
	})
	env := []string{config.WalletEnv + "=other"}
	for _, args := range [][]string{{"pay", "@payee", "10"}, {"withdraw", "10", payeeAddress.String(), "--reason", "rent"}} {
		run := runCLI(t, home, api.URL, env, args...)
		if out := run.json(t); run.exitCode != 0 || out["wallet"] != "other" || api.authOf(args[0]) != "Bearer "+other.apiKey {
			t.Errorf("%v: exit %d, key of %s\n%s", args, run.exitCode, api.authOf(args[0]), run.stdout)
		}
	}
	if out := runCLI(t, home, api.URL, env, "pay", "@payee", "10", "--wallet", "main").json(t); out["wallet"] != "main" {
		t.Errorf("--wallet main: %v", out["wallet"])
	}

	calls := len(api.called())
	run := runCLI(t, home, api.URL, []string{config.WalletEnv + "=main", "BOTWALLET_API_KEY=" + other.apiKey}, "pay", "@payee", "10")
	if out := run.json(t); run.exitCode == 0 || out["error"] != "WALLET_CONFLICT" || !strings.Contains(out["how_to_fix"].(string), config.WalletEnv) {
		t.Errorf("another wallet's key: exit %d\n%s", run.exitCode, run.stdout)
	}
	run = runCLI(t, home, api.URL, []string{config.WalletEnv + "=gone"}, "wallet", "balance")
	if out := run.json(t); run.exitCode == 0 || out["error"] != "WALLET_NOT_FOUND" || !strings.Contains(out["how_to_fix"].(string), config.WalletEnv) {
		t.Errorf("an unknown wallet: exit %d\n%s", run.exitCode, run.stdout)
	}
	if len(api.called()) != calls {
		t.Error("the server was called although the wallet is unclear")
	}

	// wallet use changes the default, which the variable overrides.
	if out := runCLI(t, home, api.URL, env, "wallet", "use", "main").json(t); !strings.Contains(out["note"].(string), config.WalletEnv) {
		t.Errorf("wallet use: %v", out)
	}
}

func TestConfirmsNameTheWallet(t *testing.T) {
	for _, c := range submittingCommands {
		home, server := newSigningServer(t)
		api := newFakeAPI(t, server.handle)
		run := runCLI(t, home, api.URL, nil, c.args...)
		if out := run.json(t); run.exitCode != 0 || out["wallet"] != "main" {
			t.Errorf("%s: exit %d\n%s", c.name, run.exitCode, run.stdout)
		}
	}
}

// Every answer that names a deposit address is compared with the wallet's own.
func TestOnlyTheOwnDepositAddressIsShown(t *testing.T) {
	home := t.TempDir()
	w := addTestWallet(t, home, "main")
	noAddress := t.TempDir()
	addTestWalletEntry(t, noAddress, "main", false)
	other := testAddress("another wallet").String()
	address, serverFix := w.address, ""
	api := newFakeAPI(t, func(action string, _ map[string]interface{}) (int, interface{}) {
		data := map[string]interface{}{"deposit_address": address, "funding_url": "https://botwallet.co/fund/x", "balance": 1.0,
			"status": "active", "request_id": "r-1"}
		if action == "pay" {
			return 402, map[string]interface{}{"success": false, "error": map[string]interface{}{
				"code": "INSUFFICIENT_FUNDS", "message": "Not enough", "deposit_address": address,
				"funding_url": "https://botwallet.co/fund/x", "how_to_fix": serverFix}}
		}
		return apiOK(data)
	})
	commands := [][]string{{"wallet", "info"}, {"wallet", "balance"}, {"fund", "ask", "5", "--reason", "x"}, {"pay", "@payee", "5"}}

	for _, args := range commands {
		address = w.address
		if run := runCLI(t, home, api.URL, nil, args...); strings.Contains(run.stdout, "deposit_address_") {
			t.Errorf("%v with the right address:\n%s", args, run.stdout)
		}
		address = other
		run := runCLI(t, home, api.URL, nil, args...)
		if strings.Contains(run.stdout, other) || !strings.Contains(run.stdout, "deposit_address_warning") || !strings.Contains(run.stdout, w.address) {
			t.Errorf("%v shows another address:\n%s", args, run.stdout)
		}
		run = runCLI(t, noAddress, api.URL, nil, args...)
		if strings.Contains(run.stdout, "deposit_address_warning") || !strings.Contains(run.stdout, "deposit_address_note") {
			t.Errorf("%v without a stored address:\n%s", args, run.stdout)
		}
	}

	// Neither the default advice nor the server's own leads to the other address.
	address = other
	for _, serverFix = range []string{"", "Add funds at https://botwallet.co/fund/x"} {
		run := runCLI(t, home, api.URL, nil, "pay", "@payee", "5")
		if fix, _ := run.json(t)["how_to_fix"].(string); strings.Contains(run.stdout, "/fund/x") || !strings.Contains(fix, "wallet deposit") {
			t.Errorf("pay links to another address:\n%s", run.stdout)
		}
	}

	if run := runCLI(t, noAddress, api.URL, nil, "wallet", "deposit"); run.exitCode != 0 || !strings.Contains(run.stdout, "deposit_address_note") {
		t.Errorf("wallet deposit without a stored address: exit %d\n%s", run.exitCode, run.stdout)
	}
}

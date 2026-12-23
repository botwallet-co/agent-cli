package cmd

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/botwallet-co/agent-cli/config"
)

func TestWalletSetAPIKey(t *testing.T) {
	home := t.TempDir()
	w := addTestWallet(t, home, "main")
	opens, accept := w.address, "bw_bot_new_key"
	var api *fakeAPI
	api = newFakeAPI(t, func(action string, _ map[string]interface{}) (int, interface{}) {
		if api.authOf(action) != "Bearer "+accept {
			return apiFail(http.StatusUnauthorized, "API_KEY_REPLACED", "This key was replaced")
		}
		return apiOK(map[string]interface{}{"username": "main-user", "deposit_address": opens})
	})
	keyFile := func(text string) string {
		path := filepath.Join(t.TempDir(), "key.txt")
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stored := func() string {
		entry, err := config.GetWallet("main")
		if err != nil {
			t.Fatal(err)
		}
		return entry.APIKey
	}

	// The advice for the replaced key: set the new one, never start over.
	checkError(t, home, api, []string{"wallet", "balance"}, "API_KEY_REPLACED", "Don't create a new wallet", "set-api-key")
	checkError(t, home, api, []string{"pay", "confirm", "tx-1"}, "API_KEY_REPLACED", "Don't create a new wallet", "set-api-key")

	for name, c := range map[string]struct {
		args []string
		code string
	}{
		"the stored key was replaced": {nil, "API_KEY_REPLACED"},
		"a key not accepted":          {[]string{"--from-file", keyFile("bw_bot_wrong")}, "API_KEY_REPLACED"},
		"not a key":                   {[]string{"--from-file", keyFile("two words here")}, "VALIDATION_ERROR"},
		"an empty file":               {[]string{"--from-file", keyFile("\n")}, "VALIDATION_ERROR"},
		"no such file":                {[]string{"--from-file", filepath.Join(home, "none")}, "VALIDATION_ERROR"},
		"on the command line":         {[]string{"--api-key", accept}, "VALIDATION_ERROR"},
		"another wallet name":         {[]string{"--wallet", "other", "--from-file", keyFile(accept)}, "WALLET_NOT_FOUND"},
	} {
		out := checkError(t, home, api, append([]string{"wallet", "set-api-key"}, c.args...), c.code)
		if strings.Contains(out["message"].(string), "two words here") {
			t.Errorf("%s: the file's text is shown", name)
		}
		if got := stored(); got != w.apiKey {
			t.Fatalf("%s: stored key is now %q", name, got)
		}
	}
	if run := runCLI(t, home, api.URL, nil, "wallet", "set-api-key", accept); run.exitCode == 0 || strings.Contains(run.stdout+run.stderr, accept) {
		t.Errorf("a key as an argument: exit %d\n%s%s", run.exitCode, run.stdout, run.stderr)
	}

	// A key of another wallet
	opens = testAddress("another wallet").String()
	checkError(t, home, api, []string{"wallet", "set-api-key", "--from-file", keyFile(accept)}, "WALLET_MISMATCH", "this agent's own page")
	if got := stored(); got != w.apiKey {
		t.Fatalf("another wallet's key was saved")
	}

	opens = w.address
	run := runCLI(t, home, api.URL, []string{"BOTWALLET_API_KEY=" + w.apiKey}, "wallet", "set-api-key", "--from-file", keyFile("\ufeff"+accept+"\r\n"))
	out := run.json(t)
	if run.exitCode != 0 || out["updated"] != true || out["wallet"] != "main" || stored() != accept {
		t.Fatalf("exit %d, stored %q\n%s", run.exitCode, stored(), run.stdout)
	}
	if note, _ := out["note"].(string); !strings.Contains(note, "BOTWALLET_API_KEY") {
		t.Errorf("note = %q, want the variable that still has the old key", note)
	}
	if strings.Contains(run.stdout, accept) {
		t.Error("the key is shown")
	}

	// The key the owner put into config.json
	run = runCLI(t, home, api.URL, nil, "wallet", "set-api-key")
	if out := run.json(t); run.exitCode != 0 || out["updated"] != false {
		t.Errorf("exit %d\n%s", run.exitCode, run.stdout)
	}
}

// Showing the 12 words is reported without them, and works without a server.
func TestRevealBackupReportsKey1Shown(t *testing.T) {
	home := t.TempDir()
	w := addTestWallet(t, home, "main")
	words, err := config.LoadWalletSeed("main")
	if err != nil {
		t.Fatal(err)
	}
	reveal := func(apiURL string) cliRun {
		t.Helper()
		code, _ := runCLI(t, home, apiURL, nil, "wallet", "backup").json(t)["code"].(string)
		return runCLI(t, home, apiURL, nil, "wallet", "reveal-backup", "--code", code)
	}

	api := newFakeAPI(t, func(string, map[string]interface{}) (int, interface{}) {
		return apiFail(http.StatusBadRequest, "UNKNOWN_ACTION", "an older server")
	})
	if run := reveal(api.URL); run.exitCode != 0 || !strings.Contains(run.stdout, words) {
		t.Fatalf("exit %d\n%s%s", run.exitCode, run.stdout, run.stderr)
	}
	reports := api.requests("key1_shown")
	if len(reports) != 1 || api.authOf("key1_shown") != "Bearer "+w.apiKey {
		t.Fatalf("reports = %v", reports)
	}
	for name, value := range reports[0] {
		if text, _ := value.(string); name != "action" || text != "key1_shown" {
			t.Errorf("the report also has %s", name)
		}
	}
	if run := reveal("http://127.0.0.1:0"); run.exitCode != 0 || !strings.Contains(run.stdout, words) {
		t.Errorf("without a server: exit %d\n%s%s", run.exitCode, run.stdout, run.stderr)
	}
}

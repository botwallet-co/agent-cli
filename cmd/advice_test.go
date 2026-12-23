package cmd

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/botwallet-co/agent-cli/config"
)

// A computer without a wallet: another one may hold it, so the advice is to
// look for it, and to register only when there never was one.
func TestNoWalletAdviceLooksForTheWalletFirst(t *testing.T) {
	api := newFakeAPI(t, func(string, map[string]interface{}) (int, interface{}) { return apiOK(nil) })
	for _, c := range []struct {
		args []string
		code string
	}{
		{[]string{"wallet", "balance"}, "NO_API_KEY"},
		{[]string{"pay", "@shop", "5"}, "NO_API_KEY"},
		{[]string{"wallet", "list"}, "NO_WALLETS"},
	} {
		out := checkError(t, t.TempDir(), api, c.args, c.code, "wallet export", "wallet import",
			"both sets of 12 words", "Only if you never had a wallet", "--owner <your human's email>")
		if strings.Contains(out["how_to_fix"].(string), "--api-key") {
			t.Errorf("%v: advice puts the key on the command line: %v", c.args, out["how_to_fix"])
		}
	}
	if calls := api.called(); len(calls) != 0 {
		t.Errorf("Botwallet API was called: %v", calls)
	}
}

func TestAPIKeyIsNotSentOverHTTP(t *testing.T) {
	home := t.TempDir()
	addTestWallet(t, home, "main")
	// The .invalid name can't be reached; the refusal comes before that
	run := runCLI(t, home, "http://api.example.invalid/v1", nil, "wallet", "balance")
	if out := run.json(t); run.exitCode == 0 || out["error"] != "INSECURE_API_URL" {
		t.Errorf("exit %d: %s", run.exitCode, run.stdout)
	}
}

// The way out of "already has an owner" is the owner's, in the dashboard,
// whatever an older server calls it.
func TestAlreadyClaimedAdvice(t *testing.T) {
	home := t.TempDir()
	addTestWallet(t, home, "main")
	api := newFakeAPI(t, func(string, map[string]interface{}) (int, interface{}) {
		return apiFailWithFix(http.StatusForbidden, "WALLET_ALREADY_CLAIMED", "Already claimed", "An older server's advice")
	})
	checkError(t, home, api, []string{"wallet", "owner", "new@example.com"}, "WALLET_ALREADY_CLAIMED", "⋯", "Remove agent")
}

func TestDepositAddressIsCompared(t *testing.T) {
	home := t.TempDir()
	w := addTestWallet(t, home, "main")
	address := w.address
	api := newFakeAPI(t, func(string, map[string]interface{}) (int, interface{}) {
		return apiOK(map[string]interface{}{"deposit_address": address, "status": "active"})
	})
	for _, args := range [][]string{{"wallet", "info"}, {"wallet", "deposit"}} {
		run := runCLI(t, home, api.URL, nil, args...)
		if out := run.json(t); run.exitCode != 0 || out["deposit_address_warning"] != nil {
			t.Errorf("%v with the right address: exit %d\n%s", args, run.exitCode, run.stdout)
		}
	}

	address = testAddress("another wallet").String()
	out := runCLI(t, home, api.URL, nil, "wallet", "info").json(t)
	if warning, _ := out["deposit_address_warning"].(string); !strings.Contains(warning, w.address) || !strings.Contains(warning, "Do not send money") {
		t.Errorf("wallet info warning = %q", warning)
	}
	if run := runCLI(t, home, api.URL, nil, "wallet", "info", "--human"); !strings.Contains(run.stdout+run.stderr, "DO NOT DEPOSIT") {
		t.Errorf("wallet info --human:\n%s", run.stdout)
	}
	checkError(t, home, api, []string{"wallet", "deposit"}, "DEPOSIT_ADDRESS_MISMATCH", "Do not deposit")
}

func TestExpiresIsCheckedHere(t *testing.T) {
	for in, want := range map[string]string{"30m": "30m", "24h": "24h", "7d": "7d", " 7D ": "7d", "365d": "365d", "8760h": "8760h"} {
		if got, ok := parseExpires(in); !ok || got != want {
			t.Errorf("parseExpires(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "7", "1w", "2 days", "0h", "366d", "-1h", "1.5h", "never"} {
		if got, ok := parseExpires(in); ok {
			t.Errorf("parseExpires(%q) = %q, want a refusal", in, got)
		}
	}

	home := t.TempDir()
	addTestWallet(t, home, "main")
	api := newFakeAPI(t, func(string, map[string]interface{}) (int, interface{}) { return apiOK(nil) })
	checkError(t, home, api, []string{"paylink", "create", "5", "--desc", "x", "--expires", "1w"}, "VALIDATION_ERROR", "30m", "24h", "7d")
	if calls := api.called(); len(calls) != 0 {
		t.Errorf("the payment link was created anyway: %v", calls)
	}
}

func TestHelpStatesTheFees(t *testing.T) {
	for _, text := range []string{payCmd.Long, payConfirmCmd.Long, docsText()} {
		for _, want := range []string{"1% of the amount, at least $0.01, on top of the amount", "adds $0.25 once"} {
			if !strings.Contains(text, want) {
				t.Errorf("help lacks %q:\n%s", want, text)
			}
		}
	}
	for _, text := range []string{withdrawCmd.Long, withdrawConfirmCmd.Long, docsText()} {
		for _, want := range []string{"3% of the amount, on top of the amount", "$0.25 once"} {
			if !strings.Contains(text, want) {
				t.Errorf("help lacks %q:\n%s", want, text)
			}
		}
	}
	_, x402Docs, _ := strings.Cut(docsText(), "### x402 Paid APIs")
	x402Docs, _, _ = strings.Cut(x402Docs, "\n### ")
	for _, want := range []string{"1% of the price, at least $0.01, on top of the price", "plus $0.25 once"} {
		if !strings.Contains(x402Docs, want) {
			t.Errorf("the x402 docs lack %q:\n%s", want, x402Docs)
		}
	}
	if strings.Contains(docsText(), "First Invoice") {
		t.Error("docs tell agents to create an invoice right after setup")
	}
}

// A resumed payment whose transaction Solana no longer accepts is not signed.
func TestX402ResumedPaymentThatIsTooOld(t *testing.T) {
	home, server := newSigningServer(t)
	server.confirm["resumed"] = true
	api := newFakeAPI(t, server.handle)
	checkError(t, home, api, []string{"x402", "fetch", "confirm", "fetch-1"}, "X402_PAYMENT_TOO_OLD",
		"botwallet pay cancel fetch-1", "botwallet x402 fetch "+fakePaidURL)
	if left, _ := config.LoadAgreedTransfer("fetch-1"); left != nil {
		t.Error("the record is still there, so the next probe would return the same payment")
	}
	if api.received("frost_sign_init") {
		t.Error("signing started")
	}
}

func TestPayCancelForgetsTheAgreement(t *testing.T) {
	home := t.TempDir()
	addTestWallet(t, home, "main")
	api := newFakeAPI(t, func(string, map[string]interface{}) (int, interface{}) {
		return apiOK(map[string]interface{}{"transaction_id": "tx-1"})
	})
	runCLI(t, home, api.URL, nil, "pay", "cancel", "tx-1")
	if got, _ := config.LoadAgreedTransfer("tx-1"); got != nil {
		t.Error("the record is still there")
	}
}

// The help of every command: whom the examples pay, when neither key signs
// alone, and how an idempotency key is used.
func TestHelpExamplesAndClaims(t *testing.T) {
	docsJSON, err := json.Marshal(getDocsJSON())
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{"docs": docsText(), "docs --json": string(docsJSON)}
	var add func(*cobra.Command)
	add = func(c *cobra.Command) {
		texts[c.CommandPath()] = c.Long + "\n" + c.Example
		for _, sub := range c.Commands() {
			add(sub)
		}
	}
	add(rootCmd)
	for name, text := range texts {
		// A merchant account can't be paid
		if strings.Contains(text, "@merchant") || strings.Contains(text, "merchant-name") || strings.Contains(text, "@botverse") {
			t.Errorf("%s: an example pays a merchant", name)
		}
		words := strings.Join(strings.Fields(text), " ")
		if (strings.Contains(words, "sign alone") || strings.Contains(words, "sign transactions alone")) && !strings.Contains(words, "prove") {
			t.Errorf("%s: says that neither side can sign alone, but not since when", name)
		}
	}

	help := map[string]string{
		"docs": texts["docs"], "docs --json": texts["docs --json"],
		"pay": payCmd.Flags().Lookup("idempotency-key").Usage, "withdraw": withdrawCmd.Flags().Lookup("idempotency-key").Usage,
	}
	for name, text := range help {
		words := strings.Join(strings.Fields(text), " ")
		if !strings.Contains(words, "choose it before the first call, and use the same one when you retry") {
			t.Errorf("%s does not say how to use an idempotency key", name)
		}
	}
}

package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/solana/txcheck"
)

// agreedFixture is config/testdata/agreed-transfer.json, which the MCP server
// runs too.
type agreedFixture struct {
	Wallet   string    `json:"wallet"`
	Now      time.Time `json:"now"`
	Requests []struct {
		Name  string `json:"name"`
		Asked struct {
			Kind           string            `json:"kind"`
			RecipientInput string            `json:"recipient_input"`
			Recipient      string            `json:"recipient"`
			Amount         config.BaseUnits  `json:"amount"`
			X402           *config.AgreedAPI `json:"x402"`
			Cluster        string            `json:"cluster"`
		} `json:"asked"`
		Reply  map[string]interface{} `json:"reply"`
		Record *config.AgreedTransfer `json:"record"`
	} `json:"requests"`
	Confirms []struct {
		Name    string                 `json:"name"`
		Kind    string                 `json:"kind"`
		Record  *config.AgreedTransfer `json:"record"`
		Stated  map[string]string      `json:"stated"`
		Confirm map[string]interface{} `json:"confirm"`
		Refused string                 `json:"refused"`
		Intent  *struct {
			Network   string           `json:"network"`
			Recipient string           `json:"recipient"`
			Amount    config.BaseUnits `json:"amount"`
			MaxFee    config.BaseUnits `json:"max_fee"`
		} `json:"intent"`
	} `json:"confirms"`
	Resumes []struct {
		Name      string     `json:"name"`
		Resumed   bool       `json:"resumed"`
		MessageAt *time.Time `json:"message_at"`
		Now       time.Time  `json:"now"`
		Signs     bool       `json:"signs"`
	} `json:"resumes"`
}

func loadAgreedFixture(t *testing.T) agreedFixture {
	t.Helper()
	data, err := os.ReadFile("../config/testdata/agreed-transfer.json")
	if err != nil {
		t.Fatal(err)
	}
	var f agreedFixture
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Requests) == 0 || len(f.Confirms) == 0 || len(f.Resumes) == 0 {
		t.Fatal("the fixture has no cases")
	}
	return f
}

func TestAgreedFixtureRequests(t *testing.T) {
	f := loadAgreedFixture(t)
	for _, c := range f.Requests {
		asked := askedTransfer{kind: c.Asked.Kind, typed: c.Asked.RecipientInput, recipient: c.Asked.Recipient,
			amount: c.Asked.Amount, api: c.Asked.X402, cluster: c.Asked.Cluster}
		got, err := agreementFromReply(asked, f.Wallet, c.Reply, f.Now)
		if c.Record == nil {
			var refused *txcheck.RefusedError
			if !errors.As(err, &refused) {
				t.Errorf("%s: %+v, %v; want a refusal", c.Name, got, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		got.Version = config.AgreedVersion // set when it is saved
		if !reflect.DeepEqual(got, c.Record) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.Name, got, c.Record)
		}
	}
}

func TestAgreedFixtureConfirms(t *testing.T) {
	f := loadAgreedFixture(t)
	for _, c := range f.Confirms {
		stated := statedTransfer{to: c.Stated["to"], amount: c.Stated["amount"], fee: c.Stated["fee"], url: c.Stated["url"]}
		outcome := ""
		var intent *signingIntent
		a, err := findAgreement(c.Kind, c.Record, stated, f.Wallet)
		var missing *noAgreementError
		switch {
		case errors.As(err, &missing):
			outcome = "no_record"
		case err != nil:
			outcome = "invalid"
		default:
			if intent, err = a.intent(c.Confirm); err != nil {
				outcome = "mismatch"
				var refused *txcheck.RefusedError
				if !errors.As(err, &refused) {
					t.Errorf("%s: %v is not a refusal", c.Name, err)
				}
			}
		}
		if outcome != c.Refused {
			t.Errorf("%s: %q (%v), want %q", c.Name, outcome, err, c.Refused)
			continue
		}
		if c.Intent == nil {
			continue
		}
		want := signingIntent{network: c.Intent.Network, recipient: c.Intent.Recipient,
			amount: uint64(c.Intent.Amount), maxFee: uint64(c.Intent.MaxFee)}
		if *intent != want {
			t.Errorf("%s: intent %+v, want %+v", c.Name, *intent, want)
		}
	}
}

func TestAgreedFixtureResumes(t *testing.T) {
	t.Setenv(config.ConfigDirEnv, t.TempDir())
	for _, c := range loadAgreedFixture(t).Resumes {
		a := &agreement{record: &config.AgreedTransfer{MessageAt: c.MessageAt}}
		if got := a.checkMessageAge(map[string]interface{}{"resumed": c.Resumed}, c.Now); got != c.Signs {
			t.Errorf("%s: goes on = %v, want %v", c.Name, got, c.Signs)
		}
	}
	if (&agreement{}).checkMessageAge(map[string]interface{}{"resumed": true}, time.Now()) {
		t.Error("a resumed payment without a record goes on")
	}
}

// statedFlags are the --expect flags that describe the fake server's payment.
func statedFlags(kind string) []string {
	flags := []string{"--expect-to", payeeAddress.String(), "--expect-amount", "10.00"}
	if kind == "x402" {
		flags = append(flags, "--expect-url", fakePaidURL)
	}
	return flags
}

// Each confirm signs what was recorded, deletes the record of a payment that
// was sent, and refuses a server transaction that differs from it, even when
// the server's figures describe that transaction correctly.
func TestConfirmSignsOnlyTheAgreedTransfer(t *testing.T) {
	kinds := map[string]string{"pay": config.AgreedPayment, "withdraw": config.AgreedWithdrawal, "x402": config.AgreedX402}
	changes := map[string]func(*config.AgreedTransfer){
		"recipient": func(a *config.AgreedTransfer) { a.Recipient = testAddress("somebody else").String() },
		"amount":    func(a *config.AgreedTransfer) { a.Amount = 9_000_000 },
		"fee":       func(a *config.AgreedTransfer) { a.Fee = 100_000 },
		"network":   func(a *config.AgreedTransfer) { a.Network = "devnet" },
	}
	for _, c := range signingCommands {
		id := c.args[len(c.args)-1]
		for name, change := range changes {
			t.Run(c.name+" "+name, func(t *testing.T) {
				home, server := newSigningServer(t)
				agree(t, id, kinds[c.name], change)
				api := newFakeAPI(t, server.handle)
				out := checkError(t, home, api, c.args, "TRANSACTION_MISMATCH")
				if msg, _ := out["message"].(string); !strings.Contains(msg, "Nothing was signed") {
					t.Errorf("message = %q", msg)
				}
				if api.received("frost_sign_init") || api.received(c.complete) {
					t.Errorf("signing started: %v", api.called())
				}
			})
		}
	}

	for _, c := range submittingCommands {
		home, server := newSigningServer(t)
		api := newFakeAPI(t, server.handle)
		if run := runCLI(t, home, api.URL, nil, c.args...); run.exitCode != 0 || !server.signatureWasValid() {
			t.Fatalf("%s: exit %d\n%s", c.name, run.exitCode, run.stdout)
		}
		checkError(t, home, api, c.args, "NO_AGREED_TRANSFER", "--expect-to", c.check)
	}
}

// Without a record, confirm asks the agent, not the server, what was agreed,
// before the server prepares anything.
func TestConfirmWithoutARecord(t *testing.T) {
	for _, c := range signingCommands {
		id := c.args[len(c.args)-1]
		t.Run(c.name, func(t *testing.T) {
			home, server := newSigningServer(t)
			if err := config.DeleteAgreedTransfer(id); err != nil {
				t.Fatal(err)
			}
			api := newFakeAPI(t, server.handle)
			checkError(t, home, api, c.args, "NO_AGREED_TRANSFER", "botwallet "+strings.Join(c.args, " "), "--expect-to", "--expect-amount")
			if calls := api.called(); len(calls) != 0 {
				t.Errorf("the server was asked first: %v", calls)
			}

			wrong := append(append([]string{}, c.args...), statedFlags(c.name)...)
			wrong[len(c.args)+3] = "9.00"
			checkError(t, home, api, wrong, "TRANSACTION_MISMATCH", "--expect flags")
			if api.received("frost_sign_init") {
				t.Error("signing started for another amount than stated")
			}

			runCLI(t, home, api.URL, nil, append(append([]string{}, c.args...), statedFlags(c.name)...)...)
			if !server.signatureWasValid() {
				t.Errorf("the stated payment was not signed: %v", api.called())
			}
		})
	}
}

// pay and withdraw record what was asked for, and stop when the server's
// request is a different one.
func TestRequestsAreRecorded(t *testing.T) {
	for _, c := range []struct {
		name  string
		args  []string
		id    string
		reply map[string]interface{}
		kind  string
		typed string
	}{
		{"pay", []string{"pay", "@payee", "10.00"}, "tx-new", map[string]interface{}{"transaction_id": "tx-new"}, config.AgreedPayment, "@payee"},
		{"pay link", []string{"pay", "--paylink", "3F2A9C01BD"}, "tx-link", map[string]interface{}{"transaction_id": "tx-link"}, config.AgreedPayment, "3F2A9C01BD"},
		{"pay link URL", []string{"pay", "https://botwallet.co/pay/3F2A9C01BD"}, "tx-url", map[string]interface{}{"transaction_id": "tx-url"}, config.AgreedPayment, "https://botwallet.co/pay/3F2A9C01BD"},
		{"withdraw", []string{"withdraw", "10.00", payeeAddress.String(), "--reason", "rent"}, "wd-new", map[string]interface{}{"withdrawal_id": "wd-new"}, config.AgreedWithdrawal, payeeAddress.String()},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			w := addTestWallet(t, home, "main")
			c.reply["status"], c.reply["to_address"], c.reply["amount_usdc"], c.reply["fee_usdc"] = "awaiting_approval", payeeAddress.String(), 10.0, 0.1
			api := newFakeAPI(t, func(string, map[string]interface{}) (int, interface{}) { return apiOK(c.reply) })
			if run := runCLI(t, home, api.URL, nil, c.args...); run.exitCode != 0 {
				t.Fatalf("exit %d\n%s", run.exitCode, run.stdout)
			}
			got, err := config.LoadAgreedTransfer(c.id)
			if err != nil || got == nil {
				t.Fatalf("record = %v, %v", got, err)
			}
			if got.Kind != c.kind || got.Wallet != w.address || got.RecipientInput != c.typed ||
				got.Recipient != payeeAddress.String() || got.Amount != 10_000_000 || got.Fee != 100_000 {
				t.Errorf("record = %+v", got)
			}
		})
	}

	home := t.TempDir()
	addTestWallet(t, home, "main")
	id := "tx-other"
	api := newFakeAPI(t, func(string, map[string]interface{}) (int, interface{}) {
		return apiOK(map[string]interface{}{"transaction_id": id, "status": "pre_approved",
			"to_address": payeeAddress.String(), "amount_usdc": 100.0, "fee_usdc": 1.0})
	})
	checkError(t, home, api, []string{"pay", "@payee", "10.00"}, "REQUEST_MISMATCH", "botwallet pay cancel tx-other")
	if got, _ := config.LoadAgreedTransfer("tx-other"); got != nil {
		t.Errorf("a request that was not asked for was recorded: %+v", got)
	}

	// An id in another form stays out of the suggested command.
	id = "x; echo hi"
	out := checkError(t, home, api, []string{"pay", "@payee", "10.00"}, "REQUEST_MISMATCH", "Do not confirm it")
	if fix, _ := out["how_to_fix"].(string); strings.Contains(fix, "echo") || strings.Contains(fix, "pay cancel") {
		t.Errorf("how_to_fix = %q", fix)
	}
	if details, _ := out["details"].(map[string]interface{}); details["id"] != id {
		t.Errorf("details = %v, want the id", out["details"])
	}
}

func TestParseUSDCUnits(t *testing.T) {
	for in, want := range map[string]config.BaseUnits{"10": 10_000_000, "10.00": 10_000_000, "$1.5": 1_500_000, "0.0025": 2500, ".5": 500_000, "0": 0, "007": 7_000_000} {
		if got, err := parseUSDCUnits(in); err != nil || got != want {
			t.Errorf("parseUSDCUnits(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", ".", "-1", "1e3", "1,000", "0.0000001", "1.2.3", "+1", "99999999999999999999"} {
		if got, err := parseUSDCUnits(in); err == nil {
			t.Errorf("parseUSDCUnits(%q) = %d, want an error", in, got)
		}
	}
}

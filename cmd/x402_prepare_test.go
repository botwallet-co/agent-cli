package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/botwallet-co/agent-cli/api"
	"github.com/botwallet-co/agent-cli/config"
)

// The key of a probe is the one the MCP server makes for it: its test
// (tests/unit/x402/prepare.test.ts) expects the same keys for the same probes.
func TestX402ProbeKeyFormat(t *testing.T) {
	plain := api.X402PrepareRequest{URL: "https://api.example.com/data", Method: "GET", PayTo: "merchant-1", Amount: "10000",
		Asset: "usdc-1", Network: "solana-mainnet", Scheme: "exact"}
	find := plain
	find.URL, find.Method, find.Amount, find.Network = "https://api.example.com/find?a=1&b=<2>", "POST", "25000", "solana-devnet"
	headers := map[string]string{"X-Key": "k&1", "Accept": "text/html", "10": "ten", "9": "nine", "a": "lower"}
	body := "{\"q\":\"caf\u00e9 \u2028 \\ \U0001F600\"}\n\t\b\f\u0001\u007f"

	if got, want := x402ProbeKey("wallet-1", plain, map[string]string{}, ""), "x402-c6095ade4537b0fcff02d7ad6be9f7ac"; got != want {
		t.Errorf("plain request: %s, want %s", got, want)
	}
	if got, want := x402ProbeKey("wallet-1", find, headers, body), "x402-f5309e863bc74fdef3f43d2bdb29d300"; got != want {
		t.Errorf("headers and a body: %s, want %s", got, want)
	}
}

// A probe holds its price once, however often it is made, and says how to
// release it.
func TestX402ProbeTwiceUsesOnePayment(t *testing.T) {
	external := newPaidAPI(t)
	home := t.TempDir()
	addTestWallet(t, home, "main")

	// The server keeps one payment per key, like the real one.
	ids := map[string]string{}
	finished := map[string]bool{}
	var api *fakeAPI
	api = newFakeAPI(t, func(action string, req map[string]interface{}) (int, interface{}) {
		if action != "x402_prepare" {
			return apiOK(nil)
		}
		keys := api.keysOf(action)
		key := keys[len(keys)-1]
		id, known := ids[key]
		if !known {
			id = "fetch-" + string(rune('a'+len(ids)))
			ids[key] = id
		}
		status := "awaiting_approval"
		if finished[id] {
			status = "expired"
		}
		return apiOK(map[string]interface{}{"fetch_id": id, "status": status, "idempotent": known,
			"pay_to": req["pay_to"], "amount_usdc": 10.0, "fee_usdc": 0.1})
	})
	probe := func(args ...string) map[string]interface{} {
		t.Helper()
		run := runCLI(t, home, api.URL, external.env, append([]string{"x402", "fetch", "https://" + paidAPIHost + "/data"}, args...)...)
		if run.exitCode != 0 {
			t.Fatalf("exit %d\n%s", run.exitCode, run.stdout)
		}
		return run.json(t)
	}

	first := probe()
	if first["fetch_id"] != "fetch-a" || first["cancel_command"] != "botwallet pay cancel fetch-a" || first["wallet"] != "main" {
		t.Errorf("result = %v", first)
	}
	if note, _ := first["reserved_note"].(string); !strings.Contains(note, "spending limits") {
		t.Errorf("reserved_note = %q", note)
	}
	if req := api.requests("x402_prepare")[0]; req["network"] != "solana-mainnet" {
		t.Errorf("network sent = %v", req["network"])
	}
	if again := probe(); again["fetch_id"] != "fetch-a" {
		t.Errorf("the same probe again: %v", again["fetch_id"])
	}
	if keys := api.keysOf("x402_prepare"); len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Errorf("keys = %v, want the same one twice", keys)
	}
	if other := probe("--method", "POST", "--body", "{}"); other["fetch_id"] != "fetch-b" {
		t.Errorf("another request: %v, want its own payment", other["fetch_id"])
	}

	// Once finished, the next probe is a new payment, found again after that.
	finished["fetch-a"] = true
	if next := probe(); next["fetch_id"] != "fetch-c" || next["cancel_command"] != "botwallet pay cancel fetch-c" {
		t.Errorf("after it expired: %v", next)
	}
	calls := len(api.keysOf("x402_prepare"))
	if next := probe(); next["fetch_id"] != "fetch-c" {
		t.Errorf("the second payment's probe again: %v", next["fetch_id"])
	}
	if got := len(api.keysOf("x402_prepare")); got != calls+1 {
		t.Errorf("%d prepare calls, want 1", got-calls)
	}
}

// A key conflict can mean that the same probe is being prepared right now: asked
// again with that key, the server returns its payment. Only a key that conflicts
// twice, or whose payment is finished, is given up for another one.
func TestX402ProbeAfterAKeyConflict(t *testing.T) {
	external := newPaidAPI(t)
	for name, c := range map[string]struct {
		conflicts int
		status    string // of the payment the key has
		wantCalls int
	}{
		"being prepared":            {1, "awaiting_approval", 2},
		"being prepared, and ended": {1, "expired", 3},
		"used for something else":   {2, "", 3},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			addTestWallet(t, home, "main")
			var api *fakeAPI
			api = newFakeAPI(t, func(action string, req map[string]interface{}) (int, interface{}) {
				keys := api.keysOf(action)
				if len(keys) <= c.conflicts {
					return apiFail(409, "IDEMPOTENCY_KEY_CONFLICT", "This idempotency key was already used for another request.")
				}
				id, status, known := "fetch-new", "awaiting_approval", false
				if keys[len(keys)-1] == keys[0] {
					id, status, known = "fetch-first", c.status, true
				}
				return apiOK(map[string]interface{}{"fetch_id": id, "status": status, "idempotent": known,
					"pay_to": req["pay_to"], "amount_usdc": 10.0, "fee_usdc": 0.1})
			})
			run := runCLI(t, home, api.URL, external.env, "x402", "fetch", "https://"+paidAPIHost+"/data")
			if run.exitCode != 0 {
				t.Fatalf("exit %d\n%s", run.exitCode, run.stdout)
			}
			keys := api.keysOf("x402_prepare")
			if len(keys) != c.wantCalls || keys[0] == "" || keys[1] != keys[0] {
				t.Fatalf("keys = %v, want %d calls, the first two with the same key", keys, c.wantCalls)
			}
			want := "fetch-first"
			if c.wantCalls == 3 {
				want = "fetch-new"
				if !strings.HasPrefix(keys[2], keys[0]+"-") {
					t.Errorf("third key = %q, want %q and a suffix", keys[2], keys[0])
				}
			}
			if got := run.json(t)["fetch_id"]; got != want {
				t.Errorf("fetch_id = %v, want %s", got, want)
			}
		})
	}
}

// When the answer to a prepare is lost, the probe asks once more with the same
// key and gets the payment that was made, also when that key has a new suffix.
func TestX402ProbeAfterALostAnswer(t *testing.T) {
	external := newPaidAPI(t)
	for name, c := range map[string]struct {
		plainIsUsedUp bool
		lost          int // answers lost for the key that makes the payment
		wantCalls     int
	}{
		"first key":           {false, 1, 2},
		"key with a suffix":   {true, 1, 3},
		"no answer at all":    {false, 9, 2},
		"none for the suffix": {true, 9, 3},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			addTestWallet(t, home, "main")
			asked := map[string]int{}
			var api *fakeAPI
			api = newFakeAPI(t, func(action string, req map[string]interface{}) (int, interface{}) {
				keys := api.keysOf(action)
				key := keys[len(keys)-1]
				asked[key]++
				id, status, known := "fetch-new", "awaiting_approval", asked[key] > 1
				if c.plainIsUsedUp && key == keys[0] {
					id, status, known = "fetch-old", "completed", true
				} else if asked[key] <= c.lost {
					return 504, "upstream request timeout"
				}
				return apiOK(map[string]interface{}{"fetch_id": id, "status": status, "idempotent": known,
					"pay_to": req["pay_to"], "amount_usdc": 10.0, "fee_usdc": 0.1})
			})
			run := runCLI(t, home, api.URL, external.env, "x402", "fetch", "https://"+paidAPIHost+"/data")
			keys := api.keysOf("x402_prepare")
			if len(keys) != c.wantCalls || keys[0] == "" || keys[len(keys)-1] != keys[len(keys)-2] {
				t.Fatalf("keys = %v, want %d calls, the last two with the same key", keys, c.wantCalls)
			}
			if c.lost > 1 {
				if run.exitCode == 0 {
					t.Errorf("exit 0 without an answer\n%s", run.stdout)
				}
				return
			}
			if run.exitCode != 0 || run.json(t)["fetch_id"] != "fetch-new" {
				t.Fatalf("exit %d\n%s", run.exitCode, run.stdout)
			}
			record, err := config.LoadAgreedTransfer("fetch-new")
			if err != nil || record == nil || record.X402.IdempotencyKey != keys[len(keys)-1] {
				t.Errorf("record = %+v, %v, want key %s", record, err, keys[len(keys)-1])
			}
		})
	}
}

// A confirm can wait minutes for the paid answer, so its help says how long to
// leave it running.
func TestX402ConfirmHelpSaysHowLongToWait(t *testing.T) {
	for name, text := range map[string]string{"confirm": x402FetchConfirmCmd.Long, "docs": docsText()} {
		if words := strings.Join(strings.Fields(text), " "); !strings.Contains(words, "at least 4 minutes before you stop it") {
			t.Errorf("%s does not say how long the command can take", name)
		}
	}
}

// A confirm that stopped before signing leaves the payment pending: the same
// probe returns it while its record is here, and prepares a new one once the
// payment was handed to the API.
func TestX402ProbeOfAPendingPayment(t *testing.T) {
	external := newPaidAPI(t)
	home := t.TempDir()
	addTestWallet(t, home, "main")
	ids := map[string]string{}
	var api *fakeAPI
	api = newFakeAPI(t, func(action string, req map[string]interface{}) (int, interface{}) {
		keys := api.keysOf(action)
		key := keys[len(keys)-1]
		id, known := ids[key]
		status := "pending"
		if !known {
			id, status = "fetch-"+string(rune('a'+len(ids))), "pre_approved"
			ids[key] = id
		}
		return apiOK(map[string]interface{}{"fetch_id": id, "status": status, "idempotent": known,
			"pay_to": req["pay_to"], "amount_usdc": 10.0, "fee_usdc": 0.1})
	})
	probe := []string{"x402", "fetch", "https://" + paidAPIHost + "/data", "--method", "POST", "--body", "{}", "--header", "X-Api-Key: secret-value"}
	run := func(args ...string) cliRun {
		t.Helper()
		r := runCLI(t, home, api.URL, external.env, append(append([]string{}, probe...), args...)...)
		if r.exitCode != 0 {
			t.Fatalf("exit %d\n%s", r.exitCode, r.stdout)
		}
		return r
	}

	out := run().json(t)
	if note, _ := out["confirm_note"].(string); out["fetch_id"] != "fetch-a" || !strings.Contains(note, "--header") || !strings.Contains(note, "--body") {
		t.Errorf("result = %v", out)
	}
	record, err := config.LoadAgreedTransfer("fetch-a")
	if err != nil || record == nil || !record.X402.HadHeaders || !record.X402.HadBody {
		t.Fatalf("record = %+v, %v", record, err)
	}
	if data, _ := os.ReadFile(filepath.Join(home, "agreed", "fetch-a.json")); len(data) == 0 || strings.Contains(string(data), "secret-value") {
		t.Errorf("record file = %s", data)
	}
	at := time.Now().UTC().Truncate(time.Second)
	record.MessageAt = &at
	if err := config.SaveAgreedTransfer(*record); err != nil {
		t.Fatal(err)
	}

	out = run().json(t)
	if out["fetch_id"] != "fetch-a" || out["ready_to_confirm"] != true || out["cancel_command"] != "botwallet pay cancel fetch-a" ||
		out["confirm_command"] != "botwallet x402 fetch confirm fetch-a" {
		t.Errorf("pending with a record: %v", out)
	}
	if human := run("--human"); !strings.Contains(human.stdout, "x402 fetch confirm fetch-a") {
		t.Errorf("human output:\n%s", human.stdout)
	}
	if again, _ := config.LoadAgreedTransfer("fetch-a"); again == nil || again.MessageAt == nil || !again.MessageAt.Equal(at) {
		t.Errorf("the record lost when its transaction was made: %+v", again)
	}

	if err := config.DeleteAgreedTransfer("fetch-a"); err != nil {
		t.Fatal(err)
	}
	if out := run().json(t); out["fetch_id"] != "fetch-b" {
		t.Errorf("pending without a record: %v, want a new payment", out["fetch_id"])
	}
}

// A prepared payment that is not what the API asked for can be released.
func TestX402MismatchNamesTheCancelCommand(t *testing.T) {
	external := newPaidAPI(t)
	home := t.TempDir()
	addTestWallet(t, home, "main")
	api := newFakeAPI(t, func(_ string, req map[string]interface{}) (int, interface{}) {
		return apiOK(map[string]interface{}{"fetch_id": "fetch-a", "status": "pre_approved", "pay_to": req["pay_to"],
			"amount_usdc": 10.0, "fee_usdc": 5.0})
	})
	run := runCLI(t, home, api.URL, external.env, "x402", "fetch", "https://"+paidAPIHost+"/data")
	out := run.json(t)
	fix, _ := out["how_to_fix"].(string)
	if out["error"] != "REQUEST_MISMATCH" || !strings.Contains(fix, "botwallet pay cancel fetch-a") || strings.Contains(fix, "idempotency") {
		t.Errorf("exit %d\n%s", run.exitCode, run.stdout)
	}
}

func TestX402HelpSaysThePriceIsHeld(t *testing.T) {
	for name, text := range map[string]string{"x402": x402Cmd.Long + x402Cmd.Example, "fetch": x402FetchCmd.Long, "docs": docsText()} {
		lower := strings.ToLower(text)
		if !strings.Contains(lower, "limits until") || !strings.Contains(lower, "pay cancel") && !strings.Contains(lower, "cancel_command") {
			t.Errorf("%s does not say the price is held and how to release it", name)
		}
		if strings.Contains(lower, "no money is spent") || strings.Contains(lower, "window shopping") {
			t.Errorf("%s presents a probe as free of effects", name)
		}
	}
}

// The setup fee has its own ceiling, inside the one for the whole fee.
func TestSetupFeeCeiling(t *testing.T) {
	reply := func(setup float64) map[string]interface{} {
		return map[string]interface{}{"transaction_id": "tx-1", "to_address": payeeAddress.String(), "amount_usdc": 100.0,
			"fee_usdc": 0.2 + setup, "fee_breakdown": map[string]interface{}{"account_setup_fee_usdc": setup}}
	}
	asked := askedTransfer{kind: config.AgreedPayment, typed: "@payee", amount: 100_000_000}
	for setup, ok := range map[float64]bool{0.49: true, 0.50: true, 0.51: false, 0.80: false} {
		if _, err := agreementFromReply(asked, "", reply(setup), time.Now()); (err == nil) != ok {
			t.Errorf("setup fee %v at pay: %v", setup, err)
		}
		if err := checkSetupFee(config.BaseUnits(setup*1e6 + 0.5)); (err == nil) != ok {
			t.Errorf("checkSetupFee(%v) = %v", setup, err)
		}
	}
}

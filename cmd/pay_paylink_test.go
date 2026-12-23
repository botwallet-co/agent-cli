package cmd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/botwallet-co/agent-cli/config"
)

func TestPaylinkIDOrCode(t *testing.T) {
	const id = "7b0e4c55-2d1f-4a86-9c3e-51f0a8d2e694"
	for in, want := range map[string]string{
		id: id, "3f2a9c01bd": "3F2A9C01BD", " 3F2A9C01BD ": "3F2A9C01BD",
		"https://botwallet.co/pay/3f2a9c01bd":          "3F2A9C01BD",
		"https://botwallet.co/pay/3F2A9C01BD/?utm=x#a": "3F2A9C01BD",
		"https://botwallet.co/pay/" + id:               id,
	} {
		if got := paylinkIDOrCode(in); got != want {
			t.Errorf("paylinkIDOrCode(%q) = %q, want %q", in, got, want)
		}
	}
}

const paylinkRequestID = "7b0e4c55-2d1f-4a86-9c3e-51f0a8d2e694"

// created reports whether api was asked to create a payment. The lookup of a
// link is also called "pay", without the API key.
func created(api *fakeAPI) bool {
	return strings.HasPrefix(api.authOf("pay"), "Bearer ")
}

// splitPaylinkAPI answers the lookup of a link and its payment differently.
func splitPaylinkAPI(t *testing.T, shown, paid func() (int, interface{})) *fakeAPI {
	t.Helper()
	return newFakeAPI(t, func(action string, req map[string]interface{}) (int, interface{}) {
		if req["payment_request_id"] == nil {
			return shown()
		}
		return paid()
	})
}

func TestPaylinkIsComparedWithWhatWasGiven(t *testing.T) {
	link := func() (int, interface{}) {
		return apiOK(map[string]interface{}{"request_id": paylinkRequestID, "wallet_username": "payee", "amount": 10.0,
			"deposit_address": payeeAddress.String()})
	}
	pay := func() (int, interface{}) {
		return apiOK(map[string]interface{}{"transaction_id": "tx-new", "status": "pre_approved", "to": "payee",
			"to_address": payeeAddress.String(), "amount_usdc": 10.0, "fee_usdc": 0.1})
	}
	for _, c := range []struct {
		name string
		args []string
		want string // error code; "" when it is paid
	}{
		{"nothing given", []string{"--paylink", "3f2a9c01bd"}, ""},
		{"both equal", []string{"--paylink", "3F2A9C01BD", "@Payee", "10.00"}, ""},
		{"both equal, link as argument", []string{"https://botwallet.co/pay/3F2A9C01BD", "@payee", "$10"}, ""},
		{"address equal", []string{"--paylink", "3F2A9C01BD", payeeAddress.String()}, ""},
		{"amount only", []string{"--paylink", "3F2A9C01BD", "10"}, ""},
		{"max above", []string{"--paylink", "3F2A9C01BD", "--max", "25"}, ""},
		{"max equal", []string{"--paylink", "3F2A9C01BD", "--max", "10.00"}, ""},
		{"both different", []string{"--paylink", "3F2A9C01BD", "@shop", "5"}, "REQUEST_MISMATCH"},
		{"recipient different", []string{"--paylink", "3F2A9C01BD", "@shop"}, "REQUEST_MISMATCH"},
		{"address different", []string{"--paylink", "3F2A9C01BD", testAddress("shop").String()}, "REQUEST_MISMATCH"},
		{"amount different", []string{"--paylink", "3F2A9C01BD", "5"}, "REQUEST_MISMATCH"},
		{"max below", []string{"--paylink", "3F2A9C01BD", "--max", "9.99"}, "REQUEST_MISMATCH"},
		{"note", []string{"--paylink", "3F2A9C01BD", "--note", "x"}, "VALIDATION_ERROR"},
		{"reference", []string{"--paylink", "3F2A9C01BD", "--reference", "x"}, "VALIDATION_ERROR"},
		{"too many", []string{"--paylink", "3F2A9C01BD", "@payee", "10", "x"}, "VALIDATION_ERROR"},
		{"bad amount", []string{"--paylink", "3F2A9C01BD", "1e3x"}, "REQUEST_MISMATCH"}, // read as a username
		{"negative-looking amount", []string{"--paylink", "3F2A9C01BD", "10.001"}, "VALIDATION_ERROR"},
		{"max without a link", []string{"@payee", "10", "--max", "10"}, "VALIDATION_ERROR"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			addTestWallet(t, home, "main")
			api := splitPaylinkAPI(t, link, pay)
			args := append([]string{"pay"}, c.args...)
			if c.want != "" {
				checkError(t, home, api, args, c.want)
				if created(api) {
					t.Error("a payment was created")
				}
				return
			}
			run := runCLI(t, home, api.URL, nil, args...)
			if run.exitCode != 0 {
				t.Fatalf("exit %d\n%s", run.exitCode, run.stdout)
			}
			if out := run.json(t); out["wallet"] != "main" {
				t.Errorf("wallet = %v, want main", out["wallet"])
			}
			reqs := api.requests("pay")
			if last := reqs[len(reqs)-1]; last["payment_request_id"] != paylinkRequestID {
				t.Errorf("paid %v, want the request the link was compared with", last)
			}
			if got, err := config.LoadAgreedTransfer("tx-new"); err != nil || got == nil || got.Amount != 10_000_000 {
				t.Errorf("record = %+v, %v", got, err)
			}
		})
	}
}

// The payment the server creates is compared too: the link may have changed. A
// link that can't be looked up is paid only when nothing was said about it.
func TestPaylinkPaymentIsComparedToo(t *testing.T) {
	home := t.TempDir()
	addTestWallet(t, home, "main")
	paid := func() (int, interface{}) {
		return apiOK(map[string]interface{}{"transaction_id": "tx-new", "status": "pre_approved", "to": "payee",
			"to_address": payeeAddress.String(), "amount_usdc": 10.0, "fee_usdc": 0.1})
	}
	down := splitPaylinkAPI(t, func() (int, interface{}) { return apiFail(http.StatusInternalServerError, "INTERNAL_ERROR", "down") }, paid)
	for _, args := range [][]string{{"@shop"}, {"@payee", "10"}, {payeeAddress.String()}, {"5"}, {"--max", "9"}} {
		out := checkError(t, home, down, append([]string{"pay", "--paylink", "3F2A9C01BD"}, args...), "PAYLINK_NOT_CHECKED", "again in a moment")
		if msg, _ := out["message"].(string); !strings.Contains(msg, "Nothing was created or paid") {
			t.Errorf("%v: message = %q", args, msg)
		}
	}
	if created(down) {
		t.Error("a payment was created for a link that could not be checked")
	}
	if run := runCLI(t, home, down.URL, nil, "pay", "--paylink", "3F2A9C01BD"); run.exitCode != 0 || !created(down) {
		t.Errorf("nothing said about the link: exit %d\n%s", run.exitCode, run.stdout)
	}

	// The link named what the agent expects, and the payment does not.
	changed := splitPaylinkAPI(t, func() (int, interface{}) {
		return apiOK(map[string]interface{}{"request_id": paylinkRequestID, "wallet_username": "shop", "amount": 5.0})
	}, paid)
	for _, args := range [][]string{{"@shop"}, {"5"}, {"--max", "9"}} {
		checkError(t, home, changed, append([]string{"pay", "--paylink", "3F2A9C01BD"}, args...), "REQUEST_MISMATCH", "botwallet pay cancel tx-new")
	}

	unknown := splitPaylinkAPI(t, func() (int, interface{}) { return apiFail(http.StatusNotFound, "NOT_FOUND", "Payment link not found") }, paid)
	checkError(t, home, unknown, []string{"pay", "--paylink", "3F2A9C01BD"}, "NOT_FOUND")
	if created(unknown) {
		t.Error("a payment was created for an unknown link")
	}
}

package cmd

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/x402"
)

// A paid call from start to end: probe, record, confirm, paid request. The
// API is a local TLS server behind a local proxy, so the CLI uses its real
// clients, with their certificate and address checks.

// paidAPIHost is in the certificate of httptest's TLS servers. The proxy
// takes every connection to it, so nothing reaches the real host.
const paidAPIHost = "example.com"

// paidAPI is an API that costs 10 USDC a call and answers paid calls by path.
type paidAPI struct {
	env []string // for runCLI

	mu       sync.Mutex
	payments []string // X-PAYMENT of each paid call, in order
	paths    []string // path of each paid call
}

// bigBody is longer than the CLI reads.
const bigBody = x402.MaxResponseBody + 1000

func newPaidAPI(t *testing.T) *paidAPI {
	t.Helper()
	p := &paidAPI{}
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payment := r.Header.Get("X-Payment")
		if payment == "" && r.URL.Path == "/to-raw-query" {
			w.Header().Set("Location", "/data?city=Zürich") // as sent: http.Redirect would encode it
			w.WriteHeader(http.StatusFound)
			return
		}
		if payment == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusPaymentRequired)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"x402Version": 1, "accepts": []interface{}{
				map[string]interface{}{"scheme": "exact", "network": "solana", "maxAmountRequired": "10000000",
					"payTo": payeeAddress.String(), "asset": usdcMint.String(), "maxTimeoutSeconds": 60},
			}})
			return
		}
		p.mu.Lock()
		p.payments = append(p.payments, payment)
		p.paths = append(p.paths, r.URL.Path)
		p.mu.Unlock()

		switch r.URL.Path {
		case "/silent":
			panic(http.ErrAbortHandler) // closes the connection without an answer
		case "/data":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Payment-Response", base64.StdEncoding.EncodeToString(
				[]byte(`{"success":true,"transaction":"5VER","network":"solana","payer":"7xKX"}`)))
			_, _ = io.WriteString(w, `{"temp":20}`)
		case "/broken":
			http.Error(w, "no data today", http.StatusInternalServerError)
		case "/moved":
			http.Redirect(w, r, "/data", http.StatusFound)
		case "/big":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, strings.Repeat("x", bigBody))
		}
	}))
	t.Cleanup(api.Close)

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != paidAPIHost+":443" {
			http.Error(w, "unexpected "+r.Method+" "+r.Host, http.StatusBadGateway)
			return
		}
		target, err := net.Dial("tcp", api.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer target.Close()
		w.WriteHeader(http.StatusOK)
		client, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		go func() {
			_, _ = io.Copy(target, buffered) // it may already hold the client's first bytes
			_ = target.Close()
		}()
		_, _ = io.Copy(client, target)
	}))
	t.Cleanup(proxy.Close)

	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	p.env = []string{
		"HTTPS_PROXY=" + proxy.URL, "https_proxy=" + proxy.URL, "NO_PROXY=", "no_proxy=",
		"BW_TEST_CA=" + ca, "GODEBUG=x509usefallbackroots=1", // see TestHelperCLI
	}
	return p
}

func TestX402PaidCall(t *testing.T) {
	external := newPaidAPI(t)
	for _, c := range []struct {
		path     string
		exitCode int
		status   float64
		check    func(t *testing.T, out map[string]interface{})
	}{
		{"/data", 0, 200, func(t *testing.T, out map[string]interface{}) {
			if data, _ := out["response"].(map[string]interface{}); data["temp"] != 20.0 {
				t.Errorf("response = %v", out["response"])
			}
			if receipt, _ := out["payment_response"].(map[string]interface{}); receipt["transaction"] != "5VER" {
				t.Errorf("payment_response = %v", out["payment_response"])
			}
			if out["truncated"] != nil {
				t.Error("a whole answer is marked as truncated")
			}
		}},
		{"/broken", 1, 500, func(t *testing.T, out map[string]interface{}) {
			if body, _ := out["response_body"].(string); !strings.Contains(body, "no data today") {
				t.Errorf("response_body = %q", body)
			}
		}},
		{"/moved", 1, 302, func(t *testing.T, out map[string]interface{}) {
			if out["location"] != "/data" {
				t.Errorf("location = %v", out["location"])
			}
		}},
		{"/big", 0, 200, func(t *testing.T, out map[string]interface{}) {
			if out["truncated"] != true || out["truncated_after_bytes"] != float64(x402.MaxResponseBody) {
				t.Errorf("truncated = %v after %v", out["truncated"], out["truncated_after_bytes"])
			}
		}},
	} {
		t.Run(strings.TrimPrefix(c.path, "/"), func(t *testing.T) {
			url := "https://" + paidAPIHost + c.path
			home, server := newSigningServer(t)
			server.confirm["url"] = url
			botwallet := newFakeAPI(t, func(action string, req map[string]interface{}) (int, interface{}) {
				switch action {
				case "x402_prepare":
					return apiOK(map[string]interface{}{"fetch_id": "fetch-new", "status": "pre_approved",
						"pay_to": req["pay_to"], "amount_usdc": 10.0, "fee_usdc": 0.25})
				case "x402_settle":
					return apiOK(map[string]interface{}{"amount_usdc": 10.0})
				}
				return server.handle(action, req)
			})

			// Probe: the record holds what the API itself asked for.
			if run := runCLI(t, home, botwallet.URL, external.env, "x402", "fetch", url); run.exitCode != 0 {
				t.Fatalf("probe: exit %d\n%s%s", run.exitCode, run.stdout, run.stderr)
			}
			record, err := config.LoadAgreedTransfer("fetch-new")
			if err != nil || record == nil {
				t.Fatalf("record = %v, %v", record, err)
			}
			if record.Kind != config.AgreedX402 || record.Recipient != payeeAddress.String() || record.Amount != 10_000_000 ||
				record.Fee != 250_000 || *record.X402 != (config.AgreedAPI{URL: url, Method: "GET", Network: "solana", IdempotencyKey: botwallet.keysOf("x402_prepare")[0], MaxTimeoutSeconds: 60}) {
				t.Errorf("record = %+v, API %+v", record, record.X402)
			}

			// Confirm: one paid request, in the x402 version 1 form.
			before := len(external.payments)
			run := runCLI(t, home, botwallet.URL, external.env, "x402", "fetch", "confirm", "fetch-new")
			if run.exitCode != c.exitCode {
				t.Fatalf("confirm: exit %d, want %d\n%.2000s%s", run.exitCode, c.exitCode, run.stdout, run.stderr)
			}
			if !server.signatureWasValid() {
				t.Error("Key 1 did not sign")
			}
			external.mu.Lock()
			payments, paths := external.payments[before:], external.paths[before:]
			external.mu.Unlock()
			if len(payments) != 1 || paths[0] != c.path {
				t.Fatalf("paid requests went to %v, want one to %s", paths, c.path)
			}
			raw, _ := base64.StdEncoding.DecodeString(payments[0])
			if want := `{"x402Version":1,"scheme":"exact","network":"solana","payload":{"transaction":"dGVzdA=="}}`; string(raw) != want {
				t.Errorf("X-PAYMENT = %s\nwant %s", raw, want)
			}

			out := run.json(t)
			if c.exitCode != 0 {
				if out["error"] != "X402_PAID_ERROR" {
					t.Errorf("error = %v", out["error"])
				}
				out, _ = out["details"].(map[string]interface{})
			}
			if out["response_status"] != c.status {
				t.Errorf("response_status = %v, want %v", out["response_status"], c.status)
			}
			c.check(t, out)

			settled := botwallet.requests("x402_settle")
			if len(settled) != 1 || settled[0]["success"] != (c.exitCode == 0) {
				t.Errorf("x402_settle = %v", settled)
			}
			if left, err := config.LoadAgreedTransfer("fetch-new"); err != nil || left != nil {
				t.Errorf("the record is still there: %+v, %v", left, err)
			}
		})
	}
}

// When no answer comes to the paid request, the payment may still be
// collected: the command says where to see that before paying again.
func TestX402PaidCallWithoutAnAnswer(t *testing.T) {
	external := newPaidAPI(t)
	url := "https://" + paidAPIHost + "/silent"
	home, server := newSigningServer(t)
	server.confirm["url"] = url
	botwallet := newFakeAPI(t, func(action string, req map[string]interface{}) (int, interface{}) {
		switch action {
		case "x402_prepare":
			return apiOK(map[string]interface{}{"fetch_id": "fetch-new", "status": "pre_approved",
				"pay_to": req["pay_to"], "amount_usdc": 10.0, "fee_usdc": 0.25})
		case "x402_settle":
			return apiOK(nil)
		}
		return server.handle(action, req)
	})
	if run := runCLI(t, home, botwallet.URL, external.env, "x402", "fetch", url); run.exitCode != 0 {
		t.Fatalf("probe: exit %d\n%s%s", run.exitCode, run.stdout, run.stderr)
	}
	run := runCLI(t, home, botwallet.URL, external.env, "x402", "fetch", "confirm", "fetch-new")
	out := run.json(t)
	if run.exitCode == 0 || out["error"] != "X402_FETCH_FAILED" {
		t.Fatalf("exit %d, %v; want X402_FETCH_FAILED", run.exitCode, out)
	}
	fix, _ := out["how_to_fix"].(string)
	for _, want := range []string{"pays again", "botwallet history --type out", "pending", "wait a few minutes, until it shows completed (it was paid) or failed (no money moved)"} {
		if !strings.Contains(fix, want) {
			t.Errorf("how_to_fix = %q, want it to contain %q", fix, want)
		}
	}
}

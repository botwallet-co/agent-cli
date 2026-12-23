package cmd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/botwallet-co/agent-cli/config"
)

// An API Botwallet would pay over plain HTTP is refused when it is probed:
// nothing is prepared, so the owner is never asked to approve a payment
// that could not be sent. The URL checked is the one that asked for
// payment, after redirects.
func TestX402ProbeOfAnHTTPAPIPreparesNothing(t *testing.T) {
	external := fakeExternalAPI(t)
	proxy := []string{"HTTP_PROXY=" + external.URL, "http_proxy=" + external.URL, "NO_PROXY=", "no_proxy="}
	for _, path := range []string{"/paid", "/moved"} {
		home := t.TempDir()
		addTestWallet(t, home, "main")
		api := newFakeAPI(t, func(action string, req map[string]interface{}) (int, interface{}) {
			return apiOK(map[string]interface{}{"fetch_id": "f-1", "status": "pre_approved"})
		})

		run := runCLI(t, home, api.URL, proxy, "x402", "fetch", "http://api.example.test"+path)
		out := run.json(t)
		if run.exitCode == 0 || out["error"] != "VALIDATION_ERROR" {
			t.Fatalf("%s: exit %d, %v; want VALIDATION_ERROR", path, run.exitCode, out)
		}
		if msg, _ := out["message"].(string); !strings.Contains(msg, "HTTPS") || !strings.Contains(msg, "Nothing was prepared or paid") {
			t.Errorf("%s: message = %q", path, msg)
		}
		if details, _ := out["details"].(map[string]interface{}); details["url"] != "http://api.example.test/paid" {
			t.Errorf("%s: details = %v, want the URL that asked for payment", path, out["details"])
		}
		if calls := api.called(); len(calls) != 0 {
			t.Errorf("%s: Botwallet API was called: %v", path, calls)
		}
	}
}

// A request for payment from another host than the one probed prepares
// nothing. The headers passed to x402 fetch confirm are meant for the
// probed host, and the probe kept Authorization from the other one, so the
// agent has to probe that URL itself. The message names that URL.
func TestX402ProbeAnsweredByAnotherHostPreparesNothing(t *testing.T) {
	external := fakeExternalAPI(t)
	proxy := []string{"HTTP_PROXY=" + external.URL, "http_proxy=" + external.URL, "NO_PROXY=", "no_proxy="}
	home := t.TempDir()
	addTestWallet(t, home, "main")
	api := newFakeAPI(t, func(action string, req map[string]interface{}) (int, interface{}) {
		return apiOK(map[string]interface{}{"fetch_id": "f-1", "status": "pre_approved"})
	})

	run := runCLI(t, home, api.URL, proxy, "x402", "fetch", "http://api.example.test/elsewhere",
		"--header", "Authorization: Bearer for-api-example-test")
	out := run.json(t)
	if run.exitCode == 0 || out["error"] != "VALIDATION_ERROR" {
		t.Fatalf("exit %d, %v; want VALIDATION_ERROR", run.exitCode, out)
	}
	msg, _ := out["message"].(string)
	for _, want := range []string{"api.example.test redirected to another host, pay.other.test (http://pay.other.test/paid)", "Nothing was prepared or paid"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message = %q, want it to contain %q", msg, want)
		}
	}
	if details, _ := out["details"].(map[string]interface{}); details["url"] != "http://pay.other.test/paid" {
		t.Errorf("details = %v, want the URL that asked for payment", out["details"])
	}
	if calls := api.called(); len(calls) != 0 {
		t.Errorf("Botwallet API was called: %v", calls)
	}
}

// A URL with a space or a character outside ASCII is encoded before the probe:
// the payment on the server, its key and the record all have the encoded URL,
// and the encoded URL given another time is the same probe. A confirm that
// states the URL as it was typed means the same one.
func TestX402URLIsEncoded(t *testing.T) {
	external := newPaidAPI(t)
	const typed, encoded = "https://" + paidAPIHost + "/data?q=new york&city=Zürich",
		"https://" + paidAPIHost + "/data?q=new%20york&city=Z%C3%BCrich"
	home, server := newSigningServer(t)
	server.confirm["url"] = encoded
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
	for _, url := range []string{typed, encoded} {
		if run := runCLI(t, home, botwallet.URL, external.env, "x402", "fetch", url); run.exitCode != 0 {
			t.Fatalf("%s: exit %d\n%s%s", url, run.exitCode, run.stdout, run.stderr)
		}
	}
	for _, req := range botwallet.requests("x402_prepare") {
		if req["url"] != encoded {
			t.Errorf("x402_prepare got %v, want %s", req["url"], encoded)
		}
	}
	if keys := botwallet.keysOf("x402_prepare"); len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Errorf("keys = %v, want the same one twice", keys)
	}
	record, err := config.LoadAgreedTransfer("fetch-new")
	if err != nil || record == nil || record.X402.URL != encoded {
		t.Fatalf("record = %+v, %v", record, err)
	}

	run := runCLI(t, home, botwallet.URL, external.env, "x402", "fetch", "confirm", "fetch-new", "--expect-url", typed)
	if run.exitCode != 0 || len(external.payments) != 1 {
		t.Errorf("confirm: exit %d, %d paid requests\n%s%s", run.exitCode, len(external.payments), run.stdout, run.stderr)
	}
}

// Without a redirect the payment has the URL as it was given, also where Go
// writes a path in another way: the MCP server prepares the same one.
func TestX402PreparesTheURLAsGiven(t *testing.T) {
	external := newPaidAPI(t)
	home := t.TempDir()
	addTestWallet(t, home, "main")
	botwallet := newFakeAPI(t, func(_ string, req map[string]interface{}) (int, interface{}) {
		return apiOK(map[string]interface{}{"fetch_id": "f-1", "status": "pre_approved",
			"pay_to": req["pay_to"], "amount_usdc": 10.0, "fee_usdc": 0.25})
	})
	paths := []string{"/a|b", "/{id}/x", "/a%2Fb|c", "/data?q=1#"}
	for _, path := range paths {
		// The line break is not part of the URL
		run := runCLI(t, home, botwallet.URL, external.env, "x402", "fetch", "https://"+paidAPIHost+path+"\n")
		if run.exitCode != 0 {
			t.Fatalf("%s: exit %d\n%s%s", path, run.exitCode, run.stdout, run.stderr)
		}
	}
	for i, req := range botwallet.requests("x402_prepare") {
		if want := "https://" + paidAPIHost + paths[i]; req["url"] != want {
			t.Errorf("x402_prepare got %v, want %s", req["url"], want)
		}
	}
}

// The URL a redirect leads to is encoded as well.
func TestX402RedirectURLIsEncoded(t *testing.T) {
	external := newPaidAPI(t)
	home := t.TempDir()
	addTestWallet(t, home, "main")
	botwallet := newFakeAPI(t, func(_ string, req map[string]interface{}) (int, interface{}) {
		return apiOK(map[string]interface{}{"fetch_id": "f-1", "status": "pre_approved",
			"pay_to": req["pay_to"], "amount_usdc": 10.0, "fee_usdc": 0.25})
	})
	run := runCLI(t, home, botwallet.URL, external.env, "x402", "fetch", "https://"+paidAPIHost+"/to-raw-query")
	if run.exitCode != 0 {
		t.Fatalf("exit %d\n%s%s", run.exitCode, run.stdout, run.stderr)
	}
	if got, want := botwallet.requests("x402_prepare")[0]["url"], "https://"+paidAPIHost+"/data?city=Z%C3%BCrich"; got != want {
		t.Errorf("x402_prepare got %v, want %s", got, want)
	}
}

// The help says when a probe is a new payment, and what to do when the API
// gives no answer to a paid request.
func TestX402HelpSaysWhatAProbeAndAMissingAnswerMean(t *testing.T) {
	has := func(name, text string, wants ...string) {
		t.Helper()
		words := strings.Join(strings.Fields(text), " ")
		for _, want := range wants {
			if !strings.Contains(words, want) {
				t.Errorf("%s does not say %q", name, want)
			}
		}
	}
	const again = "after it was paid, cancelled or has expired, a probe starts a new payment"
	has("x402 fetch", x402FetchCmd.Long, "While it is open, the same probe returns", again)
	has("docs", docsText(), "While it is open, the same probe returns the same fetch_id", again,
		"X402_FETCH_FAILED", "wait a few minutes, until it shows completed (it was paid) or failed (no money moved)")
}

// A --header that is not "Name: value" stops x402 fetch and fetch confirm
// before anything is sent, instead of being dropped from the request.
func TestX402MalformedHeaderStopsEarly(t *testing.T) {
	// Stands in for the API (through HTTP_PROXY) and records any request.
	external := newFakeAPI(t, func(string, map[string]interface{}) (int, interface{}) {
		return http.StatusOK, "ok"
	})
	proxy := []string{"HTTP_PROXY=" + external.URL, "http_proxy=" + external.URL, "NO_PROXY=", "no_proxy="}

	for _, args := range [][]string{
		{"x402", "fetch", "http://api.example.test/free", "--header", "Accept application/json"},
		{"x402", "fetch", "http://api.example.test/free", "--header", ": no name"},
		{"x402", "fetch", "confirm", "fetch-1", "--header", "X-Api-Key"},
	} {
		home, server := newSigningServer(t)
		api := newFakeAPI(t, server.handle)
		run := runCLI(t, home, api.URL, proxy, args...)
		out := run.json(t)
		if code := out["error"]; run.exitCode == 0 || code != "VALIDATION_ERROR" {
			t.Errorf("%v: exit %d, error = %v, want VALIDATION_ERROR", args, run.exitCode, code)
		}
		if msg, _ := out["message"].(string); !strings.Contains(msg, "This command signed and paid nothing") {
			t.Errorf("%v: message = %q", args, msg)
		}
		if calls := api.called(); len(calls) != 0 {
			t.Errorf("%v: Botwallet API was called: %v", args, calls)
		}
	}
	if calls := external.called(); len(calls) != 0 {
		t.Errorf("%d requests went out to the API", len(calls))
	}
}

// A confirm without the headers or body the probe sent stops before the server
// is asked. A record that says nothing about them asks for nothing.
func TestX402ConfirmNeedsWhatTheProbeSent(t *testing.T) {
	header, body := []string{"--header", "X-Api-Key: k"}, []string{"--body", "{}"}
	for _, c := range []struct {
		name                string
		hadHeaders, hadBody bool
		flags               []string
		want                string // error code; "" when it goes on to the server
		fix                 []string
	}{
		{"no headers", true, false, nil, "HEADERS_NEEDED", []string{`fetch-1 --header "<Name: value>"'`}},
		{"no body", false, true, header, "BODY_NEEDED", []string{"fetch-1 --body '<body>'"}},
		{"neither", true, true, nil, "HEADERS_NEEDED", []string{"--header", "--body"}},
		{"only the body", true, true, body, "HEADERS_NEEDED", []string{"--header"}},
		{"both", true, true, append(append([]string{}, header...), body...), "", nil},
		{"an empty body on purpose", false, true, []string{"--body", ""}, "", nil},
		{"an older record", false, false, nil, "", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, server := newSigningServer(t)
			agree(t, "fetch-1", config.AgreedX402, func(a *config.AgreedTransfer) {
				a.X402.HadHeaders, a.X402.HadBody = c.hadHeaders, c.hadBody
			})
			api := newFakeAPI(t, replyTo(server, "x402_confirm", http.StatusBadRequest,
				map[string]interface{}{"success": false, "error": map[string]interface{}{"code": "TRANSACTION_EXPIRED", "message": "stop here"}}))
			args := append([]string{"x402", "fetch", "confirm", "fetch-1"}, c.flags...)
			if c.want == "" {
				checkError(t, home, api, args, "TRANSACTION_EXPIRED")
				return
			}
			out := checkError(t, home, api, args, c.want, c.fix...)
			if msg, _ := out["message"].(string); !strings.Contains(msg, "Nothing was signed or paid") {
				t.Errorf("message = %q", msg)
			}
			if calls := api.called(); len(calls) != 0 {
				t.Errorf("Botwallet API was called: %v", calls)
			}
		})
	}
}

// A paid request the CLI cannot send must be refused before Key 1 signs:
// x402_settle would otherwise record it as a failed call and Botwallet
// would deduct its price, although nothing left this machine.
func TestX402ConfirmRefusesUnsendableRequestsBeforeSigning(t *testing.T) {
	cases := []struct {
		name  string
		url   string
		flags []string
		want  string
	}{
		{"plain http", "http://api.example.test/paid", nil, "HTTPS"},
		{"private address", "https://10.0.0.7/paid", nil, "private"},
		{"bad header name", "https://api.example.test/paid", []string{"--header", "Bad Header: v"}, "header name"},
		{"bad method", "https://api.example.test/paid", []string{"--method", "GE T"}, "method"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home, server := newSigningServer(t)
			server.confirm["url"] = c.url
			agree(t, "fetch-1", config.AgreedX402, func(a *config.AgreedTransfer) { a.X402.URL = c.url })
			api := newFakeAPI(t, server.handle)

			args := append([]string{"x402", "fetch", "confirm", "fetch-1"}, c.flags...)
			out := checkError(t, home, api, args, "VALIDATION_ERROR", "botwallet x402 fetch confirm fetch-1", "public HTTPS address")
			if msg, _ := out["message"].(string); !strings.Contains(msg, c.want) || !strings.Contains(msg, "Nothing was signed or paid") {
				t.Errorf("message = %q, want it to name %q and say nothing was paid", msg, c.want)
			}
			if details, _ := out["details"].(map[string]interface{}); details["fetch_id"] != "fetch-1" {
				t.Errorf("details = %v, want the fetch_id", out["details"])
			}
			for _, action := range []string{"frost_sign_init", "x402_sign_complete", "x402_settle"} {
				if api.received(action) {
					t.Errorf("%s was called for a request that cannot be sent: %v", action, api.called())
				}
			}
		})
	}
}

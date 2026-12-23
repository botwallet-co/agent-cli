package x402

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/botwallet-co/agent-cli/solana"
)

// referenceHeader is an X-PAYMENT value in the form the x402 v1 reference
// client writes for an SVM payment: base64 of
// {"x402Version":1,"scheme":"exact","network":"solana","payload":{"transaction":"AQID"}}
const referenceHeader = "eyJ4NDAyVmVyc2lvbiI6MSwic2NoZW1lIjoiZXhhY3QiLCJuZXR3b3JrIjoic29sYW5hIiwicGF5bG9hZCI6eyJ0cmFuc2FjdGlvbiI6IkFRSUQifX0="

func TestXPaymentHeaderIsTheReferenceForm(t *testing.T) {
	for _, network := range []string{"solana", ""} {
		got, err := BuildXPaymentHeader("AQID", network)
		if err != nil || got != referenceHeader {
			decoded, _ := base64.StdEncoding.DecodeString(got)
			t.Errorf("network %q: %s (%v)", network, decoded, err)
		}
	}
	got, _ := BuildXPaymentHeader("AQID", "solana-devnet")
	if decoded, _ := base64.StdEncoding.DecodeString(got); !strings.Contains(string(decoded), `"network":"solana-devnet"`) {
		t.Errorf("header = %s, want the offer's network name", decoded)
	}
}

func TestParsePaymentResponse(t *testing.T) {
	header := func(v string) http.Header { return http.Header{"X-Payment-Response": {v}} }
	const body = `{"success":true,"transaction":"5VER","network":"solana","payer":"7xKX"}`
	for _, v := range []string{base64.StdEncoding.EncodeToString([]byte(body)), base64.RawStdEncoding.EncodeToString([]byte(body))} {
		got := ParsePaymentResponse(header(v))
		if got == nil || *got != (PaymentResponse{Success: true, Transaction: "5VER", Network: "solana", Payer: "7xKX"}) {
			t.Errorf("ParsePaymentResponse(%s) = %+v", v, got)
		}
	}
	for _, v := range []string{"", "not base64!", base64.StdEncoding.EncodeToString([]byte("text"))} {
		if got := ParsePaymentResponse(header(v)); got != nil {
			t.Errorf("ParsePaymentResponse(%q) = %+v, want nil", v, got)
		}
	}
}

func TestOffersBotwalletCannotPay(t *testing.T) {
	usdc := func(network, mint string, extra map[string]interface{}) PaymentOption {
		return PaymentOption{Scheme: "exact", Network: network, Asset: mint, MaxAmountRequired: "10000", Extra: extra}
	}
	mainnet := usdc("solana", solana.USDCMintMainnet, nil)
	devnetMint, _ := solana.USDCMint(solana.ClusterDevnet)
	devnet := usdc("solana-devnet", devnetMint, nil)
	sponsored := usdc("solana", solana.USDCMintMainnet, map[string]interface{}{"feePayer": "CKPK"})

	for _, c := range []struct {
		name    string
		pr      PaymentRequired
		cluster string
		payable bool
		why     string
	}{
		{"mainnet", PaymentRequired{Version: 1, Accepts: []PaymentOption{mainnet}}, solana.ClusterMainnet, true, ""},
		{"devnet from a mainnet wallet", PaymentRequired{Version: 1, Accepts: []PaymentOption{devnet}}, solana.ClusterMainnet, false, "Solana devnet"},
		{"devnet listed first", PaymentRequired{Version: 1, Accepts: []PaymentOption{devnet, mainnet}}, solana.ClusterMainnet, true, ""},
		{"cluster not known", PaymentRequired{Version: 1, Accepts: []PaymentOption{devnet}}, "", true, ""},
		{"its own fee payer", PaymentRequired{Version: 1, Accepts: []PaymentOption{sponsored}}, solana.ClusterMainnet, false, "extra.feePayer"},
		{"version 2", PaymentRequired{Version: 2, Accepts: []PaymentOption{mainnet}}, solana.ClusterMainnet, false, "version 2"},
		{"another chain", PaymentRequired{Version: 1, Accepts: []PaymentOption{{Scheme: "exact", Network: "base", Asset: "0x8"}}}, solana.ClusterMainnet, false, "USDC on Solana only"},
	} {
		opt := FindSolanaOption(&c.pr, c.cluster)
		if (opt != nil) != c.payable {
			t.Errorf("%s: option %+v, want payable = %v", c.name, opt, c.payable)
			continue
		}
		if opt != nil {
			if c.cluster != "" && opt.Cluster() != c.cluster {
				t.Errorf("%s: chose %s", c.name, opt.Network)
			}
			continue
		}
		if why := WhyNotPayable(&c.pr, c.cluster); !strings.Contains(why, c.why) {
			t.Errorf("%s: reason %q, want %q in it", c.name, why, c.why)
		}
	}
}

// The address is checked when connecting, after the name was resolved.
// localhost stands in for a public name that points to a private address.
func TestConnectionsToPrivateAddressesAreRefused(t *testing.T) {
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	reached := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	client := &http.Client{Transport: publicTransport()}
	resp, err := client.Get("http://localhost:" + u.Port() + "/")
	if err == nil {
		resp.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "private/internal IP address") || reached {
		t.Errorf("error = %v, reached = %v; want a refusal before anything is sent", err, reached)
	}

	for addr, allowed := range map[string]bool{
		"93.184.215.14:443": true, "[2606:4700::1111]:443": true,
		"10.0.0.1:443": false, "169.254.169.254:80": false, "127.0.0.1:80": false,
		"[::1]:443": false, "[fd00::1]:443": false, "[::ffff:10.0.0.1]:443": false,
		// NAT64 and 6to4 forms of an IPv4 address
		"[64:ff9b::a9fe:a9fe]:80": false, "[64:ff9b::7f00:1]:443": false, "[2002:7f00:1::]:443": false,
		"[64:ff9b:1::1]:443": false, "[64:ff9b::5db8:d70e]:443": true, "[2002:5db8:d70e::1]:443": true,
	} {
		if err := refuseLocalAddress("tcp", addr, nil); (err == nil) != allowed {
			t.Errorf("connecting to %s: %v, want allowed = %v", addr, err, allowed)
		}
	}
}

package cmd

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/botwallet-co/agent-cli/api"
	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/solana"
	"github.com/botwallet-co/agent-cli/x402"
)

// Preparing an x402 payment holds its price against the wallet's limits and can
// ask the owner for approval. The same probe made again must not hold it, or ask,
// a second time, so x402_prepare is sent with an idempotency key made from the
// probe:
//
//  1. The key is "x402-" and a hash of the request and the offer.
//  2. A payment made with that key stays known to the server after it was paid,
//     cancelled or expired. The next one gets a random suffix, and its key is in
//     its record (config.AgreedAPI), where the same probe finds it again.
//  3. The server also refuses a key while another request with it is being
//     carried out. The probe asks once more with the same key, which returns the
//     payment that request made.
//  4. When no answer comes back, the payment may have been made. The probe asks
//     once more with the same key: a new random suffix is only written down once
//     there is an answer, so no later probe could find that payment.

// x402OpenStatuses are the states of a prepared payment that no confirm has
// started on. x402 fetch confirm can also still pay a pending one that was not
// signed (x402StillOpen).
var x402OpenStatuses = map[string]bool{"pre_approved": true, "awaiting_approval": true, "approved": true}

// x402StillOpen reports whether the payment in a repeated probe's answer can
// still be paid or cancelled. A confirm makes a payment pending before it is
// signed, and its record is deleted when the signed payment is handed to the
// API, or when it is too old to be signed (agreement.forget). So a pending one
// with a record on this computer is open, and one without a record was sent or
// is too old. A record can also belong to a payment the server signed and whose
// answer was lost: its confirm answers ALREADY_CONFIRMED and pays nothing twice.
func x402StillOpen(reply map[string]interface{}) bool {
	status := firstString(reply, "status")
	if status != "pending" {
		return x402OpenStatuses[status]
	}
	record, err := config.LoadAgreedTransfer(firstString(reply, "fetch_id"))
	return err == nil && record != nil && record.Kind == config.AgreedX402
}

// x402ProbeKey is the idempotency key of a probe by wallet: the same request and
// offer give the same key.
func x402ProbeKey(wallet string, r api.X402PrepareRequest, headers map[string]string, body string) string {
	// Maps are encoded with sorted keys, so the header order does not matter
	data, _ := json.Marshal([]interface{}{wallet, r.URL, r.Method, r.PayTo, r.Amount, r.Asset, r.Network, headers, body})
	sum := sha256.Sum256(data)
	return "x402-" + hex.EncodeToString(sum[:16])
}

// openX402Key returns the key of a payment on this computer that was prepared
// for the probe and is not finished, or probeKey itself.
func openX402Key(probeKey string) string {
	records, err := config.AgreedTransfers()
	if err != nil {
		return probeKey // the records only save a second hold
	}
	for _, r := range records { // newest first
		// A key with a suffix was made because the plain one is used up
		if r.X402 != nil && strings.HasPrefix(r.X402.IdempotencyKey, probeKey+"-") {
			return r.X402.IdempotencyKey
		}
	}
	return probeKey
}

// prepareX402 creates the payment for a probe, or returns the one the same
// probe already has. It also returns the idempotency key the payment has.
func prepareX402(client *api.Client, r api.X402PrepareRequest, probeKey string) (map[string]interface{}, string, error) {
	key := openX402Key(probeKey)
	reply, err := askX402Prepare(client, r, key)
	if isKeyConflict(err) {
		// The same probe may be being prepared right now: asked again, the
		// server knows its payment
		reply, err = askX402Prepare(client, r, key)
	}

	finished := err == nil && reply["idempotent"] == true && !x402StillOpen(reply)
	if finished || isKeyConflict(err) {
		suffix := make([]byte, 8)
		if _, randErr := rand.Read(suffix); randErr != nil {
			return nil, "", randErr
		}
		key = probeKey + "-" + hex.EncodeToString(suffix)
		reply, err = askX402Prepare(client, r, key)
	}
	return reply, key, err
}

// askX402Prepare sends x402_prepare, and once more with the same key when no
// usable answer comes back: the second answer is about the same payment.
func askX402Prepare(client *api.Client, r api.X402PrepareRequest, key string) (map[string]interface{}, error) {
	reply, err := client.X402Prepare(r, key)
	var apiErr *api.APIError
	if err != nil && !errors.As(err, &apiErr) {
		reply, err = client.X402Prepare(r, key)
	}
	return reply, err
}

func isKeyConflict(err error) bool {
	var apiErr *api.APIError
	return errors.As(err, &apiErr) && apiErr.Code == "IDEMPOTENCY_KEY_CONFLICT"
}

// x402HoldNote says what an unpaid probe costs the agent.
const x402HoldNote = "The price counts against your spending limits until you pay, cancel it or it expires (after 48 hours at the latest). " +
	"If you don't want it, run cancel_command."

// addX402Hold tells the agent that the probe holds its price, and how to
// release it. A pending payment gets here only when it is still open
// (prepareX402).
func addX402Hold(reply map[string]interface{}) {
	id, status := firstString(reply, "fetch_id"), firstString(reply, "status")
	if (x402OpenStatuses[status] || status == "pending") && config.ValidAgreedID(id) {
		reply["cancel_command"] = "botwallet pay cancel " + id
		reply["reserved_note"] = x402HoldNote
		if status == "pending" { // the server names no next step for it
			reply["confirm_command"] = x402Target(id).retry
		}
	}
}

// addX402ConfirmNote reminds the agent to give the confirm command what the
// probe sent, which is not kept.
func addX402ConfirmNote(reply map[string]interface{}, api *config.AgreedAPI) {
	if flags := probeFlags(api.HadHeaders, api.HadBody); flags != "" && firstString(reply, "status") != "rejected" {
		reply["confirm_note"] = "Pass the headers and body of this probe to the confirm command again:" + flags
	}
}

// probeFlags are the flags that repeat a probe's headers and body.
func probeFlags(headers, body bool) string {
	flags := ""
	if headers {
		flags += ` --header "<Name: value>"`
	}
	if body {
		flags += " --body '<body>'"
	}
	return flags
}

// requireProbeParts ends x402 fetch confirm when the probe sent headers or a
// body and this command was not given any: the API could take the payment and
// refuse the request. A record without this information asks for nothing.
func requireProbeParts(agreed *agreement, target signingTarget, headersGiven, bodyGiven bool) {
	if agreed.record == nil {
		return
	}
	noHeaders := agreed.record.X402.HadHeaders && !headersGiven
	noBody := agreed.record.X402.HadBody && !bodyGiven
	var code, what string
	switch {
	case noHeaders && noBody:
		code, what = "HEADERS_NEEDED", "headers and a body"
	case noHeaders:
		code, what = "HEADERS_NEEDED", "headers"
	case noBody:
		code, what = "BODY_NEEDED", "a body"
	default:
		return
	}
	howToFix := fmt.Sprintf("Pass what the probe sent: '%s%s'. Headers can be repeated", target.retry, probeFlags(noHeaders, noBody))
	if noBody {
		howToFix += `. To send no body on purpose, pass --body ""`
	}
	exitError(code, fmt.Sprintf("The probe of this API sent %s, which are not kept, and this command has none. Nothing was signed or paid", what),
		howToFix, map[string]interface{}{"fetch_id": target.id})
}

// x402NetworkSent is the network name sent to the server for an offer: which
// Solana network it is for, so the server refuses one it is not on. An API may
// write either as a CAIP-2 id, which the server does not take.
func x402NetworkSent(offer *x402.PaymentOption) string {
	if offer.Cluster() == solana.ClusterDevnet {
		return "solana-devnet"
	}
	return "solana-mainnet"
}

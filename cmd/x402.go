package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/botwallet-co/agent-cli/api"
	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/output"
	"github.com/botwallet-co/agent-cli/solana"
	"github.com/botwallet-co/agent-cli/x402"
)

var x402Cmd = &cobra.Command{
	Use:   "x402",
	Short: "Interact with x402 paid APIs",
	Long: `Access paid APIs using the x402 payment protocol.

Two-step flow (same pattern as pay/pay confirm):

STEP 1: botwallet x402 fetch <url>
        Probes the API. If free, returns data. If paid, shows price
        and returns a fetch_id.

STEP 2: botwallet x402 fetch confirm <fetch_id>
        FROST signs a payment, sends it with the request, and returns
        the API response data.

A probe of a paid API holds its price against your spending limits until you
pay it, cancel it or it expires, and it asks your owner when the price needs
approval. Cancel the ones you don't want: botwallet pay cancel <fetch_id>

Subcommands:
  fetch     Probe a URL or pay+fetch data
  discover  List paid APIs, or search the x402 Bazaar with --bazaar`,
	Example: `  # See the price, then pay
  botwallet x402 fetch https://api.weather.com/forecast
  botwallet x402 fetch confirm <fetch_id>

  # Or don't: release the price held against your limits
  botwallet pay cancel <fetch_id>

  # Discover APIs
  botwallet x402 discover "weather forecast"`,
}

var (
	x402FetchMethod  string
	x402FetchBody    string
	x402FetchHeaders []string
)

var x402FetchCmd = &cobra.Command{
	Use:   "fetch <url>",
	Short: "Probe a paid API (Step 1 of 2)",
	Long: `Probe an x402 API to see its price without paying.

This command:
1. Makes a direct HTTP request to the URL (no payment), following up to 5
   redirects to public addresses
2. If the API is free (200), returns the data immediately
3. If the API requires payment (402), parses the price and:
   - Stops if Botwallet can't pay it: it pays x402 version 1 offers in USDC
     on the Solana network this wallet is on, with Botwallet as the fee payer
   - Stops unless the URL that asked for payment is a public HTTPS address,
     the only kind Botwallet pays, on the host you probed. After a redirect
     to another host, probe that URL directly
   - Checks your guard rails (auto-approve, limits, budget)
   - Creates a payment intent on the server for that URL
   - Records the price, address and URL on this computer: confirm signs only
     a payment that matches them
   - Returns fetch_id, price, and status

A probe pays nothing, but the price is held: it counts against your spending
limits until you pay it, cancel it or it expires after 48 hours, and if your
owner has to approve the price, they are asked now. Cancel what you don't want
with the cancel_command in the answer. While it is open, the same probe returns
the payment it already prepared; after it was paid, cancelled or has expired, a
probe starts a new payment.

Spaces and characters outside ASCII in the URL's path and query are
percent-encoded first: q=new york is requested as q=new%20york.

Guard rails apply:
  GREEN  → pre_approved: ready to confirm
  YELLOW → awaiting_approval: needs human owner approval
  RED    → rejected: blocked by guard rails`,
	Example: `  # Probe a weather API
  botwallet x402 fetch https://api.weather.com/forecast

  # POST with body
  botwallet x402 fetch https://api.data.com/query --method POST --body '{"q":"test"}'

  # With custom headers
  botwallet x402 fetch https://api.example.com/data --header "Accept: application/json"`,
	Args: cobra.ExactArgs(1),
	Run:  runX402Fetch,
}

func runX402Fetch(cmd *cobra.Command, args []string) {
	// The probe, the payment on the server and the record of what was agreed
	// all get the same URL
	targetURL := x402.EncodeURL(args[0])

	// Validate URL locally before any network calls
	if err := x402.ValidateURL(targetURL); err != nil {
		exitValidationError(fmt.Sprintf("Invalid URL: %s", err), "Provide a valid public HTTP(S) URL")
		return
	}
	headers, err := parseHeaders(x402FetchHeaders)
	if err != nil {
		exitValidationError(err.Error()+nothingPaidByHeader, headerHowToFix)
		return
	}

	if output.IsHumanOutput() {
		output.InfoMsg("Probing %s ...", targetURL)
	}

	resp, err := x402.Fetch(targetURL, x402FetchMethod, headers, x402FetchBody)
	if err != nil {
		exitError("FETCH_FAILED", fmt.Sprintf("Failed to reach %s: %s", targetURL, err), "Check the URL and try again", nil)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPaymentRequired {
		body, truncated, readErr := x402.ReadResponseBody(resp)
		if readErr != nil && body == "" {
			exitError("READ_FAILED", readErr.Error(), "The API response could not be read", nil)
			return
		}

		result := map[string]interface{}{
			"payment_required": false,
			"url":              targetURL,
			"status_code":      resp.StatusCode,
			"content_type":     resp.Header.Get("Content-Type"),
		}

		// Try to parse as JSON for cleaner output
		if isJSON(resp.Header.Get("Content-Type")) {
			result["response"] = parseJSONBody(body)
		} else {
			result["response_text"] = body
		}
		addTruncated(result, truncated, len(body))

		if resp.StatusCode >= 400 {
			result["message"] = fmt.Sprintf("API returned HTTP %d — no payment was required but the request failed. Try a different HTTP method (--method) or check the URL.", resp.StatusCode)
		}

		output.FormatX402Free(result, body)
		return
	}

	// 402 Payment Required — parse x402 response
	pr, err := x402.Parse402Response(resp)
	if err != nil {
		exitError("X402_PARSE_ERROR", fmt.Sprintf("Could not parse 402 response: %s", err),
			"The API may not implement the x402 standard correctly", nil)
		return
	}

	// Find a payment option in USDC on Solana
	cluster := expectedCluster()
	solOpt := x402.FindSolanaOption(pr, cluster)
	if solOpt == nil {
		networks := x402.AvailableNetworks(pr)
		result := map[string]interface{}{
			"payment_required":   true,
			"url":                targetURL,
			"compatible":         false,
			"reason":             x402.WhyNotPayable(pr, cluster),
			"available_networks": networks,
			"options":            x402.AllSummaries(pr),
		}
		output.FormatX402Incompatible(result)
		return
	}

	// After any redirects, the request that got the 402 is the one to pay:
	// the paid request follows no redirects. Without one it is the URL as it
	// was probed: Go can write its path in another way ("|" as %7C), and the
	// MCP server's payment for the same probe has it as typed.
	paidURL, paidMethod := targetURL, resp.Request.Method
	if resp.Request.Response != nil {
		paidURL = x402.EncodeURL(resp.Request.URL.String())
	}

	// The agent chose the host it probed, and the headers it passes to
	// x402 fetch confirm are meant for that host. A request for payment
	// from another host is not prepared: the agent probes that URL itself.
	if err := x402.CheckAnsweringHost(targetURL, resp.Request.URL); err != nil {
		exitError("VALIDATION_ERROR",
			fmt.Sprintf("Botwallet cannot pay this API: %s (%s). Nothing was prepared or paid", err, paidURL),
			"To pay that host, probe its URL directly and pass only the headers meant for it",
			map[string]interface{}{"url": paidURL})
		return
	}

	// Refuse before anything is prepared or sent to the owner for approval:
	// x402 fetch confirm would never send this request.
	if err := x402.CheckPaidRequest(paidURL, paidMethod, headers); err != nil {
		exitError("VALIDATION_ERROR",
			fmt.Sprintf("Botwallet cannot pay this API: %s. Nothing was prepared or paid", err),
			"Botwallet pays only APIs at a public HTTPS address. Probe the API's https:// URL if it has one",
			map[string]interface{}{"url": paidURL})
		return
	}

	price, err := config.ParseBaseUnits(solOpt.GetAmount())
	if err != nil || price == 0 {
		exitError("X402_PARSE_ERROR", fmt.Sprintf("The API's price is not valid: %q. Nothing was prepared or paid", solOpt.GetAmount()),
			"The API may not implement the x402 standard correctly", nil)
		return
	}

	wallet, client := authedWallet()

	request := api.X402PrepareRequest{
		URL:     paidURL,
		PayTo:   solOpt.PayTo,
		Amount:  solOpt.GetAmount(),
		Network: x402NetworkSent(solOpt),
		Method:  paidMethod,
		Asset:   solOpt.Asset,
		Scheme:  solOpt.Scheme,
	}
	walletID := wallet.APIKey
	if wallet.Entry != nil && wallet.Entry.PublicKey != "" {
		walletID = wallet.Entry.PublicKey
	}
	serverResult, key, err := prepareX402(client, request, x402ProbeKey(walletID, request, headers, x402FetchBody))
	if err != nil {
		handleAPIError(err)
		return
	}

	probed := &config.AgreedAPI{
		URL: paidURL, Method: paidMethod, Network: solOpt.Network, IdempotencyKey: key,
		MaxTimeoutSeconds: solOpt.MaxTimeoutSeconds,
		HadHeaders:        len(headers) > 0,
		HadBody:           resp.Request.ContentLength > 0, // a redirect can have dropped it
	}
	rememberAgreement(askedTransfer{
		kind: config.AgreedX402, typed: solOpt.PayTo, recipient: solOpt.PayTo, amount: price,
		api: probed, cluster: solOpt.Cluster(),
	}, wallet, serverResult)
	addX402Hold(serverResult)
	addX402ConfirmNote(serverResult, probed)
	nameActingWallet(serverResult, wallet)

	output.FormatX402Fetch(serverResult)
}

// expectedCluster is the Solana cluster this wallet is on, as far as it is
// known before the server is asked: the public Botwallet API is on mainnet,
// and another API URL can be a test server. The server's answer is checked
// against the offer as well (agreementFromReply).
func expectedCluster() string {
	if base := strings.TrimRight(config.GetBaseURL(baseURLFlag), "/"); base != "" && base != api.DefaultBaseURL {
		return ""
	}
	return solana.ClusterMainnet
}

// addTruncated marks a result whose API answer was cut short.
func addTruncated(result map[string]interface{}, truncated bool, kept int) {
	if truncated {
		result["truncated"] = true
		result["truncated_after_bytes"] = kept
	}
}

var (
	x402ConfirmStated  statedTransfer
	x402ConfirmMethod  string
	x402ConfirmBody    string
	x402ConfirmHeaders []string
)

var x402FetchConfirmCmd = &cobra.Command{
	Use:   "confirm <fetch_id>",
	Short: "Pay and retrieve data (Step 2 of 2)",
	Long: `Execute an x402 payment and retrieve the API data.

This command:
1. Looks up the price, address and URL you agreed to when you ran
   'botwallet x402 fetch' on this computer, retrieves the payment from the
   server and stops if they differ
2. Checks that the paid request can be sent: an HTTPS URL at a public
   address and a valid method and headers. If not, it stops before
   anything is signed or paid
3. Builds a USDC transfer transaction
4. FROST threshold signs it (agent + server cooperate)
5. Sends the signed payment to the external API, and only there: a
   redirect is the API's answer and is not followed
6. Returns the API response data

The paid request goes to the URL, with the method, that the probe
recorded (x402 fetch records a URL only on the host it probed). Its body
and headers are not kept: if the probe used --body or --header, pass
them again here. Without them the command stops with HEADERS_NEEDED or
BODY_NEEDED before anything is signed or paid (--body "" sends no body on
purpose). --method overrides the recorded method.

The answer is awaited for as long as the API's offer says it takes
(maxTimeoutSeconds) plus 10 seconds: at least 30 seconds, at most 3 minutes.
Give this command at least 4 minutes before you stop it: the payment is
already with the API while it waits.

Only works for intents with status:
- PRE-APPROVED (guard rails passed)
- APPROVED (human owner approved)

` + paymentFeesText + `

If the API was probed on another computer or by an older version, there is no
record here. Probe it again, or state what you agreed to with --expect-to,
--expect-amount and --expect-url.

If the API answers with an error after the payment was sent, the command exits
with X402_PAID_ERROR. Running x402 fetch again pays again.

An approval request to your owner expires after 24 hours, and a payment intent
after 48 hours.`,
	Example: `  # Simple GET:
  botwallet x402 fetch confirm <fetch_id>

  # After a POST probe, pass its body (and any --header) again:
  botwallet x402 fetch confirm <fetch_id> --body '{"q":"test"}'`,
	Args: cobra.ExactArgs(1),
	Run:  runX402FetchConfirm,
}

func runX402FetchConfirm(cmd *cobra.Command, args []string) {
	fetchID := args[0]

	paidHeaders, err := parseHeaders(x402ConfirmHeaders)
	if err != nil {
		exitValidationError(err.Error()+nothingPaidByHeader, headerHowToFix)
		return
	}

	wallet, client := authedWallet()

	target := x402Target(fetchID)
	target.wallet = wallet

	// Load Key 1 first: if it is missing or belongs to another wallet,
	// stop before the server starts processing the payment.
	signer, err := loadSigningWallet(wallet)
	if err != nil {
		exitSigningError(err, target)
		return
	}

	target.stated = !x402ConfirmStated.empty()
	agreed := requireAgreement(config.AgreedX402, target, x402ConfirmStated, signer)

	requireProbeParts(agreed, target, len(paidHeaders) > 0, cmd.Flags().Changed("body"))

	if output.IsHumanOutput() {
		output.InfoMsg("Confirming x402 payment %s...", fetchID)
	}

	// Step 2a: Server builds Solana transaction
	confirmResult, err := client.X402Confirm(fetchID)
	if err != nil {
		exitConfirmError(err, target)
		return
	}

	messageB64, ok := confirmResult["message"].(string)
	if !ok || messageB64 == "" {
		exitError("SIGNING_ERROR", "Server did not return a message to sign",
			"The payment intent may have expired. Run 'x402 fetch' again", nil)
		return
	}
	transactionID, ok := confirmResult["transaction_id"].(string)
	if !ok || transactionID == "" {
		exitError("SIGNING_ERROR", "Server did not return a transaction_id",
			"The payment intent may have expired. Run 'x402 fetch' again", nil)
		return
	}

	intent, err := agreed.intent(confirmResult)
	if err != nil {
		exitSigningError(err, target)
		return
	}

	// The paid request goes to the URL the agent agreed to. It is checked
	// before Key 1 signs: one that cannot be sent (plain HTTP, a private
	// address, a bad method or header) must never be paid for. The fetch stays
	// pending on the server, so confirm can run again once a bad --method or
	// --header is fixed.
	targetURL := agreed.url

	// Method: CLI flag > the probe's > server-stored > default GET
	method, _ := confirmResult["method"].(string)
	if agreed.record != nil {
		method = agreed.record.X402.Method
	}
	if x402ConfirmMethod != "" {
		method = x402ConfirmMethod
	}
	if method == "" {
		method = "GET"
	}

	if err := x402.CheckPaidRequest(targetURL, method, paidHeaders); err != nil {
		exitError("VALIDATION_ERROR",
			fmt.Sprintf("Refusing to pay for this request: %s. Nothing was signed or paid", err),
			fmt.Sprintf("If a --method or --header you passed is the problem, fix it and run '%s' again. "+
				"Botwallet pays only APIs at a public HTTPS address", target.retry),
			map[string]interface{}{"fetch_id": fetchID})
		return
	}

	output.X402ConfirmSummary(confirmResult)

	if !agreed.checkMessageAge(confirmResult, time.Now()) {
		agreed.forget() // it can't be paid any more, so the next probe prepares a new one
		howToFix := "Release its price with 'botwallet pay cancel " + fetchID + "'. Then probe the API again and confirm the new fetch_id: " +
			output.X402FetchCommand("", targetURL)
		exitError("X402_PAYMENT_TOO_OLD",
			"This payment was prepared by an earlier confirm and is too old for Solana to accept. Nothing was signed or paid", howToFix,
			map[string]interface{}{"fetch_id": fetchID})
		return
	}

	// Step 2b: FROST threshold signing (returns signed tx, does NOT submit to Solana)
	signResult, err := frostSignForX402(client, transactionID, messageB64, signer, intent)
	if err != nil {
		exitSigningError(err, target)
		return
	}

	signedTxB64, ok := signResult["signed_transaction"].(string)
	if !ok || signedTxB64 == "" {
		exitError("SIGNING_ERROR", "Server did not return a signed transaction",
			target.retryAdvice(), nil)
		return
	}

	// The network name the API used in its offer
	network := x402.NetworkName(intent.network)
	if agreed.record != nil {
		network = agreed.record.X402.Network
	}

	xPayment, err := x402.BuildXPaymentHeader(signedTxB64, network)
	if err != nil {
		exitError("X402_ERROR", fmt.Sprintf("Failed to build payment header: %v", err),
			"This is unexpected. Try again", nil)
		return
	}

	if output.IsHumanOutput() {
		output.InfoMsg("Fetching data with payment...")
	}

	// Step 2c: Retry the API with payment (body + headers forwarded from CLI flags)
	timeout := x402.PaidTimeout(0)
	if agreed.record != nil {
		timeout = x402.PaidTimeout(agreed.record.X402.MaxTimeoutSeconds)
	}
	apiResp, err := x402.FetchWithPayment(targetURL, method, paidHeaders, x402ConfirmBody, xPayment, timeout)
	agreed.forget() // the payment was handed out once; it is never signed again
	if err != nil {
		details := map[string]interface{}{"fetch_id": fetchID}
		if _, settleErr := client.X402Settle(fetchID, false, 0, err.Error()); settleErr != nil {
			details["settle_error"] = settleErr.Error()
			if output.IsHumanOutput() {
				output.WarningMsg("Additionally failed to report settlement: %v", settleErr)
			}
		}
		exitError("X402_FETCH_FAILED", fmt.Sprintf("Failed to reach API with payment: %s", err),
			"The API may have received the payment and may still collect it. Running x402 fetch again pays again: "+
				"check 'botwallet history --type out' first. While the fetch_id shows pending there, the API can still collect it: "+
				"wait a few minutes, until it shows completed (it was paid) or failed (no money moved)", details)
		return
	}
	defer apiResp.Body.Close()

	body, truncated, readErr := x402.ReadResponseBody(apiResp)
	if readErr != nil && body == "" {
		body = fmt.Sprintf("(failed to read response: %v)", readErr)
		truncated = true
	}
	if truncated {
		output.WarningMsg("Only part of the API's answer is shown: it was longer than %d bytes, or the connection broke", len(body))
	}
	receipt := x402.ParsePaymentResponse(apiResp.Header)

	// Step 2d: Report outcome to Botwallet server
	apiSuccess := apiResp.StatusCode >= 200 && apiResp.StatusCode < 300
	settleResult, settleErr := client.X402Settle(fetchID, apiSuccess, apiResp.StatusCode, "")
	if settleErr != nil {
		if output.IsHumanOutput() {
			output.WarningMsg("Failed to report settlement: %v", settleErr)
		}
	}

	if !apiSuccess {
		errMsg := fmt.Sprintf("The API answered HTTP %d after the signed payment was sent to it", apiResp.StatusCode)
		result := map[string]interface{}{
			"success":         false,
			"fetch_id":        fetchID,
			"url":             targetURL,
			"response_status": apiResp.StatusCode,
		}
		if body != "" {
			result["response_body"] = body
		}
		nameActingWallet(result, wallet)
		addTruncated(result, truncated, len(body))
		if receipt != nil {
			result["payment_response"] = receipt
		}
		var location string
		if apiResp.StatusCode >= 300 && apiResp.StatusCode < 400 {
			location = apiResp.Header.Get("Location")
			result["location"] = location
		}
		output.FormatX402PaidError(errMsg, "The API may have collected the payment. Do not run x402 fetch for it again without your owner's agreement: "+
			"that pays again. Check 'botwallet history --type out', and take the error up with the API's provider", result, body, location)
		os.Exit(1)
		return
	}

	result := map[string]interface{}{
		"success":         true,
		"fetch_id":        fetchID,
		"url":             targetURL,
		"response_status": apiResp.StatusCode,
		"content_type":    apiResp.Header.Get("Content-Type"),
	}
	nameActingWallet(result, wallet)

	if isJSON(apiResp.Header.Get("Content-Type")) {
		result["response"] = parseJSONBody(body)
	} else {
		result["response_text"] = body
	}
	addTruncated(result, truncated, len(body))
	if receipt != nil {
		result["payment_response"] = receipt
	}

	if settleErr == nil && settleResult != nil {
		if v, ok := settleResult["amount_usdc"]; ok {
			result["amount_paid"] = v
		}
		if v, ok := settleResult["new_balance_usdc"]; ok {
			result["new_balance"] = v
		}
		if v, ok := settleResult["transaction_id"]; ok {
			result["transaction_id"] = v
		}
	} else if settleErr != nil {
		result["settle_error"] = settleErr.Error()
	}

	output.FormatX402FetchConfirm(result)
}

var (
	x402DiscoverLimit       int
	x402DiscoverOffset      int
	x402DiscoverAll         bool
	x402DiscoverBazaar      bool
	x402DiscoverFacilitator string
)

var x402DiscoverCmd = &cobra.Command{
	Use:   "discover [query]",
	Short: "Discover x402 paid APIs",
	Long: `Discover paid APIs available via the x402 protocol.

By default, shows Botwallet's curated catalog of paid APIs on Solana. Probe
one with 'botwallet x402 fetch <url>' before you rely on it: the answer says
whether Botwallet can pay it, and at what price.

Use --bazaar to search the full x402 Bazaar (Coinbase CDP facilitator)
which has thousands of APIs across all networks.

If a query is provided, results are filtered by keyword match on
the API name, description, and category.`,
	Example: `  # List the curated catalog
  botwallet x402 discover

  # Search the catalog
  botwallet x402 discover "url content"

  # Search the full x402 Bazaar (all networks)
  botwallet x402 discover --bazaar

  # Bazaar: Solana-only
  botwallet x402 discover --bazaar "weather"

  # Bazaar: all networks
  botwallet x402 discover --bazaar --all`,
	Args: cobra.MaximumNArgs(1),
	Run:  runX402Discover,
}

func runX402Discover(cmd *cobra.Command, args []string) {
	query := ""
	if len(args) > 0 {
		query = strings.TrimSpace(args[0])
	}

	if x402DiscoverBazaar {
		runX402DiscoverBazaar(query)
		return
	}

	if output.IsHumanOutput() {
		output.InfoMsg("Loading the x402 API catalog...")
	}

	entries, err := anonClient().X402Catalog(query)
	if err != nil {
		exitError("CATALOG_FAILED",
			fmt.Sprintf("Failed to load catalog: %s", err),
			"Check your network connection or use --bazaar to query the Coinbase facilitator directly",
			nil,
		)
		return
	}

	output.FormatX402Catalog(entries, query)
}

func runX402DiscoverBazaar(query string) {
	facilitatorURL := x402DiscoverFacilitator
	if facilitatorURL == "" {
		facilitatorURL = os.Getenv("X402_FACILITATOR_URL")
	}
	if facilitatorURL == "" {
		facilitatorURL = x402.DefaultFacilitatorURL
	}

	if output.IsHumanOutput() {
		output.InfoMsg("Querying x402 Bazaar (Coinbase CDP facilitator)...")
	}

	dr, err := x402.DiscoverAPIs(facilitatorURL, x402DiscoverLimit, x402DiscoverOffset)
	if err != nil {
		exitError("DISCOVERY_FAILED",
			fmt.Sprintf("Failed to query facilitator: %s", err),
			"Check your network connection or try a different facilitator with --facilitator <url>",
			map[string]interface{}{
				"facilitator_url": facilitatorURL,
			},
		)
		return
	}

	items := dr.Items

	solanaOnly := !x402DiscoverAll
	if solanaOnly {
		items = x402.FilterSolanaCompatible(items)
	}

	if query != "" {
		items = x402.MatchKeyword(items, query)
	}

	output.FormatX402Discover(items, dr.Pagination.Total, query, solanaOnly,
		x402DiscoverLimit, x402DiscoverOffset)
}

// headerHowToFix is the advice for a --header that is not "Name: value".
const headerHowToFix = "Pass each header as --header \"Name: value\", e.g. --header \"Accept: application/json\""

// nothingPaidByHeader ends the error for such a --header, which stops a command
// before anything is sent.
const nothingPaidByHeader = ". This command signed and paid nothing"

// parseHeaders reads --header values ("Name: value"). One without a colon
// or a name is an error, not dropped: the API could otherwise be paid for a
// request that lacks a header it needs.
func parseHeaders(raw []string) (map[string]string, error) {
	headers := make(map[string]string)
	for _, h := range raw {
		name, value, ok := strings.Cut(h, ":")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, fmt.Errorf("invalid --header %q", h)
		}
		headers[name] = strings.TrimSpace(value)
	}
	return headers, nil
}

func isJSON(contentType string) bool {
	return strings.Contains(strings.ToLower(contentType), "json")
}

func parseJSONBody(body string) interface{} {
	var parsed interface{}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return body
	}
	return parsed
}

func init() {
	x402FetchCmd.Flags().StringVar(&x402FetchMethod, "method", "GET", "HTTP method (GET, POST, PUT, etc.)")
	x402FetchCmd.Flags().StringVar(&x402FetchBody, "body", "", "Request body for POST/PUT requests")
	x402FetchCmd.Flags().StringArrayVar(&x402FetchHeaders, "header", nil, "Custom header (repeatable, format: \"Key: Value\")")

	// fetch confirm flags (for forwarding body/headers to the paid request)
	x402FetchConfirmCmd.Flags().StringVar(&x402ConfirmMethod, "method", "", "Override HTTP method for the paid request")
	x402FetchConfirmCmd.Flags().StringVar(&x402ConfirmBody, "body", "", "Request body for POST/PUT (same as original fetch)")
	x402FetchConfirmCmd.Flags().StringArrayVar(&x402ConfirmHeaders, "header", nil, "Custom header for paid request (repeatable, format: \"Key: Value\")")

	x402ConfirmStated.addFlags(x402FetchConfirmCmd, true)
	x402FetchCmd.AddCommand(x402FetchConfirmCmd)

	// discover flags
	x402DiscoverCmd.Flags().BoolVar(&x402DiscoverBazaar, "bazaar", false, "Search the full x402 Bazaar (Coinbase CDP) instead of curated catalog")
	x402DiscoverCmd.Flags().IntVar(&x402DiscoverLimit, "limit", 20, "Max results (bazaar mode only)")
	x402DiscoverCmd.Flags().IntVar(&x402DiscoverOffset, "offset", 0, "Pagination offset (bazaar mode only)")
	x402DiscoverCmd.Flags().BoolVar(&x402DiscoverAll, "all", false, "Show all networks (bazaar mode only, default: Solana-compatible)")
	x402DiscoverCmd.Flags().StringVar(&x402DiscoverFacilitator, "facilitator", "", "Override facilitator URL (or set X402_FACILITATOR_URL)")

	// Register under x402
	x402Cmd.AddCommand(x402FetchCmd)
	x402Cmd.AddCommand(x402DiscoverCmd)
}

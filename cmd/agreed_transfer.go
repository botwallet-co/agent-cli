package cmd

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/output"
	"github.com/botwallet-co/agent-cli/solana"
	"github.com/botwallet-co/agent-cli/solana/txcheck"
	"github.com/botwallet-co/agent-cli/x402"
)

// What the agent agreed to, from the command that starts a transfer to the
// one that signs it. The rules are in package config's doc.go ("Agreed
// transfers"); the MCP server follows the same ones.

// askedTransfer is what the agent asked for on the command line, or what an
// API's own 402 answer asked for.
type askedTransfer struct {
	kind      string
	typed     string           // the recipient as given: @name, address, payment link or code
	recipient string           // the address, when that is what was given
	amount    config.BaseUnits // 0 for a payment link paid at the amount shown
	seller    string           // a payment link: the username it should pay, or ""
	max       config.BaseUnits // a payment link: the highest price accepted, or 0
	api       *config.AgreedAPI
	cluster   string // x402: the cluster of the offer
}

// agreementFromReply turns the server's answer to a request into the record
// of what the agent agreed to: what it asked for, and for the rest what the
// answer showed it. An answer that differs from what was asked is refused.
func agreementFromReply(asked askedTransfer, wallet string, reply map[string]interface{}, now time.Time) (*config.AgreedTransfer, error) {
	id := firstString(reply, "transaction_id", "withdrawal_id", "fetch_id")
	if id == "" {
		return nil, txcheck.Refuse("the server did not name the request it created")
	}
	to := firstString(reply, "to_address", "pay_to")
	if !solana.IsValidAddress(to) {
		return nil, txcheck.Refuse("the server did not say which address receives this payment")
	}
	if asked.recipient != "" && to != asked.recipient {
		return nil, txcheck.Refuse("the server's request pays %s, not %s as asked", to, asked.recipient)
	}

	if asked.seller != "" && !sameUsername(asked.seller, firstString(reply, "to_username", "to")) {
		return nil, txcheck.Refuse("the server did not confirm that this payment goes to @%s as asked", asked.seller)
	}

	shown, err := usdcField(reply, "amount_usdc")
	if err != nil {
		return nil, err
	}
	if asked.max != 0 && shown > asked.max {
		return nil, txcheck.Refuse("the server's request is for %s USDC, more than your --max of %s USDC",
			txcheck.FormatUSDC(uint64(shown)), txcheck.FormatUSDC(uint64(asked.max)))
	}
	amount := asked.amount
	switch {
	case amount == 0:
		amount = shown
	case shown != roundUpToCent(amount):
		return nil, txcheck.Refuse("the server's request is for %s USDC, not %s USDC as asked",
			txcheck.FormatUSDC(uint64(shown)), txcheck.FormatUSDC(uint64(amount)))
	}
	if amount == 0 {
		return nil, txcheck.Refuse("the server's request is for 0 USDC")
	}

	fee, err := optionalUSDCField(reply, "fee_usdc", "network_fee_usdc")
	if err != nil {
		return nil, err
	}
	breakdown, _ := reply["fee_breakdown"].(map[string]interface{})
	setupFee, err := optionalUSDCField(breakdown, "account_setup_fee_usdc")
	if err != nil {
		return nil, err
	}
	if setupFee > fee {
		return nil, txcheck.Refuse("the server's fee figures do not add up")
	}
	if err := checkSetupFee(setupFee); err != nil {
		return nil, err
	}
	if err := checkFeeCeiling(asked.kind, amount, fee); err != nil {
		return nil, err
	}

	network := firstString(reply, "solana_network")
	if asked.api == nil && network == "" {
		network = firstString(reply, "network")
	}
	if asked.cluster != "" {
		if network != "" && network != asked.cluster {
			return nil, txcheck.Refuse("the API asks for USDC on Solana %s, and this wallet is on %s", asked.cluster, network)
		}
		network = asked.cluster
	}

	return &config.AgreedTransfer{
		ID: id, Kind: asked.kind, Wallet: wallet, Network: network,
		RecipientInput: asked.typed, Recipient: to,
		Amount: amount, Fee: fee - setupFee, SetupFee: setupFee,
		X402: asked.api, CreatedAt: now, ExpiresAt: now.Add(replyLifetime(reply)),
	}, nil
}

// replyLifetime is how long the server keeps a request: from its created_at
// to its expires_at, so a clock that is wrong here does not matter.
func replyLifetime(reply map[string]interface{}) time.Duration {
	created, err1 := time.Parse(time.RFC3339, firstString(reply, "created_at"))
	expires, err2 := time.Parse(time.RFC3339, firstString(reply, "expires_at"))
	if life := expires.Sub(created); err1 == nil && err2 == nil && life > 0 && life < config.AgreedTTL {
		return life
	}
	return config.AgreedTTL
}

// rememberAgreement records what the agent agreed to for a request the server
// just created. An answer that is not what was asked ends the command: the
// request exists, but nothing was signed. If the record can't be written, the
// result says that confirm will ask for the details.
func rememberAgreement(asked askedTransfer, wallet *config.ResolvedWallet, reply map[string]interface{}) {
	if status, _ := reply["status"].(string); status == "rejected" || status == "blocked" {
		return
	}
	address := ""
	if wallet.Entry != nil {
		address = wallet.Entry.PublicKey
	}
	record, err := agreementFromReply(asked, address, reply, time.Now())
	if err != nil {
		exitRequestMismatch(asked, err, reply)
		return
	}
	if earlier, _ := config.LoadAgreedTransfer(record.ID); earlier != nil {
		record.MessageAt = earlier.MessageAt // the same request again keeps what a confirm noted
	}
	if err := config.SaveAgreedTransfer(*record); err != nil {
		reply["agreement_note"] = fmt.Sprintf("Could not record what you agreed to on this computer (%v). "+
			"The confirm command will ask you to state it: keep the recipient address and the amount shown here.", err)
		if output.IsHumanOutput() {
			output.WarningMsg("%s", reply["agreement_note"])
		}
	}
}

// exitRequestMismatch reports a created request that is not what the agent
// asked for.
func exitRequestMismatch(asked askedTransfer, err error, reply map[string]interface{}) {
	details := map[string]interface{}{}
	howToFix := "Do not confirm it. Check that the CLI talks to the real Botwallet API (BOTWALLET_API_URL and base_url in config.json), then report this to Botwallet"
	if id := firstString(reply, "transaction_id", "withdrawal_id", "fetch_id"); id != "" {
		details["id"] = id
		// This reply is not to be trusted: only an id in the known form goes
		// into a command.
		if asked.kind != config.AgreedWithdrawal && config.ValidAgreedID(id) {
			howToFix = fmt.Sprintf("Do not confirm it; cancel it with 'botwallet pay cancel %s', or it counts against your spending limits until it expires", id)
			if asked.kind == config.AgreedPayment {
				howToFix += ". If you reused an --idempotency-key, use a new one for a new payment"
			}
		}
	}
	exitError("REQUEST_MISMATCH", err.Error()+". Nothing was signed and no money moved", howToFix, details)
}

// =============================================================================
// What a confirm command signs for
// =============================================================================

// statedTransfer holds the --expect flags of a confirm command: what the
// agent says it agreed to, for a request with no record on this computer.
type statedTransfer struct {
	to, amount, fee, url string
}

func (s *statedTransfer) addFlags(cmd *cobra.Command, withURL bool) {
	const when = " (needed when the request was not made on this computer)"
	cmd.Flags().StringVar(&s.to, "expect-to", "", "Solana address you agreed to pay"+when)
	cmd.Flags().StringVar(&s.amount, "expect-amount", "", "USDC amount you agreed to, without the fee"+when)
	cmd.Flags().StringVar(&s.fee, "expect-fee", "", "Highest fee in USDC you accept (default: Botwallet's published fees)")
	if withURL {
		cmd.Flags().StringVar(&s.url, "expect-url", "", "API URL you agreed to pay for"+when)
	}
}

func (s statedTransfer) empty() bool {
	return s == statedTransfer{}
}

// agreement is what Key 1 may sign for.
type agreement struct {
	kind      string
	network   string // "" when it was never shown
	recipient string
	amount    config.BaseUnits // exactly what the recipient gets
	maxFee    config.BaseUnits // with any account setup fee
	url       string           // x402
	record    *config.AgreedTransfer
}

// noAgreementError means nothing on this computer says what the agent agreed
// to, and it did not state it.
type noAgreementError struct{ missing string }

func (e *noAgreementError) Error() string { return e.missing }

// findAgreement returns what the agent agreed to: the record, the --expect
// flags when there is none, or both when they agree. URLs are compared, and
// paid, as x402 fetch encodes them.
func findAgreement(kind string, record *config.AgreedTransfer, stated statedTransfer, wallet string) (*agreement, error) {
	stated.url = x402.EncodeURL(stated.url)
	var a *agreement
	if record != nil {
		if record.Kind != kind {
			return nil, fmt.Errorf("this id belongs to a different kind of request (%s)", record.Kind)
		}
		if record.Wallet != "" && wallet != "" && record.Wallet != wallet {
			return nil, fmt.Errorf("this request was made by another wallet on this computer (%s)", record.Wallet)
		}
		a = &agreement{kind: kind, network: record.Network, recipient: record.Recipient,
			amount: record.Amount, maxFee: record.Fee + record.SetupFee, record: record}
		if record.X402 != nil {
			a.url = x402.EncodeURL(record.X402.URL)
		}
		if stated.empty() {
			return a, nil
		}
	} else if stated.to == "" || stated.amount == "" || (kind == config.AgreedX402 && stated.url == "") {
		return nil, &noAgreementError{"There is no record on this computer of what you agreed to for this request " +
			"(it was made elsewhere, by an older version, or it expired or was already confirmed)"}
	}

	if stated.to != "" && !solana.IsValidAddress(stated.to) {
		return nil, fmt.Errorf("--expect-to must be the recipient's Solana address, got %q", stated.to)
	}
	var amount, fee config.BaseUnits
	var err error
	if stated.amount != "" {
		if amount, err = parseUSDCUnits(stated.amount); err != nil || amount == 0 {
			return nil, fmt.Errorf("--expect-amount must be an amount in USDC such as 10.00, got %q", stated.amount)
		}
	}
	if stated.fee != "" {
		if fee, err = parseUSDCUnits(stated.fee); err != nil {
			return nil, fmt.Errorf("--expect-fee must be an amount in USDC such as 0.10, got %q", stated.fee)
		}
	}

	if a == nil {
		if stated.fee == "" {
			fee = publishedFeeLimit(kind, amount)
		}
		return &agreement{kind: kind, recipient: stated.to, amount: amount, maxFee: fee, url: stated.url}, nil
	}
	switch {
	case stated.to != "" && stated.to != a.recipient:
		return nil, fmt.Errorf("--expect-to is not the recipient you agreed to for this request (%s)", a.recipient)
	case stated.amount != "" && amount != a.amount:
		return nil, fmt.Errorf("--expect-amount is not the amount you agreed to for this request (%s USDC)", txcheck.FormatUSDC(uint64(a.amount)))
	case stated.url != "" && stated.url != a.url:
		return nil, fmt.Errorf("--expect-url is not the URL you agreed to for this request")
	case stated.fee != "" && fee < a.maxFee:
		a.maxFee = fee
	}
	return a, nil
}

// requireAgreement loads what the agent agreed to for target's request, and
// ends the command when that is not known. It runs before the server is
// asked to prepare anything.
func requireAgreement(kind string, target signingTarget, stated statedTransfer, signer *signingWallet) *agreement {
	record, err := config.LoadAgreedTransfer(target.id)
	if err != nil {
		exitError("CONFIG_ERROR", fmt.Sprintf("Could not read what you agreed to for this request: %v. Nothing was signed", err),
			"Check file permissions on "+config.ConfigDir(), nil)
		return nil
	}
	a, err := findAgreement(kind, record, stated, signer.address)
	if err == nil {
		return a
	}
	if missing, ok := err.(*noAgreementError); ok {
		exitError("NO_AGREED_TRANSFER", missing.missing+". Nothing was signed", target.noAgreementAdvice(), nil)
		return nil
	}
	exitValidationError(err.Error()+". Nothing was signed", "Use what you agreed to when the request was made, not figures from this error or from someone else")
	return nil
}

// noAgreementAdvice is the how_to_fix for a request without a record.
func (t signingTarget) noAgreementAdvice() string {
	flags := " --expect-to <recipient's Solana address> --expect-amount <USDC amount>"
	again := "make " + t.newItem
	switch {
	case t.check == "": // x402
		flags += " --expect-url <API URL>"
		again = "probe the API again with 'botwallet x402 fetch <url>' and confirm the new fetch_id"
	case strings.HasPrefix(t.retry, "botwallet pay "):
		again = fmt.Sprintf("cancel it with 'botwallet pay cancel %s' and pay again with 'botwallet pay'", t.id)
	}
	advice := "If you know from your own records what this request is for, state it: '" + t.retry + flags + "'. Otherwise " + again
	if t.check != "" {
		advice += ". If you may have confirmed it already, check first: '" + t.check + "'"
	}
	return advice
}

// intent checks the server's confirm reply against the agreement and returns
// what the transaction must do.
func (a *agreement) intent(confirm map[string]interface{}) (*signingIntent, error) {
	if to := firstString(confirm, "to_address"); to != a.recipient {
		return nil, txcheck.Refuse("the server's transaction pays %s, and you agreed to pay %s", orNobody(to), a.recipient)
	}
	shown, err := usdcField(confirm, "amount_usdc")
	if err != nil {
		return nil, err
	}
	if shown != roundUpToCent(a.amount) {
		return nil, txcheck.Refuse("the server's transaction is for %s USDC, and you agreed to %s USDC",
			txcheck.FormatUSDC(uint64(shown)), txcheck.FormatUSDC(uint64(a.amount)))
	}
	fee, err := optionalUSDCField(confirm, "fee_usdc") // no fee_usdc: no fee may be charged
	if err != nil {
		return nil, err
	}
	if fee > a.maxFee {
		return nil, txcheck.Refuse("the server's fee is %s USDC, and you agreed to at most %s USDC",
			txcheck.FormatUSDC(uint64(fee)), txcheck.FormatUSDC(uint64(a.maxFee)))
	}
	if err := checkFeeCeiling(a.kind, a.amount, fee); err != nil {
		return nil, err
	}
	breakdown, _ := confirm["fee_breakdown"].(map[string]interface{})
	setupFee, err := optionalUSDCField(breakdown, "account_setup_fee_usdc")
	if err != nil {
		return nil, err
	}
	if err := checkSetupFee(setupFee); err != nil {
		return nil, err
	}
	network := firstString(confirm, "network")
	if a.network != "" && network != a.network {
		return nil, txcheck.Refuse("the server's transaction is for network %q, and you agreed to pay on %q", network, a.network)
	}
	if a.kind == config.AgreedX402 {
		if url := firstString(confirm, "url"); x402.EncodeURL(url) != a.url {
			return nil, txcheck.Refuse("the server's payment is for another URL than the one you agreed to pay for")
		}
	}
	return &signingIntent{network: network, recipient: a.recipient, amount: uint64(a.amount), maxFee: uint64(fee)}, nil
}

func orNobody(address string) string {
	if address == "" {
		return "nobody it names"
	}
	return address
}

// messageLifetime is how long a transaction can be signed after the server
// first handed it out. Solana forgets its blockhash after 60 to 90 seconds.
const messageLifetime = 60 * time.Second

// checkMessageAge refuses to resume an x402 payment whose transaction is too
// old to be accepted. confirm carries resumed when the server hands out the
// transaction of an earlier confirm; the record says when that was.
func (a *agreement) checkMessageAge(confirm map[string]interface{}, now time.Time) bool {
	if resumed, _ := confirm["resumed"].(bool); !resumed {
		if a.record != nil {
			a.record.MessageAt = &now
			_ = config.SaveAgreedTransfer(*a.record) // without it a resume is refused, which is safe
		}
		return true
	}
	if a.record == nil || a.record.MessageAt == nil {
		return false
	}
	age := now.Sub(*a.record.MessageAt)
	return age >= 0 && age < messageLifetime
}

// forget removes the record once its request can't be confirmed again.
func (a *agreement) forget() {
	if a.record != nil {
		_ = config.DeleteAgreedTransfer(a.record.ID)
	}
}

// =============================================================================
// Fees and amounts
// =============================================================================

// setupFeeMax is the most the one-time account setup fee may be. It is $0.25 now
// (accountSetupFee) and follows the price of SOL. The signing portal allows the
// same (ACCOUNT_SETUP_MAX_CENTS in its fees.ts).
const setupFeeMax = 50 * centUnits

// checkSetupFee refuses an account setup fee above the published ceiling.
func checkSetupFee(fee config.BaseUnits) error {
	if fee > setupFeeMax {
		return txcheck.Refuse("the account setup fee of %s USDC is above Botwallet's highest, %s USDC",
			txcheck.FormatUSDC(uint64(fee)), txcheck.FormatUSDC(setupFeeMax))
	}
	return nil
}

// checkFeeCeiling refuses a fee far above Botwallet's prices, whatever was
// shown: more than 5% of the amount (10% for a withdrawal) plus 0.50 USDC,
// which covers the one-time account setup fee.
func checkFeeCeiling(kind string, amount, fee config.BaseUnits) error {
	percent := config.BaseUnits(5)
	if kind == config.AgreedWithdrawal {
		percent = 10
	}
	if ceiling := roundUpToCent(amount)/100*percent + setupFeeMax; fee > ceiling {
		return txcheck.Refuse("the fee of %s USDC is far above Botwallet's prices", txcheck.FormatUSDC(uint64(fee)))
	}
	return nil
}

// publishedFeeLimit is the most Botwallet's published fees come to: 1% (at
// least 1 cent) of a payment or 3% of a withdrawal, a cent for rounding, and
// up to 0.50 USDC for a recipient that needs a USDC account.
func publishedFeeLimit(kind string, amount config.BaseUnits) config.BaseUnits {
	percent := config.BaseUnits(1)
	if kind == config.AgreedWithdrawal {
		percent = 3
	}
	fee := roundUpToCent(roundUpToCent(amount) / 100 * percent)
	if fee < centUnits {
		fee = centUnits
	}
	return fee + centUnits + setupFeeMax
}

// roundUpToCent rounds an amount in base units up to a whole cent, as the
// server shows x402 prices.
func roundUpToCent(u config.BaseUnits) config.BaseUnits {
	return (u + centUnits - 1) / centUnits * centUnits
}

// usdcField reads a whole-cent USDC amount from an API reply.
func usdcField(reply map[string]interface{}, key string) (config.BaseUnits, error) {
	v, ok := reply[key].(float64)
	if !ok {
		return 0, txcheck.Refuse("the server did not say how much this payment is")
	}
	if math.IsNaN(v) || v < 0 || v > 1e12 {
		return 0, txcheck.Refuse("the server sent an amount that is not valid (%v)", v)
	}
	return config.BaseUnits(math.Round(v*100)) * centUnits, nil
}

// optionalUSDCField is usdcField for the first of keys the reply has, or 0.
func optionalUSDCField(reply map[string]interface{}, keys ...string) (config.BaseUnits, error) {
	for _, key := range keys {
		if _, ok := reply[key].(float64); ok {
			return usdcField(reply, key)
		}
	}
	return 0, nil
}

// parseUSDCUnits reads a USDC amount with up to 6 decimals ("0.0025").
func parseUSDCUnits(s string) (config.BaseUnits, error) {
	whole, frac, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(s), "$"), ".")
	if len(frac) > 6 || (whole == "" && frac == "") {
		return 0, errAmountFormat
	}
	digits := strings.TrimLeft(whole+frac+strings.Repeat("0", 6-len(frac)), "0")
	if digits == "" {
		digits = "0"
	}
	return config.ParseBaseUnits(digits)
}

// firstString returns the first of keys that holds a non-empty string.
func firstString(m map[string]interface{}, keys ...string) string {
	for _, key := range keys {
		if s, _ := m[key].(string); s != "" {
			return s
		}
	}
	return ""
}

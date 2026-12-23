package cmd

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/botwallet-co/agent-cli/api"
	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/solana"
	"github.com/botwallet-co/agent-cli/solana/txcheck"
)

// Paying a payment link. The link names its recipient and its amount. What the
// agent says about them (a recipient, an amount, --max) is compared with the
// link before a payment is created, and once more with the payment the server
// created (agreementFromReply).

// isPaylinkURL reports whether arg is the address of a payment link
// (https://.../pay/<code>) rather than a recipient.
func isPaylinkURL(arg string) bool {
	return paylinkURLPath(arg) != ""
}

// paylinkURLPath returns what follows /pay/ in the address of a payment link,
// or "".
func paylinkURLPath(arg string) string {
	u, err := url.Parse(strings.TrimSpace(arg))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !strings.HasPrefix(u.Path, "/pay/") {
		return ""
	}
	return strings.Trim(strings.TrimPrefix(u.Path, "/pay/"), "/")
}

var requestIDPattern = regexp.MustCompile(`^(?i)[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// paylinkIDOrCode returns the request id or short code in link, which may be
// the link's address.
func paylinkIDOrCode(link string) string {
	id := strings.TrimSpace(link)
	if inURL := paylinkURLPath(id); inURL != "" {
		id = inURL
	}
	if requestIDPattern.MatchString(id) {
		return id
	}
	return strings.ToUpper(id) // codes are upper case
}

// askedPaylink reads what the agent said about the payment link: at most a
// recipient and an amount in args, and --max. ok is false after a validation
// error, which exits.
func askedPaylink(link string, args []string) (asked askedTransfer, ok bool) {
	asked = askedTransfer{kind: config.AgreedPayment, typed: link}

	recipient, amount := "", ""
	switch {
	case len(args) > 2:
		exitValidationError("Too many arguments", "Usage: botwallet pay --paylink <link, code or id> [recipient] [amount]")
		return asked, false
	case len(args) == 2:
		recipient, amount = args[0], args[1]
	case len(args) == 1:
		if _, err := parseCents(args[0]); err == nil || !strings.ContainsAny(strings.ToLower(args[0]), "abcdefghijklmnopqrstuvwxyz@") {
			amount = args[0]
		} else {
			recipient = args[0]
		}
	}

	if to := stripAtPrefix(recipient); recipient != "" {
		switch {
		case solana.IsValidAddress(to):
			asked.recipient = to
		case to == "" || solana.LooksLikeAddress(to):
			exitValidationError("Invalid recipient: "+recipient, "Give the @username or the Solana address the payment link should pay, or leave it out")
			return asked, false
		default:
			asked.seller = to
		}
	}
	if amount != "" {
		cents, valid := parseAmountArg(amount, "10.00")
		if !valid {
			return asked, false
		}
		asked.amount = config.BaseUnits(cents) * centUnits
	}
	if payMax != "" {
		cents, valid := parseAmountArg(payMax, "--max 10.00")
		if !valid {
			return asked, false
		}
		asked.max = config.BaseUnits(cents) * centUnits
	}
	return asked, true
}

// payPaylink creates a payment for a payment link. args are the arguments
// besides the link.
func payPaylink(client *api.Client, link string, args []string) (askedTransfer, map[string]interface{}, error) {
	if payNote != "" || payReference != "" {
		exitValidationError("A payment link has its own description and reference, so --note and --reference can't be added to it. Nothing was created",
			"Run it without them: botwallet pay --paylink <link, code or id>")
		return askedTransfer{}, nil, nil
	}
	asked, ok := askedPaylink(link, args)
	if !ok {
		return asked, nil, nil
	}

	id := paylinkIDOrCode(link)
	shown, err := client.ViewPaylink(id)
	var apiErr *api.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.Code == "NOT_FOUND":
		return asked, nil, err
	case err != nil && asked.stated():
		// A payment created now might not be the one the agent described, and an
		// open one counts against its limits.
		exitError("PAYLINK_NOT_CHECKED",
			fmt.Sprintf("The payment link could not be checked just now (%v). Nothing was created or paid", err),
			"Run the same command again in a moment", nil)
		return asked, nil, nil
	case err != nil:
		// It could not be looked at just now, and there is nothing to compare it
		// with.
	default:
		if err := asked.checkPaylink(shown); err != nil {
			exitError("REQUEST_MISMATCH", err.Error()+". Nothing was created or paid",
				"Pay it only if that is what you were asked to pay. If it is not clear, ask your human", nil)
			return asked, nil, nil
		}
		if requestID := firstString(shown, "request_id"); requestIDPattern.MatchString(requestID) {
			id = requestID
		}
	}

	result, err := client.PayRequest(id, payIdempotencyKey)
	return asked, result, err
}

// stated reports whether the agent said what the payment link should ask for.
func (a askedTransfer) stated() bool {
	return a.seller != "" || a.recipient != "" || a.amount != 0 || a.max != 0
}

// checkPaylink compares the payment link's own page with what the agent said
// about it. A value the page does not have is compared later, with the payment.
func (a askedTransfer) checkPaylink(shown map[string]interface{}) error {
	seller, address := firstString(shown, "wallet_username"), firstString(shown, "deposit_address")
	who := address
	if seller != "" {
		who = "@" + seller
	}
	if (a.seller != "" && seller != "" && !sameUsername(a.seller, seller)) || (a.recipient != "" && address != "" && a.recipient != address) {
		return fmt.Errorf("this payment link pays %s, not the recipient you gave", who)
	}
	if _, ok := shown["amount"].(float64); !ok {
		return nil
	}
	price, err := usdcField(shown, "amount")
	if err != nil {
		return err
	}
	return a.checkPrice(price)
}

// checkPrice compares the amount of a payment link with the amount and --max
// the agent gave.
func (a askedTransfer) checkPrice(price config.BaseUnits) error {
	switch {
	case a.amount != 0 && price != a.amount:
		return txcheck.Refuse("this payment link asks for %s USDC, not %s USDC as given",
			txcheck.FormatUSDC(uint64(price)), txcheck.FormatUSDC(uint64(a.amount)))
	case a.max != 0 && price > a.max:
		return txcheck.Refuse("this payment link asks for %s USDC, more than your --max of %s USDC",
			txcheck.FormatUSDC(uint64(price)), txcheck.FormatUSDC(uint64(a.max)))
	}
	return nil
}

// sameUsername compares usernames the way the server does.
func sameUsername(a, b string) bool {
	return strings.EqualFold(stripAtPrefix(a), stripAtPrefix(b))
}

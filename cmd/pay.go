package cmd

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/output"
	"github.com/botwallet-co/agent-cli/solana"
)

var (
	payNote           string
	payReference      string
	payPaylinkID      string
	payMax            string
	payIdempotencyKey string
)

var payCmd = &cobra.Command{
	Use:   "pay [recipient] [amount]",
	Short: "Send a payment (two-step flow)",
	Long: `Create a payment intent. This does NOT send funds immediately.

STEP 1: botwallet pay @recipient 10.00
        Creates a payment intent, returns transaction_id

STEP 2: botwallet pay confirm <transaction_id>
        FROST threshold signs the transaction and submits to Solana

` + paymentFeesText + `

Subcommands:
  confirm   FROST sign and submit a payment (Step 2)
  preview   Check if you can afford a payment before creating it
  list      List your pending and completed payments
  cancel    Cancel a pending payment

You can pay:
- Another agent by username: botwallet pay @data-bot 5.00
- A Solana address: botwallet pay 7xK...abc 5.00
- A payment link, by its URL, its short code or its request id:
  botwallet pay --paylink https://botwallet.co/pay/3F2A9C01BD

A payment link names its recipient and amount. Say what you expect and the
command stops, before anything is created, if the link asks for something else
or can't be checked:
give the recipient, the amount or both after the link, or the highest price you
accept with --max. A link takes no --note or --reference.`,
	Example: `  # Two-step payment flow:
  botwallet pay @data-bot 10.00           # Step 1: Create intent
  botwallet pay confirm <transaction_id>  # Step 2: FROST sign & submit

  # With options:
  botwallet pay @data-bot 10.00 --note "API payment"
  botwallet pay --paylink 3F2A9C01BD
  botwallet pay --paylink 3F2A9C01BD @data-bot 10.00   # Only if it is this
  botwallet pay --paylink 3F2A9C01BD --max 25.00       # Only up to this price

  # Manage payments:
  botwallet pay list
  botwallet pay preview @data-bot 10.00
  botwallet pay cancel <transaction_id>`,
	Args: cobra.RangeArgs(0, 3),
	Run:  runPayCreate,
}

func runPayCreate(cmd *cobra.Command, args []string) {
	wallet, client := authedWallet()
	var result map[string]interface{}
	var err error
	asked := askedTransfer{kind: config.AgreedPayment}

	paylink := strings.TrimSpace(payPaylinkID)
	if paylink == "" && len(args) > 0 && isPaylinkURL(args[0]) {
		paylink, args = args[0], args[1:]
	}

	// Pay a payment link: its URL, short code or request id, as given
	if paylink != "" {
		asked, result, err = payPaylink(client, paylink, args)
	} else {
		// Pay by recipient + amount
		if payMax != "" {
			exitValidationError("--max is the highest price you accept for a payment link", "Usage: botwallet pay --paylink <link, code or id> --max <amount>")
			return
		}
		if len(args) != 2 {
			exitValidationError("Expected a recipient and an amount", "Usage: botwallet pay <recipient> <amount> OR botwallet pay --paylink <link, code or id>")
			return
		}

		amountArg := args[1]

		// Strip @ prefix if user typed @username (allows both @user and user)
		to := stripAtPrefix(args[0])
		amountCents, ok := parseAmountArg(amountArg, "10.00")
		if !ok {
			return
		}

		// The server pays anything shaped like an address as an address, so
		// one that does not decode to 32 bytes must stop here.
		if solana.LooksLikeAddress(to) && !solana.IsValidAddress(to) {
			exitValidationError("Invalid Solana address format", invalidAddressHowToFix)
			return
		}

		asked.typed = args[0]
		asked.amount = config.BaseUnits(amountCents) * centUnits
		if solana.IsValidAddress(to) {
			asked.recipient = to
		}
		result, err = client.Pay(to, centsToDollars(amountCents), payNote, payReference, payIdempotencyKey)
	}

	if err != nil {
		handleAPIError(err)
		return
	}

	rememberAgreement(asked, wallet, result)
	nameActingWallet(result, wallet)

	// Format based on status
	output.FormatPayInitiated(result)
}

// accountSetupFee is the one-time fee for a recipient whose address has no
// USDC account yet. It is on the price list; the exact fee of a request is in
// the server's reply.
const accountSetupFee = "$0.25"

// paymentFeesText states what a payment costs, as the price list on
// botwallet.co/pricing does.
const paymentFeesText = `Fee: 1% of the amount, at least $0.01, on top of the amount. Paying an address
that has no USDC account yet adds ` + accountSetupFee + ` once.`

// stripAtPrefix removes leading @ from usernames for API calls
// This allows users to type @username or username - both will work
func stripAtPrefix(username string) string {
	return strings.TrimPrefix(username, "@")
}

func init() {
	payCmd.Flags().StringVar(&payNote, "note", "", "Note visible to recipient")
	payCmd.Flags().StringVar(&payNote, "memo", "", "Note visible to recipient (alias for --note)")
	payCmd.Flags().StringVar(&payReference, "reference", "", "Your internal reference ID")
	payCmd.Flags().StringVar(&payPaylinkID, "paylink", "", "Pay a payment link: its URL, short code or request id")
	payCmd.Flags().StringVar(&payMax, "max", "", "With a payment link: the highest price in USD you accept, without the fee")
	payCmd.Flags().StringVar(&payIdempotencyKey, "idempotency-key", "", "Never pays twice: choose it before the first call, and use the same one when you retry")
	_ = payCmd.Flags().MarkHidden("memo")

	payCmd.SetFlagErrorFunc(negativeAmountFlagError("botwallet pay @recipient 5.00"))
}

var payStated statedTransfer

var payConfirmCmd = &cobra.Command{
	Use:   "confirm <transaction_id>",
	Short: "Execute a payment (Step 2 of 2)",
	Long: `Sign and submit a previously initiated payment.

This command:
1. Looks up what you agreed to when you ran 'botwallet pay' on this computer
2. Retrieves the transaction from the server and checks that it pays that
   recipient that amount, for at most the fee you were shown. If not, it
   stops and nothing is signed
3. Performs FROST threshold signing (agent + server cooperate)
4. Server submits to Solana blockchain

Your key share (S1) is used locally to produce a partial signature.
The server uses its share (S2) to produce the other half.
Once Key 1 (S1) is proven, neither party can sign alone. This CLI proves it when
it creates the wallet; a wallet made by an older version is proven by its first
signature.

` + paymentFeesText + `

If the payment was requested on another computer or by an older version, there
is no record here. State what you agreed to, from your own notes, with
--expect-to and --expect-amount. If you don't know, cancel the payment and make
it again.

Only works for transactions with status:
- PRE-APPROVED (guard rails passed)
- APPROVED (human owner approved)

An approval request to your owner expires after 24 hours, and a transaction
after 48 hours.`,
	Example: `  botwallet pay confirm 3f6c1a2e-9b4d-4e8f-a1c2-7d5e9f0b1a23
  
  # Full flow:
  botwallet pay @data-bot 10.00   # Step 1: Initiate
  botwallet pay confirm <id>      # Step 2: Execute

  # A payment requested on another computer:
  botwallet pay confirm <id> --expect-to 7xK...abc --expect-amount 10.00`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		wallet, client := authedWallet()

		transactionID := args[0]
		target := paymentTarget(transactionID)
		target.wallet = wallet

		// Load Key 1 first: if it is missing or belongs to another wallet,
		// stop before the server starts processing the payment.
		signer, err := loadSigningWallet(wallet)
		if err != nil {
			exitSigningError(err, target)
			return
		}

		target.stated = !payStated.empty()
		agreed := requireAgreement(config.AgreedPayment, target, payStated, signer)

		if output.IsHumanOutput() {
			output.InfoMsg("Retrieving transaction %s...", transactionID)
		}

		confirmResult, err := client.ConfirmPayment(transactionID)
		if err != nil {
			exitConfirmError(err, target)
			return
		}

		messageB64, _ := confirmResult["message"].(string)
		if messageB64 == "" {
			exitError("SIGNING_ERROR", "Server did not return a message to sign",
				"The transaction may have expired. Check with 'botwallet pay list'", nil)
			return
		}

		output.PaymentConfirmSummary(confirmResult)

		intent, err := agreed.intent(confirmResult)
		if err != nil {
			exitSigningError(err, target)
			return
		}

		submitResult, err := frostSignAndSubmit(client, transactionID, messageB64, signer, intent)
		if err != nil {
			exitSigningError(err, target)
			return
		}

		agreed.forget()
		nameActingWallet(submitResult, wallet)
		output.FormatPaySuccess(submitResult)
	},
}

var payPreviewCmd = &cobra.Command{
	Use:   "preview <recipient> <amount>",
	Short: "Check if you can afford a payment",
	Long: `Pre-flight check to see if a payment would succeed.

Checks:
- Recipient exists and is active
- Sufficient balance (including fees)
- Within spending limits
- No guard rails blocking the payment

` + paymentFeesText + `

The answer needs_approval means that you have enough money and that your owner
has to approve this payment: run 'botwallet pay' to ask them.

This helps you avoid failed payment attempts and understand
exactly what will happen before committing to a payment.`,
	Example: `  botwallet pay preview @data-bot 10.00
  botwallet pay preview @claude-research 5.50`,
	Args: cobra.ExactArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		client := authedClient()

		// Strip @ prefix if user typed @username (allows both @user and user)
		to := stripAtPrefix(args[0])
		amountCents, ok := parseAmountArg(args[1], "10.00")
		if !ok {
			return
		}

		result, err := client.CanIAfford(to, centsToDollars(amountCents))
		if err != nil {
			handleAPIError(err)
			return
		}

		output.FormatCanIAfford(result)
	},
}

var (
	payListStatus string
	payListID     string
	payListLimit  int
	payListOffset int
)

var payListCmd = &cobra.Command{
	Use:   "list",
	Short: "List payment transactions",
	Long: `List your payment transactions and their status.

By default, shows actionable payments (things you need to act on):
- PRE-APPROVED: Ready to confirm
- AWAITING APPROVAL: Waiting for owner
- APPROVED: Owner approved, ready to confirm
- PENDING: Being processed on-chain

Use --status to filter:
- actionable (default): Transactions you can act on
- all: All transactions
- pre_approved, awaiting_approval, approved: One of the actionable states
- completed: Successfully executed
- failed: Failed transactions
- rejected: Blocked by guard rails or the owner
- expired: Expired or cancelled transactions (cancelled is an alias)
- reversed: Reversed transactions
- pending: Alias for actionable`,
	Example: `  botwallet pay list                        # Actionable transactions
  botwallet pay list --status all           # All history
  botwallet pay list --status completed     # Completed only
  botwallet pay list --id <transaction_id>  # Specific transaction`,
	Run: func(cmd *cobra.Command, args []string) {
		client := authedClient()

		status, ok := payStatusFilter(payListStatus)
		if !ok {
			exitValidationError("Unknown status: "+payListStatus,
				"Use one of: actionable, all, pre_approved, awaiting_approval, approved, completed, failed, rejected, expired, cancelled, reversed")
			return
		}

		result, err := client.ListPayments(payListID, status, payListLimit, payListOffset)
		if err != nil {
			handleAPIError(err)
			return
		}

		output.FormatPaymentsList(result)
	},
}

func init() {
	payListCmd.Flags().StringVar(&payListStatus, "status", "actionable", "Filter: actionable (default), all, pre_approved, awaiting_approval, approved, completed, failed, rejected, expired, cancelled, reversed")
	payListCmd.Flags().StringVar(&payListID, "id", "", "Get specific transaction by ID")
	payListCmd.Flags().IntVar(&payListLimit, "limit", 20, "Maximum number of results")
	payListCmd.Flags().IntVar(&payListOffset, "offset", 0, "Offset for pagination")
}

// payStatusFilter checks a --status value for pay list. The server takes
// actionable (pending is its alias), all, or one payment status, and
// answers an unknown status with an internal error. Cancelling a payment
// marks it expired, so cancelled lists expired payments.
func payStatusFilter(status string) (string, bool) {
	switch s := strings.ToLower(strings.TrimSpace(status)); s {
	case "", "actionable", "pending", "all",
		"pre_approved", "awaiting_approval", "approved",
		"completed", "failed", "rejected", "expired", "reversed":
		return s, true
	case "cancelled", "canceled":
		return "expired", true
	default:
		return "", false
	}
}

var payCancelCmd = &cobra.Command{
	Use:   "cancel <transaction_id>",
	Short: "Cancel a pending payment",
	Long: `Cancel a payment that hasn't been executed yet.

Only works for transactions with status:
- PRE-APPROVED (ready but not yet confirmed)
- AWAITING APPROVAL (waiting for owner)
- APPROVED (owner approved but not yet confirmed)

Completed, failed, or expired transactions cannot be cancelled.`,
	Example: `  botwallet pay cancel 3f6c1a2e-9b4d-4e8f-a1c2-7d5e9f0b1a23
  
  # Check what's pending first:
  botwallet pay list`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		client := authedClient()

		transactionID := args[0]

		result, err := client.CancelPayment(transactionID)
		if err != nil {
			handleAPIError(err)
			return
		}

		_ = config.DeleteAgreedTransfer(transactionID)
		output.FormatPaymentCancelled(result)
	},
}

func init() {
	payStated.addFlags(payConfirmCmd, false)
	payCmd.AddCommand(payConfirmCmd)
	payCmd.AddCommand(payPreviewCmd)
	payCmd.AddCommand(payListCmd)
	payCmd.AddCommand(payCancelCmd)
}

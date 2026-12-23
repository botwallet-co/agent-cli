package cmd

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/output"
	"github.com/botwallet-co/agent-cli/solana"
)

var withdrawIdempotencyKey string
var withdrawReason string

var withdrawCmd = &cobra.Command{
	Use:   "withdraw [amount] [address]",
	Short: "Withdraw USDC to a Solana address (two-step flow)",
	Long: `Withdraw USDC from your wallet to an external Solana address.

STEP 1: botwallet withdraw 50.00 <address> --reason "..."
        Creates a withdrawal request, returns withdrawal_id
        All withdrawals require owner approval.

STEP 2: After your owner approves, run:
        botwallet withdraw confirm <withdrawal_id>
        Signs the transaction locally (FROST) and submits to Solana.

` + withdrawalFeesText + `

Use the recipient's wallet address, not a USDC token account address:
USDC sent to a token account address may be lost.

Subcommands:
  confirm   Sign and submit an approved withdrawal (Step 2)
  get       Check the status of a withdrawal`,
	Example: `  # Two-step withdrawal flow:
  botwallet withdraw 50.00 7xKXtR9... --reason "Pay hosting"  # Step 1
  botwallet withdraw confirm <withdrawal_id>                   # Step 2

  # Check status:
  botwallet withdraw get <withdrawal_id>`,
	Args: cobra.RangeArgs(0, 2),
	Run:  runWithdrawDefault,
}

// withdrawalFeesText states what a withdrawal costs (see paymentFeesText).
const withdrawalFeesText = `Fee: 3% of the amount, on top of the amount. Withdrawing to an address that has
no USDC account yet adds ` + accountSetupFee + ` once.`

func runWithdrawDefault(cmd *cobra.Command, args []string) {
	if len(args) < 2 {
		_ = cmd.Help()
		return
	}

	wallet, client := authedWallet()

	amountCents, ok := parseAmountArg(args[0], "50.00")
	if !ok {
		return
	}

	toAddress := args[1]

	if !solana.IsValidAddress(toAddress) {
		exitValidationError("Invalid Solana address format", invalidAddressHowToFix)
		return
	}

	if strings.TrimSpace(withdrawReason) == "" {
		exitValidationError("--reason is required for withdrawals", "Example: botwallet withdraw 50.00 <address> --reason \"Pay hosting\"")
		return
	}

	result, err := client.Withdraw(centsToDollars(amountCents), toAddress, withdrawReason, withdrawIdempotencyKey)
	if err != nil {
		handleAPIError(err)
		return
	}

	rememberAgreement(askedTransfer{
		kind: config.AgreedWithdrawal, typed: toAddress, recipient: toAddress,
		amount: config.BaseUnits(amountCents) * centUnits,
	}, wallet, result)
	nameActingWallet(result, wallet)

	output.FormatWithdraw(result)
}

func init() {
	withdrawCmd.Flags().StringVar(&withdrawIdempotencyKey, "idempotency-key", "", "Never withdraws twice: choose it before the first call, and use the same one when you retry")
	withdrawCmd.Flags().StringVar(&withdrawReason, "reason", "", "Reason for the withdrawal (required)")

	withdrawCmd.SetFlagErrorFunc(negativeAmountFlagError("botwallet withdraw 50.00 <address> --reason \"...\""))
}

var withdrawStated statedTransfer

var withdrawConfirmCmd = &cobra.Command{
	Use:   "confirm <withdrawal_id>",
	Short: "Execute an approved withdrawal (Step 2 of 2)",
	Long: `Sign and submit a previously approved withdrawal.

This command:
1. Looks up what you agreed to when you ran 'botwallet withdraw' on this computer
2. Retrieves the withdrawal transaction from the server and checks that it
   pays that address that amount, for at most the fee you were shown. If
   not, it stops and nothing is signed
3. Performs FROST threshold signing (agent + server cooperate)
4. Server submits to Solana blockchain

` + withdrawalFeesText + `

If the withdrawal was requested on another computer or by an older version,
there is no record here. State what you agreed to, from your own notes, with
--expect-to and --expect-amount, or make a new request.

Only works for withdrawals with status APPROVED (owner has approved).
Withdrawals expire after 48 hours.`,
	Example: `  botwallet withdraw confirm 3f6c1a2e-9b4d-4e8f-a1c2-7d5e9f0b1a23

  # Full flow:
  botwallet withdraw 50.00 <address> --reason "..."  # Step 1
  # ... owner approves on dashboard ...
  botwallet withdraw confirm <withdrawal_id>          # Step 2`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		wallet, client := authedWallet()

		withdrawalID := args[0]
		target := withdrawalTarget(withdrawalID)
		target.wallet = wallet

		// Load Key 1 first: if it is missing or belongs to another wallet,
		// stop before the server starts processing the withdrawal.
		signer, err := loadSigningWallet(wallet)
		if err != nil {
			exitSigningError(err, target)
			return
		}

		target.stated = !withdrawStated.empty()
		agreed := requireAgreement(config.AgreedWithdrawal, target, withdrawStated, signer)

		if output.IsHumanOutput() {
			output.InfoMsg("Retrieving withdrawal %s...", withdrawalID)
		}

		confirmResult, err := client.ConfirmWithdrawal(withdrawalID)
		if err != nil {
			exitConfirmError(err, target)
			return
		}

		messageB64, _ := confirmResult["message"].(string)
		if messageB64 == "" {
			exitError("SIGNING_ERROR", "Server did not return a message to sign",
				"The withdrawal may have expired or not yet been approved. Check with 'botwallet withdraw get'", nil)
			return
		}

		output.WithdrawalConfirmSummary(confirmResult)

		intent, err := agreed.intent(confirmResult)
		if err != nil {
			exitSigningError(err, target)
			return
		}

		submitResult, err := frostSignAndSubmit(client, withdrawalID, messageB64, signer, intent)
		if err != nil {
			exitSigningError(err, target)
			return
		}

		agreed.forget()
		nameActingWallet(submitResult, wallet)
		output.FormatWithdrawSuccess(submitResult)
	},
}

var withdrawGetCmd = &cobra.Command{
	Use:   "get <withdrawal-id>",
	Short: "Check status of a withdrawal",
	Long: `Check the status of a withdrawal.

Shows whether the withdrawal is:
- awaiting_approval: Waiting for owner approval
- approved: Owner approved — ready to confirm
- pending: FROST signing in progress
- completed: Successfully sent (includes Solana transaction ID)
- failed: Something went wrong`,
	Example: `  botwallet withdraw get <withdrawal_id>`,
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		client := authedClient()

		withdrawalID := args[0]

		result, err := client.GetWithdrawal(withdrawalID)
		if err != nil {
			handleAPIError(err)
			return
		}

		output.FormatWithdrawal(result)
	},
}

// invalidAddressHowToFix explains what a valid address looks like.
const invalidAddressHowToFix = "A Solana address is 32-44 base58 characters (no 0, O, I or l) that decode to 32 bytes. Use the recipient's wallet address, not a token account address"

func init() {
	withdrawStated.addFlags(withdrawConfirmCmd, false)
	withdrawCmd.AddCommand(withdrawConfirmCmd)
	withdrawCmd.AddCommand(withdrawGetCmd)
}

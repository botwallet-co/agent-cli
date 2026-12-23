package cmd

import (
	"github.com/botwallet-co/agent-cli/output"
	"github.com/botwallet-co/agent-cli/solana"
	"github.com/botwallet-co/agent-cli/solana/txcheck"
)

// centUnits is one cent of USDC in base units.
const centUnits = 10_000

// signingIntent is what the transaction must do, from what the agent agreed
// to (agreed_transfer.go). Key 1 signs only a message that does exactly this
// (see package txcheck).
type signingIntent struct {
	network   string // cluster, e.g. "mainnet-beta"
	recipient string // wallet (owner) address that receives the payment
	amount    uint64 // in base units
	maxFee    uint64 // in base units
}

// checkMessage refuses message unless it is the payment intent describes,
// sent from wallet.
func checkMessage(message []byte, wallet solana.PublicKey, intent *signingIntent) error {
	mint, ok := solana.USDCMint(intent.network)
	if !ok {
		return txcheck.Refuse("the server reports network %q, which this CLI does not pay on", intent.network)
	}
	recipient, err := solana.PublicKeyFromBase58(intent.recipient)
	if err != nil {
		return txcheck.Refuse("the recipient address is not valid (%q)", intent.recipient)
	}
	checked, err := txcheck.Verify(message, txcheck.Expectation{
		Wallet:    wallet,
		Mint:      solana.MustPublicKeyFromBase58(mint),
		Recipient: recipient,
		MinAmount: intent.amount,
		MaxAmount: intent.amount,
		MaxFee:    intent.maxFee,
	})
	if err != nil {
		return err
	}
	if output.IsHumanOutput() {
		fee := "no fee"
		if checked.Fee != nil {
			fee = "a " + txcheck.FormatUSDC(checked.Fee.Amount) + " USDC fee"
		}
		output.InfoMsg("Checked the transaction: %s USDC to %s, plus %s.",
			txcheck.FormatUSDC(checked.Payment.Amount), intent.recipient, fee)
	}
	return nil
}

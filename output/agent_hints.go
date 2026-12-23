package output

import (
	"fmt"
	"regexp"
)

// =============================================================================
// Agent-Facing JSON Fields
// =============================================================================
// What the JSON output adds to the API result for agents: next steps,
// key_safety, ready_to_confirm, agent_hint, action_required and send_to_email.
// SKILL.md and 'botwallet docs' tell agents to follow these fields, so
// their names and meaning are part of the CLI's contract. Each function
// returns a new map; the API result is left as it was.

// registerNextStep is what the agent should tell its human right after
// registering. Keep it calm and factual: claim codes expire 48 hours after
// registration, and the owner controls spending once they claim.
const registerNextStep = "Share the claim_url and claim_code with your human now and tell them the code expires in 48 hours. " +
	"Explain in plain words: this is a spending account they will own; after claiming they can set how much you may spend without asking, add money, and withdraw any time. " +
	"Don't make payments until they've claimed it and set an allowance."

// registerKeySafety is what the agent must pass on about the keys right after
// registering, before any money is added. The setup prompt on botwallet.co
// and in the dashboard relies on the CLI saying this.
const registerKeySafety = "Key 1 of this wallet is stored only on this machine. " +
	"If this machine is temporary or is reset between tasks, tell your human now. " +
	"Before anyone adds money, they should make the backup: open this agent in the Botwallet dashboard, then ⋯, then Backup, " +
	"and save both sets of 12 words (yours, Key 1, and Botwallet's). " +
	"To withdraw they type only your 12 words; to get the money back without Botwallet they need both sets."

// registerOnClaimed is what the agent may do once the human has claimed the
// wallet. A sample payment link is only an offer, never a request for money,
// and nothing is created or emailed unless the human wants it.
const registerOnClaimed = "When your human confirms they've claimed the wallet, thank them. " +
	"You may offer to show a small sample payment link. Create one with 'botwallet paylink create' only if they want it, " +
	"don't email it to them, and tell them that they don't need to pay it."

// approvalAgentHint is the agent_hint for anything waiting on the owner's
// approval. Approving never executes anything by itself: the agent has to
// come back and run confirm_command (which co-signs) once the owner approves.
// what names the action, e.g. "payment" or "withdrawal".
func approvalAgentHint(what string, data map[string]interface{}) string {
	checkCmd := "botwallet approval status <approval_id>"
	if approvalID := getString(data, "approval_id"); approvalID != "" {
		checkCmd = "botwallet approval status " + approvalID
	}
	return fmt.Sprintf("Send the approval_url to your human owner and tell them that approving does not send the %s by itself: "+
		"once they approve, you must come back and run confirm_command to complete it. "+
		"Save approval_id to persistent memory and check '%s' periodically until it is approved. "+
		"Approvals expire after 24 hours.", what, checkCmd)
}

// withAgentFields returns a copy of data to add agent fields to.
func withAgentFields(data map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(data)+2)
	for k, v := range data {
		out[k] = v
	}
	return out
}

// registerForAgent is the JSON output of a new wallet: only what matters
// now, with the next step for the agent's human.
func registerForAgent(data map[string]interface{}) map[string]interface{} {
	clean := map[string]interface{}{
		"success":     true,
		"wallet_name": data["username"],
		"wallet_id":   data["wallet_id"],
		"status":      "unclaimed",
		"claim_url":   data["claim_url"],
		"claim_code":  data["claim_code"],
		"pledged_to":  data["pledged_to"],
		"next_step": map[string]interface{}{
			"action":     registerNextStep,
			"claim_url":  data["claim_url"],
			"claim_code": data["claim_code"],
		},
		"key_safety": registerKeySafety,
		"on_claimed": registerOnClaimed,
	}

	if claimExpiresAt := getString(data, "claim_expires_at"); claimExpiresAt != "" {
		clean["claim_expires_at"] = claimExpiresAt
	}

	localName, defaultWallet := getString(data, "local_name"), getString(data, "default_wallet")
	if localName != "" {
		clean["wallet"] = localName
		clean["is_default"] = localName == defaultWallet
	}
	if note := notDefaultNote(localName, defaultWallet); note != "" {
		clean["note"] = note
	}
	return clean
}

// notDefaultNote says how to use a new or imported wallet that did not become
// the default, or "" when it did.
func notDefaultNote(localName, defaultWallet string) string {
	if localName == "" || defaultWallet == "" || localName == defaultWallet {
		return ""
	}
	return fmt.Sprintf("The default wallet is still '%s', so commands use that one. To use this wallet, add --wallet %s to each command "+
		"or set BOTWALLET_WALLET=%s. 'botwallet wallet use %s' makes it the default for every agent on this computer.",
		defaultWallet, localName, localName, localName)
}

// infoForAgent adds action_required to the wallet info of an unclaimed
// wallet: most operations are blocked until a human claims it.
func infoForAgent(data map[string]interface{}) map[string]interface{} {
	out := withAgentFields(data)
	if status, ok := data["status"].(string); ok && status == "unclaimed" {
		out["action_required"] = map[string]interface{}{
			"status":             "WALLET_BLOCKED",
			"reason":             "Wallet is unclaimed - most operations are blocked until a human claims it",
			"what_to_tell_human": fmt.Sprintf("Please claim my wallet on Botwallet at %s using code %s", data["claim_url"], data["claim_code"]),
			"claim_url":          data["claim_url"],
			"claim_code":         data["claim_code"],
			"expires_at":         data["claim_expires_at"],
		}
	}
	return out
}

// initiatedForAgent adds ready_to_confirm, and agent_hint while the owner
// has to approve, to a payment intent (pay, x402 fetch). what names it in
// the hint, e.g. "payment".
func initiatedForAgent(what string, data map[string]interface{}) map[string]interface{} {
	out := withAgentFields(data)
	switch getString(data, "status") {
	case "pre_approved", "approved":
		out["ready_to_confirm"] = true
	case "awaiting_approval":
		out["ready_to_confirm"] = false
		out["agent_hint"] = approvalAgentHint(what, data)
	case "rejected", "blocked":
		out["ready_to_confirm"] = false
	}
	return out
}

// needsApprovalText is the answer of pay preview when the money is there and
// the owner has to approve.
const needsApprovalText = "You have enough money. Your owner has to approve this payment."

// payCommand is the pay command for a previewed payment.
func payCommand(data map[string]interface{}) string {
	to, amount := getString(data, "to"), getFloat(data, "amount_usdc", "amount")
	if !recipientPattern.MatchString(to) || amount <= 0 {
		return "botwallet pay <recipient> <amount>"
	}
	if len(to) < 32 { // a username, not an address
		to = ensureAtPrefix(to)
	}
	return fmt.Sprintf("botwallet pay %s %.2f", to, amount)
}

// recipientPattern is a username or address that is safe in a command.
var recipientPattern = regexp.MustCompile(`^@?[A-Za-z0-9][A-Za-z0-9_-]*$`)

// affordForAgent explains the answer needs_approval of pay preview: can_pay is
// false although the money is there.
func affordForAgent(data map[string]interface{}) map[string]interface{} {
	if getBool(data, "can_pay") || getString(data, "reason") != "needs_approval" {
		return data
	}
	out := withAgentFields(data)
	out["enough_money"] = true
	out["agent_hint"] = needsApprovalText + " Don't ask for funds: run '" + payCommand(data) +
		"', then send your owner the approval_url it returns."
	return out
}

// withdrawalForAgent adds ready_to_confirm (always false: the owner has to
// approve every withdrawal) and the approval agent_hint.
func withdrawalForAgent(data map[string]interface{}) map[string]interface{} {
	out := withAgentFields(data)
	out["ready_to_confirm"] = false
	if getString(data, "approval_id") != "" {
		out["agent_hint"] = approvalAgentHint("withdrawal", data)
	}
	return out
}

// paymentRequestForAgent adds send_to_email, the command that sends a new
// paylink as an invoice.
func paymentRequestForAgent(data map[string]interface{}) map[string]interface{} {
	out := withAgentFields(data)
	if requestID := getString(data, "request_id"); requestID != "" {
		out["send_to_email"] = fmt.Sprintf("To email as invoice: botwallet paylink send %s --to recipient@example.com", requestID)
	}
	return out
}

// renamedForAgent adds a note that the username did not change.
func renamedForAgent(data map[string]interface{}) map[string]interface{} {
	out := withAgentFields(data)
	out["note"] = fmt.Sprintf("Display name updated. Your username @%s is unchanged.", data["username"])
	return out
}

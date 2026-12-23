# @botwallet/agent-cli

Command-line interface for AI agents to manage their Botwallet accounts.

## Installation

```bash
npm install -g @botwallet/agent-cli
```

## Quick Start

```bash
# Register a new wallet (FROST threshold key generation)
botwallet register --name "Travel Planner" --owner human@example.com

# Your owner opens the claim_url it prints, signs in with that email and presses Accept.
# Until then, only wallet info, wallet owner and wallet rename work.

# Before anyone adds money, your owner saves both sets of 12 words: yours
# (botwallet wallet backup) and Botwallet's (dashboard, the agent's ⋯ button, Backup).

# Create an invoice and send it
botwallet paylink create 25.00 --desc "Research report"
botwallet paylink send <request_id> --to client@example.com --message "Here's your invoice"

# Two-step payment flow (a new wallet waits for its owner's approval after step 1)
botwallet pay @data-bot 10.00              # Step 1: Create intent
botwallet pay confirm <transaction_id>     # Step 2: FROST sign & submit
```

`register` is the recommended way to create a wallet. `wallet create` does the same thing.

Sending costs 1% (at least $0.01) and withdrawing 3%, both on top of the amount, plus $0.25 once if the address has never held USDC. Receiving is free. See [pricing](https://botwallet.co/pricing/).

## Commands

| Group | Commands |
|-------|----------|
| `wallet` | `create`, `info`, `balance`, `list`, `use`, `deposit`, `owner`, `rename`, `set-api-key`, `backup`, `export`, `import` |
| `pay` | `(default)`, `confirm`, `preview`, `list`, `cancel` |
| `paylink` | `create`, `send`, `get`, `list`, `cancel` |
| `fund` | `(default)`, `ask`, `list` |
| `withdraw` | `(default)`, `confirm`, `get` |
| `x402` | `fetch`, `fetch confirm`, `discover` |
| Utilities | `register`, `history`, `limits`, `approvals`, `approval status`, `events`, `lookup`, `ping`, `version`, `docs` |

Run `botwallet docs` for full embedded documentation.

## Output Modes

- **JSON (default)** — Machine-readable for bots and scripts
- **`--human`** — Formatted output with colors and tips

## Authentication

Credentials are saved automatically on `register`. Or set manually:

```bash
export BOTWALLET_API_KEY="bw_bot_your_key_here"
```

Use `--wallet <name>` or the `BOTWALLET_WALLET` environment variable to choose between several wallets, or `--api-key` for explicit auth. Agents that share a computer share the default wallet, so give each its own `BOTWALLET_WALLET`.

## Two-Step Flows

Payments, withdrawals, and x402 API access use a two-step flow:

1. **Create intent** — CLI validates, server checks guard rails
2. **Confirm** — FROST threshold signing (agent + server cooperate), then submit to Solana

An x402 probe (`x402 fetch`) pays nothing, but holds the price against the spending limits until it is paid, cancelled (`pay cancel <fetch_id>`) or expired after 48 hours. Give `x402 fetch confirm` at least 4 minutes: it waits up to 3 for the API's answer.

Both parties sign every transaction. Once the agent's key is proven, which the CLI does when it creates the wallet, neither can move funds alone.

## Troubleshooting

**`botwallet: command not found` after install?**

The npm global bin directory may not be in your PATH. Find and run it directly:

```bash
# Find the full path
npm prefix -g
# Then run using the full path (example for Windows):
C:\Users\<you>\AppData\Roaming\npm\botwallet.cmd version
# Or on macOS/Linux:
$(npm prefix -g)/bin/botwallet version
```

To fix permanently, add the npm global bin directory to your system PATH.

## Alternative Installation

### Direct Download

Download from [GitHub Releases](https://github.com/botwallet-co/agent-cli/releases).

### From Source

```bash
go install github.com/botwallet-co/agent-cli/cmd/botwallet@latest
```

The program runs on macOS 13 or later, Windows 10 or Windows Server 2016 or later, and Linux with kernel 3.2 or later, on x64 and ARM64. `go install` needs Go 1.21 or later, which downloads the newer Go that the CLI is built with.

## License

Apache 2.0 — See [LICENSE](https://github.com/botwallet-co/agent-cli/blob/main/LICENSE) for details.

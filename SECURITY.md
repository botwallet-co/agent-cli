# Security Policy

## Supported Versions

| Version | Supported |
|---|---|
| Latest beta/release | Yes |
| Older versions | No — please upgrade |

## Reporting a Vulnerability

**Do not open a public GitHub issue for security vulnerabilities.**

If you discover a security vulnerability in the Botwallet CLI, please report it responsibly:

**Email:** info@botwallet.co

Include:
- Description of the vulnerability
- Steps to reproduce
- Potential impact
- Suggested fix (if any)

## What to Expect

- **Acknowledgment** within 48 hours
- **Assessment** within 5 business days
- **Fix or mitigation** timeline communicated after assessment
- **Credit** in the release notes (unless you prefer anonymity)

## Scope

This policy covers the Botwallet CLI (`agent-cli`) and its npm package (`@botwallet/agent-cli`).

Vulnerabilities in the following are in scope:
- Local credential storage (`~/.botwallet/`)
- FROST threshold signing implementation
- API communication and TLS handling
- Key material handling in memory
- The npm postinstall binary download mechanism

Out of scope:
- The Botwallet backend API (report separately to info@botwallet.co)
- Third-party dependencies (report upstream, but let us know)
- Social engineering attacks

## Security Design

The Botwallet CLI is built with the following security principles:

- **No secrets in source code** — API keys and credentials are stored locally in `~/.botwallet/` (or `$BOTWALLET_HOME`), never hardcoded
- **Local storage is not encrypted** — `config.json` (API keys) and `seeds/*.seed` (Key 1, the agent's key share) are plain files. They are protected only by file permissions: 0600 files in 0700 folders on macOS and Linux, and on Windows an access list for your user, SYSTEM and Administrators on folders the CLI creates. `botwallet wallet info` warns when other accounts can read them. Anyone who can read these files as your user can use the wallet within its limits.
- **FROST threshold signing** — Once Key 1 is proven, neither the CLI nor the server can sign transactions alone: both must cooperate. The CLI proves Key 1 when it creates a wallet; a wallet made by an older version is proven by its first signature.
- **Checks before signing** — The CLI decodes each transaction before its key share signs, and signs only a USDC transfer from the wallet into the recipient's associated (standard) USDC account, for the amount the agent agreed to, plus at most the fee it was shown. The agreed recipient, amount and fee are recorded in `~/.botwallet/agreed/` when the agent makes the request. Without a record the agent has to state them (`--expect-to`, `--expect-amount`). The MCP server and the signing page apply the same rules.
- **No second payment by mistake** — A payment or withdrawal that was sent but is not confirmed on Solana yet is reported as pending, with its Solana signature and the command that shows how it ends, never as a failure. An `--idempotency-key` sent again returns the request first made with it instead of making a second one.
- **Frozen wallets can't send** — While the owner has frozen the wallet, Botwallet refuses to build or co-sign any payment, withdrawal or paid API call (`WALLET_SUSPENDED`), including ones approved before the freeze.
- **Wallet export is a short-lived transfer file** — A `.bwlt` file holds the API key and Key 1, encrypted with AES-256-GCM under a random 256-bit key that the Botwallet server keeps. The file carries the export ID, and the server gives the key to whoever presents that ID, without other authentication, up to 5 times within 24 hours of the export. After that the file can no longer be decrypted. There is no passphrase: treat a `.bwlt` file like the wallet itself while it is valid, and do not keep it as a backup.
- **No telemetry** — The CLI does not phone home or collect usage data
- **Text from other parties is marked** — JSON results list the fields that other people or APIs wrote under `untrusted`. In `--human` mode control characters are removed from them.
- **The API key goes to HTTPS only** — The CLI refuses an API URL that is not `https://` (`http://` works only for localhost).
- **x402 requests stay on the public internet** — `x402 fetch` refuses private, loopback and link-local addresses, also when a host name points to one. Your own headers don't follow a redirect to another site.
- **Checked downloads** — The npm package contains the SHA-256 checksums of its release's binaries, and installs only a binary that matches.
- **Network destinations** — The CLI connects to:
  - `api.botwallet.co` (configurable with `--api-url` or `BOTWALLET_API_URL`)
  - the x402 API URLs you fetch with `x402 fetch`
  - the x402 facilitator for `x402 discover --bazaar` (Coinbase CDP by default; `--facilitator` or `X402_FACILITATOR_URL` changes it)
  - GitHub Releases, when the npm package or the install scripts download the binary

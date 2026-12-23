// =============================================================================
// Botwallet CLI Configuration - Multi-Wallet Support
// =============================================================================
// Handles secure storage of multiple wallet credentials:
// - API keys stored in config.json (0600 permissions)
// - Key shares (S1) stored separately in seeds/ folder (0600 permissions)
// - Key shares are NEVER printed to stdout during normal operation
//
// Directory structure (set BOTWALLET_HOME to use another folder):
//   ~/.botwallet/
//   ├── config.json          # Wallet registry + API keys (0600)
//   ├── config.lock          # Exists only while a command updates these files (lock.go)
//   ├── pending-*.json       # Only if a new wallet could not be added to config.json
//   ├── agreed/              # What the agent agreed to pay (0700), see below
//   │   └── <id>.json        # One request that is not confirmed yet (0600)
//   ├── .backup-nonce        # Temporary backup nonce (auto-deleted)
//   └── seeds/               # Key share folder (0700)
//       ├── my-bot.seed      # Individual key share files (0600, never overwritten)
//       ├── test-bot.seed
//       └── unregistered-<address>.seed  # Key 1 of a create whose outcome was unknown
//
// API Key Priority (see ResolveWallet):
// 1. --api-key flag (highest priority)
// 2. BOTWALLET_API_KEY (or BW_API_KEY) environment variable
// 3. --wallet flag, else BOTWALLET_WALLET (selects wallet from config)
// 4. Default wallet from config file
// A wallet named together with a key from 1 or 2 must be the key's wallet.
//
// Creating or importing a wallet makes it the default only when there is no
// default wallet yet. Programs that share config.json keep the fields they do
// not know, and do not write a file whose version is higher than theirs.
//
// Files: paths.go (the folder), store.go (config.json), seeds.go (Key 1
// files), newwallet.go (storing a new wallet), wallets.go (listing and
// editing wallets), resolve.go (which wallet a command acts as), backup.go
// (the backup confirmation code), lock.go (lock and safe writes), private.go
// (who may read the files), agreed.go (agreed transfers), bwlt.go and
// crypto.go (.bwlt transfer files).
//
// =============================================================================
// Agreed transfers
// =============================================================================
// Key 1 signs only what the agent agreed to. The command that starts a
// transfer (pay, withdraw, x402 fetch) records it in agreed/<id>.json, and the
// command that signs it (confirm) checks the server's transaction against that
// record. The MCP server reads and writes the same files by the same rules.
// testdata/agreed-transfer.json holds examples that both run as tests.
//
// Format, version 1. Amounts are USDC base units (1 USDC = 1,000,000) as
// strings of decimal digits; times are RFC 3339 in UTC; <id> matches
// [A-Za-z0-9][A-Za-z0-9_-]{0,99}:
//
//	{
//	  "version": 1,
//	  "id": "...",               the server's transaction_id, withdrawal_id or fetch_id
//	  "kind": "payment",         or "withdrawal", "x402"
//	  "wallet": "...",           deposit address of the wallet that pays; "" if not on file
//	  "network": "mainnet-beta", or "devnet"; "" if the reply named none
//	  "recipient_input": "@bob", the recipient as the agent gave it (name, address, link, code)
//	  "recipient": "...",        the wallet address it stands for
//	  "amount": "10000000",      what the recipient gets
//	  "fee": "100000",           the fee shown, without the setup fee
//	  "setup_fee": "0",          the one-time account setup fee shown
//	  "x402": {                  only for kind x402
//	    "url": "...",            the URL that asked for payment
//	    "method": "GET",         the method of the probe
//	    "network": "solana",     the network name in the API's offer
//	    "idempotency_key": "...", optional: the key x402_prepare was sent with, so
//	                             the same probe finds this payment again
//	    "max_timeout_seconds": 60, optional: maxTimeoutSeconds of the API's offer
//	    "had_headers": true,     optional: the probe sent headers the agent gave
//	    "had_body": true         optional: the probe sent a body
//	  },
//	  "created_at": "...",
//	  "expires_at": "...",
//	  "message_at": "..."        only x402: when the server first handed out the transaction
//	}
//
// Recording, when the server has created the request:
//
//  1. What the agent gave wins. The amount in the reply must equal the amount
//     asked for, and the address in it an address asked for; for x402, the
//     address, network and exact price are those of the API's own 402 answer,
//     and the reply's amount is that price rounded up to a cent. If they
//     differ, there is no record and the command fails.
//  2. What only the reply knows is recorded as it was shown to the agent: the
//     address behind a name, the amount and address of a payment link, the fee.
//  3. The fee must be within the fee ceiling: 5% of the amount (10% for a
//     withdrawal) plus 0.50 USDC. The setup fee alone may be at most 0.50 USDC.
//  4. The record expires when the request does, and after 48 hours at the
//     latest. A request the server rejected is not recorded.
//
// Confirming:
//
//  1. Find the record before asking the server for anything. An expired one,
//     and one that can't be read, count as none. It must be of the same kind,
//     and of the same wallet if both addresses are known.
//  2. The confirm reply must name the recorded address, amount (rounded up to
//     a cent for x402), network if recorded, and URL (x402), and a fee of at
//     most fee + setup_fee and within the fee ceiling. A setup fee it names may
//     be at most 0.50 USDC.
//  3. The transaction must pay exactly amount to the recipient's associated
//     USDC account, and at most the confirm reply's fee besides (package
//     txcheck). Otherwise nothing is signed.
//  4. Without a record the agent states the recipient's address and the amount
//     (--expect-to, --expect-amount, for x402 also --expect-url), and rules 2
//     and 3 apply to those. The fee may then be at most --expect-fee, or by
//     default the published fee (1% and at least 0.01 USDC, 3% for a
//     withdrawal, rounded up to a cent) plus 0.51 USDC for rounding and a
//     recipient account. Stated values never come from the server's reply:
//     without them nothing is signed.
//  5. With a record, stated values must agree with it; a lower fee counts.
//     URLs are compared as EncodeURL (package x402) writes them, so a URL as it
//     was typed and the same one encoded agree.
//  6. An x402 confirm whose reply says "resumed" gets the transaction of an
//     earlier confirm. It is signed only within 60 seconds of message_at.
//
//  7. An x402 record with had_headers or had_body: the paid request must be
//     given headers, or a body (an empty one counts when it is stated), before
//     the server is asked. The record never holds their contents.
//  8. The paid request waits max_timeout_seconds plus 10 seconds for the API's
//     whole answer, at least 30 and at most 180 seconds, and 180 when the record
//     does not say.
//
// The record is deleted once the transfer was sent, was cancelled, or (x402)
// its payment was handed to the API. Expired records are deleted when another
// one is written. Writes and deletes hold the config lock.
// =============================================================================

package config

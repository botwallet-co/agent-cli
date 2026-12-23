package config

import (
	"errors"
	"fmt"
	"os"
)

// =============================================================================
// Wallet Resolution: which wallet a command acts as
// =============================================================================
// A command acts as exactly one wallet. Its API key (the wallet the server
// sees) and its Key 1 file (the wallet that signs) must belong to the same
// wallet, or the CLI could ask the server about one wallet and sign with
// another wallet's key. Rules (the MCP server should follow the same):
//
//  1. The API key comes from, in order: --api-key, BOTWALLET_API_KEY,
//     BW_API_KEY, --wallet, BOTWALLET_WALLET, the default wallet.
//  2. If a wallet is named (--wallet, else BOTWALLET_WALLET) and a key also
//     comes from --api-key or an env var, the key must be that wallet's
//     api_key. Otherwise the command stops with WalletConflictError instead
//     of quietly picking one.
//  3. A key from --api-key or an env var selects the local wallet whose
//     api_key equals it. If none does, server calls still work, but anything
//     that needs Key 1 (signing, export, backup) stops. It never falls back
//     to the default wallet's Key 1.

// WalletEnv is the environment variable that names the wallet to use, like
// --wallet, which wins over it. Agents that share a computer each set their own.
const WalletEnv = "BOTWALLET_WALLET"

// ErrNoWallet means no wallet is configured on this machine.
var ErrNoWallet = errors.New("no wallet configured")

// WalletNotFoundError means that a wallet was named that is not in config.json.
type WalletNotFoundError struct {
	Name      string
	Source    string // WalletEnv if the name comes from there, else ""
	Available []string
}

func (e *WalletNotFoundError) Error() string {
	from := ""
	if e.Source != "" {
		from = " (from " + e.Source + ")"
	}
	return fmt.Sprintf("wallet '%s'%s not found. Available wallets: %v", e.Name, from, e.Available)
}

// WalletConflictError means the wallet named and an API key from --api-key or
// an environment variable point at different wallets.
type WalletConflictError struct {
	Wallet       string // the wallet named
	WalletSource string // "--wallet" or WalletEnv
	KeySource    string // "--api-key", "BOTWALLET_API_KEY" or "BW_API_KEY"
	KeyWallet    string // local wallet that owns the key, "" if none
}

func (e *WalletConflictError) Error() string {
	owner := "a wallet that is not in config.json"
	if e.KeyWallet != "" {
		owner = fmt.Sprintf("wallet '%s'", e.KeyWallet)
	}
	named := e.WalletSource + " " + e.Wallet
	if e.WalletSource == WalletEnv {
		named = WalletEnv + "=" + e.Wallet
	}
	return fmt.Sprintf("%s does not match the API key from %s, which belongs to %s", named, e.KeySource, owner)
}

// NoLocalWalletError means the API key in use (from --api-key or an
// environment variable) belongs to no wallet in config.json, so this
// machine has no Key 1 for it.
type NoLocalWalletError struct {
	KeySource string
}

func (e *NoLocalWalletError) Error() string {
	return fmt.Sprintf("the API key from %s does not belong to any wallet in %s, so Key 1 for it is not on this machine", e.KeySource, ConfigPath())
}

// ResolvedWallet is the wallet a command acts as.
type ResolvedWallet struct {
	APIKey    string       // "" if no key is configured anywhere
	KeySource string       // "--api-key", "BOTWALLET_API_KEY", "BW_API_KEY", "--wallet", WalletEnv or "default wallet"
	LocalName string       // local wallet name; "" if no local wallet has APIKey
	Entry     *WalletEntry // nil if no local wallet has APIKey
	ConfigErr error        // set if config.json could not be read

	dir Dir // the config folder Entry was read from
}

// RequireLocal returns an error unless the wallet's Key 1 is configured on
// this machine.
func (r *ResolvedWallet) RequireLocal() error {
	switch {
	case r.Entry != nil:
		return nil
	case r.ConfigErr != nil:
		return r.ConfigErr
	case r.APIKey != "": // from a flag or the environment: any other source has an Entry
		return &NoLocalWalletError{KeySource: r.KeySource}
	default:
		return ErrNoWallet
	}
}

// SeedPath returns the path of the wallet's Key 1 file. Call RequireLocal first.
func (r *ResolvedWallet) SeedPath() string {
	return walletSeedPath(r.dir, r.LocalName, *r.Entry)
}

// ResolveWallet decides which wallet a command acts as; see the rules above.
// apiKeyFlag and walletFlag are the --api-key and --wallet values.
func ResolveWallet(apiKeyFlag, walletFlag string) (*ResolvedWallet, error) {
	key, source := explicitAPIKey(apiKeyFlag)

	if walletName, walletSource := namedWallet(walletFlag); walletName != "" {
		cfg, dir, err := loadConfig()
		if err != nil {
			return nil, err
		}
		entry, ok := cfg.Wallets[walletName]
		if !ok {
			notFound := &WalletNotFoundError{Name: walletName, Available: walletNames(cfg)}
			if walletSource == WalletEnv {
				notFound.Source = WalletEnv
			}
			return nil, notFound
		}
		if key != "" && key != entry.APIKey {
			return nil, &WalletConflictError{Wallet: walletName, WalletSource: walletSource, KeySource: source, KeyWallet: walletForAPIKey(cfg, key)}
		}
		return &ResolvedWallet{APIKey: entry.APIKey, KeySource: walletSource, LocalName: walletName, Entry: &entry, dir: dir}, nil
	}

	cfg, dir, cfgErr := loadConfig()

	if key != "" {
		// Server calls work with the key alone, so a config problem only
		// matters to commands that need Key 1 (see RequireLocal).
		r := &ResolvedWallet{APIKey: key, KeySource: source, ConfigErr: cfgErr}
		if cfgErr == nil {
			if name := walletForAPIKey(cfg, key); name != "" {
				entry := cfg.Wallets[name]
				r.LocalName, r.Entry, r.dir = name, &entry, dir
			}
		}
		return r, nil
	}

	if cfgErr != nil {
		return &ResolvedWallet{ConfigErr: cfgErr}, nil
	}
	entry, ok := cfg.Wallets[cfg.DefaultWallet]
	if cfg.DefaultWallet == "" || !ok {
		return &ResolvedWallet{}, nil
	}
	return &ResolvedWallet{APIKey: entry.APIKey, KeySource: "default wallet", LocalName: cfg.DefaultWallet, Entry: &entry, dir: dir}, nil
}

// namedWallet returns the local wallet name given by flag or environment, and
// its source.
func namedWallet(walletFlag string) (name, source string) {
	if walletFlag != "" {
		return walletFlag, "--wallet"
	}
	// The name is written out for the variable list made from the sources
	return os.Getenv("BOTWALLET_WALLET"), WalletEnv
}

// ResolveStoredWallet returns the wallet in config.json that a command changes
// the stored API key of. Unlike ResolveWallet it does not stop at a key in the
// environment, which may be the old one: that key only picks its wallet when
// none is named.
func ResolveStoredWallet(walletFlag string) (*ResolvedWallet, error) {
	cfg, dir, err := loadConfig()
	if err != nil {
		return nil, err
	}
	name, source := namedWallet(walletFlag)
	if name == "" {
		if key, keySource := explicitAPIKey(""); key != "" {
			name, source = walletForAPIKey(cfg, key), keySource
		}
	}
	if name == "" {
		name, source = cfg.DefaultWallet, "default wallet"
	}
	entry, ok := cfg.Wallets[name]
	switch {
	case ok:
		return &ResolvedWallet{APIKey: entry.APIKey, KeySource: source, LocalName: name, Entry: &entry, dir: dir}, nil
	case len(cfg.Wallets) == 0:
		return nil, ErrNoWallet
	}
	notFound := &WalletNotFoundError{Name: name, Available: walletNames(cfg)}
	if source == WalletEnv {
		notFound.Source = WalletEnv
	}
	return nil, notFound
}

// APIKeyEnvInUse returns the environment variable an API key comes from, or "".
func APIKeyEnvInUse() string {
	_, name := explicitAPIKey("")
	return name
}

// explicitAPIKey returns a key given by flag or environment, and its source.
func explicitAPIKey(apiKeyFlag string) (key, source string) {
	if apiKeyFlag != "" {
		return apiKeyFlag, "--api-key"
	}
	for _, name := range []string{"BOTWALLET_API_KEY", "BW_API_KEY"} {
		if key := os.Getenv(name); key != "" {
			return key, name
		}
	}
	return "", ""
}

// walletForAPIKey returns the local wallet whose api_key is key, preferring
// the default wallet, or "" if there is none.
func walletForAPIKey(cfg *Config, key string) string {
	if entry, ok := cfg.Wallets[cfg.DefaultWallet]; ok && entry.APIKey == key {
		return cfg.DefaultWallet
	}
	for _, name := range walletNames(cfg) {
		if cfg.Wallets[name].APIKey == key {
			return name
		}
	}
	return ""
}

// GetBaseURL returns the API base URL to use, or "" for the default
// (api.DefaultBaseURL). Sources, in order:
//  1. the --api-url flag (flagValue)
//  2. the BOTWALLET_API_URL environment variable
//  3. base_url in config.json
func GetBaseURL(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}

	if url := os.Getenv("BOTWALLET_API_URL"); url != "" {
		return url
	}

	cfg, err := LoadConfig()
	if err == nil && cfg.BaseURL != "" {
		return cfg.BaseURL
	}

	return ""
}

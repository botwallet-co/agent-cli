package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"strings"
)

// =============================================================================
// Config Structures
// =============================================================================

// configVersion is the config.json format version written: 2 is the
// multi-wallet format.
const configVersion = 2

// WalletEntry represents a single wallet in the config
type WalletEntry struct {
	Username    string `json:"username"`               // Server-assigned username (e.g., "clever-byte-1234")
	DisplayName string `json:"display_name,omitempty"` // User-provided name (e.g., "Research Wallet")
	APIKey      string `json:"api_key"`                // API key for authentication
	PublicKey   string `json:"public_key"`             // Solana public key (deposit address)
	SeedFile    string `json:"seed_file"`              // Relative path to seed file (e.g., "seeds/my-bot.seed")
	CreatedAt   string `json:"created_at"`             // ISO timestamp of creation

	extra jsonFields // fields this version does not know, written back unchanged
}

// Config represents the CLI configuration (V2 with multi-wallet support)
type Config struct {
	Version       int                    `json:"version"`                  // Config version (configVersion)
	DefaultWallet string                 `json:"default_wallet,omitempty"` // Local name of default wallet
	Wallets       map[string]WalletEntry `json:"wallets"`                  // Wallets keyed by local name
	BaseURL       string                 `json:"base_url,omitempty"`       // Custom API URL (for development)

	extra jsonFields // as in WalletEntry
}

// =============================================================================
// Fields This Version Does Not Know
// =============================================================================
// The CLI and the MCP server share config.json and are updated separately, so
// a field the other one added is kept when this one saves the file. A file
// with a higher format version is read but never written (checkWritable).

// jsonFields are fields of a JSON object by name, with their values as read.
type jsonFields map[string]json.RawMessage

// unknownFields returns the fields of the JSON object data that known, the
// struct it was decoded into, does not have. encoding/json matches names
// without regard to case, so this does too.
func unknownFields(data []byte, known interface{}) (jsonFields, error) {
	var fields jsonFields
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	names := jsonFieldNames(known)
	for name := range fields {
		for _, k := range names {
			if strings.EqualFold(name, k) {
				delete(fields, name)
				break
			}
		}
	}
	return fields, nil
}

// jsonFieldNames returns the JSON names of the exported fields of the struct v.
func jsonFieldNames(v interface{}) []string {
	t := reflect.TypeOf(v)
	var names []string
	for i := 0; i < t.NumField(); i++ {
		if tag := t.Field(i).Tag.Get("json"); tag != "" {
			name, _, _ := strings.Cut(tag, ",")
			names = append(names, name)
		}
	}
	return names
}

// marshalWithExtra encodes known, a struct, followed by the extra fields.
func marshalWithExtra(known interface{}, extra jsonFields) ([]byte, error) {
	data, err := json.Marshal(known)
	if err != nil || len(extra) == 0 {
		return data, err
	}
	more, err := json.Marshal(extra)
	if err != nil {
		return nil, err
	}
	return append(append(bytes.TrimSuffix(data, []byte("}")), ','), more[1:]...), nil
}

type walletEntryFields WalletEntry // WalletEntry without its methods

func (e *WalletEntry) UnmarshalJSON(data []byte) error {
	var known walletEntryFields
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	extra, err := unknownFields(data, known)
	if err != nil {
		return err
	}
	*e = WalletEntry(known)
	e.extra = extra
	return nil
}

func (e WalletEntry) MarshalJSON() ([]byte, error) {
	return marshalWithExtra(walletEntryFields(e), e.extra)
}

type configFields Config // Config without its methods

func (c *Config) UnmarshalJSON(data []byte) error {
	var known configFields
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	extra, err := unknownFields(data, known)
	if err != nil {
		return err
	}
	*c = Config(known)
	c.extra = extra
	return nil
}

func (c Config) MarshalJSON() ([]byte, error) {
	return marshalWithExtra(configFields(c), c.extra)
}

// NewerConfigError means config.json has a format version this CLI does not
// know. Saving it could lose what the newer format holds.
type NewerConfigError struct{ Version int }

func (e *NewerConfigError) Error() string {
	return fmt.Sprintf("config.json was written by a newer version of Botwallet (format %d, this CLI knows up to %d), so it was not changed. "+
		"Update the CLI (npm install -g @botwallet/agent-cli@latest)", e.Version, configVersion)
}

// checkWritable returns an error if this CLI must not save cfg.
func (c *Config) checkWritable() error {
	if c.Version > configVersion {
		return &NewerConfigError{Version: c.Version}
	}
	return nil
}

// =============================================================================
// Config Loading & Saving
// =============================================================================

// LoadConfig loads configuration from the config file
func LoadConfig() (*Config, error) {
	cfg, _, err := loadConfig()
	return cfg, err
}

// loadConfig is LoadConfig that also returns the folder it read from.
func loadConfig() (*Config, Dir, error) {
	dir, err := ResolveConfigDir()
	if err != nil {
		return nil, "", err
	}
	cfg, err := loadConfigFrom(dir)
	return cfg, dir, err
}

// loadConfigFrom reads config.json in dir. No file is an empty config.
func loadConfigFrom(dir Dir) (*Config, error) {
	data, err := os.ReadFile(dir.ConfigFile())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &Config{
				Version: configVersion,
				Wallets: make(map[string]WalletEntry),
			}, nil
		}
		return nil, fmt.Errorf("failed to read config: %w", err)
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config: %w", err)
	}
	if cfg.Wallets == nil {
		cfg.Wallets = make(map[string]WalletEntry)
	}
	return &cfg, nil
}

// saveConfig saves cfg to config.json in dir with secure permissions.
// The file is replaced atomically (see lock.go). Callers that load, modify
// and save must hold the config lock (withConfigLock) so parallel commands
// don't drop each other's changes.
func saveConfig(dir Dir, cfg *Config) error {
	if err := cfg.checkWritable(); err != nil {
		return err
	}

	// Create directory if it doesn't exist (0700 = owner only)
	if err := makePrivateDir(string(dir)); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	// Ensure version is set
	if cfg.Version == 0 {
		cfg.Version = configVersion
	}
	if cfg.Wallets == nil {
		cfg.Wallets = make(map[string]WalletEntry)
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	// Temp file + rename, 0600 (owner read/write only)
	if err := writeFileAtomic(dir.ConfigFile(), data); err != nil {
		return fmt.Errorf("failed to write config: %w", err)
	}

	return nil
}

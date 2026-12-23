package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/botwallet-co/agent-cli/api"
	"github.com/botwallet-co/agent-cli/config"
	"github.com/botwallet-co/agent-cli/output"
)

// Taking a new API key into use. The owner makes one in the dashboard, the old
// one then answers API_KEY_REPLACED, and the wallet and its Key 1 stay as they
// are. The MCP server has the same step (botwallet_wallet_set_api_key).

// apiKeyReplacedHowToFix is the advice for API_KEY_REPLACED. An agent that
// lost its key must not start over: a new wallet would not have the money.
const apiKeyReplacedHowToFix = "Don't create a new wallet: this one, its money and its Key 1 are unchanged. " +
	"Ask your human for the new API key they made in the Botwallet dashboard. Best they put it into config.json themselves " +
	"(\"api_key\" of this wallet); then run 'botwallet wallet set-api-key' to check it. If they gave you the key, save it to a private file, " +
	"run 'botwallet wallet set-api-key --from-file <file>' and delete the file. " +
	"If you use the BOTWALLET_API_KEY environment variable, set the new key there instead"

// apiKeyPattern is what an API key may look like: printable, without spaces.
var apiKeyPattern = regexp.MustCompile(`^[\x21-\x7e]{8,200}$`)

var setAPIKeyFile string

var walletSetAPIKeyCmd = &cobra.Command{
	Use:   "set-api-key",
	Short: "Use a new API key for a wallet on this computer",
	Long: `Start using a new API key for a wallet that is already on this computer.

Your owner can make a new API key for you in the Botwallet dashboard. Commands
with the old one then stop with API_KEY_REPLACED. The wallet, its money and its
Key 1 stay the same, so don't create a new wallet.

The new key is read from the file given with --from-file ("-" reads standard
input). Without it, the key already in config.json is checked: use that after
your owner put the new key there. A key is never taken from the command line,
where other programs could see it.

The key is checked with Botwallet before it is saved. A key that belongs to
another wallet is refused.`,
	Example: `  botwallet wallet set-api-key --from-file new-key.txt
  botwallet wallet set-api-key --from-file new-key.txt --wallet research-wallet
  botwallet wallet set-api-key                # check the key in config.json`,
	Args: func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 { // not echoed: it is probably the key
			return errors.New("set-api-key takes no arguments: put the key in a file and pass --from-file <file>")
		}
		return nil
	},
	Run: runWalletSetAPIKey,
}

func runWalletSetAPIKey(cmd *cobra.Command, args []string) {
	if apiKeyFlag != "" {
		exitValidationError("set-api-key does not take --api-key: other programs can see a command line",
			"Put the key in a file and run: botwallet wallet set-api-key --from-file <file>")
		return
	}
	wallet, err := config.ResolveStoredWallet(walletFlag)
	if err != nil {
		exitWalletError(err)
		return
	}

	key, err := newAPIKey(wallet)
	if err != nil {
		exitValidationError(err.Error()+". Nothing was changed", "The file must hold the API key only, on one line")
		return
	}

	info, err := newClient(key).Info()
	if err != nil {
		var apiErr *api.APIError
		if errors.As(err, &apiErr) && (apiErr.Code == "UNAUTHORIZED" || apiErr.Code == "API_KEY_REPLACED") {
			exitError(apiErr.Code, "Botwallet does not accept this API key. Nothing was changed",
				"Ask your human for the newest key: a key stops working when they make another one in the Botwallet dashboard. Don't create a new wallet", nil)
			return
		}
		handleAPIError(err)
		return
	}
	if err := checkSameWallet(wallet, info); err != nil {
		exitError("WALLET_MISMATCH", err.Error()+". Nothing was changed",
			"Ask your human for the key from this agent's own page in the Botwallet dashboard, or name the wallet it is for with --wallet", nil)
		return
	}

	changed := key != wallet.Entry.APIKey
	if changed {
		if err := config.SetWalletAPIKey(wallet.LocalName, key); err != nil {
			exitError("CONFIG_ERROR", fmt.Sprintf("The new API key works but could not be saved: %v", err),
				"Fix the problem above, then run the same command again", nil)
			return
		}
	}

	note := ""
	if name := config.APIKeyEnvInUse(); name != "" && os.Getenv(name) != key {
		note = name + " is set to another key, and it is used before the one in config.json. Set the new key there too, or remove the variable."
	}
	output.FormatAPIKeySet(wallet.LocalName, wallet.Entry.Username, config.ConfigPath(), changed, note)
}

// newAPIKey reads the key from --from-file, or else takes the one stored for
// wallet.
func newAPIKey(wallet *config.ResolvedWallet) (string, error) {
	key := wallet.Entry.APIKey
	if setAPIKeyFile != "" {
		in := os.Stdin
		if setAPIKeyFile != "-" {
			f, err := os.Open(setAPIKeyFile)
			if err != nil {
				return "", fmt.Errorf("could not read the key file: %w", err)
			}
			defer f.Close()
			in = f
		}
		data, err := io.ReadAll(io.LimitReader(in, 4096))
		if err != nil {
			return "", fmt.Errorf("could not read the key: %w", err)
		}
		key = strings.TrimSpace(strings.TrimPrefix(string(data), "\ufeff"))
	}
	if !apiKeyPattern.MatchString(key) {
		return "", errors.New("this is not an API key") // never shown: it may be one with a typo
	}
	return key, nil
}

// checkSameWallet returns an error unless info, what the new key opens, is
// wallet: by its deposit address, or by its username for an entry without one.
func checkSameWallet(wallet *config.ResolvedWallet, info map[string]interface{}) error {
	address, username := firstString(info, "deposit_address"), firstString(info, "username")
	switch entry := wallet.Entry; {
	case entry.PublicKey != "" && address == entry.PublicKey:
		return nil
	case entry.PublicKey == "" && entry.Username != "" && username == entry.Username:
		return nil
	}
	return fmt.Errorf("this API key opens the wallet @%s, not '%s'", username, wallet.LocalName)
}

func init() {
	walletSetAPIKeyCmd.Flags().StringVar(&setAPIKeyFile, "from-file", "", "File that holds the new API key (\"-\" for standard input)")
}

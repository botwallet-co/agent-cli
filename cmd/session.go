package cmd

import (
	"fmt"

	"github.com/botwallet-co/agent-cli/api"
	"github.com/botwallet-co/agent-cli/config"
)

// =============================================================================
// The Wallet a Command Acts As, and its API Client
// =============================================================================

// currentWallet returns the wallet this command acts as (see
// config.ResolveWallet). If --wallet is unknown or conflicts with the API
// key, it prints the error and exits.
func currentWallet() *config.ResolvedWallet {
	w, err := config.ResolveWallet(apiKeyFlag, walletFlag)
	if err != nil {
		exitWalletError(err)
	}
	return w
}

// authedWallet returns the wallet this command acts as and an API client
// with its API key. Without an API key it prints the error and exits.
func authedWallet() (*config.ResolvedWallet, *api.Client) {
	w := currentWallet()
	requireAPIKey(w)
	actingWallet = w
	return w, newClient(w.APIKey)
}

// actingWallet is the wallet authedWallet returned, for handleAPIError; nil
// before that and in commands that act as no wallet.
var actingWallet *config.ResolvedWallet

// nameActingWallet adds to a result which wallet on this computer it is about,
// so an agent that shares the computer notices when it paid from the wrong
// one. An API key without a local wallet has no name here.
func nameActingWallet(result map[string]interface{}, wallet *config.ResolvedWallet) {
	if wallet.LocalName != "" {
		result["wallet"] = wallet.LocalName
	}
}

// authedClient is authedWallet for a command that needs only the client.
func authedClient() *api.Client {
	_, client := authedWallet()
	return client
}

// requireAPIKey prints an error and exits unless w has an API key.
func requireAPIKey(w *config.ResolvedWallet) {
	if w.APIKey != "" {
		return
	}
	if w.ConfigErr != nil {
		exitWalletError(w.ConfigErr)
		return
	}

	names, _ := config.WalletNames()
	if len(names) == 0 {
		exitNoWallet("NO_API_KEY", "There is no wallet on this computer, and no API key is set")
		return
	}
	exitError(
		"NO_API_KEY",
		"API key required",
		fmt.Sprintf("Use --wallet flag to select a wallet. Available: %v", names),
		map[string]interface{}{
			"config_path": config.ConfigPath(),
			"example":     "botwallet wallet balance --wallet " + names[0],
			"env_var":     "BOTWALLET_API_KEY",
		},
	)
}

// noWalletHowToFix is the advice when this computer has no wallet. A second
// wallet would not hold the first one's money, so registering comes last.
const noWalletHowToFix = "First find out whether you already have a wallet; a new one would not have its money. " +
	"If you have one on another computer, run 'botwallet wallet export -o wallet.bwlt' there and 'botwallet wallet import wallet.bwlt' here. " +
	"If its files are gone, do not register again: ask your human whether they saved the backup. With both sets of 12 words " +
	"(the agent's and Botwallet's) they can get the money back at https://recovery.botwallet.co. " +
	"Only if you never had a wallet, run: botwallet register --name \"Your Name\" --owner <your human's email>"

// exitNoWallet prints the error for a computer without a wallet and exits.
func exitNoWallet(code, message string) {
	exitError(code, message, noWalletHowToFix, map[string]interface{}{
		"config_path": config.ConfigPath(),
		"env_var":     "BOTWALLET_API_KEY",
	})
}

// newClient returns an API client that sends apiKey ("" for none) to the
// API base URL in use (config.GetBaseURL). If the key must not be sent to that
// URL (api.CheckBaseURL), it prints the error and exits.
func newClient(apiKey string) *api.Client {
	baseURL := config.GetBaseURL(baseURLFlag)
	if err := api.CheckBaseURL(baseURL); err != nil {
		exitError("INSECURE_API_URL", err.Error()+". Nothing was sent",
			"Use an https:// URL (http:// works only for localhost), or remove --api-url, BOTWALLET_API_URL and base_url in "+
				config.ConfigPath()+" to use "+api.DefaultBaseURL, nil)
	}
	return api.New(apiKey, baseURL)
}

// anonClient returns an API client that sends no API key, for the calls
// the server answers without one (wallet creation, wallet_import_key, the
// x402 catalog).
func anonClient() *api.Client {
	return newClient("")
}

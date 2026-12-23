// =============================================================================
// x402 Response Parser
// =============================================================================
// Parses HTTP 402 responses per the x402 standard and extracts Solana-
// compatible payment options for Botwallet agents.
// =============================================================================

package x402

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/botwallet-co/agent-cli/solana"
)

// Parse402Response extracts x402 payment requirements from a 402 HTTP response.
// Supports both formats:
//   - v1: payment options in the JSON response body
//   - v2: base64-encoded JSON in the "payment-required" header (body may be empty)
func Parse402Response(resp *http.Response) (*PaymentRequired, error) {
	if resp.StatusCode != http.StatusPaymentRequired {
		return nil, fmt.Errorf("expected 402, got %d", resp.StatusCode)
	}

	const max402Body = 1024 * 1024

	// Try body first (v1 style)
	body, truncated, err := readCapped(resp.Body, max402Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read 402 body: %w", err)
	}
	if truncated {
		return nil, fmt.Errorf("402 response body exceeds 1 MB — likely not a valid x402 response")
	}

	var pr PaymentRequired
	if len(body) > 2 { // skip empty "{}" or ""
		if err := json.Unmarshal(body, &pr); err == nil && len(pr.Accepts) > 0 {
			return &pr, nil
		}
		pr = PaymentRequired{}
	}

	// Fallback: check the "payment-required" header (v2 style, base64-encoded JSON)
	headerVal := resp.Header.Get("Payment-Required")
	if headerVal == "" {
		if len(body) > 2 {
			return nil, fmt.Errorf("402 body parsed but contains no payment options, and no payment-required header found")
		}
		return nil, fmt.Errorf("402 response contains no payment options (empty body, no payment-required header)")
	}

	decoded, err := base64.StdEncoding.DecodeString(headerVal)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(headerVal)
		if err != nil {
			return nil, fmt.Errorf("payment-required header is not valid base64: %w", err)
		}
	}

	if err := json.Unmarshal(decoded, &pr); err != nil {
		return nil, fmt.Errorf("failed to parse payment-required header JSON: %w", err)
	}

	if len(pr.Accepts) == 0 {
		return nil, fmt.Errorf("payment-required header parsed but contains no payment options")
	}

	if pr.Version < 2 {
		pr.Version = 2 // only version 2 uses this header
	}
	return &pr, nil
}

// FindSolanaOption returns the first payment option Botwallet can pay
// (IsPayableOption) from a wallet on cluster (solana.ClusterMainnet or
// solana.ClusterDevnet; "" when it is not known), or nil. Networks can be
// short names ("solana") or CAIP-2 ids ("solana:5eykt4U...").
func FindSolanaOption(pr *PaymentRequired, cluster string) *PaymentOption {
	if pr == nil || pr.Version > supportedVersion {
		return nil
	}
	for i := range pr.Accepts {
		opt := &pr.Accepts[i]
		if IsPayableOption(opt) && (cluster == "" || opt.Cluster() == cluster) {
			return opt
		}
	}
	return nil
}

// supportedVersion is the x402 version whose payments this package writes.
const supportedVersion = 1

// WhyNotPayable says, for a 402 answer FindSolanaOption finds nothing in,
// what stops Botwallet from paying it.
func WhyNotPayable(pr *PaymentRequired, cluster string) string {
	const nothingPaid = " Nothing was prepared or paid."
	for i := range pr.Accepts {
		opt := &pr.Accepts[i]
		if !isUSDCOnSolana(opt) {
			continue
		}
		switch {
		case cluster != "" && opt.Cluster() != cluster:
			return fmt.Sprintf("The API asks for USDC on Solana %s, and this wallet is on Solana %s.", clusterName(opt.Cluster()), clusterName(cluster)) + nothingPaid
		case pr.Version > supportedVersion:
			return fmt.Sprintf("The API uses x402 version %d. Botwallet pays x402 version %d.", pr.Version, supportedVersion) + nothingPaid
		case opt.feePayer() != "":
			return "The API wants its own account to pay the Solana network fee (extra.feePayer). " +
				"Botwallet's payments always have Botwallet as the fee payer, so the API would refuse them." + nothingPaid
		}
	}
	return "No option to pay in USDC on Solana. Botwallet pays in USDC on Solana only."
}

func clusterName(cluster string) string {
	if cluster == solana.ClusterMainnet {
		return "mainnet"
	}
	return cluster
}

// IsPayableOption reports whether Botwallet can pay opt: the "exact" scheme,
// on Solana mainnet or devnet, priced in the USDC mint Botwallet pays with
// there, and without a fee payer of the API's own. An amount in any other
// asset is in that asset's own units, so paying it as USDC base units would
// charge the wrong amount.
func IsPayableOption(opt *PaymentOption) bool {
	return isUSDCOnSolana(opt) && opt.feePayer() == ""
}

func isUSDCOnSolana(opt *PaymentOption) bool {
	if opt == nil || !strings.EqualFold(opt.Scheme, "exact") {
		return false
	}
	cluster := opt.Cluster()
	mint, ok := solana.USDCMint(cluster)
	return cluster != "" && ok && opt.Asset == mint
}

// Cluster is the Solana cluster of the option's network, as solana.USDCMint
// takes it, or "" for a network Botwallet does not pay on.
func (o *PaymentOption) Cluster() string {
	switch solanaCluster(o.Network) {
	case clusterMainnet:
		return solana.ClusterMainnet
	case clusterDevnet:
		return solana.ClusterDevnet
	}
	return ""
}

// feePayer is the account the offer names to pay the network fee, or "".
func (o *PaymentOption) feePayer() string {
	payer, _ := o.Extra["feePayer"].(string)
	return payer
}

// AvailableNetworks returns a deduplicated list of networks in the 402 response.
func AvailableNetworks(pr *PaymentRequired) []string {
	if pr == nil {
		return nil
	}
	seen := map[string]bool{}
	var nets []string
	for _, opt := range pr.Accepts {
		net := strings.ToLower(opt.Network)
		if !seen[net] {
			seen[net] = true
			nets = append(nets, opt.Network)
		}
	}
	return nets
}

// ToSummary converts a PaymentOption to a PaymentSummary for agent display.
func ToSummary(opt *PaymentOption) PaymentSummary {
	return PaymentSummary{
		Network:     opt.Network,
		Scheme:      opt.Scheme,
		Asset:       opt.Asset,
		Amount:      opt.GetAmount(),
		PayTo:       opt.PayTo,
		Description: opt.Description,
	}
}

// AllSummaries converts all payment options to summaries.
func AllSummaries(pr *PaymentRequired) []PaymentSummary {
	if pr == nil {
		return nil
	}
	summaries := make([]PaymentSummary, len(pr.Accepts))
	for i := range pr.Accepts {
		summaries[i] = ToSummary(&pr.Accepts[i])
	}
	return summaries
}

// paymentPayload is the x402 version 1 payment payload of the "exact" scheme
// on Solana.
type paymentPayload struct {
	X402Version int    `json:"x402Version"`
	Scheme      string `json:"scheme"`
	Network     string `json:"network"`
	Payload     struct {
		Transaction string `json:"transaction"` // the signed transaction, base64
	} `json:"payload"`
}

// BuildXPaymentHeader returns the value of the X-PAYMENT request header for a
// signed Solana transaction (base64): the payment payload as JSON, in base64.
// network is the name the API's offer used, which the API compares with the
// one it asked for; "" means "solana".
func BuildXPaymentHeader(signedTxBase64 string, network string) (string, error) {
	if network == "" {
		network = "solana"
	}
	p := paymentPayload{X402Version: supportedVersion, Scheme: "exact", Network: network}
	p.Payload.Transaction = signedTxBase64
	data, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("failed to build X-PAYMENT header: %w", err)
	}
	return base64.StdEncoding.EncodeToString(data), nil
}

// PaymentResponse is what an API reports about the payment in the
// X-PAYMENT-RESPONSE header. It is the API's own word, not checked on chain.
type PaymentResponse struct {
	Success     bool   `json:"success"`
	Transaction string `json:"transaction,omitempty"` // Solana signature
	Network     string `json:"network,omitempty"`
	Payer       string `json:"payer,omitempty"`
	ErrorReason string `json:"errorReason,omitempty"`
}

// ParsePaymentResponse reads the X-PAYMENT-RESPONSE header of an answer
// (base64 of JSON), or returns nil when there is none that can be read.
func ParsePaymentResponse(header http.Header) *PaymentResponse {
	value := strings.TrimSpace(header.Get("X-Payment-Response"))
	if value == "" {
		return nil
	}
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		if data, err = base64.RawStdEncoding.DecodeString(value); err != nil {
			return nil
		}
	}
	var r PaymentResponse
	if json.Unmarshal(data, &r) != nil {
		return nil
	}
	return &r
}

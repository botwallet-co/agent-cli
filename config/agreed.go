package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// =============================================================================
// Agreed Transfers: what the agent asked to send
// =============================================================================
// The file format and the rules are in doc.go ("Agreed transfers"). This file
// reads and writes the records; package cmd fills them in and checks
// transactions against them.

// AgreedVersion is the format version of the records written.
const AgreedVersion = 1

// AgreedTTL is how long a record lives when the server named no expiry: a
// request can be confirmed for 48 hours.
const AgreedTTL = 48 * time.Hour

// Kinds of agreed transfers.
const (
	AgreedPayment    = "payment"
	AgreedWithdrawal = "withdrawal"
	AgreedX402       = "x402"
)

// AgreedTransfer is one record, agreed/<id>.json.
type AgreedTransfer struct {
	Version        int        `json:"version"`
	ID             string     `json:"id"`      // the server's transaction, withdrawal or fetch id
	Kind           string     `json:"kind"`    // AgreedPayment, AgreedWithdrawal or AgreedX402
	Wallet         string     `json:"wallet"`  // deposit address of the wallet that pays; "" if not on file
	Network        string     `json:"network"` // "mainnet-beta" or "devnet"; "" if the reply named none
	RecipientInput string     `json:"recipient_input"`
	Recipient      string     `json:"recipient"`            // wallet address that receives the money
	Amount         BaseUnits  `json:"amount"`               // what the recipient gets
	Fee            BaseUnits  `json:"fee"`                  // the fee shown, without the account setup fee
	SetupFee       BaseUnits  `json:"setup_fee"`            // the one-time account setup fee shown, or 0
	X402           *AgreedAPI `json:"x402,omitempty"`       // only for AgreedX402
	CreatedAt      time.Time  `json:"created_at"`           // when the record was written
	ExpiresAt      time.Time  `json:"expires_at"`           // when it stops counting
	MessageAt      *time.Time `json:"message_at,omitempty"` // x402: when the server first handed out the transaction
}

// AgreedAPI is the paid API of an x402 record.
type AgreedAPI struct {
	URL     string `json:"url"`     // the URL that asked for payment
	Method  string `json:"method"`  // of the probe
	Network string `json:"network"` // the network name in the API's offer, sent back in X-PAYMENT

	// IdempotencyKey is what x402_prepare was sent with; "" in records without it
	IdempotencyKey string `json:"idempotency_key,omitempty"`

	// MaxTimeoutSeconds is how long the API's offer says a paid answer takes; 0
	// when it does not say
	MaxTimeoutSeconds int `json:"max_timeout_seconds,omitempty"`

	// HadHeaders and HadBody say that the probe sent headers of the agent's or
	// a body. What they held is never recorded: it can be an API key.
	HadHeaders bool `json:"had_headers,omitempty"`
	HadBody    bool `json:"had_body,omitempty"`
}

// BaseUnits is an amount of USDC in base units (1 USDC = 1,000,000). In JSON
// it is a string of decimal digits, so no reader rounds it.
type BaseUnits uint64

// MarshalJSON writes the amount as a decimal string.
func (u BaseUnits) MarshalJSON() ([]byte, error) {
	return []byte(`"` + strconv.FormatUint(uint64(u), 10) + `"`), nil
}

var baseUnitsPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,18})$`)

// UnmarshalJSON reads a decimal string: no sign, spaces, exponent or leading
// zero.
func (u *BaseUnits) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	n, err := ParseBaseUnits(s)
	if err != nil {
		return err
	}
	*u = n
	return nil
}

// ParseBaseUnits reads an amount in base units, such as an x402 price.
func ParseBaseUnits(s string) (BaseUnits, error) {
	if !baseUnitsPattern.MatchString(s) {
		return 0, fmt.Errorf("%q is not an amount in USDC base units", s)
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, err
	}
	return BaseUnits(n), nil
}

// agreedIDPattern is what an id must look like to name a file.
var agreedIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)

// ValidAgreedID reports whether id has the form of a request id: letters,
// digits, "-" and "_". Such an id is safe in a file name and in a command.
func ValidAgreedID(id string) bool {
	return agreedIDPattern.MatchString(id)
}

// AgreedDir is the folder of the agreed-transfer records.
func (d Dir) AgreedDir() string {
	return filepath.Join(string(d), "agreed")
}

func (d Dir) agreedFile(id string) (string, error) {
	if !ValidAgreedID(id) {
		return "", fmt.Errorf("%q is not an id a record can be kept under", id)
	}
	return filepath.Join(d.AgreedDir(), id+".json"), nil
}

// Validate returns an error unless t is a complete record of this version.
func (t *AgreedTransfer) Validate() error {
	switch {
	case t.Version != AgreedVersion:
		return fmt.Errorf("record version %d is not supported", t.Version)
	case !ValidAgreedID(t.ID):
		return errors.New("the record has no valid id")
	case t.Kind != AgreedPayment && t.Kind != AgreedWithdrawal && t.Kind != AgreedX402:
		return fmt.Errorf("unknown kind %q", t.Kind)
	case t.Recipient == "":
		return errors.New("the record names no recipient")
	case t.Amount == 0:
		return errors.New("the record has no amount")
	case t.CreatedAt.IsZero() || t.ExpiresAt.IsZero():
		return errors.New("the record has no created or expiry time")
	case (t.Kind == AgreedX402) != (t.X402 != nil):
		return errors.New("x402 details belong to x402 records only")
	case t.X402 != nil && (t.X402.URL == "" || t.X402.Method == "" || t.X402.Network == ""):
		return errors.New("the record does not name the API request")
	}
	return nil
}

// SaveAgreedTransfer writes t to agreed/<id>.json, replacing an earlier
// record of the same id, and removes records that have expired.
func SaveAgreedTransfer(t AgreedTransfer) error {
	t.Version = AgreedVersion
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now()
	}
	if t.ExpiresAt.IsZero() {
		t.ExpiresAt = t.CreatedAt.Add(AgreedTTL)
	}
	t.CreatedAt = t.CreatedAt.UTC().Truncate(time.Second)
	t.ExpiresAt = t.ExpiresAt.UTC().Truncate(time.Second)
	if t.MessageAt != nil {
		at := t.MessageAt.UTC().Truncate(time.Second)
		t.MessageAt = &at
	}
	if err := t.Validate(); err != nil {
		return err
	}
	return withConfigLock(func(dir Dir) error {
		path, err := dir.agreedFile(t.ID)
		if err != nil {
			return err
		}
		if err := makePrivateDir(dir.AgreedDir()); err != nil {
			return err
		}
		removeExpiredAgreed(dir, time.Now())
		data, err := json.MarshalIndent(t, "", "  ")
		if err != nil {
			return err
		}
		return writeFileAtomic(path, append(data, '\n'))
	})
}

// LoadAgreedTransfer returns the record of id, or nil when there is none, it
// has expired, or it is not one this version understands. The file is only
// ever replaced whole, so reading needs no lock.
func LoadAgreedTransfer(id string) (*AgreedTransfer, error) {
	dir, err := ResolveConfigDir()
	if err != nil {
		return nil, err
	}
	path, err := dir.agreedFile(id)
	if err != nil {
		return nil, nil // such an id was never recorded
	}
	t, err := readAgreed(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			return nil, err
		}
		return nil, nil // unreadable content counts as no record
	case t.ID != id || !time.Now().Before(t.ExpiresAt):
		return nil, nil
	}
	return t, nil
}

// AgreedTransfers returns the records that have not expired, newest first.
// Files that are no record of this version are left out.
func AgreedTransfers() ([]AgreedTransfer, error) {
	dir, err := ResolveConfigDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir.AgreedDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []AgreedTransfer
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if t, err := readAgreed(filepath.Join(dir.AgreedDir(), e.Name())); err == nil && time.Now().Before(t.ExpiresAt) {
			records = append(records, *t)
		}
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].CreatedAt.After(records[j].CreatedAt) })
	return records, nil
}

func readAgreed(path string) (*AgreedTransfer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var t AgreedTransfer
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, err
	}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return &t, nil
}

// DeleteAgreedTransfer removes the record of id. No record is not an error.
func DeleteAgreedTransfer(id string) error {
	dir, err := ResolveConfigDir()
	if err != nil {
		return err
	}
	path, err := dir.agreedFile(id)
	if err != nil {
		return nil
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return withConfigLock(func(Dir) error {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

// removeExpiredAgreed deletes expired records, and files that are no record
// of this version once they are old enough that no request they could be for
// is still open. The caller holds the config lock.
func removeExpiredAgreed(dir Dir, now time.Time) {
	entries, err := os.ReadDir(dir.AgreedDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir.AgreedDir(), e.Name())
		t, err := readAgreed(path)
		if err == nil {
			if !now.Before(t.ExpiresAt) {
				_ = os.Remove(path)
			}
			continue
		}
		if info, statErr := e.Info(); statErr == nil && now.Sub(info.ModTime()) > 7*24*time.Hour {
			_ = os.Remove(path)
		}
	}
}

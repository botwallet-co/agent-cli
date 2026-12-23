package solana

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"filippo.io/edwards25519"
)

// PublicKeyLength is the number of bytes in a PublicKey.
const PublicKeyLength = 32

// PublicKey is a Solana address as raw bytes: a wallet's Ed25519 public key,
// or the address of an account that a program owns, such as a token account.
type PublicKey [PublicKeyLength]byte

// The programs a Botwallet payment calls.
var (
	SystemProgramID          = PublicKey{} // 11111111111111111111111111111111
	TokenProgramID           = MustPublicKeyFromBase58("TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA")
	AssociatedTokenProgramID = MustPublicKeyFromBase58("ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL")
)

// base58Alphabet is the Bitcoin base58 alphabet Solana addresses use: no 0,
// O, I or l.
const base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// maxAddressLength is the most characters 32 bytes take in base58.
const maxAddressLength = 44

var fiftyEight = big.NewInt(58)

// PublicKeyFromBase58 decodes a Solana address. It is an error if s is not
// base58 or does not stand for exactly 32 bytes.
func PublicKeyFromBase58(s string) (PublicKey, error) {
	var key PublicKey
	if len(s) > maxAddressLength {
		return key, fmt.Errorf("an address has at most %d characters, not %d", maxAddressLength, len(s))
	}
	n := new(big.Int)
	for _, c := range s {
		digit := strings.IndexRune(base58Alphabet, c)
		if digit < 0 {
			return key, fmt.Errorf("%q is not a base58 character", c)
		}
		n.Add(n.Mul(n, fiftyEight), big.NewInt(int64(digit)))
	}
	// Each leading "1" is a zero byte; the other characters are one number
	zeros := len(s) - len(strings.TrimLeft(s, "1"))
	number := n.Bytes()
	if size := zeros + len(number); size != PublicKeyLength {
		return key, fmt.Errorf("an address is %d bytes, not %d", PublicKeyLength, size)
	}
	copy(key[zeros:], number)
	return key, nil
}

// MustPublicKeyFromBase58 is PublicKeyFromBase58 for an address known to be
// valid. It panics on any other.
func MustPublicKeyFromBase58(s string) PublicKey {
	key, err := PublicKeyFromBase58(s)
	if err != nil {
		panic(fmt.Sprintf("solana: address %q: %v", s, err))
	}
	return key
}

// String returns the address in base58.
func (k PublicKey) String() string {
	var out []byte // last character first
	n, digit := new(big.Int).SetBytes(k[:]), new(big.Int)
	for n.Sign() > 0 {
		n.DivMod(n, fiftyEight, digit)
		out = append(out, base58Alphabet[digit.Int64()])
	}
	for _, b := range k {
		if b != 0 {
			break
		}
		out = append(out, '1')
	}
	slices.Reverse(out)
	return string(out)
}

// AssociatedTokenAddress returns owner's associated token account for mint,
// the account payments go to. It is a program derived address: the first
// SHA-256 of the seeds, a bump that counts down from 255, the program and a
// marker that is not a point on the curve, so no private key exists for it.
// packages/mcp (src/solana/message.ts) and the server
// (supabase/functions/_shared/solana/ata.ts) derive the same address.
func AssociatedTokenAddress(owner, mint PublicKey) (PublicKey, error) {
	for bump := 255; bump > 0; bump-- {
		hash := sha256.New()
		hash.Write(owner[:])
		hash.Write(TokenProgramID[:])
		hash.Write(mint[:])
		hash.Write([]byte{byte(bump)})
		hash.Write(AssociatedTokenProgramID[:])
		hash.Write([]byte("ProgramDerivedAddress"))
		if address := PublicKey(hash.Sum(nil)); !isOnCurve(address) {
			return address, nil
		}
	}
	return PublicKey{}, errors.New("no token account address found")
}

// isOnCurve reports whether key is a point on the Ed25519 curve, read the
// way Solana reads it.
func isOnCurve(key PublicKey) bool {
	_, err := new(edwards25519.Point).SetBytes(key[:])
	return err == nil
}

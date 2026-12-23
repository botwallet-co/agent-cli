// Proof of Key 1 at wallet creation.
//
// dkg_complete sends the agent's public share A1 together with a Schnorr
// proof that the agent knows the secret share s1 behind it (A1 = s1*G). The
// proof is bound to this one key setup: the session, both public shares and
// the group key are hashed into its challenge, so it is valid nowhere else.
//
//	T = "botwallet/frost/v1/key-proof"           28 ASCII bytes
//	    || uint16_be(len(session_id))            2 bytes
//	    || session_id                            UTF-8, as dkg_init returned it
//	    || A1 || A2 || A || R                    32 bytes each
//	c = SHA-512(T) mod l                         read little-endian
//	z = r + c*s1 mod l                           with R = r*G, r fresh
//	proof = R || z                               64 bytes
//
// It is accepted when z*G == R + c*A1. The bytes must not change: the MCP
// server makes the same proof and the server checks it (interop vectors,
// "key_proof").
package frost

import (
	"crypto/sha512"
	"encoding/binary"
	"fmt"
	"math"

	"filippo.io/edwards25519"
)

// keyProofDomain separates the proof's challenge from every other hash made
// with a key share. Changing it makes every proof invalid.
const keyProofDomain = "botwallet/frost/v1/key-proof"

// KeyProofSize is the length of a proof of Key 1: R (32 bytes) and z (32 bytes).
const KeyProofSize = 64

// ProveKeyShare proves that this party knows the secret of keyShare, for the
// key setup sessionID with the server's public share serverPublic.
//
// SECURITY: the proof is safe to send. Its nonce is made here and dropped
// here, since using one twice would reveal the key share.
func ProveKeyShare(keyShare *KeyShare, sessionID string, serverPublic *edwards25519.Point) ([]byte, error) {
	nonce, err := GenerateNonce()
	if err != nil {
		return nil, err
	}
	return proveKeyShareWithNonce(keyShare, sessionID, serverPublic, nonce)
}

func proveKeyShareWithNonce(keyShare *KeyShare, sessionID string, serverPublic *edwards25519.Point, nonce *SigningNonce) ([]byte, error) {
	c, err := keyProofChallenge(sessionID, keyShare.Public, serverPublic, nonce.Commitment)
	if err != nil {
		return nil, err
	}
	z := new(edwards25519.Scalar).MultiplyAdd(c, keyShare.Secret, nonce.Secret)

	proof := make([]byte, 0, KeyProofSize)
	proof = append(proof, nonce.Commitment.Bytes()...)
	return append(proof, z.Bytes()...), nil
}

// VerifyKeyShareProof reports whether proof shows that its maker knows the
// secret behind sharePublic, in the key setup sessionID with serverPublic.
// Only public values are used.
func VerifyKeyShareProof(proof []byte, sessionID string, sharePublic, serverPublic *edwards25519.Point) bool {
	if len(proof) != KeyProofSize || checkPrimeOrder(sharePublic) != nil {
		return false
	}
	commitment, err := DecodePoint(proof[:32])
	if err != nil {
		return false
	}
	z, err := DecodeScalar(proof[32:])
	if err != nil || z.Equal(edwards25519.NewScalar()) == 1 {
		return false
	}
	c, err := keyProofChallenge(sessionID, sharePublic, serverPublic, commitment)
	if err != nil {
		return false
	}
	return VerifyPartialSig(z, commitment, sharePublic, c)
}

// keyProofChallenge hashes the key setup and the proof's nonce commitment
// into the challenge c. The group key is computed here, so it can't be
// another one than the sum of the two shares.
func keyProofChallenge(sessionID string, sharePublic, serverPublic, commitment *edwards25519.Point) (*edwards25519.Scalar, error) {
	if sessionID == "" || len(sessionID) > math.MaxUint16 {
		return nil, fmt.Errorf("frost: invalid session ID length %d", len(sessionID))
	}
	h := sha512.New()
	h.Write([]byte(keyProofDomain))
	h.Write(binary.BigEndian.AppendUint16(nil, uint16(len(sessionID))))
	h.Write([]byte(sessionID))
	h.Write(sharePublic.Bytes())
	h.Write(serverPublic.Bytes())
	h.Write(ComputeGroupKey(sharePublic, serverPublic).Bytes())
	h.Write(commitment.Bytes())
	c, err := new(edwards25519.Scalar).SetUniformBytes(h.Sum(nil))
	if err != nil {
		return nil, fmt.Errorf("frost: failed to reduce challenge hash: %w", err)
	}
	return c, nil
}

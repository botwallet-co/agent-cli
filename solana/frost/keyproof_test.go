package frost

import (
	"strings"
	"testing"

	"filippo.io/edwards25519"
)

const testSession = "3f2a9c14-5b7e-4d06-9a81-c2d4e6f80135"

func newShare(t testing.TB) *KeyShare {
	t.Helper()
	words, err := GenerateShareMnemonic()
	if err != nil {
		t.Fatal(err)
	}
	share, err := KeyShareFromMnemonic(words)
	if err != nil {
		t.Fatal(err)
	}
	return share
}

func TestKeyShareProof(t *testing.T) {
	agent, server, other := newShare(t), newShare(t), newShare(t)
	proof, err := ProveKeyShare(agent, testSession, server.Public)
	if err != nil {
		t.Fatal(err)
	}
	if len(proof) != KeyProofSize {
		t.Fatalf("proof is %d bytes, want %d", len(proof), KeyProofSize)
	}
	if !VerifyKeyShareProof(proof, testSession, agent.Public, server.Public) {
		t.Fatal("a valid proof was refused")
	}

	// Valid for this session and these shares only
	for name, ok := range map[string]bool{
		"another session":      VerifyKeyShareProof(proof, strings.ToUpper(testSession), agent.Public, server.Public),
		"no session":           VerifyKeyShareProof(proof, "", agent.Public, server.Public),
		"another server share": VerifyKeyShareProof(proof, testSession, agent.Public, other.Public),
		"another agent share":  VerifyKeyShareProof(proof, testSession, other.Public, server.Public),
		"shares swapped":       VerifyKeyShareProof(proof, testSession, server.Public, agent.Public),
		"cut short":            VerifyKeyShareProof(proof[:63], testSession, agent.Public, server.Public),
		"empty":                VerifyKeyShareProof(nil, testSession, agent.Public, server.Public),
	} {
		if ok {
			t.Errorf("proof accepted: %s", name)
		}
	}
	for i := range proof {
		changed := append([]byte(nil), proof...)
		changed[i] ^= 1
		if VerifyKeyShareProof(changed, testSession, agent.Public, server.Public) {
			t.Errorf("proof accepted with byte %d changed", i)
		}
	}

	again, err := ProveKeyShare(agent, testSession, server.Public)
	if err != nil {
		t.Fatal(err)
	}
	if string(again[:32]) == string(proof[:32]) {
		t.Fatal("two proofs used the same nonce")
	}
}

// Knowing the secret of the group key is not knowing the secret of the share.
func TestKeyShareProofNeedsTheShareItself(t *testing.T) {
	server, whole := newShare(t), newShare(t)
	share := &KeyShare{Secret: whole.Secret, Public: new(edwards25519.Point).Subtract(whole.Public, server.Public)}
	if ComputeGroupKey(share.Public, server.Public).Equal(whole.Public) != 1 {
		t.Fatal("test setup: the group key should be the held key")
	}
	proof, err := ProveKeyShare(share, testSession, server.Public)
	if err != nil {
		t.Fatal(err)
	}
	if VerifyKeyShareProof(proof, testSession, share.Public, server.Public) {
		t.Fatal("a proof without the share's secret was accepted")
	}
}

// A share or commitment with a small-order part is refused even when the
// equation holds.
func TestKeyShareProofRefusesMixedOrderPoints(t *testing.T) {
	order8, err := new(edwards25519.Point).SetBytes(mustHex(t, "26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05"))
	if err != nil {
		t.Fatal(err)
	}
	server, honest := newShare(t), newShare(t)
	mixed := &KeyShare{Secret: honest.Secret, Public: new(edwards25519.Point).Add(honest.Public, order8)}
	for i := 0; i < 64; i++ {
		proof, err := ProveKeyShare(mixed, testSession, server.Public)
		if err != nil {
			t.Fatal(err)
		}
		if VerifyKeyShareProof(proof, testSession, mixed.Public, server.Public) {
			t.Fatal("a share outside the prime-order subgroup was accepted")
		}
	}
}

func TestProveKeyShareNeedsASession(t *testing.T) {
	agent, server := newShare(t), newShare(t)
	for _, session := range []string{"", strings.Repeat("x", 1<<16)} {
		if _, err := ProveKeyShare(agent, session, server.Public); err == nil {
			t.Errorf("proof made for a session ID of %d bytes", len(session))
		}
	}
}

package solana

import (
	"encoding/hex"
	"strings"
	"testing"
)

// Associated token accounts derived with github.com/gagliardetto/solana-go.
// The server's test has the same ones
// (supabase/functions/_shared/solana/ata.test.ts in the monorepo).
func TestAssociatedTokenAddress(t *testing.T) {
	cases := []struct{ owner, mint, account string }{
		{"4wBqpZM9xaSheZzJSMawUKKwhdpChKbZ5eu5ky4Vigw", USDCMintMainnet, "9z1TnAigt5WEMVA9GAUkdtnfHMv9NYXRvY6Sd2RswZ8v"},
		{"4wBqpZM9xaSheZzJSMawUKKwhdpChKbZ5eu5ky4Vigw", USDCMintDevnet, "B9GCXYYVRc1Q8AQTFg6MaK6u7kkB6tThV2L6t9puyeNq"},
		{"11111111111111111111111111111111", USDCMintMainnet, "HJt8Tjdsc9ms9i4WCZEzhzr4oyf3ANcdzXrNdLPFqm3M"},
		{"So11111111111111111111111111111111111111112", USDCMintMainnet, "DHe62eeQVEnNK7vg5xUpDkJm7tuqHadjhvmPRFBG9UPo"},
		{"So11111111111111111111111111111111111111112", USDCMintDevnet, "DUn6gWK5Cv4X51WrHW2qHsLcramzCMTxPu3NgGsjZZHB"},
	}
	for _, c := range cases {
		got, err := AssociatedTokenAddress(MustPublicKeyFromBase58(c.owner), MustPublicKeyFromBase58(c.mint))
		if err != nil || got.String() != c.account {
			t.Errorf("AssociatedTokenAddress(%s, %s) = %s, %v, want %s", c.owner, c.mint, got, err, c.account)
		}
	}
}

func TestPublicKeyBytes(t *testing.T) {
	cases := []struct {
		key PublicKey
		hex string
	}{
		{SystemProgramID, strings.Repeat("00", 32)},
		{TokenProgramID, "06ddf6e1d765a193d9cbe146ceeb79ac1cb485ed5f5b37913a8cf5857eff00a9"},
		{AssociatedTokenProgramID, "8c97258f4e2489f1bb3d1029148e0d830b5a1399daff1084048e7bd8dbe9f859"},
		// The smallest and the largest number with a zero byte in front, and the largest of all
		{MustPublicKeyFromBase58("11111111111111111111111111111112"), strings.Repeat("00", 31) + "01"},
		{MustPublicKeyFromBase58("JEKNVnkbo3jma5nREBBJCDoXFVeKkD56V3xKrvRmWxFG"), strings.Repeat("ff", 32)},
	}
	for _, c := range cases {
		if got := hex.EncodeToString(c.key[:]); got != c.hex {
			t.Errorf("%s is %s, want %s", c.key, got, c.hex)
		}
	}
	if got := SystemProgramID.String(); got != "11111111111111111111111111111111" {
		t.Errorf("SystemProgramID = %s", got)
	}
}

func TestPublicKeyFromBase58Refuses(t *testing.T) {
	const token = "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"
	for _, s := range []string{
		"",
		token[:42],                 // 31 bytes
		token + "1",                // 44 characters, 33 bytes
		"1" + token,                // a zero byte in front, 33 bytes
		strings.Repeat("1", 31),    // 31 zero bytes
		strings.Repeat("1", 33),    // 33 zero bytes
		strings.Repeat("z", 44),    // above 32 bytes
		strings.Repeat("z", 10000), // refused by its length
		"0" + token[1:],
		"O" + token[1:],
		"I" + token[1:],
		"l" + token[1:],
		" " + token,
		token + "\n",
		"é" + token[2:],
	} {
		if key, err := PublicKeyFromBase58(s); err == nil {
			t.Errorf("PublicKeyFromBase58(%.50q) = %s, want an error", s, key)
		}
	}
}

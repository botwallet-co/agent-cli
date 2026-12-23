package frost

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
)

// The English vectors of the reference implementation, all 24 of them:
// https://github.com/trezor/python-mnemonic/blob/master/vectors.json
var bip39Vectors = []struct{ entropy, mnemonic string }{
	{"00000000000000000000000000000000", "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"},
	{"7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f", "legal winner thank year wave sausage worth useful legal winner thank yellow"},
	{"80808080808080808080808080808080", "letter advice cage absurd amount doctor acoustic avoid letter advice cage above"},
	{"ffffffffffffffffffffffffffffffff", "zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo wrong"},
	{"000000000000000000000000000000000000000000000000", "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon agent"},
	{"7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f", "legal winner thank year wave sausage worth useful legal winner thank year wave sausage worth useful legal will"},
	{"808080808080808080808080808080808080808080808080", "letter advice cage absurd amount doctor acoustic avoid letter advice cage absurd amount doctor acoustic avoid letter always"},
	{"ffffffffffffffffffffffffffffffffffffffffffffffff", "zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo when"},
	{"0000000000000000000000000000000000000000000000000000000000000000", "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon art"},
	{"7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f", "legal winner thank year wave sausage worth useful legal winner thank year wave sausage worth useful legal winner thank year wave sausage worth title"},
	{"8080808080808080808080808080808080808080808080808080808080808080", "letter advice cage absurd amount doctor acoustic avoid letter advice cage absurd amount doctor acoustic avoid letter advice cage absurd amount doctor acoustic bless"},
	{"ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", "zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo vote"},
	{"9e885d952ad362caeb4efe34a8e91bd2", "ozone drill grab fiber curtain grace pudding thank cruise elder eight picnic"},
	{"6610b25967cdcca9d59875f5cb50b0ea75433311869e930b", "gravity machine north sort system female filter attitude volume fold club stay feature office ecology stable narrow fog"},
	{"68a79eaca2324873eacc50cb9c6eca8cc68ea5d936f98787c60c7ebc74e6ce7c", "hamster diagram private dutch cause delay private meat slide toddler razor book happy fancy gospel tennis maple dilemma loan word shrug inflict delay length"},
	{"c0ba5a8e914111210f2bd131f3d5e08d", "scheme spot photo card baby mountain device kick cradle pact join borrow"},
	{"6d9be1ee6ebd27a258115aad99b7317b9c8d28b6d76431c3", "horn tenant knee talent sponsor spell gate clip pulse soap slush warm silver nephew swap uncle crack brave"},
	{"9f6a2878b2520799a44ef18bc7df394e7061a224d2c33cd015b157d746869863", "panda eyebrow bullet gorilla call smoke muffin taste mesh discover soft ostrich alcohol speed nation flash devote level hobby quick inner drive ghost inside"},
	{"23db8160a31d3e0dca3688ed941adbf3", "cat swing flag economy stadium alone churn speed unique patch report train"},
	{"8197a4a47f0425faeaa69deebc05ca29c0a5b5cc76ceacc0", "light rule cinnamon wrap drastic word pride squirrel upgrade then income fatal apart sustain crack supply proud access"},
	{"066dca1a2bb7e8a1db2832148ce9933eea0f3ac9548d793112d9a95c9407efad", "all hour make first leader extend hole alien behind guard gospel lava path output census museum junior mass reopen famous sing advance salt reform"},
	{"f30f8c1da665478f49b001d94c5fc452", "vessel ladder alter error federal sibling chat ability sun glass valve picture"},
	{"c10ec20dc3cd9f652c7fac2f1230f7a3c828389a14392f05", "scissors invite lock maple supreme raw rapid void congress muscle digital elegant little brisk hair mango congress clump"},
	{"f585c11aec520db57dd353c69554b21a89b20fb0650966fa0a9d6f74fd989d8f", "void come effort suffer camp survey warrior heavy shoot primary clutch crush open amazing screen patrol group space point ten exist slush involve unfold"},
}

func TestBIP39Vectors(t *testing.T) {
	for _, v := range bip39Vectors {
		entropy, err := hex.DecodeString(v.entropy)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := mnemonicFromEntropy(entropy); err != nil || got != v.mnemonic {
			t.Errorf("mnemonicFromEntropy(%s) = %q, %v, want %q", v.entropy, got, err, v.mnemonic)
		}
		if got, err := entropyFromMnemonic(v.mnemonic); err != nil || !bytes.Equal(got, entropy) {
			t.Errorf("entropyFromMnemonic(%q) = %x, %v, want %s", v.mnemonic, got, err, v.entropy)
		}
	}
}

// The words of every wallet's Key 1 are positions in this list, so it must
// never change. The hash is that of the BIP's english.txt.
func TestWordList(t *testing.T) {
	const want = "2f5eed53a4727b4bf8880d8f3f199efc90e58503646d9ff8eff3a2ed3b24dbda"
	sum := sha256.Sum256([]byte(strings.Join(wordList, "\n") + "\n"))
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Errorf("the word list has SHA-256 %s, want %s", got, want)
	}
	if len(wordList) != 2048 || !slices.IsSorted(wordList) {
		t.Errorf("%d words, sorted: %v", len(wordList), slices.IsSorted(wordList))
	}
}

func TestEntropyFromMnemonicWhiteSpace(t *testing.T) {
	v := bip39Vectors[12]
	typed := "\n  " + strings.ReplaceAll(v.mnemonic, " ", " \t\r\n") + " \n"
	if got, err := entropyFromMnemonic(typed); err != nil || hex.EncodeToString(got) != v.entropy {
		t.Errorf("entropyFromMnemonic(%q) = %x, %v, want %s", typed, got, err, v.entropy)
	}
}

func TestEntropyFromMnemonicRefuses(t *testing.T) {
	good := bip39Vectors[12].mnemonic
	words := strings.Fields(good)
	swapped := slices.Clone(words)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	for name, mnemonic := range map[string]string{
		"nothing":               "",
		"11 words":              strings.Join(words[:11], " "),
		"13 words":              good + " abandon",
		"9 words":               strings.Join(words[:9], " "),
		"27 words":              strings.Repeat("abandon ", 27),
		"a word not listed":     strings.Replace(good, "drill", "drills", 1),
		"the start of a word":   strings.Replace(good, "drill", "dril", 1),
		"a capital letter":      strings.Replace(good, "drill", "Drill", 1),
		"another last word":     strings.Replace(good, "picnic", "zoo", 1),
		"two words swapped":     strings.Join(swapped, " "),
		"a comma between words": strings.Replace(good, " ", ",", 1),
	} {
		entropy, err := entropyFromMnemonic(mnemonic)
		if err == nil {
			t.Errorf("%s: read as %x, want an error", name, entropy)
			continue
		}
		for _, word := range words {
			if strings.Contains(err.Error(), word) {
				t.Errorf("%s: the error quotes a word of the key share: %v", name, err)
			}
		}
	}
}

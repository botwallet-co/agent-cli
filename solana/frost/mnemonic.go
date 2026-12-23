package frost

import (
	"crypto/sha256"
	_ "embed"
	"errors"
	"slices"
	"strings"
)

// BIP39: entropy written as words of a 2048-word list, 11 bits each. After
// the entropy comes a checksum: the first bit of its SHA-256 for every 32
// bits of entropy. https://github.com/bitcoin/bips/blob/master/bip-0039.mediawiki

// bip39-english.txt is the BIP's english.txt, unchanged.
//
//go:embed bip39-english.txt
var bip39English string

// wordList is in alphabetical order.
var wordList = strings.Fields(bip39English)

const bitsPerWord = 11

// mnemonicFromEntropy returns the words for entropy, which must be 16, 20,
// 24, 28 or 32 bytes: 12, 15, 18, 21 or 24 words.
func mnemonicFromEntropy(entropy []byte) (string, error) {
	if len(entropy) < 16 || len(entropy) > 32 || len(entropy)%4 != 0 {
		return "", errors.New("entropy must be 16, 20, 24, 28 or 32 bytes")
	}
	checksum := sha256.Sum256(entropy)
	bits := append(slices.Clone(entropy), checksum[0]) // at most 8 bits of it are used

	words := make([]string, len(entropy)/4*3)
	for i := range words {
		index := 0
		for bit := i * bitsPerWord; bit < (i+1)*bitsPerWord; bit++ {
			index = index<<1 | int(bits[bit/8]>>(7-bit%8)&1)
		}
		words[i] = wordList[index]
	}
	return strings.Join(words, " "), nil
}

// entropyFromMnemonic returns the entropy the words stand for. The words may
// have any white space between and around them. It is an error if there are
// not 12, 15, 18, 21 or 24 of them, one is not in the list, or the checksum
// is wrong. An error does not quote the words: they are a key share.
func entropyFromMnemonic(mnemonic string) ([]byte, error) {
	words := strings.Fields(mnemonic)
	if len(words) < 12 || len(words) > 24 || len(words)%3 != 0 {
		return nil, errors.New("a mnemonic has 12, 15, 18, 21 or 24 words")
	}
	bits := make([]byte, (len(words)*bitsPerWord+7)/8)
	for i, word := range words {
		index, ok := slices.BinarySearch(wordList, word)
		if !ok {
			return nil, errors.New("a word is not in the BIP39 list")
		}
		for b := range bitsPerWord {
			bit := i*bitsPerWord + b
			bits[bit/8] |= byte(index>>(bitsPerWord-1-b)&1) << (7 - bit%8)
		}
	}

	size := len(words) / 3 * 4
	entropy, got := bits[:size], bits[size]
	checksum := sha256.Sum256(entropy)
	unused := 8 - size/4 // bits of the last byte that are not checksum
	if got != checksum[0]>>unused<<unused {
		return nil, errors.New("the checksum is wrong")
	}
	return entropy, nil
}

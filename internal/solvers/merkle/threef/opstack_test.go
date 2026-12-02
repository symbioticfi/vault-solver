package threef

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

func TestL2Alias(t *testing.T) {
	for _, tc := range []struct{ name, l1, want string }{
		// The example in the OP Stack address aliasing documentation.
		{"plain", "0x0000000000000000000000000000000000000001", "0x1111000000000000000000000000000000001112"},
		{"wraps modulo 2^160", "0xFFfFfFffFFfffFFfFFfFFFFFffFFFffffFfFFFfF", "0x1111000000000000000000000000000000001110"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := l2Alias(common.HexToAddress(tc.l1)); got != common.HexToAddress(tc.want) {
				t.Fatalf("alias = %s, want %s", got.Hex(), tc.want)
			}
		})
	}
}

// A real Base deposit: Ethereum transaction
// 0x20ce111b88baa7481c6658cd304227796f67d85d4a3261921fe9c2d053691731, log 497 of block
// 0xf8ec5f9716e5326b3e7e5bc3b5bd968dff9324a6cda686f2550c289e07fc7f92.
func TestDecodeDepositMatchesMainnet(t *testing.T) {
	opaque := common.FromHex("0x00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000004bdd000d764ad0b000100000000000000000000000000000000000000000000000000000009defc000000000000000000000000dab785f7719108390a26ff8d167e40ae4789f8d7000000000000000000000000ba78a06459a85b6d01a613294fe91cf9ce8326cb0000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000c000000000000000000000000000000000000000000000000000000000000000246d5d6eb7d5f12a26453be2c90393029497e74cca5443a4cb190178678ef9ce6e64be936700000000000000000000000000000000000000000000000000000000")
	if len(opaque) != 0x16d {
		t.Fatalf("fixture is %d bytes", len(opaque))
	}
	from, to := common.HexToAddress("0x977f82a600a1414e583f7f13623f1ac5d58b1c0b"), common.HexToAddress("0x4200000000000000000000000000000000000007")
	deposit, err := decodeDeposit(common.HexToHash("0xf8ec5f9716e5326b3e7e5bc3b5bd968dff9324a6cda686f2550c289e07fc7f92"), 0x1f1, from, to, opaque)
	if err != nil {
		t.Fatal(err)
	}
	// The Base transaction this deposit became (type 0x7e, same sender, target and input).
	if want := common.HexToHash("0x8a81480b96b9859a16985d7f77cdcf19def305d2b5bfd57883f9c6d853452632"); deposit.L2Hash != want {
		t.Fatalf("L2 hash = %s, want %s", deposit.L2Hash.Hex(), want.Hex())
	}
	if deposit.From != from || deposit.To != to || len(deposit.Data) != 0x16d-73 {
		t.Fatalf("deposit = %+v", deposit)
	}
	if _, err := decodeDeposit(common.Hash{}, 0, from, to, opaque[:72]); err == nil {
		t.Fatal("truncated opaque data accepted")
	}
}

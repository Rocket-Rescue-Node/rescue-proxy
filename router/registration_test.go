package router

import (
	"errors"
	"testing"

	"github.com/Rocket-Rescue-Node/guarded-beacon-proxy/jsontypes"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/ethereum/go-ethereum/common/hexutil"
)

func TestVerifyRegistration(t *testing.T) {
	mainnet := phase0.Domain(hexutil.MustDecode("0x00000001f5a5fd42d16a20302798ef6ed309979b43003d2320d9f0e8ea9831a9"))

	// Signed by blst with a well-known interop key, over a root which was computed separately
	valid := jsontypes.SignedValidatorRegistration{
		Message: jsontypes.RegisterValidatorMessage{
			FeeRecipient: "0xabcf8e0d4e9587369b2301d0790347320302cc09",
			GasLimit:     "60000000",
			Timestamp:    "1766620800",
			Pubkey:       "0xa99a76ed7796f7be22d5b7e85deeb7c5677e88e511e0b337618f8c4eb61349b4bf2d153f649f7b53359fe8b94a38e44c",
		},
		Signature: "0x88f7b0541660b8bc4f2bd7939fb6561f83f1f5c413d5b0a75a5772c985a6b8264379631f736df8a52b527eb2f9de305904b1251ab892a919056bd2094a677965a1c395509a7800869128e284e146191033f5c9f48858da094f181cbd8c2049bb",
	}
	if err := verifyRegistration(valid, mainnet); err != nil {
		t.Fatal("expected a valid signature, got", err)
	}
	if err := verifyRegistration(valid, phase0.Domain{0x00, 0x00, 0x00, 0x01}); !errors.Is(err, errInvalidSignature) {
		t.Fatal("expected an invalid signature on another network, got", err)
	}

	infinity := func(size int) string {
		return hexutil.Encode(append([]byte{0xc0}, make([]byte, size-1)...))
	}

	for name, modify := range map[string]func(*jsontypes.SignedValidatorRegistration){
		"FeeRecipient": func(r *jsontypes.SignedValidatorRegistration) {
			r.Message.FeeRecipient = "0x6666666666666666666666666666666666666666"
		},
		"GasLimit":  func(r *jsontypes.SignedValidatorRegistration) { r.Message.GasLimit = "1" },
		"Timestamp": func(r *jsontypes.SignedValidatorRegistration) { r.Message.Timestamp = "1766620801" },
		"Pubkey": func(r *jsontypes.SignedValidatorRegistration) {
			// Interop key 1
			r.Message.Pubkey = "0xb89bebc699769726a318c8e9971bd3171297c61aea4a6578a7a4f94b547dcba5bac16a89108b6b6a1fe3695d1a874a0b"
		},
		"Infinity": func(r *jsontypes.SignedValidatorRegistration) {
			// Every message has the same signature under this pubkey, so it proves nothing
			r.Message.Pubkey = infinity(48)
			r.Signature = infinity(96)
		},
		"NotOnCurve": func(r *jsontypes.SignedValidatorRegistration) { r.Signature = "0x" + r.Signature[4:] + "bb" },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := valid
			modify(&invalid)
			if err := verifyRegistration(invalid, mainnet); !errors.Is(err, errInvalidSignature) {
				t.Fatal("expected an invalid signature, got", err)
			}
		})
	}

	for name, modify := range map[string]func(*jsontypes.SignedValidatorRegistration){
		"FeeRecipient": func(r *jsontypes.SignedValidatorRegistration) { r.Message.FeeRecipient = "0x01" },
		// Truncating this gives the address that was signed
		"LongFeeRecipient": func(r *jsontypes.SignedValidatorRegistration) { r.Message.FeeRecipient += "00" },
		"GasLimit":         func(r *jsontypes.SignedValidatorRegistration) { r.Message.GasLimit = "-1" },
		"EmptySignature":   func(r *jsontypes.SignedValidatorRegistration) { r.Signature = "" },
		"ShortSignature":   func(r *jsontypes.SignedValidatorRegistration) { r.Signature = "0x00" },
	} {
		t.Run("Malformed"+name, func(t *testing.T) {
			malformed := valid
			modify(&malformed)
			if err := verifyRegistration(malformed, mainnet); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

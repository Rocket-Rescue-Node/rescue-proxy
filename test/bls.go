package test

import (
	"math/big"
	"math/rand"

	bls12381 "github.com/consensys/gnark-crypto/ecc/bls12-381"
	"github.com/consensys/gnark-crypto/ecc/bls12-381/fr"
	rptypes "github.com/rocket-pool/smartnode/bindings/types"
)

// Key is a validator's BLS key.
type Key struct {
	Pubkey rptypes.ValidatorPubkey
	secret *big.Int
}

// Sign signs a signing root, as a validator client would.
func (k *Key) Sign(signingRoot [32]byte) []byte {
	point, err := bls12381.HashToG2(signingRoot[:], []byte("BLS_SIG_BLS12381G2_XMD:SHA-256_SSWU_RO_POP_"))
	if err != nil {
		panic(err)
	}
	signature := point.ScalarMultiplication(&point, k.secret).Bytes()
	return signature[:]
}

func randKey(r *rand.Rand) *Key {
	secret := new(big.Int).Rand(r, fr.Modulus())
	_, _, g1, _ := bls12381.Generators()
	pubkey := g1.ScalarMultiplication(&g1, secret).Bytes()
	return &Key{
		Pubkey: rptypes.BytesToValidatorPubkey(pubkey[:]),
		secret: secret,
	}
}

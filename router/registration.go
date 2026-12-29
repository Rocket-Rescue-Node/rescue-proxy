package router

import (
	"encoding/json"
	"errors"

	"github.com/Rocket-Rescue-Node/guarded-beacon-proxy/jsontypes"
	apiv1 "github.com/attestantio/go-eth2-client/api/v1"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	bls12381 "github.com/consensys/gnark-crypto/ecc/bls12-381"
	"github.com/ethereum/go-ethereum/common"
)

// The domain separation tag for every signature on the beacon chain
var blsDST = []byte("BLS_SIG_BLS12381G2_XMD:SHA-256_SSWU_RO_POP_")

var (
	errInvalidFeeRecipient = errors.New("invalid fee recipient")
	errInvalidSignature    = errors.New("invalid signature")
)

// verifyRegistration returns an error unless the registration was signed by the validator it's for.
func verifyRegistration(registration jsontypes.SignedValidatorRegistration, domain phase0.Domain) error {
	// Converting it below would truncate or pad any other length, and the result could have a valid signature,
	// though it isn't what gets proxied
	if !common.IsHexAddress(registration.Message.FeeRecipient) {
		return errInvalidFeeRecipient
	}

	// Convert to a type which can be hashed. Both have the same JSON encoding.
	encoded, err := json.Marshal(registration)
	if err != nil {
		return err
	}
	var signed apiv1.SignedValidatorRegistration
	if err := json.Unmarshal(encoded, &signed); err != nil {
		return err
	}

	return verifySignedObject(signed.Message, domain, signed.Message.Pubkey, signed.Signature[:])
}

// verifySignedObject returns an error unless an object was signed by a validator, for a domain.
func verifySignedObject(object interface{ HashTreeRoot() ([32]byte, error) }, domain phase0.Domain, pubkey phase0.BLSPubKey, signature []byte) error {
	objectRoot, err := object.HashTreeRoot()
	if err != nil {
		return err
	}
	signingData := &phase0.SigningData{ObjectRoot: objectRoot, Domain: domain}
	signingRoot, err := signingData.HashTreeRoot()
	if err != nil {
		return err
	}

	if len(signature) != phase0.SignatureLength || !verifySignature(pubkey, signingRoot, phase0.BLSSignature(signature)) {
		return errInvalidSignature
	}
	return nil
}

// verifySignature checks a BLS signature over a signing root.
func verifySignature(pubkey phase0.BLSPubKey, signingRoot [32]byte, signature phase0.BLSSignature) bool {
	// SetBytes also checks that the points are in the right subgroups
	var pk bls12381.G1Affine
	if _, err := pk.SetBytes(pubkey[:]); err != nil || pk.IsInfinity() {
		return false
	}
	var sig bls12381.G2Affine
	if _, err := sig.SetBytes(signature[:]); err != nil {
		return false
	}
	message, err := bls12381.HashToG2(signingRoot[:], blsDST)
	if err != nil {
		return false
	}

	// Valid if e(pk, message) == e(g1, sig), or equivalently, if e(pk, message) * e(-g1, sig) == 1
	_, _, g1, _ := bls12381.Generators()
	g1.Neg(&g1)
	valid, err := bls12381.PairingCheck([]bls12381.G1Affine{pk, g1}, []bls12381.G2Affine{message, sig})
	return err == nil && valid
}

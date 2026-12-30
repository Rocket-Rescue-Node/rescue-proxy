package router

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	prysmpb "github.com/OffchainLabs/prysm/v7/proto/prysm/v1alpha1"
	gbp "github.com/Rocket-Rescue-Node/guarded-beacon-proxy"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"go.uber.org/zap"
)

// Prysm's validator client submits attestations with this. Others are submitted over HTTP.
const attestationMethod = "/ethereum.eth.v1alpha1.BeaconNodeValidator/ProposeAttestationElectra"

// guardAttestation only lets validators attest for themselves, in the slot and committee they're assigned to.
func (pr *ProxyRouter) guardAttestation(attestation *prysmpb.SingleAttestation, ctx context.Context) (gbp.AuthenticationStatus, error) {
	pr.m.Counter("attestation").Inc()

	authInfo, err := pr.readContext(ctx)
	if err != nil {
		pr.Logger.Warn("Error reading cached data from request context", zap.Error(err))
		return gbp.InternalError, err
	}

	data, err := attestationData(attestation.Data)
	if err != nil {
		return gbp.BadRequest, err
	}
	validatorIndex := phase0.ValidatorIndex(attestation.AttesterIndex)
	committeeIndex := phase0.CommitteeIndex(attestation.CommitteeId)
	logger := pr.Logger.With(
		zap.Uint64("slot", uint64(data.Slot)),
		zap.Uint64("committee", uint64(committeeIndex)),
		zap.Uint64("validator", uint64(validatorIndex)),
		zap.String("node", authInfo.nodeAddr.String()))

	// Blocks can include attestations until the end of the next epoch
	currentSlot := pr.CL.CurrentSlot()
	epoch := pr.CL.EpochOf(data.Slot)
	if data.Slot > currentSlot+1 || epoch+1 < pr.CL.EpochOf(currentSlot) || epoch != data.Target.Epoch {
		pr.m.Counter("attestation_wrong_slot").Inc()
		logger.Warn("Attestation for the wrong slot", zap.Uint64("current slot", uint64(currentSlot)))
		return gbp.BadRequest, fmt.Errorf("can't attest to slot %d and epoch %d during slot %d", data.Slot, data.Target.Epoch, currentSlot)
	}

	committee := pr.CL.GetCommittee(data.Slot, committeeIndex)
	if committee == nil {
		// The beacon node couldn't tell us. Let it through, because if it's from the validator, refusing it would make
		// them miss their attestation.
		pr.m.Counter("attestation_unknown_committee").Inc()
		logger.Error("Attestation for a slot with unknown committees")
		return gbp.Allowed, nil
	}
	if !slices.Contains(committee.Members, validatorIndex) {
		pr.m.Counter("attestation_wrong_committee").Inc()
		logger.Warn("Attestation from a validator which isn't in the committee")
		return gbp.BadRequest, fmt.Errorf("validator %d isn't in committee %d of slot %d", validatorIndex, committeeIndex, data.Slot)
	}

	strIndex := strconv.FormatUint(uint64(validatorIndex), 10)
	validators, err := pr.CL.GetValidatorInfo([]string{strIndex})
	if err != nil {
		logger.Error("Error while querying CL for validator info", zap.Error(err))
		return gbp.InternalError, err
	}
	validator, found := validators[strIndex]
	if !found {
		logger.Error("Attestation from a validator which is in a committee, but unknown")
		return gbp.InternalError, fmt.Errorf("validator %d is unknown", validatorIndex)
	}

	if err := verifySignedObject(data, committee.Domain, phase0.BLSPubKey(validator.Pubkey), attestation.Signature); err != nil {
		pr.m.Counter("attestation_invalid_signature").Inc()
		logger.Warn("Attestation without a valid signature", zap.Error(err))
		return gbp.BadRequest, fmt.Errorf("error verifying attestation of validator %d: %w", validatorIndex, err)
	}

	return gbp.Allowed, nil
}

// attestationData converts the data to a type which can be hashed.
func attestationData(data *prysmpb.AttestationData) (*phase0.AttestationData, error) {
	for _, root := range [][]byte{data.GetBeaconBlockRoot(), data.GetSource().GetRoot(), data.GetTarget().GetRoot()} {
		if len(root) != phase0.RootLength {
			return nil, errors.New("invalid root in attestation")
		}
	}

	return &phase0.AttestationData{
		Slot:            phase0.Slot(data.Slot),
		Index:           phase0.CommitteeIndex(data.CommitteeIndex),
		BeaconBlockRoot: phase0.Root(data.BeaconBlockRoot),
		Source:          &phase0.Checkpoint{Epoch: phase0.Epoch(data.Source.Epoch), Root: phase0.Root(data.Source.Root)},
		Target:          &phase0.Checkpoint{Epoch: phase0.Epoch(data.Target.Epoch), Root: phase0.Root(data.Target.Root)},
	}, nil
}

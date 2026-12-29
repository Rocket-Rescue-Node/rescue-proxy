package router

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	gbp "github.com/Rocket-Rescue-Node/guarded-beacon-proxy"
	"github.com/Rocket-Rescue-Node/rescue-proxy/pb"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/ethereum/go-ethereum/common/hexutil"
	prysmpb "github.com/prysmaticlabs/prysm/v4/proto/prysm/v1alpha1"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

const (
	// The slot to build a block for comes after this
	blockRequestPath = "/eth/v3/validator/blocks/"
	// Prysm's equivalent
	blockRequestMethod = "/ethereum.eth.v1alpha1.BeaconNodeValidator/GetBeaconBlock"

	randaoRevealParam = "randao_reveal"
	// Asks the beacon node not to check the RANDAO reveal. Validator clients don't use it.
	skipRandaoVerificationParam = "skip_randao_verification"
)

var errInvalidRandaoReveal = errors.New("invalid randao_reveal")

// guardBlockRequest only lets a slot's proposer ask for its block.
//
// Beacon nodes are made for a single user, but everyone shares ours, and only the proposer has a use for its block.
// The RANDAO reveal is the proposer's signature, so it proves that the request is from its validator client.
func (pr *ProxyRouter) guardBlockRequest(slot phase0.Slot, randaoReveal []byte, ctx context.Context) (gbp.AuthenticationStatus, error) {
	pr.m.Counter("block_request").Inc()

	authInfo, err := pr.readContext(ctx)
	if err != nil {
		pr.Logger.Warn("Error reading cached data from request context", zap.Error(err))
		return gbp.InternalError, err
	}
	logger := pr.Logger.With(zap.Uint64("slot", uint64(slot)), zap.String("node", authInfo.nodeAddr.String()))

	// Validator clients ask when the slot starts, which could be slightly early if their clock is fast
	currentSlot := pr.CL.CurrentSlot()
	if slot != currentSlot && slot != currentSlot+1 {
		pr.m.Counter("block_request_wrong_slot").Inc()
		logger.Warn("Block requested for the wrong slot", zap.Uint64("current slot", uint64(currentSlot)))
		return gbp.BadRequest, fmt.Errorf("can't request a block for slot %d during slot %d", slot, currentSlot)
	}

	proposer := pr.CL.GetProposer(slot)
	if proposer == nil {
		// The beacon node couldn't tell us. Let the request through, because if it's from the proposer, refusing it
		// would make them miss their block.
		pr.m.Counter("block_request_unknown_proposer").Inc()
		logger.Error("Block requested for a slot with an unknown proposer")
		return gbp.Allowed, nil
	}

	if len(randaoReveal) != phase0.SignatureLength ||
		!verifySignature(proposer.Pubkey, proposer.RandaoRoot, phase0.BLSSignature(randaoReveal)) {
		pr.m.Counter("block_request_invalid_randao_reveal").Inc()
		logger.Warn("Block requested without the proposer's RANDAO reveal")
		return gbp.BadRequest, fmt.Errorf("%w: not signed by the proposer of slot %d", errInvalidRandaoReveal, slot)
	}

	return gbp.Allowed, nil
}

// guardHTTPRequest guards the HTTP endpoints which guarded-beacon-proxy doesn't have a specific guard for.
func (pr *ProxyRouter) guardHTTPRequest(r *http.Request) (gbp.AuthenticationStatus, error) {
	requestedSlot, isBlockRequest := strings.CutPrefix(r.URL.Path, blockRequestPath)
	if !isBlockRequest {
		return gbp.Allowed, nil
	}

	slot, err := strconv.ParseUint(requestedSlot, 10, 64)
	if err != nil {
		return gbp.BadRequest, errors.New("invalid slot")
	}
	randaoReveal, err := hexutil.Decode(r.URL.Query().Get(randaoRevealParam))
	if err != nil {
		return gbp.BadRequest, fmt.Errorf("%w: %w", errInvalidRandaoReveal, err)
	}

	status, err := pr.guardBlockRequest(phase0.Slot(slot), randaoReveal, r.Context())
	if err != nil {
		return status, err
	}

	// If there were several, the beacon node could use another one, so only proxy the one we checked
	query := removeParam(r.URL.RawQuery, randaoRevealParam)
	// We can't check it without knowing the proposer, so don't let the beacon node skip its own check
	query = removeParam(query, skipRandaoVerificationParam)
	r.URL.RawQuery = strings.TrimPrefix(query+"&"+randaoRevealParam+"="+hexutil.Encode(randaoReveal), "&")
	return gbp.Allowed, nil
}

// guardGRPCMessage guards the gRPC methods which guarded-beacon-proxy doesn't have a specific guard for.
func (pr *ProxyRouter) guardGRPCMessage(method string, message []byte, ctx context.Context) (gbp.AuthenticationStatus, error) {
	switch method {
	case blockRequestMethod:
		request := &prysmpb.BlockRequest{}
		if err := proto.Unmarshal(message, request); err != nil {
			return gbp.BadRequest, err
		}
		return pr.guardBlockRequest(phase0.Slot(request.Slot), request.RandaoReveal, ctx)

	case attestationMethod:
		attestation := &pb.SingleAttestation{}
		if err := proto.Unmarshal(message, attestation); err != nil {
			return gbp.BadRequest, err
		}
		return pr.guardAttestation(attestation, ctx)
	}

	return gbp.Allowed, nil
}

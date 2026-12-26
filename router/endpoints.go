package router

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// allowedEndpoints are the only HTTP endpoints which are proxied.
//
// Beacon nodes also serve admin endpoints, which can remove peers, change log levels, and so on. Everyone
// shares the same beacon node, so nobody should be able to use them through the proxy.
//
// Paths are written as they are in https://github.com/ethereum/beacon-APIs
var allowedEndpoints = newEndpoints(
	// Tagged as ValidatorRequiredApi in the spec, except for the following, which Gloas needs, but which
	// can't be allowed until they are guarded:
	//   - POST /eth/v1/validator/proposer_preferences sets the fee recipient, like prepare_beacon_proposer
	//   - POST /eth/v4/validator/blocks/{slot} makes the beacon node send requests to URLs in the body.
	//     So does POST /eth/v1/validator/builder_preferences, though it isn't tagged.
	"GET /eth/v1/beacon/genesis",
	"GET /eth/v1/beacon/states/{state_id}/fork",
	"GET /eth/v1/beacon/states/{state_id}/validators/{validator_id}",
	"POST /eth/v1/beacon/execution_payload_envelopes",
	"POST /eth/v1/beacon/pool/payload_attestations",
	"POST /eth/v1/beacon/pool/sync_committees",
	"POST /eth/v2/beacon/blinded_blocks",
	"POST /eth/v2/beacon/blocks",
	"POST /eth/v2/beacon/pool/attestations",
	"GET /eth/v1/config/spec",
	"GET /eth/v1/events",
	"GET /eth/v1/node/syncing",
	"GET /eth/v1/validator/attestation_data",
	"POST /eth/v1/validator/beacon_committee_subscriptions",
	"POST /eth/v1/validator/contribution_and_proofs",
	"POST /eth/v1/validator/duties/attester/{epoch}",
	"GET /eth/v1/validator/duties/proposer/{epoch}",
	"POST /eth/v1/validator/duties/ptc/{epoch}",
	"POST /eth/v1/validator/duties/sync/{epoch}",
	"GET /eth/v1/validator/execution_payload_envelopes/{slot}/{beacon_block_root}",
	"GET /eth/v1/validator/payload_attestation_data",
	"POST /eth/v1/validator/prepare_beacon_proposer", // guarded
	"GET /eth/v1/validator/sync_committee_contribution",
	"POST /eth/v1/validator/sync_committee_subscriptions",
	"POST /eth/v2/validator/aggregate_and_proofs",
	"GET /eth/v2/validator/aggregate_attestation",
	"GET /eth/v2/validator/duties/proposer/{epoch}",
	"GET /eth/v3/validator/blocks/{slot}",

	// Liveness of the beacon node, and of validators for doppelganger protection
	"GET /eth/v1/node/health",
	"GET /eth/v1/node/peer_count",
	"GET /eth/v1/node/version",
	"GET /eth/v2/node/version",
	"POST /eth/v1/validator/liveness/{epoch}",

	// Not tagged as ValidatorRequiredApi, but validator clients use them anyway
	"POST /eth/v1/beacon/blinded_blocks",                        // Nimbus v25.11. Later versions use v2.
	"GET /eth/v1/beacon/blocks/{block_id}/root",                 // Lighthouse, Lodestar, Prysm
	"GET /eth/v1/beacon/headers",                                // Prysm
	"GET /eth/v1/beacon/headers/{block_id}",                     // Nimbus, Prysm, Teku
	"POST /eth/v1/beacon/pool/voluntary_exits",                  // Lodestar, Prysm, Teku
	"GET /eth/v1/beacon/states/{state_id}/committees",           // Prysm
	"GET /eth/v1/beacon/states/{state_id}/finality_checkpoints", // Prysm
	"GET /eth/v1/beacon/states/{state_id}/validators",           // Nimbus, Prysm, Teku
	"POST /eth/v1/beacon/states/{state_id}/validators",          // Lodestar, Prysm, Teku
	"GET /eth/v2/beacon/blocks/{block_id}",                      // Prysm
	"GET /eth/v1/config/deposit_contract",                       // Prysm
	"GET /eth/v1/config/fork_schedule",                          // Nimbus
	"POST /eth/v1/validator/register_validator",                 // All of them, for MEV. Guarded.
	"POST /prysm/validators/performance",                        // Prysm, to log its epoch summaries. Not in the spec.
)

// allowedMethods are the only gRPC methods which are proxied, for the same reason. Only Prysm uses gRPC.
//
// Some of Prysm's Node methods return the beacon node's IP address, which mustn't be public. As above, these can't
// be allowed until they are guarded:
//   - SubmitSignedProposerPreferences sets the fee recipient, like PrepareBeaconProposer
//   - SubmitBuilderPreferences makes the beacon node send requests to URLs in the message. Once Gloas is active,
//     GetBeaconBlock does too, if the message has a builder_config.
var allowedMethods = newMethods(
	"BeaconChain/GetChainHead",
	"BeaconChain/GetValidatorPerformance",
	"BeaconChain/ListValidatorBalances",
	"BeaconChain/ListValidators",

	"BeaconNodeValidator/AggregatedSigAndAggregationBits",
	"BeaconNodeValidator/AssignValidatorToSubnet",
	"BeaconNodeValidator/CheckDoppelGanger",
	"BeaconNodeValidator/DomainData",
	"BeaconNodeValidator/GetAttestationData",
	"BeaconNodeValidator/GetAttesterDuties",
	"BeaconNodeValidator/GetBeaconBlock",
	"BeaconNodeValidator/GetDuties",
	"BeaconNodeValidator/GetDutiesV2",
	"BeaconNodeValidator/GetExecutionPayloadEnvelope",
	"BeaconNodeValidator/GetExecutionPayloadEnvelopeV2",
	"BeaconNodeValidator/GetFeeRecipientByPubKey",
	"BeaconNodeValidator/GetProposerDutiesV2",
	"BeaconNodeValidator/GetPTCDuties",
	"BeaconNodeValidator/GetSyncCommitteeContribution",
	"BeaconNodeValidator/GetSyncCommitteeDuties",
	"BeaconNodeValidator/GetSyncMessageBlockRoot",
	"BeaconNodeValidator/GetSyncSubcommitteeIndex",
	"BeaconNodeValidator/MultipleValidatorStatus",
	"BeaconNodeValidator/PayloadAttestationData",
	"BeaconNodeValidator/PrepareBeaconProposer", // guarded
	"BeaconNodeValidator/ProposeAttestation",
	"BeaconNodeValidator/ProposeAttestationElectra",
	"BeaconNodeValidator/ProposeBeaconBlock",
	"BeaconNodeValidator/ProposeExit",
	"BeaconNodeValidator/PublishExecutionPayloadEnvelope",
	"BeaconNodeValidator/PublishExecutionPayloadEnvelopeV2",
	"BeaconNodeValidator/StreamBlocksAltair",
	"BeaconNodeValidator/StreamExecutionPayloadAvailable",
	"BeaconNodeValidator/StreamSlots",
	"BeaconNodeValidator/SubmitAggregateSelectionProof",
	"BeaconNodeValidator/SubmitAggregateSelectionProofElectra",
	"BeaconNodeValidator/SubmitPayloadAttestation",
	"BeaconNodeValidator/SubmitSignedAggregateSelectionProof",
	"BeaconNodeValidator/SubmitSignedAggregateSelectionProofElectra",
	"BeaconNodeValidator/SubmitSignedContributionAndProof",
	"BeaconNodeValidator/SubmitSyncMessage",
	"BeaconNodeValidator/SubmitValidatorRegistrations", // guarded
	"BeaconNodeValidator/SubscribeCommitteeSubnets",
	"BeaconNodeValidator/ValidatorIndex",
	"BeaconNodeValidator/ValidatorStatus",
	"BeaconNodeValidator/WaitForActivation",
	"BeaconNodeValidator/WaitForChainStart",

	"Node/GetGenesis",
	"Node/GetHealth",
	"Node/GetSyncStatus",
	"Node/GetVersion",
)

// methods is a set of full gRPC method names
type methods map[string]struct{}

func newMethods(names ...string) methods {
	out := make(methods, len(names))
	for _, name := range names {
		out["/ethereum.eth.v1alpha1."+name] = struct{}{}
	}
	return out
}

func (m methods) contains(method string) bool {
	_, ok := m[method]
	return ok
}

// endpoints maps HTTP methods to patterns that match entire paths
type endpoints map[string][]*regexp.Regexp

var pathParameter = regexp.MustCompile(`\{\w+\}`)

func newEndpoints(specs ...string) endpoints {
	out := make(endpoints)
	for _, spec := range specs {
		method, path, _ := strings.Cut(spec, " ")
		// Parameters are only ever numbers, hex strings, or names such as "head"
		pattern := "^" + pathParameter.ReplaceAllString(path, "[0-9A-Za-z]+") + "$"
		out[method] = append(out[method], regexp.MustCompile(pattern))
	}
	return out
}

func (e endpoints) contains(r *http.Request) bool {
	return slices.ContainsFunc(e[r.Method], func(pattern *regexp.Regexp) bool {
		return pattern.MatchString(r.URL.Path)
	})
}

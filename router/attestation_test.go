package router

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/OffchainLabs/prysm/v7/consensus-types/primitives"
	prysmpb "github.com/OffchainLabs/prysm/v7/proto/prysm/v1alpha1"
	gbp "github.com/Rocket-Rescue-Node/guarded-beacon-proxy"
	"github.com/Rocket-Rescue-Node/rescue-proxy/test"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/ethereum/go-ethereum/common/hexutil"
	rptypes "github.com/rocket-pool/smartnode/bindings/types"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

func TestRouterGRPCAttestation(t *testing.T) {
	rt := setup(t, make(chan error))
	username, pw := rt.validAuth(t, false)
	_, ctx, err := rt.pr.grpcAuthenticate(rt.ctx, attestationMethod, metadata.Pairs("rprnauth", username+":"+pw))
	if err != nil {
		t.Fatal(err)
	}

	// Epoch 31 is from slot 992 to 1023
	cl := rt.pr.CL.(*test.MockConsensusLayer)
	const committee = 3
	validators := make([]rptypes.ValidatorPubkey, 0, len(cl.Indices))
	for pubkey := range cl.Indices {
		validators = append(validators, pubkey)
	}
	index := func(validator int) phase0.ValidatorIndex {
		index, err := strconv.ParseUint(cl.Indices[validators[validator]], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return phase0.ValidatorIndex(index)
	}
	cl.Committees = make(map[phase0.Slot]map[phase0.CommitteeIndex][]phase0.ValidatorIndex)
	for _, slot := range []phase0.Slot{959, 960, 992, 1000, 1001, 1002, 1024} {
		cl.Committees[slot] = map[phase0.CommitteeIndex][]phase0.ValidatorIndex{
			committee:     {index(0), index(1)},
			committee + 1: {index(2)},
		}
	}

	marshal := func(message proto.Message) []byte {
		encoded, err := proto.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	// attest returns an attestation of the committee's second member
	attest := func(slot phase0.Slot, changes ...func(*prysmpb.AttestationData)) *prysmpb.SingleAttestation {
		attestation := &prysmpb.SingleAttestation{
			CommitteeId:   committee,
			AttesterIndex: primitives.ValidatorIndex(index(1)),
			Data: &prysmpb.AttestationData{
				Slot:            primitives.Slot(slot),
				BeaconBlockRoot: make([]byte, phase0.RootLength),
				Source:          &prysmpb.Checkpoint{Epoch: 1, Root: make([]byte, phase0.RootLength)},
				Target:          &prysmpb.Checkpoint{Epoch: primitives.Epoch(cl.EpochOf(slot)), Root: make([]byte, phase0.RootLength)},
			},
		}
		for _, change := range changes {
			change(attestation.Data)
		}

		data, err := attestationData(attestation.Data)
		if err != nil {
			t.Fatal(err)
		}
		objectRoot, err := data.HashTreeRoot()
		if err != nil {
			t.Fatal(err)
		}
		signingRoot, err := (&phase0.SigningData{ObjectRoot: objectRoot, Domain: cl.GetCommittee(slot, committee).Domain}).HashTreeRoot()
		if err != nil {
			t.Fatal(err)
		}
		attestation.Signature = cl.Keys[validators[1]].Sign(signingRoot)
		return attestation
	}
	// with returns an attestation for slot 1000 which is changed after it was signed
	with := func(change func(*prysmpb.SingleAttestation)) []byte {
		attestation := attest(1000)
		change(attestation)
		return marshal(attestation)
	}

	type testCase struct {
		message  []byte
		expected gbp.AuthenticationStatus
	}
	check := func(slot phase0.Slot, tests map[string]testCase) {
		t.Helper()
		cl.Slot = slot
		for name, tc := range tests {
			// Go through guarded-beacon-proxy, to check that it's set up
			if status, err := rt.pr.gbp.GRPCMessageGuard(attestationMethod, tc.message, ctx); status != tc.expected || (err == nil) != (status == gbp.Allowed) {
				t.Error("unexpected status", slot, name, status, err)
			}
		}
	}

	valid := marshal(attest(1000))
	check(1000, map[string]testCase{
		"current slot":         {valid, gbp.Allowed},
		"next slot":            {marshal(attest(1001)), gbp.Allowed},
		"too early":            {marshal(attest(1002)), gbp.BadRequest},
		"earlier in the epoch": {marshal(attest(992)), gbp.Allowed},
		"previous epoch":       {marshal(attest(960)), gbp.Allowed},
		"too late":             {marshal(attest(959)), gbp.BadRequest},

		"far ahead":            {marshal(attest(1000, func(d *prysmpb.AttestationData) { d.Slot = 1 << 63 })), gbp.BadRequest},
		"no committees":        {marshal(attest(1000, func(d *prysmpb.AttestationData) { d.Slot = 999 })), gbp.BadRequest},
		"other target epoch":   {marshal(attest(1000, func(d *prysmpb.AttestationData) { d.Target.Epoch = 30 })), gbp.BadRequest},
		"wrong committee":      {with(func(a *prysmpb.SingleAttestation) { a.CommitteeId = committee + 1 }), gbp.BadRequest},
		"unknown committee":    {with(func(a *prysmpb.SingleAttestation) { a.CommitteeId = 1 << 63 }), gbp.BadRequest},
		"other member":         {with(func(a *prysmpb.SingleAttestation) { a.AttesterIndex = primitives.ValidatorIndex(index(0)) }), gbp.BadRequest},
		"not a member":         {with(func(a *prysmpb.SingleAttestation) { a.AttesterIndex = primitives.ValidatorIndex(index(2)) }), gbp.BadRequest},
		"unknown validator":    {with(func(a *prysmpb.SingleAttestation) { a.AttesterIndex = 1 << 63 }), gbp.BadRequest},
		"changed slot":         {with(func(a *prysmpb.SingleAttestation) { a.Data.Slot = 1001 }), gbp.BadRequest},
		"changed index":        {with(func(a *prysmpb.SingleAttestation) { a.Data.CommitteeIndex = 1 }), gbp.BadRequest},
		"changed block root":   {with(func(a *prysmpb.SingleAttestation) { a.Data.BeaconBlockRoot[0]++ }), gbp.BadRequest},
		"changed source epoch": {with(func(a *prysmpb.SingleAttestation) { a.Data.Source.Epoch++ }), gbp.BadRequest},
		"changed source root":  {with(func(a *prysmpb.SingleAttestation) { a.Data.Source.Root[0]++ }), gbp.BadRequest},
		"changed target root":  {with(func(a *prysmpb.SingleAttestation) { a.Data.Target.Root[0]++ }), gbp.BadRequest},

		"no signature":       {with(func(a *prysmpb.SingleAttestation) { a.Signature = nil }), gbp.BadRequest},
		"infinity signature": {with(func(a *prysmpb.SingleAttestation) { a.Signature = hexutil.MustDecode(infinity) }), gbp.BadRequest},
		"short signature":    {with(func(a *prysmpb.SingleAttestation) { a.Signature = a.Signature[:95] }), gbp.BadRequest},
		"long signature":     {with(func(a *prysmpb.SingleAttestation) { a.Signature = append(a.Signature, 0) }), gbp.BadRequest},
		"no data":            {with(func(a *prysmpb.SingleAttestation) { a.Data = nil }), gbp.BadRequest},
		"no source":          {with(func(a *prysmpb.SingleAttestation) { a.Data.Source = nil }), gbp.BadRequest},
		"no target":          {with(func(a *prysmpb.SingleAttestation) { a.Data.Target = nil }), gbp.BadRequest},
		"short block root":   {with(func(a *prysmpb.SingleAttestation) { a.Data.BeaconBlockRoot = make([]byte, 31) }), gbp.BadRequest},
		"long source root":   {with(func(a *prysmpb.SingleAttestation) { a.Data.Source.Root = make([]byte, 33) }), gbp.BadRequest},
		"empty":              {nil, gbp.BadRequest},
		"malformed":          {[]byte{0xff}, gbp.BadRequest},

		// The last value of a field counts, but messages get merged
		"wrong committee last":  {slices.Concat(valid, marshal(&prysmpb.SingleAttestation{CommitteeId: committee + 1})), gbp.BadRequest},
		"wrong committee first": {slices.Concat(marshal(&prysmpb.SingleAttestation{CommitteeId: committee + 1}), valid), gbp.Allowed},
		"more data":             {slices.Concat(valid, marshal(&prysmpb.SingleAttestation{Data: &prysmpb.AttestationData{CommitteeIndex: 1}})), gbp.BadRequest},
		"empty data":            {slices.Concat(valid, marshal(&prysmpb.SingleAttestation{Data: &prysmpb.AttestationData{}})), gbp.Allowed},
	})

	// Around the start of epoch 32
	check(1022, map[string]testCase{"two slots early": {marshal(attest(1024)), gbp.BadRequest}})
	check(1023, map[string]testCase{"a slot early": {marshal(attest(1024)), gbp.Allowed}, "previous epoch": {marshal(attest(960)), gbp.Allowed}})
	check(1024, map[string]testCase{"current slot": {marshal(attest(1024)), gbp.Allowed}, "two epochs ago": {marshal(attest(960)), gbp.BadRequest}})

	// If the beacon node couldn't tell us who attests, validators should still be able to
	tooEarly, unsigned := marshal(attest(1002)), with(func(a *prysmpb.SingleAttestation) { a.Signature = nil })
	committees := cl.Committees
	cl.Committees = nil
	check(1000, map[string]testCase{
		"unknown committees":           {valid, gbp.Allowed},
		"unknown committees, unsigned": {unsigned, gbp.Allowed},
		"unknown committees, early":    {tooEarly, gbp.BadRequest},
	})
	cl.Committees = committees

	// The validator has to be known, though
	cl.Committees[1000][committee+2] = []phase0.ValidatorIndex{1 << 40}
	check(1000, map[string]testCase{"unknown member": {with(func(a *prysmpb.SingleAttestation) {
		a.CommitteeId = committee + 2
		a.AttesterIndex = 1 << 40
	}), gbp.InternalError}})
	cl.LookupErr = errors.New("test error")
	check(1000, map[string]testCase{"failed lookup": {valid, gbp.InternalError}})
}

// Checks a real attestation, from slot 15979800 on mainnet
func TestMainnetAttestation(t *testing.T) {
	// The consensus layer's tests have the same validator and domain
	pubkey := phase0.BLSPubKey(hexutil.MustDecode("0xa6049cd4483f0c1d2b8f7878ebd9d4ad209e8bdcb907b2814fe0dbfc1eed35ccaaf0a1a6e2c779b523f5a456849fc015"))
	domain := phase0.Domain(hexutil.MustDecode("0x0100000082fae541f8a3db43adb5e7997ac5f562cf682ce6bc41b8ec28ba1a07"))
	signature := hexutil.MustDecode("0x8d4e6b1a546e31c0e8b3984107ee1c00237f1a1c01693b2317c42ddce9d1a69c1892972f36c7bc51794d73de9ec898ac05b1e03b1f2d725463894fc61b95aa3aab8b7689d455fec12831675de51731c21392eeb76d713d982a4fb690482a8d92")
	attestation := &prysmpb.AttestationData{
		Slot:            15979800,
		BeaconBlockRoot: hexutil.MustDecode("0x10f7c1b44172bb21d30b8be6bb01eec050228fb628d68da30ea6a0cc0f7641ff"),
		Source:          &prysmpb.Checkpoint{Epoch: 499367, Root: hexutil.MustDecode("0x90dd759639e31487342285b6448e5ed4ef630cc29f39c039757b68137da7868b")},
		Target:          &prysmpb.Checkpoint{Epoch: 499368, Root: hexutil.MustDecode("0xc1d8cadc1833a6981b45273f32bd08945b63bfaa531717841146ec23e5b88d28")},
	}

	data, err := attestationData(attestation)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifySignedObject(data, domain, pubkey, signature); err != nil {
		t.Fatal("expected the signature to be valid", err)
	}
	data.Slot++
	if err := verifySignedObject(data, domain, pubkey, signature); err == nil {
		t.Fatal("expected the signature to be invalid for another slot")
	}
}

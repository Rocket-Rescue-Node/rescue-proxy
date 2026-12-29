package router

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	gbp "github.com/Rocket-Rescue-Node/guarded-beacon-proxy"
	"github.com/Rocket-Rescue-Node/rescue-proxy/consensuslayer"
	"github.com/Rocket-Rescue-Node/rescue-proxy/test"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/prysmaticlabs/prysm/v4/consensus-types/primitives"
	prysmpb "github.com/prysmaticlabs/prysm/v4/proto/prysm/v1alpha1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

// blockProposers sets the current slot to 1000, and picks a proposer for the ones around it. It returns the RANDAO
// reveals of the current slot's proposer and the next one's.
func (rt routerTest) blockProposers() (string, string) {
	cl := rt.pr.CL.(*test.MockConsensusLayer)
	keys := make([]*test.Key, 0, len(cl.Keys))
	for _, key := range cl.Keys {
		keys = append(keys, key)
	}

	cl.Slot = 1000
	cl.Proposers = make(map[phase0.Slot]*consensuslayer.Proposer)
	reveals := make(map[phase0.Slot]string)
	for i, slot := range []phase0.Slot{998, 999, 1000, 1001, 1002} {
		proposer := &consensuslayer.Proposer{Pubkey: phase0.BLSPubKey(keys[i].Pubkey), RandaoRoot: phase0.Root{1}}
		cl.Proposers[slot] = proposer
		reveals[slot] = fmt.Sprintf("0x%x", keys[i].Sign(proposer.RandaoRoot))
	}
	return reveals[1000], reveals[1001]
}

// infinity is the point at infinity, which is never a valid RANDAO reveal
var infinity = "0xc0" + strings.Repeat("00", phase0.SignatureLength-1)

// checkBlockRequests sends block requests, and checks the query that each of them gets proxied with. If that's empty, the
// request has to be refused.
func (rt routerTest) checkBlockRequests(t *testing.T, requests map[string]string) {
	t.Helper()
	username, pw := rt.validAuth(t, false)
	for request, expected := range requests {
		rt.beacon.last = nil
		code, body := rt.request(t, username, pw, http.MethodGet, "/eth/v3/validator/blocks/"+request, "")
		if expected == "" {
			if code != http.StatusBadRequest || rt.beacon.last != nil {
				t.Error("expected the request to be refused", request, code, body)
			}
			continue
		}
		if code != http.StatusOK || rt.beacon.last == nil || rt.beacon.last.URL.RawQuery != expected {
			t.Error("unexpected response or query", request, code, body, rt.beacon.last)
		}
	}
}

func TestRouterBlockRequest(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)
	go rt.start()

	current, next := rt.blockProposers()
	rt.checkBlockRequests(t, map[string]string{
		// These get proxied with the query on the right
		"1000?randao_reveal=" + current:                                 "randao_reveal=" + current,
		"1000?randao_reveal=" + current + "&graffiti=0x12%2C":           "graffiti=0x12%2C&randao_reveal=" + current,
		"1001?randao_reveal=" + next + "&skip_randao_verification":      "randao_reveal=" + next,
		"1000?randao_reveal=" + current + "&randao_reveal=" + infinity:  "randao_reveal=" + current,
		"1000?[randao_reveal]=0x12&randao_reveal=" + current:            "randao_reveal=" + current,
		"1000?randao%5Freveal=" + current + "&Randao_Reveal[]=0x12&a=b": "a=b&randao_reveal=" + current,

		// These don't
		"999?randao_reveal=" + current:                                 "",
		"1002?randao_reveal=" + current:                                "",
		"1099511627776?randao_reveal=" + current:                       "",
		"18446744073709551616?randao_reveal=" + current:                "",
		"head?randao_reveal=" + current:                                "",
		"1000?randao_reveal=" + next:                                   "",
		"1001?randao_reveal=" + current:                                "",
		"1000?randao_reveal=" + infinity + "&skip_randao_verification": "",
		"1000?randao_reveal=" + infinity + "&randao_reveal=" + current: "",
		"1000?randao_reveal=" + current + "00":                         "",
		"1000?randao_reveal=" + current[:len(current)-2]:               "",
		"1000?randao_reveal=" + current + "," + current:                "",
		"1000?randao_reveal=0x":                                        "",
		"1000?randao_reveal=":                                          "",
		"1000?randao_reveal":                                           "",
		"1000":                                                         "",
	})
}

func TestRouterGRPCBlockRequest(t *testing.T) {
	rt := setup(t, make(chan error))
	username, pw := rt.validAuth(t, false)
	_, ctx, err := rt.pr.grpcAuthenticate(rt.ctx, blockRequestMethod, metadata.Pairs("rprnauth", username+":"+pw))
	if err != nil {
		t.Fatal(err)
	}

	current, next := rt.blockProposers()
	encode := func(slot primitives.Slot, randaoReveal string) []byte {
		message, err := proto.Marshal(&prysmpb.BlockRequest{Slot: slot, RandaoReveal: hexutil.MustDecode(randaoReveal), Graffiti: make([]byte, 32)})
		if err != nil {
			t.Fatal(err)
		}
		return message
	}
	for name, tc := range map[string]struct {
		message  []byte
		expected gbp.AuthenticationStatus
	}{
		"current slot":     {encode(1000, current), gbp.Allowed},
		"next slot":        {encode(1001, next), gbp.Allowed},
		"previous slot":    {encode(999, current), gbp.BadRequest},
		"far ahead":        {encode(1<<50, current), gbp.BadRequest},
		"other proposer's": {encode(1000, next), gbp.BadRequest},
		"no reveal":        {encode(1000, "0x"), gbp.BadRequest},
		"empty":            {nil, gbp.BadRequest},
		"malformed":        {[]byte{0xff}, gbp.BadRequest},
		// The last value of a field counts
		"valid, then far ahead": {append(encode(1000, current), encode(1<<50, current)...), gbp.BadRequest},
		"far ahead, then valid": {append(encode(1<<50, next), encode(1000, current)...), gbp.Allowed},
	} {
		// Go through guarded-beacon-proxy, to check that it's set up
		if status, err := rt.pr.gbp.GRPCMessageGuard(blockRequestMethod, tc.message, ctx); status != tc.expected || (err == nil) != (status == gbp.Allowed) {
			t.Error("unexpected status", name, status, err)
		}
	}

	// Other methods aren't affected
	if status, err := rt.pr.gbp.GRPCMessageGuard(grpcMethod, []byte{0xff}, ctx); status != gbp.Allowed || err != nil {
		t.Error("unexpected status", status, err)
	}
}

// If the beacon node doesn't tell us who the proposer is, they should still be able to propose
func TestRouterBlockRequestUnknownProposer(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)
	go rt.start()

	current, _ := rt.blockProposers()
	rt.pr.CL.(*test.MockConsensusLayer).Proposers = nil
	rt.checkBlockRequests(t, map[string]string{
		"1000?randao_reveal=" + current: "randao_reveal=" + current,
		// The beacon node has to check the reveal, as we can't
		"1000?randao_reveal=" + infinity + "&skip_randao_verification":         "randao_reveal=" + infinity,
		"1000?Skip%5FRandao_Verification[]=true&a=b&randao_reveal=" + infinity: "a=b&randao_reveal=" + infinity,

		"1002?randao_reveal=" + current: "",
		"1000":                          "",
	})
}

// Checks the RANDAO reveal of a real block, from slot 15965409 on mainnet
func TestMainnetRandaoReveal(t *testing.T) {
	pubkey := phase0.BLSPubKey(hexutil.MustDecode("0x83fcb46146c8380ec8b0228b4e930dbaf3bd026659611a8ca890e9d8f21bfa54b523951d2bf19d72462df9c88c1061ca"))
	// The consensus layer's tests have the same root
	randaoRoot := [32]byte(hexutil.MustDecode("0x321b1fd16ffd6a0e08be1ea3cfcda97d6792c7f05a481c78c41636805929589e"))
	randaoReveal := phase0.BLSSignature(hexutil.MustDecode("0x978b0de974f9b7e9d2874ab3ca8bc14c13343d7c6c92fad1c31f6fa87452876b817d2f35fba89b75125ad177187d5fd41295131b50c9e2a0409bbcb84074e9cc0ca0e3cf17e2526b86c8b08b8ca48e325a05e7147282c834288a64024c59af6e"))

	if !verifySignature(pubkey, randaoRoot, randaoReveal) {
		t.Fatal("expected the signature to be valid")
	}
	randaoRoot[0]++
	if verifySignature(pubkey, randaoRoot, randaoReveal) {
		t.Fatal("expected the signature to be invalid for another epoch")
	}
}

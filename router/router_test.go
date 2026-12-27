package router

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Rocket-Rescue-Node/credentials"
	"github.com/Rocket-Rescue-Node/credentials/pb"
	gbp "github.com/Rocket-Rescue-Node/guarded-beacon-proxy"
	"github.com/Rocket-Rescue-Node/rescue-proxy/config"
	"github.com/Rocket-Rescue-Node/rescue-proxy/executionlayer"
	"github.com/Rocket-Rescue-Node/rescue-proxy/metrics"
	"github.com/Rocket-Rescue-Node/rescue-proxy/test"
	apiv1 "github.com/attestantio/go-eth2-client/api/v1"
	"github.com/attestantio/go-eth2-client/spec/bellatrix"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/ethereum/go-ethereum/common"
	rptypes "github.com/rocket-pool/smartnode/bindings/types"
	"go.uber.org/zap/zaptest"
	"google.golang.org/grpc/metadata"
)

type routerTest struct {
	ctx    context.Context
	pr     *ProxyRouter
	beacon *mockBeaconHandler
	start  func()
}

type mockBeaconHandler struct {
	t *testing.T
	// The last request that was proxied
	last *http.Request
}

const responseString = "curiouser and curiouser"

// grpcMethod is a gRPC method that users may call
const grpcMethod = "/ethereum.eth.v1alpha1.Node/GetHealth"

func (m *mockBeaconHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.t.Log("handling ", r.URL)
	m.last = r
	w.WriteHeader(200)
	_, _ = fmt.Fprintln(w, responseString)
}

func setup(t *testing.T, errs chan error) routerTest {
	_, err := metrics.Init("router_test_" + t.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(metrics.Deinit)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)

	beacon := &mockBeaconHandler{
		t: t,
	}
	beaconServer := httptest.NewServer(beacon)
	t.Cleanup(beaconServer.Close)

	beaconURL, err := url.Parse(beaconServer.URL)
	if err != nil {
		t.Fatal(err)
	}

	httpListener, err := net.Listen("tcp", "127.0.0.1:")
	if err != nil {
		t.Fatal(err)
	}

	cl := test.NewMockConsensusLayer(100, t.Name())
	el := test.NewMockExecutionLayer(50, 5, 100, 2, t.Name())

	cl.AddExecutionValidators(el, t.Name())

	pr := &ProxyRouter{
		Addr:                 httpListener.Addr().String(),
		BeaconURL:            beaconURL,
		CL:                   cl,
		EL:                   el,
		Logger:               zaptest.NewLogger(t),
		CredentialSecrets:    config.CredentialSecrets{[]byte("test"), []byte("test2")},
		EnableSoloValidators: true,
	}
	pr.Init()
	return routerTest{
		ctx:    ctx,
		pr:     pr,
		beacon: beacon,
		start: func() {
			errs <- pr.Serve(httpListener, nil)
		},
	}
}

func (rt routerTest) validAuth(t *testing.T, solo bool) (string, string) {
	// Grab a node id
	var addr []byte
	err := rt.pr.EL.(*test.MockExecutionLayer).ForEachNode(func(a common.Address) bool {
		addr = a.Bytes()
		return false
	})
	if err != nil {
		t.Fatal(err)
	}

	return rt.authFor(t, common.BytesToAddress(addr), solo)
}

// authFor returns a username and password for a specific node
func (rt routerTest) authFor(t *testing.T, addr common.Address, solo bool) (string, string) {
	ot := pb.OperatorType_OT_ROCKETPOOL
	if solo {
		ot = pb.OperatorType_OT_SOLO
	}

	cred, err := rt.pr.auth.credentialManager.Create(time.Now(), addr.Bytes(), ot)
	if err != nil {
		t.Fatal(err)
	}

	pw, err := cred.Base64URLEncodePassword()
	if err != nil {
		t.Fatal(err)
	}

	return cred.Base64URLEncodeUsername(), pw
}

// request sends a request with a login, and returns the status code and body
func (rt routerTest) request(t *testing.T, username, pw, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+rt.pr.Addr+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(username, pw)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(respBody)
}

// registration returns a register_validator entry for a validator, which is signed by signer's key
func (rt routerTest) registration(t *testing.T, pubkey, signer rptypes.ValidatorPubkey, feeRecipient string) string {
	t.Helper()
	message := &apiv1.ValidatorRegistration{
		FeeRecipient: bellatrix.ExecutionAddress(common.HexToAddress(feeRecipient)),
		GasLimit:     1,
		Timestamp:    time.Unix(1, 0),
		Pubkey:       phase0.BLSPubKey(pubkey),
	}
	objectRoot, err := message.HashTreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	signingData := &phase0.SigningData{ObjectRoot: objectRoot, Domain: rt.pr.CL.BuilderDomain()}
	signingRoot, err := signingData.HashTreeRoot()
	if err != nil {
		t.Fatal(err)
	}

	signature := rt.pr.CL.(*test.MockConsensusLayer).Keys[signer].Sign(signingRoot)
	return registrationJSON(pubkey, feeRecipient, fmt.Sprintf("0x%x", signature))
}

func registrationJSON(pubkey rptypes.ValidatorPubkey, feeRecipient string, signature string) string {
	return fmt.Sprintf(`
			{
				"message": {
					"gas_limit": "1",
					"timestamp": "1",
					"pubkey": "%s",
					"fee_recipient": "%s"
				},
				"signature": "%s"
			}`, pubkey.String(), feeRecipient, signature)
}

// soloValidator returns the pubkey and withdrawal address of a validator which isn't a RP or stakewise validator
func (rt routerTest) soloValidator(t *testing.T) (rptypes.ValidatorPubkey, common.Address) {
	t.Helper()
	el := rt.pr.EL.(*test.MockExecutionLayer)
	validators, err := rt.pr.CL.GetValidators()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range validators {
		pubkey := rptypes.ValidatorPubkey(v.Validator.PublicKey)
		withdrawalAddress := common.BytesToAddress(v.Validator.WithdrawalCredentials)
		_, isRP := el.VMap[pubkey]
		_, isSW := el.SWVaults[withdrawalAddress]
		if !isRP && !isSW && v.Validator.WithdrawalCredentials[0] != 0x00 {
			return pubkey, withdrawalAddress
		}
	}
	t.Fatal("no solo validators")
	return rptypes.ValidatorPubkey{}, common.Address{}
}

func TestRouterStartStop(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	rt.pr.Stop(rt.ctx)

	err := <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterMissingAuth(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	resp, err := http.Get("http://" + rt.pr.Addr)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 401 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterBadAuth(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	username, pw := rt.validAuth(t, false)
	resp, err := http.Get("http://" + username + ":" + strings.ToLower(pw) + "@" + rt.pr.Addr)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 401 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterGoodAuth(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	username, pw := rt.validAuth(t, false)
	resp, err := http.Get("http://" + username + ":" + pw + "@" + rt.pr.Addr + "/eth/v1/node/version")
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 200 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(body)) != responseString {
		t.Fatal("unexpected response", string(body))
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterGoodAuthPartner(t *testing.T) {
	var addr []byte
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()
	err := rt.pr.EL.(*test.MockExecutionLayer).ForEachNode(func(a common.Address) bool {
		addr = a.Bytes()
		return false
	})
	if err != nil {
		t.Fatal(err)
	}

	ot := pb.OperatorType_OT_ROCKETPOOL

	cm := credentials.NewCredentialManager([]byte("test2"))
	cred, err := cm.Create(time.Now(), addr, ot)
	if err != nil {
		t.Fatal(err)
	}

	username := cred.Base64URLEncodeUsername()
	pw, err := cred.Base64URLEncodePassword()
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get("http://" + username + ":" + pw + "@" + rt.pr.Addr + "/eth/v1/node/version")
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 200 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(body)) != responseString {
		t.Fatal("unexpected response", string(body))
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterGoodAuthSolo(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	username, pw := rt.validAuth(t, true)
	resp, err := http.Get("http://" + username + ":" + pw + "@" + rt.pr.Addr + "/eth/v1/node/version")
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 200 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(body)) != responseString {
		t.Fatal("unexpected response", string(body))
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterGoodAuthSoloBackoff(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)
	rt.pr.EnableSoloValidators = false

	go rt.start()

	username, pw := rt.validAuth(t, true)
	resp, err := http.Get("http://" + username + ":" + pw + "@" + rt.pr.Addr)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 429 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterPBPSolo(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	// Grab the list of validators from the mock client
	valis, err := rt.pr.CL.GetValidators()
	if err != nil {
		t.Fatal(err)
	}

	// Find a validator that is 0x01 or 0x02
	var fr common.Address
	var index phase0.ValidatorIndex
	for _, v := range valis {

		// Make sure it's not a RP validator
		info, err := rt.pr.EL.GetRPInfo(rptypes.BytesToValidatorPubkey(v.Validator.PublicKey[:]), common.BytesToAddress(v.Validator.WithdrawalCredentials))
		if err != nil {
			t.Fatal(err)
		}
		if info != nil {
			continue
		}

		withdrawalCreds := v.Validator.WithdrawalCredentials

		// Make sure it's not a sw validator
		swVaults := rt.pr.EL.(*test.MockExecutionLayer).SWVaults
		isSW := false
		for vault := range swVaults {
			if bytes.Equal(withdrawalCreds[12:], vault[:]) {
				isSW = true

				break
			}
		}
		if isSW {
			continue
		}

		if bytes.HasPrefix(withdrawalCreds, []byte{0x01}) ||
			bytes.HasPrefix(withdrawalCreds, []byte{0x02}) {

			fr = common.BytesToAddress(withdrawalCreds)
			index = v.Index
			break
		}
	}

	username, pw := rt.validAuth(t, true)
	resp, err := http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/prepare_beacon_proposer",
		"application/json",
		strings.NewReader(fmt.Sprintf(`
			[{
				"validator_index": "%s",
				"fee_recipient": "%s"
			}]`, fmt.Sprint(index), fr.String()),
		),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 200 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(body)) != responseString {
		t.Fatal("unexpected response", string(body))
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterPBPSoloUnseen(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	username, pw := rt.validAuth(t, true)
	resp, err := http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/prepare_beacon_proposer",
		"application/json",
		strings.NewReader(fmt.Sprintf(`
			[{
				"validator_index": "%s",
				"fee_recipient": "%s"
			}]`, "1010101", "0xabcf8e0d4e9587369b2301d0790347320302cc09"),
		),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 400 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	var eMap map[string]string
	err = json.Unmarshal(body, &eMap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(eMap["error"], "unknown validator index") {
		t.Fatal("unexpected response", string(body))
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterPBPSoloBadFeeRecipient(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	// Grab the list of validators from the mock client
	valis, err := rt.pr.CL.GetValidators()
	if err != nil {
		t.Fatal(err)
	}

	// Find a validator that is 0x01 or 0x02
	var index phase0.ValidatorIndex
	for _, v := range valis {

		// Make sure it's not a RP validator
		info, err := rt.pr.EL.GetRPInfo(rptypes.BytesToValidatorPubkey(v.Validator.PublicKey[:]), common.BytesToAddress(v.Validator.WithdrawalCredentials))
		if err != nil {
			t.Fatal(err)
		}
		if info != nil {
			continue
		}

		withdrawalCreds := v.Validator.WithdrawalCredentials

		// Make sure it's not a sw validator
		swVaults := rt.pr.EL.(*test.MockExecutionLayer).SWVaults
		isSW := false
		for vault := range swVaults {
			if bytes.Equal(withdrawalCreds[12:], vault[:]) {
				isSW = true

				break
			}
		}
		if isSW {
			continue
		}

		if bytes.HasPrefix(withdrawalCreds, []byte{0x01}) ||
			bytes.HasPrefix(withdrawalCreds, []byte{0x02}) {

			index = v.Index
			break
		}
	}

	// Sneaky check for rp->solo sharing
	username, pw := rt.validAuth(t, false)
	resp, err := http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/prepare_beacon_proposer",
		"application/json",
		strings.NewReader(fmt.Sprintf(`
			[{
				"validator_index": "%s",
				"fee_recipient": "%s"
			}]`, fmt.Sprint(index), "0xabcf8e0d4e9587369b2301d0790347320302cc09"),
		),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 403 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	var eMap map[string]string
	err = json.Unmarshal(body, &eMap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(eMap["error"], "attempting to set fee recipient") {
		t.Fatal("unexpected response", string(body))
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterPBPRP(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	// Grab a couple validators
	vMap := rt.pr.EL.(*test.MockExecutionLayer).VMap
	rEth := rt.pr.EL.(*test.MockExecutionLayer).REth
	mockIndices := rt.pr.CL.(*test.MockConsensusLayer).Indices

	pubkeys := make([]rptypes.ValidatorPubkey, 0)
	frs := make([]*common.Address, 0)
	indices := make([]string, 0)
	for pubkey, info := range vMap {
		if len(pubkeys) == 2 {
			break
		}
		frs = append(frs, info.ExpectedFeeRecipient)
		pubkeys = append(pubkeys, pubkey)
		indices = append(indices, mockIndices[pubkey])

	}

	// rETH is only allowed for a node's own validators
	username, pw := rt.authFor(t, vMap[pubkeys[1]].NodeAddress, false)
	resp, err := http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/prepare_beacon_proposer",
		"application/json",
		strings.NewReader(fmt.Sprintf(`
			[{
				"validator_index": "%s",
				"fee_recipient": "%s"
			},{
				"validator_index": "%s",
				"fee_recipient": "%s"
			}]`,
			indices[0],
			frs[0].String(),
			indices[1],
			rEth.String()),
		),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 200 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(body)) != responseString {
		t.Fatal("unexpected response", string(body))
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterPBPSW(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	// Grab a sw validator
	swVaults := rt.pr.EL.(*test.MockExecutionLayer).SWVaults
	var vault common.Address
	var fr common.Address
	for v, f := range swVaults {
		vault = v
		fr = f
		// Just get the first one.
		break
	}

	// Find the corresponding validator in the mock consensus layer
	validators, err := rt.pr.CL.GetValidators()
	if err != nil {
		t.Fatal(err)
	}
	found := false

	var pubkey rptypes.ValidatorPubkey
	for _, v := range validators {
		if bytes.Equal(v.Validator.WithdrawalCredentials[12:], vault[:]) {
			found = true
			pubkey = rptypes.BytesToValidatorPubkey(v.Validator.PublicKey[:])
			break
		}
	}

	if !found {
		t.Fatalf("couldn't find validator in mock with 0x01 credential set to %x", vault[:])
	}

	mockIndices := rt.pr.CL.(*test.MockConsensusLayer).Indices

	username, pw := rt.validAuth(t, false)
	resp, err := http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/prepare_beacon_proposer",
		"application/json",
		strings.NewReader(fmt.Sprintf(`
			[{
				"validator_index": "%s",
				"fee_recipient": "%s"
			}]`,
			mockIndices[pubkey],
			fr.String(),
		)),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 200 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(body)) != responseString {
		t.Fatal("unexpected response", string(body))
	}

	resp, err = http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/prepare_beacon_proposer",
		"application/json",
		strings.NewReader(fmt.Sprintf(`
			[{
				"validator_index": "%s",
				"fee_recipient": "%s"
			}]`,
			mockIndices[pubkey],
			"0xabcf8e0d4e9587369b2301d0790347320302cc09",
		)),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 409 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterPBPRPCheater(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	// Grab a couple validators
	vMap := rt.pr.EL.(*test.MockExecutionLayer).VMap
	mockIndices := rt.pr.CL.(*test.MockConsensusLayer).Indices

	pubkeys := make([]rptypes.ValidatorPubkey, 0)
	frs := make([]*common.Address, 0)
	indices := make([]string, 0)
	for pubkey, info := range vMap {
		if len(pubkeys) == 2 {
			break
		}
		frs = append(frs, info.ExpectedFeeRecipient)
		pubkeys = append(pubkeys, pubkey)
		indices = append(indices, mockIndices[pubkey])

	}

	// Sneaky check for solo->rp sharing
	username, pw := rt.validAuth(t, true)
	resp, err := http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/prepare_beacon_proposer",
		"application/json",
		strings.NewReader(fmt.Sprintf(`
			[{
				"validator_index": "%s",
				"fee_recipient": "%s"
			},{
				"validator_index": "%s",
				"fee_recipient": "%s"
			}]`,
			indices[0],
			frs[0].String(),
			indices[1],
			"0xabcf8e0d4e9587369b2301d0790347320302cc09"),
		),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 409 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var eMap map[string]string
	err = json.Unmarshal(body, &eMap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(eMap["error"], "actual fee recipient 0xabcf8e0d4e9587369b2301d0790347320302cc09 didn't match expected fee recipient") {
		t.Fatal("unexpected response", string(body))
	}

	rt.pr.Stop(rt.ctx)

	err = <-errs
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouterRVSolo(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	// Grab RP validators to exclude
	vMap := rt.pr.EL.(*test.MockExecutionLayer).VMap

	// Grab all validators to pick from
	validators, err := rt.pr.CL.GetValidators()
	if err != nil {
		t.Fatal(err)
	}

	var pubkey rptypes.ValidatorPubkey
	for _, v := range validators {
		key := v.Validator.PublicKey
		// Convert to rptypes
		pubkey = rptypes.BytesToValidatorPubkey(key[:])

		_, ok := vMap[pubkey]
		if !ok {
			// This isn't a rp validator, keep it
			break
		}
	}

	body := fmt.Sprintf(`
			[%s]`,
		rt.registration(t, pubkey, pubkey, "0xabcf8e0d4e9587369b2301d0790347320302cc09"))
	t.Log("body", body)
	username, pw := rt.validAuth(t, true)
	resp, err := http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/register_validator",
		"application/json",
		strings.NewReader(body),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 200 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}
}

func TestRouterRVSoloMalformed(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	body := fmt.Sprintf(`
			[{
				"message": {
					"gas_limit": "1",
					"timestamp": "1",
					"pubkey": "%s",
					"fee_recipient": "%s"
				},
				"signature": "0x1b66ac1fb663c9bc59509846d6ec05345bd908eda73e670af888da41af171505cc411d61252fb6cb3fa0017b679f8bb2305b26a285fa2737f175668d0dff91cc1b66ac1fb663c9bc59509846d6ec05345bd908eda73e670af888da41af171505"
			}]`,
		"bob",
		"0xabcf8e0d4e9587369b2301d0790347320302cc09")
	t.Log("body", body)

	username, pw := rt.validAuth(t, true)
	resp, err := http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/register_validator",
		"application/json",
		strings.NewReader(body),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 400 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	var eMap map[string]string
	err = json.Unmarshal(respBody, &eMap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(eMap["error"], "error parsing pubkey from request body: Invalid validator public key hex string bob: invalid length 3") {
		t.Fatal("unexpected status", eMap["error"])
	}
}

func TestRouterRVRP(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	// Grab a couple validators
	vMap := rt.pr.EL.(*test.MockExecutionLayer).VMap

	pubkeys := make([]rptypes.ValidatorPubkey, 0)
	frs := make([]*common.Address, 0)
	for pubkey, info := range vMap {
		if len(pubkeys) == 2 {
			break
		}
		frs = append(frs, info.ExpectedFeeRecipient)
		pubkeys = append(pubkeys, pubkey)

	}

	// rETH is only allowed for a node's own validators
	username, pw := rt.authFor(t, vMap[pubkeys[1]].NodeAddress, false)

	rEth := rt.pr.EL.(*test.MockExecutionLayer).REth

	body := fmt.Sprintf(`
			[%s,
			%s
			]`,
		rt.registration(t, pubkeys[0], pubkeys[0], frs[0].String()),
		rt.registration(t, pubkeys[1], pubkeys[1], rEth.String()),
	)
	t.Log("body", body)

	resp, err := http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/register_validator",
		"application/json",
		strings.NewReader(body),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 200 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}
}

func TestRouterRVCheater(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	// Grab a couple validators
	vMap := rt.pr.EL.(*test.MockExecutionLayer).VMap

	pubkeys := make([]rptypes.ValidatorPubkey, 0)
	frs := make([]*common.Address, 0)
	for pubkey, info := range vMap {
		if len(pubkeys) == 2 {
			break
		}
		frs = append(frs, info.ExpectedFeeRecipient)
		pubkeys = append(pubkeys, pubkey)

	}

	username, pw := rt.validAuth(t, false)

	body := fmt.Sprintf(`
			[%s,
			%s
			]`,
		rt.registration(t, pubkeys[0], pubkeys[0], frs[0].String()),
		rt.registration(t, pubkeys[1], pubkeys[1], "0xabcf8e0d4e9587369b2301d0790347320302cc09"),
	)
	t.Log("body", body)

	resp, err := http.Post(
		"http://"+username+":"+pw+"@"+rt.pr.Addr+"/eth/v1/validator/register_validator",
		"application/json",
		strings.NewReader(body),
	)
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	if resp.StatusCode != 409 {
		t.Fatal("unexpected status code", resp.StatusCode)
	}

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	var eMap map[string]string
	err = json.Unmarshal(respBody, &eMap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(eMap["error"], "actual fee recipient 0xabcf8e0d4e9587369b2301d0790347320302cc09 didn't match expected fee recipient") {
		t.Fatal("unexpected status", eMap["error"])
	}
}

func TestRouterRVInvalidSignature(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)
	go rt.start()

	const path = "/eth/v1/validator/register_validator"
	const attacker = "0xabcf8e0d4e9587369b2301d0790347320302cc09"
	junk := "0x" + strings.Repeat("1b66ac1fb663c9bc59509846d6ec05345bd908eda73e670af888da41af171505", 3)

	solo, _ := rt.soloValidator(t)
	var rp rptypes.ValidatorPubkey
	var info *executionlayer.RPInfo
	for rp, info = range rt.pr.EL.(*test.MockExecutionLayer).VMap {
		break
	}
	// A validator which isn't on the beacon chain
	pending := rp
	for pending = range rt.pr.EL.(*test.MockExecutionLayer).VMap {
		if pending != rp {
			break
		}
	}
	delete(rt.pr.CL.(*test.MockConsensusLayer).Indices, pending)

	username, pw := rt.validAuth(t, false)
	for name, registration := range map[string]string{
		"SoloJunk":         registrationJSON(solo, attacker, junk),
		"SoloOtherKey":     rt.registration(t, solo, rp, attacker),
		"RPJunk":           registrationJSON(rp, info.ExpectedFeeRecipient.String(), junk),
		"RPOtherKey":       rt.registration(t, rp, solo, info.ExpectedFeeRecipient.String()),
		"PendingJunk":      registrationJSON(pending, attacker, junk),
		"PendingOtherKey":  rt.registration(t, pending, solo, attacker),
		"AfterAValidEntry": rt.registration(t, solo, solo, attacker) + "," + registrationJSON(rp, info.ExpectedFeeRecipient.String(), junk),
	} {
		code, body := rt.request(t, username, pw, http.MethodPost, path, "["+registration+"]")
		if code != http.StatusBadRequest || !strings.Contains(body, "error verifying registration for pubkey") {
			t.Fatal(name, "unexpected response", code, body)
		}
	}

	// Anyone may register a validator that they have custody of, including if it's not on the beacon chain
	for _, pubkey := range []rptypes.ValidatorPubkey{solo, pending} {
		code, body := rt.request(t, username, pw, http.MethodPost, path, "["+rt.registration(t, pubkey, pubkey, attacker)+"]")
		if code != http.StatusOK {
			t.Fatal("unexpected response", code, body)
		}
	}
}

func TestRouterRVLookupError(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	// Without the validator's info, we can't check its fee recipient, so the request mustn't be proxied
	rt.pr.CL.(*test.MockConsensusLayer).LookupErr = errors.New("beacon node unavailable")
	go rt.start()

	// This would be allowed otherwise
	const feeRecipient = "0xabcf8e0d4e9587369b2301d0790347320302cc09"
	solo, _ := rt.soloValidator(t)
	registration := rt.registration(t, solo, solo, feeRecipient)

	username, pw := rt.validAuth(t, false)
	code, body := rt.request(t, username, pw, http.MethodPost, "/eth/v1/validator/register_validator", "["+registration+"]")
	if code != http.StatusInternalServerError {
		t.Fatal("unexpected response", code, body)
	}

	// Junk should be refused before we look up any validators
	junk := registrationJSON(solo, feeRecipient, "0x"+strings.Repeat("1b", 96))
	code, body = rt.request(t, username, pw, http.MethodPost, "/eth/v1/validator/register_validator", "["+registration+","+junk+"]")
	if code != http.StatusBadRequest {
		t.Fatal("unexpected response", code, body)
	}
}

func TestRouterRVDisconnected(t *testing.T) {
	rt := setup(t, make(chan error))
	solo, withdrawalAddress := rt.soloValidator(t)

	var registrations gbp.RegisterValidatorRequest
	body := "[" + rt.registration(t, solo, solo, withdrawalAddress.String()) + "]"
	if err := json.Unmarshal([]byte(body), &registrations); err != nil {
		t.Fatal(err)
	}

	ctx := context.WithValue(rt.ctx, prContextNodeAddrKey, withdrawalAddress.Bytes())
	ctx = context.WithValue(ctx, prContextOperatorTypeKey, pb.OperatorType_OT_SOLO)
	authStatus, err := rt.pr.registerValidatorGuard(registrations, ctx)
	if err != nil || authStatus != gbp.Allowed {
		t.Fatal("unexpected status", authStatus, err)
	}

	ctx, cancel := context.WithCancel(ctx)
	cancel()
	authStatus, err = rt.pr.registerValidatorGuard(registrations, ctx)
	if !errors.Is(err, context.Canceled) || authStatus == gbp.Allowed {
		t.Fatal("unexpected status", authStatus, err)
	}
}

func TestRouterREthOtherNode(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)
	go rt.start()

	el := rt.pr.EL.(*test.MockExecutionLayer)
	var pubkey rptypes.ValidatorPubkey
	var info *executionlayer.RPInfo
	for pubkey, info = range el.VMap {
		break
	}
	owner, ownerPw := rt.authFor(t, info.NodeAddress, false)
	other, otherPw := rt.authFor(t, common.HexToAddress("0x01"), false)

	for path, body := range map[string]func(feeRecipient string) string{
		"/eth/v1/validator/prepare_beacon_proposer": func(feeRecipient string) string {
			index := rt.pr.CL.(*test.MockConsensusLayer).Indices[pubkey]
			return fmt.Sprintf(`[{"validator_index": "%s", "fee_recipient": "%s"}]`, index, feeRecipient)
		},
		// Relays publish these, so a valid signature doesn't mean that the node sent it
		"/eth/v1/validator/register_validator": func(feeRecipient string) string {
			return "[" + rt.registration(t, pubkey, pubkey, feeRecipient) + "]"
		},
	} {
		rEth, expected := body(el.REth.String()), body(info.ExpectedFeeRecipient.String())

		if code, body := rt.request(t, owner, ownerPw, http.MethodPost, path, rEth); code != http.StatusOK {
			t.Fatal(path, "a node should be able to use rETH", code, body)
		}
		if code, body := rt.request(t, other, otherPw, http.MethodPost, path, rEth); code != http.StatusConflict {
			t.Fatal(path, "a node shouldn't be able to give away another node's fees", code, body)
		}
		// The right fee recipient can't hurt anyone, so operators can share a login between their nodes
		if code, body := rt.request(t, other, otherPw, http.MethodPost, path, expected); code != http.StatusOK {
			t.Fatal(path, "the expected fee recipient should always be allowed", code, body)
		}
	}
}

// A node can add any pubkey to its megapool. That mustn't affect the validator's actual owner.
func TestRouterSquattedPubkey(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)
	go rt.start()

	pubkey, withdrawalAddress := rt.soloValidator(t)
	attacker := common.HexToAddress("0xabcf8e0d4e9587369b2301d0790347320302cc09")
	el := rt.pr.EL.(*test.MockExecutionLayer)
	el.VMap[pubkey] = &executionlayer.RPInfo{ExpectedFeeRecipient: &attacker, NodeAddress: attacker}
	el.Contracts[pubkey] = attacker

	const path = "/eth/v1/validator/prepare_beacon_proposer"
	index := rt.pr.CL.(*test.MockConsensusLayer).Indices[pubkey]
	username, pw := rt.authFor(t, attacker, false)
	for feeRecipient, expected := range map[common.Address]int{
		attacker:          http.StatusForbidden,
		el.REth:           http.StatusForbidden,
		withdrawalAddress: http.StatusOK,
	} {
		code, body := rt.request(t, username, pw, http.MethodPost, path,
			fmt.Sprintf(`[{"validator_index": "%s", "fee_recipient": "%s"}]`, index, feeRecipient.String()))
		if code != expected {
			t.Fatal("unexpected response for", feeRecipient, code, body)
		}
	}

	// The validator's owner can still register it with any fee recipient
	code, body := rt.request(t, username, pw, http.MethodPost, "/eth/v1/validator/register_validator",
		"["+rt.registration(t, pubkey, pubkey, withdrawalAddress.String())+"]")
	if code != http.StatusOK {
		t.Fatal("unexpected response", code, body)
	}
}

func TestRouterEndpoints(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)
	go rt.start()

	username, pw := rt.validAuth(t, false)
	for request, expected := range map[string]int{
		"GET /eth/v1/node/health":                             http.StatusOK,
		"GET /eth/v1/events?topics=head":                      http.StatusOK,
		"GET /eth/v3/validator/blocks/123?randao_reveal=0x00": http.StatusOK,
		"GET /eth/v1/beacon/states/head/validators/0xabcd":    http.StatusOK,
		"POST /eth/v1/validator/liveness/123":                 http.StatusOK,
		"POST /eth/v1/validator/prepare_beacon_proposer":      http.StatusOK,
		"POST /eth/v1/beacon/pool/voluntary_exits":            http.StatusOK,
		"POST /eth/v1/beacon/blinded_blocks":                  http.StatusOK,
		"POST /prysm/validators/performance":                  http.StatusOK,
		"GET /":                                               http.StatusNotFound,
		"GET /lighthouse/logs":                                http.StatusNotFound,
		"POST /lighthouse/finalize":                           http.StatusNotFound,
		"DELETE /prysm/v1/node/trusted_peers/x":               http.StatusNotFound,
		"PUT /teku/v1/admin/log_level":                        http.StatusNotFound,
		"POST /nimbus/v1/graffiti":                            http.StatusNotFound,
		"GET /eth/v2/debug/beacon/states/head":                http.StatusNotFound,
		"GET /eth/v1/node/identity":                           http.StatusNotFound,
		// These need guards before they can be allowed
		"POST /eth/v1/validator/proposer_preferences": http.StatusNotFound,
		"POST /eth/v1/validator/builder_preferences":  http.StatusNotFound,
		"POST /eth/v4/validator/blocks/123":           http.StatusNotFound,
		// Wrong method
		"POST /eth/v1/node/health":         http.StatusNotFound,
		"DELETE /eth/v2/beacon/blocks":     http.StatusNotFound,
		"GET /eth/v1/validator/liveness/1": http.StatusNotFound,
		// Paths which only look like an allowed one
		"GET /eth/v1/node/health/":                           http.StatusNotFound,
		"GET /eth/v1/node/health/x":                          http.StatusNotFound,
		"GET /x/eth/v1/node/health":                          http.StatusNotFound,
		"GET /eth/v1/node/health%0a":                         http.StatusNotFound,
		"GET /eth/v1/beacon/states/%2e%2e/fork":              http.StatusNotFound,
		"GET /eth/v1/beacon/states/x%2f..%2f..%2fpeers/fork": http.StatusNotFound,
		"GET /eth/v1/beacon/states//fork":                    http.StatusNotFound,
		"GET /eth/v1/beacon/states/%252e%252e/fork":          http.StatusNotFound,
	} {
		method, path, _ := strings.Cut(request, " ")
		body := ""
		if method == http.MethodPost {
			body = "[]"
		}
		if code, respBody := rt.request(t, username, pw, method, path, body); code != expected {
			t.Error("unexpected response", request, code, respBody)
		}
	}

	// Logging in comes first
	if code, body := rt.request(t, username, "", http.MethodPost, "/lighthouse/finalize", "{}"); code != http.StatusUnauthorized {
		t.Fatal("unexpected response", code, body)
	}
}

func TestRouterQueryFeeRecipient(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)
	go rt.start()

	// These have to reach the beacon node exactly as they were sent
	const others = "randao_reveal=0xAb&graffiti=0x12%2C&builder_selection=a,b&skip_randao_verification"
	username, pw := rt.validAuth(t, false)
	for query, expected := range map[string]string{
		"":                   "",
		others:               others,
		"fee_recipient=0x12": "",
		others + "&fee_recipient=0x12&strict_fee_recipient_check=true":           others,
		"fee_recipient=0x12&" + others + "&fee_recipient=0x34":                   others,
		"fee%5Frecipient=0x12&%66ee_recipient=0x12&" + others:                    others,
		"[fee_recipient]=0x12&fee_recipient[]=0x12&" + others:                    others,
		others + "&%5Bfee_recipient%5D=0x12&fee_recipient%5B0%5D=0x12":           others,
		"fee_recipient=0x%zz&fee_recipient%zz=0x12&Fee_Recipient=0x12&" + others: others,
	} {
		code, body := rt.request(t, username, pw, http.MethodGet, "/eth/v3/validator/blocks/123?"+query, "")
		if code != http.StatusOK {
			t.Fatal("unexpected response", code, body)
		}
		if got := rt.beacon.last.URL.RawQuery; got != expected {
			t.Fatalf("beacon node got query %q for %q, expected %q", got, query, expected)
		}
	}
}

func TestRouterBuilderURL(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)
	go rt.start()

	username, pw := rt.validAuth(t, false)
	req, err := http.NewRequest(http.MethodPost, "http://"+rt.pr.Addr+"/eth/v2/beacon/blocks", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(username, pw)
	req.Header.Set("Eth-Consensus-Version", "gloas")
	req.Header.Add("Eth-Builder-Url", "http://127.0.0.1")
	req.Header.Add("eth-builder-url", "http://127.0.0.1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	header := rt.beacon.last.Header
	if resp.StatusCode != http.StatusOK || header.Get("Eth-Consensus-Version") != "gloas" || header.Values("Eth-Builder-Url") != nil {
		t.Fatal("unexpected response or headers", resp.StatusCode, header)
	}

	// The same goes for gRPC, where it's metadata
	md := metadata.Pairs("rprnauth", username+":"+pw, "Eth-Builder-Url", "http://127.0.0.1", "other", "1")
	authStatus, _, err := rt.pr.grpcAuthenticate(rt.ctx, "/ethereum.eth.v1alpha1.BeaconNodeValidator/ProposeBeaconBlock", md)
	if err != nil || authStatus != gbp.Allowed {
		t.Fatal("unexpected status", authStatus, err)
	}
	if md.Get("Eth-Builder-Url") != nil || len(md.Get("other")) != 1 {
		t.Fatal("unexpected metadata", md)
	}
}

func TestRouterGRPCMethods(t *testing.T) {
	rt := setup(t, make(chan error))
	username, pw := rt.validAuth(t, false)

	for method, expected := range map[string]gbp.AuthenticationStatus{
		grpcMethod: gbp.Allowed,
		"/ethereum.eth.v1alpha1.BeaconChain/GetValidatorPerformance":                 gbp.Allowed,
		"/ethereum.eth.v1alpha1.BeaconNodeValidator/ProposeBeaconBlock":              gbp.Allowed,
		"/ethereum.eth.v1alpha1.BeaconNodeValidator/PrepareBeaconProposer":           gbp.Allowed,
		"/ethereum.eth.v1alpha1.BeaconNodeValidator/SubmitValidatorRegistrations":    gbp.Allowed,
		"/ethereum.eth.v1alpha1.Node/GetHost":                                        gbp.NotFound,
		"/ethereum.eth.v1alpha1.Node/ListPeers":                                      gbp.NotFound,
		"/ethereum.eth.v1alpha1.Node/GetETH1ConnectionStatus":                        gbp.NotFound,
		"/ethereum.eth.v1alpha1.BeaconNodeValidator/SubmitBuilderPreferences":        gbp.NotFound,
		"/ethereum.eth.v1alpha1.BeaconNodeValidator/SubmitSignedProposerPreferences": gbp.NotFound,
		"/ethereum.eth.v1alpha1.Node/gethealth":                                      gbp.NotFound,
		"/ethereum.eth.v1alpha1.Node/GetHealth/":                                     gbp.NotFound,
		"/ethereum.eth.v1alpha1.Debug/GetHealth":                                     gbp.NotFound,
		"":                                                                           gbp.NotFound,
	} {
		md := metadata.Pairs("rprnauth", username+":"+pw)
		authStatus, _, err := rt.pr.grpcAuthenticate(rt.ctx, method, md)
		if authStatus != expected || (err == nil) != (expected == gbp.Allowed) {
			t.Fatal("unexpected status for", method, authStatus, err)
		}

		// Whether a method is allowed is only for users to know
		authStatus, _, _ = rt.pr.grpcAuthenticate(rt.ctx, method, metadata.MD{})
		if authStatus != gbp.Unauthorized {
			t.Fatal("unexpected status without a login for", method, authStatus)
		}
	}
}

func TestRouterGRPCAuth(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	username, pw := rt.validAuth(t, false)
	md := metadata.New(map[string]string{
		"rprnauth": fmt.Sprintf("%s:%s", username, pw),
	})

	authStatus, ctx, err := rt.pr.grpcAuthenticate(rt.ctx, grpcMethod, md)
	if err != nil {
		t.Fatal(err)
	}

	if authStatus != gbp.Allowed {
		t.Fatal("Unexpected authStatus", authStatus)
	}

	val := ctx.Value(prContextNodeAddrKey)
	node, ok := val.([]byte)
	if !ok {
		t.Fatal("Couldn't get node address from ctx")
	}

	if !strings.EqualFold(username, base64.URLEncoding.EncodeToString(node)) {
		t.Fatal("incorrect node address from ctx")
	}

	val = ctx.Value(prContextOperatorTypeKey)
	ot, ok := val.(pb.OperatorType)
	if !ok {
		t.Fatal("Couldn't get operator type from ctx")
	}
	if ot != pb.OperatorType_OT_ROCKETPOOL {
		t.Fatal("Unexpected operator type from ctx", ot)
	}
}

func TestRouterGRPCAuthSolo(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	username, pw := rt.validAuth(t, true)
	md := metadata.New(map[string]string{
		"rprnauth": fmt.Sprintf("%s:%s", username, pw),
	})

	authStatus, ctx, err := rt.pr.grpcAuthenticate(rt.ctx, grpcMethod, md)
	if err != nil {
		t.Fatal(err)
	}

	if authStatus != gbp.Allowed {
		t.Fatal("Unexpected authStatus", authStatus)
	}

	val := ctx.Value(prContextNodeAddrKey)
	node, ok := val.([]byte)
	if !ok {
		t.Fatal("Couldn't get node address from ctx")
	}

	if !strings.EqualFold(username, base64.URLEncoding.EncodeToString(node)) {
		t.Fatal("incorrect node address from ctx")
	}

	val = ctx.Value(prContextOperatorTypeKey)
	ot, ok := val.(pb.OperatorType)
	if !ok {
		t.Fatal("Couldn't get operator type from ctx")
	}
	if ot != pb.OperatorType_OT_SOLO {
		t.Fatal("Unexpected operator type from ctx", ot)
	}
}

func TestRouterGRPCAuthMissing(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	md := metadata.New(map[string]string{})

	authStatus, _, err := rt.pr.grpcAuthenticate(rt.ctx, grpcMethod, md)
	if err == nil || err.Error() != "headers missing" {
		t.Fatal("expected error about missing headers", err)
	}

	if authStatus != gbp.Unauthorized {
		t.Fatal("Unexpected authStatus", authStatus)
	}

}

func TestRouterGRPCAuthMissingColon(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	md := metadata.New(map[string]string{
		"rprnauth": "we're all mad here",
	})

	authStatus, _, err := rt.pr.grpcAuthenticate(rt.ctx, grpcMethod, md)
	if err == nil || err.Error() != "headers invalid" {
		t.Fatal("expected error about invalid headers", err)
	}

	if authStatus != gbp.Unauthorized {
		t.Fatal("Unexpected authStatus", authStatus)
	}

}

func TestRouterGRPCAuthMalformed(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)

	go rt.start()

	username, pw := rt.validAuth(t, false)
	md := metadata.New(map[string]string{
		"rprnauth": fmt.Sprintf("%s:%s", username, strings.ToLower(pw)),
	})

	authStatus, _, err := rt.pr.grpcAuthenticate(rt.ctx, grpcMethod, md)
	if err == nil || !strings.HasPrefix(err.Error(), "authentication failed, malformed credentials") {
		t.Fatal("expected error about malformed headers", err)
	}

	if authStatus != gbp.Unauthorized {
		t.Fatal("Unexpected authStatus", authStatus)
	}

}

func TestRouterGRPCAuthSoloBackoff(t *testing.T) {
	errs := make(chan error)
	rt := setup(t, errs)
	rt.pr.EnableSoloValidators = false

	go rt.start()

	username, pw := rt.validAuth(t, true)
	md := metadata.New(map[string]string{
		"rprnauth": fmt.Sprintf("%s:%s", username, pw),
	})

	authStatus, _, err := rt.pr.grpcAuthenticate(rt.ctx, grpcMethod, md)
	if err == nil || !strings.HasPrefix(err.Error(), "solo validator support was manually disabled") {
		t.Fatal("expected error about backoff", err)
	}

	if authStatus != gbp.TooManyRequests {
		t.Fatal("Unexpected authStatus", authStatus)
	}
}

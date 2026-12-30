package consensuslayer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Rocket-Rescue-Node/rescue-proxy/metrics"
	rptypes "github.com/rocket-pool/smartnode/bindings/types"
	"go.uber.org/zap/zaptest"
)

const mainnetGenesis = `{"data":{"genesis_time":"1606824023","genesis_validators_root":"0x4b363db94e286120d76eb905340fdd4e54bfe9f06bf33ff6cf5ad27f511bfe95","genesis_fork_version":"0x00000000"}}`
const mainnetConfigSpec = `{"data":{"MAX_COMMITTEES_PER_SLOT":"64","TARGET_COMMITTEE_SIZE":"128","MAX_VALIDATORS_PER_COMMITTEE":"2048","SHUFFLE_ROUND_COUNT":"90","HYSTERESIS_QUOTIENT":"4","HYSTERESIS_DOWNWARD_MULTIPLIER":"1","HYSTERESIS_UPWARD_MULTIPLIER":"5","MIN_DEPOSIT_AMOUNT":"1000000000","MAX_EFFECTIVE_BALANCE":"32000000000","EFFECTIVE_BALANCE_INCREMENT":"1000000000","MIN_ATTESTATION_INCLUSION_DELAY":"1","SLOTS_PER_EPOCH":"32","MIN_SEED_LOOKAHEAD":"1","MAX_SEED_LOOKAHEAD":"4","EPOCHS_PER_ETH1_VOTING_PERIOD":"64","SLOTS_PER_HISTORICAL_ROOT":"8192","MIN_EPOCHS_TO_INACTIVITY_PENALTY":"4","EPOCHS_PER_HISTORICAL_VECTOR":"65536","EPOCHS_PER_SLASHINGS_VECTOR":"8192","HISTORICAL_ROOTS_LIMIT":"16777216","VALIDATOR_REGISTRY_LIMIT":"1099511627776","BASE_REWARD_FACTOR":"64","WHISTLEBLOWER_REWARD_QUOTIENT":"512","PROPOSER_REWARD_QUOTIENT":"8","INACTIVITY_PENALTY_QUOTIENT":"67108864","MIN_SLASHING_PENALTY_QUOTIENT":"128","PROPORTIONAL_SLASHING_MULTIPLIER":"1","MAX_PROPOSER_SLASHINGS":"16","MAX_ATTESTER_SLASHINGS":"2","MAX_ATTESTATIONS":"128","MAX_DEPOSITS":"16","MAX_VOLUNTARY_EXITS":"16","INACTIVITY_PENALTY_QUOTIENT_ALTAIR":"50331648","MIN_SLASHING_PENALTY_QUOTIENT_ALTAIR":"64","PROPORTIONAL_SLASHING_MULTIPLIER_ALTAIR":"2","SYNC_COMMITTEE_SIZE":"512","EPOCHS_PER_SYNC_COMMITTEE_PERIOD":"256","MIN_SYNC_COMMITTEE_PARTICIPANTS":"1","UPDATE_TIMEOUT":"8192","INACTIVITY_PENALTY_QUOTIENT_BELLATRIX":"16777216","MIN_SLASHING_PENALTY_QUOTIENT_BELLATRIX":"32","PROPORTIONAL_SLASHING_MULTIPLIER_BELLATRIX":"3","MAX_BYTES_PER_TRANSACTION":"1073741824","MAX_TRANSACTIONS_PER_PAYLOAD":"1048576","BYTES_PER_LOGS_BLOOM":"256","MAX_EXTRA_DATA_BYTES":"32","MAX_BLS_TO_EXECUTION_CHANGES":"16","MAX_WITHDRAWALS_PER_PAYLOAD":"16","MAX_VALIDATORS_PER_WITHDRAWALS_SWEEP":"16384","PRESET_BASE":"mainnet","CONFIG_NAME":"mainnet","TERMINAL_TOTAL_DIFFICULTY":"58750000000000000000000","TERMINAL_BLOCK_HASH":"0x0000000000000000000000000000000000000000000000000000000000000000","TERMINAL_BLOCK_HASH_ACTIVATION_EPOCH":"18446744073709551615","MIN_GENESIS_ACTIVE_VALIDATOR_COUNT":"16384","MIN_GENESIS_TIME":"1606824000","GENESIS_FORK_VERSION":"0x00000000","GENESIS_DELAY":"604800","ALTAIR_FORK_VERSION":"0x01000000","ALTAIR_FORK_EPOCH":"74240","BELLATRIX_FORK_VERSION":"0x02000000","BELLATRIX_FORK_EPOCH":"144896","CAPELLA_FORK_VERSION":"0x03000000","CAPELLA_FORK_EPOCH":"194048","DENEB_FORK_VERSION":"0x04000000","DENEB_FORK_EPOCH":"18446744073709551615","SECONDS_PER_SLOT":"12","SECONDS_PER_ETH1_BLOCK":"14","MIN_VALIDATOR_WITHDRAWABILITY_DELAY":"256","SHARD_COMMITTEE_PERIOD":"256","ETH1_FOLLOW_DISTANCE":"2048","INACTIVITY_SCORE_BIAS":"4","INACTIVITY_SCORE_RECOVERY_RATE":"16","EJECTION_BALANCE":"16000000000","MIN_PER_EPOCH_CHURN_LIMIT":"4","CHURN_LIMIT_QUOTIENT":"65536","PROPOSER_SCORE_BOOST":"40","DEPOSIT_CHAIN_ID":"1","DEPOSIT_NETWORK_ID":"1","DEPOSIT_CONTRACT_ADDRESS":"0x00000000219ab540356cbb839cbe05303d7705fa","BLS_WITHDRAWAL_PREFIX":"0x00","ETH1_ADDRESS_WITHDRAWAL_PREFIX":"0x01","DOMAIN_BEACON_PROPOSER":"0x00000000","DOMAIN_BEACON_ATTESTER":"0x01000000","DOMAIN_RANDAO":"0x02000000","DOMAIN_DEPOSIT":"0x03000000","DOMAIN_VOLUNTARY_EXIT":"0x04000000","DOMAIN_SELECTION_PROOF":"0x05000000","DOMAIN_AGGREGATE_AND_PROOF":"0x06000000","TIMELY_SOURCE_FLAG_INDEX":"0x00","TIMELY_TARGET_FLAG_INDEX":"0x01","TIMELY_HEAD_FLAG_INDEX":"0x02","TIMELY_SOURCE_WEIGHT":"14","TIMELY_TARGET_WEIGHT":"26","TIMELY_HEAD_WEIGHT":"14","SYNC_REWARD_WEIGHT":"2","PROPOSER_WEIGHT":"8","WEIGHT_DENOMINATOR":"64","DOMAIN_SYNC_COMMITTEE":"0x07000000","DOMAIN_SYNC_COMMITTEE_SELECTION_PROOF":"0x08000000","DOMAIN_CONTRIBUTION_AND_PROOF":"0x09000000","DOMAIN_BLS_TO_EXECUTION_CHANGE":"0x0a000000","TARGET_AGGREGATORS_PER_COMMITTEE":"16","RANDOM_SUBNETS_PER_VALIDATOR":"1","EPOCHS_PER_RANDOM_SUBNET_SUBSCRIPTION":"256","ATTESTATION_SUBNET_COUNT":"64","TARGET_AGGREGATORS_PER_SYNC_SUBCOMMITTEE":"16","SYNC_COMMITTEE_SUBNET_COUNT":"4"}}`
const mainnetConfigDepositContract = `{"data":{"chain_id":"1","address":"0x00000000219ab540356cbb839cbe05303d7705fa"}}`
const mainnetConfigForkSchedule = `{"data":[{"previous_version":"0x00000000","current_version":"0x00000000","epoch":"0"},{"previous_version":"0x00000000","current_version":"0x01000000","epoch":"74240"},{"previous_version":"0x01000000","current_version":"0x02000000","epoch":"144896"},{"previous_version":"0x02000000","current_version":"0x03000000","epoch":"194048"},{"previous_version":"0x03000000","current_version":"0x04000000","epoch":"269568"},{"previous_version":"0x04000000","current_version":"0x05000000","epoch":"364032"},{"previous_version":"0x05000000","current_version":"0x06000000","epoch":"411392"}]}`

type ccTest struct {
	ccl *CachingConsensusLayer
	ctx context.Context
}

type mockHandler struct {
	t *testing.T
	h func(http.ResponseWriter, *http.Request)
	// Optional. By default, there are no proposers.
	proposers func(http.ResponseWriter, *http.Request)
}

func (m *mockHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var responded bool

	path := r.URL.String()

	m.t.Log("handling " + path)
	// Let's return json
	w.Header()["Content-Type"] = []string{"application/json"}
	// Mainnet responses
	switch path {
	case "/eth/v1/beacon/genesis":
		_, _ = fmt.Fprintln(w, mainnetGenesis)
		responded = true
	case "/eth/v1/config/spec":
		_, _ = fmt.Fprintln(w, mainnetConfigSpec)
		responded = true
	case "/eth/v1/config/deposit_contract":
		_, _ = fmt.Fprintln(w, mainnetConfigDepositContract)
		responded = true
	case "/eth/v1/config/fork_schedule":
		_, _ = fmt.Fprintln(w, mainnetConfigForkSchedule)
		responded = true
	case "/eth/v1/node/version":
		_, _ = fmt.Fprintln(w, `{"data":{"version":"None-of-your-beeswax"}}`)
		responded = true
	case "/eth/v1/node/syncing":
		_, _ = fmt.Fprintln(w, `{"data":{"head_slot":"11667455","sync_distance":"1","is_syncing":false,"is_optimistic":false,"el_offline":false}}`)
		responded = true
	}
	if responded {
		return
	}

	if strings.HasPrefix(path, "/eth/v1/validator/duties/proposer/") {
		if m.proposers != nil {
			m.proposers(w, r)
		} else {
			_, _ = fmt.Fprintln(w, `{"data":[]}`)
		}
		return
	}

	// If we haven't handled it, fall through to the test-specific handler
	m.h(w, r)
}

func setup(t *testing.T, url *url.URL) ccTest {
	_, err := metrics.Init("cc_test_" + t.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(metrics.Deinit)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)

	return ccTest{
		ccl: NewCachingConsensusLayer(url, zaptest.NewLogger(t), false),
		ctx: ctx,
	}
}

func TestCLStartStop(t *testing.T) {
	s := httptest.NewServer(&mockHandler{
		t: t,
		h: func(w http.ResponseWriter, r *http.Request) {
		},
	})
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	err = cct.ccl.Init(cct.ctx)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(cct.ccl.Deinit)
}

func TestGetValidatorInfo(t *testing.T) {
	s := httptest.NewServer(&mockHandler{
		t: t,
		h: func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.String() {
			case "/eth/v1/beacon/states/head/validators":
				_, _ = fmt.Fprintf(w, `{"execution_optimistic":false,"data":[{"index":"100","balance":"32005252956","status":"active_ongoing","validator":{"pubkey":"0xb5bc96b70df0dfcc252c9ff0d1b42cb6dc0d55f8defa474dc0a5c7e0402c241e2850fea9c582e276b638b3c2c3a5ec55","withdrawal_credentials":"0x010000000000000000000000801e880e2e9aa87b20c9cc9ebf7375adb11eac21","effective_balance":"32000000000","slashed":false,"activation_eligibility_epoch":"0","activation_epoch":"0","exit_epoch":"18446744073709551615","withdrawable_epoch":"18446744073709551615"}},{"index":"101","balance":"32005224938","status":"active_ongoing","validator":{"pubkey":"0xaa160542c2b1b9dbf5e11ca044067526c6dfff65efba88ea483d49bdbe478ab7489f8b1a903ea22b6d30cfa57626ca9e","withdrawal_credentials":"0x010000000000000000000000d944cf00517e2dd8d00bd5c4ea1ec45cf3ec52db","effective_balance":"32000000000","slashed":false,"activation_eligibility_epoch":"0","activation_epoch":"0","exit_epoch":"18446744073709551615","withdrawable_epoch":"18446744073709551615"}}]}`)
				return
			}
			panic("unhandled - " + r.URL.String())
		},
	})
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	err = cct.ccl.Init(cct.ctx)
	if err != nil {
		t.Fatal(err)
	}

	validatorInfo, err := cct.ccl.GetValidatorInfo([]string{"100", "101"})
	if err != nil {
		t.Fatal(err)
	}

	for _, v := range validatorInfo {
		if !v.IsELWithdrawal {
			t.Fatal("Validator was not identified as 0x01 nor 0x02")
		}

		if !strings.EqualFold(v.WithdrawalAddress.String(), "0x801e880e2e9aa87b20c9cc9ebf7375adb11eac21") &&
			!strings.EqualFold(v.WithdrawalAddress.String(), "0xd944cf00517e2dd8d00bd5c4ea1ec45cf3ec52db") {

			t.Fatal("Unexpected withdrawal address", v.WithdrawalAddress.String())
		}

		if !strings.EqualFold(v.Pubkey.String(), "b5bc96b70df0dfcc252c9ff0d1b42cb6dc0d55f8defa474dc0a5c7e0402c241e2850fea9c582e276b638b3c2c3a5ec55") &&
			!strings.EqualFold(v.Pubkey.String(), "aa160542c2b1b9dbf5e11ca044067526c6dfff65efba88ea483d49bdbe478ab7489f8b1a903ea22b6d30cfa57626ca9e") {
			t.Fatal("Unexpected pubkey", v.Pubkey.String())
		}
	}

	if len(validatorInfo) != 2 {
		t.Fatal("expected 2 validators in the response")
	}

	t.Cleanup(cct.ccl.Deinit)
}

func TestGetValidatorCached(t *testing.T) {
	once := false
	s := httptest.NewServer(&mockHandler{
		t: t,
		h: func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.String() {
			case "/eth/v1/beacon/states/head/validators":
				if once {
					// Landmine to trigger an error if the cache is missed
					_, _ = fmt.Fprintf(w, "Not json!")
					return
				}
				once = true
				_, _ = fmt.Fprintf(w, `{"execution_optimistic":false,"data":[{"index":"100","balance":"32005252956","status":"active_ongoing","validator":{"pubkey":"0xb5bc96b70df0dfcc252c9ff0d1b42cb6dc0d55f8defa474dc0a5c7e0402c241e2850fea9c582e276b638b3c2c3a5ec55","withdrawal_credentials":"0x010000000000000000000000801e880e2e9aa87b20c9cc9ebf7375adb11eac21","effective_balance":"32000000000","slashed":false,"activation_eligibility_epoch":"0","activation_epoch":"0","exit_epoch":"18446744073709551615","withdrawable_epoch":"18446744073709551615"}},{"index":"101","balance":"32005224938","status":"active_ongoing","validator":{"pubkey":"0xaa160542c2b1b9dbf5e11ca044067526c6dfff65efba88ea483d49bdbe478ab7489f8b1a903ea22b6d30cfa57626ca9e","withdrawal_credentials":"0x010000000000000000000000d944cf00517e2dd8d00bd5c4ea1ec45cf3ec52db","effective_balance":"32000000000","slashed":false,"activation_eligibility_epoch":"0","activation_epoch":"0","exit_epoch":"18446744073709551615","withdrawable_epoch":"18446744073709551615"}}]}`)
				return
			}
			panic("unhandled - " + r.URL.String())
		},
	})
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	err = cct.ccl.Init(cct.ctx)
	if err != nil {
		t.Fatal(err)
	}

	for range []int{1, 2} {
		validatorInfo, err := cct.ccl.GetValidatorInfo([]string{"100", "101"})
		if err != nil {
			t.Fatal(err)
		}

		if len(validatorInfo) != 2 {
			t.Fatal("expected 2 validators in the response")
		}

		for _, v := range validatorInfo {
			if !v.IsELWithdrawal {
				t.Fatal("Validator was not identified as 0x01 nor 0x02")
			}

			if !strings.EqualFold(v.WithdrawalAddress.String(), "0x801e880e2e9aa87b20c9cc9ebf7375adb11eac21") &&
				!strings.EqualFold(v.WithdrawalAddress.String(), "0xd944cf00517e2dd8d00bd5c4ea1ec45cf3ec52db") {

				t.Fatal("Unexpected withdrawal address", v.WithdrawalAddress.String())
			}

			if !strings.EqualFold(v.Pubkey.String(), "b5bc96b70df0dfcc252c9ff0d1b42cb6dc0d55f8defa474dc0a5c7e0402c241e2850fea9c582e276b638b3c2c3a5ec55") &&
				!strings.EqualFold(v.Pubkey.String(), "aa160542c2b1b9dbf5e11ca044067526c6dfff65efba88ea483d49bdbe478ab7489f8b1a903ea22b6d30cfa57626ca9e") {
				t.Fatal("Unexpected pubkey", v.Pubkey.String())
			}
		}
	}

	t.Cleanup(cct.ccl.Deinit)
}

const mockBeaconState = `{"version":"phase0","execution_optimistic":false,"finalized":false,"data":{"genesis_time":"1","genesis_validators_root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2","slot":"1","fork":{"previous_version":"0x00000000","current_version":"0x00000000","epoch":"1"},"latest_block_header":{"slot":"1","proposer_index":"1","parent_root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2","state_root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2","body_root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"},"block_roots":["0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"],"state_roots":["0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"],"historical_roots":["0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"],"eth1_data":{"deposit_root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2","deposit_count":"1","block_hash":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"},"eth1_data_votes":[{"deposit_root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2","deposit_count":"1","block_hash":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"}],"eth1_deposit_index":"1","validators":[{"pubkey":"0x93247f2209abcacf57b75a51dafae777f9dd38bc7053d1af526f220a7489a6d3a2753e5f3e8b1cfe39b56f43611df74a","withdrawal_credentials":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2","effective_balance":"1","slashed":false,"activation_eligibility_epoch":"1","activation_epoch":"1","exit_epoch":"1","withdrawable_epoch":"1"}],"balances":["1"],"randao_mixes":["0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"],"slashings":["1"],"previous_epoch_attestations":[{"aggregation_bits":"0x01","data":{"slot":"1","index":"1","beacon_block_root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2","source":{"epoch":"1","root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"},"target":{"epoch":"1","root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"}},"inclusion_delay":"1","proposer_index":"1"}],"current_epoch_attestations":[{"aggregation_bits":"0x01","data":{"slot":"1","index":"1","beacon_block_root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2","source":{"epoch":"1","root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"},"target":{"epoch":"1","root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"}},"inclusion_delay":"1","proposer_index":"1"}],"justification_bits":"0x01","previous_justified_checkpoint":{"epoch":"1","root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"},"current_justified_checkpoint":{"epoch":"1","root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"},"finalized_checkpoint":{"epoch":"1","root":"0xcf8e0d4e9587369b2301d0790347320302cc0943d5a1884560367e8208d920f2"}}}`

func TestGetValidators(t *testing.T) {
	s := httptest.NewServer(&mockHandler{
		t: t,
		h: func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.String() {
			case "/eth/v2/debug/beacon/states/finalized":
				_, _ = fmt.Fprintln(w, mockBeaconState)
				return
			}
		},
	})
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	err = cct.ccl.Init(cct.ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Grab a random validator
	_, err = cct.ccl.GetValidators()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(cct.ccl.Deinit)
}

func TestOnHeadUpdate(t *testing.T) {
	s := httptest.NewServer(&mockHandler{
		t: t,
		h: func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.String() {
			case "/eth/v1/beacon/states/head/validators":
				_, _ = fmt.Fprintf(w, `{"execution_optimistic":false,"data":[{"index":"100","balance":"32005252956","status":"active_ongoing","validator":{"pubkey":"0xb5bc96b70df0dfcc252c9ff0d1b42cb6dc0d55f8defa474dc0a5c7e0402c241e2850fea9c582e276b638b3c2c3a5ec55","withdrawal_credentials":"0x010000000000000000000000801e880e2e9aa87b20c9cc9ebf7375adb11eac21","effective_balance":"32000000000","slashed":false,"activation_eligibility_epoch":"0","activation_epoch":"0","exit_epoch":"18446744073709551615","withdrawable_epoch":"18446744073709551615"}},{"index":"101","balance":"32005224938","status":"active_ongoing","validator":{"pubkey":"0xaa160542c2b1b9dbf5e11ca044067526c6dfff65efba88ea483d49bdbe478ab7489f8b1a903ea22b6d30cfa57626ca9e","withdrawal_credentials":"0x010000000000000000000000d944cf00517e2dd8d00bd5c4ea1ec45cf3ec52db","effective_balance":"32000000000","slashed":false,"activation_eligibility_epoch":"0","activation_epoch":"0","exit_epoch":"18446744073709551615","withdrawable_epoch":"18446744073709551615"}}]}`)
				return
			}
			panic("unhandled - " + r.URL.String())
		},
	})
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	err = cct.ccl.Init(cct.ctx)
	if err != nil {
		t.Fatal(err)
	}

	for _, i := range []int{1, 33, 66, 99} {
		r, err := cct.ccl.GetValidatorInfo([]string{"100", "101"})
		if err != nil {
			t.Fatal(err)
		}

		for _, info := range r {
			metrics.ObserveValidator(info.WithdrawalAddress, info.Pubkey)
		}

		// Advance the internal head counter to update metrics
		cct.ccl.onHeadUpdate(uint64(i))
	}

	pev := metrics.PreviousEpochValidators()
	if pev != 2 {
		t.Fatal("Expected 2 validators, got ", pev)
	}

	t.Cleanup(cct.ccl.Deinit)
}

func TestErrorPaths(t *testing.T) {
	s := httptest.NewServer(&mockHandler{
		t: t,
		h: func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.String() {
			case "/eth/v1/beacon/states/head/validators":
				_, _ = fmt.Fprintf(w, `{"execution_optimistic":false,"data":[{"index":"100","balance":"32005252956","status":"active_ongoing","validator":{"pubkey":"0xb5bc96b70df0dfcc252c9ff0d1b42cb6dc0d55f8defa474dc0a5c7e0402c241e2850fea9c582e276b638b3c2c3a5ec55","withdrawal_credentials":"0x000000000000000000000000801e880e2e9aa87b20c9cc9ebf7375adb11eac21","effective_balance":"32000000000","slashed":false,"activation_eligibility_epoch":"0","activation_epoch":"0","exit_epoch":"18446744073709551615","withdrawable_epoch":"18446744073709551615"}},{"index":"101","balance":"32005224938","status":"active_ongoing","validator":{"pubkey":"0xaa160542c2b1b9dbf5e11ca044067526c6dfff65efba88ea483d49bdbe478ab7489f8b1a903ea22b6d30cfa57626ca9e","withdrawal_credentials":"0x010000000000000000000000d944cf00517e2dd8d00bd5c4ea1ec45cf3ec52db","effective_balance":"32000000000","slashed":false,"activation_eligibility_epoch":"0","activation_epoch":"0","exit_epoch":"18446744073709551615","withdrawable_epoch":"18446744073709551615"}}]}`)
				return
			}
			panic("unhandled - " + r.URL.String())
		},
	})

	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	err = cct.ccl.Init(cct.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cct.ccl.Deinit)

	// 0x00 validators trigger logging
	_, err = cct.ccl.GetValidatorInfo([]string{"100", "101"})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGetValidatorInfoByPubkey(t *testing.T) {
	const el = "b5bc96b70df0dfcc252c9ff0d1b42cb6dc0d55f8defa474dc0a5c7e0402c241e2850fea9c582e276b638b3c2c3a5ec55"
	const bls = "aa160542c2b1b9dbf5e11ca044067526c6dfff65efba88ea483d49bdbe478ab7489f8b1a903ea22b6d30cfa57626ca9e"
	const unknown = "a99a76ed7796f7be22d5b7e85deeb7c5677e88e511e0b337618f8c4eb61349b4bf2d153f649f7b53359fe8b94a38e44c"
	const validator = `{"index":"%d","balance":"32005252956","status":"active_ongoing","validator":{"pubkey":"0x%s","withdrawal_credentials":"0x%s","effective_balance":"32000000000","slashed":false,"activation_eligibility_epoch":"0","activation_epoch":"0","exit_epoch":"18446744073709551615","withdrawable_epoch":"18446744073709551615"}}`

	// IDs in each request to the BN
	var requests [][]string
	s := httptest.NewServer(&mockHandler{
		t: t,
		h: func(w http.ResponseWriter, r *http.Request) {
			if r.URL.String() != "/eth/v1/beacon/states/head/validators" {
				panic("unhandled - " + r.URL.String())
			}
			var body struct {
				IDs []string `json:"ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			requests = append(requests, body.IDs)

			validators := make([]string, 0)
			for _, id := range body.IDs {
				switch strings.TrimPrefix(id, "0x") {
				case el:
					validators = append(validators, fmt.Sprintf(validator, 100, el, "010000000000000000000000801e880e2e9aa87b20c9cc9ebf7375adb11eac21"))
				case bls:
					validators = append(validators, fmt.Sprintf(validator, 101, bls, "00aabbccddeeff00112233445566778899aabbccddeeff00112233445566778899"[:64]))
				}
			}
			_, _ = fmt.Fprintf(w, `{"execution_optimistic":false,"data":[%s]}`, strings.Join(validators, ","))
		},
	})
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	err = cct.ccl.Init(cct.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cct.ccl.Deinit)

	pubkeys := make([]rptypes.ValidatorPubkey, 0)
	for _, hex := range []string{el, bls, unknown} {
		pubkey, err := rptypes.HexToValidatorPubkey(hex)
		if err != nil {
			t.Fatal(err)
		}
		pubkeys = append(pubkeys, pubkey)
	}

	for range 2 {
		infos, err := cct.ccl.GetValidatorInfoByPubkey(pubkeys)
		if err != nil {
			t.Fatal(err)
		}
		if len(infos) != 2 {
			t.Fatal("expected 2 validators, got", len(infos))
		}
		info := infos[pubkeys[0]]
		if !info.IsELWithdrawal || !strings.EqualFold(info.WithdrawalAddress.String(), "0x801e880e2e9aa87b20c9cc9ebf7375adb11eac21") {
			t.Fatal("unexpected withdrawal address", info)
		}
		if infos[pubkeys[1]].IsELWithdrawal {
			t.Fatal("0x00 validator shouldn't have a withdrawal address")
		}
	}

	// Only the validator whose withdrawal address can't change should be cached
	if len(requests) != 2 || len(requests[0]) != 3 || len(requests[1]) != 2 {
		t.Fatal("unexpected requests", requests)
	}

	// If they're all cached, the BN mustn't be queried, as a query without any IDs gets the whole state
	cached, err := cct.ccl.GetValidatorInfoByPubkey(pubkeys[:1])
	if err != nil {
		t.Fatal(err)
	}
	if len(cached) != 1 || cached[pubkeys[0]] == nil || len(requests) != 2 {
		t.Fatal("expected validator to be cached by pubkey", cached, requests)
	}

	// It should also have been cached by its index
	infos, err := cct.ccl.GetValidatorInfo([]string{"100"})
	if err != nil {
		t.Fatal(err)
	}
	if infos["100"] == nil || infos["100"].Pubkey != pubkeys[0] || len(requests) != 2 {
		t.Fatal("expected validator to be cached by index", infos, requests)
	}

	// Indices come from the user, and mustn't match anything else in the cache
	infos, err = cct.ccl.GetValidatorInfo([]string{el, "bob", "-1", ""})
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 0 || len(requests) != 2 {
		t.Fatal("expected invalid indices to be ignored", infos, requests)
	}
}

func TestDuplicateLookups(t *testing.T) {
	const validator = `{"index":"%d","balance":"32005252956","status":"active_ongoing","validator":{"pubkey":"%s","withdrawal_credentials":"0x010000000000000000000000801e880e2e9aa87b20c9cc9ebf7375adb11eac21","effective_balance":"32000000000","slashed":false,"activation_eligibility_epoch":"0","activation_epoch":"0","exit_epoch":"18446744073709551615","withdrawable_epoch":"18446744073709551615"}}`
	first, second := "0x"+strings.Repeat("ab", rptypes.ValidatorPubkeyLength), "0x"+strings.Repeat("cd", rptypes.ValidatorPubkeyLength)

	s := httptest.NewServer(&mockHandler{
		t: t,
		h: func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				IDs []string `json:"ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}

			validators := make([]string, 0)
			seen := make(map[string]struct{})
			for _, id := range body.IDs {
				// Lodestar refuses requests like this
				if _, ok := seen[id]; ok {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				seen[id] = struct{}{}

				switch id {
				case "100":
					validators = append(validators, fmt.Sprintf(validator, 100, first))
				case second:
					validators = append(validators, fmt.Sprintf(validator, 101, second))
				}
			}
			_, _ = fmt.Fprintf(w, `{"execution_optimistic":false,"data":[%s]}`, strings.Join(validators, ","))
		},
	})
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	err = cct.ccl.Init(cct.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cct.ccl.Deinit)

	byIndex, err := cct.ccl.GetValidatorInfo([]string{"100", "99", "100", "0100"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byIndex) != 1 || byIndex["100"] == nil {
		t.Fatal("expected validator 100", byIndex)
	}

	pubkey, err := rptypes.HexToValidatorPubkey(strings.TrimPrefix(second, "0x"))
	if err != nil {
		t.Fatal(err)
	}
	byPubkey, err := cct.ccl.GetValidatorInfoByPubkey([]rptypes.ValidatorPubkey{pubkey, {}, pubkey})
	if err != nil {
		t.Fatal(err)
	}
	if len(byPubkey) != 1 || byPubkey[pubkey] == nil {
		t.Fatal("expected validator 101", byPubkey)
	}
}

func TestBuilderDomain(t *testing.T) {
	s := httptest.NewServer(&mockHandler{t: t})
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	err = cct.ccl.Init(cct.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cct.ccl.Deinit)

	const mainnet = "00000001f5a5fd42d16a20302798ef6ed309979b43003d2320d9f0e8ea9831a9"
	if domain := fmt.Sprintf("%x", cct.ccl.BuilderDomain()); strings.TrimPrefix(domain, "0x") != mainnet {
		t.Fatal("unexpected domain", domain)
	}
}

func TestInitWithSlowSpec(t *testing.T) {
	handler := &mockHandler{
		t: t,
		h: func(w http.ResponseWriter, r *http.Request) {
		},
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/eth/v1/config/spec" {
			// Never answer, so that the client times out
			<-r.Context().Done()
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	if err := cct.ccl.Init(cct.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cct.ccl.Deinit)

	if cct.ccl.slotsPerEpoch != 32 {
		t.Fatalf("expected 32 slots per epoch, got %d", cct.ccl.slotsPerEpoch)
	}
	if cct.ccl.slotDuration != 12*time.Second {
		t.Fatalf("expected a slot duration of 12s, got %s", cct.ccl.slotDuration)
	}
}

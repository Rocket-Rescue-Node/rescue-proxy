package consensuslayer

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/Rocket-Rescue-Node/rescue-proxy/metrics"
	"github.com/allegro/bigcache/v3"
	"github.com/attestantio/go-eth2-client/api"
	apiv1 "github.com/attestantio/go-eth2-client/api/v1"
	"github.com/attestantio/go-eth2-client/http"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/ethereum/go-ethereum/common"
	rptypes "github.com/rocket-pool/smartnode/bindings/types"
	"github.com/rs/zerolog"
	"go.uber.org/zap"
)

// ConsensusLayer provides an abstraction for the rescue proxy over the consensus layer
// It's specifically needed to map validator indices to pubkeys prior to EL validation
type ConsensusLayer interface {
	GetValidatorInfo([]string) (map[string]*ValidatorInfo, error)
	GetValidatorInfoByPubkey([]rptypes.ValidatorPubkey) (map[rptypes.ValidatorPubkey]*ValidatorInfo, error)
	GetValidators() ([]*apiv1.Validator, error)
	BuilderDomain() phase0.Domain
	CurrentSlot() phase0.Slot
	EpochOf(phase0.Slot) phase0.Epoch
	GetProposer(phase0.Slot) *Proposer
	GetCommittee(phase0.Slot, phase0.CommitteeIndex) *Committee
}

// CachingConsensusLayer provides rescue-proxy with the consensus layer information needed
// to enforce fee recipients and caches it for performance.
type CachingConsensusLayer struct {
	bnURL  *url.URL
	logger *zap.Logger

	// Client for the BN
	client *http.Service

	// Caches index->validatorInfo for prepare_beacon_proposer and pubkey->validatorInfo for register_validator
	validatorCache *validatorCache

	// Disconnects from the bn
	disconnect func()

	// Force attestantio client to use json
	forceJSON bool

	m             *metrics.MetricsRegistry
	slotsPerEpoch uint64
	slotDuration  time.Duration
	genesisTime   time.Time
	builderDomain phase0.Domain

	// Who proposes in each slot, for block requests
	proposers      map[phase0.Epoch]map[phase0.Slot]*Proposer
	proposersMutex sync.RWMutex

	// Who attests in each slot, for attestations sent over gRPC
	needCommittees  bool
	committees      map[phase0.Epoch]map[committeeID]*Committee
	committeesMutex sync.RWMutex

	// Tracks the head update goroutine so Deinit can wait for it to exit
	wg sync.WaitGroup
}

// NewConsensusLayer creates a new consensus layer client using the provided url and logger.
// Committees are several MB per epoch, so only ask for them if GetCommittee gets used.
func NewCachingConsensusLayer(bnURL *url.URL, logger *zap.Logger, forceJSON, needCommittees bool) *CachingConsensusLayer {
	out := &CachingConsensusLayer{}
	out.bnURL = bnURL
	out.logger = logger
	out.forceJSON = forceJSON
	out.m = metrics.NewMetricsRegistry("consensus_layer")
	out.proposers = make(map[phase0.Epoch]map[phase0.Slot]*Proposer)
	out.needCommittees = needCommittees
	out.committees = make(map[phase0.Epoch]map[committeeID]*Committee)

	return out
}

func (c *CachingConsensusLayer) onHeadUpdate(slot uint64) {

	c.logger.Debug("Observed consensus slot", zap.Uint64("slot", slot))
	metrics.OnHead(slot / c.slotsPerEpoch)
}

// Init connects to the consensus layer and initializes the cache
func (c *CachingConsensusLayer) Init(ctx context.Context) error {

	// Connect to BN
	ctx, c.disconnect = context.WithCancel(ctx)
	client, err := http.New(ctx,
		http.WithAddress(c.bnURL.String()),
		// It's very chatty if we don't quiet it down
		http.WithLogLevel(zerolog.WarnLevel),
		// Set a sensible timeout. This is used as a maximum. Requests can set their own via ctx.
		http.WithTimeout(5*time.Minute),
		http.WithEnforceJSON(c.forceJSON))
	if err != nil {
		return err
	}
	c.client = client.(*http.Service)

	speCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.slotsPerEpoch, err = c.client.SlotsPerEpoch(speCtx)
	if err != nil {
		c.logger.Warn("Couldn't get slots per epoch, defaulting to 32", zap.Error(err))
		c.slotsPerEpoch = 32
	} else {
		c.logger.Debug("Fetched slots per epoch", zap.Uint64("slots", c.slotsPerEpoch))
	}

	// Don't reuse the last context, as it may have timed out
	genesisCtx, genesisCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer genesisCancel()
	c.slotDuration, err = c.client.SlotDuration(genesisCtx)
	if err != nil {
		c.logger.Warn("Couldn't get the slot duration, defaulting to 12s", zap.Error(err))
		c.slotDuration = 12 * time.Second
	}
	c.genesisTime, err = c.client.GenesisTime(genesisCtx)
	if err != nil {
		return fmt.Errorf("couldn't get the genesis time: %w", err)
	}
	c.builderDomain, err = c.computeBuilderDomain(genesisCtx)
	if err != nil {
		return fmt.Errorf("couldn't compute the builder domain: %w", err)
	}

	c.logger.Info("Connected to Beacon Node", zap.String("url", c.bnURL.String()))

	c.updateProposers(ctx)
	c.updateCommittees(ctx)

	// Poll for head updates
	tickerCtx, tickerCtxCancel := context.WithCancel(ctx)
	ticker := time.NewTicker(c.slotDuration)
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer ticker.Stop()
		for {
			select {
			case <-tickerCtx.Done():
				// The parent context was canceled, so exit now
				c.logger.Debug("ConsensusLayer context canceled, exiting head update ticker")
				tickerCtxCancel()
				return
			case <-ticker.C:
				c.updateProposers(tickerCtx)
				c.updateCommittees(tickerCtx)

				// Poll for head updates
				syncingCtx, syncingCtxCancel := context.WithTimeout(tickerCtx, 2*time.Second)
				nodeSyncing, err := c.client.NodeSyncing(syncingCtx, &api.NodeSyncingOpts{
					Common: api.CommonOpts{
						Timeout: 2 * time.Second,
					},
				})
				// Cancel the context before looping again
				syncingCtxCancel()
				if err != nil {
					c.logger.Warn("Error polling for node syncing", zap.Error(err))
					break
				}
				c.onHeadUpdate(uint64(nodeSyncing.Data.HeadSlot))
			}
		}
	}()

	validatorCacheConfig := bigcache.DefaultConfig(10 * time.Hour)
	validatorCacheConfig.CleanWindow = 30 * time.Second
	validatorCacheConfig.Shards = 32
	validatorCacheConfig.HardMaxCacheSize = 512

	c.validatorCache, err = newValidatorCache(ctx, validatorCacheConfig)
	if err != nil {
		return err
	}

	c.logger.Info("Initialized pubkey cache")

	return nil
}

// computeBuilderDomain computes the domain which register_validator messages are signed with.
// See https://github.com/ethereum/builder-specs/blob/main/specs/bellatrix/builder.md#signing
func (c *CachingConsensusLayer) computeBuilderDomain(ctx context.Context) (phase0.Domain, error) {
	genesis, err := c.client.Genesis(ctx, &api.GenesisOpts{})
	if err != nil {
		return phase0.Domain{}, err
	}

	// The genesis validators root is left empty, per the spec
	forkData := &phase0.ForkData{CurrentVersion: genesis.Data.GenesisForkVersion}
	root, err := forkData.HashTreeRoot()
	if err != nil {
		return phase0.Domain{}, err
	}

	// DOMAIN_APPLICATION_BUILDER, followed by as much of the root as fits
	domain := phase0.Domain{0x00, 0x00, 0x00, 0x01}
	copy(domain[4:], root[:])
	return domain, nil
}

// BuilderDomain returns the domain which register_validator messages are signed with.
func (c *CachingConsensusLayer) BuilderDomain() phase0.Domain {
	return c.builderDomain
}

// GetValidatorIfno maps a validator index to a pubkey and withdrawal credential.
// It caches responses from the beacon client in memory for an arbitrary amount of time to save resources.
func (c *CachingConsensusLayer) GetValidatorInfo(validatorIndices []string) (map[string]*ValidatorInfo, error) {

	// Pre-allocate the retval based on the argument length
	out := make(map[string]*ValidatorInfo, len(validatorIndices))
	missing := make([]phase0.ValidatorIndex, 0, len(validatorIndices))

	for _, validatorIndex := range validatorIndices {
		// This comes from the user, and the cache also contains pubkeys, so make sure it's an index
		index, err := strconv.ParseUint(validatorIndex, 10, 64)
		if err != nil {
			c.logger.Warn("Invalid validator index", zap.String("index", validatorIndex))
			continue
		}

		// Check the cache first
		validatorInfo := c.validatorCache.Get(validatorIndex)
		if validatorInfo != nil {
			// Add the pubkey to the output. We have to cast it to an array, but the length is correct (see above)
			out[validatorIndex] = validatorInfo
			c.logger.Debug("Cache hit", zap.String("validator", validatorIndex))
			c.m.Counter("cache_hit").Inc()
		} else {
			// A nil value means the record wasn't in the cache or there was an error
			// Add the index to the list to be queried against the BN
			missing = append(missing, phase0.ValidatorIndex(index))
			c.m.Counter("cache_miss").Inc()
			c.logger.Debug("Cache miss", zap.String("validator", validatorIndex))
		}
	}

	if len(missing) == 0 {
		// All pubkeys were cached
		c.m.Counter("all_keys_cache_hit").Inc()
		return out, nil
	}

	// Grab the index->validator map from the client if missing from the cache
	queried, err := c.queryValidatorInfo(&api.ValidatorsOpts{Indices: missing})
	if err != nil {
		return nil, err
	}
	maps.Copy(out, queried)

	return out, nil
}

// GetValidatorInfoByPubkey is like GetValidatorInfo, for requests which only contain pubkeys.
// Validators which aren't on the beacon chain are missing from the result.
func (c *CachingConsensusLayer) GetValidatorInfoByPubkey(pubkeys []rptypes.ValidatorPubkey) (map[rptypes.ValidatorPubkey]*ValidatorInfo, error) {

	out := make(map[rptypes.ValidatorPubkey]*ValidatorInfo, len(pubkeys))
	missing := make([]phase0.BLSPubKey, 0, len(pubkeys))

	for _, pubkey := range pubkeys {
		validatorInfo := c.validatorCache.Get(pubkey.String())
		if validatorInfo != nil {
			out[pubkey] = validatorInfo
			c.m.Counter("cache_hit").Inc()
		} else {
			missing = append(missing, phase0.BLSPubKey(pubkey))
			c.m.Counter("cache_miss").Inc()
		}
	}

	if len(missing) == 0 {
		c.m.Counter("all_keys_cache_hit").Inc()
		return out, nil
	}

	queried, err := c.queryValidatorInfo(&api.ValidatorsOpts{PubKeys: missing})
	if err != nil {
		return nil, err
	}
	for _, validatorInfo := range queried {
		out[validatorInfo.Pubkey] = validatorInfo
	}

	return out, nil
}

// queryValidatorInfo gets an index->validatorInfo map from the BN, and caches it by both index and pubkey.
func (c *CachingConsensusLayer) queryValidatorInfo(opts *api.ValidatorsOpts) (map[string]*ValidatorInfo, error) {
	// Create a context to enforce a timeout
	vCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Lodestar returns an error if the same validator is requested twice
	slices.Sort(opts.Indices)
	opts.Indices = slices.Compact(opts.Indices)
	slices.SortFunc(opts.PubKeys, func(a, b phase0.BLSPubKey) int { return bytes.Compare(a[:], b[:]) })
	opts.PubKeys = slices.Compact(opts.PubKeys)

	opts.State = "head"
	resp, err := c.client.Validators(vCtx, opts)
	if err != nil {
		return nil, err
	}

	out := make(map[string]*ValidatorInfo, len(resp.Data))
	for index, validator := range resp.Data {
		strIndex := strconv.FormatUint(uint64(index), 10)
		pubkey := rptypes.ValidatorPubkey(validator.Validator.PublicKey)
		withdrawalCredentials := validator.Validator.WithdrawalCredentials

		out[strIndex] = &ValidatorInfo{
			Pubkey: pubkey,
		}

		if bytes.HasPrefix(withdrawalCredentials, []byte{0x00}) {
			c.logger.Warn("0x00 Validator seen", zap.Binary("pubkey", pubkey.Bytes()))
			// Don't cache it, as a withdrawal address can still be set
			continue
		}

		// BytesToAddress will cut off all but the last 20 bytes
		out[strIndex].WithdrawalAddress = common.BytesToAddress(withdrawalCredentials)
		out[strIndex].IsELWithdrawal = true

		// Add it to the cache. Ignore errors, we can always look the key up later
		for _, key := range []string{strIndex, pubkey.String()} {
			err = c.validatorCache.Set(key, out[strIndex])
			if err != nil {
				c.logger.Warn("Error encountered while saving blob to cache", zap.Error(err))
				c.m.Counter("cache_add_failed").Inc()
			} else {
				c.m.Counter("cache_add").Inc()
			}
		}
	}

	return out, nil
}

// GetValidators gets the list of all validators for the finalized state
// It does no caching- the response is large, so caching should be done downstream, for the data the caller cares about.
func (c *CachingConsensusLayer) GetValidators() ([]*apiv1.Validator, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	vmap, err := c.client.Validators(ctx, &api.ValidatorsOpts{State: "finalized"})
	if err != nil {
		return nil, err
	}

	out := make([]*apiv1.Validator, 0, len(vmap.Data))
	for _, v := range vmap.Data {
		out = append(out, v)
	}

	return out, nil
}

// Deinit shuts down the consensus layer client
func (c *CachingConsensusLayer) Deinit() {
	err := c.validatorCache.Close()
	if err != nil {
		c.logger.Info("Error closing validator cache", zap.Error(err))
	}
	c.disconnect()
	// Wait for the head update goroutine to exit
	c.wg.Wait()
	c.logger.Info("HTTP Client Disconnected from the BN")
}

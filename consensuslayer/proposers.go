package consensuslayer

import (
	"context"
	"encoding/binary"
	"maps"
	"time"

	"github.com/attestantio/go-eth2-client/api"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"go.uber.org/zap"
)

// epochLookahead is how many slots before an epoch we get its proposers and committees. There's one attempt per slot.
const epochLookahead = 4

// domainRandao is DOMAIN_RANDAO in the consensus specs
var domainRandao = phase0.DomainType{0x02, 0x00, 0x00, 0x00}

// Proposer is the validator which proposes the block of a slot
type Proposer struct {
	Pubkey phase0.BLSPubKey
	// RandaoRoot is what the validator has to sign for the RANDAO reveal in its block
	RandaoRoot phase0.Root
}

// CurrentSlot returns the slot we're in, according to the clock.
func (c *CachingConsensusLayer) CurrentSlot() phase0.Slot {
	return phase0.Slot(max(0, time.Since(c.genesisTime)) / c.slotDuration)
}

// EpochOf returns the epoch that a slot is in.
func (c *CachingConsensusLayer) EpochOf(slot phase0.Slot) phase0.Epoch {
	return phase0.Epoch(uint64(slot) / c.slotsPerEpoch)
}

// GetProposer returns the proposer of a slot, or nil if it isn't known. The ones of this slot and the next one should be.
// It doesn't query the BN, as proposers can't afford to wait.
func (c *CachingConsensusLayer) GetProposer(slot phase0.Slot) *Proposer {
	c.proposersMutex.RLock()
	defer c.proposersMutex.RUnlock()
	return c.proposers[c.EpochOf(slot)][slot]
}

// updateProposers gets the proposers of this epoch from the BN, and those of the next one shortly before it starts.
// It must be called every slot, as a reorg can change them.
func (c *CachingConsensusLayer) updateProposers(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	currentSlot := c.CurrentSlot()
	currentEpoch := c.EpochOf(currentSlot)
	epochs := []phase0.Epoch{currentEpoch}

	// It takes a BN much longer to work out the next epoch, so only ask for that one once
	upcomingSlot := currentSlot + epochLookahead
	if upcomingEpoch := c.EpochOf(upcomingSlot); upcomingEpoch != currentEpoch && c.GetProposer(upcomingSlot) == nil {
		epochs = append(epochs, upcomingEpoch)
	}

	for _, epoch := range epochs {
		proposers, err := c.queryProposers(ctx, epoch)
		if err != nil {
			// Keep the ones we have
			c.m.Counter("proposers_query_failed").Inc()
			c.logger.Warn("Error querying CL for proposers", zap.Uint64("epoch", uint64(epoch)), zap.Error(err))
			continue
		}

		c.proposersMutex.Lock()
		c.proposers[epoch] = proposers
		maps.DeleteFunc(c.proposers, func(epoch phase0.Epoch, _ map[phase0.Slot]*Proposer) bool {
			return epoch < currentEpoch
		})
		c.proposersMutex.Unlock()
	}
}

func (c *CachingConsensusLayer) queryProposers(ctx context.Context, epoch phase0.Epoch) (map[phase0.Slot]*Proposer, error) {
	duties, err := c.client.ProposerDuties(ctx, &api.ProposerDutiesOpts{Epoch: epoch})
	if err != nil {
		return nil, err
	}

	// The domain is different after a fork. The client gets the fork schedule from the BN every few minutes, so we
	// don't have to restart if the BN is updated for a new one.
	domain, err := c.client.Domain(ctx, domainRandao, epoch)
	if err != nil {
		return nil, err
	}

	// A RANDAO reveal is the proposer's signature over the epoch
	signingData := &phase0.SigningData{Domain: domain}
	binary.LittleEndian.PutUint64(signingData.ObjectRoot[:], uint64(epoch))
	randaoRoot, err := signingData.HashTreeRoot()
	if err != nil {
		return nil, err
	}

	out := make(map[phase0.Slot]*Proposer, len(duties.Data))
	for _, duty := range duties.Data {
		out[duty.Slot] = &Proposer{Pubkey: duty.PubKey, RandaoRoot: randaoRoot}
	}
	return out, nil
}

package consensuslayer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/attestantio/go-eth2-client/api"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"go.uber.org/zap"
)

// domainBeaconAttester is DOMAIN_BEACON_ATTESTER in the consensus specs
var domainBeaconAttester = phase0.DomainType{0x01, 0x00, 0x00, 0x00}

// Committee is a group of validators which attest in the same slot
type Committee struct {
	Members []phase0.ValidatorIndex
	// Domain is what the members sign their attestations for
	Domain phase0.Domain
}

type committeeID struct {
	slot  phase0.Slot
	index phase0.CommitteeIndex
}

// GetCommittee returns a committee, or nil if the slot's committees aren't known. The ones from the previous epoch to the
// next slot should be. If they are, but this one doesn't exist, it's empty.
// It doesn't query the BN, as attesters can't afford to wait.
func (c *CachingConsensusLayer) GetCommittee(slot phase0.Slot, index phase0.CommitteeIndex) *Committee {
	c.committeesMutex.RLock()
	defer c.committeesMutex.RUnlock()

	committees, known := c.committees[c.EpochOf(slot)]
	if !known {
		return nil
	}
	if committee, exists := committees[committeeID{slot, index}]; exists {
		return committee
	}
	return &Committee{}
}

// updateCommittees gets the committees of the previous epoch and this one from the BN, and those of the next one shortly
// before it starts. By then, only a very long reorg could still change them, so each epoch is only requested once.
func (c *CachingConsensusLayer) updateCommittees(ctx context.Context) {
	if !c.needCommittees {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	currentSlot := c.CurrentSlot()
	currentEpoch := c.EpochOf(currentSlot)
	for epoch := max(currentEpoch, 1) - 1; epoch <= c.EpochOf(currentSlot+epochLookahead); epoch++ {
		if _, known := c.committees[epoch]; known {
			continue
		}

		committees, err := c.queryCommittees(ctx, epoch)
		if err != nil {
			c.m.Counter("committees_query_failed").Inc()
			c.logger.Warn("Error querying CL for committees", zap.Uint64("epoch", uint64(epoch)), zap.Error(err))
			continue
		}

		c.committeesMutex.Lock()
		c.committees[epoch] = committees
		maps.DeleteFunc(c.committees, func(epoch phase0.Epoch, _ map[committeeID]*Committee) bool {
			return epoch+1 < currentEpoch
		})
		c.committeesMutex.Unlock()
	}
}

func (c *CachingConsensusLayer) queryCommittees(ctx context.Context, epoch phase0.Epoch) (map[committeeID]*Committee, error) {
	// Committees are only settled an epoch ahead. Some BNs return wrong ones if their head is older than that.
	syncing, err := c.client.NodeSyncing(ctx, &api.NodeSyncingOpts{})
	if err != nil {
		return nil, err
	}
	if headEpoch := c.EpochOf(syncing.Data.HeadSlot); epoch > headEpoch+1 {
		return nil, fmt.Errorf("the BN's head is still in epoch %d", headEpoch)
	}

	committees, err := c.client.BeaconCommittees(ctx, &api.BeaconCommitteesOpts{State: "head", Epoch: &epoch})
	if err != nil {
		return nil, err
	}
	if len(committees.Data) == 0 {
		return nil, errors.New("the BN returned no committees")
	}

	domain, err := c.client.Domain(ctx, domainBeaconAttester, epoch)
	if err != nil {
		return nil, err
	}

	out := make(map[committeeID]*Committee, len(committees.Data))
	for _, committee := range committees.Data {
		out[committeeID{committee.Slot, committee.Index}] = &Committee{Members: committee.Validators, Domain: domain}
	}
	return out, nil
}

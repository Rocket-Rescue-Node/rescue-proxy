package test

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"math/rand"

	apiv1 "github.com/attestantio/go-eth2-client/api/v1"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/ethereum/go-ethereum/common"
	rptypes "github.com/rocket-pool/smartnode/bindings/types"

	"github.com/Rocket-Rescue-Node/rescue-proxy/consensuslayer"
)

type MockConsensusLayer struct {
	validators map[string]*apiv1.Validator
	Indices    map[rptypes.ValidatorPubkey]string
	Keys       map[rptypes.ValidatorPubkey]*Key

	// If set, validator lookups fail with this error
	LookupErr error

	// The current slot, and the proposers which are known
	Slot      phase0.Slot
	Proposers map[phase0.Slot]*consensuslayer.Proposer

	// The members of the committees which exist, by slot and index. If it's nil, none are known.
	Committees map[phase0.Slot]map[phase0.CommitteeIndex][]phase0.ValidatorIndex
}

func NewMockConsensusLayer(numValidators int, seed string) *MockConsensusLayer {
	hash := md5.Sum([]byte(seed))
	// Use the low 8 bytes as the seed for rand
	seedInt := binary.LittleEndian.Uint64(hash[len(hash)-8:])
	chaos := rand.NewSource(int64(seedInt))

	gen := rand.New(chaos)
	out := new(MockConsensusLayer)
	out.validators = make(map[string]*apiv1.Validator, numValidators)
	out.Indices = make(map[rptypes.ValidatorPubkey]string)
	out.Keys = make(map[rptypes.ValidatorPubkey]*Key)

	for i := 0; i < numValidators; i++ {
		key := randKey(gen)
		pubkey := key.Pubkey
		idx := 100 + i
		balance := phase0.Gwei(gen.Int63())
		out.validators[fmt.Sprint(idx)] = &apiv1.Validator{
			Index:   phase0.ValidatorIndex(idx),
			Balance: balance,
			Status:  randValidatorState(gen),
			Validator: &phase0.Validator{
				PublicKey:             phase0.BLSPubKey(pubkey),
				WithdrawalCredentials: randWithdrawalCredentials(gen),
				EffectiveBalance:      balance,
				Slashed:               gen.Int63n(10) == 0,
			},
		}

		out.Indices[pubkey] = fmt.Sprint(idx)
		out.Keys[pubkey] = key
	}

	return out
}

func (m *MockConsensusLayer) AddExecutionValidators(e *MockExecutionLayer, seed string) {
	// Don't share a seed with either layer, or this would generate the same keys
	hash := md5.Sum([]byte("vaults " + seed))
	// Use the low 8 bytes as the seed for rand
	seedInt := binary.LittleEndian.Uint64(hash[len(hash)-8:])
	chaos := rand.NewSource(int64(seedInt))

	gen := rand.New(chaos)
	i := len(m.validators)
	for pubkey := range e.VMap {
		idx := 100 + i
		balance := phase0.Gwei(gen.Int63())
		withdrawalCreds := randELCredentials(gen)
		contract := e.Contracts[pubkey]
		copy(withdrawalCreds[12:], contract[:])
		m.validators[fmt.Sprint(idx)] = &apiv1.Validator{
			Index:   phase0.ValidatorIndex(idx),
			Balance: balance,
			Status:  randValidatorState(gen),
			Validator: &phase0.Validator{
				PublicKey:             phase0.BLSPubKey(pubkey),
				WithdrawalCredentials: withdrawalCreds,
				EffectiveBalance:      balance,
				Slashed:               gen.Int63n(10) == 0,
			},
		}
		m.Indices[pubkey] = fmt.Sprint(idx)
		m.Keys[pubkey] = e.Keys[pubkey]
		i++
	}

	for vault := range e.SWVaults {
		// add additional validators to the end of the list
		idx := 100 + i
		balance := phase0.Gwei(gen.Int63())
		withdrawalCreds := [32]byte{}
		withdrawalCreds[0] = 0x01
		copy(withdrawalCreds[12:], vault[:])
		key := randKey(gen)
		pubkey := key.Pubkey
		m.Keys[pubkey] = key
		m.validators[fmt.Sprint(idx)] = &apiv1.Validator{
			Index:   phase0.ValidatorIndex(idx),
			Balance: balance,
			Status:  randValidatorState(gen),
			Validator: &phase0.Validator{
				PublicKey:             phase0.BLSPubKey(pubkey),
				WithdrawalCredentials: withdrawalCreds[:],
				EffectiveBalance:      balance,
			},
		}
		m.Indices[pubkey] = fmt.Sprint(idx)
		i++
	}
}

func (m *MockConsensusLayer) GetValidatorInfo(idx []string) (map[string]*consensuslayer.ValidatorInfo, error) {
	if m.LookupErr != nil {
		return nil, m.LookupErr
	}

	out := make(map[string]*consensuslayer.ValidatorInfo)
	for _, k := range idx {
		v, ok := m.validators[k]
		if !ok {
			continue
		}

		out[k] = &consensuslayer.ValidatorInfo{
			Pubkey: rptypes.BytesToValidatorPubkey(v.Validator.PublicKey[:]),
		}

		if bytes.HasPrefix(v.Validator.WithdrawalCredentials, []byte{0x01}) ||
			bytes.HasPrefix(v.Validator.WithdrawalCredentials, []byte{0x02}) {

			out[k].IsELWithdrawal = true
			out[k].WithdrawalAddress = common.BytesToAddress(v.Validator.WithdrawalCredentials)
		}
	}

	return out, nil
}

func (m *MockConsensusLayer) GetValidatorInfoByPubkey(pubkeys []rptypes.ValidatorPubkey) (map[rptypes.ValidatorPubkey]*consensuslayer.ValidatorInfo, error) {
	indices := make([]string, 0, len(pubkeys))
	for _, pubkey := range pubkeys {
		if index, ok := m.Indices[pubkey]; ok {
			indices = append(indices, index)
		}
	}

	infos, err := m.GetValidatorInfo(indices)
	if err != nil {
		return nil, err
	}

	out := make(map[rptypes.ValidatorPubkey]*consensuslayer.ValidatorInfo, len(infos))
	for _, info := range infos {
		out[info.Pubkey] = info
	}
	return out, nil
}

func (m *MockConsensusLayer) BuilderDomain() phase0.Domain {
	return phase0.Domain{0x00, 0x00, 0x00, 0x01, 0xaa, 0xbb, 0xcc}
}

func (m *MockConsensusLayer) CurrentSlot() phase0.Slot {
	return m.Slot
}

func (m *MockConsensusLayer) EpochOf(slot phase0.Slot) phase0.Epoch {
	return phase0.Epoch(slot / 32)
}

func (m *MockConsensusLayer) GetProposer(slot phase0.Slot) *consensuslayer.Proposer {
	return m.Proposers[slot]
}

func (m *MockConsensusLayer) GetCommittee(slot phase0.Slot, index phase0.CommitteeIndex) *consensuslayer.Committee {
	if m.Committees == nil {
		return nil
	}
	return &consensuslayer.Committee{
		Members: m.Committees[slot][index],
		Domain:  phase0.Domain{0x01, 0x00, 0x00, 0x00, byte(m.EpochOf(slot))},
	}
}

func (m *MockConsensusLayer) GetValidators() ([]*apiv1.Validator, error) {
	out := make([]*apiv1.Validator, 0, len(m.validators))

	for _, v := range m.validators {
		out = append(out, v)
	}

	return out, nil
}

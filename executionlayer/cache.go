package executionlayer

import (
	"github.com/Rocket-Rescue-Node/rescue-proxy/executionlayer/dataprovider"
	"github.com/ethereum/go-ethereum/common"
	rptypes "github.com/rocket-pool/smartnode/bindings/types"
)

type NotFoundError struct{}

func (e *NotFoundError) Error() string {
	return "Key not found in cache"
}

// validatorKey identifies a Rocket Pool validator by its pubkey, and the minipool or megapool it belongs to.
//
// A pubkey isn't enough, as nodes can add pubkeys to their megapool that belong to someone else. However,
// they can't change the validator's withdrawal address, which is always its minipool or megapool.
type validatorKey struct {
	Pubkey            rptypes.ValidatorPubkey
	WithdrawalAddress common.Address
}

// cachedValidator maps a validatorKey to its owning node and whether it belongs to a megapool.
type cachedValidator struct {
	NodeAddress common.Address
	IsMegapool  bool
}

type Cache interface {
	init() error
	getMinipoolNode(validatorKey) (cachedValidator, error)
	addMinipoolNode(validatorKey, common.Address) error
	addMegapoolNode(validatorKey, common.Address) error
	getNodeInfo(common.Address) (*dataprovider.NodeInfo, error)
	addNodeInfo(common.Address, *dataprovider.NodeInfo) error
	forEachNode(ForEachNodeClosure) error
	addOdaoNode(common.Address) error
	removeOdaoNode(common.Address) error
	forEachOdaoNode(ForEachNodeClosure) error
}

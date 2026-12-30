package router

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

const (
	// Each registration takes about 2 ms to check, so this many take a few seconds
	maxRegistrations = 2000

	// How long a request waits for its turn before it's refused
	registrationMaxWait = 5 * time.Second
)

var errTooManyRegistrations = errors.New("too many register_validator requests, try again later")

// registrationLimiter keeps signature checks for register_validator from using up the CPU, which other users need for
// their blocks. Each request is checked on a single core.
type registrationLimiter struct {
	maxWait time.Duration

	// Holds an element for each request being checked
	all chan struct{}

	nodes      map[common.Address]*nodeSlot
	nodesMutex sync.Mutex
}

// nodeSlot is held by the node's request which is being checked
type nodeSlot struct {
	held chan struct{}
	// How many requests hold it or wait for it. It's deleted when there are none left.
	users int
}

func newRegistrationLimiter(maxRequests int, maxWait time.Duration) *registrationLimiter {
	return &registrationLimiter{
		maxWait: maxWait,
		all:     make(chan struct{}, maxRequests),
		nodes:   make(map[common.Address]*nodeSlot),
	}
}

// defaultMaxRegistrationRequests is how many requests are checked at once, between all nodes. It's a quarter of the cores.
func defaultMaxRegistrationRequests() int {
	return max(1, runtime.GOMAXPROCS(0)/4)
}

// acquire waits until a request from a node may be checked. Unless it returns an error, release must be called afterwards.
func (l *registrationLimiter) acquire(ctx context.Context, node common.Address) (release func(), err error) {
	timer := time.NewTimer(l.maxWait)
	defer timer.Stop()

	wait := func(slot chan struct{}) error {
		select {
		case slot <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errTooManyRegistrations
		}
	}

	// Wait for the node's own requests first, so that they don't take up the slots that others are waiting for
	slot := l.joinNode(node)
	if err := wait(slot.held); err != nil {
		l.leaveNode(node, slot)
		return nil, err
	}
	if err := wait(l.all); err != nil {
		<-slot.held
		l.leaveNode(node, slot)
		return nil, err
	}

	return func() {
		<-l.all
		<-slot.held
		l.leaveNode(node, slot)
	}, nil
}

func (l *registrationLimiter) joinNode(node common.Address) *nodeSlot {
	l.nodesMutex.Lock()
	defer l.nodesMutex.Unlock()

	slot, exists := l.nodes[node]
	if !exists {
		slot = &nodeSlot{held: make(chan struct{}, 1)}
		l.nodes[node] = slot
	}
	slot.users++
	return slot
}

func (l *registrationLimiter) leaveNode(node common.Address, slot *nodeSlot) {
	l.nodesMutex.Lock()
	defer l.nodesMutex.Unlock()

	slot.users--
	if slot.users == 0 {
		delete(l.nodes, node)
	}
}

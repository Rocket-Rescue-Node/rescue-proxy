package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Rocket-Rescue-Node/credentials/pb"
	gbp "github.com/Rocket-Rescue-Node/guarded-beacon-proxy"
	"github.com/ethereum/go-ethereum/common"
	rptypes "github.com/rocket-pool/smartnode/bindings/types"
)

func mustAcquire(t *testing.T, l *registrationLimiter, node common.Address) func() {
	t.Helper()
	release, err := l.acquire(context.Background(), node)
	if err != nil {
		t.Fatal(err)
	}
	return release
}

func TestRegistrationLimiter(t *testing.T) {
	a, b, c := common.Address{1}, common.Address{2}, common.Address{3}
	l := newRegistrationLimiter(2, 20*time.Millisecond)

	releaseA := mustAcquire(t, l, a)
	if _, err := l.acquire(context.Background(), a); !errors.Is(err, errTooManyRegistrations) {
		t.Fatal("expected a second request from the same node to be refused, got", err)
	}

	// The refused request mustn't have used up a slot
	releaseB := mustAcquire(t, l, b)
	if _, err := l.acquire(context.Background(), c); !errors.Is(err, errTooManyRegistrations) {
		t.Fatal("expected a request over the total limit to be refused, got", err)
	}

	releaseA()
	mustAcquire(t, l, c)()
	mustAcquire(t, l, a)()
	releaseB()

	if len(l.nodes) != 0 || len(l.all) != 0 {
		t.Fatalf("expected everything to be released, got %d nodes and %d requests", len(l.nodes), len(l.all))
	}
}

func TestRegistrationLimiterWaits(t *testing.T) {
	node := common.Address{1}
	l := newRegistrationLimiter(1, 10*time.Second)
	release := mustAcquire(t, l, node)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.acquire(ctx, node); !errors.Is(err, context.Canceled) {
		t.Fatal("expected to stop waiting once the client disconnects, got", err)
	}

	time.AfterFunc(20*time.Millisecond, release)
	mustAcquire(t, l, node)()
	if len(l.nodes) != 0 {
		t.Fatal("expected the node to be forgotten")
	}
}

func TestRegisterValidatorLimits(t *testing.T) {
	rt := setup(t, make(chan error, 1))
	node := common.Address{1}
	ctx := context.WithValue(rt.ctx, prContextNodeAddrKey, node.Bytes())
	ctx = context.WithValue(ctx, prContextOperatorTypeKey, pb.OperatorType_OT_ROCKETPOOL)

	// These are all invalid, so they'd get another error if they were checked
	status, err := rt.pr.registerValidatorGuard(make(gbp.RegisterValidatorRequest, maxRegistrations+1), ctx)
	if status != gbp.BadRequest || err == nil || err.Error() != "can't register 2001 validators at once, the limit is 2000" {
		t.Fatal("expected too many registrations to be refused, got", status, err)
	}

	rt.pr.registrationLimiter = newRegistrationLimiter(1, 20*time.Millisecond)
	release := mustAcquire(t, rt.pr.registrationLimiter, node)
	status, err = rt.pr.registerValidatorGuard(make(gbp.RegisterValidatorRequest, 1), ctx)
	if status != gbp.TooManyRequests || !errors.Is(err, errTooManyRegistrations) {
		t.Fatal("expected a 429, got", status, err)
	}
	release()

	// A refused request has to release its slot too
	invalid := make(gbp.RegisterValidatorRequest, 1)
	invalid[0].Message.Pubkey = rptypes.ValidatorPubkey{}.String()
	for range 2 {
		status, err = rt.pr.registerValidatorGuard(invalid, ctx)
		if status != gbp.BadRequest || !errors.Is(err, errInvalidFeeRecipient) {
			t.Fatal("expected an invalid registration, got", status, err)
		}
	}
}

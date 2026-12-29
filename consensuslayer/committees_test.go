package consensuslayer

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/attestantio/go-eth2-client/spec/phase0"
)

// committeesHandler returns two committees per slot, or fails if respond returns something else than 200 OK.
func committeesHandler(t *testing.T, respond func(epoch uint64) int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/eth/v1/beacon/states/head/committees" {
			t.Error("unexpected request", r.URL)
		}
		epoch, err := strconv.ParseUint(r.URL.Query().Get("epoch"), 10, 64)
		if err != nil {
			t.Error(err)
		}
		if status := respond(epoch); status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		committees := make([]string, 0, 64)
		for slot := epoch * 32; slot < (epoch+1)*32; slot++ {
			committees = append(committees,
				fmt.Sprintf(`{"index":"0","slot":"%d","validators":["1","%d"]}`, slot, slot),
				fmt.Sprintf(`{"index":"1","slot":"%d","validators":["2"]}`, slot))
		}
		_, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(committees, ","))
	}
}

func TestGetCommittee(t *testing.T) {
	const (
		epoch     = 499368
		firstSlot = epoch * 32
		// What attesters sign for in this epoch on mainnet. There's a real signature in the router's tests.
		domain = "0x0100000082fae541f8a3db43adb5e7997ac5f562cf682ce6bc41b8ec28ba1a07"
	)

	var requests []uint64
	status := http.StatusOK
	mock := &mockHandler{t: t, headSlot: 1 << 40, h: committeesHandler(t, func(epoch uint64) int {
		requests = append(requests, epoch)
		return status
	})}
	s := httptest.NewServer(mock)
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	ccl := cct.ccl
	ccl.needCommittees = true
	if err := ccl.Init(cct.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ccl.Deinit)
	if ccl.GetCommittee(ccl.CurrentSlot(), 0) == nil {
		t.Fatal("expected Init to get the committees")
	}
	// Those are for today. Start afresh, so that the result doesn't depend on when the test runs.
	clear(ccl.committees)

	// update moves the clock and the head to a slot, and checks which epochs get requested
	updateWithHead := func(slot uint64, headSlot uint64, expected ...uint64) {
		t.Helper()
		requests = nil
		mock.headSlot = headSlot
		ccl.genesisTime = time.Now().Add(-time.Duration(slot)*ccl.slotDuration - time.Second)
		if got := ccl.CurrentSlot(); uint64(got) != slot {
			t.Fatal("unexpected slot", got, slot)
		}
		ccl.updateCommittees(cct.ctx)
		if !slices.Equal(requests, expected) {
			t.Fatal("unexpected requests", requests, expected)
		}
	}
	update := func(slot uint64, expected ...uint64) {
		t.Helper()
		updateWithHead(slot, slot, expected...)
	}
	check := func(slot phase0.Slot, known bool) {
		t.Helper()
		first, second, other := ccl.GetCommittee(slot, 0), ccl.GetCommittee(slot, 1), ccl.GetCommittee(slot, 2)
		if (first != nil) != known || (second != nil) != known || (other != nil) != known {
			t.Fatal("unexpected committees", slot, first, second, other)
		}
		if known && (!slices.Equal(first.Members, []phase0.ValidatorIndex{1, phase0.ValidatorIndex(slot)}) ||
			!slices.Equal(second.Members, []phase0.ValidatorIndex{2}) || len(other.Members) != 0) {
			t.Fatal("unexpected members", slot, first, second, other)
		}
	}

	// Each epoch only gets requested once, unless that fails
	status = http.StatusServiceUnavailable
	update(firstSlot, epoch-1, epoch)
	check(firstSlot, false)
	status = http.StatusOK
	update(firstSlot+1, epoch-1, epoch)
	check(firstSlot-33, false)
	check(firstSlot-32, true)
	check(firstSlot, true)
	check(firstSlot+31, true)
	check(firstSlot+32, false)
	if got := fmt.Sprintf("%#x", ccl.GetCommittee(firstSlot, 0).Domain); got != domain {
		t.Fatal("unexpected domain", got)
	}
	update(firstSlot + 2)

	// The next one gets requested just before it starts
	update(firstSlot + 27)
	status = http.StatusServiceUnavailable
	update(firstSlot+28, epoch+1)
	check(firstSlot+31, true)
	check(firstSlot+32, false)
	status = http.StatusOK
	update(firstSlot+29, epoch+1)
	check(firstSlot+32, true)
	update(firstSlot + 30)

	// The previous epoch is still needed
	update(firstSlot + 32)
	check(firstSlot-1, true)
	update(firstSlot+32+28, epoch+2)
	check(firstSlot-1, false)
	check(firstSlot, true)

	// If the head falls behind, wait until it knows the epoch
	updateWithHead(firstSlot+4*32, firstSlot+64-1)
	check(firstSlot+3*32, false)
	updateWithHead(firstSlot+4*32, firstSlot+64, epoch+3)
	check(firstSlot+3*32, true)
	check(firstSlot+4*32, false)
	updateWithHead(firstSlot+4*32+1, firstSlot+4*32+1, epoch+4)
	check(firstSlot+4*32, true)

	// There's no epoch before the first one
	clear(ccl.committees)
	update(0, 0)
	check(0, true)
}

func TestNoCommittees(t *testing.T) {
	ccl := initWithSpec(t, "", "", &mockHandler{headSlot: 1 << 40, h: func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintln(w, `{"data":[]}`)
	}})
	if committee := ccl.GetCommittee(ccl.CurrentSlot(), 0); committee != nil {
		t.Fatal("expected the committees to be unknown", committee)
	}
}

func TestCommitteesNotNeeded(t *testing.T) {
	s := httptest.NewServer(&mockHandler{t: t, headSlot: 1 << 40, h: func(_ http.ResponseWriter, r *http.Request) {
		t.Error("unexpected request", r.URL)
	}})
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
	if committee := cct.ccl.GetCommittee(cct.ccl.CurrentSlot(), 0); committee != nil {
		t.Fatal("expected the committees to be unknown", committee)
	}
}

func TestCommitteesUpdatedEverySlot(t *testing.T) {
	requests := make(chan struct{}, 100)
	ccl := initWithSpec(t, `"SECONDS_PER_SLOT":"12"`, `"SECONDS_PER_SLOT":"1"`, &mockHandler{headSlot: 1 << 40, h: committeesHandler(t, func(uint64) int {
		// Both requests from Init fail
		requests <- struct{}{}
		if len(requests) <= 2 {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	})})

	for range 100 {
		if ccl.GetCommittee(ccl.CurrentSlot(), 0) != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("expected the committees to be updated")
}

package consensuslayer

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/attestantio/go-eth2-client/spec/phase0"
)

func TestGetProposer(t *testing.T) {
	const (
		epoch     = 498919
		firstSlot = epoch * 32
		// What proposers sign in this epoch on mainnet. There's a real signature in the router's tests.
		randaoRoot = "0x321b1fd16ffd6a0e08be1ea3cfcda97d6792c7f05a481c78c41636805929589e"
	)

	var requests []uint64
	failing := false
	fork := byte(1)
	pubkey := func(slot uint64) phase0.BLSPubKey {
		return phase0.BLSPubKey{fork, byte(slot)}
	}

	s := httptest.NewServer(&mockHandler{
		t: t,
		proposers: func(w http.ResponseWriter, r *http.Request) {
			epoch, err := strconv.ParseUint(path.Base(r.URL.Path), 10, 64)
			if err != nil {
				t.Error(err)
			}
			requests = append(requests, epoch)
			if failing {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			duties := make([]string, 0, 32)
			for slot := epoch * 32; slot < (epoch+1)*32; slot++ {
				duties = append(duties, fmt.Sprintf(`{"pubkey":"%#x","validator_index":"1","slot":"%d"}`, pubkey(slot), slot))
			}
			_, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(duties, ","))
		},
	})
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	ccl := cct.ccl
	if err := ccl.Init(cct.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ccl.Deinit)
	if ccl.GetProposer(ccl.CurrentSlot()) == nil {
		t.Fatal("expected Init to get the proposers")
	}
	// Those are for today. Start afresh, so that the result doesn't depend on when the test runs.
	clear(ccl.proposers)

	// update moves the clock to a slot, and checks which epochs get requested
	update := func(slot uint64, expected ...uint64) {
		t.Helper()
		requests = nil
		ccl.genesisTime = time.Now().Add(-time.Duration(slot)*ccl.slotDuration - time.Second)
		if got := ccl.CurrentSlot(); uint64(got) != slot {
			t.Fatal("unexpected slot", got, slot)
		}
		ccl.updateProposers(cct.ctx)
		if !slices.Equal(requests, expected) {
			t.Fatal("unexpected requests", requests, expected)
		}
	}
	check := func(slot uint64, known bool) {
		t.Helper()
		proposer := ccl.GetProposer(phase0.Slot(slot))
		if (proposer != nil) != known || known && proposer.Pubkey != pubkey(slot) {
			t.Fatal("unexpected proposer", slot, proposer)
		}
	}

	update(firstSlot, epoch)
	check(firstSlot-1, false)
	check(firstSlot, true)
	check(firstSlot+31, true)
	check(firstSlot+32, false)
	if root := fmt.Sprintf("%#x", ccl.GetProposer(firstSlot).RandaoRoot); root != randaoRoot {
		t.Fatal("unexpected root", root)
	}

	// The next epoch only gets requested once, just before it starts
	update(firstSlot+27, epoch)
	failing = true
	update(firstSlot+28, epoch, epoch+1)
	check(firstSlot+31, true)
	check(firstSlot+32, false)
	failing = false
	update(firstSlot+29, epoch, epoch+1)
	check(firstSlot+31, true)
	check(firstSlot+32, true)
	update(firstSlot+30, epoch)
	if ccl.GetProposer(firstSlot).RandaoRoot == ccl.GetProposer(firstSlot+32).RandaoRoot {
		t.Fatal("expected a different root in the next epoch")
	}

	// Once it has started, it's updated every slot
	fork = 2
	update(firstSlot+32, epoch+1)
	check(firstSlot+31, false)
	check(firstSlot+32, true)
}

func TestCurrentSlotBeforeGenesis(t *testing.T) {
	ccl := &CachingConsensusLayer{genesisTime: time.Now().Add(time.Hour), slotDuration: 12 * time.Second}
	if slot := ccl.CurrentSlot(); slot != 0 {
		t.Fatal("unexpected slot", slot)
	}
}

// initWithSpec connects to a BN whose spec has something replaced. If the BN has another handler, it's for committees.
func initWithSpec(t *testing.T, old, new string, mock *mockHandler) *CachingConsensusLayer {
	mock.t = t
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/eth/v1/config/spec" {
			mock.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, strings.Replace(mainnetConfigSpec, old, new, 1))
	}))
	t.Cleanup(s.Close)

	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	cct := setup(t, u)
	cct.ccl.needCommittees = mock.h != nil
	if err := cct.ccl.Init(cct.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cct.ccl.Deinit)
	return cct.ccl
}

func TestProposersUpdatedEverySlot(t *testing.T) {
	requests := make(chan struct{}, 100)
	initWithSpec(t, `"SECONDS_PER_SLOT":"12"`, `"SECONDS_PER_SLOT":"1"`, &mockHandler{proposers: func(w http.ResponseWriter, _ *http.Request) {
		requests <- struct{}{}
		_, _ = fmt.Fprintln(w, `{"data":[]}`)
	}})

	// Skip the ones from Init
	for len(requests) > 0 {
		<-requests
	}
	select {
	case <-requests:
	case <-time.After(10 * time.Second):
		t.Fatal("expected the proposers to be updated")
	}
}

func TestDefaultSlotDuration(t *testing.T) {
	ccl := initWithSpec(t, "SECONDS_PER_SLOT", "SOMETHING_ELSE", &mockHandler{})
	if ccl.slotDuration != 12*time.Second {
		t.Fatal("unexpected slot duration", ccl.slotDuration)
	}
}

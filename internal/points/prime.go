package points

import (
	"sync"
	"time"

	"github.com/miwi/twitchpoint/internal/twitch"
)

// Prime sub credit, display only. See twitch.GetPrimeStatus. (local)
//
// One request per refresh, every primeRefreshEvery balance ticks (15 min),
// plus one at startup. Spending the credit is left to the viewer on purpose.

const primeRefreshEvery = 3 // balance ticks (5 min each)

type primeState struct {
	mu     sync.RWMutex
	status *twitch.PrimeStatus // nil until the first successful read
	at     time.Time
	ticks  int
}

// PrimeStatus returns the last read and when it was taken; nil if none yet.
func (s *Service) PrimeStatus() (*twitch.PrimeStatus, time.Time) {
	s.prime.mu.RLock()
	defer s.prime.mu.RUnlock()
	if s.prime.status == nil {
		return nil, time.Time{}
	}
	cp := *s.prime.status
	return &cp, s.prime.at
}

// primeTick is called on every balance tick and refreshes when due.
func (s *Service) primeTick() {
	s.prime.mu.Lock()
	s.prime.ticks++
	due := s.prime.ticks%primeRefreshEvery == 0
	s.prime.mu.Unlock()
	if due {
		s.RefreshPrime()
	}
}

// RefreshPrime reads the Prime state, asking about watched channels first
// (they are live and real streamers), then the rest. It logs only when
// availability flips, so the log shows exactly when the credit came back.
func (s *Service) RefreshPrime() {
	var watching, rest []string
	for _, ch := range s.channels.States() {
		snap := ch.Snapshot()
		if snap.ChannelID == "" {
			continue
		}
		if snap.IsWatching {
			watching = append(watching, snap.ChannelID)
		} else {
			rest = append(rest, snap.ChannelID)
		}
	}
	if len(watching)+len(rest) == 0 {
		// Nothing to ask canPrimeSubscribe about: the credit state is
		// unknown, so don't keep showing an older answer.
		s.prime.mu.Lock()
		s.prime.status = nil
		s.prime.at = time.Time{}
		s.prime.mu.Unlock()
		return
	}
	st, err := s.gql.GetPrimeStatus(append(watching, rest...))
	if err != nil {
		s.debugLog("prime status refresh failed: %v", err)
		return
	}

	s.prime.mu.Lock()
	prev := s.prime.status
	s.prime.status = &st
	s.prime.at = time.Now()
	s.prime.mu.Unlock()

	switch {
	case !st.HasPrime && (prev == nil || prev.HasPrime):
		s.debugLog("Prime: account has no Prime (or Twitch did not say)")
	case st.Available && (prev == nil || !prev.Available):
		s.log("Prime sub credit is available")
	case !st.Available && st.HasPrime && (prev == nil || prev.Available):
		if st.RenewsAt.IsZero() {
			s.log("Prime sub credit is used")
		} else {
			s.log("Prime sub credit is used, comes back %s", st.RenewsAt.Local().Format("Jan 2 15:04"))
		}
	}
}

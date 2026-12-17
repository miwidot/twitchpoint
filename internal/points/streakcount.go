package points

import (
	"time"

	"github.com/miwi/twitchpoint/internal/channels"
)

// Watch-streak COUNT, for display only.
//
// The hunt in rotation.go keeps streaks alive; it never needed the number.
// This reads the number from Twitch's RewardList query (see
// twitch.GetWatchStreak for why that source, and its caveats) so the
// dashboard and the Stream Deck can show it.
//
// The count can only change when a WATCH_STREAK bonus lands (goes up) or
// when a broadcast is missed (drops to 0), so it is cheap to keep fresh: a
// re-read every streakCountMaxAge per channel, plus one shortly after each
// bonus. With ~40 channels that is well under two requests a minute.

const (
	streakCountMaxAge = 30 * time.Minute

	// streakCountStaleAfter is how long a known count survives failed
	// re-reads (e.g. Twitch rotated the RewardList hash) before it is
	// dropped to "unknown", so an expired streak isn't shown forever.
	streakCountStaleAfter = 2 * time.Hour

	// streakCountAfterBonus is how long to wait after a WATCH_STREAK
	// PubSub event before re-reading, so Twitch's side has caught up.
	streakCountAfterBonus = 30 * time.Second
)

// needsStreakCount reports whether a channel's count is due a re-read.
func needsStreakCount(snap channels.Snapshot, now time.Time) bool {
	if snap.ChannelID == "" {
		return false
	}
	if snap.StreakCountAt.IsZero() || now.Sub(snap.StreakCountAt) >= streakCountMaxAge {
		return true
	}
	// A bonus arrived after the last read: the count has moved.
	return snap.StreakClaimedAt.After(snap.StreakCountAt)
}

// refreshStreakCount fetches and stores one channel's count. It logs to
// the main log only when the number changes, which doubles as the record
// to check against twitch.tv.
func (s *Service) refreshStreakCount(ch *channels.State) error {
	before := ch.Snapshot()
	ws, err := s.gql.GetWatchStreak(before.ChannelID)
	if err != nil {
		if before.StreakCountKnown && time.Since(before.StreakCountAt) >= streakCountStaleAfter {
			ch.ExpireStreakCount(before.StreakCountAt)
		}
		return err
	}
	ch.SetStreakCount(ws.Count, ws.Known)
	if ws.Known && (!before.StreakCountKnown || before.StreakCount != ws.Count) {
		s.log("Watch streak on %s: %d", before.DisplayName, ws.Count)
	}
	return nil
}

// RefreshStreakCountSoon re-reads one channel's count after a bonus.
// Called from the farmer's WATCH_STREAK handler.
func (s *Service) RefreshStreakCountSoon(ch *channels.State) {
	go func() {
		time.Sleep(streakCountAfterBonus)
		if err := s.refreshStreakCount(ch); err != nil {
			s.debugLog("streak count refresh failed for %s: %v", ch.Snapshot().Login, err)
		}
	}()
}

// RefreshStreakCounts re-reads every channel that is due. Failures are
// summarised once per pass, like the balance refresh, because they nearly
// always share one cause (here most likely Twitch rotating the hash).
func (s *Service) RefreshStreakCounts() {
	var failed, tried int
	var lastErr error
	for _, ch := range s.channels.States() {
		if !needsStreakCount(ch.Snapshot(), time.Now()) {
			continue
		}
		tried++
		if err := s.refreshStreakCount(ch); err != nil {
			failed++
			lastErr = err
			s.debugLog("streak count refresh failed for %s: %v", ch.Snapshot().Login, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if failed > 0 {
		s.log("Watch streak refresh: %d of %d channels failed, last error: %v", failed, tried, lastErr)
	}
}

package drops

import (
	"sync"
	"time"

	"github.com/miwi/twitchpoint/internal/twitch"
)

// StallCooldownDuration is how long a channel is excluded from the pool
// after Twitch failed to credit drop progress for that channel for one
// cycle. 30 min ≈ 6 cycles — long enough that we exhaust other candidates
// before retrying, short enough to recover from temporary Twitch hiccups.
const StallCooldownDuration = 30 * time.Minute

// StallMinObservation is the minimum time a pick must have been watched
// before Apply may call it stalled. ProcessDrops also runs between the regular
// 15-minute cycles: after a drop was completed or claimed, when a stream
// goes offline, after a toggle in the UI. Without this window such a run
// compares progress over a few seconds and sends a perfectly healthy
// channel into a 30-minute cooldown. A younger pick keeps its baseline,
// so the window is not restarted by the extra run.
const StallMinObservation = 10 * time.Minute

// CooldownReason explains why a channel is currently in cooldown. It
// matters because the stall-recovery path clears cooldowns when a channel
// credits new minutes — but that recovery must NOT clear cooldowns set
// deliberately by other paths (game change, ID mismatch) that have their
// own expiry.
type CooldownReason int

const (
	// CooldownStall is set when Apply() detects no minutes credited in
	// the previous cycle. Clearable on later credit.
	CooldownStall CooldownReason = iota
	// CooldownManual is set deliberately by callers (game change,
	// id-mismatch). NOT clearable by credit recovery — only the timeout
	// removes it.
	CooldownManual
)

type cooldownEntry struct {
	expires time.Time
	reason  CooldownReason
}

// StallTracker tracks Twitch's drop-credit reliability per channel.
// It snapshots the picked channel/campaign/progress at the end of each
// inventory cycle, then compares the next cycle's progress to that
// baseline. If progress did not advance, the channel goes into stall
// cooldown so the selector skips it. It also accepts manual cooldowns
// from game-change and id-mismatch paths that must NOT be cleared by
// credit recovery.
//
// All methods are safe for concurrent use; the tracker owns its own
// mutex and never reaches into Farmer state.
type StallTracker struct {
	mu       sync.Mutex
	cooldown map[string]cooldownEntry
	log      func(string, ...interface{})

	// Baseline for the next Apply() comparison.
	lastPickChannelID  string
	lastPickCampaignID string
	lastPickDropID     string // drop lastPickProgress belongs to; "" = none was open
	lastPickProgress   int
	lastPickAt         time.Time
	// deferred is set when Apply skipped a too-young pick; the next
	// SnapshotPick of the same channel+campaign then keeps the baseline.
	deferred bool
}

// NewStallTracker constructs a StallTracker. log may be nil; if non-nil
// it receives the "no credit on X" line whenever Apply records a stall.
func NewStallTracker(log func(string, ...interface{})) *StallTracker {
	return &StallTracker{
		cooldown: make(map[string]cooldownEntry),
		log:      log,
	}
}

// SnapshotPick records the picked channel's primary-campaign progress
// so the next Apply() can compare. Pass nil pick to clear the baseline.
func (s *StallTracker) SnapshotPick(pick *PoolEntry, campaigns []twitch.DropCampaign) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pick == nil || len(pick.Campaigns) == 0 {
		s.lastPickChannelID = ""
		s.lastPickCampaignID = ""
		s.lastPickDropID = ""
		s.lastPickProgress = 0
		s.deferred = false
		return
	}
	primaryCampID := pick.Campaigns[0].ID
	if s.deferred && pick.ChannelID == s.lastPickChannelID && primaryCampID == s.lastPickCampaignID {
		// Apply skipped this pick as too young: keep its baseline and start
		// time so the observation window keeps running.
		return
	}
	s.deferred = false
	dropID, progress := "", 0
	for _, c := range campaigns {
		if c.ID != primaryCampID {
			continue
		}
		for _, d := range c.Drops {
			// Skip claimed AND complete-but-unclaimed drops: the latter
			// (auto_claim off) never move again, and measuring them made
			// every pick of a multi-tier campaign look stalled while the
			// next tier was being credited.
			if d.RequiredMinutesWatched <= 0 || d.IsClaimed || d.IsComplete() {
				continue
			}
			dropID, progress = d.ID, d.CurrentMinutesWatched
			break
		}
		break
	}
	s.lastPickChannelID = pick.ChannelID
	s.lastPickCampaignID = primaryCampID
	s.lastPickDropID = dropID
	s.lastPickProgress = progress
	s.lastPickAt = time.Now()
}

// Apply compares the snapshot against the new inventory. If the
// previously snapshotted pick's progress did not advance, the channel
// gets a stall-reason cooldown. If progress advanced, or the snapshotted
// drop was finished, ONLY the stall-reason cooldown is cleared — manual
// cooldowns are preserved.
func (s *StallTracker) Apply(campaigns []twitch.DropCampaign) {
	s.mu.Lock()
	defer s.mu.Unlock()

	prevChID := s.lastPickChannelID
	prevCampID := s.lastPickCampaignID
	prevProgress := s.lastPickProgress
	if prevChID == "" || prevCampID == "" {
		return // no previous pick to evaluate
	}
	s.deferred = false

	// Find the drop the baseline was taken from, by ID: tiers can count from
	// zero, so the next open one must not be measured against its minutes.
	var tracked *twitch.TimeBasedDrop
	for _, c := range campaigns {
		if c.ID != prevCampID {
			continue
		}
		for i := range c.Drops {
			if c.Drops[i].ID == s.lastPickDropID {
				tracked = &c.Drops[i]
				break
			}
		}
		break
	}

	if tracked == nil {
		// Campaign or drop disappeared from inventory, or no drop was open
		// at the snapshot. Either way, no stall to record.
		return
	}

	currentProgress := tracked.CurrentMinutesWatched
	if tracked.IsClaimed || tracked.IsComplete() || currentProgress > prevProgress {
		// Twitch credited at least one minute — channel is healthy.
		// Clear ONLY a stall-reason cooldown. Manual cooldowns
		// (game-change, id-mismatch) must run their own timer so
		// user-deliberate skips aren't undone by a single credited
		// minute.
		if cd, ok := s.cooldown[prevChID]; ok && cd.reason == CooldownStall {
			delete(s.cooldown, prevChID)
		}
		return
	}

	if age := time.Since(s.lastPickAt); age < StallMinObservation {
		// Too short to call it a stall. Keep the baseline; a later cycle
		// decides.
		s.deferred = true
		if s.log != nil {
			s.log("[Drops/Pool] stall check on %s deferred — pick only %v old (min %v)",
				prevChID, age.Round(time.Second), StallMinObservation)
		}
		return
	}

	// No credit since last cycle — record a stall-reason cooldown.
	s.cooldown[prevChID] = cooldownEntry{
		expires: time.Now().Add(StallCooldownDuration),
		reason:  CooldownStall,
	}
	if s.log != nil {
		s.log("[Drops/Pool] no credit on %s (progress stuck at %d/%d) — %v cooldown",
			prevChID, currentProgress, prevProgress, StallCooldownDuration)
	}
}

// SetManual records a manual-reason cooldown that won't be auto-cleared
// by progress recovery — only the timeout removes it. Used by callers
// that deliberately want a channel skipped (game change, id mismatch).
func (s *StallTracker) SetManual(channelID string, dur time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cooldown[channelID] = cooldownEntry{
		expires: time.Now().Add(dur),
		reason:  CooldownManual,
	}
}

// ActiveSkipSet returns the set of channelIDs currently in cooldown.
// Expired entries are pruned from the underlying map as a side effect.
func (s *StallTracker) ActiveSkipSet() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	skip := make(map[string]bool, len(s.cooldown))
	now := time.Now()
	for chID, cd := range s.cooldown {
		if now.Before(cd.expires) {
			skip[chID] = true
		} else {
			delete(s.cooldown, chID)
		}
	}
	return skip
}

// LastPickCampaignID returns the campaign ID of the most recently
// snapshotted pick (or "" if none). Used by callers that need to know
// which campaign the picked channel was supposed to serve — e.g., the
// game-change handler looks up the expected game from this campaign's
// cached metadata, and the progress poller uses it to scope its GQL
// query.
func (s *StallTracker) LastPickCampaignID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastPickCampaignID
}

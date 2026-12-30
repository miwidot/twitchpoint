package drops

import (
	"testing"
	"time"

	"github.com/miwi/twitchpoint/internal/twitch"
)

func makeCampaign(id string, dropID string, current, required int, claimed bool) twitch.DropCampaign {
	return twitch.DropCampaign{
		ID: id,
		Drops: []twitch.TimeBasedDrop{{
			ID:                     dropID,
			RequiredMinutesWatched: required,
			CurrentMinutesWatched:  current,
			IsClaimed:              claimed,
		}},
	}
}

func TestStallTracker_NoBaseline_NoCooldown(t *testing.T) {
	s := NewStallTracker(nil)
	s.Apply([]twitch.DropCampaign{makeCampaign("c1", "d1", 5, 60, false)})
	if got := s.ActiveSkipSet(); len(got) != 0 {
		t.Errorf("Apply with no baseline left %d cooldowns, want 0", len(got))
	}
}

func TestStallTracker_ProgressAdvanced_NoCooldown(t *testing.T) {
	s := NewStallTracker(nil)
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}
	s.SnapshotPick(pick, []twitch.DropCampaign{makeCampaign("c1", "d1", 5, 60, false)})
	aged(s)
	// Next cycle: progress went 5 → 7
	s.Apply([]twitch.DropCampaign{makeCampaign("c1", "d1", 7, 60, false)})
	if _, in := s.ActiveSkipSet()["ch1"]; in {
		t.Error("ch1 was put in cooldown despite progress advancing")
	}
}

func TestStallTracker_ProgressStalled_AddsCooldown(t *testing.T) {
	s := NewStallTracker(nil)
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}
	s.SnapshotPick(pick, []twitch.DropCampaign{makeCampaign("c1", "d1", 5, 60, false)})
	aged(s)
	// Next cycle: still 5
	s.Apply([]twitch.DropCampaign{makeCampaign("c1", "d1", 5, 60, false)})
	if _, in := s.ActiveSkipSet()["ch1"]; !in {
		t.Error("ch1 not put in cooldown after no-progress cycle")
	}
}

func TestStallTracker_StallClearedOnLaterProgress(t *testing.T) {
	s := NewStallTracker(nil)
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}
	// Cycle 1: stalls
	s.SnapshotPick(pick, []twitch.DropCampaign{makeCampaign("c1", "d1", 5, 60, false)})
	aged(s)
	s.Apply([]twitch.DropCampaign{makeCampaign("c1", "d1", 5, 60, false)})
	// Cycle 2: same pick now credits a minute
	s.SnapshotPick(pick, []twitch.DropCampaign{makeCampaign("c1", "d1", 5, 60, false)})
	aged(s)
	s.Apply([]twitch.DropCampaign{makeCampaign("c1", "d1", 6, 60, false)})
	if _, in := s.ActiveSkipSet()["ch1"]; in {
		t.Error("stall cooldown not cleared after credit recovery")
	}
}

func TestStallTracker_ManualSurvivesProgressRecovery(t *testing.T) {
	s := NewStallTracker(nil)
	// Set a manual cooldown directly (game change scenario).
	s.SetManual("ch1", 30*time.Minute)
	// Now snapshot + credit recovery — manual must survive.
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}
	s.SnapshotPick(pick, []twitch.DropCampaign{makeCampaign("c1", "d1", 5, 60, false)})
	aged(s)
	s.Apply([]twitch.DropCampaign{makeCampaign("c1", "d1", 6, 60, false)})
	if _, in := s.ActiveSkipSet()["ch1"]; !in {
		t.Error("manual cooldown was cleared by Apply credit recovery — must persist until timeout")
	}
}

func TestStallTracker_ActiveSkipSet_PrunesExpired(t *testing.T) {
	s := NewStallTracker(nil)
	// Force-insert an already-expired manual cooldown.
	s.SetManual("ch1", -time.Minute) // negative duration → already expired
	if _, in := s.ActiveSkipSet()["ch1"]; in {
		t.Error("expired entry was returned by ActiveSkipSet")
	}
	// Verify it was actually pruned (not just filtered): SetManual then
	// ActiveSkipSet should now show it newly inserted.
	s.SetManual("ch2", 10*time.Minute)
	got := s.ActiveSkipSet()
	if _, in := got["ch1"]; in {
		t.Error("ch1 still present after pruning")
	}
	if _, in := got["ch2"]; !in {
		t.Error("ch2 missing after Set/Skip roundtrip")
	}
}

func TestStallTracker_LastPickCampaignID(t *testing.T) {
	s := NewStallTracker(nil)
	if got := s.LastPickCampaignID(); got != "" {
		t.Errorf("empty tracker LastPickCampaignID = %q, want \"\"", got)
	}
	s.SnapshotPick(
		&PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "camp-42"}}},
		[]twitch.DropCampaign{makeCampaign("camp-42", "d1", 0, 60, false)},
	)
	if got := s.LastPickCampaignID(); got != "camp-42" {
		t.Errorf("LastPickCampaignID = %q, want camp-42", got)
	}
	s.SnapshotPick(nil, nil) // clear
	if got := s.LastPickCampaignID(); got != "" {
		t.Errorf("after clear LastPickCampaignID = %q, want \"\"", got)
	}
}

func TestStallTracker_CompleteUnclaimedTierIsSkipped(t *testing.T) {
	// Multi-tier campaign: tier 1 complete but not claimed (auto_claim
	// off), tier 2 still being credited. The tracker must measure tier 2.
	camp := func(tier2 int) []twitch.DropCampaign {
		return []twitch.DropCampaign{{
			ID: "c1",
			Drops: []twitch.TimeBasedDrop{
				{ID: "d1", RequiredMinutesWatched: 60, CurrentMinutesWatched: 60, DropInstanceID: "x"},
				{ID: "d2", RequiredMinutesWatched: 120, CurrentMinutesWatched: tier2},
			},
		}}
	}
	s := NewStallTracker(nil)
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}
	s.SnapshotPick(pick, camp(74))
	aged(s)
	s.Apply(camp(77))
	if _, in := s.ActiveSkipSet()["ch1"]; in {
		t.Fatal("tier 2 advanced; the complete unclaimed tier 1 must not count as a stall")
	}
	if s.lastPickProgress != 74 {
		t.Fatalf("baseline must come from tier 2, got %d", s.lastPickProgress)
	}
}

// aged moves the snapshot time back past StallMinObservation, standing in
// for the regular 15-minute cycle between SnapshotPick and Apply.
func aged(s *StallTracker) {
	s.lastPickAt = s.lastPickAt.Add(-StallMinObservation - time.Minute)
}

func TestStallTracker_YoungPickIsDeferred_BaselineKept(t *testing.T) {
	s := NewStallTracker(nil)
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}
	stuck := []twitch.DropCampaign{makeCampaign("c1", "d1", 100, 120, false)}
	s.SnapshotPick(pick, stuck)
	// An extra run seconds later: no credit yet, but far too early to judge.
	s.Apply(stuck)
	if _, in := s.ActiveSkipSet()["ch1"]; in {
		t.Fatal("a pick younger than StallMinObservation must not be put in cooldown")
	}
	// The same pick is snapshotted again after that run: baseline must survive.
	s.SnapshotPick(pick, stuck)
	if s.lastPickProgress != 100 || !s.deferred {
		t.Fatalf("baseline must be kept while deferred: progress=%d deferred=%t", s.lastPickProgress, s.deferred)
	}
	// Regular cycle after the window: a real stall is still detected.
	aged(s)
	s.Apply(stuck)
	if _, in := s.ActiveSkipSet()["ch1"]; !in {
		t.Fatal("a pick that stalled over the full window must be put in cooldown")
	}
}

// Seen live: tier 4 was claimed and the channel re-picked at 240 minutes.
// Twitch still reported the full tier a minute later, which triggered another
// run. No new minute yet, so the only eligible channel got a 30m cooldown.
func TestStallTracker_ExtraRunAfterClaim_NoCooldown(t *testing.T) {
	camp := func(min int) []twitch.DropCampaign {
		return []twitch.DropCampaign{{ID: "c1", Drops: []twitch.TimeBasedDrop{
			{ID: "t4", CurrentMinutesWatched: 240, RequiredMinutesWatched: 240, IsClaimed: true},
			{ID: "t5", CurrentMinutesWatched: min, RequiredMinutesWatched: 300},
		}}}
	}
	s := NewStallTracker(nil)
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}
	s.SnapshotPick(pick, camp(240))
	s.Apply(camp(240))
	if _, in := s.ActiveSkipSet()["ch1"]; in {
		t.Fatal("a run right after the claim must not put the channel in cooldown")
	}
	s.SnapshotPick(pick, camp(240))
	aged(s)
	s.Apply(camp(254))
	if _, in := s.ActiveSkipSet()["ch1"]; in {
		t.Fatal("tier 5 was credited, no cooldown expected")
	}
}

func TestStallTracker_DeferredThenOtherPick_StartsFresh(t *testing.T) {
	s := NewStallTracker(nil)
	a := &PoolEntry{ChannelID: "a", Campaigns: []CampaignRef{{ID: "c1"}}}
	b := &PoolEntry{ChannelID: "b", Campaigns: []CampaignRef{{ID: "c2"}}}
	cs := []twitch.DropCampaign{makeCampaign("c1", "d1", 5, 60, false), makeCampaign("c2", "d2", 7, 60, false)}
	s.SnapshotPick(a, cs)
	s.Apply(cs) // deferred
	s.SnapshotPick(b, cs)
	if s.lastPickChannelID != "b" || s.lastPickProgress != 7 || s.deferred {
		t.Fatalf("a different pick must replace the baseline: %+v", s)
	}
}

// twoTier builds a campaign with tier1 (240 min) and tier2 (480 min).
func twoTier(cur1 int, claimed1 bool, cur2 int) []twitch.DropCampaign {
	return []twitch.DropCampaign{{
		ID: "c1",
		Drops: []twitch.TimeBasedDrop{
			{ID: "t1", RequiredMinutesWatched: 240, CurrentMinutesWatched: cur1, IsClaimed: claimed1},
			{ID: "t2", RequiredMinutesWatched: 480, CurrentMinutesWatched: cur2},
		},
	}}
}

// Tiers can count from zero. A baseline that is kept across a tier change must
// not be compared with the next tier (case from the review of #40).
func TestStallTracker_DeferredAcrossTierBoundary(t *testing.T) {
	s := NewStallTracker(func(f string, a ...interface{}) { t.Logf(f, a...) })
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}

	// 1. Regular cycle: tier1 nearly full, baseline 239.
	s.SnapshotPick(pick, twoTier(239, false, 0))

	// 2. Tier1 fills and is claimed -> extra run seconds later.
	s.Apply(twoTier(240, true, 0))
	if _, in := s.ActiveSkipSet()["ch1"]; in {
		t.Fatal("extra run put a healthy channel in cooldown")
	}
	// 3. Same channel+campaign picked again.
	s.SnapshotPick(pick, twoTier(240, true, 0))

	// 4. A full cycle later tier2 has credited 12 minutes. Healthy channel.
	aged(s)
	s.Apply(twoTier(240, true, 12))
	if _, in := s.ActiveSkipSet()["ch1"]; in {
		t.Fatalf("FALSE STALL: tier2 credited 12 min, baseline was %d", s.lastPickProgress)
	}
}

// The same without any extra run: tier1 is finished between two regular cycles.
func TestStallTracker_TierFinishedBetweenRegularCycles_NoCooldown(t *testing.T) {
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}
	for name, claimed := range map[string]bool{"claimed": true, "complete, not claimed": false} {
		s := NewStallTracker(nil)
		s.SnapshotPick(pick, twoTier(235, false, 0))
		aged(s)
		s.Apply(twoTier(240, claimed, 10))
		if _, in := s.ActiveSkipSet()["ch1"]; in {
			t.Errorf("tier1 %s: finishing it is credit, no cooldown expected", name)
		}
	}
}

// A tier change must not hide a real stall of the next tier.
func TestStallTracker_StallAfterTierChangeIsDetected(t *testing.T) {
	s := NewStallTracker(nil)
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}
	s.SnapshotPick(pick, twoTier(239, false, 0))
	s.Apply(twoTier(240, true, 0))
	s.SnapshotPick(pick, twoTier(240, true, 0))
	aged(s)
	s.Apply(twoTier(240, true, 0))
	if _, in := s.ActiveSkipSet()["ch1"]; !in {
		t.Fatal("tier2 credited nothing over the full window, cooldown expected")
	}
}

// Credit needs no waiting time: only the "no credit" verdict is deferred, so
// a young pick that was credited starts over with a fresh baseline.
func TestStallTracker_YoungPickWithCredit_IsNotDeferred(t *testing.T) {
	s := NewStallTracker(nil)
	pick := &PoolEntry{ChannelID: "ch1", Campaigns: []CampaignRef{{ID: "c1"}}}
	s.SnapshotPick(pick, twoTier(100, false, 0))
	s.Apply(twoTier(103, false, 0))
	s.SnapshotPick(pick, twoTier(103, false, 0))
	if s.deferred || s.lastPickProgress != 103 {
		t.Fatalf("want a fresh baseline of 103, got progress=%d deferred=%t", s.lastPickProgress, s.deferred)
	}
}

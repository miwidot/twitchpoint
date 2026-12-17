package drops

import (
	"testing"
	"time"

	"github.com/miwi/twitchpoint/internal/twitch"
)

func TestCampaignOutlookParallelDrops(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	c := twitch.DropCampaign{
		ID:    "c1",
		EndAt: now.Add(48 * time.Hour),
		Drops: []twitch.TimeBasedDrop{
			{ID: "d1", Name: "One", RequiredMinutesWatched: 60, CurrentMinutesWatched: 60, IsClaimed: true},
			{ID: "d2", Name: "Two", RequiredMinutesWatched: 120, CurrentMinutesWatched: 56},
			{ID: "d3", Name: "Three", RequiredMinutesWatched: 240, CurrentMinutesWatched: 56},
			{ID: "sub", Name: "Sub", RequiredMinutesWatched: 0, RequiredSubs: 1},
		},
	}
	o := CampaignOutlook(c, "", 0, now)
	if o.Position != 2 || o.Total != 3 || o.Claimed != 1 {
		t.Fatalf("position = %d/%d claimed %d, want 2/3 claimed 1", o.Position, o.Total, o.Claimed)
	}
	if o.Current == nil || o.Current.ID != "d2" || o.Current.Progress != 56 {
		t.Fatalf("current = %+v, want d2 at 56", o.Current)
	}
	if o.Next == nil || o.Next.ID != "d3" {
		t.Fatalf("next = %+v, want d3", o.Next)
	}
	// Parallel accrual: remaining is the longest gap (240-56), not the sum.
	if o.RemainingMinutes != 184 {
		t.Fatalf("remaining = %d, want 184", o.RemainingMinutes)
	}
	if o.FinishesAfterCampaignEnd {
		t.Fatal("should finish before campaign end")
	}
}

func TestCampaignOutlookPreconditionChain(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	c := twitch.DropCampaign{
		ID:    "c2",
		EndAt: now.Add(2 * time.Hour),
		Drops: []twitch.TimeBasedDrop{
			{ID: "a", RequiredMinutesWatched: 60, CurrentMinutesWatched: 30},
			{ID: "b", RequiredMinutesWatched: 60, PreconditionDrops: []string{"a"}},
			{ID: "c", RequiredMinutesWatched: 60, PreconditionDrops: []string{"b"}},
		},
	}
	o := CampaignOutlook(c, "a", 40, now) // websocket says 40, inventory 30
	if o.Current == nil || o.Current.ID != "a" || o.Current.Progress != 40 {
		t.Fatalf("current = %+v, want a at 40", o.Current)
	}
	if o.Next == nil || o.Next.ID != "b" || o.Next.Progress != 0 {
		t.Fatalf("next = %+v, want b at 0 (gated drops don't get the live delta)", o.Next)
	}
	// Sequential: 20 + 60 + 60.
	if o.RemainingMinutes != 140 {
		t.Fatalf("remaining = %d, want 140", o.RemainingMinutes)
	}
	if !o.FinishesAfterCampaignEnd {
		t.Fatal("140 min of watching overruns a campaign ending in 120 min")
	}
}

func TestCampaignOutlookUnreachableAndDone(t *testing.T) {
	now := time.Now()
	c := twitch.DropCampaign{
		Drops: []twitch.TimeBasedDrop{
			{ID: "s", RequiredMinutesWatched: 30, RequiredSubs: 1},
			{ID: "x", RequiredMinutesWatched: 30, PreconditionDrops: []string{"s"}},
			{ID: "old", RequiredMinutesWatched: 30, EndAt: now.Add(-time.Hour)},
		},
	}
	o := CampaignOutlook(c, "", 0, now)
	if o.Current != nil || o.RemainingMinutes != 0 || o.Unreachable != 3 {
		t.Fatalf("got %+v, want nothing reachable and 3 unreachable", o)
	}

	done := twitch.DropCampaign{Drops: []twitch.TimeBasedDrop{
		{ID: "a", RequiredMinutesWatched: 30, CurrentMinutesWatched: 30, IsClaimed: true},
	}}
	o = CampaignOutlook(done, "", 0, now)
	if o.Position != 1 || o.Total != 1 || o.Current != nil {
		t.Fatalf("finished campaign: got %+v", o)
	}
}

// auto_claim off: tier 1 is complete but unclaimed and tier 2 is being
// credited. The deck must show tier 2, not tier 1 stuck at 100%.
func TestCampaignOutlookCompleteUnclaimedTier(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	c := twitch.DropCampaign{
		ID:    "c4",
		EndAt: now.Add(48 * time.Hour),
		Drops: []twitch.TimeBasedDrop{
			{ID: "t1", RequiredMinutesWatched: 60, CurrentMinutesWatched: 60, DropInstanceID: "x"},
			{ID: "t2", RequiredMinutesWatched: 120, CurrentMinutesWatched: 77, PreconditionDrops: []string{"t1"}},
		},
	}
	for _, live := range []string{"", "t1"} {
		o := CampaignOutlook(c, live, 60, now)
		if o.Current == nil || o.Current.ID != "t2" || o.Current.Progress != 77 {
			t.Fatalf("live=%q current = %+v, want t2 at 77", live, o.Current)
		}
		if o.Position != 2 || o.Claimed != 0 {
			t.Fatalf("live=%q position = %d claimed %d, want 2 and 0", live, o.Position, o.Claimed)
		}
		if o.RemainingMinutes != 43 {
			t.Fatalf("live=%q remaining = %d, want 43", live, o.RemainingMinutes)
		}
	}
	// Live progress on t2 is applied now that t1 no longer gates it.
	if o := CampaignOutlook(c, "t2", 80, now); o.Current.Progress != 80 || o.RemainingMinutes != 40 {
		t.Fatalf("live t2 = %+v remaining %d, want 80 and 40", o.Current, o.RemainingMinutes)
	}
}

// A live update that completes a drop moves Position and Current together.
func TestCampaignOutlookLiveCompletionAdvancesPosition(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	c := twitch.DropCampaign{
		ID: "c",
		Drops: []twitch.TimeBasedDrop{
			{ID: "a", RequiredMinutesWatched: 30, CurrentMinutesWatched: 29},
			{ID: "b", RequiredMinutesWatched: 60, CurrentMinutesWatched: 0, PreconditionDrops: []string{"a"}},
		},
	}
	o := CampaignOutlook(c, "a", 30, now)
	if o.Current == nil || o.Current.ID != "b" {
		t.Fatalf("current = %+v, want b", o.Current)
	}
	if o.Position != 2 || o.Total != 2 || o.Claimed != 0 {
		t.Fatalf("position = %d/%d claimed %d, want 2/2 claimed 0", o.Position, o.Total, o.Claimed)
	}
}

// A complete-but-unclaimed precondition whose window closed doesn't make
// its dependents unreachable.
func TestCampaignOutlookCompletePreconditionAfterWindow(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	c := twitch.DropCampaign{
		ID:    "c",
		EndAt: now.Add(48 * time.Hour),
		Drops: []twitch.TimeBasedDrop{
			{ID: "a", RequiredMinutesWatched: 60, CurrentMinutesWatched: 60, EndAt: now.Add(-time.Hour)},
			{ID: "b", RequiredMinutesWatched: 60, CurrentMinutesWatched: 10, PreconditionDrops: []string{"a"}},
		},
	}
	o := CampaignOutlook(c, "", 0, now)
	if o.Unreachable != 0 {
		t.Fatalf("unreachable = %d, want 0", o.Unreachable)
	}
	if o.Current == nil || o.Current.ID != "b" || o.RemainingMinutes != 50 {
		t.Fatalf("current = %+v remaining %d, want b with 50 left", o.Current, o.RemainingMinutes)
	}
}

// A drop whose own window closes before it can be earned is unreachable,
// and so is everything behind it.
func TestCampaignOutlookDropDeadline(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	c := twitch.DropCampaign{
		ID:    "c",
		EndAt: now.Add(48 * time.Hour),
		Drops: []twitch.TimeBasedDrop{
			{ID: "a", RequiredMinutesWatched: 60, EndAt: now.Add(30 * time.Minute)},
			{ID: "b", RequiredMinutesWatched: 60, PreconditionDrops: []string{"a"}},
			{ID: "x", RequiredMinutesWatched: 30},
		},
	}
	o := CampaignOutlook(c, "", 0, now)
	if o.Unreachable != 2 {
		t.Fatalf("unreachable = %d, want 2", o.Unreachable)
	}
	if o.Current == nil || o.Current.ID != "x" || o.RemainingMinutes != 30 {
		t.Fatalf("current = %+v remaining %d, want x with 30 left", o.Current, o.RemainingMinutes)
	}
}

// The websocket can report the next tier before the inventory shows its
// precondition as done; the live number wins.
func TestCampaignOutlookLiveDropAheadOfInventory(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	c := twitch.DropCampaign{
		ID: "c",
		Drops: []twitch.TimeBasedDrop{
			{ID: "a", RequiredMinutesWatched: 60, CurrentMinutesWatched: 50},
			{ID: "b", RequiredMinutesWatched: 120, PreconditionDrops: []string{"a"}},
		},
	}
	o := CampaignOutlook(c, "b", 10, now)
	if o.Current == nil || o.Current.ID != "b" || o.Current.Progress != 10 {
		t.Fatalf("current = %+v, want b at 10", o.Current)
	}
	if o.RemainingMinutes != 110 {
		t.Fatalf("remaining = %d, want 110", o.RemainingMinutes)
	}
}

// When live credit on the next tier proves its precondition done, Position
// counts the precondition too, not only Current.
func TestCampaignOutlookLiveProvesPreconditionForPosition(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	c := twitch.DropCampaign{
		ID: "c",
		Drops: []twitch.TimeBasedDrop{
			{ID: "a", RequiredMinutesWatched: 60, CurrentMinutesWatched: 40},
			{ID: "b", RequiredMinutesWatched: 120, PreconditionDrops: []string{"a"}},
		},
	}
	o := CampaignOutlook(c, "b", 5, now)
	if o.Current == nil || o.Current.ID != "b" || o.Position != 2 || o.Claimed != 0 {
		t.Fatalf("current = %+v position %d claimed %d, want b at position 2, claimed 0", o.Current, o.Position, o.Claimed)
	}
}

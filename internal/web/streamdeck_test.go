package web

import (
	"testing"
	"time"

	"github.com/miwi/twitchpoint/internal/channels"
	"github.com/miwi/twitchpoint/internal/drops"
	"github.com/miwi/twitchpoint/internal/twitch"
)

func TestBuildStreamDeckSummary(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	camp := twitch.DropCampaign{
		ID:    "c1",
		EndAt: now.Add(24 * time.Hour),
		Drops: []twitch.TimeBasedDrop{
			{ID: "d1", RequiredMinutesWatched: 30, CurrentMinutesWatched: 30, IsClaimed: true},
			{ID: "d2", RequiredMinutesWatched: 60, CurrentMinutesWatched: 60, IsClaimed: true},
			{ID: "d3", RequiredMinutesWatched: 90, CurrentMinutesWatched: 90, IsClaimed: true},
			{ID: "d4", BenefitName: "Skin 4", RequiredMinutesWatched: 120, CurrentMinutesWatched: 50},
			{ID: "d5", BenefitName: "Skin 5", RequiredMinutesWatched: 240, CurrentMinutesWatched: 50},
		},
	}
	rows := []drops.ActiveDrop{
		{CampaignID: "c1", CampaignName: "Season Drops", GameName: "Rust", DropName: "Skin 4", DropID: "d4",
			ChannelLogin: "bob", Progress: 56, Required: 120, Status: "ACTIVE", ClaimedDrops: 3, WatchableDrops: 5, EndAt: camp.EndAt},
		{CampaignID: "c9", CampaignName: "Late", GameName: "Apex", Status: "QUEUED", EndAt: now.Add(time.Hour)},
		{CampaignID: "c8", CampaignName: "Valo Event", GameName: "Valorant", Status: "QUEUED", EndAt: now.Add(72 * time.Hour)},
		{CampaignID: "c7", CampaignName: "More Rust", GameName: "rust", Status: "QUEUED"},
	}
	chans := []channels.Snapshot{
		{Login: "alice", DisplayName: "Alice", IsWatching: true, GameName: "Just Chatting"},
		{Login: "bob", DisplayName: "Bob", IsWatching: true, GameName: "Rust", StreakCount: 7, StreakCountKnown: true},
		{Login: "carol", IsOnline: true},
	}
	lookup := func(id string) (twitch.DropCampaign, bool) { return camp, id == camp.ID }

	s := buildStreamDeckSummary(rows, chans, []string{"Rust", "Valorant", "Apex"}, lookup, now)

	if s.Watching == nil || s.Watching.Login != "bob" || !s.Watching.IsDropTarget {
		t.Fatalf("watching = %+v, want bob as drop target", s.Watching)
	}
	if s.Watching.StreakCount == nil || *s.Watching.StreakCount != 7 {
		t.Fatalf("watching streak = %v, want 7", s.Watching.StreakCount)
	}
	if len(s.AlsoWatching) != 1 || s.AlsoWatching[0] != "Alice" {
		t.Fatalf("also_watching = %v", s.AlsoWatching)
	}
	d := s.Drop
	if d == nil || d.Name != "Skin 4" || d.Progress != 56 || d.Required != 120 {
		t.Fatalf("drop = %+v", d)
	}
	if d.Position != 4 || d.Total != 5 {
		t.Fatalf("position %d/%d, want 4/5", d.Position, d.Total)
	}
	if d.Next == nil || d.Next.Name != "Skin 5" || d.Next.Progress != 56 {
		t.Fatalf("next = %+v, want Skin 5 at 56 (live delta applied)", d.Next)
	}
	if d.CampaignRemainingMinutes != 240-56 {
		t.Fatalf("remaining = %d, want 184", d.CampaignRemainingMinutes)
	}
	// Valorant outranks Apex in wanted_games even though Apex ends sooner;
	// the other Rust campaign is the same game and doesn't count.
	if s.NextGame == nil || s.NextGame.Game != "Valorant" || s.NextGame.Source != "queue" || s.NextGame.Rank != 2 {
		t.Fatalf("next_game = %+v, want Valorant from queue rank 2", s.NextGame)
	}
}

func TestBuildStreamDeckSummaryNextGameOnlyRealCampaigns(t *testing.T) {
	none := func(string) (twitch.DropCampaign, bool) { return twitch.DropCampaign{}, false }
	wanted := []string{"Soulframe", "Hearthstone", "Apex", "Rust"}
	active := drops.ActiveDrop{CampaignID: "h", GameName: "Hearthstone", Status: "ACTIVE"}

	// Soulframe is #1 but has no campaign at all: never shown.
	s := buildStreamDeckSummary([]drops.ActiveDrop{active}, nil, wanted, none, time.Now())
	if s.NextGame != nil {
		t.Fatalf("next_game = %+v, want nil when no other campaign exists", s.NextGame)
	}

	// A campaign exists but nobody is live: shown as offline. Blocked and
	// fully-claimed ones are skipped.
	rows := []drops.ActiveDrop{active,
		{GameName: "Apex", Status: "BLOCKED", BlockReason: "account not linked"},
		{GameName: "Apex", Status: "IDLE", BlockReason: "nothing open"},
		{GameName: "Rust", CampaignName: "Rust S3", Status: "IDLE"},
	}
	s = buildStreamDeckSummary(rows, nil, wanted, none, time.Now())
	if s.NextGame == nil || s.NextGame.Game != "Rust" || s.NextGame.Source != "offline" || s.NextGame.Rank != 4 {
		t.Fatalf("next_game = %+v, want Rust offline rank 4", s.NextGame)
	}

	// auto_claim off: Apex's only drop is complete but unclaimed, so its IDLE
	// row has no BlockReason. It is finished, not next; Rust still is.
	camps := map[string]twitch.DropCampaign{
		"apex": {ID: "apex", Drops: []twitch.TimeBasedDrop{{ID: "a1", RequiredMinutesWatched: 30, CurrentMinutesWatched: 30}}},
		"rust": {ID: "rust", Drops: []twitch.TimeBasedDrop{{ID: "r1", RequiredMinutesWatched: 60, CurrentMinutesWatched: 5}}},
	}
	lookup := func(id string) (twitch.DropCampaign, bool) { c, ok := camps[id]; return c, ok }
	rows = []drops.ActiveDrop{active,
		{CampaignID: "apex", GameName: "Apex", Status: "IDLE"},
		{CampaignID: "rust", GameName: "Rust", Status: "IDLE"},
	}
	s = buildStreamDeckSummary(rows, nil, wanted, lookup, time.Now())
	if s.NextGame == nil || s.NextGame.Game != "Rust" {
		t.Fatalf("next_game = %+v, want Rust (Apex is finished)", s.NextGame)
	}
}

func TestBuildStreamDeckSummaryIdle(t *testing.T) {
	none := func(string) (twitch.DropCampaign, bool) { return twitch.DropCampaign{}, false }
	s := buildStreamDeckSummary(nil, nil, []string{"Rust", "Apex"}, none, time.Now())
	if s.Watching != nil || s.Drop != nil || s.NextGame != nil {
		t.Fatalf("expected empty summary, got %+v", s)
	}
}

func TestPrimeSummary(t *testing.T) {
	if primeSummary(nil, time.Time{}) != nil {
		t.Fatal("nil status must stay null")
	}
	ends := time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC)
	p := primeSummary(&twitch.PrimeStatus{HasPrime: true, Subs: []twitch.PrimeSub{{Channel: "a", EndsAt: ends}, {Channel: "b"}}}, ends)
	if p.Available || p.RenewsAt != nil || len(p.Subs) != 2 || !p.Subs[0].EndsAt.Equal(ends) || p.Subs[1].EndsAt != nil {
		t.Fatalf("got %+v", p)
	}
}

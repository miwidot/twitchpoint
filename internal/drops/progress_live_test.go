package drops

import (
	"testing"
	"time"

	"github.com/miwi/twitchpoint/internal/channels"
	"github.com/miwi/twitchpoint/internal/config"
	"github.com/miwi/twitchpoint/internal/twitch"
)

func liveInventory(drops ...twitch.TimeBasedDrop) *twitch.DropCampaign {
	return &twitch.DropCampaign{ID: "rustmas", Name: "Rustmas 2026", Drops: drops}
}

func TestLiveDropProgress(t *testing.T) {
	inv := liveInventory(
		twitch.TimeBasedDrop{ID: "hammer", CurrentMinutesWatched: 46, RequiredMinutesWatched: 60},
		twitch.TimeBasedDrop{ID: "box", CurrentMinutesWatched: 46, RequiredMinutesWatched: 120},
	)

	p, ok := liveDropProgress("rustmas", "hammer", inv)
	if !ok || p.CampaignID != "rustmas" || p.DropID != "hammer" || p.CurrentMinutesWatched != 46 || p.RequiredMinutesWatched != 60 {
		t.Fatalf("got %+v ok=%v, want rustmas/hammer 46/60", p, ok)
	}
	// The row's drop decides, not the first drop in the inventory.
	if p, ok := liveDropProgress("rustmas", "box", inv); !ok || p.DropID != "box" || p.RequiredMinutesWatched != 120 {
		t.Fatalf("got %+v ok=%v, want box 46/120", p, ok)
	}
}

func TestLiveDropProgress_NoValue(t *testing.T) {
	inv := liveInventory(twitch.TimeBasedDrop{ID: "box", CurrentMinutesWatched: 5, RequiredMinutesWatched: 120})
	cases := map[string]struct {
		dropID string
		inv    *twitch.DropCampaign
	}{
		"campaign not in the inventory yet": {"hammer", nil},
		"row without a drop":                {"", inv},
		"row's drop missing from inventory": {"hammer", inv},
	}
	for name, c := range cases {
		if p, ok := liveDropProgress("rustmas", c.dropID, c.inv); ok {
			t.Errorf("%s: got %+v, want no value", name, p)
		}
	}
}

// The session named an unrelated drop (2018 min), the row was held at the
// last inventory value (34/60); the inventory now says 46. The row must
// show 46/60 for the same drop, with its name kept.
func TestLiveDropProgress_RefreshesTheRow(t *testing.T) {
	s := &Service{
		cfg:          &config.Config{},
		log:          func(string, ...interface{}) {},
		writeLogFile: func(string) {},
		campaignCache: map[string]twitch.DropCampaign{
			"rustmas": {ID: "rustmas", Drops: []twitch.TimeBasedDrop{{ID: "hammer", BenefitName: "Polar Bear Hammer", RequiredMinutesWatched: 60}}},
		},
		activeDrops: []ActiveDrop{{CampaignID: "rustmas", DropID: "hammer", DropName: "Polar Bear Hammer", Progress: 34, Required: 60}},
	}
	inv := liveInventory(twitch.TimeBasedDrop{ID: "hammer", CurrentMinutesWatched: 46, RequiredMinutesWatched: 60})

	p, ok := liveDropProgress("rustmas", s.activeDrops[0].DropID, inv)
	if !ok {
		t.Fatal("no live value for the row's drop")
	}
	s.ApplyProgressUpdate(p)

	row := s.activeDrops[0]
	assertConsistent(t, row)
	if row.Progress != 46 || row.Required != 60 || row.DropID != "hammer" || row.DropName != "Polar Bear Hammer" {
		t.Fatalf("row not refreshed from the inventory: %+v", row)
	}
}

// Two campaigns of one channel: Twitch's session names only one drop, so the
// minutes of the other campaign have to come from the inventory. When the
// row's drop is full the row moves on to the next open one instead of
// standing at 240/240 until the next 15-minute cycle.
func TestLiveDropProgress_FullDropMovesToTheNextOpenOne(t *testing.T) {
	inv := liveInventory(
		twitch.TimeBasedDrop{ID: "d600", CurrentMinutesWatched: 246, RequiredMinutesWatched: 600},
		twitch.TimeBasedDrop{ID: "d240", CurrentMinutesWatched: 240, RequiredMinutesWatched: 240},
		twitch.TimeBasedDrop{ID: "d300", CurrentMinutesWatched: 246, RequiredMinutesWatched: 300},
	)
	if p, ok := liveDropProgress("rustmas", "d240", inv); !ok || p.DropID != "d300" || p.CurrentMinutesWatched != 246 || p.RequiredMinutesWatched != 300 {
		t.Fatalf("got %+v ok=%v, want d300 246/300", p, ok)
	}
	// Nothing left to earn: keep showing the full drop.
	full := liveInventory(twitch.TimeBasedDrop{ID: "d240", CurrentMinutesWatched: 240, RequiredMinutesWatched: 240})
	if p, ok := liveDropProgress("rustmas", "d240", full); !ok || p.DropID != "d240" {
		t.Fatalf("got %+v ok=%v, want d240 kept", p, ok)
	}
}

// A drop that cannot be earned yet (or any more) must not become the next one:
// the row would stand at 0/120 while the open drop is being credited.
func TestLiveDropProgress_FullDropSkipsDropsThatAreNotEarnable(t *testing.T) {
	full := twitch.TimeBasedDrop{ID: "d240", CurrentMinutesWatched: 240, RequiredMinutesWatched: 240}
	open := twitch.TimeBasedDrop{ID: "d300", CurrentMinutesWatched: 246, RequiredMinutesWatched: 300}
	locked := map[string]twitch.TimeBasedDrop{
		"starts later":       {ID: "x", RequiredMinutesWatched: 120, StartAt: time.Now().Add(time.Hour)},
		"already over":       {ID: "x", RequiredMinutesWatched: 120, EndAt: time.Now().Add(-time.Hour)},
		"needs another drop": {ID: "x", RequiredMinutesWatched: 120, PreconditionDrops: []string{"d240"}},
	}
	for name, x := range locked {
		if p, ok := liveDropProgress("rustmas", "d240", liveInventory(x, full, open)); !ok || p.DropID != "d300" {
			t.Errorf("%s: got %+v ok=%v, want d300", name, p, ok)
		}
		if p, ok := liveDropProgress("rustmas", "d240", liveInventory(x, full)); !ok || p.DropID != "d240" {
			t.Errorf("%s, nothing else open: got %+v ok=%v, want d240 kept", name, p, ok)
		}
	}
}

func twoCampaignService() *Service {
	return &Service{
		cfg:               &config.Config{},
		log:               func(string, ...interface{}) {},
		writeLogFile:      func(string) {},
		channels:          channels.New(),
		currentPickID:     "ch1",
		currentPickCampID: "ten",
		campaignCache: map[string]twitch.DropCampaign{
			"ten":  {ID: "ten", Drops: []twitch.TimeBasedDrop{{ID: "t1", RequiredMinutesWatched: 300}}},
			"five": {ID: "five", Drops: []twitch.TimeBasedDrop{{ID: "f1", RequiredMinutesWatched: 120}}},
		},
		activeDrops: []ActiveDrop{
			{CampaignID: "ten", DropID: "t1", Status: "ACTIVE", Progress: 240, Required: 300},
			{CampaignID: "five", DropID: "f1", Status: "ACTIVE", Progress: 110, Required: 120},
			{CampaignID: "old", DropID: "o1", Status: "COMPLETED"},
		},
	}
}

// Live minutes for one of the two campaigns leave only the other one to be
// read from the inventory, in both directions.
func TestStaleActiveRows_OnlyTheCampaignWithoutLiveMinutes(t *testing.T) {
	for _, c := range []struct{ event, drop, stale string }{{"five", "f1", "ten"}, {"ten", "t1", "five"}} {
		s := twoCampaignService()
		if got := s.staleActiveRows(); len(got) != 2 {
			t.Fatalf("before any event both active rows are stale, got %v", got)
		}
		s.ApplyProgressUpdate(twitch.DropProgressData{CampaignID: c.event, DropID: c.drop, CurrentMinutesWatched: 111})
		got := s.staleActiveRows()
		if len(got) != 1 || got[c.stale] == "" {
			t.Fatalf("event for %s: want only %s stale, got %v", c.event, c.stale, got)
		}
	}
}

// Only minutes of the pick's own campaign may let the next session poll be
// skipped; an event for the second campaign must not.
func TestApplyProgressUpdate_SecondCampaignDoesNotSkipTheSessionPoll(t *testing.T) {
	s := twoCampaignService()
	s.ApplyProgressUpdate(twitch.DropProgressData{CampaignID: "five", DropID: "f1", CurrentMinutesWatched: 111})
	if !s.lastProgressUpdate.IsZero() {
		t.Fatal("an event for the second campaign counted as progress of the pick")
	}
	s.ApplyProgressUpdate(twitch.DropProgressData{CampaignID: "ten", DropID: "t1", CurrentMinutesWatched: 241})
	if s.lastProgressUpdate.IsZero() {
		t.Fatal("the pick's own progress was not recorded")
	}
}

// One inventory answer updates every stale row it has a value for.
func TestApplyInventoryToRows(t *testing.T) {
	s := twoCampaignService()
	s.applyInventoryToRows(map[string]string{"ten": "t1", "five": "f1"}, []twitch.DropCampaign{
		{ID: "five", Drops: []twitch.TimeBasedDrop{{ID: "f1", CurrentMinutesWatched: 112, RequiredMinutesWatched: 120}}},
		{ID: "ten", Drops: []twitch.TimeBasedDrop{{ID: "t1", CurrentMinutesWatched: 247, RequiredMinutesWatched: 300}}},
	}, time.Now())
	if s.activeDrops[0].Progress != 247 || s.activeDrops[1].Progress != 112 {
		t.Fatalf("want 247 and 112, got %+v", s.activeDrops[:2])
	}
}

// The inventory query runs outside the mutex. Whatever wrote a row while it
// was under way is newer than its answer and must survive it.
func TestApplyInventoryToRows_NewerRowWins(t *testing.T) {
	inv := []twitch.DropCampaign{
		{ID: "five", Drops: []twitch.TimeBasedDrop{{ID: "f1", CurrentMinutesWatched: 112, RequiredMinutesWatched: 120}}},
		{ID: "ten", Drops: []twitch.TimeBasedDrop{{ID: "t1", CurrentMinutesWatched: 247, RequiredMinutesWatched: 300}}},
	}
	asOf := time.Now().Add(-time.Second)

	// A progress event moves one row to its next drop: only that row is kept.
	s := twoCampaignService()
	rows := s.staleActiveRows()
	s.ApplyProgressUpdate(twitch.DropProgressData{CampaignID: "five", DropID: "f2", CurrentMinutesWatched: 3, RequiredMinutesWatched: 300})
	s.applyInventoryToRows(rows, inv, asOf)
	if r := s.activeDrops[1]; r.DropID != "f2" || r.Progress != 3 || r.Required != 300 {
		t.Fatalf("newer live update lost: got %s %d/%d, want f2 3/300", r.DropID, r.Progress, r.Required)
	}
	if s.activeDrops[0].Progress != 247 {
		t.Fatalf("the other row must still be refreshed, got %d", s.activeDrops[0].Progress)
	}

	// An inventory cycle rebuilds all rows: none may be overwritten.
	s = twoCampaignService()
	rows = s.staleActiveRows()
	s.rowsBuiltAt = time.Now()
	s.applyInventoryToRows(rows, inv, asOf)
	if s.activeDrops[0].Progress != 240 || s.activeDrops[1].Progress != 110 {
		t.Fatalf("rebuilt rows overwritten by the older answer: %+v", s.activeDrops[:2])
	}
}

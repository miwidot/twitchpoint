package drops

import (
	"testing"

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

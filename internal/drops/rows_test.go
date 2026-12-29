package drops

import (
	"testing"
	"time"

	"github.com/miwi/twitchpoint/internal/config"
	"github.com/miwi/twitchpoint/internal/twitch"
)

// rowsCampaign builds an ACTIVE, linked campaign that ends in the future
// relative to the real clock (BuildRows filters against time.Now()).
func rowsCampaign(id, name string, drops ...twitch.TimeBasedDrop) twitch.DropCampaign {
	return twitch.DropCampaign{
		ID: id, Name: name, GameName: "Rust", Status: "ACTIVE",
		IsAccountConnected: true, EndAt: time.Now().Add(24 * time.Hour),
		Drops: drops,
	}
}

// badgeOnlyDrop is a reward-only tier without a watch-time requirement,
// so its campaign has nothing to farm ("nothing open").
func badgeOnlyDrop() twitch.TimeBasedDrop {
	return twitch.TimeBasedDrop{ID: "badge-drop", Name: "Badge", BenefitType: "BADGE"}
}

func farmDrop(id string, current, required int) twitch.TimeBasedDrop {
	return twitch.TimeBasedDrop{
		ID: id, Name: id, BenefitType: "DIRECT_ENTITLEMENT",
		CurrentMinutesWatched: current, RequiredMinutesWatched: required,
	}
}

func allRows(active, queued, idle []ActiveDrop) []ActiveDrop {
	out := append([]ActiveDrop{}, active...)
	out = append(out, queued...)
	return append(out, idle...)
}

// Twitch listed a badge-only "Rustmas 2026" before a six-tier "Rustmas 2026"
// that the selector had picked. The badge campaign's IDLE row took the name
// and the farmed campaign never reached the dashboard, so it looked as if
// nothing was being farmed.
func TestBuildRows_SameNameIdleCampaignDoesNotHideFarmedOne(t *testing.T) {
	cfg := &config.Config{GamesToWatch: []string{"Rust"}}
	badge := rowsCampaign("badge", "Rustmas 2026", badgeOnlyDrop())
	farm := rowsCampaign("farm", "Rustmas 2026", farmDrop("hammer", 22, 60), farmDrop("box", 22, 120))
	pick := &PoolEntry{ChannelID: "1", ChannelLogin: "oilrats", Campaigns: []CampaignRef{{ID: "farm"}}}

	active, queued, idle := BuildRows(cfg, []twitch.DropCampaign{badge, farm}, pick, []*PoolEntry{pick})

	rows := allRows(active, queued, idle)
	if len(rows) != 1 {
		t.Fatalf("want exactly one row for the name, got %d: %+v", len(rows), rows)
	}
	got := rows[0]
	if got.CampaignID != "farm" || got.Status != "ACTIVE" || got.ChannelLogin != "oilrats" {
		t.Fatalf("want the farmed campaign as ACTIVE on oilrats, got id=%s status=%s channel=%s",
			got.CampaignID, got.Status, got.ChannelLogin)
	}
	if got.Progress != 22 || got.Required != 60 {
		t.Fatalf("want progress 22/60, got %d/%d", got.Progress, got.Required)
	}
}

// Order must not matter: with the farmed campaign listed first the result
// was already right, and it has to stay that way.
func TestBuildRows_SameNameFarmedCampaignListedFirst(t *testing.T) {
	cfg := &config.Config{GamesToWatch: []string{"Rust"}}
	farm := rowsCampaign("farm", "Rustmas 2026", farmDrop("hammer", 22, 60))
	badge := rowsCampaign("badge", "Rustmas 2026", badgeOnlyDrop())

	rows := allRows(BuildRows(cfg, []twitch.DropCampaign{farm, badge}, nil, nil))
	if len(rows) != 1 || rows[0].CampaignID != "farm" {
		t.Fatalf("want only the farmable campaign, got %+v", rows)
	}
}

// The explanation rows themselves keep working: a lone campaign with
// nothing open still shows up, and same-named copies of it collapse into
// one row as before.
func TestBuildRows_IdleRowsStillShownAndDeduped(t *testing.T) {
	cfg := &config.Config{GamesToWatch: []string{"Rust"}}
	a := rowsCampaign("badge-a", "Rustmas 2026", badgeOnlyDrop())
	b := rowsCampaign("badge-b", "Rustmas 2026", badgeOnlyDrop())

	active, queued, idle := BuildRows(cfg, []twitch.DropCampaign{a, b}, nil, nil)
	if len(active)+len(queued) != 0 {
		t.Fatalf("badge-only campaigns must not be active/queued")
	}
	if len(idle) != 1 || idle[0].CampaignID != "badge-a" || idle[0].BlockReason != "nothing open" {
		t.Fatalf("want one IDLE row explaining 'nothing open', got %+v", idle)
	}
}

// Twitch runs a ten-drop and a five-drop "Winter Drops 26/27 day 2" side by
// side (Escape from Tarkov, December 2026). They are two campaigns, not
// copies of one, so both get a row, whatever their state and list order.
func TestBuildRows_SameNameDifferentDropsShowsBoth(t *testing.T) {
	const name = "Winter Drops 26/27 day 2"
	ten := rowsCampaign("ten", name, farmDrop("t1", 246, 300), farmDrop("t2", 246, 600))
	five := rowsCampaign("five", name, farmDrop("f1", 111, 120), farmDrop("f2", 111, 180))
	both := &PoolEntry{ChannelID: "1", ChannelLogin: "huntpremier", Campaigns: []CampaignRef{{ID: "ten"}, {ID: "five"}}}
	onlyTen := &PoolEntry{ChannelID: "2", ChannelLogin: "hutchmf", Campaigns: []CampaignRef{{ID: "ten"}}}

	cases := map[string]struct {
		completed []string
		pick      *PoolEntry
		want      map[string]string
	}{
		"one channel farms both":     {nil, both, map[string]string{"ten": "ACTIVE", "five": "ACTIVE"}},
		"the other one has to wait":  {nil, onlyTen, map[string]string{"ten": "ACTIVE", "five": "IDLE"}},
		"the other one is completed": {[]string{"five"}, onlyTen, map[string]string{"ten": "ACTIVE", "five": "COMPLETED"}},
	}
	for label, c := range cases {
		cfg := &config.Config{GamesToWatch: []string{"Rust"}, CompletedCampaigns: c.completed}
		for _, list := range [][]twitch.DropCampaign{{ten, five}, {five, ten}} {
			rows := allRows(BuildRows(cfg, list, c.pick, []*PoolEntry{c.pick}))
			got := map[string]string{}
			for _, r := range rows {
				got[r.CampaignID] = r.Status
			}
			if len(rows) != 2 || got["ten"] != c.want["ten"] || got["five"] != c.want["five"] {
				t.Errorf("%s: want %v, got %v (%d rows)", label, c.want, got, len(rows))
			}
		}
	}
}

// Copies of one campaign collapse into one row, but never at the cost of a
// campaign that is being watched.
func TestBuildRows_EveryPickedCampaignHasARow(t *testing.T) {
	cfg := &config.Config{GamesToWatch: []string{"Rust"}}
	a := rowsCampaign("a", "S5 Support", farmDrop("a1", 5, 60))
	b := rowsCampaign("b", "S5 Support", farmDrop("b1", 7, 60))
	other := rowsCampaign("c", "S5 Support", farmDrop("c1", 0, 60))
	pick := &PoolEntry{ChannelID: "1", ChannelLogin: "x", Campaigns: []CampaignRef{{ID: "a"}, {ID: "b"}}}

	active, queued, idle := BuildRows(cfg, []twitch.DropCampaign{other, a, b}, pick, []*PoolEntry{pick})
	if len(active) != 2 || len(queued)+len(idle) != 0 {
		t.Fatalf("want exactly the two picked campaigns, got active=%+v queued=%+v idle=%+v", active, queued, idle)
	}
}

// With several same-named campaigns the row goes to the one closest to being
// farmed: picked, queued, idle, disabled, completed.
func TestBuildRows_SameNameRowPrefersTheMostActiveCampaign(t *testing.T) {
	const name = "Winter Drops 26/27 day 3"
	cfg := &config.Config{
		GamesToWatch:       []string{"Rust"},
		CompletedCampaigns: []string{"completed"},
		DisabledCampaigns:  []string{"disabled"},
	}
	byID := func(id string) twitch.DropCampaign { return rowsCampaign(id, name, farmDrop(id+"-drop", 10, 60)) }
	picked := &PoolEntry{ChannelID: "1", ChannelLogin: "a", Campaigns: []CampaignRef{{ID: "picked"}}}
	queued := &PoolEntry{ChannelID: "2", ChannelLogin: "b", Campaigns: []CampaignRef{{ID: "queued"}}}

	order := []struct{ id, status string }{
		{"completed", "COMPLETED"},
		{"disabled", "DISABLED"},
		{"idle", "IDLE"},
		{"queued", "QUEUED"},
		{"picked", "ACTIVE"},
	}
	// The list grows by one campaign per round, always less active ones first.
	var list []twitch.DropCampaign
	for _, want := range order {
		list = append(list, byID(want.id))
		rows := allRows(BuildRows(cfg, list, picked, []*PoolEntry{picked, queued}))
		if len(rows) != 1 || rows[0].CampaignID != want.id || rows[0].Status != want.status {
			t.Fatalf("with %d campaigns: want one row %s/%s, got %+v", len(list), want.id, want.status, rows)
		}
	}
}

// Equal state keeps the old behaviour: N copies of one campaign (one allowed
// channel each) still collapse into the first row.
func TestBuildRows_SameNameSameStateShowsTheFirst(t *testing.T) {
	cfg := &config.Config{GamesToWatch: []string{"Rust"}}
	a := rowsCampaign("copy-a", "S5 Support", farmDrop("a", 0, 60))
	b := rowsCampaign("copy-b", "S5 Support", farmDrop("b", 0, 60))

	rows := allRows(BuildRows(cfg, []twitch.DropCampaign{a, b}, nil, nil))
	if len(rows) != 1 || rows[0].CampaignID != "copy-a" {
		t.Fatalf("want only the first copy, got %+v", rows)
	}
}

// Both same-named campaigns have watch-time drops, but only the second is
// the pick. The first must not take the name (case from the review of #37).
func TestBuildRows_SameNamePickWinsAmongRegularRows(t *testing.T) {
	cfg := &config.Config{GamesToWatch: []string{"Rust"}}
	other := rowsCampaign("other", "Rustmas 2026", farmDrop("badge-tier", 0, 30))
	farm := rowsCampaign("farm", "Rustmas 2026", farmDrop("hammer", 22, 60))
	pick := &PoolEntry{ChannelID: "1", ChannelLogin: "oilrats", Campaigns: []CampaignRef{{ID: "farm"}}}

	active, _, idle := BuildRows(cfg, []twitch.DropCampaign{other, farm}, pick, []*PoolEntry{pick})
	if len(active) != 1 || active[0].CampaignID != "farm" || active[0].ChannelLogin != "oilrats" {
		t.Fatalf("want the picked campaign as ACTIVE on oilrats, got %+v", active)
	}
	// Different drop ladders: the other campaign keeps a row of its own.
	if len(idle) != 1 || idle[0].CampaignID != "other" {
		t.Fatalf("want the other campaign as IDLE, got %+v", idle)
	}
}

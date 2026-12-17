package drops

import (
	"testing"

	"github.com/miwi/twitchpoint/internal/channels"
	"github.com/miwi/twitchpoint/internal/config"
	"github.com/miwi/twitchpoint/internal/twitch"
)

// The session named WARDOGS Beta & Launch's claimed 30-min drop while the
// pick was farming Early Access 0.1, whose drops need 660+ minutes.
func TestProgressFromSession_SiblingCampaignDropNeverCompletes(t *testing.T) {
	session := &twitch.CurrentDropSession{DropID: "wardog", CurrentMinutesWatched: 648, RequiredMinutesWatched: 30}

	p, done := progressFromSession("early-access", session, false)

	if done {
		t.Fatal("a sibling campaign's finished drop marked the picked campaign's drop done")
	}
	if p.CampaignID != "early-access" || p.CurrentMinutesWatched != 648 {
		t.Fatalf("minutes must still be applied to the pick, got %+v", p)
	}
	if p.DropID != "" || p.RequiredMinutesWatched != 0 {
		t.Fatalf("sibling drop ID/required leaked into the pick's progress: %+v", p)
	}
}

func TestProgressFromSession_OwnedDrop(t *testing.T) {
	cases := []struct {
		current, required int
		wantDone          bool
	}{
		{647, 660, false},
		{660, 660, true},
		{700, 660, true},
		{10, 0, false},
	}
	for _, c := range cases {
		session := &twitch.CurrentDropSession{DropID: "silver-2", CurrentMinutesWatched: c.current, RequiredMinutesWatched: c.required}
		p, done := progressFromSession("early-access", session, true)
		if done != c.wantDone {
			t.Fatalf("%d/%d: done=%v, want %v", c.current, c.required, done, c.wantDone)
		}
		if p.DropID != "silver-2" || p.RequiredMinutesWatched != c.required {
			t.Fatalf("%d/%d: owned drop not passed through: %+v", c.current, c.required, p)
		}
	}
}

func TestCampaignOwnsDrop(t *testing.T) {
	s := &Service{campaignCache: map[string]twitch.DropCampaign{
		"early-access": {ID: "early-access", Drops: []twitch.TimeBasedDrop{{ID: "silver-2"}, {ID: "gold-4"}}},
		"beta-launch":  {ID: "beta-launch", Drops: []twitch.TimeBasedDrop{{ID: "wardog"}}},
	}}

	if !s.campaignOwnsDrop("early-access", "gold-4") {
		t.Fatal("own drop not recognised")
	}
	if s.campaignOwnsDrop("early-access", "wardog") {
		t.Fatal("sibling campaign's drop attributed to the pick")
	}
	if s.campaignOwnsDrop("uncached", "silver-2") {
		t.Fatal("uncached campaign must not claim ownership")
	}
}

func TestApplyProgressUpdate_SiblingSessionKeepsRowRequired(t *testing.T) {
	s := &Service{
		cfg:          &config.Config{},
		log:          func(string, ...interface{}) {},
		writeLogFile: func(string) {},
		campaignCache: map[string]twitch.DropCampaign{
			"early-access": {ID: "early-access", Drops: []twitch.TimeBasedDrop{{ID: "silver-2", RequiredMinutesWatched: 660}}},
		},
		activeDrops: []ActiveDrop{{CampaignID: "early-access", DropName: "Silver Drop 2", Progress: 640, Required: 660}},
	}
	session := &twitch.CurrentDropSession{DropID: "wardog", CurrentMinutesWatched: 648, RequiredMinutesWatched: 30}

	p, _ := progressFromSession("early-access", session, s.campaignOwnsDrop("early-access", "wardog"))
	s.ApplyProgressUpdate(p)

	row := s.activeDrops[0]
	assertConsistent(t, row)
	if row.Required != 660 || row.Progress != 648 || row.DropName != "Silver Drop 2" {
		t.Fatalf("row corrupted by sibling session: %+v", row)
	}
}

// Rocket League "Drop Rush": a websocket event for a sibling campaign's drop
// (8584 min on another drop) must not be painted onto the channel that is
// farming the picked 60-min campaign.
func TestApplyProgressUpdate_SiblingEventLeavesPickedChannelAlone(t *testing.T) {
	reg := channels.New()
	ch := channels.NewState("kaydop", "kaydop", "ch1")
	ch.SetDropInfo("Nemesis (Random)", 12, 60)
	reg.Add(ch)

	// The stall baseline still names the previous pick: the guard must
	// go by the committed pick, not by it.
	stall := NewStallTracker(func(string, ...interface{}) {})
	stall.lastPickCampaignID = "previous"

	s := &Service{
		cfg:               &config.Config{},
		log:               func(string, ...interface{}) {},
		writeLogFile:      func(string) {},
		channels:          reg,
		Stall:             stall,
		currentPickID:     "ch1",
		currentPickCampID: "drop-rush",
		campaignCache: map[string]twitch.DropCampaign{
			"drop-rush": {ID: "drop-rush", Drops: []twitch.TimeBasedDrop{{ID: "nemesis", RequiredMinutesWatched: 60}}},
			"sibling":   {ID: "sibling", Drops: []twitch.TimeBasedDrop{{ID: "long", RequiredMinutesWatched: 9000}}},
		},
		activeDrops: []ActiveDrop{
			{CampaignID: "drop-rush", DropName: "Nemesis (Random)", Progress: 12, Required: 60},
			{CampaignID: "sibling", DropName: "Long", Progress: 8500, Required: 9000},
		},
	}

	s.ApplyProgressUpdate(twitch.DropProgressData{CampaignID: "sibling", DropID: "long", CurrentMinutesWatched: 8584, RequiredMinutesWatched: 9000})

	snap := ch.Snapshot()
	if snap.DropProgress != 12 || snap.DropRequired != 60 || snap.DropName != "Nemesis (Random)" {
		t.Fatalf("picked channel overwritten by sibling event: %d/%d %q", snap.DropProgress, snap.DropRequired, snap.DropName)
	}
	if s.activeDrops[0].Progress != 12 {
		t.Fatalf("picked row overwritten: %+v", s.activeDrops[0])
	}
	if s.activeDrops[1].Progress != 8584 {
		t.Fatalf("sibling row should still update: %+v", s.activeDrops[1])
	}

	// The picked campaign's own event reaches the channel, although the
	// stall baseline (snapshotted later in the cycle) still names the
	// previous pick.
	s.ApplyProgressUpdate(twitch.DropProgressData{CampaignID: "drop-rush", DropID: "nemesis", CurrentMinutesWatched: 13, RequiredMinutesWatched: 60})
	if snap := ch.Snapshot(); snap.DropProgress != 13 {
		t.Fatalf("picked campaign's event skipped: channel at %d, want 13", snap.DropProgress)
	}
}

// Moving from a named drop to one the cache has no name for: neither the
// row nor the channel may keep the previous drop's name next to the new
// drop's minutes. A cache miss on the same drop keeps the name.
func TestApplyProgressUpdate_UnnamedNextDropClearsName(t *testing.T) {
	reg := channels.New()
	ch := channels.NewState("bob", "bob", "ch1")
	ch.SetDropInfo("Skin 1", 59, 60)
	reg.Add(ch)

	stall := NewStallTracker(func(string, ...interface{}) {})
	stall.lastPickCampaignID = "c"

	s := &Service{
		cfg:               &config.Config{},
		log:               func(string, ...interface{}) {},
		writeLogFile:      func(string) {},
		channels:          reg,
		Stall:             stall,
		currentPickID:     "ch1",
		currentPickCampID: "c",
		campaignCache: map[string]twitch.DropCampaign{
			"c": {ID: "c", Drops: []twitch.TimeBasedDrop{{ID: "d1", Name: "Skin 1", RequiredMinutesWatched: 60}, {ID: "d2", RequiredMinutesWatched: 120}}},
		},
		activeDrops: []ActiveDrop{{CampaignID: "c", DropID: "d1", DropName: "Skin 1", Progress: 59, Required: 60}},
	}

	// Same drop, name resolves: unchanged name.
	s.ApplyProgressUpdate(twitch.DropProgressData{CampaignID: "c", DropID: "d1", CurrentMinutesWatched: 60, RequiredMinutesWatched: 60})
	if got := ch.Snapshot().DropName; got != "Skin 1" {
		t.Fatalf("same drop: channel name = %q, want Skin 1", got)
	}

	// Next drop, no name in the cache.
	s.ApplyProgressUpdate(twitch.DropProgressData{CampaignID: "c", DropID: "d2", CurrentMinutesWatched: 5, RequiredMinutesWatched: 120})
	if r := s.activeDrops[0]; r.DropID != "d2" || r.DropName != "" {
		t.Fatalf("row = %+v, want d2 with no name", r)
	}
	if snap := ch.Snapshot(); snap.DropName != "" || snap.DropProgress != 5 || snap.DropRequired != 120 {
		t.Fatalf("channel = %q %d/%d, want no name, 5/120", snap.DropName, snap.DropProgress, snap.DropRequired)
	}
}

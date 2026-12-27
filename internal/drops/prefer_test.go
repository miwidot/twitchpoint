package drops

import (
	"testing"
	"time"

	"github.com/miwi/twitchpoint/internal/config"
	"github.com/miwi/twitchpoint/internal/twitch"
)

const preferGame = "Escape from Tarkov"

func preferCampaign(id string, endIn time.Duration, allow ...string) twitch.DropCampaign {
	c := twitch.DropCampaign{
		ID: id, Name: id, Status: "ACTIVE", IsAccountConnected: true, GameName: preferGame,
		EndAt: testNow.Add(endIn),
		Drops: []twitch.TimeBasedDrop{makeWatchableDrop()},
	}
	for _, a := range allow {
		c.Channels = append(c.Channels, twitch.DropChannel{Name: a})
	}
	return c
}

func liveInfo(id, login, game string, viewers int) *twitch.ChannelInfo {
	return &twitch.ChannelInfo{ID: id, Login: login, DisplayName: login, IsLive: true, GameName: game, ViewerCount: viewers}
}

// The user's scenario: the top preferred channel wins over the biggest
// stream, the next one takes over when it goes offline, viewer count decides
// when none is live, and the top one is picked again once it is back.
func TestSelect_PreferredChannels_FailoverAndReturn(t *testing.T) {
	cfg := &config.Config{}
	cfg.SetDropsPreferChannels([]string{"first", "second"})
	src := &fakeStreamSource{
		byGame: map[string][]twitch.GameStream{preferGame: {
			{BroadcasterID: "9", BroadcasterLogin: "giant", ViewerCount: 50000},
			{BroadcasterID: "2", BroadcasterLogin: "second", ViewerCount: 300},
		}},
		// "first" is too small for the directory's top 100.
		byLogin: map[string]*twitch.ChannelInfo{
			"first":  liveInfo("1", "first", preferGame, 12),
			"second": liveInfo("2", "second", preferGame, 300),
		},
	}
	sel := newSelectorWithStreams(cfg, src)
	camps := []twitch.DropCampaign{preferCampaign("day1", 20*time.Hour), preferCampaign("sub", 200*time.Hour)}

	expect := func(step, want string) {
		t.Helper()
		pick, _ := sel.Select(camps, nil)
		if pick == nil || pick.ChannelLogin != want {
			t.Fatalf("%s: want %s, got %+v", step, want, pick)
		}
		if len(pick.Campaigns) != 2 {
			t.Fatalf("%s: channel must serve both campaigns exactly once, got %d", step, len(pick.Campaigns))
		}
	}

	expect("both live", "first")
	src.byLogin["first"].IsLive = false
	expect("first offline", "second")
	src.byLogin["second"].IsLive = false
	src.byGame[preferGame] = src.byGame[preferGame][:1]
	expect("none live", "giant")
	src.byLogin["first"].IsLive = true
	expect("first back", "first")
}

func TestSelect_PreferredChannelInCooldownIsSkipped(t *testing.T) {
	cfg := &config.Config{}
	cfg.SetDropsPreferChannels([]string{"first", "second"})
	src := &fakeStreamSource{
		byGame: map[string][]twitch.GameStream{preferGame: {{BroadcasterID: "9", BroadcasterLogin: "giant", ViewerCount: 50000}}},
		byLogin: map[string]*twitch.ChannelInfo{
			"first":  liveInfo("1", "first", preferGame, 12),
			"second": liveInfo("2", "second", preferGame, 5),
		},
	}
	pick, _ := newSelectorWithStreams(cfg, src).Select([]twitch.DropCampaign{preferCampaign("c", time.Hour)}, map[string]bool{"1": true})
	if pick == nil || pick.ChannelLogin != "second" {
		t.Fatalf("a preferred channel in cooldown must hand over to the next one, got %+v", pick)
	}
}

func TestSelect_PreferredChannelInOtherGameIsIgnored(t *testing.T) {
	cfg := &config.Config{}
	cfg.SetDropsPreferChannels([]string{"first"})
	src := &fakeStreamSource{
		byGame:  map[string][]twitch.GameStream{preferGame: {{BroadcasterID: "9", BroadcasterLogin: "giant"}}},
		byLogin: map[string]*twitch.ChannelInfo{"first": liveInfo("1", "first", "Just Chatting", 12)},
	}
	pick, pool := newSelectorWithStreams(cfg, src).Select([]twitch.DropCampaign{preferCampaign("c", time.Hour)}, nil)
	if pick == nil || pick.ChannelLogin != "giant" || len(pool) != 1 {
		t.Fatalf("a preferred channel streaming another game must not be a candidate, got %+v", pick)
	}
}

// Twitch only credits allow-list campaigns on the listed channels, so the
// preference may reorder those channels but never add one.
func TestSelect_PreferredChannelsRespectAllowList(t *testing.T) {
	cfg := &config.Config{}
	cfg.SetDropsPreferChannels([]string{"outsider", "partner_b"})
	src := &fakeStreamSource{byLogin: map[string]*twitch.ChannelInfo{
		"outsider":  liveInfo("1", "outsider", preferGame, 9000),
		"partner_a": liveInfo("2", "partner_a", preferGame, 5000),
		"partner_b": liveInfo("3", "partner_b", preferGame, 10),
	}}
	pick, pool := newSelectorWithStreams(cfg, src).Select(
		[]twitch.DropCampaign{preferCampaign("c", time.Hour, "partner_a", "partner_b")}, nil)
	if pick == nil || pick.ChannelLogin != "partner_b" || len(pool) != 2 {
		t.Fatalf("want partner_b out of 2 allowed channels, got %+v (pool %d)", pick, len(pool))
	}
}

func TestSelect_WantedGamesOutrankPreferredChannels(t *testing.T) {
	cfg := &config.Config{}
	cfg.GamesToWatch = []string{"Rust", preferGame}
	cfg.SetDropsPreferChannels([]string{"first"})
	src := &fakeStreamSource{
		byGame:  map[string][]twitch.GameStream{"Rust": {{BroadcasterID: "5", BroadcasterLogin: "ruster"}}},
		byLogin: map[string]*twitch.ChannelInfo{"first": liveInfo("1", "first", preferGame, 12)},
	}
	rust := preferCampaign("rust", 50*time.Hour)
	rust.GameName = "Rust"
	pick, _ := newSelectorWithStreams(cfg, src).Select([]twitch.DropCampaign{preferCampaign("c", time.Hour), rust}, nil)
	if pick == nil || pick.ChannelLogin != "ruster" {
		t.Fatalf("the games_to_watch order must stay ahead of preferred channels, got %+v", pick)
	}
}

func TestSelect_NoPreferenceKeepsViewerOrder(t *testing.T) {
	src := &fakeStreamSource{byGame: map[string][]twitch.GameStream{preferGame: {
		{BroadcasterID: "1", BroadcasterLogin: "small", ViewerCount: 1},
		{BroadcasterID: "9", BroadcasterLogin: "giant", ViewerCount: 50000},
	}}}
	pick, _ := newSelectorWithStreams(&config.Config{}, src).Select([]twitch.DropCampaign{preferCampaign("c", time.Hour)}, nil)
	if pick == nil || pick.ChannelLogin != "giant" {
		t.Fatalf("without a preference the largest stream must win, got %+v", pick)
	}
}

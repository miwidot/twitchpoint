package drops

import (
	"testing"
	"time"

	"github.com/miwi/twitchpoint/internal/config"
	"github.com/miwi/twitchpoint/internal/twitch"
)

func subathonCampaign(gameID, gameName string) twitch.DropCampaign {
	return twitch.DropCampaign{
		ID: "subathon", Name: "Ironmouse Subathon 2026",
		Status: "ACTIVE", GameName: gameName, GameID: gameID,
		EndAt:    testNow.Add(24 * time.Hour),
		Drops:    []twitch.TimeBasedDrop{makeWatchableDrop()},
		Channels: []twitch.DropChannel{{ID: "1", Name: "ironmouse"}},
	}
}

func ironmouseLiveIn(game string) *fakeStreamSource {
	return &fakeStreamSource{byLogin: map[string]*twitch.ChannelInfo{
		"ironmouse": {ID: "1", Login: "ironmouse", DisplayName: "ironmouse", IsLive: true, GameName: game, GameID: "763600000", ViewerCount: 7184},
	}}
}

func TestBuildPool_SpecialGameIgnoresStreamCategory(t *testing.T) {
	sel := newSelectorWithStreams(&config.Config{}, ironmouseLiveIn("Watch Your Plastic Duck"))

	pool := sel.buildPool([]twitch.DropCampaign{subathonCampaign("509663", "Special Events")})

	if len(pool) != 1 || pool[0].ChannelLogin != "ironmouse" {
		t.Fatalf("allowed channel in another category must be pooled for a Special Events campaign, got %+v", pool)
	}
}

func TestBuildPool_RegularACLStillRequiresCategory(t *testing.T) {
	sel := newSelectorWithStreams(&config.Config{}, ironmouseLiveIn("Watch Your Plastic Duck"))

	pool := sel.buildPool([]twitch.DropCampaign{subathonCampaign("12345", "Some Game")})

	if len(pool) != 0 {
		t.Fatalf("a regular ACL campaign must still require the campaign's category, got %+v", pool)
	}
}

func TestPickGameMatches_SpecialGameMatchesAnyCategory(t *testing.T) {
	special := &PoolEntry{Campaigns: []CampaignRef{{GameName: "Special Events", GameID: "509663", HasAllowList: true}}}
	if !PickGameMatches(special, "Watch Your Plastic Duck") {
		t.Fatal("a Special Events pick was rejected for the stream's actual category")
	}
	regular := &PoolEntry{Campaigns: []CampaignRef{{GameName: "Some Game", GameID: "12345"}}}
	if PickGameMatches(regular, "Watch Your Plastic Duck") {
		t.Fatal("a regular pick matched an unrelated category")
	}
}

func TestPickGameMatches_SpecialGameWithoutAllowListNeedsCategory(t *testing.T) {
	noACL := &PoolEntry{Campaigns: []CampaignRef{{GameName: "Special Events", GameID: "509663"}}}
	if PickGameMatches(noACL, "Watch Your Plastic Duck") {
		t.Fatal("a Special Events campaign without an allow list must still require the category")
	}
}

func TestBuildPool_SpecialGameStillNeedsAStreamCategory(t *testing.T) {
	noCategory := &fakeStreamSource{byLogin: map[string]*twitch.ChannelInfo{
		"ironmouse": {ID: "1", Login: "ironmouse", DisplayName: "ironmouse", IsLive: true, ViewerCount: 7184},
	}}
	sel := newSelectorWithStreams(&config.Config{}, noCategory)

	pool := sel.buildPool([]twitch.DropCampaign{subathonCampaign("509663", "Special Events")})

	if len(pool) != 0 {
		t.Fatalf("a stream Twitch reports no category for cannot be applied, got %+v", pool)
	}
}

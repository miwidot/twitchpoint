package twitch

import "testing"

func TestFillAllowListFromDetails_InventoryWithoutChannels(t *testing.T) {
	inv := DropCampaign{ID: "girlies", InInventory: true}
	details := DropCampaign{ID: "girlies", Channels: []DropChannel{{ID: "1", Name: "yourboujeegal"}, {ID: "2", Name: "snayzy"}}}

	fillAllowListFromDetails(&inv, details)

	if len(inv.Channels) != 2 || inv.Channels[0].Name != "yourboujeegal" {
		t.Fatalf("allow-list not copied from details: %+v", inv.Channels)
	}
	details.Channels[0].Name = "changed"
	if inv.Channels[0].Name != "yourboujeegal" {
		t.Fatal("inventory entry shares the details slice")
	}
}

func TestFillAllowListFromDetails_KeepsInventoryChannels(t *testing.T) {
	inv := DropCampaign{ID: "c", Channels: []DropChannel{{ID: "9", Name: "inv"}}}
	fillAllowListFromDetails(&inv, DropCampaign{Channels: []DropChannel{{ID: "1", Name: "det"}}})
	if len(inv.Channels) != 1 || inv.Channels[0].Name != "inv" {
		t.Fatalf("inventory allow-list overwritten: %+v", inv.Channels)
	}
}

func TestFillAllowListFromDetails_NoChannelsAnywhere(t *testing.T) {
	inv := DropCampaign{ID: "c"}
	fillAllowListFromDetails(&inv, DropCampaign{})
	if inv.Channels != nil {
		t.Fatalf("expected nil channels, got %+v", inv.Channels)
	}
}

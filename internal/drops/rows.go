package drops

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/miwi/twitchpoint/internal/twitch"
)

// ActiveDrop represents a drop being tracked, exposed for the Web UI.
// JSON tags here are part of the public /api/drops contract — renaming a
// field means a coordinated UI bump.
type ActiveDrop struct {
	CampaignID         string    `json:"campaign_id"`
	CampaignName       string    `json:"campaign_name"`
	GameName           string    `json:"game_name"`
	DropName           string    `json:"drop_name"`
	// DropID is the drop DropName/Progress/Required describe. Lets callers
	// line the live websocket progress up with the cached campaign.
	DropID             string    `json:"drop_id,omitempty"`
	ChannelLogin       string    `json:"channel_login"`        // matched channel (if any)
	Progress           int       `json:"progress"`             // current minutes watched
	Required           int       `json:"required"`             // minutes required
	Percent            int       `json:"percent"`              // 0-100
	IsClaimed          bool      `json:"is_claimed"`
	EndAt              time.Time `json:"end_at"`               // campaign end time
	IsAutoSelected     bool      `json:"is_auto_selected"`     // channel was auto-discovered
	IsEnabled          bool      `json:"is_enabled"`           // campaign not disabled
	IsAccountConnected bool      `json:"is_account_connected"` // account linked for this game
	// IsAutoDiscovered marks campaigns whose GameName is NOT in the
	// user's wanted_games priority list — i.e. the bot is farming them
	// automatically because the account is linked, not because the
	// user explicitly requested the game. Only set when wanted_games
	// is non-empty (with an empty list, ALL eligible campaigns are
	// auto-discovered and the marker would be noise).
	IsAutoDiscovered bool `json:"is_auto_discovered"`
	Status             string    `json:"status"`               // ACTIVE / QUEUED / IDLE / DISABLED / COMPLETED / BLOCKED
	// BlockReason explains a BLOCKED (or IDLE) status in one short phrase
	// so the UI can show WHY a wanted-game campaign isn't being farmed.
	BlockReason        string    `json:"block_reason,omitempty"`
	IsPinned           bool      `json:"is_pinned"`
	QueueIndex         int       `json:"queue_index"`          // 1-based for ACTIVE/QUEUED/IDLE; 0 otherwise
	EtaMinutes         int       `json:"eta_minutes"`          // RequiredMinutesWatched - CurrentMinutesWatched of next-to-claim drop
	// ClaimedDrops / WatchableDrops show how far a campaign has come, e.g.
	// "3/5". Only drops with a watch-time requirement are counted — sub-gated
	// or reward-only tiers can't be farmed, so counting them would make a
	// finished campaign look unfinished. Added because a tiered campaign that
	// is fully claimed can otherwise look identical to an untouched one, which
	// is exactly what made the MarbleFest re-farming bug invisible. (local)
	ClaimedDrops   int `json:"claimed_drops"`
	WatchableDrops int `json:"watchable_drops"`
}

// RowsConfig is the slice of config behavior BuildRows depends on.
// *config.Config satisfies this in production; tests can stub it.
type RowsConfig interface {
	GetPinnedCampaign() string
	IsCampaignDisabled(campaignID string) bool
	IsCampaignCompleted(campaignID string) bool
	GetGamesToWatch() []string
	RewardFilterConfig
}

// BuildRows produces the per-campaign UI rows for the web API. It
// classifies each campaign as ACTIVE (matches the current pick), QUEUED
// (in the selector pool but not picked), IDLE (no live channels right
// now), DISABLED (user-disabled), or COMPLETED (config flag set).
//
// Sub-only-deduped campaigns (no watchable drops) are silently skipped
// unless the user explicitly disabled or completed them — keeping them
// visible in those cases makes the reason discoverable.
func BuildRows(
	cfg RowsConfig,
	campaigns []twitch.DropCampaign,
	pick *PoolEntry,
	pool []*PoolEntry,
) (active, queued, idle []ActiveDrop) {
	pinnedID := cfg.GetPinnedCampaign()

	// Build a lower-cased lookup of wanted-games. Auto-discovered marker
	// is meaningful ONLY when this list is non-empty — when it's empty,
	// EVERY eligible campaign is auto-discovered and tagging them all
	// would be noise.
	wanted := cfg.GetGamesToWatch()
	wantedSet := make(map[string]bool, len(wanted))
	for _, g := range wanted {
		wantedSet[strings.ToLower(strings.TrimSpace(g))] = true
	}
	useAutoMarker := len(wantedSet) > 0

	campaignsInPool := make(map[string]*PoolEntry)
	for _, e := range pool {
		for _, ref := range e.Campaigns {
			if _, exists := campaignsInPool[ref.ID]; !exists {
				campaignsInPool[ref.ID] = e
			}
		}
	}

	pickedCampaignIDs := make(map[string]bool)
	if pick != nil {
		for _, ref := range pick.Campaigns {
			pickedCampaignIDs[ref.ID] = true
		}
	}

	// shown applies the gates every row has to pass.
	shown := func(c twitch.DropCampaign) bool {
		if c.Status != "" && c.Status != "ACTIVE" {
			return false
		}
		if !c.EndAt.IsZero() && !c.EndAt.After(time.Now()) {
			return false
		}
		// wanted_games strict whitelist — same gate as the Selector.
		// When the user has explicit priority games set, the UI shouldn't
		// surface campaigns from other games (they're not farmable anyway
		// per the strict filter, so listing them is noise).
		if useAutoMarker && !wantedSet[strings.ToLower(strings.TrimSpace(c.GameName))] {
			return false
		}
		return true
	}

	// blockOf classifies a campaign that cannot be farmed; "" means it takes
	// the regular row path below.
	//
	// A wanted-game campaign that cannot be farmed is now surfaced
	// instead of silently dropped, so the user can see WHY. Both gates
	// (eligibility — same parity as Selector.filterEligibleCampaigns —
	// and "nothing watchable") feed one classification:
	//
	//   BLOCKED = the user has to act (game account not linked). Shown
	//             prominently, because this silently costs drops.
	//   IDLE    = harmless: every drop already claimed, or nothing in
	//             its time window right now. No action needed.
	//
	// Campaigns of games that are NOT in the wanted list keep being
	// hidden — surfacing those would just be noise. Disabled and
	// completed campaigns keep their own status.
	blockOf := func(c twitch.DropCampaign) (status, reason string) {
		if cfg.IsCampaignDisabled(c.ID) || cfg.IsCampaignCompleted(c.ID) {
			return "", ""
		}
		// Campaigns with no watchable drops (sub-only, or all drops claimed)
		// can't be farmed.
		hasWatchable := false
		for _, d := range c.Drops {
			if d.RequiredMinutesWatched > 0 && !d.IsClaimed {
				hasWatchable = true
				break
			}
		}
		if skip := rewardSkipReason(cfg, c); skip != "" {
			return "IDLE", "skipped: " + skip
		}
		if !c.IsAccountConnected && !hasBadgeOrEmoteBenefit(c) {
			return "BLOCKED", "account not linked"
		}
		if !hasWatchable {
			return "IDLE", "nothing open"
		}
		return "", ""
	}

	// Twitch can run two different campaigns under one name for the same
	// game (seen with Rust: a badge-only "Rustmas 2026" next to a six-tier
	// "Rustmas 2026" that was being farmed; and with Escape from Tarkov: a
	// ten-drop "Winter Drops" day next to a five-drop one of the same name).
	// It also returns N copies of one campaign under different IDs, each with
	// one allowed channel (streamer-exclusive drops), and those should stay
	// one row. Copies have the same drop ladder, different campaigns do not,
	// so there is one row per name and ladder. It goes to the campaign
	// closest to being farmed, and to the first in the list when they are
	// equal. A campaign being watched always has its own row.
	//
	// Same precedence as the status switch below, disabled before completed.
	const pickedRank = 5
	rowRank := func(c twitch.DropCampaign) int {
		switch {
		case cfg.IsCampaignDisabled(c.ID):
			return 2
		case cfg.IsCampaignCompleted(c.ID):
			return 1
		case pickedCampaignIDs[c.ID]:
			return pickedRank
		case campaignsInPool[c.ID] != nil:
			return 4
		default:
			return 3
		}
	}
	regularNames := make(map[string]bool)   // names with a regular row, hides their IDLE/BLOCKED ones
	regularRowID := make(map[string]string) // rowKey -> ID that gets the row
	regularRank := make(map[string]int)
	for _, c := range campaigns {
		if !shown(c) {
			continue
		}
		if status, _ := blockOf(c); status != "" {
			continue
		}
		regularNames[c.Name] = true
		if key, rank := rowKey(c), rowRank(c); rank > regularRank[key] {
			regularRank[key] = rank
			regularRowID[key] = c.ID
		}
	}

	queueIdx := 1
	seenIDs := make(map[string]bool)
	seenBlockedNames := make(map[string]bool) // dedup sub-only campaign noise (e.g. 9× "S5 Support ABI Partners")
	for _, c := range campaigns {
		if !shown(c) {
			continue
		}

		if blockStatus, blockReason := blockOf(c); blockStatus != "" {
			if !useAutoMarker {
				// No wanted list configured — keep the previous behaviour
				// of hiding non-farmable campaigns entirely.
				continue
			}
			if regularNames[c.Name] || seenBlockedNames[c.Name] {
				continue
			}
			seenBlockedNames[c.Name] = true
			row := campaignToRow(c, pinnedID)
			row.Status = blockStatus
			row.BlockReason = blockReason
			idle = append(idle, row)
			continue
		}

		// Of N copies of one campaign show only the one chosen above, plus any
		// other that is being watched. The selector still considers all of
		// them; this is purely a UI dedup.
		if seenIDs[c.ID] || (regularRowID[rowKey(c)] != c.ID && rowRank(c) != pickedRank) {
			continue
		}
		seenIDs[c.ID] = true

		row := campaignToRow(c, pinnedID)
		if useAutoMarker && !wantedSet[strings.ToLower(strings.TrimSpace(c.GameName))] {
			row.IsAutoDiscovered = true
		}

		switch {
		case cfg.IsCampaignDisabled(c.ID):
			row.Status = "DISABLED"
			active = append(active, row)
		case cfg.IsCampaignCompleted(c.ID):
			row.Status = "COMPLETED"
			active = append(active, row)
		case pickedCampaignIDs[c.ID]:
			row.Status = "ACTIVE"
			row.QueueIndex = queueIdx
			queueIdx++
			if pick != nil {
				row.ChannelLogin = pick.ChannelLogin
			}
			active = append(active, row)
		case campaignsInPool[c.ID] != nil:
			row.Status = "QUEUED"
			row.QueueIndex = queueIdx
			queueIdx++
			queued = append(queued, row)
		default:
			row.Status = "IDLE"
			idle = append(idle, row)
		}
	}

	return active, queued, idle
}

// rowKey tells copies of one campaign (same name, same drop ladder) from
// different campaigns that merely share a name.
func rowKey(c twitch.DropCampaign) string {
	var ladder []int
	for _, d := range c.Drops {
		if d.RequiredMinutesWatched > 0 {
			ladder = append(ladder, d.RequiredMinutesWatched)
		}
	}
	sort.Ints(ladder)
	return fmt.Sprint(c.Name, "|", ladder)
}

// campaignToRow projects a DropCampaign into the ActiveDrop UI shape.
// Status / QueueIndex / ChannelLogin are filled in by BuildRows after
// it decides the row's bucket.
func campaignToRow(c twitch.DropCampaign, pinnedID string) ActiveDrop {
	var dropName, dropID string
	var progress, required int
	for _, d := range c.Drops {
		if d.RequiredMinutesWatched <= 0 || d.IsClaimed {
			continue
		}
		dropName = d.BenefitName
		if dropName == "" {
			dropName = d.Name
		}
		dropID = d.ID
		progress = d.CurrentMinutesWatched
		required = d.RequiredMinutesWatched
		break
	}

	claimed, watchable := claimedCounts(c) // local: "x/y received" display

	row := ActiveDrop{
		CampaignID:         c.ID,
		CampaignName:       c.Name,
		GameName:           c.GameName,
		DropName:           dropName,
		DropID:             dropID,
		Progress:           progress,
		Required:           required,
		EndAt:              c.EndAt,
		IsEnabled:          true,
		IsAccountConnected: c.IsAccountConnected,
		IsPinned:           c.ID == pinnedID && pinnedID != "",
		ClaimedDrops:       claimed,
		WatchableDrops:     watchable,
	}
	row.recomputeDerived()
	return row
}

// recomputeDerived recalculates Percent and EtaMinutes from Progress and
// Required. Both are pure functions of those two fields, so storing them
// independently invites divergence: a progress event that advances
// Progress without recomputing Percent/EtaMinutes (e.g. when Required was
// momentarily 0) leaves the row showing a stale "248/300min (88%)" where
// the percentage no longer matches the minutes. Every writer of Progress
// or Required MUST call this before the row is published so the three
// fields can never disagree on screen.
func (d *ActiveDrop) recomputeDerived() {
	if d.Required <= 0 {
		d.Percent = 0
		d.EtaMinutes = 0
		return
	}
	pct := (d.Progress * 100) / d.Required
	if pct > 100 {
		pct = 100
	}
	d.Percent = pct
	eta := d.Required - d.Progress
	if eta < 0 {
		eta = 0
	}
	d.EtaMinutes = eta
}

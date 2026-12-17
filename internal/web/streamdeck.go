package web

import (
	"net/http"
	"strings"
	"time"

	"github.com/miwi/twitchpoint/internal/channels"
	"github.com/miwi/twitchpoint/internal/drops"
	"github.com/miwi/twitchpoint/internal/twitch"
)

// /api/streamdeck is a compact, read-only summary for glanceable clients
// (the Stream Deck plugin in streamdeck/). Everything a key needs is
// pre-computed here so the client never has to re-implement the selector's
// priority rules or the campaign maths. Field names are a contract with
// that plugin — rename them together. (local)

// StreamDeckSummary is the /api/streamdeck response.
type StreamDeckSummary struct {
	Version     string             `json:"version"`
	GeneratedAt time.Time          `json:"generated_at"`
	Watching    *StreamDeckChannel `json:"watching"`
	// AlsoWatching lists the other channels the points rotation is
	// currently watching (Twitch allows two concurrent watch slots).
	AlsoWatching []string        `json:"also_watching"`
	Drop         *StreamDeckDrop `json:"drop"`
	NextGame     *StreamDeckGame `json:"next_game"`
	// Prime is the free Prime sub credit; null until Twitchpoint has read
	// it once (or on a server that can't). Read-only: nothing subscribes.
	Prime *StreamDeckPrime `json:"prime"`
}

// StreamDeckPrime is the viewer's Prime sub-credit state.
type StreamDeckPrime struct {
	HasPrime  bool `json:"has_prime"`
	Available bool `json:"available"` // the free sub can be spent now
	// RenewsAt is when a spent credit comes back; null if unknown.
	RenewsAt *time.Time      `json:"renews_at"`
	Subs     []StreamDeckSub `json:"subs"` // Prime subs on tracked channels
	// CheckedAt is when Twitch was last asked (every ~15 min).
	CheckedAt time.Time `json:"checked_at"`
}

// StreamDeckSub is one channel subbed with the Prime credit.
type StreamDeckSub struct {
	Channel string     `json:"channel"`
	EndsAt  *time.Time `json:"ends_at"`
}

// primeSummary converts the points-service read into the JSON shape.
func primeSummary(st *twitch.PrimeStatus, at time.Time) *StreamDeckPrime {
	if st == nil {
		return nil
	}
	p := &StreamDeckPrime{HasPrime: st.HasPrime, Available: st.Available, Subs: []StreamDeckSub{}, CheckedAt: at.UTC()}
	if !st.RenewsAt.IsZero() {
		t := st.RenewsAt.UTC()
		p.RenewsAt = &t
	}
	for _, sub := range st.Subs {
		x := StreamDeckSub{Channel: sub.Channel}
		if !sub.EndsAt.IsZero() {
			t := sub.EndsAt.UTC()
			x.EndsAt = &t
		}
		p.Subs = append(p.Subs, x)
	}
	return p
}

// StreamDeckChannel is the channel shown on the "Watching" key.
type StreamDeckChannel struct {
	Login        string `json:"login"`
	DisplayName  string `json:"display_name"`
	Game         string `json:"game"`
	IsDropTarget bool   `json:"is_drop_target"` // this is the channel farming the active drop
	// StreakCount is the watch streak on this channel; null when unknown.
	StreakCount *int `json:"streak_count"`
}

// StreamDeckDrop is the drop currently being farmed, plus its campaign.
type StreamDeckDrop struct {
	Campaign string `json:"campaign"`
	Game     string `json:"game"`
	Channel  string `json:"channel"`

	Name     string `json:"name"`
	Progress int    `json:"progress"`
	Required int    `json:"required"`
	Percent  int    `json:"percent"`

	Position int `json:"position"` // "drop 4 of 5"
	Total    int `json:"total"`
	Claimed  int `json:"claimed"`

	Next *drops.OutlookDrop `json:"next"`

	CampaignRemainingMinutes int       `json:"campaign_remaining_minutes"`
	CampaignEndsAt           time.Time `json:"campaign_ends_at"`
	FinishesAfterCampaignEnd bool      `json:"finishes_after_campaign_end"`
	Unreachable              int       `json:"unreachable"`
	// Estimated is false when the per-drop campaign data wasn't cached and
	// the numbers above come from the row alone (no next drop, ETA = this
	// drop only).
	Estimated bool `json:"estimated"`
}

// StreamDeckGame is the "next priority game" key.
type StreamDeckGame struct {
	Game     string `json:"game"`
	Campaign string `json:"campaign,omitempty"`
	// Source is "queue" when a channel is live for the campaign (this is
	// what the farmer will switch to), or "offline" when the campaign is
	// running but nobody is streaming it right now.
	Source string `json:"source"`
	Rank   int    `json:"rank"` // 1-based position in wanted_games, 0 if not listed
}

func (s *Server) handleStreamDeck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// No CORS header on purpose: the Stream Deck plugin fetches from
	// Node.js, and the summary (watched channels, Prime state) should not
	// be readable by arbitrary web pages open in the user's browser.
	w.Header().Set("Cache-Control", "no-store")

	sum := buildStreamDeckSummary(
		s.farmer.GetActiveDrops(),
		s.farmer.GetChannels(),
		s.farmer.Config().GetGamesToWatch(),
		s.farmer.GetCampaign,
		time.Now(),
	)
	sum.Version = Version
	sum.Prime = primeSummary(s.farmer.PrimeStatus())
	jsonResponse(w, sum)
}

func buildStreamDeckSummary(
	rows []drops.ActiveDrop,
	chans []channels.Snapshot,
	wanted []string,
	campaign func(id string) (twitch.DropCampaign, bool),
	now time.Time,
) StreamDeckSummary {
	sum := StreamDeckSummary{GeneratedAt: now.UTC(), AlsoWatching: []string{}}

	norm := func(g string) string { return strings.ToLower(strings.TrimSpace(g)) }
	rank := make(map[string]int, len(wanted))
	for i, g := range wanted {
		if _, dup := rank[norm(g)]; !dup {
			rank[norm(g)] = i + 1
		}
	}
	rankOf := func(g string) int { return rank[norm(g)] }

	// Active drop = first ACTIVE row (BuildRows orders by QueueIndex).
	var active *drops.ActiveDrop
	for i := range rows {
		if rows[i].Status == "ACTIVE" {
			active = &rows[i]
			break
		}
	}

	// Watching: the drop channel if it's being watched, else the first
	// watched channel (GetChannels sorts watching first).
	for _, ch := range chans {
		if !ch.IsWatching {
			continue
		}
		isTarget := active != nil && strings.EqualFold(ch.Login, active.ChannelLogin)
		c := &StreamDeckChannel{Login: ch.Login, DisplayName: ch.DisplayName, Game: ch.GameName, IsDropTarget: isTarget, StreakCount: streakCountPtr(ch)}
		if c.DisplayName == "" {
			c.DisplayName = ch.Login
		}
		switch {
		case sum.Watching == nil:
			sum.Watching = c
		case isTarget:
			sum.AlsoWatching = append(sum.AlsoWatching, sum.Watching.DisplayName)
			sum.Watching = c
		default:
			sum.AlsoWatching = append(sum.AlsoWatching, c.DisplayName)
		}
	}

	if active != nil {
		d := &StreamDeckDrop{
			Campaign:                 active.CampaignName,
			Game:                     active.GameName,
			Channel:                  active.ChannelLogin,
			Name:                     active.DropName,
			Progress:                 active.Progress,
			Required:                 active.Required,
			Percent:                  active.Percent,
			Claimed:                  active.ClaimedDrops,
			Total:                    active.WatchableDrops,
			CampaignRemainingMinutes: active.EtaMinutes,
			CampaignEndsAt:           active.EndAt,
		}
		d.Position = d.Claimed + 1
		if d.Position > d.Total {
			d.Position = d.Total
		}
		if c, ok := campaign(active.CampaignID); ok {
			o := drops.CampaignOutlook(c, active.DropID, active.Progress, now)
			d.Estimated = true
			d.Position, d.Total, d.Claimed = o.Position, o.Total, o.Claimed
			d.Next = o.Next
			d.CampaignRemainingMinutes = o.RemainingMinutes
			d.FinishesAfterCampaignEnd = o.FinishesAfterCampaignEnd
			d.Unreachable = o.Unreachable
			if o.Current != nil {
				d.Name = o.Current.Name
				d.Progress = o.Current.Progress
				d.Required = o.Current.Required
				if d.Required > 0 {
					d.Percent = min(100, d.Progress*100/d.Required)
				}
			}
		}
		sum.Drop = d
	}

	// Next game: best-ranked campaign of a different game, using the
	// selector's order (wanted_games rank, then earliest end). QUEUED
	// campaigns (a channel is live, the farmer can switch now) win over IDLE
	// ones (campaign exists but nobody is streaming it). Games with no
	// campaign at all are never shown, and neither are BLOCKED rows or IDLE
	// rows that have a BlockReason (everything claimed, filtered, ...).
	curGame := ""
	if active != nil {
		curGame = norm(active.GameName)
	}
	rankOrLast := func(g string) int {
		if r := rankOf(g); r > 0 {
			return r
		}
		return len(wanted) + 1
	}
	pickBest := func(status string) *drops.ActiveDrop {
		var best *drops.ActiveDrop
		for i := range rows {
			r := &rows[i]
			if r.Status != status || r.BlockReason != "" || norm(r.GameName) == curGame {
				continue
			}
			if status == "IDLE" && !hasOpenDrop(r.CampaignID, campaign, now) {
				continue
			}
			if best == nil {
				best = r
				continue
			}
			ra, rb := rankOrLast(r.GameName), rankOrLast(best.GameName)
			if ra < rb || (ra == rb && r.EndAt.Before(best.EndAt)) {
				best = r
			}
		}
		return best
	}
	if best := pickBest("QUEUED"); best != nil {
		sum.NextGame = &StreamDeckGame{Game: best.GameName, Campaign: best.CampaignName, Source: "queue", Rank: rankOf(best.GameName)}
	} else if best := pickBest("IDLE"); best != nil {
		sum.NextGame = &StreamDeckGame{Game: best.GameName, Campaign: best.CampaignName, Source: "offline", Rank: rankOf(best.GameName)}
	}
	return sum
}

// hasOpenDrop reports whether a campaign still has a drop that watching
// can earn right now. An IDLE row can lack a BlockReason although every
// watch-time drop is complete but unclaimed (auto_claim off); that
// campaign is finished, not "next". Unknown campaigns count as open.
func hasOpenDrop(id string, campaign func(string) (twitch.DropCampaign, bool), now time.Time) bool {
	c, ok := campaign(id)
	if !ok {
		return true
	}
	for i := range c.Drops {
		d := &c.Drops[i]
		if d.RequiredMinutesWatched > 0 && !d.IsClaimed && !d.IsComplete() && d.IsEarnable(now, c.Drops) {
			return true
		}
	}
	return false
}

// streakCountPtr turns a snapshot's count into the JSON value: null when
// unknown, so a client never prints a made-up 0.
func streakCountPtr(ch channels.Snapshot) *int {
	if !ch.StreakCountKnown {
		return nil
	}
	n := ch.StreakCount
	return &n
}

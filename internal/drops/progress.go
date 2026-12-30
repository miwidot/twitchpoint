package drops

import (
	"fmt"
	"strings"
	"time"

	"github.com/miwi/twitchpoint/internal/twitch"
)

// SilentPickThreshold is how long a pick can go without
// ApplyProgressUpdate firing (no successful CurrentDrop session, no WS
// progress event) before PollProgressOnce flags it as un-credited and
// kicks it onto the manual cooldown. 3 minutes is past the
// "first 1-2 cycles after fresh pick" Twitch warmup window but well
// under the 15-min full inventory cycle, so the bot drops a stuck pick
// long before the next CheckLoop tick. TDM uses a similar order of
// magnitude (its DROP_VERIFICATION_INTERVAL is in the same range).
const SilentPickThreshold = 3 * time.Minute

// ProgressPollLoop polls DropCurrentSessionContext every 60 seconds for
// the currently picked drop channel. This is the bridge that keeps
// progress in sync when user-drop-events PubSub is silent (which is
// most of the time per TwitchDropsMiner research). Pass the farmer's
// stop channel so the loop exits at shutdown.
func (s *Service) ProgressPollLoop(stopCh <-chan struct{}) {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			s.PollProgressOnce()
		case <-stopCh:
			return
		}
	}
}

// PollProgressOnce queries DropCurrentSession for the current pick and
// applies the result. Idempotent — safe to call frequently.
//
// Per TDM watch_service.py:205 (minute_almost_done): skip the GQL call
// if a WebSocket update arrived in the last 30s — no point re-fetching
// what we just got pushed. Cuts the DropCurrentSession query rate
// roughly in half when WebSocket is healthy.
func (s *Service) PollProgressOnce() {
	s.mu.RLock()
	pickedID := s.currentPickID
	recentUpdate := !s.lastProgressUpdate.IsZero() && time.Since(s.lastProgressUpdate) < 30*time.Second
	s.mu.RUnlock()
	pickedCampID := s.Stall.LastPickCampaignID()

	if pickedID == "" || pickedCampID == "" {
		return
	}
	if recentUpdate {
		// The pick's own campaign is live; a second one it farms may not be.
		s.refreshStaleRows("")
		return
	}

	session, err := s.gql.GetCurrentDropSession(pickedID)
	if err != nil {
		// Silent on the UI feed — this happens during stream
		// offline/transition; file log is enough.
		if s.writeLogFile != nil {
			s.writeLogFile(fmt.Sprintf("[Drops/Poll] CurrentDrop fetch failed for pick=%s campaign=%s: %v",
				pickedID, pickedCampID, err))
		}
		return
	}
	if session == nil {
		// Twitch reports no active drop session for this channel.
		// Two common causes: (1) drop just hit 100% and Twitch is
		// silent until inventory advances; (2) the pick is genuinely
		// not crediting (stale broadcast, anti-cheat soft-throttle,
		// daily-rolling campaign without a fresh slot, …).
		//
		// LastProgressUpdate is reset at end of ApplyPick and again
		// on every ApplyProgressUpdate, so silentFor measures
		// "wall-clock time since the last good signal for THIS pick".
		// Past SilentPickThreshold, push the pick onto the manual
		// cooldown and re-run ProcessDrops out-of-band — the next
		// queued campaign gets the slot without waiting for the
		// 15-min CheckLoop.
		s.mu.RLock()
		silentFor := time.Since(s.lastProgressUpdate)
		s.mu.RUnlock()

		if silentFor > SilentPickThreshold {
			s.log("[Drops/Poll] pick=%s silent %v — manual cooldown 15min, re-picking",
				pickedID, silentFor.Round(time.Second))
			s.Stall.SetManual(pickedID, 15*time.Minute)
			go s.ProcessDrops()
			return
		}

		if s.writeLogFile != nil {
			s.writeLogFile(fmt.Sprintf("[Drops/Poll] no session for pick=%s campaign=%s — Twitch returned nil (%v silent, threshold %v)",
				pickedID, pickedCampID, silentFor.Round(time.Second), SilentPickThreshold))
		}
		return
	}

	owned := s.campaignOwnsDrop(pickedCampID, session.DropID)
	progress, done := progressFromSession(pickedCampID, session, owned)
	if owned {
		s.ApplyProgressUpdate(progress)
		s.refreshStaleRows("")
	} else {
		// The session's minutes belong to a sibling campaign's drop, not
		// the pick's: on Rocket League "Drop Rush" the session reported
		// 8584 minutes while the picked drop needs 60. Writing them onto
		// the pick's row showed 8584/60 (100%, 0 min left). Keep the
		// pick's progress from the inventory; only record that the channel
		// is alive so the silent-pick re-pick doesn't fire.
		s.mu.Lock()
		s.lastProgressUpdate = time.Now()
		s.mu.Unlock()
		s.refreshStaleRows(fmt.Sprintf("session drop %s (%d/%d min) is not part of campaign %s — ignored",
			session.DropID, session.CurrentMinutesWatched, session.RequiredMinutesWatched, pickedCampID))
	}

	// When poll says the current drop is at 100%, do TWO things:
	// 1. Try MarkCompletedIfFinishedExternally — fetches inventory + only
	//    marks completed if the campaign is genuinely no longer in
	//    progress (i.e., user really finished all drops). For multi-drop
	//    campaigns where one drop is done but more are pending, the
	//    campaign WILL still be in inventory progress, so it stays
	//    un-completed.
	// 2. Trigger processDrops so the selector re-evaluates (next drop
	//    in queue gets picked if this one is done, etc).
	if done {
		if s.writeLogFile != nil {
			s.writeLogFile(fmt.Sprintf("[Drops/Poll] drop complete on campaign %s (%d/%d)",
				pickedCampID, session.CurrentMinutesWatched, session.RequiredMinutesWatched))
		}
		go func() {
			s.MarkCompletedIfFinishedExternally(pickedCampID)
			s.ProcessDrops()
		}()
	}
}

// claimViaPubSub performs the actual ClaimDrop call for a PubSub-driven
// claim event, gated by the AutoClaim config flag. Extracted so unit
// tests can swap the claimer for a stub and verify the gate without
// having to drive the full HandleDropClaim flow (sleeps + polling).
func (s *Service) claimViaPubSub(claimer dropClaimer, instanceID string) {
	if !s.cfg.GetAutoClaim() {
		s.log("[Drops/WS] AutoClaim disabled — skipping claim for instance %s (claim manually via Twitch)", instanceID)
		return
	}
	if err := claimer.ClaimDrop(instanceID); err != nil {
		s.log("[Drops/WS] Failed to claim drop: %v", err)
		return
	}
	s.log("[Drops/WS] Claimed drop instance %s", instanceID)
}

// HandleDropClaim is the sequential, TDM-aligned drop-claim flow. It:
//  1. Claims the drop (synchronous — must succeed before we re-evaluate state)
//  2. Sleeps 4s (Twitch's backend takes a moment to advance the drop session)
//  3. Polls DropCurrentSession up to 8× (with 2s sleep) waiting for the
//     dropID to change — i.e. Twitch has advanced to the next drop in
//     the campaign or the campaign is now done
//  4. Triggers processDrops to re-pick / mark completed
//
// This sequencing prevents the v1.8.0 race where parallel claim +
// processDrops goroutines saw stale unclaimed state.
//
// When the AutoClaim config flag is false, step 1 is skipped — the
// PubSub claim event is logged and the rest of the flow continues so
// session progression is still observed correctly. The claimable drop
// sits in inventory until the user claims it manually via Twitch.tv.
func (s *Service) HandleDropClaim(data twitch.DropClaimData) {
	if data.DropInstanceID != "" {
		s.claimViaPubSub(s.gql, data.DropInstanceID)
	}

	// Wait for Twitch to advance the session.
	time.Sleep(4 * time.Second)

	s.mu.RLock()
	pickedID := s.currentPickID
	s.mu.RUnlock()

	if pickedID != "" && data.DropID != "" {
		for i := 0; i < 8; i++ {
			session, err := s.gql.GetCurrentDropSession(pickedID)
			if err != nil {
				break
			}
			if session == nil || session.DropID != data.DropID {
				// Either no more session for this channel (campaign done)
				// or session has advanced to the next drop.
				break
			}
			time.Sleep(2 * time.Second)
		}
	}

	s.ProcessDrops()
}

// ApplyProgressUpdate handles a WebSocket drop-progress event by
// updating the in-memory ActiveDrops slice (so the web/TUI sees the
// new value within 1 second instead of waiting for the next 15-min
// poll). Also updates the matching channel's HasActiveDrop progress
// for TUI rendering.
//
// Per spec section 6.6: matches by (CampaignID, DropID). When the
// payload's DropID differs from the cached ActiveDrop's drop, the
// cached row's DropName + Required + Progress are all replaced from
// the payload (via a lookup against CampaignCache to find the
// human-readable drop name).
//
// Per TDM message_handlers.py:251 (drop.can_earn before update_minutes):
// skip the update entirely if the campaign is currently disabled or
// completed — the payload is for a drop we shouldn't be earning,
// displaying it would mislead the user.
func (s *Service) ApplyProgressUpdate(data twitch.DropProgressData) {
	s.applyProgress(data, time.Time{})
}

// applyProgress is ApplyProgressUpdate for data that was requested at asOf.
// It drops the data when the row was written after that, and reports whether
// a row was updated. A zero asOf means the data is current.
func (s *Service) applyProgress(data twitch.DropProgressData, asOf time.Time) bool {
	// can_earn equivalent: skip if campaign isn't currently farmable.
	if s.cfg.IsCampaignDisabled(data.CampaignID) || s.cfg.IsCampaignCompleted(data.CampaignID) {
		return false
	}
	// Resolve the payload's drop name from the campaign cache so the UI
	// can show "DROP 6" instead of stale "DROP 1" when Twitch's session
	// has advanced to a later drop in a multi-drop campaign.
	resolvedName := ""
	resolvedRequired := data.RequiredMinutesWatched
	s.mu.RLock()
	if c, ok := s.campaignCache[data.CampaignID]; ok {
		for _, d := range c.Drops {
			if d.ID == data.DropID {
				resolvedName = d.BenefitName
				if resolvedName == "" {
					resolvedName = d.Name
				}
				if resolvedRequired == 0 && d.RequiredMinutesWatched > 0 {
					resolvedRequired = d.RequiredMinutesWatched
				}
				break
			}
		}
	}
	s.mu.RUnlock()

	s.mu.Lock()
	if !asOf.IsZero() && (s.rowsBuiltAt.After(asOf) || s.rowUpdatedAt[data.CampaignID].After(asOf)) {
		s.mu.Unlock()
		return false
	}
	updated := false
	// dropChanged: the event is for a different drop than the row showed,
	// so the previous drop's name must not be carried over to it.
	dropChanged := false
	for i := range s.activeDrops {
		if s.activeDrops[i].CampaignID != data.CampaignID {
			continue
		}
		// If the cached row already targets a different drop, swap to the new one.
		if data.DropID != "" {
			prev := s.activeDrops[i].DropID
			dropChanged = prev != "" && prev != data.DropID
			if resolvedName != "" {
				s.activeDrops[i].DropName = resolvedName
			} else if dropChanged {
				// Moved to a drop we have no name for: don't keep the
				// previous drop's name next to the new ID.
				s.activeDrops[i].DropName = ""
			}
			s.activeDrops[i].DropID = data.DropID
		}
		if resolvedRequired > 0 {
			s.activeDrops[i].Required = resolvedRequired
		}
		s.activeDrops[i].Progress = data.CurrentMinutesWatched
		// Percent + EtaMinutes are derived from Progress/Required — always
		// recompute them together so the row can't show a stale percentage
		// next to fresh minutes (the "248/300min (88%)" display bug).
		s.activeDrops[i].recomputeDerived()
		updated = true
		break
	}
	// IMPORTANT: live WS/poll progress events must NOT touch the stall
	// baseline (StallTracker.SnapshotPick is the only writer). If we
	// shifted it forward here between cycles, healthy channels would
	// register as stalled at the next StallTracker.Apply.

	// Mark the timestamp so PollProgressOnce can skip its GQL call if a
	// fresh WS event already updated the same data (TDM
	// minute_almost_done). Only the pick's own campaign counts: minutes of a
	// second campaign the channel farms say nothing about the first one.
	if updated {
		if s.rowUpdatedAt == nil {
			s.rowUpdatedAt = make(map[string]time.Time)
		}
		s.rowUpdatedAt[data.CampaignID] = time.Now()
		if s.currentPickCampID == "" || s.currentPickCampID == data.CampaignID {
			s.lastProgressUpdate = time.Now()
		}
	}
	s.mu.Unlock()

	if updated {
		if s.writeLogFile != nil {
			s.writeLogFile(fmt.Sprintf("[Drops/WS] progress: campaign=%s drop=%s %d minutes",
				data.CampaignID, data.DropID, data.CurrentMinutesWatched))
		}

		// Mirror to picked channel's drop info so TUI shows the live
		// value. When the campaign advances to a new drop (e.g., drop 1
		// done → drop 2 starts), the resolved name/required from the
		// payload differ from the channel's previously-stored
		// snap.DropName/snap.DropRequired. Use the resolved values, not
		// the stale snap values, so the TUI / channel view stays in
		// sync with the activeDrops table.
		nextName := resolvedName
		nextRequired := resolvedRequired
		// A websocket event can be for a sibling campaign's drop (resolved
		// via LookupCampaignByDropID); don't paint its minutes onto the
		// channel that is farming a different campaign. The pick's campaign
		// is read with the pick itself (both committed together in
		// processOnce), not from the stall baseline, which is only
		// snapshotted later in the cycle.
		s.mu.RLock()
		pickedCh, pickedCamp := s.currentPickID, s.currentPickCampID
		s.mu.RUnlock()
		if pickedCamp != "" && pickedCamp != data.CampaignID {
			pickedCh = ""
		}
		if pickedCh != "" {
			if ch, ok := s.channels.Get(pickedCh); ok {
				snap := ch.Snapshot()
				if snap.HasActiveDrop {
					// The channel's name is only a valid fallback for a cache
					// miss on the same drop; after a drop change it belongs
					// to the previous drop, so leave the name blank.
					if nextName == "" && !dropChanged {
						nextName = snap.DropName
					}
					if nextRequired <= 0 {
						nextRequired = snap.DropRequired
					}
					ch.SetDropInfo(nextName, data.CurrentMinutesWatched, nextRequired)
				}
			}
		}
	}
	return updated
}

// LookupCampaignByDropID searches the cached inventory for the campaign
// that owns the given drop ID. Returns "" if the drop is not in the
// current cache (e.g., a fresh inventory cycle hasn't run yet).
func (s *Service) LookupCampaignByDropID(dropID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, c := range s.campaignCache {
		for _, d := range c.Drops {
			if d.ID == dropID {
				return c.ID
			}
		}
	}
	return ""
}

// rowFreshFor is how long a row counts as live after its last update. It is
// just under the 60s poll interval, so a row without live minutes of its own
// is read from the inventory on every poll.
const rowFreshFor = 50 * time.Second

// staleActiveRows returns the campaigns being farmed whose row got no live
// minutes lately, with the drop each row shows (campaign ID -> drop ID).
func (s *Service) staleActiveRows() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	stale := make(map[string]string)
	for _, r := range s.activeDrops {
		if r.Status == "ACTIVE" && r.DropID != "" && time.Since(s.rowUpdatedAt[r.CampaignID]) > rowFreshFor {
			stale[r.CampaignID] = r.DropID
		}
	}
	return stale
}

// refreshStaleRows keeps every farmed row live. Twitch's session names one
// drop per channel, but a channel can farm several campaigns at once, and the
// session can also name a campaign that isn't farmed at all. Such a row would
// stand still until the next 15-minute cycle although it is being credited.
// One Inventory query a minute gives the real minutes for all of them; a row
// without an inventory value is kept. note is logged in front of the result.
//
// The query runs outside the mutex, so a progress event or an inventory cycle
// can write a row in the meantime; asOf keeps the older answer from undoing it.
//
// Logging: a successful refresh is only written when the caller passed a note,
// because the healthy path runs every minute and would flood the file log. A
// failed inventory read is ALWAYS written — it leaves rows standing still, and
// without a line there would be no trace of it anywhere.
func (s *Service) refreshStaleRows(note string) {
	asOf := time.Now()
	stale := s.staleActiveRows()
	msg := note
	readFailed := false
	if len(stale) > 0 {
		inv, err := s.gql.GetInventoryInProgress()
		if err != nil {
			readFailed = true
			msg += fmt.Sprintf("; inventory read failed, %d row(s) kept: %v", len(stale), err)
		} else {
			msg += s.applyInventoryToRows(stale, inv, asOf)
		}
	}
	if (note != "" || readFailed) && s.writeLogFile != nil {
		s.writeLogFile("[Drops/Poll] " + strings.TrimPrefix(msg, "; "))
	}
}

// applyInventoryToRows writes the minutes of an inventory requested at asOf to
// the given rows and returns a short summary for the log. Rows written after
// asOf are newer and stay as they are.
func (s *Service) applyInventoryToRows(rows map[string]string, inv []twitch.DropCampaign, asOf time.Time) string {
	summary := ""
	for i := range inv {
		dropID, ok := rows[inv[i].ID]
		if !ok {
			continue
		}
		if p, ok := liveDropProgress(inv[i].ID, dropID, &inv[i]); ok {
			if s.applyProgress(p, asOf) {
				summary += fmt.Sprintf("; inventory: %d/%d", p.CurrentMinutesWatched, p.RequiredMinutesWatched)
			} else {
				summary += "; row changed meanwhile, inventory value dropped"
			}
		}
	}
	if summary == "" {
		return "; no inventory value for the shown drop, row kept"
	}
	return summary
}

// liveDropProgress returns the inventory minutes of the drop a row shows.
// Once that drop is full (or claimed) it moves on to the next one that can be
// earned now, the one with the fewest required minutes; when there is none the
// row keeps its drop until the next inventory cycle rebuilds it.
func liveDropProgress(campaignID, dropID string, inv *twitch.DropCampaign) (twitch.DropProgressData, bool) {
	if inv == nil || dropID == "" {
		return twitch.DropProgressData{}, false
	}
	now := time.Now()
	var shown, next *twitch.TimeBasedDrop
	for i := range inv.Drops {
		d := &inv.Drops[i]
		if d.ID == dropID {
			shown = d
		}
		if d.IsEarnable(now, inv.Drops) && !d.IsComplete() && (next == nil || d.RequiredMinutesWatched < next.RequiredMinutesWatched) {
			next = d
		}
	}
	if shown == nil {
		return twitch.DropProgressData{}, false
	}
	if (shown.IsClaimed || shown.IsComplete()) && next != nil {
		shown = next
	}
	return twitch.DropProgressData{
		CampaignID:             campaignID,
		DropID:                 shown.ID,
		CurrentMinutesWatched:  shown.CurrentMinutesWatched,
		RequiredMinutesWatched: shown.RequiredMinutesWatched,
	}, true
}

func (s *Service) campaignOwnsDrop(campaignID, dropID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.campaignCache[campaignID].Drops {
		if d.ID == dropID {
			return true
		}
	}
	return false
}

// Twitch's session can name a drop from a sibling campaign of the same game.
// Its minutes still track the watched channel, but its drop ID and required
// minutes belong to the other campaign and must not drive completion.
func progressFromSession(pickedCampID string, session *twitch.CurrentDropSession, ownedByPick bool) (twitch.DropProgressData, bool) {
	p := twitch.DropProgressData{
		CampaignID:            pickedCampID,
		CurrentMinutesWatched: session.CurrentMinutesWatched,
	}
	if !ownedByPick {
		return p, false
	}
	p.DropID = session.DropID
	p.RequiredMinutesWatched = session.RequiredMinutesWatched
	done := session.RequiredMinutesWatched > 0 && session.CurrentMinutesWatched >= session.RequiredMinutesWatched
	return p, done
}

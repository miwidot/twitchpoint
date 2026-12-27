package config

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const defaultConfigFile = "config.json"

// ChannelEntry holds per-channel config.
type ChannelEntry struct {
	ID       string `json:"id,omitempty"` // Twitch channel ID (persisted, survives renames)
	Login    string `json:"login"`
	Priority int    `json:"priority"` // 1 = always watch, 2 = rotate (default)
}

// Config holds the application configuration.
//
// Concurrency: all public methods acquire mu (Lock for mutators,
// RLock for readers). Slice getters return defensive copies — callers
// can iterate without holding the lock. Save() takes RLock during
// marshal and writes via temp-file + atomic rename. Internal callers
// that already hold mu use the *Locked helpers.
//
// The mu field is intentionally lowercase so encoding/json skips it
// (sync.RWMutex zero-value is fine — no init needed).
type Config struct {
	AuthToken          string         `json:"auth_token"`
	Channels           []string       `json:"channels,omitempty"`            // legacy: simple list
	ChannelConfigs     []ChannelEntry `json:"channel_configs,omitempty"`     // new: with priority
	WebEnabled         bool           `json:"web_enabled"`                   // enable web UI
	WebPort            int            `json:"web_port"`                      // web server port (default 8080)
	WebBind            string         `json:"web_bind,omitempty"`            // web bind address (default 127.0.0.1; set to 0.0.0.0 for LAN access)
	IrcEnabled         bool           `json:"irc_enabled"`                   // enable IRC for viewer presence (default true)
	DropsEnabled       bool           `json:"drops_enabled"`                 // enable drop mining (default true)
	AutoClaim          bool           `json:"auto_claim"`                    // claim 100%-complete drops automatically (default true)
	SkipBadgeEmote     bool           `json:"skip_badge_emote"`              // ignore campaigns that award badges or emotes (default false)
	BadgeEmoteLast     bool           `json:"badge_emote_last"`              // farm badge/emote-only campaigns only when no normal campaign has a live channel (default false; ignored when skip_badge_emote is on)
	SkipSubRewards     bool           `json:"skip_sub_rewards"`              // ignore campaigns containing subscription-gated rewards (default false)
	DisabledCampaigns  []string       `json:"disabled_campaigns,omitempty"`  // campaign IDs to skip
	CompletedCampaigns []string       `json:"completed_campaigns,omitempty"` // campaign IDs already fully claimed
	PinnedCampaignID   string         `json:"pinned_campaign_id,omitempty"`  // v1.7.0 (deprecated v1.8.0; ignored by selector but kept for backward compat)
	GamesToWatch       []string       `json:"games_to_watch,omitempty"`      // v1.8.0 ordered priority list of game names; empty = remaining_time fallback
	// DropsPreferChannels lists channel logins to pick first for drops, top
	// wins. Applied after the games_to_watch order and before campaign end
	// time and viewer count; empty = no preference.
	DropsPreferChannels []string `json:"drops_prefer_channels,omitempty"`
	// ClaimedDrops is our own record of drops we have observed as claimed:
	// drop ID → RFC3339 date of the observation. It exists because Twitch's
	// data is not a reliable source once a campaign leaves the in-progress
	// inventory: the dashboard/details payload that replaces it carries NO
	// per-user state (isClaimed=false, currentMinutesWatched=0 on every
	// drop). The gameEventDrops award history normally rescues that, but not
	// for TIERED campaigns whose drops share one benefit ID (MarbleFest,
	// R6S Esports Pack) — a single award can't say WHICH tier was earned, so
	// that signal is deliberately discarded. Result before this record
	// existed: a fully claimed daily campaign looked untouched and was
	// re-farmed until it expired (observed 2026-07-28, MarbleFest Day1,
	// ~6 hours of channel rotation without a single credited minute).
	ClaimedDrops map[string]string `json:"claimed_drops,omitempty"`
	// TVClientMode switches the Twitch identity from the Android app to the
	// Smart-TV client. Needed only to obtain a NEW token: Twitch disabled the
	// Android app's device-code login in September 2026, while the TV client's
	// still works. The trade-off is that TV tokens get `dropCampaigns: null`
	// from ViewerDropsDashboard, so campaign discovery falls back to the
	// slower per-game route and only finds campaigns for games in
	// games_to_watch. Existing Android tokens keep full discovery — leave
	// this off unless you cannot log in. EXPERIMENTAL.
	TVClientMode bool `json:"tv_client_mode,omitempty"`

	path    string       // file path, not serialized
	created bool         // true when Load found no file and wrote a fresh default; not serialized
	mu      sync.RWMutex // guards all mutable fields above; not serialized
	saveMu  sync.Mutex   // serializes Save() — separate from mu so concurrent reads aren't blocked during marshal+rename
}

// Load reads the config from the given path. If path is empty, uses the default.
// Returns a default config if the file doesn't exist.
// Auto-saves if migration adds new fields.
func Load(path string) (*Config, error) {
	if path == "" {
		exe, err := os.Executable()
		if err != nil {
			path = defaultConfigFile
		} else {
			path = filepath.Join(filepath.Dir(exe), defaultConfigFile)
		}
		// If executable-relative doesn't exist, fall back to CWD, and if that
		// doesn't exist either, to the platform's default creation path
		// (%APPDATA%\twitchpoint on Windows, CWD elsewhere).
		if _, err := os.Stat(path); os.IsNotExist(err) {
			path = defaultConfigFile
			if _, err := os.Stat(path); os.IsNotExist(err) {
				path = newConfigPath()
			}
		}
	}

	cfg := &Config{
		path:         path,
		WebEnabled:   true,        // default
		WebPort:      8080,        // default
		WebBind:      "127.0.0.1", // default — localhost-only; set "0.0.0.0" for LAN
		IrcEnabled:   true,        // default
		DropsEnabled: true,        // default
		AutoClaim:    true,        // default
	}

	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		// First run: write the defaults now so the file exists even if the
		// user never completes login. Best effort — an unwritable location
		// must not stop the app (the login Save() will surface the error).
		cfg.created = true
		if serr := cfg.Save(); serr != nil {
			log.Printf("[Config] could not create %s: %v", path, serr)
		}
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}

	// Parse raw JSON to detect missing fields
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	cfg.path = path

	// Set defaults if not in file
	if _, hasWebEnabled := raw["web_enabled"]; !hasWebEnabled {
		cfg.WebEnabled = true
	}
	if _, hasPort := raw["web_port"]; !hasPort {
		cfg.WebPort = 8080
	}
	if _, hasIrc := raw["irc_enabled"]; !hasIrc {
		cfg.IrcEnabled = true
	}
	if _, hasDrops := raw["drops_enabled"]; !hasDrops {
		cfg.DropsEnabled = true
	}
	if _, hasAutoClaim := raw["auto_claim"]; !hasAutoClaim {
		cfg.AutoClaim = true
	}
	if _, hasBind := raw["web_bind"]; !hasBind || strings.TrimSpace(cfg.WebBind) == "" {
		cfg.WebBind = "127.0.0.1"
	}

	// Migrate legacy channels and detect if new fields need to be written.
	// Load is single-goroutine — no lock needed yet.
	needsSave := cfg.migrate()

	// Remove stale exclusive_drops field from config
	if _, hasExclusiveDrops := raw["exclusive_drops"]; hasExclusiveDrops {
		needsSave = true
	}

	// Check if new fields are missing from file
	_, hasWebEnabled := raw["web_enabled"]
	_, hasWebPort := raw["web_port"]
	_, hasIrcEnabled := raw["irc_enabled"]
	_, hasDropsEnabled := raw["drops_enabled"]
	_, hasAutoClaim := raw["auto_claim"]
	if !hasWebEnabled || !hasWebPort || !hasIrcEnabled || !hasDropsEnabled || !hasAutoClaim {
		needsSave = true
	}

	// Auto-save to add new fields to existing config
	if needsSave {
		_ = cfg.Save() // ignore error, not critical
	}

	return cfg, nil
}

// migrate converts legacy Channels list to ChannelConfigs.
// Returns true if any changes were made. Caller is single-goroutine
// (Load), no lock needed.
func (c *Config) migrate() bool {
	if len(c.Channels) == 0 {
		return false
	}
	existing := make(map[string]bool)
	for _, cc := range c.ChannelConfigs {
		existing[cc.Login] = true
	}
	for _, login := range c.Channels {
		login = strings.ToLower(login)
		if !existing[login] {
			c.ChannelConfigs = append(c.ChannelConfigs, ChannelEntry{
				Login:    login,
				Priority: 2, // default to rotation
			})
		}
	}
	c.Channels = nil // clear legacy field
	return true
}

// Save writes the config back to disk using a temp-file + atomic rename
// so concurrent readers (other processes, file watchers) never see a
// torn write.
//
// Two layers of locking:
//   - saveMu serializes the WHOLE Save call (marshal → temp write →
//     rename). Without it, two concurrent Saves can interleave like
//     "A marshal, B marshal, B rename, A rename" — A's older snapshot
//     overwrites B's newer one.
//   - mu.RLock during the marshal so in-memory mutators are blocked
//     from racing with the read but other concurrent readers (UI, web
//     /api/*) can still proceed. Released before the I/O so disk
//     latency doesn't stall live readers.
func (c *Config) Save() error {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()

	c.mu.RLock()
	data, err := json.MarshalIndent(c, "", "  ")
	c.mu.RUnlock()
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	// Write to a temp file in the same directory (so rename stays
	// atomic across the same filesystem) then rename over the target.
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}
	tmpPath := tmp.Name()

	cleanup := func() { _ = os.Remove(tmpPath) }

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("writing temp config: %w", err)
	}
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("closing temp config: %w", err)
	}
	if err := os.Rename(tmpPath, c.path); err != nil {
		cleanup()
		return fmt.Errorf("renaming temp config: %w", err)
	}
	return nil
}

// WasCreated reports whether Load had to create this config because no file
// existed (i.e. this is a fresh install with no prior login). Set once at
// Load and never mutated afterwards — no lock needed.
func (c *Config) WasCreated() bool { return c.created }

// Path returns the config file path. Path is set once at Load and never
// mutated afterwards — no lock needed.
func (c *Config) Path() string {
	return c.path
}

// GetChannelLogins returns all channel logins (defensive copy).
func (c *Config) GetChannelLogins() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	logins := make([]string, len(c.ChannelConfigs))
	for i, cc := range c.ChannelConfigs {
		logins[i] = cc.Login
	}
	return logins
}

// GetChannelEntries returns all channel entries (defensive copy).
func (c *Config) GetChannelEntries() []ChannelEntry {
	c.mu.RLock()
	defer c.mu.RUnlock()
	result := make([]ChannelEntry, len(c.ChannelConfigs))
	copy(result, c.ChannelConfigs)
	return result
}

// UpdateChannelLogin updates the login for a channel identified by ID.
// Returns true if the channel was found and updated.
func (c *Config) UpdateChannelLogin(channelID, newLogin string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, cc := range c.ChannelConfigs {
		if cc.ID == channelID {
			c.ChannelConfigs[i].Login = newLogin
			return true
		}
	}
	return false
}

// SetChannelID sets the ID for a channel identified by login.
func (c *Config) SetChannelID(login, channelID string) {
	login = strings.ToLower(login)
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, cc := range c.ChannelConfigs {
		if cc.Login == login {
			c.ChannelConfigs[i].ID = channelID
			return
		}
	}
}

// GetPriority returns the priority for a channel (1 or 2). Returns 2 if not found.
func (c *Config) GetPriority(login string) int {
	login = strings.ToLower(login)
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, cc := range c.ChannelConfigs {
		if cc.Login == login {
			if cc.Priority == 1 {
				return 1
			}
			return 2
		}
	}
	return 2
}

// SetPriority sets the priority for a channel.
func (c *Config) SetPriority(login string, priority int) bool {
	login = strings.ToLower(login)
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, cc := range c.ChannelConfigs {
		if cc.Login == login {
			c.ChannelConfigs[i].Priority = priority
			return true
		}
	}
	return false
}

// AddChannel adds a channel if not already present.
func (c *Config) AddChannel(login string) bool {
	login = strings.ToLower(login)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, cc := range c.ChannelConfigs {
		if cc.Login == login {
			return false
		}
	}
	c.ChannelConfigs = append(c.ChannelConfigs, ChannelEntry{
		Login:    login,
		Priority: 2,
	})
	return true
}

// RemoveChannel removes a channel. Returns true if found and removed.
func (c *Config) RemoveChannel(login string) bool {
	login = strings.ToLower(login)
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, cc := range c.ChannelConfigs {
		if cc.Login == login {
			c.ChannelConfigs = append(c.ChannelConfigs[:i], c.ChannelConfigs[i+1:]...)
			return true
		}
	}
	return false
}

// IsCampaignDisabled returns true if the campaign ID is in the disabled list.
func (c *Config) IsCampaignDisabled(campaignID string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.isCampaignDisabledLocked(campaignID)
}

// isCampaignDisabledLocked is the unlocked variant for callers that
// already hold mu (mutators that need to dedup-check before append).
func (c *Config) isCampaignDisabledLocked(campaignID string) bool {
	for _, id := range c.DisabledCampaigns {
		if id == campaignID {
			return true
		}
	}
	return false
}

// SetCampaignEnabled adds or removes a campaign ID from the disabled list.
// enabled=true removes from disabled, enabled=false adds to disabled.
func (c *Config) SetCampaignEnabled(campaignID string, enabled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if enabled {
		// Remove from disabled list
		for i, id := range c.DisabledCampaigns {
			if id == campaignID {
				c.DisabledCampaigns = append(c.DisabledCampaigns[:i], c.DisabledCampaigns[i+1:]...)
				return
			}
		}
	} else {
		// Add to disabled list if not already present
		if !c.isCampaignDisabledLocked(campaignID) {
			c.DisabledCampaigns = append(c.DisabledCampaigns, campaignID)
		}
	}
}

// IsCampaignCompleted checks if a campaign has been fully claimed.
func (c *Config) IsCampaignCompleted(campaignID string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.isCampaignCompletedLocked(campaignID)
}

// isCampaignCompletedLocked is the unlocked variant for callers that
// already hold mu (e.g. MarkCampaignCompleted's append guard).
func (c *Config) isCampaignCompletedLocked(campaignID string) bool {
	for _, id := range c.CompletedCampaigns {
		if id == campaignID {
			return true
		}
	}
	return false
}

// MarkCampaignCompleted adds a campaign ID to the completed list.
func (c *Config) MarkCampaignCompleted(campaignID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.isCampaignCompletedLocked(campaignID) {
		c.CompletedCampaigns = append(c.CompletedCampaigns, campaignID)
	}
}

// SetPinnedCampaign atomically sets the pinned campaign. Pass empty string to clear.
// Only one campaign can be pinned at a time — calling this overwrites any previous pin.
func (c *Config) SetPinnedCampaign(campaignID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.PinnedCampaignID = campaignID
}

// IsCampaignPinned returns true if the given campaign is the currently pinned one.
func (c *Config) IsCampaignPinned(campaignID string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.PinnedCampaignID != "" && c.PinnedCampaignID == campaignID
}

// GetPinnedCampaign returns the currently pinned campaign ID, or empty string if none.
func (c *Config) GetPinnedCampaign() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.PinnedCampaignID
}

// GetGamesToWatch returns the ordered wanted-games list (defensive copy).
func (c *Config) GetGamesToWatch() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, len(c.GamesToWatch))
	copy(out, c.GamesToWatch)
	return out
}

// AddGameToWatch appends a game to the end of the priority list if not already present (case-insensitive).
func (c *Config) AddGameToWatch(game string) {
	game = strings.TrimSpace(game)
	if game == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, g := range c.GamesToWatch {
		if strings.EqualFold(g, game) {
			return
		}
	}
	c.GamesToWatch = append(c.GamesToWatch, game)
}

// RemoveGameFromWatch removes a game from the priority list (case-insensitive).
func (c *Config) RemoveGameFromWatch(game string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, g := range c.GamesToWatch {
		if strings.EqualFold(g, game) {
			c.GamesToWatch = append(c.GamesToWatch[:i], c.GamesToWatch[i+1:]...)
			return
		}
	}
}

// MoveGameToWatch shifts a game one position in the priority list.
// direction: -1 = up (toward higher priority), +1 = down. No-op at boundaries.
func (c *Config) MoveGameToWatch(game string, direction int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	idx := -1
	for i, g := range c.GamesToWatch {
		if strings.EqualFold(g, game) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	target := idx + direction
	if target < 0 || target >= len(c.GamesToWatch) {
		return
	}
	c.GamesToWatch[idx], c.GamesToWatch[target] = c.GamesToWatch[target], c.GamesToWatch[idx]
}

// SetGamesToWatch replaces the whole list (used by web API atomic reorder).
// Trims whitespace, dedupes case-insensitively, drops empty entries.
func (c *Config) SetGamesToWatch(games []string) {
	out := make([]string, 0, len(games))
	seen := make(map[string]bool, len(games))
	for _, g := range games {
		key := strings.ToLower(strings.TrimSpace(g))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, strings.TrimSpace(g))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.GamesToWatch = out
}

// GetDropsPreferChannels returns the ordered list of preferred drop channels
// (lowercase logins, defensive copy).
func (c *Config) GetDropsPreferChannels() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return normalizeLogins(c.DropsPreferChannels)
}

// SetDropsPreferChannels replaces the whole list. Accepts plain logins,
// "@login" and channel URLs; invalid entries and duplicates are dropped.
func (c *Config) SetDropsPreferChannels(channels []string) {
	out := normalizeLogins(channels)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.DropsPreferChannels = out
}

// normalizeLogins turns user input into unique lowercase Twitch logins,
// keeping the order. Also applied on read, so a hand-edited config.json may
// contain channel URLs or mixed case.
func normalizeLogins(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		l := strings.ToLower(strings.TrimSpace(raw))
		if i := strings.Index(l, "twitch.tv/"); i >= 0 {
			l = l[i+len("twitch.tv/"):]
		}
		l = strings.TrimPrefix(l, "@")
		if i := strings.IndexAny(l, "/?#"); i >= 0 {
			l = l[:i]
		}
		if !isValidLogin(l) || seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, l)
	}
	return out
}

// isValidLogin reports whether s has the shape of a Twitch login
// (1-25 characters, a-z, 0-9 and underscore).
func isValidLogin(s string) bool {
	if len(s) == 0 || len(s) > 25 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

// UnmarkCampaignCompleted removes a campaign ID from the completed list.
// Used by daily-rolling-campaign scrub when Twitch resets a campaign's drops.
func (c *Config) UnmarkCampaignCompleted(campaignID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, id := range c.CompletedCampaigns {
		if id == campaignID {
			c.CompletedCampaigns = append(c.CompletedCampaigns[:i], c.CompletedCampaigns[i+1:]...)
			return
		}
	}
}

// GetAuthToken returns the OAuth bearer token. Read-side mutex; writes
// go through SetAuthToken (CLI flag handlers, OAuth login flows).
func (c *Config) GetAuthToken() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.AuthToken
}

// SetAuthToken updates the OAuth bearer token. Used by --token CLI
// flag and the device-code OAuth flow at startup.
func (c *Config) SetAuthToken(t string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.AuthToken = t
}

// GetDropsEnabled returns the drops-mining-enabled flag.
func (c *Config) GetDropsEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.DropsEnabled
}

// SetDropsEnabled toggles the drops-mining-enabled flag. The change
// takes effect on the next farmer restart — the running drops loops
// don't honor it dynamically.
func (c *Config) SetDropsEnabled(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.DropsEnabled = v
}

// GetSkipBadgeEmote reports whether badge/emote campaigns are skipped.
func (c *Config) GetSkipBadgeEmote() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.SkipBadgeEmote
}

// SetSkipBadgeEmote toggles skipping of badge/emote campaigns. Live: the
// selector reads it every cycle.
func (c *Config) SetSkipBadgeEmote(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.SkipBadgeEmote = v
}

// GetBadgeEmoteLast reports whether badge/emote-only campaigns are deprioritised.
func (c *Config) GetBadgeEmoteLast() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.BadgeEmoteLast
}

// SetBadgeEmoteLast toggles badge/emote deprioritisation. Live.
func (c *Config) SetBadgeEmoteLast(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.BadgeEmoteLast = v
}

// GetSkipSubRewards reports whether subscription-gated campaigns are skipped.
func (c *Config) GetSkipSubRewards() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.SkipSubRewards
}

// SetSkipSubRewards toggles skipping of subscription-gated campaigns.
func (c *Config) SetSkipSubRewards(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.SkipSubRewards = v
}

// GetAutoClaim returns the auto-claim-enabled flag. When false, the
// inventory cycle skips ClaimDrop calls for 100%-complete drops — the
// user has to claim manually via the Twitch UI. Campaign completion
// detection still works (it goes through inventory state, not the
// local claim mutation), so manually-claimed campaigns are still
// marked completed at the next cycle.
func (c *Config) GetAutoClaim() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.AutoClaim
}

// SetAutoClaim toggles the auto-claim-enabled flag. The change takes
// effect on the next inventory cycle — no farmer restart needed.
func (c *Config) SetAutoClaim(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.AutoClaim = v
}

// GetIrcEnabled returns the IRC-presence-enabled flag.
func (c *Config) GetIrcEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.IrcEnabled
}

// SetIrcEnabled toggles the IRC-presence-enabled flag (restart required).
func (c *Config) SetIrcEnabled(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.IrcEnabled = v
}

// GetWebEnabled returns the web-UI-enabled flag.
func (c *Config) GetWebEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.WebEnabled
}

// SetWebEnabled toggles the web-UI-enabled flag (restart required).
func (c *Config) SetWebEnabled(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.WebEnabled = v
}

// GetWebPort returns the configured web server port.
func (c *Config) GetWebPort() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.WebPort
}

// GetWebBind returns the configured web server bind address.
func (c *Config) GetWebBind() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.WebBind
}

// HasChannel checks if a channel is in the config.
func (c *Config) HasChannel(login string) bool {
	login = strings.ToLower(login)
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, cc := range c.ChannelConfigs {
		if cc.Login == login {
			return true
		}
	}
	return false
}

// --- Claim record (see comment on ClaimedDrops) ---

// IsDropClaimed reports whether we have ever observed this drop as claimed.
func (c *Config) IsDropClaimed(dropID string) bool {
	if dropID == "" {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.ClaimedDrops[dropID]
	return ok
}

// RecordClaimedDrops adds drop IDs to the record, stamped with the current
// date. Returns the IDs that were NEW — the caller uses that both to decide
// whether a Save() is worth the disk write and to append exactly one history
// entry per drop, ever.
//
// Re-recording an already known ID deliberately does NOT refresh its
// timestamp: the stamp marks when we FIRST saw the claim, which is what
// PruneClaimedDrops reasons about.
func (c *Config) RecordClaimedDrops(dropIDs []string) []string {
	if len(dropIDs) == 0 {
		return nil
	}
	stamp := time.Now().UTC().Format(time.RFC3339)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ClaimedDrops == nil {
		c.ClaimedDrops = make(map[string]string, len(dropIDs))
	}
	var added []string
	for _, id := range dropIDs {
		if id == "" {
			continue
		}
		if _, exists := c.ClaimedDrops[id]; !exists {
			c.ClaimedDrops[id] = stamp
			added = append(added, id)
		}
	}
	return added
}

// PruneClaimedDrops drops records older than maxAge and returns how many were
// removed. Daily campaigns mint fresh drop IDs every day, so without pruning
// the record grows without bound (~5 IDs/day for MarbleFest alone).
//
// Pruning is safe for long-running campaigns: while such a campaign is still
// in the in-progress inventory, Twitch keeps reporting its claimed drops as
// claimed, and the recorder re-adds them every cycle. Only IDs that no source
// has mentioned for maxAge disappear — by then their campaign is long expired.
//
// Entries with an unparsable stamp are treated as ancient and removed; that
// only happens if the file was hand-edited.
func (c *Config) PruneClaimedDrops(maxAge time.Duration) int {
	cutoff := time.Now().UTC().Add(-maxAge)
	c.mu.Lock()
	defer c.mu.Unlock()
	removed := 0
	for id, stamp := range c.ClaimedDrops {
		t, err := time.Parse(time.RFC3339, stamp)
		if err != nil || t.Before(cutoff) {
			delete(c.ClaimedDrops, id)
			removed++
		}
	}
	return removed
}

// ClaimedDropCount returns the size of the record (for status output).
func (c *Config) ClaimedDropCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.ClaimedDrops)
}

// GetTVClientMode reports whether the Smart-TV Twitch identity is selected.
// See the TVClientMode field for why this exists and what it costs.
func (c *Config) GetTVClientMode() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.TVClientMode
}

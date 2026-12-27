package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/miwi/twitchpoint/internal/channels"
	"github.com/miwi/twitchpoint/internal/drops"
	"github.com/miwi/twitchpoint/internal/farmer"
)

const maxJSONBodyBytes = 16 * 1024

//go:embed static/*
var staticFiles embed.FS

// Version is the application version displayed in the web UI.
var Version = "dev"

// Server is the HTTP server for the web UI.
type Server struct {
	farmer *farmer.Farmer
	bind   string // host portion (default 127.0.0.1, configurable via web_bind)
	port   int
	mux    *http.ServeMux
}

// New creates a new web server. The bind host comes from
// cfg.WebBind (default 127.0.0.1 — localhost-only); set
// "web_bind": "0.0.0.0" in config to expose on the LAN.
func New(f *farmer.Farmer, port int) *Server {
	bind := f.Config().GetWebBind()
	if strings.TrimSpace(bind) == "" {
		bind = "127.0.0.1"
	}
	s := &Server{
		farmer: f,
		bind:   bind,
		port:   port,
		mux:    http.NewServeMux(),
	}
	s.setupRoutes()
	return s
}

// Addr returns the configured bind address as host:port for display
// in startup banners.
func (s *Server) Addr() string {
	return fmt.Sprintf("%s:%d", s.bind, s.port)
}

func (s *Server) setupRoutes() {
	// API routes
	s.mux.HandleFunc("/api/stats", s.handleStats)
	s.mux.HandleFunc("/api/channels", s.handleChannels)
	s.mux.HandleFunc("/api/channels/", s.handleChannel)
	s.mux.HandleFunc("/api/logs", s.handleLogs)
	s.mux.HandleFunc("/api/drops", s.handleDrops)
	s.mux.HandleFunc("/api/claimed", s.handleClaimed)
	s.mux.HandleFunc("/api/drops/", s.handleDropAction)
	s.mux.HandleFunc("/api/wanted_games", s.handleWantedGames)
	s.mux.HandleFunc("/api/drops_prefer_channels", s.handleDropsPreferChannels)
	s.mux.HandleFunc("/api/games/search", s.handleGamesSearch)
	s.mux.HandleFunc("/api/settings", s.handleSettings)

	// Static files (embedded)
	staticFS, _ := fs.Sub(staticFiles, "static")
	s.mux.Handle("/", http.FileServer(http.FS(staticFS)))
}

// Start starts the HTTP server (blocking). Uses an explicit
// http.Server with header/idle timeouts — naked ListenAndServe
// has no timeouts and would let a slowloris-style attacker (or
// just a buggy client) tie up goroutines indefinitely.
func (s *Server) Start() error {
	srv := &http.Server{
		Addr:    s.Addr(),
		Handler: s.mux,
		// Slowloris protection: cap how long the server waits for
		// the request line + headers. Far above any reasonable
		// browser/curl, well below "wedged forever".
		ReadHeaderTimeout: 10 * time.Second,
		// Keep-alives time out after 120s of idle. Modern browsers
		// rotate connections fast enough that this won't disturb
		// anyone; it caps the cost of an attacker holding a million
		// idle keep-alives open.
		IdleTimeout: 120 * time.Second,
	}
	return srv.ListenAndServe()
}

// jsonResponse writes a JSON response with proper headers.
func jsonResponse(w http.ResponseWriter, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

// jsonError writes a JSON error response.
func jsonError(w http.ResponseWriter, message string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst interface{}) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	return json.NewDecoder(r.Body).Decode(dst)
}

// StatsResponse is the /api/stats response.
type StatsResponse struct {
	Version          string `json:"version"`
	User             string `json:"user"`
	UserID           string `json:"user_id"`
	Uptime           string `json:"uptime"`
	TotalPoints      int    `json:"total_points"`
	TotalClaims      int    `json:"total_claims"`
	ChannelsOnline   int    `json:"channels_online"`
	ChannelsWatching int    `json:"channels_watching"`
	ChannelsTotal    int    `json:"channels_total"`
	ActiveDrops      int    `json:"active_drops"`

	// Update notification
	HasStableUpdate bool   `json:"has_stable_update"`
	HasBetaUpdate   bool   `json:"has_beta_update"`
	LatestStable    string `json:"latest_stable,omitempty"`
	LatestBeta      string `json:"latest_beta,omitempty"`
	StableURL       string `json:"stable_url,omitempty"`
	BetaURL         string `json:"beta_url,omitempty"`
	IsBeta          bool   `json:"is_beta"`
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	stats := s.farmer.GetStats()
	user := s.farmer.GetUser()
	update := s.farmer.GetUpdateInfo()

	resp := StatsResponse{
		Version:          Version,
		User:             user.DisplayName,
		UserID:           user.ID,
		Uptime:           formatDuration(stats.Uptime),
		TotalPoints:      stats.TotalPointsEarned,
		TotalClaims:      stats.TotalClaimsMade,
		ChannelsOnline:   stats.ChannelsOnline,
		ChannelsWatching: stats.ChannelsWatching,
		ChannelsTotal:    stats.ChannelsTotal,
		ActiveDrops:      stats.ActiveDrops,

		HasStableUpdate: update.HasStableUpdate,
		HasBetaUpdate:   update.HasBetaUpdate,
		LatestStable:    update.LatestStable,
		LatestBeta:      update.LatestBeta,
		StableURL:       update.StableURL,
		BetaURL:         update.BetaURL,
		IsBeta:          update.IsBeta,
	}

	jsonResponse(w, resp)
}

// ChannelResponse is a channel in the /api/channels response.
type ChannelResponse struct {
	Login         string `json:"login"`
	DisplayName   string `json:"display_name"`
	ChannelID     string `json:"channel_id"`
	Priority      int    `json:"priority"`
	IsOnline      bool   `json:"is_online"`
	IsWatching    bool   `json:"is_watching"`
	GameName      string `json:"game_name"`
	ViewerCount   int    `json:"viewer_count"`
	Balance       int    `json:"balance"`
	Earned        int    `json:"earned"`
	Claims        int    `json:"claims"`
	HasActiveDrop bool   `json:"has_active_drop"`
	DropName      string `json:"drop_name,omitempty"`
	DropProgress  int    `json:"drop_progress"`
	DropRequired  int    `json:"drop_required"`
	IsTemporary   bool   `json:"is_temporary"`

	// Watch-streak status for the CURRENT broadcast. StreakPhase is the
	// stable key the dashboard styles on ("hunting", "queued", "claimed",
	// "no_bonus", or empty for nothing to show) and StreakLabel the text
	// to print — produced server-side so the dashboard and the TUI cannot
	// drift into different wording. The two second counts are included so
	// the dashboard can draw a progress bar without hardcoding the
	// rotation's target. None of this is the streak COUNT; that is
	// StreakCount below.
	StreakPhase      string `json:"streak_phase"`
	StreakLabel      string `json:"streak_label"`
	StreakWatchedSec int    `json:"streak_watched_sec"`
	StreakTargetSec  int    `json:"streak_target_sec"`

	// StreakCount is the viewer's watch streak on this channel as Twitch
	// reports it (see points/streakcount.go). null until fetched, or when
	// Twitch has no streak for this channel; 0 is a streak that ended.
	StreakCount *int `json:"streak_count"`
}

func (s *Server) handleChannels(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		channels := s.farmer.GetChannels()
		resp := make([]ChannelResponse, len(channels))
		for i, ch := range channels {
			streak := s.farmer.StreakStatus(ch)
			resp[i] = ChannelResponse{
				Login:         ch.Login,
				DisplayName:   ch.DisplayName,
				ChannelID:     ch.ChannelID,
				Priority:      ch.Priority,
				IsOnline:      ch.IsOnline,
				IsWatching:    ch.IsWatching,
				GameName:      ch.GameName,
				ViewerCount:   ch.ViewerCount,
				Balance:       ch.PointsBalance,
				Earned:        ch.PointsEarnedSession,
				Claims:        ch.ClaimsMade,
				HasActiveDrop: ch.HasActiveDrop,
				DropName:      ch.DropName,
				DropProgress:  ch.DropProgress,
				DropRequired:  ch.DropRequired,
				IsTemporary:   ch.IsTemporary,

				StreakPhase:      streak.Phase.String(),
				StreakLabel:      streak.Label(),
				StreakWatchedSec: int(streak.Watched.Seconds()),
				StreakTargetSec:  int(streak.Target.Seconds()),
				StreakCount:      streakCountPtr(ch),
			}
		}
		jsonResponse(w, resp)

	case http.MethodPost:
		var req struct {
			Login string `json:"login"`
		}
		if err := decodeJSONBody(w, r, &req); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if req.Login == "" {
			jsonError(w, "login is required", http.StatusBadRequest)
			return
		}
		if err := s.farmer.AddChannelLive(req.Login); err != nil {
			jsonError(w, err.Error(), http.StatusConflict)
			return
		}
		jsonResponse(w, map[string]string{"status": "ok", "login": req.Login})

	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleChannel(w http.ResponseWriter, r *http.Request) {
	// Extract login from path: /api/channels/{login} or /api/channels/{login}/priority
	path := strings.TrimPrefix(r.URL.Path, "/api/channels/")
	parts := strings.Split(path, "/")
	if len(parts) == 0 || parts[0] == "" {
		jsonError(w, "channel login required", http.StatusBadRequest)
		return
	}
	login := parts[0]

	// Check for /priority suffix
	if len(parts) >= 2 && parts[1] == "priority" {
		s.handleChannelPriority(w, r, login)
		return
	}

	switch r.Method {
	case http.MethodDelete:
		if err := s.farmer.RemoveChannelLive(login); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonResponse(w, map[string]string{"status": "ok", "login": login})

	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleChannelPriority(w http.ResponseWriter, r *http.Request, login string) {
	if r.Method != http.MethodPut {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Priority int `json:"priority"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Priority != 1 && req.Priority != 2 {
		jsonError(w, "priority must be 1 or 2", http.StatusBadRequest)
		return
	}

	if err := s.farmer.SetPriorityLive(login, req.Priority); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	jsonResponse(w, map[string]string{"status": "ok", "login": login, "priority": fmt.Sprintf("%d", req.Priority)})
}

// LogResponse is a log entry in the /api/logs response.
type LogResponse struct {
	Time    string `json:"time"`
	Message string `json:"message"`
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	logs := s.farmer.GetLogs()

	// Return last 50 entries (newest first)
	start := 0
	if len(logs) > 50 {
		start = len(logs) - 50
	}

	resp := make([]LogResponse, 0, 50)
	for i := len(logs) - 1; i >= start; i-- {
		resp = append(resp, LogResponse{
			Time:    logs[i].Time.Format("15:04:05"),
			Message: logs[i].Message,
		})
	}

	jsonResponse(w, resp)
}

func (s *Server) handleDrops(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	rows := s.farmer.GetActiveDrops()
	if rows == nil {
		rows = []drops.ActiveDrop{}
	}
	jsonResponse(w, rows)
}

// handleClaimed returns the received-drops history. Filtering and grouping
// happen in the browser — the list is small (a few lines per day), which
// saves a server round-trip per keystroke in the search field.
func (s *Server) handleClaimed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	entries, err := s.farmer.GetClaimHistory()
	if err != nil {
		jsonError(w, "received-drops history not readable", http.StatusInternalServerError)
		return
	}
	if entries == nil {
		entries = []drops.ClaimHistoryEntry{}
	}
	jsonResponse(w, entries)
}

func (s *Server) handleDropAction(w http.ResponseWriter, r *http.Request) {
	// /api/drops/{campaignID}/{action}
	path := strings.TrimPrefix(r.URL.Path, "/api/drops/")
	parts := strings.SplitN(path, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		jsonError(w, "invalid path, expected /api/drops/{campaignID}/{action}", http.StatusBadRequest)
		return
	}
	campaignID, action := parts[0], parts[1]

	switch action {
	case "toggle":
		s.handleCampaignToggle(w, r, campaignID)
	case "pin":
		s.handleCampaignPin(w, r, campaignID)
	default:
		jsonError(w, "unknown action: "+action, http.StatusBadRequest)
	}
}

func (s *Server) handleCampaignToggle(w http.ResponseWriter, r *http.Request, campaignID string) {
	if r.Method != http.MethodPut {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if err := s.farmer.SetCampaignEnabled(campaignID, req.Enabled); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	jsonResponse(w, map[string]interface{}{"status": "ok", "campaign_id": campaignID, "enabled": req.Enabled})
}

func (s *Server) handleCampaignPin(w http.ResponseWriter, r *http.Request, campaignID string) {
	if r.Method != http.MethodPut {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Pinned bool `json:"pinned"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		jsonError(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}

	cfg := s.farmer.Config()
	if req.Pinned {
		cfg.SetPinnedCampaign(campaignID)
	} else if cfg.IsCampaignPinned(campaignID) {
		cfg.SetPinnedCampaign("")
	}
	if err := cfg.Save(); err != nil {
		jsonError(w, "failed to save config: "+err.Error(), http.StatusInternalServerError)
		return
	}

	jsonResponse(w, map[string]string{
		"pinned_campaign_id": cfg.GetPinnedCampaign(),
	})
}

// SettingsResponse is the /api/settings response. Only the runtime-live
// flags are exposed — boot-time flags (drops_enabled, irc_enabled,
// web_enabled) require a farmer restart and aren't toggleable from the
// web UI.
type SettingsResponse struct {
	AutoClaim      bool `json:"auto_claim"`
	SkipBadgeEmote bool `json:"skip_badge_emote"`
	BadgeEmoteLast bool `json:"badge_emote_last"`
	SkipSubRewards bool `json:"skip_sub_rewards"`
}

// settingsPatch is the PUT body. Pointer fields give patch semantics: a
// client that sends only {"auto_claim": false} must not reset the other
// flags to false.
type settingsPatch struct {
	AutoClaim      *bool `json:"auto_claim"`
	SkipBadgeEmote *bool `json:"skip_badge_emote"`
	BadgeEmoteLast *bool `json:"badge_emote_last"`
	SkipSubRewards *bool `json:"skip_sub_rewards"`
}

// handleSettings serves the live, runtime-toggleable config flags.
//
// GET  /api/settings -> {"auto_claim": true, "skip_badge_emote": false, "skip_sub_rewards": false}
// PUT  /api/settings -> body: any subset of the fields above → 200 + full settings
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	cfg := s.farmer.Config()
	current := func() SettingsResponse {
		return SettingsResponse{
			AutoClaim:      cfg.GetAutoClaim(),
			SkipBadgeEmote: cfg.GetSkipBadgeEmote(),
			BadgeEmoteLast: cfg.GetBadgeEmoteLast(),
			SkipSubRewards: cfg.GetSkipSubRewards(),
		}
	}
	switch r.Method {
	case http.MethodGet:
		jsonResponse(w, current())
	case http.MethodPut:
		var req settingsPatch
		if err := decodeJSONBody(w, r, &req); err != nil {
			jsonError(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if req.AutoClaim != nil {
			cfg.SetAutoClaim(*req.AutoClaim)
		}
		if req.SkipBadgeEmote != nil {
			cfg.SetSkipBadgeEmote(*req.SkipBadgeEmote)
		}
		if req.BadgeEmoteLast != nil {
			cfg.SetBadgeEmoteLast(*req.BadgeEmoteLast)
		}
		if req.SkipSubRewards != nil {
			cfg.SetSkipSubRewards(*req.SkipSubRewards)
		}
		if err := cfg.Save(); err != nil {
			jsonError(w, "failed to save config: "+err.Error(), http.StatusInternalServerError)
			return
		}
		jsonResponse(w, current())
	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func formatDuration(d time.Duration) string {
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
}

// handleGamesSearch proxies Twitch's searchCategories for autocomplete.
// GET /api/games/search?q=tarkov[&limit=10] -> {"games": ["Escape from Tarkov", ...]}
func (s *Server) handleGamesSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query().Get("q")
	if q == "" {
		jsonResponse(w, map[string]interface{}{"games": []string{}})
		return
	}
	limit := 10
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil {
			limit = n
		}
	}
	games, err := s.farmer.SearchGameCategories(q, limit)
	if err != nil {
		jsonError(w, "search failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	jsonResponse(w, map[string]interface{}{"games": games})
}

// handleWantedGames serves GET (list) and PUT (atomic replace) for the
// v1.8.0 wanted_games config field.
func (s *Server) handleWantedGames(w http.ResponseWriter, r *http.Request) {
	cfg := s.farmer.Config()
	switch r.Method {
	case http.MethodGet:
		jsonResponse(w, map[string]interface{}{
			"games":       cfg.GetGamesToWatch(),
			"suggestions": s.farmer.GetEligibleGames(),
		})
	case http.MethodPut:
		var req struct {
			Games []string `json:"games"`
		}
		if err := decodeJSONBody(w, r, &req); err != nil {
			jsonError(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		cfg.SetGamesToWatch(req.Games)
		if err := cfg.Save(); err != nil {
			jsonError(w, "save failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		jsonResponse(w, map[string]interface{}{
			"games": cfg.GetGamesToWatch(),
		})
	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleDropsPreferChannels serves GET (list) and PUT (atomic replace) for
// the drops_prefer_channels config field. PUT answers with the stored list:
// input is normalized, so it can differ from what was sent.
func (s *Server) handleDropsPreferChannels(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		jsonResponse(w, map[string]interface{}{
			"channels": s.farmer.Config().GetDropsPreferChannels(),
		})
	case http.MethodPut:
		var req struct {
			Channels []string `json:"channels"`
		}
		if err := decodeJSONBody(w, r, &req); err != nil {
			jsonError(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		stored, err := s.farmer.SetDropsPreferChannels(req.Channels)
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		jsonResponse(w, map[string]interface{}{"channels": stored})
	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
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

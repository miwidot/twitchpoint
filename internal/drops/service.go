package drops

import (
	"sync"
	"time"

	"github.com/miwi/twitchpoint/internal/channels"
	"github.com/miwi/twitchpoint/internal/config"
	"github.com/miwi/twitchpoint/internal/twitch"
)

// Service is the orchestrator for the drops domain. It owns the
// subordinate Selector and StallTracker, the cached campaign list and
// UI row slices, and the dependencies the drop flow needs to talk to
// Twitch and the rest of the farmer.
//
// All state is private. External callers (farmer.go) reach the state
// only through accessor methods — IsCurrentPick, CampaignEndAt,
// ActiveDropsCount, GetActiveDrops, GetEligibleGames. Internal Service
// methods (in process.go, apply.go, progress.go, …) take the lock
// directly via s.mu since they live in the same package.
type Service struct {
	// Dependencies (set at construction).
	cfg                    *config.Config
	gql                    *twitch.GQLClient
	pubsub                 *twitch.PubSubClient
	spade                  *twitch.SpadeTracker
	prober                 *twitch.StreamProber
	channels               *channels.Registry
	watcher                *Watcher
	log                    func(string, ...interface{}) // visible UI + file
	writeLogFile           func(string)                 // file-only noise log
	removeTempChannel      func(channelID string)
	addTempChannelFromInfo func(info *twitch.ChannelInfo, campaignID string) error
	triggerRotation        func()

	// Subordinate services (built by NewService).
	Selector *Selector
	Stall    *StallTracker
	// history is the received-drops history ("Received") next to config.json —
	// informational, never truncated, see history.go.
	history *claimHistory

	// State (protected by mu).
	mu                 sync.RWMutex
	activeDrops        []ActiveDrop                   // status=ACTIVE/DISABLED/COMPLETED for /api/drops
	rowUpdatedAt       map[string]time.Time           // campaign ID -> last live update of its row
	rowsBuiltAt        time.Time                      // when the last inventory cycle rebuilt the rows
	queuedDrops        []ActiveDrop                   // status=QUEUED for /api/drops
	idleDrops          []ActiveDrop                   // status=IDLE for /api/drops
	campaignCache      map[string]twitch.DropCampaign // campaignID -> campaign, rebuilt each cycle
	currentPickID      string                         // ChannelID currently assigned the drop slot, "" if none
	currentPickCampID  string                         // that pick's primary campaign, committed with currentPickID
	lastProgressUpdate time.Time                      // when applyDropProgressUpdate last fired (WS or poll)

	// processQueue is a 1-slot buffered channel that serializes
	// processOnce(). Every trigger source (CheckLoop, claim handler,
	// game-change, stream-down, UI/Web toggle, silent-pick path) calls
	// ProcessDrops which does a non-blocking send into this channel:
	// if the slot is empty, the trigger is queued; if it's full, the
	// trigger coalesces with the already-queued one (since the worker
	// will fetch fresh inventory + re-run the selector when it picks
	// up the queued kick anyway).
	//
	// A single worker goroutine (ProcessLoop) drains this channel,
	// running processOnce() per kick. This eliminates the TryLock +
	// rerun-flag race the previous design had: there's no window
	// between "consume the trigger" and "release the lock" because
	// channel send/receive are themselves the synchronization
	// primitive.
	processQueue chan struct{}
}

// ServiceDeps bundles the external dependencies NewService needs. The
// struct keeps the constructor call from growing into a 7-positional
// argument list.
type ServiceDeps struct {
	Cfg      *config.Config
	GQL      *twitch.GQLClient
	PubSub   *twitch.PubSubClient
	Spade    *twitch.SpadeTracker
	Prober   *twitch.StreamProber
	Channels *channels.Registry
	Watcher  *Watcher
	Log      func(string, ...interface{}) // visible UI + file
	// WriteLogFile writes file-only debug entries (used for noisy events
	// that shouldn't flood the UI feed — non-pick game-change PubSub
	// notifications, every WS drop-progress event, etc.).
	WriteLogFile func(string)
	// RemoveTempChannel is the farmer's full temp-channel teardown
	// (channels.Remove + Spade.StopWatching + prober.Stop + PubSub
	// Unlisten + IRC Part). Service calls it from CleanupNonPickedTemps;
	// owning prober/irc inside Service just for this one path would
	// expand its dep surface for no benefit.
	RemoveTempChannel func(channelID string)
	// AddTempChannelFromInfo is the farmer's temp-channel registration
	// (channels.Add + PubSub Listen + IRC Join). ApplyPick calls it
	// when the picked channel isn't tracked yet.
	AddTempChannelFromInfo func(info *twitch.ChannelInfo, campaignID string) error
	// TriggerRotation kicks the farmer's points-side Spade rotation so
	// slot 1 reflects the freshly-applied drop pick. Rotation lives in
	// farmer (it's part of the channel-points domain, not drops).
	TriggerRotation func()
}

// NewService constructs a Service with its subordinate Selector and
// StallTracker pre-built. The processQueue is initialized here so
// ProcessDrops() can safely send into it before ProcessLoop() is
// spawned by farmer.Start — kicks queue up and the worker picks
// them up once it starts.
func NewService(deps ServiceDeps) *Service {
	s := newServiceInner(deps)
	// Check the received-drops history right away instead of waiting for the
	// next claim — see ensureWritable in history.go.
	if err := s.history.ensureWritable(); err != nil && deps.Log != nil {
		deps.Log("[Drops] WARNING: received-drops history not writable (%v) — received drops will not be recorded", err)
	}
	return s
}

func newServiceInner(deps ServiceDeps) *Service {
	return &Service{
		cfg:                    deps.Cfg,
		gql:                    deps.GQL,
		pubsub:                 deps.PubSub,
		spade:                  deps.Spade,
		prober:                 deps.Prober,
		channels:               deps.Channels,
		watcher:                deps.Watcher,
		log:                    deps.Log,
		writeLogFile:           deps.WriteLogFile,
		removeTempChannel:      deps.RemoveTempChannel,
		addTempChannelFromInfo: deps.AddTempChannelFromInfo,
		triggerRotation:        deps.TriggerRotation,
		Selector:               NewSelector(deps.Cfg, deps.GQL),
		Stall:                  NewStallTracker(deps.Log),
		history:                newClaimHistory(deps.Cfg.Path()),
		processQueue:           make(chan struct{}, 1),
	}
}

// IsCurrentPick reports whether the given channelID matches the
// channel currently assigned the drop slot. Callers use this to decide
// drop-pick-specific behavior (e.g. EventStreamDown should stop the
// drops Watcher only if the offline channel was the active pick).
func (s *Service) IsCurrentPick(channelID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentPickID == channelID
}

// CampaignEndAt returns the cached EndAt for the given campaign, or
// the zero time if the campaign isn't in the cache. Used by farmer's
// rotation logic to sort priority-0 channels (channels actively
// farming a drop) by soonest-expiring campaign first.
func (s *Service) CampaignEndAt(campaignID string) time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.campaignCache[campaignID].EndAt
}

// ActiveDropsCount returns the length of the ACTIVE+DISABLED+COMPLETED
// row slice. Used by farmer's GetStats for the dashboard counter; if
// callers need the actual rows they should use GetActiveDrops.
func (s *Service) ActiveDropsCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.activeDrops)
}

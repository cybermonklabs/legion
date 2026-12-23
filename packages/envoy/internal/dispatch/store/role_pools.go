package store

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

// ErrPoolOutsideRoles is returned when a process asks for a pool its roles do not open.
var ErrPoolOutsideRoles = errors.New("pool is outside the process's roles")

const (
	RelayListenerApplicationName       = "dispatch-event-relay"
	DeliveryHubListenerApplicationName = "dispatch-delivery-hub"
	OutboxListenerApplicationName      = "dispatch-outbox-listen"
	TestHooksListenerApplicationName   = "dispatch-test-hooks"
	ListenerApplicationPrefix          = "dispatch-listener "
	RoomSyncSenderApplicationPrefix    = "dispatch-sender "
)

// PoolRow describes one connection pool or listener in the production budget.
// Field names the Pool field; listeners share the listen dialer, the registry
// is opened by processes.Register from RegistryConfig, and the HNSW freeze's
// connection is dialled by hnswfreeze from Pool.Config for each pass. The health retirement row
// is no pool: it is the backend a failed health connection may still hold while it closes beside
// its replacement (healthRetirementAllowance), counted in each process that opens the health pool.
// Fixed rows have no setting or floor. The lease row has a role-dependent floor
// and default: use FloorFor and DefaultFor for a specific role set.
type PoolRow struct {
	Name         string
	Roles        roles.Set
	Configurable bool
	Setting      string
	Default      int
	Floor        int
	Field        string

	logKey          string
	applicationName string
}

type poolKind int

const (
	sharedPool poolKind = iota
	healthPool
	healthRetirement
	registryPool
	horizonPool
	roomsPool
	roomAppendsPool
	compactionPool
	leasesPool
	outboxPool
	relayPool
	textTreesPool
	githubGraphQLBulkPool
	githubGraphQLTargetedPool
	hnswFreezeConnection
	hubListener
	roomSyncSenderListener
	relayListener
	deliveryHubListener
	outboxListener
	poolKindCount
)

// The shared pool's floor is 2, not 1: the decision step holds one shared connection for its
// session lock (docs.DecisionStep's acquireStepConn, which marks nothing on its context) while the
// statements of its pass take a second, so at one connection the step waits on itself and every
// other caller of the pool waits behind it.
var poolTable = [poolKindCount]PoolRow{
	sharedPool:       {"shared", roles.All, true, "DISPATCH_POOL_SIZE_SHARED", sharedPoolSize, 2, "pool", "shared", ""},
	healthPool:       {"health", roles.All, false, "", healthPoolSize, 0, "health", "", healthApplicationName},
	healthRetirement: {"health retirement", roles.All, false, "", healthRetirementAllowance, 0, "", "", ""},
	registryPool:     {"registry", roles.All, false, "", registryPoolSize, 0, "registry", "", "dispatch-registry"},
	horizonPool:      {"event horizon", roles.Set(roles.API | roles.Worker), true, "DISPATCH_POOL_SIZE_EVENT_HORIZON", horizonPoolSize, 1, "horizon", "event_horizon", "dispatch-horizon"},
	roomsPool:        {"rooms", roles.All, true, "DISPATCH_POOL_SIZE_ROOMS", RoomsPoolSize, 1, "rooms", "rooms", roomsApplicationName},
	roomAppendsPool:  {"room appends", roles.All, true, "DISPATCH_POOL_SIZE_ROOM_APPENDS", roomAppendsPoolSize, 1, "roomAppends", "room_appends", roomAppendsApplicationName},
	compactionPool:   {"compaction", roles.All, true, "DISPATCH_POOL_SIZE_COMPACTION", compactionPoolSize, 1, "compaction", "compaction", compactionApplicationName},
	leasesPool:       {"lease", roles.All, true, "DISPATCH_POOL_SIZE_LEASES", LeasePoolSize, 0, "leases", "leases", "dispatch-leases"},
	outboxPool:       {"outbox", roles.Set(roles.Worker), true, "DISPATCH_POOL_SIZE_OUTBOX", outboxPoolSize, 2, "outbox", "outbox", "dispatch-outbox"},
	// The delivery relay's pool serves only the outbox's relay, the intent pass and its claim
	// renewal (api.Background.RelayIntent, outbox.Deps.IntentStore), which run under worker's
	// outbox job (OpenRelay).
	relayPool:     {"delivery relay", roles.Set(roles.Worker), false, "", relayPoolSize, 0, "relay", "", relayApplicationName},
	textTreesPool: {"display tree fill", roles.Set(roles.Worker), true, "DISPATCH_POOL_SIZE_TEXT_TREES", textTreePoolSize, 1, "textTrees", "text_trees", "dispatch-text-trees"},
	// The bulk lane serves the census pages, searches and rollup batches of worker jobs: the CI
	// reconcile, the merge window reconcile, the delivery reconcile's pages and the merge bot's
	// open pull requests. The targeted lane serves api's GitHub snippet route and its repository
	// authority, and worker's targeted reads: merge-state reads, window queue events and the merge
	// bot's removal timelines (githubapp.GraphQLLane).
	githubGraphQLBulkPool:     {"GitHub bulk GraphQL", roles.Set(roles.Worker), false, "", githubGraphQLLanePoolSize, 0, "githubGraphQLBulk", "", "dispatch-github-graphql-bulk"},
	githubGraphQLTargetedPool: {"GitHub targeted GraphQL", roles.Set(roles.API | roles.Worker), false, "", githubGraphQLLanePoolSize, 0, "githubGraphQLTargeted", "", "dispatch-github-graphql-targeted"},
	hnswFreezeConnection:      {"HNSW freeze", roles.Set(roles.Worker), false, "", HNSWFreezeConnections, 0, "hnswFreeze", "", "dispatch-hnsw-freeze"},
	hubListener:               {"listener: hub", roles.All, false, "", 1, 0, "listen", "", ListenerApplicationPrefix},
	roomSyncSenderListener:    {"listener: room-sync sender", roles.All, false, "", 1, 0, "listen", "", RoomSyncSenderApplicationPrefix},
	relayListener:             {"listener: event relay", roles.Set(roles.API), false, "", 1, 0, "listen", "", RelayListenerApplicationName},
	deliveryHubListener:       {"listener: delivery hub", roles.Set(roles.API), false, "", 1, 0, "listen", "", DeliveryHubListenerApplicationName},
	outboxListener:            {"listener: outbox LISTEN", roles.Set(roles.Worker), false, "", 1, 0, "listen", "", OutboxListenerApplicationName},
}

// PoolTable returns a copy of the production connection budget's inventory.
func PoolTable() []PoolRow { return slices.Clone(poolTable[:]) }

func (r PoolRow) checkRoles(set roles.Set) error {
	if set&r.Roles == 0 {
		return fmt.Errorf("%w: pool %s is not open for roles %s", ErrPoolOutsideRoles, r.Name, set)
	}
	return nil
}

// DefaultFor returns the row's default size for the given roles.
func (r PoolRow) DefaultFor(set roles.Set) int {
	if r.Field == "leases" {
		return LeaseCallersFor(set)
	}
	return r.Default
}

// FloorFor returns the row's minimum configurable size for the given roles.
func (r PoolRow) FloorFor(set roles.Set) int {
	if r.Field == "leases" {
		return LeaseCallersFor(set)
	}
	return r.Floor
}

// LeaseCallersFor counts the distinct lease callers declared by the given roles.
func LeaseCallersFor(set roles.Set) int {
	var count int
	for _, callers := range [...]struct {
		roles roles.Set
		count int
	}{
		{roles.Set(roles.API), 2},     // keyword fill and its renewal
		{roles.Set(roles.Worker), 37}, // 26 local, 6 delivery, 3 Legion intake and 2 CI intake callers
	} {
		if set&callers.roles != 0 {
			count += callers.count
		}
	}
	return count
}

// PoolSizes overrides the sizes of configurable pools. Nil leaves a size at its default.
type PoolSizes struct {
	Shared, Rooms, RoomAppends, Compaction, EventHorizon, Outbox, TextTrees, Leases *int
}

// PoolSizeSetting gives a configurable pool's setting, boot log key and size override.
type PoolSizeSetting struct {
	Setting string
	LogKey  string
	Size    **int
}

// poolSizeOrder preserves the order in which boot reads and logs the settings.
var poolSizeOrder = [...]poolKind{
	sharedPool, roomsPool, roomAppendsPool, compactionPool, horizonPool, outboxPool, textTreesPool, leasesPool,
}

// Settings returns the configurable pools in boot order, with pointers into s.
func (s *PoolSizes) Settings() [len(poolSizeOrder)]PoolSizeSetting {
	var settings [len(poolSizeOrder)]PoolSizeSetting
	for i, kind := range poolSizeOrder {
		row := &poolTable[kind]
		settings[i] = PoolSizeSetting{row.Setting, row.logKey, s.field(kind)}
	}
	return settings
}

func (s *PoolSizes) field(kind poolKind) **int {
	switch kind {
	case sharedPool:
		return &s.Shared
	case roomsPool:
		return &s.Rooms
	case roomAppendsPool:
		return &s.RoomAppends
	case compactionPool:
		return &s.Compaction
	case horizonPool:
		return &s.EventHorizon
	case outboxPool:
		return &s.Outbox
	case textTreesPool:
		return &s.TextTrees
	case leasesPool:
		return &s.Leases
	default:
		panic("fixed pool has no size setting")
	}
}

// DefaultPoolSizes sets defaults only for configurable pools the roles open.
func DefaultPoolSizes(set roles.Set) PoolSizes {
	var sizes PoolSizes
	for kind, row := range poolTable {
		if row.Configurable && set&row.Roles != 0 {
			*sizes.field(poolKind(kind)) = new(row.DefaultFor(set))
		}
	}
	return sizes
}

// PoolSizeError is a pool-size setting that PoolSizes.Check refuses: Setting names it, so a reader
// of the boot's settings can file the refusal under that setting.
type PoolSizeError struct {
	Setting string
	err     error
}

func (e *PoolSizeError) Error() string { return e.Setting + ": " + e.err.Error() }

func (e *PoolSizeError) Unwrap() error { return e.err }

// Check refuses settings for pools the roles do not open and sizes below their floors, each as a
// *PoolSizeError.
func (s PoolSizes) Check(set roles.Set) error {
	for kind, row := range poolTable {
		if !row.Configurable {
			continue
		}
		size := *s.field(poolKind(kind))
		if size == nil {
			continue
		}
		if err := row.checkRoles(set); err != nil {
			return &PoolSizeError{row.Setting, err}
		}
		if floor := row.FloorFor(set); *size < floor {
			return &PoolSizeError{row.Setting, fmt.Errorf("pool %s size %d is below its floor of %d", row.Name, *size, floor)}
		}
		if *size > math.MaxInt32 {
			return &PoolSizeError{row.Setting, fmt.Errorf("pool %s size %d exceeds the maximum of %d", row.Name, *size, math.MaxInt32)}
		}
	}
	return nil
}

type effectivePoolSizes [poolKindCount]int

func (s PoolSizes) effective(set roles.Set) effectivePoolSizes {
	var sizes effectivePoolSizes
	for kind, row := range poolTable {
		if set&row.Roles == 0 {
			continue
		}
		if row.Configurable {
			if size := *s.field(poolKind(kind)); size != nil {
				sizes[kind] = *size
				continue
			}
		}
		sizes[kind] = row.DefaultFor(set)
	}
	return sizes
}

// ConnectionsFor counts each pool and listener once at its effective size for set.
func ConnectionsFor(set roles.Set, sizes PoolSizes) int {
	var total int
	for _, size := range sizes.effective(set) {
		total += size
	}
	return total
}

// listenerKind identifies the production listener rows. Test hooks and custom
// names do not count against the production budget.
func listenerKind(name string) (poolKind, bool) {
	switch {
	case strings.HasPrefix(name, ListenerApplicationPrefix):
		return hubListener, true
	case strings.HasPrefix(name, RoomSyncSenderApplicationPrefix):
		return roomSyncSenderListener, true
	case name == RelayListenerApplicationName:
		return relayListener, true
	case name == DeliveryHubListenerApplicationName:
		return deliveryHubListener, true
	case name == OutboxListenerApplicationName:
		return outboxListener, true
	default:
		return 0, false
	}
}

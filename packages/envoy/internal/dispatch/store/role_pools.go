package store

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

var ErrPoolOutsideRoles = errors.New("pool is outside the process's roles")

const (
	RelayListenerApplicationName       = "dispatch-event-relay"
	DeliveryHubListenerApplicationName = "dispatch-delivery-hub"
	OutboxListenerApplicationName      = "dispatch-outbox-listen"
	ListenerApplicationPrefix          = "dispatch-listener "
	RoomSyncSenderApplicationPrefix    = "dispatch-sender "
)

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
	documentChecksPool
	hnswFreezeConnection
	indexBuildsPool
	hubListener
	roomSyncSenderListener
	relayListener
	deliveryHubListener
	outboxListener
	codegraphBasesPool
	poolKindCount
)

var poolTable = [poolKindCount]PoolRow{
	sharedPool:                {"shared", roles.All, true, "DISPATCH_POOL_SIZE_SHARED", sharedPoolSize, 2, "pool", "shared", ""},
	healthPool:                {"health", roles.All | roles.Set(roles.CodegraphBases), false, "", healthPoolSize, 0, "health", "", healthApplicationName},
	healthRetirement:          {"health retirement", roles.All | roles.Set(roles.CodegraphBases), false, "", healthRetirementAllowance, 0, "", "", ""},
	registryPool:              {"registry", roles.All, false, "", registryPoolSize, 0, "registry", "", "dispatch-registry"},
	horizonPool:               {"event horizon", roles.Set(roles.API | roles.Worker), true, "DISPATCH_POOL_SIZE_EVENT_HORIZON", horizonPoolSize, 1, "horizon", "event_horizon", "dispatch-horizon"},
	roomsPool:                 {"rooms", roles.All, true, "DISPATCH_POOL_SIZE_ROOMS", RoomsPoolSize, 1, "rooms", "rooms", roomsApplicationName},
	roomAppendsPool:           {"room appends", roles.All, true, "DISPATCH_POOL_SIZE_ROOM_APPENDS", roomAppendsPoolSize, 1, "roomAppends", "room_appends", roomAppendsApplicationName},
	compactionPool:            {"compaction", roles.All, true, "DISPATCH_POOL_SIZE_COMPACTION", compactionPoolSize, 1, "compaction", "compaction", compactionApplicationName},
	leasesPool:                {"lease", roles.All | roles.Set(roles.CodegraphBases), true, "DISPATCH_POOL_SIZE_LEASES", LeasePoolSize, 0, "leases", "leases", "dispatch-leases"},
	outboxPool:                {"outbox", roles.Set(roles.Worker), true, "DISPATCH_POOL_SIZE_OUTBOX", outboxPoolSize, 2, "outbox", "outbox", "dispatch-outbox"},
	relayPool:                 {"delivery relay", roles.Set(roles.Worker), false, "", relayPoolSize, 0, "relay", "", relayApplicationName},
	textTreesPool:             {"display tree fill", roles.Set(roles.Worker), true, "DISPATCH_POOL_SIZE_TEXT_TREES", textTreePoolSize, 1, "textTrees", "text_trees", "dispatch-text-trees"},
	githubGraphQLBulkPool:     {"GitHub bulk GraphQL", roles.Set(roles.Worker), false, "", githubGraphQLLanePoolSize, 0, "githubGraphQLBulk", "", "dispatch-github-graphql-bulk"},
	githubGraphQLTargetedPool: {"GitHub targeted GraphQL", roles.Set(roles.API | roles.Worker), false, "", githubGraphQLLanePoolSize, 0, "githubGraphQLTargeted", "", "dispatch-github-graphql-targeted"},
	documentChecksPool:        {"document checks", roles.All, false, "", DocumentChecksPoolSize, 0, "documentChecks", "", documentChecksApplicationName},
	hnswFreezeConnection:      {"HNSW freeze", roles.Set(roles.Worker), false, "", HNSWFreezeConnections, 0, "hnswFreeze", "", "dispatch-hnsw-freeze"},
	indexBuildsPool:           {"background index builds", roles.Set(roles.Worker), false, "", IndexBuildConnections, 0, "indexBuilds", "", "dispatch-background-builds"},
	hubListener:               {"listener: hub", roles.All, false, "", 1, 0, "listen", "", ListenerApplicationPrefix},
	roomSyncSenderListener:    {"listener: room-sync sender", roles.All, false, "", 1, 0, "listen", "", RoomSyncSenderApplicationPrefix},
	relayListener:             {"listener: event relay", roles.Set(roles.API), false, "", 1, 0, "listen", "", RelayListenerApplicationName},
	deliveryHubListener:       {"listener: delivery hub", roles.Set(roles.API), false, "", 1, 0, "listen", "", DeliveryHubListenerApplicationName},
	outboxListener:            {"listener: outbox LISTEN", roles.Set(roles.Worker), false, "", 1, 0, "listen", "", OutboxListenerApplicationName},
	codegraphBasesPool:        {"codegraph bases", roles.Set(roles.CodegraphBases), true, "DISPATCH_POOL_SIZE_CODEGRAPH_BASES", 2, 1, "pool", "codegraph_bases", "dispatch-codegraph-bases"},
}

func PoolTable() []PoolRow { return slices.Clone(poolTable[:]) }

func (r PoolRow) checkRoles(set roles.Set) error {
	if set&r.Roles == 0 {
		return fmt.Errorf("%w: pool %s is not open for roles %s", ErrPoolOutsideRoles, r.Name, set)
	}
	return nil
}

// DefaultFor is the size of the row's setting in a process of the roles that sets none: the lease
// pool's is the lease callers the roles declare, and every other row's is its Default.
func (r PoolRow) DefaultFor(set roles.Set) int {
	if r.Field == "leases" {
		return LeaseCallersFor(set)
	}
	return r.Default
}

// FloorFor is the smallest size of the row's setting that a process of the roles accepts: the
// lease pool's is the lease callers the roles declare, the shared pool's where the roles include
// worker is its Floor above the background index builds' pool that the setting counts there
// (indexBuildsShare), and every other row's is its Floor.
func (r PoolRow) FloorFor(set roles.Set) int {
	if r.Field == "leases" {
		return LeaseCallersFor(set)
	}
	return r.Floor + r.indexBuildsShare(set)
}

// indexBuildsShare is the part of the row's setting that the background index builds' pool takes
// (IndexBuildConnections): where the roles include worker, the shared pool's setting counts that
// pool, which the process opens beside it, so its shared pool is the setting less those, set or
// not, and the two hold together what the shared pool alone holds elsewhere. The codegraph bases
// pool is a primary pool too, but no worker opens it, so it takes no share.
func (r PoolRow) indexBuildsShare(set roles.Set) int {
	if r.Field == "pool" && r.Roles.Has(roles.Worker) && set.Has(roles.Worker) {
		return IndexBuildConnections
	}
	return 0
}

func LeaseCallersFor(set roles.Set) int {
	var count int
	for _, callers := range [...]struct {
		roles roles.Set
		count int
	}{
		{roles.Set(roles.API), 3},
		{roles.Set(roles.Worker), 49},
		{roles.Set(roles.CodegraphBases), 1},
	} {
		if set&callers.roles != 0 {
			count += callers.count
		}
	}
	return count
}

type PoolSizes struct {
	Shared, Rooms, RoomAppends, Compaction, EventHorizon, Outbox, TextTrees, Leases *int
	CodegraphBases                                                                  *int
}

type PoolSizeSetting struct {
	Setting string
	LogKey  string
	Size    **int
}

var poolSizeOrder = [...]poolKind{
	sharedPool, roomsPool, roomAppendsPool, compactionPool, horizonPool, outboxPool, textTreesPool, leasesPool, codegraphBasesPool,
}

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
	case codegraphBasesPool:
		return &s.CodegraphBases
	default:
		panic("fixed pool has no size setting")
	}
}

func DefaultPoolSizes(set roles.Set) PoolSizes {
	var sizes PoolSizes
	for kind, row := range poolTable {
		if row.Configurable && set&row.Roles != 0 {
			*sizes.field(poolKind(kind)) = new(row.DefaultFor(set))
		}
	}
	return sizes
}

type PoolSizeError struct {
	Setting string
	err     error
}

func (e *PoolSizeError) Error() string { return e.Setting + ": " + e.err.Error() }

func (e *PoolSizeError) Unwrap() error { return e.err }

func (s PoolSizes) Check(set roles.Set) error {
	var refused []error
	for _, err := range s.Refusals(set) {
		refused = append(refused, err)
	}
	return errors.Join(refused...)
}

// Refusals is each configured size that the roles refuse, in the pool table's order: a size for a
// pool the roles do not open, below the pool's floor for them, or above the most a pool holds.
func (s PoolSizes) Refusals(set roles.Set) []*PoolSizeError {
	var refused []*PoolSizeError
	for kind, row := range poolTable {
		if !row.Configurable {
			continue
		}
		size := *s.field(poolKind(kind))
		if size == nil {
			continue
		}
		if err := row.checkRoles(set); err != nil {
			refused = append(refused, &PoolSizeError{row.Setting, err})
			continue
		}
		if floor := row.FloorFor(set); *size < floor {
			reason := fmt.Sprintf("pool %s size %d is below its floor of %d", row.Name, *size, floor)
			if share := row.indexBuildsShare(set); share != 0 {
				reason += fmt.Sprintf(": a process whose roles include worker takes the %d connections of its background index builds out of the shared pool; raise it to %d or more, or unset it", share, floor)
			}
			refused = append(refused, &PoolSizeError{row.Setting, errors.New(reason)})
		} else if *size > math.MaxInt32 {
			refused = append(refused, &PoolSizeError{row.Setting, fmt.Errorf("pool %s size %d exceeds the maximum of %d", row.Name, *size, math.MaxInt32)})
		}
	}
	return refused
}

type effectivePoolSizes [poolKindCount]int

func (s PoolSizes) effective(set roles.Set) effectivePoolSizes {
	var sizes effectivePoolSizes
	for kind, row := range poolTable {
		if set&row.Roles == 0 {
			continue
		}
		size := row.DefaultFor(set)
		if row.Configurable {
			if setting := *s.field(poolKind(kind)); setting != nil {
				size = *setting
			}
		}
		sizes[kind] = size - row.indexBuildsShare(set)
	}
	return sizes
}

func primaryPoolFor(set roles.Set) poolKind {
	if set.Has(roles.CodegraphBases) {
		return codegraphBasesPool
	}
	return sharedPool
}

func ConnectionsFor(set roles.Set, sizes PoolSizes) int {
	var total int
	for _, size := range sizes.effective(set) {
		total += size
	}
	return total
}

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

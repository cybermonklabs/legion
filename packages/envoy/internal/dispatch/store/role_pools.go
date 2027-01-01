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
	RelayListenerApplicationName    = "dispatch-event-relay"
	OutboxListenerApplicationName   = "dispatch-outbox-listen"
	ListenerApplicationPrefix       = "dispatch-listener "
	RoomSyncSenderApplicationPrefix = "dispatch-sender "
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
	throughConn     bool
}

type poolKind int

const (
	sharedPool poolKind = iota
	healthPool
	healthRetirement
	registryPool
	horizonPool
	eventWakesPool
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
	outboxListener
	codegraphBasesPool
	poolKindCount
)

var poolTable = [poolKindCount]PoolRow{
	sharedPool:                {Name: "shared", Roles: roles.All, Configurable: true, Setting: "DISPATCH_POOL_SIZE_SHARED", Default: sharedPoolSize, Floor: 3, Field: "pool", logKey: "shared"},
	healthPool:                {Name: "health", Roles: roles.All | roles.Set(roles.CodegraphBases), Default: healthPoolSize, Field: "health", applicationName: healthApplicationName},
	healthRetirement:          {Name: "health retirement", Roles: roles.All | roles.Set(roles.CodegraphBases), Default: healthRetirementAllowance},
	registryPool:              {Name: "registry", Roles: roles.All, Default: registryPoolSize, Field: "registry", applicationName: "dispatch-registry"},
	horizonPool:               {Name: "event horizon", Roles: roles.Set(roles.API | roles.Worker), Configurable: true, Setting: "DISPATCH_POOL_SIZE_EVENT_HORIZON", Default: horizonPoolSize, Floor: 1, Field: "horizon", logKey: "event_horizon", applicationName: "dispatch-horizon"},
	eventWakesPool:            {Name: "event wakes", Roles: roles.All, Default: eventWakesPoolSize, Field: "eventWakes", applicationName: "dispatch-event-wakes"},
	roomsPool:                 {Name: "rooms", Roles: roles.All, Configurable: true, Setting: "DISPATCH_POOL_SIZE_ROOMS", Default: RoomsPoolSize, Floor: 1, Field: "rooms", logKey: "rooms", applicationName: roomsApplicationName},
	roomAppendsPool:           {Name: "room appends", Roles: roles.All, Configurable: true, Setting: "DISPATCH_POOL_SIZE_ROOM_APPENDS", Default: roomAppendsPoolSize, Floor: 1, Field: "roomAppends", logKey: "room_appends", applicationName: roomAppendsApplicationName},
	compactionPool:            {Name: "compaction", Roles: roles.All, Configurable: true, Setting: "DISPATCH_POOL_SIZE_COMPACTION", Default: compactionPoolSize, Floor: 1, Field: "compaction", logKey: "compaction", applicationName: compactionApplicationName},
	leasesPool:                {Name: "lease", Roles: roles.All | roles.Set(roles.CodegraphBases), Configurable: true, Setting: "DISPATCH_POOL_SIZE_LEASES", Default: LeasePoolSize, Field: "leases", logKey: "leases", applicationName: "dispatch-leases"},
	outboxPool:                {Name: "outbox", Roles: roles.Set(roles.Worker), Configurable: true, Setting: "DISPATCH_POOL_SIZE_OUTBOX", Default: outboxPoolSize, Floor: 2, Field: "outbox", logKey: "outbox", applicationName: "dispatch-outbox", throughConn: true},
	relayPool:                 {Name: "delivery relay", Roles: roles.Set(roles.Worker), Default: relayPoolSize, Field: "relay", applicationName: relayApplicationName, throughConn: true},
	textTreesPool:             {Name: "display tree fill", Roles: roles.Set(roles.Worker), Configurable: true, Setting: "DISPATCH_POOL_SIZE_TEXT_TREES", Default: textTreePoolSize, Floor: 1, Field: "textTrees", logKey: "text_trees", applicationName: "dispatch-text-trees", throughConn: true},
	githubGraphQLBulkPool:     {Name: "GitHub bulk GraphQL", Roles: roles.Set(roles.Worker), Default: githubGraphQLLanePoolSize, Field: "githubGraphQLBulk", applicationName: "dispatch-github-graphql-bulk"},
	githubGraphQLTargetedPool: {Name: "GitHub targeted GraphQL", Roles: roles.Set(roles.API | roles.Worker), Default: githubGraphQLLanePoolSize, Field: "githubGraphQLTargeted", applicationName: "dispatch-github-graphql-targeted"},
	documentChecksPool:        {Name: "document checks", Roles: roles.All, Default: DocumentChecksPoolSize, Field: "documentChecks", applicationName: documentChecksApplicationName},
	hnswFreezeConnection:      {Name: "HNSW freeze", Roles: roles.Set(roles.Worker), Default: HNSWFreezeConnections, Field: "hnswFreeze", applicationName: "dispatch-hnsw-freeze"},
	indexBuildsPool:           {Name: "background index builds", Roles: roles.Set(roles.Worker), Default: IndexBuildConnections, Field: "indexBuilds", applicationName: "dispatch-background-builds"},
	hubListener:               {Name: "listener: hub", Roles: roles.All | roles.Set(roles.CodegraphBases), Default: 1, Field: "listen", applicationName: ListenerApplicationPrefix},
	roomSyncSenderListener:    {Name: "listener: room-sync sender", Roles: roles.All, Default: 1, Field: "listen", applicationName: RoomSyncSenderApplicationPrefix},
	relayListener:             {Name: "listener: event relay", Roles: roles.Set(roles.API), Default: 1, Field: "listen", applicationName: RelayListenerApplicationName},
	outboxListener:            {Name: "listener: outbox LISTEN", Roles: roles.Set(roles.Worker), Default: 1, Field: "listen", applicationName: OutboxListenerApplicationName},
	codegraphBasesPool:        {Name: "codegraph bases", Roles: roles.Set(roles.CodegraphBases), Configurable: true, Setting: "DISPATCH_POOL_SIZE_CODEGRAPH_BASES", Default: 2, Floor: 1, Field: "pool", logKey: "codegraph_bases", applicationName: "dispatch-codegraph-bases"},
}

func PoolTable() []PoolRow { return slices.Clone(poolTable[:]) }

func (r PoolRow) checkRoles(set roles.Set) error {
	if set&r.Roles == 0 {
		return fmt.Errorf("%w: pool %s is not open for roles %s", ErrPoolOutsideRoles, r.Name, set)
	}
	return nil
}

func (r PoolRow) noCaller(set roles.Set) error {
	return fmt.Errorf("%w: pool %s has no caller for roles %s", ErrPoolOutsideRoles, r.Name, set)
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
	count := 0
	if set.Has(roles.Worker) {
		count += LeasePoolSize
	}
	if set.Has(roles.CodegraphBases) {
		count++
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
// pool the roles do not open, below the pool's floor for them, or above the most a pool holds. The
// roles that reserve no lease caller open no lease pool, so they take it at 0 alone.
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
		if *size > 0 && row.DefaultFor(set) == 0 {
			refused = append(refused, &PoolSizeError{row.Setting, row.noCaller(set)})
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
	case name == OutboxListenerApplicationName:
		return outboxListener, true
	default:
		return 0, false
	}
}

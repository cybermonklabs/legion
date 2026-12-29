package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// Open opens every store of the role service over a connection, and starts to follow the leases until the
// returned function is called. The connection must never connect again, and must keep nothing for it
// (nats.ReconnectBufSize(-1)): a write under an old revision could then land in a store that was made again.
// What goes to a session leaves on calls, since the login of the stores may send it nothing. seen belongs to the
// process and outlives its connections. owners are those that set suspend marks here.
//
// It makes no store. It is an error if one is missing, if one would drop a message, a record or an outcome
// before its time, if one could not put back a value that was spoiled, if one lets nobody delete a key, or
// if the records of the groups are not written yet. One of the two stores of those records may be missing or
// give no answer.
func Open(ctx context.Context, conn, calls *nats.Conn, seen *Seen, owners marks.Owners, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores, end, err := open(ctx, conn, calls, seen, owners, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: %w", err)
	}
	return stores, end, nil
}

func open(ctx context.Context, conn, calls *nats.Conn, seen *Seen, owners marks.Owners, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	buckets := map[string]*Bucket{}
	for _, name := range []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket, native.PresenceBucket, bus.PrivateProjectsBucket,
	} {
		if buckets[name], err = openBucket(ctx, conn, name, signals, logger); err != nil {
			return roleservice.Stores{}, nil, err
		}
	}
	for _, name := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket} {
		if err := buckets[name].checked(ctx); err != nil {
			return roleservice.Stores{}, nil, err
		}
	}
	groups, err := openGroups(ctx, conn, seen, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	mail := jsstore.New(conn)
	if err := mail.Check(ctx); err != nil {
		return roleservice.Stores{}, nil, err
	}
	for _, stream := range []string{bus.Stream, "KV_" + native.MarksBucket} {
		if _, err := streamInfo(ctx, conn, stream); err != nil {
			return roleservice.Stores{}, nil, err
		}
	}
	marked, err := markstore.New(conn, unreadableWriter, nil)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	buckets[bus.RoleLeasesBucket].seen = seen
	held, err := follow(ctx, buckets[bus.RoleLeasesBucket], logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	return roleservice.Stores{
		Leases:    buckets[bus.RoleLeasesBucket],
		Links:     buckets[bus.RoleSuccessionBucket],
		Outcomes:  buckets[bus.RoleOutcomesBucket],
		Held:      held,
		Mail:      mail,
		MaxAnswer: int(conn.MaxPayload()),
		Groups:    groups,
		Presence:  presences{buckets[native.PresenceBucket], js, logger},
		Marks:     suspendMarks{marked, owners},
		Projects:  &projects{list: buckets[bus.PrivateProjectsBucket], logger: logger, kept: map[string]judged{}},
		Notices:   notices{js, calls},
	}, held.end, nil
}

var errSettings = errors.New("a store has other settings than the role service needs")

func (b *Bucket) checked(ctx context.Context) error {
	info, err := b.info(ctx)
	if err != nil {
		return err
	}
	name, wrong := b.kv.Bucket(), ""
	switch config := info.Config; {
	case config.MaxMsgsPerSubject < KeptValues && name != bus.RoleOutcomesBucket:
		wrong = fmt.Sprintf("keeps %d values of a key, not %d (max_msgs_per_subject)", config.MaxMsgsPerSubject, KeptValues)
	case config.AllowRollup:
		wrong = "lets one message delete others (allow_rollup_hdrs)"
	case config.AllowMsgTTL:
		wrong = "lets a message end before its time (allow_msg_ttl)"
	case config.DenyPurge && name != bus.RoleOutcomesBucket:
		wrong = "lets nobody delete a key (deny_purge)"
	case config.DenyDelete && b.byNumber():
		wrong = "lets nobody delete a value (deny_delete)"
	case config.MaxAge != rolelease.CopyAge && name == bus.RoleOutcomesBucket:
		wrong = fmt.Sprintf("keeps an outcome for %s, not for %s", config.MaxAge, rolelease.CopyAge)
	case config.Metadata[topology.RoleGroupKeysMetadataKey] == topology.RoleGroupKeysUnwritten:
		wrong = fmt.Sprintf("is still being installed (its metadata %s says %s)", topology.RoleGroupKeysMetadataKey, topology.RoleGroupKeysUnwritten)
	default:
		return nil
	}
	return fmt.Errorf("%w: bucket %s %s", errSettings, name, wrong)
}

func openGroups(ctx context.Context, conn *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (groups, error) {
	store := func(name string) *groupStore {
		return &groupStore{Open: func(ctx context.Context) (groupBucket, error) {
			bucket, err := openBucket(ctx, conn, name, signals, logger)
			if err != nil {
				return groupBucket{}, err
			}
			return groupBucket{bucket}, bucket.checked(ctx)
		}}
	}
	g := groups{first: store(bus.RoleGroupsBucket), copied: store(bus.RoleGroupsCopyBucket), seen: seen, signals: signals, logger: logger}
	g.records = roles.GroupStores{First: g.first, Copy: g.copied, Now: time.Now}
	if seen != nil {
		g.records.Seen, g.records.Now = &seen.groups, seen.now
	}
	opened := func(groupBucket) error { return nil }
	first, second := g.first.On(ctx, opened), g.copied.On(ctx, opened)
	switch both := errors.Join(first, second); {
	case errors.Is(both, errSettings), first != nil && second != nil:
		return groups{}, both
	case both != nil:
		logger.ErrorContext(ctx, "one of the two stores of the groups' records cannot be opened, and the other one alone counts", "error", both)
	}
	return g, nil
}

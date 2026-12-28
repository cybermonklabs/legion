package rolestore

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/rolelease"
)

// Open opens every store of the role service over a connection, and starts to follow the leases until the
// returned function is called. The connection must never connect again, and must keep nothing for it
// (nats.ReconnectBufSize(-1)): a write under an old revision could then land in a store that was made again.
// What goes to a session leaves on calls, since the login of the stores may send it nothing. seen belongs to the
// process and outlives its connections. owners are those that set suspend marks here.
//
// It makes no store. It is an error if one is missing, if one would drop a message, a record or an outcome
// before its time, if one could not put back a value that was spoiled, or if one lets nobody delete a key.
func Open(ctx context.Context, conn, calls *nats.Conn, seen *SeenLeases, owners marks.Owners, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores, end, err := open(ctx, conn, calls, seen, owners, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: %w", err)
	}
	return stores, end, nil
}

func open(ctx context.Context, conn, calls *nats.Conn, seen *SeenLeases, owners marks.Owners, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	buckets := map[string]*Bucket{}
	for _, name := range []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket, bus.RoleGroupsBucket,
		native.PresenceBucket, bus.PrivateProjectsBucket,
	} {
		if buckets[name], err = openBucket(ctx, conn, name, signals, logger); err != nil {
			return roleservice.Stores{}, nil, err
		}
	}
	for _, name := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket, bus.RoleOutcomesBucket} {
		info, err := buckets[name].info(ctx)
		if err != nil {
			return roleservice.Stores{}, nil, err
		}
		switch config := info.Config; {
		case config.MaxMsgsPerSubject < KeptValues && name != bus.RoleOutcomesBucket:
			err = fmt.Errorf("bucket %s keeps %d values of a key, not %d (max_msgs_per_subject)", name, config.MaxMsgsPerSubject, KeptValues)
		case config.AllowRollup:
			err = fmt.Errorf("bucket %s lets one message delete others (allow_rollup_hdrs)", name)
		case config.AllowMsgTTL:
			err = fmt.Errorf("bucket %s lets a message end before its time (allow_msg_ttl)", name)
		case config.DenyPurge && name != bus.RoleOutcomesBucket:
			err = fmt.Errorf("bucket %s lets nobody delete a key (deny_purge)", name)
		}
		if err != nil {
			return roleservice.Stores{}, nil, err
		}
	}
	outcomes, err := buckets[bus.RoleOutcomesBucket].info(ctx)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	if age := outcomes.Config.MaxAge; age != rolelease.CopyAge {
		return roleservice.Stores{}, nil, fmt.Errorf("bucket %s keeps an outcome for %s, not for %s", bus.RoleOutcomesBucket, age, rolelease.CopyAge)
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
		Groups:    groups{buckets[bus.RoleGroupsBucket], seen},
		Presence:  presences{buckets[native.PresenceBucket], js, logger},
		Marks:     suspendMarks{marked, owners},
		Projects:  &projects{list: buckets[bus.PrivateProjectsBucket], logger: logger, kept: map[string]judged{}},
		Notices:   notices{js, calls},
	}, held.end, nil
}

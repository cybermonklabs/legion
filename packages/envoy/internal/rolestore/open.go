package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// Open opens every store of the role service over a connection, and starts to follow the leases until the
// returned function is called. The connection must never connect again: a write under an old revision could
// then land in a store that was made again. A push to a session leaves on calls, since the login of the stores has
// no right to send one. seen belongs to the process and outlives its connections.
//
// It makes no store. It is an error if one is missing, if one would drop a message or an outcome before
// its time, if one could not put back a value that was spoiled, or if nobody could delete what has to end there.
// Of the two stores of the groups' records one can be away, and is used once it is there again. It is an error
// while the first of them says that the records are not written yet (topology.RoleGroupKeysMetadataKey).
func Open(ctx context.Context, conn, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores, end, err := open(ctx, conn, calls, seen, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: %w", err)
	}
	return stores, end, nil
}

func open(ctx context.Context, conn, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores, leases, err := openNative(ctx, conn, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	if err := openLog(ctx, &stores, conn, calls, seen, signals, logger); err != nil {
		return roleservice.Stores{}, nil, err
	}
	leases.memory = seen
	held, err := follow(ctx, leases, seen, logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	stores.Held, stores.MaxAnswer = held, int(conn.MaxPayload())
	return stores, held.end, nil
}

func openNative(ctx context.Context, conn *nats.Conn, signals *roleservice.Signals, logger *slog.Logger) (stores roleservice.Stores, leases *Bucket, err error) {
	buckets := map[string]*Bucket{}
	for _, name := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket} {
		if buckets[name], err = openBucket(ctx, conn, name, signals, logger); err != nil {
			return roleservice.Stores{}, nil, err
		}
		info, err := buckets[name].info(ctx)
		if err == nil {
			err = unfit(name, info.Config)
		}
		if err != nil {
			return roleservice.Stores{}, nil, err
		}
	}
	mail := jsstore.New(conn)
	if err := mail.Check(ctx); err != nil {
		return roleservice.Stores{}, nil, err
	}
	leases = buckets[bus.RoleLeasesBucket]
	return roleservice.Stores{Leases: leases, Links: buckets[bus.RoleSuccessionBucket], Outcomes: buckets[bus.RoleOutcomesBucket], Mail: mail}, leases, nil
}

func openLog(ctx context.Context, stores *roleservice.Stores, conn, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) error {
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	groups, err := openGroups(ctx, conn, seen, signals, logger)
	if err != nil {
		return err
	}
	presence, err := openBucket(ctx, conn, native.PresenceBucket, signals, logger)
	if err != nil {
		return err
	}
	private, err := openBucket(ctx, conn, bus.PrivateProjectsBucket, signals, logger)
	if err != nil {
		return err
	}
	if _, err := streamInfo(ctx, conn, bus.Stream); err != nil {
		return err
	}
	stores.Groups = groups
	stores.Presence = presences{presence, js, logger}
	stores.Projects = &projects{list: private, logger: logger, kept: map[string]judged{}}
	stores.Notices = notices{js, calls}
	return nil
}

// ErrGroupsUnwritten says that whoever installs the first store of the groups' records has not written them yet
// (topology.RoleGroupKeysMetadataKey).
var ErrGroupsUnwritten = errors.New("has no records of the groups yet")

// ErrGroupCovered says that a value that is no record lies over the last good record of a group, which still counts.
var ErrGroupCovered = errors.New("a value that is no record lies over the last good one")

func unfit(bucket string, config jetstream.StreamConfig) error {
	if bucket == bus.RoleGroupsBucket && config.Metadata[topology.RoleGroupKeysMetadataKey] == topology.RoleGroupKeysUnwritten {
		return fmt.Errorf("bucket %s %w, and whoever installs it still has to write them (%s is %s)",
			bucket, ErrGroupsUnwritten, topology.RoleGroupKeysMetadataKey, topology.RoleGroupKeysUnwritten)
	}
	return losesRecords(bucket, config)
}

func losesRecords(bucket string, config jetstream.StreamConfig) error {
	outcomes := bucket == bus.RoleOutcomesBucket
	switch {
	case config.MaxMsgsPerSubject < KeptValues && !outcomes:
		return fmt.Errorf("bucket %s keeps %d values of a key, not %d (max_msgs_per_subject)", bucket, config.MaxMsgsPerSubject, KeptValues)
	case config.MaxAge != 0 && !outcomes:
		return fmt.Errorf("bucket %s drops a record after %s (max_age)", bucket, config.MaxAge)
	case config.Discard != jetstream.DiscardNew:
		return fmt.Errorf("bucket %s drops a record to make room (discard)", bucket)
	case config.AllowRollup:
		return fmt.Errorf("bucket %s lets one message delete others (allow_rollup_hdrs)", bucket)
	case config.AllowMsgTTL:
		return fmt.Errorf("bucket %s lets a message end before its time (allow_msg_ttl)", bucket)
	case config.DenyPurge && !outcomes:
		return fmt.Errorf("bucket %s lets nobody delete a key (deny_purge)", bucket)
	case outcomes && config.MaxAge != rolelease.CopyAge:
		return fmt.Errorf("bucket %s keeps an outcome for %s, not for %s", bucket, config.MaxAge, rolelease.CopyAge)
	}
	return nil
}

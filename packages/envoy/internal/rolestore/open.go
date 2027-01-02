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
	var end func()
	stores, err := openLog(ctx, conn, calls, seen, signals, logger)
	if err == nil {
		stores, end, err = openNative(ctx, stores, conn, calls, seen, signals, logger)
	}
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: %w", err)
	}
	stores.LeasesTime = nil
	return stores, end, nil
}

// OpenLog is Open for the stores that topology.ServersOf gives to the servers of the log. Every call to one of the
// others is an error after which the caller can try again, until OpenNative opens them.
func OpenLog(ctx context.Context, conn, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores, err := openLog(ctx, conn, calls, seen, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: the servers of the log: %w", err)
	}
	stores.Leases, stores.Links, stores.Outcomes, stores.Held, stores.Mail = away{}, away{}, away{}, away{}, mailAway{}
	stores.LeasesTime = away{}.time
	return stores, func() {}, nil
}

// OpenNative is Open for the rest of the stores, which stand on the native servers. It returns them together with those
// of ofLog, which OpenLog opened. An answer can leave on either set of servers, so it has to fit both.
func OpenNative(ctx context.Context, ofLog roleservice.Stores, conn, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores, end, err := openNative(ctx, ofLog, conn, calls, seen, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: the native servers: %w", err)
	}
	return stores, end, nil
}

// Unfit says whether err, an error of OpenNative, is the word of the native servers that a store is missing or cannot keep
// what it has to. After any other error each store there can be as it should, and nobody has answered for it.
func Unfit(err error) bool {
	return bus.BucketMissing(err) || errors.Is(err, errUnfit) || errors.Is(err, jsstore.ErrUnfit)
}

func openLog(ctx context.Context, conn, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, error) {
	groups, err := openGroups(ctx, conn, seen, signals, logger)
	if err != nil {
		return roleservice.Stores{}, err
	}
	presence, err := openBucket(ctx, conn, native.PresenceBucket, signals, logger)
	if err != nil {
		return roleservice.Stores{}, err
	}
	private, err := openBucket(ctx, conn, bus.PrivateProjectsBucket, signals, logger)
	if err != nil {
		return roleservice.Stores{}, err
	}
	if _, err := streamInfo(ctx, conn, bus.Stream); err != nil {
		return roleservice.Stores{}, err
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return roleservice.Stores{}, err
	}
	return roleservice.Stores{
		Groups: groups, Presence: presences{presence, js, logger},
		Projects:  &projects{list: private, logger: logger, kept: map[string]judged{}},
		Notices:   notices{log{js}, calls},
		MaxAnswer: int(calls.MaxPayload()),
		Stands:    func() bool { return !conn.IsClosed() },
	}, nil
}

func openNative(ctx context.Context, stores roleservice.Stores, conn, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	buckets := map[string]*Bucket{}
	var missing []error
	for _, name := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket} {
		bucket, err := openFit(ctx, conn, name, signals, logger)
		switch {
		case bus.BucketMissing(err):
			missing = append(missing, err)
		case err != nil:
			return roleservice.Stores{}, nil, err
		}
		buckets[name] = bucket
	}
	mail := jsstore.New(conn)
	if err := errors.Join(append(missing, mail.Check(ctx))...); err != nil {
		return roleservice.Stores{}, nil, err
	}
	leases := buckets[bus.RoleLeasesBucket]
	leases.memory = seen
	held, err := follow(ctx, leases, seen, logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	stores.Leases, stores.Links, stores.Outcomes = leases, buckets[bus.RoleSuccessionBucket], buckets[bus.RoleOutcomesBucket]
	stores.Held, stores.Mail, stores.LeasesTime = held, mail, leases.time
	stores.Notices = notices{stores.Notices, calls}
	stores.MaxAnswer = min(stores.MaxAnswer, int(calls.MaxPayload()))
	ofLog := stores.Stands
	stores.Stands = func() bool { return ofLog() && !conn.IsClosed() }
	return stores, held.end, nil
}

func openFit(ctx context.Context, conn *nats.Conn, name string, signals *roleservice.Signals, logger *slog.Logger) (*Bucket, error) {
	bucket, err := openBucket(ctx, conn, name, signals, logger)
	if err != nil {
		return nil, err
	}
	info, err := bucket.info(ctx)
	if err != nil {
		return nil, err
	}
	if err := unfit(name, info.Config); err != nil {
		return nil, fmt.Errorf("%w: %w", errUnfit, err)
	}
	return bucket, nil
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

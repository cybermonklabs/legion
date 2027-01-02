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
	var stores roleservice.Stores
	leases, err := openNative(ctx, &stores, conn, seen, signals, logger)
	if err == nil {
		err = openLog(ctx, &stores, conn, calls, seen, signals, logger)
	}
	var held *heldLeases
	if err == nil {
		held, err = follow(ctx, leases, seen, logger)
	}
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: %w", err)
	}
	stores.Held = held
	return stores, held.end, nil
}

// OpenLog is Open for the stores that topology.ServersOf gives to the servers of the log. Every call to one of the
// others is an error after which the caller can try again, until OpenNative opens them.
func OpenLog(ctx context.Context, conn, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores := roleservice.Stores{Leases: away{}, Links: away{}, Outcomes: away{}, Held: away{}, Mail: mailAway{}, LeasesTime: away{}.time, LeasesCutoff: away{}.cutoff}
	if err := openLog(ctx, &stores, conn, calls, seen, signals, logger); err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: the servers of the log: %w", err)
	}
	return stores, func() {}, nil
}

// OpenNative is Open for the rest of the stores, which stand on the native servers. It returns them together with those
// of ofLog, which OpenLog opened. An answer can leave on either set of servers, so it has to fit both.
func OpenNative(ctx context.Context, ofLog roleservice.Stores, conn, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores := ofLog
	leases, err := openNative(ctx, &stores, conn, seen, signals, logger)
	var held *heldLeases
	if err == nil {
		held, err = follow(ctx, leases, seen, logger)
	}
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: the native servers: %w", err)
	}
	stores.Held, stores.LeasesTime, stores.Notices = held, leases.time, notices{ofLog.Notices, calls}
	stores.MaxAnswer = min(ofLog.MaxAnswer, int(calls.MaxPayload()))
	stores.Stands = func() bool { return ofLog.Stands() && !conn.IsClosed() }
	return stores, held.end, nil
}

// Unfit says whether err, an error of OpenNative, is the word of the native servers that a store is missing or cannot
// keep what it has to. After any other error each store there can be as it should, and nobody has answered for it.
func Unfit(err error) bool {
	return bus.BucketMissing(err) || errors.Is(err, errUnfit) || errors.Is(err, jsstore.ErrUnfit)
}

func openLog(ctx context.Context, stores *roleservice.Stores, conn, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) error {
	groups, err := openGroups(ctx, conn, seen, signals, logger)
	if err != nil {
		return err
	}
	stores.GiveUpStop = groups.giveUpStop
	stores.EndDeadMove = groups.endDeadMove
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
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	stores.Groups = groups
	stores.Presence = presences{presence, js, logger}
	stores.Projects = &projects{list: private, logger: logger, kept: map[string]judged{}}
	stores.Notices = notices{log{js}, calls}
	stores.MaxAnswer = int(calls.MaxPayload())
	stores.Stands = func() bool { return !conn.IsClosed() }
	return nil
}

func openNative(ctx context.Context, stores *roleservice.Stores, conn *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (*Bucket, error) {
	buckets := map[string]*Bucket{}
	var missing []error
	for _, name := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket} {
		bucket, err := openFit(ctx, conn, name, signals, logger)
		switch {
		case bus.BucketMissing(err):
			missing = append(missing, err)
		case err != nil:
			return nil, err
		}
		buckets[name] = bucket
	}
	mail := jsstore.New(conn)
	if err := errors.Join(append(missing, mail.Check(ctx))...); err != nil {
		return nil, err
	}
	leases := buckets[bus.RoleLeasesBucket]
	leases.memory = seen
	stores.Leases, stores.Links, stores.Outcomes = leases, buckets[bus.RoleSuccessionBucket], buckets[bus.RoleOutcomesBucket]
	stores.Mail, stores.LeasesCutoff = mail, leases.cutoff
	return leases, nil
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

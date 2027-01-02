package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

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
	all := servers{topology.LogServers: {conn: conn}, topology.NativeServers: {conn: conn}}
	stores, end, err := all.open(ctx, calls, seen, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	stores.MaxAnswer, stores.Stands = int(conn.MaxPayload()), standing(conn)
	return stores, end, nil
}

// Connections are those of one shift to one set of NATS servers, as Open takes them.
type Connections struct{ Stores, Calls *nats.Conn }

// OpenSets is Open where topology.ServersOf divides the stores between two sets of servers. Without connections to the
// native ones it opens the rest, and every call to a store there is an error after which the caller can try again. An
// answer can leave on either set, so it has to fit both.
func OpenSets(ctx context.Context, ofLog, ofNative Connections, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	sets := servers{
		topology.LogServers:    {conn: ofLog.Stores, name: "the servers of the log"},
		topology.NativeServers: {conn: ofNative.Stores, name: "the native servers"},
	}
	stores, end, err := sets.open(ctx, ofNative.Calls, seen, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	stores.MaxAnswer, stores.Stands = int(ofLog.Calls.MaxPayload()), standing(ofLog.Stores, ofNative.Stores)
	if ofNative.Calls != nil {
		stores.MaxAnswer = min(stores.MaxAnswer, int(ofNative.Calls.MaxPayload()))
	}
	return stores, end, nil
}

func standing(conns ...*nats.Conn) func() bool {
	return func() bool {
		return !slices.ContainsFunc(conns, func(conn *nats.Conn) bool { return conn != nil && conn.IsClosed() })
	}
}

// Unfit says whether err, an error of OpenSets, is the word of the native servers that a store is missing or cannot keep
// what it has to. After any other error each store there can be as it should, and nobody has answered for it.
func Unfit(err error) bool {
	return bus.BucketMissing(err) || errors.Is(err, errUnfit) || errors.Is(err, jsstore.ErrUnfit)
}

type servers map[topology.ServerSet]struct {
	conn *nats.Conn
	name string
}

func on[T any](s servers, stream string, open func(conn *nats.Conn) (T, error)) (T, error) {
	var none T
	set, err := topology.ServersOf(stream)
	if err != nil {
		return none, err
	}
	opened, err := open(s[set].conn)
	if name := s[set].name; err != nil && name != "" {
		err = fmt.Errorf("%s: %w", name, err)
	}
	return opened, err
}

func (s servers) open(ctx context.Context, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores, end, err := s.openHalves(ctx, calls, seen, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: %w", err)
	}
	return stores, end, nil
}

func (s servers) openHalves(ctx context.Context, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	if s[topology.NativeServers].conn == nil {
		stores := roleservice.Stores{Leases: away{}, Links: away{}, Outcomes: away{}, Held: away{}, Mail: mailAway{}, LeasesTime: away{}.time, LeasesCutoff: away{}.cutoff}
		err := s.openLog(ctx, &stores, calls, seen, signals, logger)
		return stores, func() {}, err
	}
	stores, leases, err := s.openNative(ctx, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	if err := s.openLog(ctx, &stores, calls, seen, signals, logger); err != nil {
		return roleservice.Stores{}, nil, err
	}
	if s[topology.NativeServers].conn != s[topology.LogServers].conn {
		stores.LeasesTime = leases.time
	}
	leases.memory = seen
	held, err := follow(ctx, leases, seen, logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	stores.Held = held
	return stores, held.end, nil
}

func (s servers) openNative(ctx context.Context, signals *roleservice.Signals, logger *slog.Logger) (stores roleservice.Stores, leases *Bucket, err error) {
	buckets := map[string]*Bucket{}
	var missing []error
	for _, name := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket} {
		buckets[name], err = on(s, "KV_"+name, func(conn *nats.Conn) (*Bucket, error) {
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
		})
		switch {
		case bus.BucketMissing(err):
			missing = append(missing, err)
		case err != nil:
			return roleservice.Stores{}, nil, err
		}
	}
	mail, err := on(s, topology.RoleMailStream(0).Name(), func(conn *nats.Conn) (*jsstore.Store, error) {
		mail := jsstore.New(conn)
		return mail, mail.Check(ctx)
	})
	if err := errors.Join(append(missing, err)...); err != nil {
		return roleservice.Stores{}, nil, err
	}
	leases = buckets[bus.RoleLeasesBucket]
	return roleservice.Stores{
		Leases: leases, Links: buckets[bus.RoleSuccessionBucket], Outcomes: buckets[bus.RoleOutcomesBucket], Mail: mail, LeasesCutoff: leases.cutoff,
	}, leases, nil
}

func (s servers) openLog(ctx context.Context, stores *roleservice.Stores, calls *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) error {
	groups, err := on(s, "KV_"+bus.RoleGroupsBucket, func(conn *nats.Conn) (groups, error) {
		return openGroups(ctx, conn, seen, signals, logger)
	})
	if err != nil {
		return err
	}
	stores.GiveUpStop = groups.giveUpStop
	presence, err := on(s, "KV_"+native.PresenceBucket, func(conn *nats.Conn) (*Bucket, error) {
		return openBucket(ctx, conn, native.PresenceBucket, signals, logger)
	})
	if err != nil {
		return err
	}
	private, err := on(s, "KV_"+bus.PrivateProjectsBucket, func(conn *nats.Conn) (*Bucket, error) {
		return openBucket(ctx, conn, bus.PrivateProjectsBucket, signals, logger)
	})
	if err != nil {
		return err
	}
	js, err := on(s, bus.Stream, func(conn *nats.Conn) (jetstream.JetStream, error) {
		if _, err := streamInfo(ctx, conn, bus.Stream); err != nil {
			return nil, err
		}
		return jetstream.New(conn)
	})
	if err != nil {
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

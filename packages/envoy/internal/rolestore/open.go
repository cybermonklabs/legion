package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailbox/jsstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// Open opens every store of the role service over a connection, and starts to follow the leases until the
// returned function is called. The connection must never connect again: a write under an old revision could
// then land in a store that was made again.
//
// It makes no store. It is an error if one is missing, if one would drop a message or an outcome before
// its time, if one could not put back a value that was spoiled, or if nobody could delete what has to end there.
// Of the two stores of the groups' records one can be away, and is used once it is there again. It is an error
// while the first of them says that the records are not written yet (topology.RoleGroupKeysMetadataKey).
func Open(ctx context.Context, conn *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores, end, err := open(ctx, conn, seen, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: %w", err)
	}
	return stores, end, nil
}

func open(ctx context.Context, conn *nats.Conn, seen *Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	buckets := map[string]*Bucket{}
	var leasesID string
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
		if name == bus.RoleLeasesBucket {
			leasesID = info.Config.Metadata[bus.StreamIDMetadataKey]
		}
	}
	groups, err := openGroups(ctx, conn, seen, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	for _, name := range []string{native.PresenceBucket, bus.PrivateProjectsBucket} {
		if buckets[name], err = openBucket(ctx, conn, name, signals, logger); err != nil {
			return roleservice.Stores{}, nil, err
		}
	}
	mail, err := streamInfo(ctx, conn, native.RoleMailboxStream, "")
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	switch config := mail.Config; {
	case config.MaxAge != 0:
		err = fmt.Errorf("stream %s drops an unread message after %s", native.RoleMailboxStream, config.MaxAge)
	case config.Discard != jetstream.DiscardNew:
		err = fmt.Errorf("stream %s drops an unread message to make room", native.RoleMailboxStream)
	case config.MaxMsgsPerSubject != 1:
		err = fmt.Errorf("stream %s keeps %d messages of a subject, not 1 (max_msgs_per_subject)", native.RoleMailboxStream, config.MaxMsgsPerSubject)
	case !config.DiscardNewPerSubject:
		err = fmt.Errorf("stream %s drops an unread message for a newer one on its subject (discard_new_per_subject)", native.RoleMailboxStream)
	case config.AllowRollup:
		err = fmt.Errorf("stream %s lets a message roll up unread ones (allow_rollup_hdrs)", native.RoleMailboxStream)
	case config.DenyPurge:
		err = fmt.Errorf("stream %s lets no message end (deny_purge)", native.RoleMailboxStream)
	}
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	if _, err := streamInfo(ctx, conn, bus.Stream, ""); err != nil {
		return roleservice.Stores{}, nil, err
	}
	held, err := follow(ctx, buckets[bus.RoleLeasesBucket], leasesID, &seen.leases, logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	return roleservice.Stores{
		Leases:    buckets[bus.RoleLeasesBucket],
		Links:     buckets[bus.RoleSuccessionBucket],
		Outcomes:  buckets[bus.RoleOutcomesBucket],
		Held:      held,
		Mail:      jsstore.New(conn, native.RoleMailboxStream),
		MaxAnswer: int(conn.MaxPayload()),
		Groups:    groups,
		Presence:  presences{buckets[native.PresenceBucket], js},
		Marks:     noMarks{},
		Projects:  &projects{list: buckets[bus.PrivateProjectsBucket], logger: logger, kept: map[string]judged{}},
		Notices:   notices{js},
	}, held.end, nil
}

type noMarks struct{}

func (noMarks) Read(context.Context, string) (rolelease.Mark, error) {
	return rolelease.Mark{Stands: rolelease.No}, nil
}

func (noMarks) Standing(context.Context) (map[string]rolelease.Mark, error) {
	return map[string]rolelease.Mark{}, nil
}

// ErrGroupsUnwritten says that whoever installs the first store of the groups' records has not written them yet
// (topology.RoleGroupKeysMetadataKey).
var ErrGroupsUnwritten = errors.New("has no records of the groups yet")

// ErrGroupCovered says that a value that is no record lies over the last good record of a group, which still counts.
var ErrGroupCovered = errors.New("a value that is no record lies over the last good one")

func unfit(bucket string, config jetstream.StreamConfig) error {
	outcomes := bucket == bus.RoleOutcomesBucket
	switch {
	case bucket == bus.RoleGroupsBucket && config.Metadata[topology.RoleGroupKeysMetadataKey] == topology.RoleGroupKeysUnwritten:
		return fmt.Errorf("bucket %s %w, and whoever installs it still has to write them (%s is %s)",
			bucket, ErrGroupsUnwritten, topology.RoleGroupKeysMetadataKey, topology.RoleGroupKeysUnwritten)
	case config.MaxMsgsPerSubject < KeptValues && !outcomes:
		return fmt.Errorf("bucket %s keeps %d values of a key, not %d (max_msgs_per_subject)", bucket, config.MaxMsgsPerSubject, KeptValues)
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

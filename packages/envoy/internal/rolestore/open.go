package rolestore

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	// OutcomesBucket holds what became of each send, under the id of its copy.
	OutcomesBucket = "envoy_role_outcomes"
	// MailStream holds the unread messages of every role.
	MailStream = "ENVOY_ROLE_MAILBOXES"
)

// Open opens every store of the role service over the connection that client has now, and starts to
// follow the leases until the returned function is called. Client must not reconnect: a write under an old
// revision could then land in a store that was made again.
//
// It makes no store. It is an error if one is missing, if one would drop a message or an outcome before
// its time, or if one could not put back a value that was spoiled.
func Open(ctx context.Context, client *bus.Client, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores, end, err := open(ctx, client, signals, logger)
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: %w", err)
	}
	return stores, end, nil
}

func open(ctx context.Context, client *bus.Client, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
	conn := client.Connection()
	js, err := jetstream.New(conn)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	buckets := map[string]*Bucket{}
	for _, name := range []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, OutcomesBucket, bus.RoleGroupsBucket,
		native.PresenceBucket, bus.PrivateProjectsBucket,
	} {
		if buckets[name], err = openBucket(ctx, conn, name, signals, logger); err != nil {
			return roleservice.Stores{}, nil, err
		}
	}
	for _, name := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket} {
		info, err := buckets[name].info(ctx)
		if err != nil {
			return roleservice.Stores{}, nil, err
		}
		switch config := info.Config; {
		case config.MaxMsgsPerSubject < KeptValues:
			err = fmt.Errorf("bucket %s keeps %d values of a key, not %d (max_msgs_per_subject)", name, config.MaxMsgsPerSubject, KeptValues)
		case !config.AllowMsgTTL:
			err = fmt.Errorf("bucket %s allows no message a life of its own (allow_msg_ttl)", name)
		case !config.AllowRollup:
			err = fmt.Errorf("bucket %s allows no roll-up (allow_rollup_hdrs)", name)
		}
		if err != nil {
			return roleservice.Stores{}, nil, err
		}
	}
	outcomes, err := buckets[OutcomesBucket].info(ctx)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	if age := outcomes.Config.MaxAge; age != rolelease.CopyAge {
		return roleservice.Stores{}, nil, fmt.Errorf("bucket %s keeps an outcome for %s, not for %s", OutcomesBucket, age, rolelease.CopyAge)
	}
	mail, err := streamInfo(ctx, conn, MailStream)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	switch config := mail.Config; {
	case config.MaxAge != 0:
		err = fmt.Errorf("stream %s drops an unread message after %s", MailStream, config.MaxAge)
	case config.Discard != jetstream.DiscardNew:
		err = fmt.Errorf("stream %s drops an unread message to make room", MailStream)
	case config.MaxMsgsPerSubject != 1:
		err = fmt.Errorf("stream %s keeps %d messages of a subject, not 1 (max_msgs_per_subject)", MailStream, config.MaxMsgsPerSubject)
	case !config.DiscardNewPerSubject:
		err = fmt.Errorf("stream %s drops an unread message for a newer one on its subject (discard_new_per_subject)", MailStream)
	case config.AllowRollup:
		err = fmt.Errorf("stream %s lets a message roll up unread ones (allow_rollup_hdrs)", MailStream)
	}
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	if _, err := streamInfo(ctx, conn, bus.Stream); err != nil {
		return roleservice.Stores{}, nil, err
	}
	held, err := follow(ctx, buckets[bus.RoleLeasesBucket], logger)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	return roleservice.Stores{
		Leases:    buckets[bus.RoleLeasesBucket],
		Links:     buckets[bus.RoleSuccessionBucket],
		Outcomes:  buckets[OutcomesBucket],
		Held:      held,
		Mail:      jsstore.New(conn, MailStream),
		MaxAnswer: int(conn.MaxPayload()),
		Groups:    groups{buckets[bus.RoleGroupsBucket]},
		Presence:  presences{buckets[native.PresenceBucket], js},
		Marks:     noMarks{},
		Projects:  &projects{list: buckets[bus.PrivateProjectsBucket], logger: logger, kept: map[string]judged{}},
		Notices:   notices{js},
	}, held.end, nil
}

// noMarks says that nobody is suspended, since no program sets a suspend mark that the service could read.
type noMarks struct{}

func (noMarks) Read(context.Context, string) (rolelease.Mark, error) {
	return rolelease.Mark{Stands: rolelease.No}, nil
}

func (noMarks) Standing(context.Context) (map[string]rolelease.Mark, error) {
	return map[string]rolelease.Mark{}, nil
}

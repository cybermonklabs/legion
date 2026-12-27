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
// It makes no store. It is an error if one is missing, or if one would drop a message or an outcome before
// its time.
func Open(ctx context.Context, client *bus.Client, budget roleservice.Budget, logger *slog.Logger) (roleservice.Stores, func(), error) {
	stores, end, err := open(ctx, client, budget, logger)
	if err != nil {
		return roleservice.Stores{}, nil, fmt.Errorf("open the stores of the role service: %w", err)
	}
	return stores, end, nil
}

func open(ctx context.Context, client *bus.Client, budget roleservice.Budget, logger *slog.Logger) (roleservice.Stores, func(), error) {
	conn := client.Connection()
	js, err := jetstream.New(conn)
	if err != nil {
		return roleservice.Stores{}, nil, err
	}
	buckets := map[string]*Bucket{}
	for _, name := range []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, OutcomesBucket, bus.RoleClaimBucket,
		native.PresenceBucket, bus.PrivateProjectsBucket,
	} {
		if buckets[name], err = openBucket(ctx, conn, name); err != nil {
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
	if age := mail.Config.MaxAge; age != 0 {
		return roleservice.Stores{}, nil, fmt.Errorf("stream %s drops an unread message after %s", MailStream, age)
	}
	if mail.Config.Discard != jetstream.DiscardNew {
		return roleservice.Stores{}, nil, fmt.Errorf("stream %s drops an unread message to make room", MailStream)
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
		Groups:    groups{buckets[bus.RoleClaimBucket]},
		Presence:  presences{buckets[native.PresenceBucket], js},
		Marks:     noMarks{},
		Projects:  &projects{list: buckets[bus.PrivateProjectsBucket], logger: logger, kept: map[string]judged{}},
		Notices:   notices{js},
		Budget:    budget,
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

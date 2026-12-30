package privateprojects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	eventStoreEvery = 15 * time.Second
	eventStoreWait  = 5 * time.Second
)

const publicProjects = `SELECT replica_name AS replica, mapKeys(replica_is_active) AS registered,
    (SELECT groupArray(project_key) FROM events.public_projects) AS public
FROM system.replicas
WHERE database = 'events' AND table = 'project_visibility'
FORMAT JSONEachRow`

// EventStore reads what each replica of Dispatch's event store (ClickHouse) shows as public.
type EventStore struct {
	addresses func(context.Context) ([]string, error)
	query     func(ctx context.Context, address, statement string) (string, error)
}

// NewEventStore reads the store at base, an http(s) URL whose host has the address of each
// replica, as login, which has to read events.public_projects and system.replicas.
func NewEventStore(base string, login telemetry.Login) (*EventStore, error) {
	parsed, err := url.Parse(base)
	if err != nil || parsed.Hostname() == "" {
		return nil, errors.New("the event store's URL names no host")
	}
	clients := map[string]*telemetry.Client{}
	return &EventStore{
		addresses: func(ctx context.Context) ([]string, error) { return addressesOf(ctx, parsed.Hostname()) },
		query: func(ctx context.Context, address, statement string) (string, error) {
			if clients[address] == nil {
				clients[address] = telemetry.NewClientAt(base, login, address)
			}
			return clients[address].Query(ctx, statement)
		},
	}, nil
}

// NoEventStore is CountConfig.EventStore for a Dispatch that has none: it shows no project.
func NoEventStore(context.Context) ([]string, error) { return nil, nil }

// Public answers each project that a replica lists in events.public_projects. It asks each replica
// for at most five seconds, and is an error where one that the store has registered did not answer.
// One goroutine at a time may call it.
func (s *EventStore) Public(ctx context.Context) ([]string, error) {
	addresses, err := s.addresses(ctx)
	if err != nil {
		return nil, fmt.Errorf("find the event store's replicas: %w", err)
	}
	var public, answered, registered []string
	for _, address := range addresses {
		shown, err := s.ask(ctx, address)
		if err != nil {
			return nil, fmt.Errorf("ask the event store's replica at %s: %w", address, err)
		}
		public = append(public, shown.Public...)
		answered = append(answered, shown.Replica)
		registered = append(registered, shown.Registered...)
	}
	if len(registered) == 0 {
		return nil, errors.New("the event store names no replica")
	}
	for _, replica := range registered {
		if !slices.Contains(answered, replica) {
			return nil, fmt.Errorf("no address of the event store reaches its replica %s", replica)
		}
	}
	return public, nil
}

type replicaShows struct {
	Replica    string   `json:"replica"`
	Registered []string `json:"registered"`
	Public     []string `json:"public"`
}

func (s *EventStore) ask(ctx context.Context, address string) (replicaShows, error) {
	ctx, cancel := context.WithTimeout(ctx, eventStoreWait)
	defer cancel()
	var shows replicaShows
	body, err := s.query(ctx, address, publicProjects)
	if err != nil {
		return shows, err
	}
	if err := json.Unmarshal([]byte(body), &shows); err != nil {
		return shows, fmt.Errorf("read its one row: %w", err)
	}
	return shows, nil
}

func addressesOf(ctx context.Context, host string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, eventStoreWait)
	defer cancel()
	var failures []error
	for _, network := range []string{"ip4", "ip6"} {
		found, err := net.DefaultResolver.LookupNetIP(ctx, network, host)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		addresses := make([]string, len(found))
		for i, address := range found {
			addresses[i] = address.Unmap().String()
		}
		return addresses, nil
	}
	return nil, errors.Join(failures...)
}

type eventStoreAnswer struct {
	asked  time.Time
	public []string
	err    error
}

func (c *Count) askEventStore(ctx context.Context) time.Time {
	if c.config.EventStore == nil || !c.anyGoing() {
		return time.Time{}
	}
	asked := c.config.Clock.Now()
	public, err := c.config.EventStore(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.eventStore = eventStoreAnswer{asked: asked, public: public, err: err}
	return asked.Add(eventStoreEvery)
}

func (c *Count) eventStoreCheck(began time.Time) access.SwitchCondition {
	return func(_ context.Context, _ pgx.Tx, project string, _ int64) (string, error) {
		if !c.hiddenInEventStore(project, began) {
			return missingEventStore, nil
		}
		return "", nil
	}
}

func (c *Count) hiddenInEventStore(project string, began time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	last := c.eventStore
	return !last.asked.IsZero() && !last.asked.Before(began) && last.err == nil && !slices.Contains(last.public, project)
}

package natscensus

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

// JSZ is one server's answer about its JetStream. Server is the name of the server that was asked.
// Data is the body of its /jsz, or the data of its answer to natsgrant.HoldCensusJsz. Ask for the
// accounts, the streams, the consumers, the direct consumers and the configuration.
//
// An answer without the accounts, the streams, the consumers or the configuration is refused. An
// answer without the direct consumers looks like that of a server that has none: nats-server counts
// them nowhere in it.
type JSZ struct {
	Server string
	Data   []byte
}

// Store is one stream and the subjects that it takes. An empty Account stands for each account that
// has a stream of this name, or for every account where none has one. OnlyWhereHeld says that the
// deploy does not make the store, so it counts in no account that has no stream of this name.
type Store struct {
	Account, Name string
	Subjects      []string
	OnlyWhereHeld bool
}

// NotificationStore is the stream of the notifications with the subjects that this release gives it. Its
// listeners make it, and no deploy does.
func NotificationStore() Store {
	return Store{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), OnlyWhereHeld: true}
}

// StoredReader is a consumer that delivers to a subject that a store of its own account takes, so
// the store stores each delivery as a new message. Server is the first server that reported the
// consumer, Stream is the stream that it reads, and Store is the one that takes its deliver
// subject. AfterDeploy says that only the declared subjects of the store take it, not those that
// the store has now. A Direct consumer is known to its Server alone.
type StoredReader struct {
	Server, Account     string
	Stream, Name        string
	DeliverSubject      string
	Store               string
	Direct, AfterDeploy bool
}

// AnsweredServer is a server that answered, and its id, which is a new one after each start.
type AnsweredServer struct{ Name, ID string }

// StoredReaders is what FindStoredReaders read: the servers, in the order of their answers, and the
// readers that it found, by account, store, stream and name. A reader that two stores take is
// listed once for each.
type StoredReaders struct {
	Servers []AnsweredServer
	Readers []StoredReader
}

// ErrStoredReader says that every server answered and that a store takes what a reader delivers. The
// error that wraps it names each such store and the number of its readers, and no reader and no
// subject, since each can hold the name of a project or a session.
var ErrStoredReader = errors.New("natscensus: a store takes what a reader delivers")

// ErrNoStore refuses a call that declares no store. A reader that only the declared subjects take
// would then be missing from the result, and nothing would say so.
var ErrNoStore = errors.New("natscensus: no store is declared, so a reader that only the deploy's stores take would be missing")

// FindStoredReaders finds the consumers that deliver to a subject that a store of their own account
// takes, now or after the deploy. servers are the servers that must answer, answers are what they
// answered, and declared are the stores with the subjects that they have after the deploy. The
// subjects that the stores have now come from the answers.
//
// Where it finds a reader, the result is complete and the error is ErrStoredReader. Every other
// error comes with no result. ErrPartial says that the answers leave something out: a server that
// is missing, answered twice or is not one of servers, two names for one server, a cluster with
// more JetStream servers than servers names, or an answer without a part that JSZ asks for.
// ErrServerSilent stands beside it where missing servers are the only problem.
func FindStoredReaders(servers []string, answers []JSZ, declared []Store) (StoredReaders, error) {
	return findStoredReaders(servers, answers, declared, len(servers))
}

// FindStoredReadersOnRunning is FindStoredReaders for a caller that has seen that no other server than
// servers runs. JetStream counts a server that has gone until somebody removes it from its group, so here a
// cluster with more JetStream servers than servers names is no refusal.
func FindStoredReadersOnRunning(servers []string, answers []JSZ, declared []Store) (StoredReaders, error) {
	return findStoredReaders(servers, answers, declared, math.MaxInt)
}

func findStoredReaders(servers []string, answers []JSZ, declared []Store, members int) (StoredReaders, error) {
	switch {
	case len(servers) == 0:
		return StoredReaders{}, ErrNoServer
	case len(declared) == 0:
		return StoredReaders{}, ErrNoStore
	}
	read, err := readJetStreams(servers, answers, members)
	if err != nil {
		return StoredReaders{}, err
	}
	stores := storesOf(read, declared)
	var found StoredReaders
	seen := map[StoredReader]bool{}
	for _, js := range read {
		found.Servers = append(found.Servers, AnsweredServer{Name: js.server, ID: js.ID})
		for _, account := range js.Accounts {
			for _, stream := range account.Streams {
				for _, consumer := range slices.Concat(stream.Consumers, stream.DirectConsumers) {
					for name, store := range stores[account.Name] {
						now := takes(store.now, consumer.Config.DeliverSubject)
						if !now && !takes(store.after, consumer.Config.DeliverSubject) {
							continue
						}
						reader := StoredReader{
							Server: js.server, Account: account.Name, Stream: stream.Name, Name: consumer.Name,
							DeliverSubject: consumer.Config.DeliverSubject, Store: name,
							Direct: consumer.Config.Direct, AfterDeploy: !now,
						}
						copied := reader
						if !reader.Direct {
							copied.Server = ""
						}
						if !seen[copied] {
							seen[copied] = true
							found.Readers = append(found.Readers, reader)
						}
					}
				}
			}
		}
	}
	slices.SortFunc(found.Readers, func(a, b StoredReader) int {
		return cmp.Or(cmp.Compare(a.Account, b.Account), cmp.Compare(a.Store, b.Store),
			cmp.Compare(a.Stream, b.Stream), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Server, b.Server))
	})
	return found, found.refusal()
}

func (s StoredReaders) refusal() error {
	if len(s.Readers) == 0 {
		return nil
	}
	var stores []string
	for rest := s.Readers; len(rest) > 0; {
		first, readers, later := rest[0], 0, 0
		for _, reader := range rest {
			if reader.Account != first.Account || reader.Store != first.Store {
				break
			}
			readers++
			if reader.AfterDeploy {
				later++
			}
		}
		stores = append(stores, fmt.Sprintf("store %q of account %q: %d, of which %d only after the deploy", first.Store, first.Account, readers, later))
		rest = rest[readers:]
	}
	return fmt.Errorf("%w: readers by store: %s", ErrStoredReader, strings.Join(stores, "; "))
}

type storeSubjects struct{ now, after []string }

func storesOf(read []jetStream, declared []Store) map[string]map[string]storeSubjects {
	stores := map[string]map[string]storeSubjects{}
	for _, js := range read {
		for _, account := range js.Accounts {
			if stores[account.Name] == nil {
				stores[account.Name] = map[string]storeSubjects{}
			}
			for _, stream := range account.Streams {
				held := stores[account.Name][stream.Name]
				held.now = append(held.now, stream.Config.Subjects...)
				stores[account.Name][stream.Name] = held
			}
		}
	}
	for _, store := range declared {
		held := false
		for _, names := range stores {
			_, holds := names[store.Name]
			held = held || holds
		}
		for account, names := range stores {
			subjects, holds := names[store.Name]
			if store.OnlyWhereHeld && !holds {
				continue
			}
			if account == store.Account || store.Account == "" && (holds || !held) {
				subjects.after = append(subjects.after, store.Subjects...)
				names[store.Name] = subjects
			}
		}
	}
	return stores
}

func takes(subjects []string, deliver string) bool {
	return deliver != "" && slices.ContainsFunc(subjects, func(subject string) bool { return bus.SubjectsOverlap(subject, deliver) })
}

type jetStream struct {
	server string

	ID        string `json:"server_id"`
	Disabled  bool   `json:"disabled"`
	Total     int    `json:"total"`
	Streams   int    `json:"streams"`
	Consumers int    `json:"consumers"`
	Meta      struct {
		Size int `json:"cluster_size"`
	} `json:"meta_cluster"`
	Accounts []struct {
		Name    string          `json:"id"`
		Streams []accountStream `json:"stream_detail"`
	} `json:"account_details"`
}

type accountStream struct {
	Name   string `json:"name"`
	Config *struct {
		Subjects []string `json:"subjects"`
	} `json:"config"`
	Consumers       []streamConsumer `json:"consumer_detail"`
	DirectConsumers []streamConsumer `json:"direct_consumer_detail"`
}

type streamConsumer struct {
	Name   string `json:"name"`
	Config *struct {
		DeliverSubject string `json:"deliver_subject"`
		Direct         bool   `json:"direct"`
	} `json:"config"`
}

func readJetStreams(servers []string, answers []JSZ, members int) ([]jetStream, error) {
	read := make([]jetStream, 0, len(servers))
	for _, a := range answers {
		if !slices.Contains(servers, a.Server) {
			return nil, fmt.Errorf("%w: %q is no declared server", ErrPartial, a.Server)
		}
		js := jetStream{server: a.Server}
		if err := json.Unmarshal(a.Data, &js); err != nil {
			return nil, fmt.Errorf("%w: %q's JSZ: %w", ErrPartial, a.Server, err)
		}
		if omitted := js.omitted(); omitted != "" {
			return nil, fmt.Errorf("%w: %q's JSZ has %s", ErrPartial, a.Server, omitted)
		}
		for _, other := range read {
			switch {
			case other.server == js.server:
				return nil, fmt.Errorf("%w: %q answered twice", ErrPartial, js.server)
			case other.ID == js.ID:
				return nil, fmt.Errorf("%w: %q and %q are one server, %s", ErrPartial, other.server, js.server, js.ID)
			}
		}
		if js.Meta.Size > members {
			return nil, fmt.Errorf("%w: %q is in a cluster of %d JetStream servers, and %d are declared: %s",
				ErrPartial, js.server, js.Meta.Size, len(servers), quoted(servers))
		}
		read = append(read, js)
	}
	missing := slices.DeleteFunc(slices.Clone(servers), func(name string) bool {
		return slices.ContainsFunc(read, func(js jetStream) bool { return js.server == name })
	})
	if len(missing) > 0 {
		return nil, silent{fmt.Errorf("%w: no JSZ from %s of the declared %s", ErrPartial, quoted(missing), quoted(servers))}
	}
	return read, nil
}

func (js jetStream) omitted() string {
	streams, consumers := 0, 0
	for _, account := range js.Accounts {
		for _, stream := range account.Streams {
			if stream.Config == nil {
				return fmt.Sprintf("the stream %q without its configuration", stream.Name)
			}
			for _, consumer := range slices.Concat(stream.Consumers, stream.DirectConsumers) {
				if consumer.Config == nil {
					return fmt.Sprintf("a consumer of the stream %q without its configuration", stream.Name)
				}
			}
			streams++
			consumers += len(stream.Consumers)
		}
	}
	switch {
	case js.ID == "":
		return "no server id"
	case js.Disabled:
		return "JetStream disabled"
	case len(js.Accounts) < js.Total:
		return fmt.Sprintf("%d of its %d accounts", len(js.Accounts), js.Total)
	case streams == 0 && js.Streams > 0:
		return fmt.Sprintf("none of its %d streams", js.Streams)
	case consumers == 0 && js.Consumers > 0:
		return fmt.Sprintf("none of its %d consumers", js.Consumers)
	}
	return ""
}

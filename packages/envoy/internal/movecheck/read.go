package movecheck

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

// answerWait is how long a server has for its answer. No answer of a store or of the list of connections says that it is the
// last one, so each question for that list takes all of it.
const answerWait = 2 * time.Second

// Stack is where the questions go. Log are the servers of the notification log, with the two logins of the program that moves a
// group: Stores asks for stores, and System for the connections. Own are the role service's own servers, and none on a stack
// with one set.
type Stack struct {
	Log, Own       []Server
	Stores, System *nats.Conn
}

// Read asks the servers for everything that Obstacles and Doubts judge. What has no answer comes back as such.
func Read(ctx context.Context, stack Stack) Found {
	found := Found{Rule: natsversion.CurrentHubRule()}
	var asks sync.WaitGroup
	asks.Go(func() { found.Builds = ReadBuilds(ctx, stack.Log, stack.Own) })
	asks.Go(func() {
		names := make([]string, 0, len(stack.Log))
		for _, server := range stack.Log {
			names = append(names, server.Name)
		}
		found.Connections, found.ConnectionsErr = natscensus.ReadConnections(ctx, stack.System, natscensus.Options{Servers: names, Wait: answerWait})
	})
	asks.Go(func() {
		names := []string{SessionStore}
		if len(stack.Own) > 0 {
			names = append(names, ownStores()...)
		}
		stores := AskStores(ctx, stack.Stores, names)
		found.Sessions, found.Strays = stores[0], stores[1:]
	})
	asks.Wait()
	return found
}

// ownStores are the stores that only the role service uses. The two of the groups' records are not among them, since the
// listeners read those.
func ownStores() []string {
	stores := []string{"KV_" + topology.RoleLeasesBucket, "KV_" + topology.RoleSuccessionBucket, "KV_" + topology.RoleOutcomesBucket}
	for n := range topology.RoleMailStreams {
		stores = append(stores, n.Name())
	}
	return stores
}

// ReadBuilds asks each server of the sets for its build, by its own address.
func ReadBuilds(ctx context.Context, sets ...[]Server) []Build {
	var builds []Build
	for _, set := range sets {
		for _, server := range set {
			builds = append(builds, Build{Server: server})
		}
	}
	ctx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	var asks sync.WaitGroup
	for i := range builds {
		asks.Go(func() {
			b := &builds[i]
			b.Said, b.Build, b.Err = bus.ServerBuildAt(ctx, b.Server.Address)
		})
	}
	asks.Wait()
	return builds
}

// AskStores says what the servers of nc know of each stream.
func AskStores(ctx context.Context, nc *nats.Conn, streams []string) []Store {
	ctx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	stores, answers := make([]Store, len(streams)), make([]*nats.Subscription, len(streams))
	for i, stream := range streams {
		stores[i], answers[i] = askStore(ctx, nc, stream)
	}
	var waits sync.WaitGroup
	for i, answer := range answers {
		if answer == nil {
			continue
		}
		waits.Go(func() {
			msg, err := answer.NextMsgWithContext(ctx)
			if err != nil {
				stores[i].Cause = err.Error()
			} else {
				stores[i] = storeOf(streams[i], msg)
			}
			_ = answer.Unsubscribe()
		})
	}
	waits.Wait()
	return stores
}

// askStore sends one question. The servers report a refused publish on the connection and answer nothing, and do so before they
// answer the flush behind it.
func askStore(ctx context.Context, nc *nats.Conn, stream string) (Store, *nats.Subscription) {
	store, subject, inbox := Store{Name: stream}, infoSubject(stream), nc.NewInbox()
	before := nc.LastError()
	answer, err := nc.SubscribeSync(inbox)
	if err == nil {
		err = nc.PublishRequest(subject, inbox, nil)
	}
	if err == nil {
		err = nc.FlushWithContext(ctx)
	}
	if err != nil {
		store.Cause = err.Error()
		return store, nil
	}
	if last := nc.LastError(); last != nil && last != before {
		if refused, isRefusal := bus.RefusedPublishSubject(last); isRefusal && refused == subject {
			store.State, store.Cause = StoreForbidden, last.Error()
			_ = answer.Unsubscribe()
			return store, nil
		}
	}
	return store, answer
}

func storeOf(stream string, msg *nats.Msg) Store {
	store := Store{Name: stream}
	var said struct {
		Error *struct {
			Code        uint16 `json:"err_code"`
			Description string `json:"description"`
		} `json:"error"`
		Config struct {
			Name string `json:"name"`
		} `json:"config"`
		Cluster *struct {
			Leader string `json:"leader"`
		} `json:"cluster"`
	}
	err := json.Unmarshal(msg.Data, &said)
	switch {
	case msg.Header.Get("Status") == "503":
		store.Cause = "no server answers questions about stores"
	case err != nil:
		store.Cause = fmt.Sprintf("the answer cannot be read: %v", err)
	case said.Error != nil && nats.ErrorCode(said.Error.Code) == nats.JSErrCodeStreamNotFound:
		store.State = StoreAbsent
	case said.Error != nil:
		store.Cause = said.Error.Description
	case said.Config.Name != stream:
		store.Cause = "the answer is not about this store"
	case said.Cluster != nil && said.Cluster.Leader == "":
		store.State = StoreLeaderless
	default:
		store.State = StoreReady
	}
	return store
}

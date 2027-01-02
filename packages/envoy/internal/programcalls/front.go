// Package programcalls serves the HTTP calls with which scripts and agents use the listener: they send a
// message to a session, publish one to a role or a topic, and read who holds a role and which sessions
// run. It asks the role service about roles, and reads the lists and the presence of sessions from the
// hub. It stores nothing but the messages, and it checks no token: its caller signs each request in.
package programcalls

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/privatelist"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/visible"
)

// Caller is who a request was signed in as. Token counts only where Broker is true, and DaemonProject
// only where Daemon is true. Principal is the identity of an OIDC or a Google token. Peer and Credential are
// for the log alone: the address that the request came from, and the kind of its credential.
type Caller struct {
	Token         ciphertoken.Caller
	Broker        bool
	Daemon        bool
	DaemonProject string
	Principal     string
	SharedToken   bool
	Peer          string
	Credential    string
}

// Followers is the index of the newest list of each session. Following and Lists fail with
// store.ErrListsBehind until the index has read all lists of the log.
type Followers interface {
	Following(ctx context.Context, subjects ...string) ([]store.Interest, error)
	Lists(ctx context.Context) (map[string]store.SessionList, error)
	AnyUndecoded() bool
}

// Config is what a Front works with. Caller reads the sign-in that the request already passed.
// LegionKeyPolicy is observe or enforce, or empty for observe. Metrics may be nil. DispatchAlone refuses every
// caller but Dispatch.
type Config struct {
	Client          *bus.Client
	Clock           clock.Clock
	Logger          *logging.Logger
	Metrics         *metrics.Registry
	MachineID       string
	Caller          func(*http.Request) Caller
	Followers       Followers
	LegionKeyPolicy string
	DispatchAlone   bool
}

// Front answers the calls. Make one with New.
type Front struct {
	settings
	client       *bus.Client
	clock        clock.Clock
	logger       *logging.Logger
	callerOf     func(*http.Request) Caller
	followers    Followers
	private      func() visible.PrivateList
	awaitPrivate func(context.Context) visible.PrivateList
	senders      *senderLimit
	counters     counters
	roles        *roleService
	holders      *shared[map[string][]string]
	running      *shared[runningSessions]
	laneTold     sync.Once

	dispatchAlone bool
}

// New reads the settings of the environment and fails on one that it cannot use, and where the hub
// refuses this listener the answers of the role service. What it starts ends with ctx.
func New(ctx context.Context, config Config) (*Front, error) {
	if config.Client == nil || config.Clock == nil || config.Logger == nil || config.Caller == nil || config.Followers == nil {
		return nil, errors.New("programcalls: the client, the clock, the logger, the caller and the followers must all be set")
	}
	read, err := readSettings(os.Getenv, config.LegionKeyPolicy)
	if err != nil {
		return nil, err
	}
	met := config.Metrics
	if met == nil {
		met = metrics.New()
	}
	counts := newCounters(met)
	roles, err := newRoleService(config.Client, config.MachineID, counts.tryAgain)
	if err != nil {
		return nil, err
	}
	if err := roles.granted(ctx); err != nil {
		return nil, err
	}
	f := &Front{
		settings: read, client: config.Client, clock: config.Clock, logger: config.Logger, callerOf: config.Caller,
		followers: config.Followers, counters: counts, roles: roles, dispatchAlone: config.DispatchAlone,
	}
	if read.messagesPerMinute > 0 {
		f.senders = newSenderLimit(read.messagesPerMinute, read.messageBurst, config.Clock.Now)
	}
	f.logger.Info(describeSenderLimit(f.senders))
	f.holders = newShared(ctx, config.Clock, roleListReadWait, f.readHolders)
	f.running = newShared(ctx, config.Clock, presenceListReadWait, f.readRunning)
	said := ""
	list := privatelist.New(config.Client.Connection(), config.Clock, func(err error) {
		fault := ""
		if err != nil {
			fault = err.Error()
		}
		if fault != said && fault != "" {
			f.logger.Warn("listener could not read the whole list of private projects", slog.String("error", fault))
		}
		said = fault
	}, nil)
	f.private, f.awaitPrivate = list.NowOrAbsent, list.Await
	gaugePrivateList(met, f.private)
	go list.Run(ctx)
	return f, nil
}

// AwaitFirstReads waits until the lists and the presence of the sessions and the list of private
// projects were read once, so that the first requests are not refused for want of them. Where ctx
// ends first, the hub has no such stream or NATS denies a read, it says what could not be read.
func (f *Front) AwaitFirstReads(ctx context.Context) error {
	f.awaitPrivate(ctx)
	for {
		_, err := f.followers.Lists(ctx)
		if err == nil {
			_, err = f.running.get(ctx)
		}
		ended := err == nil || errors.Is(err, jetstream.ErrStreamNotFound) || errors.Is(err, bus.ErrPublishDenied)
		if ended || f.clock.Sleep(ctx, firstReadsPause) != nil {
			return err
		}
	}
}

// Register installs the calls. Each route answers a wrong method itself.
func (f *Front) Register(routes interface {
	Handle(pattern string, handler http.Handler)
}) {
	for route, serve := range map[string]http.HandlerFunc{
		publishRoute: f.servePublish, sendRoute: f.serveSend, rolesRoute: f.serveRole, registryRoute: f.serveSession, sessionsRoute: f.serveSessions,
	} {
		routes.Handle(route, f.toDispatchAlone(serve))
	}
}

func (f *Front) toDispatchAlone(serve http.HandlerFunc) http.Handler {
	if !f.dispatchAlone {
		return serve
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.isDispatch(f.callerOf(r)) {
			writeJSONError(w, http.StatusForbidden, "this listener serves its lists, roles and messages to Dispatch alone")
			return
		}
		serve(w, r)
	})
}

const firstReadsPause = 100 * time.Millisecond

const (
	publishRoute  = "/v1/messages/publish"
	sendRoute     = "/v1/messages/send"
	rolesRoute    = "/v1/roles/"
	registryRoute = "/v1/registry/"
	sessionsRoute = "/v1/sessions"
)

func (f *Front) isDispatch(caller Caller) bool {
	return f.dispatchPrincipal != "" && caller.Principal == f.dispatchPrincipal
}

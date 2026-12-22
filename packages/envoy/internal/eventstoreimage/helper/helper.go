// Package helper is the service the eventstoreimage command serves, internal/containerhelper's
// with the event store's arguments:
//
//	Helper.Start(StartArgs) StartReply
//	Helper.Act(StartArgs) StartReply
//	Helper.Stop(id) bool
//
// containerhelper says how a start, an action, a stop and the end of the process's input remove
// what each start ran. Neither package imports testcontainers, so the test binaries that call the
// command through Dispatch's event store fixture (internal/dispatch/telemetry/telemetrytest) link
// none (.github/scripts/testcontainers_links.py); the command gives RunActing the Starter that
// runs the containers and the Actor that stops, kills and starts them again.
package helper

import "github.com/sjawhar/envoy/internal/containerhelper"

// The kinds of start.
const (
	// KindStore runs the store's servers: NATS and ClickHouse, on a Docker network of their own.
	KindStore = "store"
	// KindReader runs the reader, Redpanda Connect, on a store's network or on the host's.
	KindReader = "reader"
	// KindPostgres runs a Postgres server, for a test that runs Dispatch beside the store on a
	// target that names no server of its own (a requires-docker target takes no service).
	KindPostgres = "postgres"
)

// The actions Helper.Act does to one container of what a start ran (StartArgs.Action).
const (
	// ActionStop stops the container as `docker stop` does: SIGTERM, then SIGKILL after Docker's
	// grace period, so the server shuts down as it does when its pod is deleted.
	ActionStop = "stop"
	// ActionKill sends the container's process SIGKILL, as `docker kill` does: no shutdown at all,
	// as when its machine loses power or its pod is killed.
	ActionKill = "kill"
	// ActionStart starts a stopped or killed container again on the disk it had, and answers once
	// it serves.
	ActionStart = "start"
)

// StartArgs is what Helper.Start runs. A store (KindStore) is NATSImage with the configuration
// NATSConfig and ClickHouseImage with the server configuration ServerConfig and the users
// configuration UsersConfig, each image "" for the command's own, its ClickHouse capped at
// ClickHouseMemory bytes, 0 for the command's 1 GiB. With Replicas 2 it is two such ClickHouse
// servers, each with ReplicaConfig beside ServerConfig, and one Keeper, the ClickHouseImage's
// clickhouse keeper on KeeperConfig, which both servers keep their replicated tables, their
// Replicated database and their access entities in; Replicas 0 or 1 is one server, which keeps
// them in the Keeper ServerConfig embeds. A reader (KindReader) is ReaderImage ("" for the
// command's own) with the configuration file at the host path ReaderConfig and the environment
// Env, on the network of the store whose id is Store, or on the host's network where Store is "".
// A Postgres (KindPostgres) is the tag PostgresImage names, "" for internal/testpg's image. Log is
// the file the reader's output goes to; a store's and a Postgres's servers log to none, and their
// starts name none.
//
// Helper.Act does Action to one container of the start whose id is Store: of a store, the
// ClickHouse server Server names (StartReply.Servers' Name); of a reader, the reader, with Server
// "". Kind is the kind of that start.
type StartArgs struct {
	Kind string

	NATSImage        string
	NATSConfig       string
	ClickHouseImage  string
	ServerConfig     string
	UsersConfig      string
	ClickHouseMemory int64

	Replicas      int
	ReplicaConfig string
	KeeperConfig  string

	Store        string
	ReaderImage  string
	ReaderConfig string
	Env          map[string]string

	PostgresImage string

	Log string

	Server string
	Action string
}

// LogPath is the file the reader's output goes to, "" for a start that logs to none.
func (a StartArgs) LogPath() string { return a.Log }

// What names the start in its errors: its kind, and for an action, the action and its server.
func (a StartArgs) What() string {
	if a.Action == "" {
		return "the " + a.Kind
	}
	return a.Action + " of the " + a.Kind + " " + a.Server
}

// StartReply is what Helper.Start ran: ID, which Helper.Stop takes. For a store: ClickHouse's HTTP
// URL, its native interface's host:port and NATS's client URL, each on the host, and NATS's URL and
// ClickHouse's native host:port as a reader on the store's network reaches them; with two
// replicas, ClickHouse's is the first server's on the host and, on the network, a name that
// resolves to every server that runs, and Servers names each server. For a reader on a store's
// network: its HTTP server's host:port on the host; a reader on the host's network serves at the
// address its Env names, and Address is "". For a Postgres: its postgres database's connection
// URL on the host. Helper.Act answers, for a server it started, Servers holding that server alone
// with its addresses now, which a start again changes; for a stop or a kill, nothing.
type StartReply struct {
	ID string

	ClickHouseURL     string
	ClickHouseNative  string
	NATSURL           string
	NetworkNATSURL    string
	NetworkClickHouse string

	Servers []Server

	Address string

	PostgresURL string
}

// Server is one ClickHouse server of a store: its name on the store's network, which its replica
// macro and its interserver host also carry, and its HTTP URL and native host:port on the host.
type Server struct {
	Name   string
	URL    string
	Native string
}

// StartID is the id Helper.Stop takes.
func (r StartReply) StartID() string { return r.ID }

// Starter runs args, the reader's output going to log (nil for a store or a Postgres), and answers
// the reply and the removal of what it ran; on an error it has removed whatever it started.
type Starter = containerhelper.Starter[StartArgs, StartReply]

// Actor does args' Action to the container args name, and answers the reply.
type Actor = containerhelper.Actor[StartArgs, StartReply]

// Run serves Helper, starting with start and acting with act, over this process's standard input
// and output until the input ends or the process is signalled, then removes everything a start
// ran, and answers the exit code (containerhelper.RunActing).
func Run(start Starter, act Actor) int {
	return containerhelper.RunActing("eventstoreimage", start, act)
}

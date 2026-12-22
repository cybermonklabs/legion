// Package helper is the service the eventstoreimage command serves, internal/containerhelper's
// with the event store's arguments:
//
//	Helper.Start(StartArgs) StartReply
//	Helper.Stop(id) bool
//
// containerhelper says how a start, a stop and the end of the process's input remove what each
// start ran. Neither package imports testcontainers, so the test binaries that call the command
// through Dispatch's event store fixture (internal/dispatch/telemetry/telemetrytest) link none
// (.github/scripts/testcontainers_links.py); the command gives Run the Starter that runs the
// containers.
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

// StartArgs is what Helper.Start runs. A store (KindStore) is NATSImage with the configuration
// NATSConfig and ClickHouseImage with the server configuration ServerConfig and the users
// configuration UsersConfig, each image "" for the command's own, its ClickHouse capped at
// ClickHouseMemory bytes, 0 for the command's 1 GiB. A reader (KindReader) is
// ReaderImage ("" for the command's own) with the configuration file at the host path
// ReaderConfig and the environment Env, on the network of the store whose id is Store, or on the
// host's network where Store is "". A Postgres (KindPostgres) is the tag PostgresImage names, ""
// for internal/testpg's image. Log is the file the reader's output goes to; a store's and a
// Postgres's servers log to none, and their starts name none.
type StartArgs struct {
	Kind string

	NATSImage        string
	NATSConfig       string
	ClickHouseImage  string
	ServerConfig     string
	UsersConfig      string
	ClickHouseMemory int64

	Store        string
	ReaderImage  string
	ReaderConfig string
	Env          map[string]string

	PostgresImage string

	Log string
}

// LogPath is the file the reader's output goes to, "" for a start that logs to none.
func (a StartArgs) LogPath() string { return a.Log }

// What names the start in its errors: its kind.
func (a StartArgs) What() string { return "the " + a.Kind }

// StartReply is what Helper.Start ran: ID, which Helper.Stop takes. For a store: ClickHouse's HTTP
// URL, its native interface's host:port and NATS's client URL, each on the host, and NATS's URL and
// ClickHouse's native host:port as a reader on the store's network reaches them. For a reader on a
// store's network: its HTTP server's host:port on the host; a reader on the host's network serves
// at the address its Env names, and Address is "". For a Postgres: its postgres database's
// connection URL on the host.
type StartReply struct {
	ID string

	ClickHouseURL     string
	ClickHouseNative  string
	NATSURL           string
	NetworkNATSURL    string
	NetworkClickHouse string

	Address string

	PostgresURL string
}

// StartID is the id Helper.Stop takes.
func (r StartReply) StartID() string { return r.ID }

// Starter runs args, the reader's output going to log (nil for a store or a Postgres), and answers
// the reply and the removal of what it ran; on an error it has removed whatever it started.
type Starter = containerhelper.Starter[StartArgs, StartReply]

// Run serves Helper, starting with start, over this process's standard input and output until the
// input ends or the process is signalled, then removes everything a start ran, and answers the
// exit code (containerhelper.Run).
func Run(start Starter) int { return containerhelper.Run("eventstoreimage", start) }

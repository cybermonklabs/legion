package helper

import "github.com/sjawhar/envoy/internal/containerhelper"

const (
	KindStore    = "store"
	KindReader   = "reader"
	KindPostgres = "postgres"
)

const (
	ActionStop  = "stop"
	ActionKill  = "kill"
	ActionStart = "start"
)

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

func (a StartArgs) LogPath() string { return a.Log }

func (a StartArgs) What() string {
	if a.Action == "" {
		return "the " + a.Kind
	}
	return a.Action + " of the " + a.Kind + " " + a.Server
}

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

type Server struct {
	Name   string
	URL    string
	Native string
}

func (r StartReply) StartID() string { return r.ID }

type Starter = containerhelper.Starter[StartArgs, StartReply]

type Actor = containerhelper.Actor[StartArgs, StartReply]

func Run(start Starter, act Actor) int {
	return containerhelper.RunActing("eventstoreimage", start, act)
}

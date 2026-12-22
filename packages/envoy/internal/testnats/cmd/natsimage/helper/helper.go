// Package helper is the service the natsimage command serves, internal/containerhelper's with
// natsimage's arguments:
//
//	Helper.Start(StartArgs{Release, Config, Log, Deadline}) StartReply{Container, URL, Monitor}
//	Helper.Stop(container id) bool
//
// containerhelper says how a start, a stop and the end of the process's input remove what each
// start ran. Neither package imports testcontainers, so a test binary that calls the command
// links none (.github/scripts/testcontainers_links.py); the command gives Run the Starter that
// runs containers through the Testcontainers NATS module.
package helper

import (
	"time"

	"github.com/sjawhar/envoy/internal/containerhelper"
)

// StartArgs is what Helper.Start runs: the release, the server's whole configuration file or ""
// for none, the file the server's log goes to, and the moment the caller's test gives up its wait
// for the start, zero for none. A caller built before Deadline sends none, since JSON-RPC matches
// fields by name.
type StartArgs struct {
	Release  string
	Config   string
	Log      string
	Deadline time.Time
}

// LogPath is the file the server's log goes to.
func (a StartArgs) LogPath() string { return a.Log }

// What names the start in its errors.
func (a StartArgs) What() string { return "nats-server " + a.Release }

// StartReply is the container Helper.Start ran: its id, its client URL and its monitoring
// endpoint's base URL, each on the host.
type StartReply struct {
	Container string
	URL       string
	Monitor   string
}

// StartID is the container's id, which Helper.Stop takes.
func (r StartReply) StartID() string { return r.Container }

// Starter runs a container of args' release, its server logging to log, and answers the reply
// and the container's termination; on an error it has removed whatever it started.
type Starter = containerhelper.Starter[StartArgs, StartReply]

// Run serves Helper, starting containers with start, over this process's standard input and
// output until the input ends or the process is signalled, then removes every container a start
// made, and answers the exit code (containerhelper.Run).
func Run(start Starter) int { return containerhelper.Run("natsimage", start) }

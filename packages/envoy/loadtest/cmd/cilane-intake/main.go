// Command cilane-intake is Dispatch's half of the CI lane's load rig
// (packages/envoy/loadtest/cilane/intake.sh): the auth service that admits Dispatch beside the
// listener and the topology service, the CI-lane messages no listener of the tested head publishes,
// the samples of Dispatch's CI intake, the audit of every message against Dispatch's rows, and the
// report of a run.
//
//	cilane-intake callout -dir D -machine M
//	cilane-intake publish -dir D -kind K -bodies DIR -glob G [-weights a=n:...] (-rate R -duration D | -count N) -sent F [-out F]
//	cilane-intake sample -dir D -metrics URL -database DSN -out F [-every 5s] [-live-from-seq N]
//	cilane-intake audit -dir D -database DSN -out F [-effects kind=effect,...]
//	cilane-intake report -samples F -phases F -out F [-peak NAME] [-backlog-last-seq N] [-within 10m]
//
// callout is cilanehub's callout (the rig's hub, setup's directory) with a third service, Dispatch
// (natsgrant.Dispatch through BROKER_NATS_SERVICES' dispatch entry), whose token it writes to
// dispatch-token beside the listener's token and topology-token. publish puts GitHub bodies on the
// CI lane as contracts.GithubCIEnvelope gives them, under their delivery ids, as a listener that
// publishes the kind will. sample writes one JSON line every -every: Dispatch's CI intake metrics,
// dispatch-ci's consumer state, the stream's, and the database's counters. audit reads every message
// of ENVOY_CI_EVENTS and Dispatch's claims, parked rows and check runs, and judges each message
// applied or parked exactly once. report reads the samples and the phases file intake.sh writes.
//
// Every read of the hub connects as the hub's admin user (cilanehub setup writes its seed).
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	natsgo "github.com/nats-io/nats.go"
)

const (
	// cilanehub's hub: three servers on 14222-14224.
	clientPort = 14222
	// The CI stream and Dispatch's durable on it (topology.CIEventsStream, topology.DispatchCIDurable).
	ciStream      = "ENVOY_CI_EVENTS"
	dispatchCI    = "dispatch-ci"
	webhookAcct   = "system:serviceaccount:envoy:cilane-webhook-listener"
	topologyAcct  = "system:serviceaccount:envoy:cilane-topology"
	dispatchAcct  = "system:serviceaccount:dispatch:cilane-dispatch"
	dispatchToken = "dispatch-token"
)

func main() {
	if len(os.Args) < 2 {
		fail(errors.New("usage: cilane-intake callout|publish|sample|audit|report [flags]"))
	}
	commands := map[string]func([]string) error{
		"callout": callout, "publish": publish, "sample": sample, "audit": audit, "report": report,
	}
	cmd, ok := commands[os.Args[1]]
	if !ok {
		fail(fmt.Errorf("unknown command %q", os.Args[1]))
	}
	if err := cmd(os.Args[2:]); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "cilane-intake: %v\n", err)
	os.Exit(1)
}

func urls() []string {
	out := make([]string, 3)
	for i := range out {
		out[i] = fmt.Sprintf("nats://127.0.0.1:%d", clientPort+i)
	}
	return out
}

func adminConn(dir, name string) (*natsgo.Conn, error) {
	opt, err := natsgo.NkeyOptionFromSeed(filepath.Join(dir, "admin.seed"))
	if err != nil {
		return nil, err
	}
	return natsgo.Connect(strings.Join(urls(), ","), opt, natsgo.Name(name), natsgo.MaxReconnects(-1))
}

// kindOf is a lane subject's kind, its last token.
func kindOf(subject string) string { return subject[strings.LastIndexByte(subject, '.')+1:] }

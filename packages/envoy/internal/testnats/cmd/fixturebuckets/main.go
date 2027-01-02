// Command fixturebuckets provisions the operator-managed buckets on a test's or dev rig's NATS
// server and marks it as a fixture (bustest.Provision).
//
//	fixturebuckets -url nats://127.0.0.1:4222 [-replicas 1] [-private-projects | -private-projects-synced] [-ci-evidence] [-native-stores] [-role-stores] [-clickhouse-durable]
//	FIXTUREBUCKETS_URL=nats://127.0.0.1:4222 fixturebuckets [-replicas 1] [-private-projects | -private-projects-synced] [-ci-evidence] [-native-stores] [-role-stores] [-clickhouse-durable]
//
// A listener that serves callers without a login of their own reads the list of private projects.
// Where a Dispatch writes that list, give -private-projects, which makes its bucket. Where none
// runs, give -private-projects-synced, which also marks the list as finished, with no project in it.
//
// -native-stores makes the stores of the sessions' native path (bustest.ProvisionNative), those of
// -private-projects and -ci-evidence among them. Give it before a listener starts there, which would
// make the log without that path's lanes. -role-stores makes those of the role service.
// -clickhouse-durable makes ClickHouse's durable on the log, for a rig whose only listener is the one beside
// Dispatch: that listener's login may not make it, so without it each start waits for the server's answer.
//
// A script whose URL can carry a credential, a password or a token, gives it in FIXTUREBUCKETS_URL:
// every user of the machine reads a process's arguments, and only its owner its environment.
// Set FIXTUREBUCKETS_NKEY_SEED_FILE to provision a fixture server that requires an NKey.
//
// It is a test fixture, not a product: it refuses a server that is not on this machine's loopback,
// and nothing deployed runs it. The operator creates a deployment's buckets with `envoy-infra
// buckets create`, which makes only an absent bucket and needs no writer stopped.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Getenv); err != nil {
		fmt.Fprintf(os.Stderr, "fixturebuckets: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer, getenv func(string) string) error {
	flags := flag.NewFlagSet("fixturebuckets", flag.ContinueOnError)
	url := flags.String("url", "", "the fixture's own NATS server, on loopback (FIXTUREBUCKETS_URL when not given)")
	replicas := flags.Int("replicas", 1, "the copies each store is created with")
	privateProjects := flags.Bool("private-projects", false, "also provision the private-projects topology row")
	privateProjectsSynced := flags.Bool("private-projects-synced", false, "also provision the private-projects topology row and mark its list as finished, for a rig that runs no Dispatch")
	ciEvidence := flags.Bool("ci-evidence", false, "also provision the dedicated CI copy and receipt streams")
	ciEvidenceMaxBytes := flags.Int64("ci-evidence-max-bytes", 64<<20, "maximum bytes per dedicated CI stream")
	nativeStores := flags.Bool("native-stores", false, "also provision the stores of the sessions' native path, on a server without a log")
	roleStores := flags.Bool("role-stores", false, "also provision the role service's stores, with every role served by the service")
	clickHouseDurable := flags.Bool("clickhouse-durable", false, "also make ClickHouse's durable on the log")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *ciEvidence && *ciEvidenceMaxBytes <= 0 {
		return fmt.Errorf("-ci-evidence-max-bytes must be positive")
	}
	if *url == "" {
		*url = getenv("FIXTUREBUCKETS_URL")
	}
	if *url == "" || flags.NArg() > 0 {
		return fmt.Errorf("usage: fixturebuckets -url nats://127.0.0.1:<port> [-replicas N] [-private-projects | -private-projects-synced] [-ci-evidence] [-native-stores] [-role-stores] [-clickhouse-durable], or FIXTUREBUCKETS_URL in place of -url")
	}
	if strings.Contains(*url, ",") {
		return fmt.Errorf("the URL names a list of servers (it holds a ','), and nats.go would dial any of them: a fixture provisions one server, its own, so give it that server alone")
	}
	server, local := bus.LoopbackNATSServer(*url)
	if !local {
		return fmt.Errorf("the URL names no server on this machine's loopback that fixturebuckets can read (127.0.0.1, localhost or ::1): a fixture provisions only its own server")
	}
	options := []nats.Option{nats.Name("fixturebuckets")}
	const seedFile = "FIXTUREBUCKETS_NKEY_SEED_FILE"
	if file := getenv(seedFile); file != "" {
		option, err := nats.NkeyOptionFromSeed(file)
		if err != nil {
			return fmt.Errorf("%s must name a readable NATS user seed file", seedFile)
		}
		options = append(options, option)
	}
	conn, err := nats.Connect(*url, options...)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := bustest.Provision(conn, *replicas); err != nil {
		return err
	}
	if *nativeStores {
		if err := bustest.ProvisionNative(context.Background(), conn, *replicas); err != nil {
			return err
		}
	}
	if *privateProjects || *privateProjectsSynced || *ciEvidence || *roleStores || *clickHouseDurable {
		js, err := conn.JetStream()
		if err != nil {
			return err
		}
		if (*privateProjects || *privateProjectsSynced) && !*nativeStores {
			if err := bustest.ProvisionPrivateProjects(js, *replicas); err != nil {
				return err
			}
		}
		if *privateProjectsSynced {
			if err := bustest.MarkPrivateProjectsSynced(js); err != nil {
				return err
			}
		}
		if *ciEvidence && !*nativeStores {
			if err := bustest.ProvisionCIEvidenceWithLimit(js, *replicas, *ciEvidenceMaxBytes); err != nil {
				return err
			}
		}
		if *roleStores {
			if err := rolestoretest.ProvisionCopies(js, *replicas); err != nil {
				return err
			}
		}
		if *clickHouseDurable {
			config := bus.ClickHouseDurableConfig()
			if _, err := js.AddConsumer(bus.Stream, &config); err != nil {
				return err
			}
		}
	}
	_, err = fmt.Fprintf(stdout, "provisioned the server at %s: %v and %s\n", server, bus.CopiedBuckets(), bustest.MarkerStream)
	return err
}

// Command fixturebuckets provisions the operator-managed buckets on a test's or dev rig's NATS
// server and marks it as a fixture (bustest.Provision).
//
//	fixturebuckets -url nats://127.0.0.1:4222 [-replicas 1] [-private-projects | -private-projects-synced | -dispatch-endpoints] [-ci-evidence] [-role-stores]
//	FIXTUREBUCKETS_URL=nats://127.0.0.1:4222 fixturebuckets [-replicas 1] [-private-projects | -private-projects-synced | -dispatch-endpoints] [-ci-evidence] [-role-stores]
//
// A listener that serves callers without a login of their own reads the list of private projects.
// Where a Dispatch writes that list, give -private-projects, which makes its bucket. Where none
// runs, give -private-projects-synced, which also marks the list as finished, with no project in it.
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
	replicas := flags.Int("replicas", 1, "the copies each bucket is created with")
	privateProjects := flags.Bool("private-projects", false, "also provision the private-projects bucket, empty, for a Dispatch beside the hub to fill with the list and its synced marker")
	privateProjectsSynced := flags.Bool("private-projects-synced", false, "also provision the private-projects bucket holding only its synced marker, as Dispatch leaves it with no private project, for a hub no Dispatch writes; without this or -private-projects a listener there answers 503 private_projects_unknown to what needs the list")
	dispatchEndpoints := flags.Bool("dispatch-endpoints", false, "also provision the private-projects and presence topology rows, for a listener that serves its endpoints for Dispatch")
	ciEvidence := flags.Bool("ci-evidence", false, "also provision the dedicated CI copy and receipt streams")
	ciEvidenceMaxBytes := flags.Int64("ci-evidence-max-bytes", 64<<20, "maximum bytes per dedicated CI stream")
	roleStores := flags.Bool("role-stores", false, "also provision the role service's stores, one copy each, with every role served by the listeners")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *ciEvidence && *ciEvidenceMaxBytes <= 0 {
		return fmt.Errorf("-ci-evidence-max-bytes must be positive")
	}
	if *privateProjects && *privateProjectsSynced {
		return fmt.Errorf("-private-projects and -private-projects-synced ask for two states of one bucket: give -private-projects where a Dispatch fills it, and -private-projects-synced where none runs")
	}
	if *url == "" {
		*url = getenv("FIXTUREBUCKETS_URL")
	}
	if *url == "" || flags.NArg() > 0 {
		return fmt.Errorf("usage: fixturebuckets -url nats://127.0.0.1:<port> [-replicas N] [-private-projects | -private-projects-synced | -dispatch-endpoints] [-ci-evidence] [-role-stores], or FIXTUREBUCKETS_URL in place of -url")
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
	made := fmt.Sprint(bus.CopiedBuckets())
	if *privateProjects || *privateProjectsSynced || *dispatchEndpoints || *ciEvidence || *roleStores {
		js, err := conn.JetStream()
		if err != nil {
			return err
		}
		if *privateProjects || *privateProjectsSynced {
			if err := bustest.ProvisionPrivateProjects(js, *replicas); err != nil {
				return err
			}
		}
		if *privateProjectsSynced {
			if err := bustest.MarkPrivateProjectsSynced(js); err != nil {
				return err
			}
			made = fmt.Sprintf("%v, %s holding only %s", bus.CopiedBuckets(), bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey)
		}
		if *dispatchEndpoints {
			if err := bustest.ProvisionDispatchEndpoints(js, *replicas); err != nil {
				return err
			}
		}
		if *ciEvidence {
			if err := bustest.ProvisionCIEvidenceWithLimit(js, *replicas, *ciEvidenceMaxBytes); err != nil {
				return err
			}
		}
		if *roleStores {
			if err := rolestoretest.ProvisionOn(js); err != nil {
				return err
			}
		}
	}
	_, err = fmt.Fprintf(stdout, "provisioned the server at %s: %s and %s\n", server, made, bustest.MarkerStream)
	return err
}

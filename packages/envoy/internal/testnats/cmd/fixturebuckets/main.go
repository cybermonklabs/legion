// Command fixturebuckets provisions a test's or dev rig's NATS server with the buckets a
// listener copies and marks it as a fixture (bustest.Provision).
//
//	fixturebuckets -url nats://127.0.0.1:4222 [-replicas 1] [-private-projects | -private-projects-synced] [-ci-evidence]
//	FIXTUREBUCKETS_URL=nats://127.0.0.1:4222 fixturebuckets [-replicas 1] [-private-projects | -private-projects-synced] [-ci-evidence]
//
// A listener that serves callers without a login of their own reads the list of private projects.
// Where a Dispatch writes that list, give -private-projects, which makes its bucket and leaves it
// empty: a listener that reads it finds no finished list there until Dispatch writes one, and refuses
// each act that needs one (503 private_projects_unknown). Where none runs, give
// -private-projects-synced, which makes the same bucket and then writes in it a finished list that
// names no private project, through the writer Dispatch writes its list with (bus.PrivateProjects.Sync).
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
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/natscred"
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
	privateProjects := flags.Bool("private-projects", false, "also provision the private-projects topology row")
	privateProjectsSynced := flags.Bool("private-projects-synced", false, "also provision the private-projects topology row and mark its list as finished, for a rig that runs no Dispatch")
	ciEvidence := flags.Bool("ci-evidence", false, "also provision the dedicated CI copy and receipt streams")
	ciEvidenceMaxBytes := flags.Int64("ci-evidence-max-bytes", 64<<20, "maximum bytes per dedicated CI stream")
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
		return fmt.Errorf("usage: fixturebuckets -url nats://127.0.0.1:<port> [-replicas N] [-private-projects | -private-projects-synced] [-ci-evidence], or FIXTUREBUCKETS_URL in place of -url")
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
	if *privateProjects || *privateProjectsSynced || *ciEvidence {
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
			if err := syncNoPrivateProject(*url, getenv(seedFile)); err != nil {
				return fmt.Errorf("finish the private-projects list on the server at %s: %w", server, err)
			}
		}
		if *ciEvidence {
			if err := bustest.ProvisionCIEvidenceWithLimit(js, *replicas, *ciEvidenceMaxBytes); err != nil {
				return err
			}
		}
	}
	_, err = fmt.Fprintf(stdout, "provisioned the server at %s: %v and %s\n", server, bus.CopiedBuckets(), bustest.MarkerStream)
	return err
}

const syncWait = 30 * time.Second

// syncNoPrivateProject writes the private-projects bucket's list as Dispatch's writer writes it
// (bustest.WriteNoPrivateProject, through bus.PrivateProjects.Sync), over a database that holds no
// private project. It connects with the fixture's own credential (FIXTUREBUCKETS_NKEY_SEED_FILE) or
// none, and reads no other variable of the environment.
func syncNoPrivateProject(url, seedFile string) error {
	environment := func(name string) (string, bool) {
		if name == natscred.NkeySeedFileEnvVar && seedFile != "" {
			return seedFile, true
		}
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), syncWait)
	defer cancel()
	return bustest.WriteNoPrivateProject(ctx, url, bus.WithName("fixturebuckets-private-projects"), bus.WithEnvironment(environment))
}

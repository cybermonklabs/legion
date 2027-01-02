// Command fixturebuckets provisions the operator-managed buckets on a test's or dev rig's NATS
// server and marks it as a fixture (bustest.Provision). It also makes each store that the topology
// Job's table declares (topology.Declared) and that the server lacks, as the Job makes it
// (provisionDeclared).
//
//	fixturebuckets -url nats://127.0.0.1:4222 [-replicas 1] [-max-store-bytes N] [-private-projects | -private-projects-synced] [-ci-evidence] [-role-stores]
//	FIXTUREBUCKETS_URL=nats://127.0.0.1:4222 fixturebuckets [-replicas 1] [-max-store-bytes N] [-private-projects | -private-projects-synced] [-ci-evidence] [-role-stores]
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
// buckets create`, which makes only an absent bucket and needs no writer stopped, and its other
// stores with `envoy-infra topology apply`.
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
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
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
	maxStoreBytes := flags.Int64("max-store-bytes", 64<<20, "cap on the byte limit of each store of the topology table that fixturebuckets makes, 0 for the declared limits")
	privateProjects := flags.Bool("private-projects", false, "also provision the private-projects topology row")
	privateProjectsSynced := flags.Bool("private-projects-synced", false, "also provision the private-projects topology row and mark its list as finished, for a rig that runs no Dispatch")
	ciEvidence := flags.Bool("ci-evidence", false, "also provision the dedicated CI copy and receipt streams")
	ciEvidenceMaxBytes := flags.Int64("ci-evidence-max-bytes", 64<<20, "maximum bytes per dedicated CI stream")
	roleStores := flags.Bool("role-stores", false, "also provision the role service's stores, one copy each, with every role served by the listeners")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *ciEvidence && *ciEvidenceMaxBytes <= 0 {
		return fmt.Errorf("-ci-evidence-max-bytes must be positive")
	}
	if *maxStoreBytes < 0 {
		return fmt.Errorf("-max-store-bytes must be 0 or more")
	}
	if *url == "" {
		*url = getenv("FIXTUREBUCKETS_URL")
	}
	if *url == "" || flags.NArg() > 0 {
		return fmt.Errorf("usage: fixturebuckets -url nats://127.0.0.1:<port> [-replicas N] [-max-store-bytes N] [-private-projects | -private-projects-synced] [-ci-evidence] [-role-stores], or FIXTUREBUCKETS_URL in place of -url")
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
	made, differences, err := provisionDeclared(conn, *replicas, *maxStoreBytes)
	if err != nil {
		return err
	}
	if *privateProjects || *privateProjectsSynced || *ciEvidence || *roleStores {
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
	if _, err = fmt.Fprintf(stdout, "provisioned the server at %s: %v and %s\n", server, bus.CopiedBuckets(), bustest.MarkerStream); err != nil {
		return err
	}
	if len(made) > 0 {
		if _, err := fmt.Fprintf(stdout, "made the stores of the topology table that the server did not hold: %s\n", strings.Join(made, ", ")); err != nil {
			return err
		}
	}
	for _, difference := range differences {
		if _, err := fmt.Fprintf(stdout, "did not change a store that the server holds: %s\n", difference); err != nil {
			return err
		}
	}
	return nil
}

// provisionDeclared makes each store of topology.Declared that the server lacks, with the durables
// of its row, as `envoy-infra topology apply` makes it (internal/topology, CreateOnly): with replicas
// copies, and with a byte limit that is not more than maxBytes, where maxBytes is more than 0. It
// does not change a store that the server holds; it returns the names of the stores it made and the
// differences between each store that the server holds and its row.
//
// It does not make the store of an optional flag (optionalStore), or KV_envoy_webhook_handled. The
// listener makes that bucket (cmd/listener/intake_repeats.go) and refuses one whose byte limit is
// less than its row's 25 GiB. The topology Job also does not make it without --webhook-intake.
func provisionDeclared(conn *nats.Conn, replicas int, maxBytes int64) ([]string, []string, error) {
	var made, differences []string
	for _, row := range topology.Declared() {
		name := row.Name()
		if optionalStore(name) || name == "KV_"+topology.WebhookHandledBucket {
			continue
		}
		row = withReplicas(row, replicas)
		row.MaxBytesCap = maxBytes
		changes, standing, err := reconcile.CreateOnly(context.Background(), conn, row)
		if err != nil {
			return nil, nil, fmt.Errorf("make %s as its topology row declares it: %w", name, err)
		}
		for _, change := range changes {
			if change.Consumer == "" {
				made = append(made, name)
			}
		}
		for _, difference := range standing {
			differences = append(differences, difference.String())
		}
	}
	return made, differences, nil
}

// optionalStore says whether stream is the store of an optional flag: the private projects' bucket
// (-private-projects) or a dedicated CI stream (-ci-evidence). A rig that does not give the flag
// relies on the store being absent.
func optionalStore(stream string) bool {
	switch stream {
	case "KV_" + topology.PrivateProjectsBucket, topology.CICopiesStream, topology.CIReceiptsStream:
		return true
	}
	return false
}

// withReplicas returns row with replicas copies of its store, and of each durable that gives its
// own number of copies. Declared gives each row fresh values, so the change is row's alone.
func withReplicas(row topology.Store, replicas int) topology.Store {
	switch {
	case row.Bucket != nil:
		row.Bucket.Replicas = replicas
	case row.Object != nil:
		row.Object.Replicas = replicas
	default:
		row.Stream.Replicas = replicas
	}
	for i := range row.Consumers {
		if row.Consumers[i].Config.Replicas != 0 {
			row.Consumers[i].Config.Replicas = replicas
		}
	}
	return row
}

// Command fixturebuckets provisions a test's or dev rig's NATS server with the buckets a
// listener copies and marks it as a fixture (bustest.Provision). The optional -private-projects
// flag also provisions the private-projects topology row.
//
//	fixturebuckets -url nats://127.0.0.1:4222 [-replicas 1] [-private-projects]
//	FIXTUREBUCKETS_URL=nats://127.0.0.1:4222 fixturebuckets [-replicas 1] [-private-projects]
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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/testnatsbuckets"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "fixturebuckets: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("fixturebuckets", flag.ContinueOnError)
	url := flags.String("url", "", "the fixture's own NATS server, on loopback (FIXTUREBUCKETS_URL when not given)")
	replicas := flags.Int("replicas", 1, "the copies each bucket is created with")
	privateProjects := flags.Bool("private-projects", false, "also provision the private-projects topology row")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *url == "" {
		*url = os.Getenv("FIXTUREBUCKETS_URL")
	}
	if *url == "" || flags.NArg() > 0 {
		return fmt.Errorf("usage: fixturebuckets -url nats://127.0.0.1:<port> [-replicas N], or FIXTUREBUCKETS_URL in place of -url")
	}
	server, err := testnatsbuckets.Provision(*url, testnatsbuckets.Options{
		Replicas:        *replicas,
		PrivateProjects: *privateProjects,
		NkeySeedFile:    os.Getenv("FIXTUREBUCKETS_NKEY_SEED_FILE"),
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "provisioned the server at %s: %v and %s\n", server, bus.CopiedBuckets(), bustest.MarkerStream)
	return err
}

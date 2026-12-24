// Command fixturebuckets provisions a test's or a dev rig's own NATS server for a listener: it
// applies the topology table, every stream, bucket and object store a program opens and none of
// them creates, through testnats.Provision (internal/topology's Apply in the fixed consumer-name
// mode, at the fixture's server count of copies), and then marks the server as a fixture's
// (bustest.MarkerStream). A script runs it after it starts its NATS server and before it starts a
// listener on it:
//
//	fixturebuckets -url nats://127.0.0.1:4222 [-replicas N] [-session-max-age D] [-max-bytes-cap B]
//	  [-row-max-bytes NAME=B ...] [-seed-file F]
//	FIXTUREBUCKETS_URL=nats://127.0.0.1:4222 fixturebuckets [flags]
//
// It applies the table on every run: Apply makes each store the server lacks and moves each one it
// holds toward its row, and a run with the same flags changes nothing. A run with a longer
// -session-max-age raises the session bucket's age and stamps the new inputs' digest on every
// store, as `envoy-infra topology apply --session-max-age` does on a hub; a shorter one is refused,
// since Apply never lowers an age.
//
// A script whose URL can carry a credential, a password or a token, gives it in FIXTUREBUCKETS_URL:
// every user of the machine reads a process's arguments, and only its owner its environment. A
// server with users takes the nkey seed of one that may make and update every store in -seed-file.
// A server with no file store limit of its own takes -max-bytes-cap, or FIXTUREBUCKETS_MAX_BYTES_CAP
// when the flag is not given: it reserves every row's byte limit, and with no limit configured its
// store is 75% of its disk's free space, which the table's limits can exceed.
//
// It is a test fixture, not a product: it refuses a server that is not on this machine's loopback,
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// and nothing deployed runs it. The operator creates a deployment's buckets with `envoy-infra
// buckets create`, which makes only an absent bucket and needs no writer stopped.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// and nothing deployed runs it. The operator creates a deployment's buckets with `envoy-infra
// buckets`: its normal create once every writer of them has ended, its break-glass create while
// they run.
=======
// and nothing deployed runs it. A deployment's provisioning step applies the table with
// `envoy-infra topology apply`.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// maxBytesCapEnv is the cap a run takes when it is given no -max-bytes-cap: a rig that runs an
// older caller, which passes no such flag, sets it for that caller's runs.
const maxBytesCapEnv = "FIXTUREBUCKETS_MAX_BYTES_CAP"

// provisionWait bounds the whole apply and the marker's create; each request waits as long as is
// left of it (testnats.Provision).
const provisionWait = 2 * time.Minute

const usageText = "usage: fixturebuckets -url nats://127.0.0.1:<port> [-replicas N] [-session-max-age D] [-max-bytes-cap B] [-row-max-bytes NAME=B ...] [-seed-file F], or FIXTUREBUCKETS_URL in place of -url"

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "fixturebuckets: %v\n", err)
		os.Exit(1)
	}
}

// run provisions the server args name, and prints what it changed and what it provisioned to
// stdout. A refusal is fixed text that names what was wrong and prints no part of the URL: a rig
// can hand it a URL an operator gave, from which nats.go reads a password or a token, a rejected
// URL can hold such text where the parser reads a host, and the rig keeps the output in a log and
// prints it on a failure. The success line names the server by the host and port the loopback
// check read from the URL (bus.LoopbackNATSServer, the one parse bus.LocalNATSURL makes), and
// nothing else of the URL. The server is -url's, or FIXTUREBUCKETS_URL's when -url is not given.
func run(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("fixturebuckets", flag.ContinueOnError)
	url := flags.String("url", "", "the fixture's own NATS server, on loopback (FIXTUREBUCKETS_URL when not given)")
	replicas := flags.Int("replicas", 0, "the copies of every store and declared consumer; 0, the fixture's own count: 1 on a lone server, the table's three on a cluster")
	sessionMaxAge := flags.Duration("session-max-age", topology.DefaultInputs().SessionMaxAge, "the session bucket's age, the table's one input")
	maxBytesCap := flags.Int64("max-bytes-cap", 0, "the largest byte limit a row keeps, 0 for none ("+maxBytesCapEnv+" when not given)")
	rowMaxBytes := map[string]int64{}
	var rowOrder []string
	flags.Func("row-max-bytes", "NAME=B: the byte limit of the row whose stream is NAME, over the cap (repeatable)", func(value string) error {
		name, raw, found := strings.Cut(value, "=")
		limit, err := strconv.ParseInt(raw, 10, 64)
		if !found || name == "" || err != nil || limit <= 0 {
			return fmt.Errorf("want NAME=B, a stream's name and a byte count above 0")
		}
		if _, given := rowMaxBytes[name]; !given {
			rowOrder = append(rowOrder, name)
		}
		rowMaxBytes[name] = limit
		return nil
	})
	seedFile := flags.String("seed-file", "", "the nkey seed of a user of the server that may make and update every store")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *url == "" {
		*url = os.Getenv("FIXTUREBUCKETS_URL")
	}
	if *url == "" || flags.NArg() > 0 {
		return fmt.Errorf("%s", usageText)
	}
	if *replicas < 0 {
		return fmt.Errorf("-replicas must be 0 or greater: %s", usageText)
	}
	if *sessionMaxAge <= 0 {
		return fmt.Errorf("-session-max-age must be greater than 0: %s", usageText)
	}
	capGiven := false
	flags.Visit(func(f *flag.Flag) { capGiven = capGiven || f.Name == "max-bytes-cap" })
	if raw := os.Getenv(maxBytesCapEnv); !capGiven && raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return fmt.Errorf("%s must be a byte count: %s", maxBytesCapEnv, usageText)
		}
		*maxBytesCap = parsed
	}
	if *maxBytesCap < 0 {
		return fmt.Errorf("-max-bytes-cap must be 0 or greater: %s", usageText)
	}
	// nats.go splits its URL on ',' into a pool it dials in random order, while the loopback check
	// below reads one host, the one after the authority's last '@'. A fixture provisions one
	// server, its own, so a list is refused whole rather than each server read: nothing a fixture
	// runs gives it one, and no reading of the list can drift from the one nats.go makes.
	if strings.Contains(*url, ",") {
		return fmt.Errorf("the URL names a list of servers (it holds a ','), and nats.go would dial any of them: a fixture provisions one server, its own, so give it that server alone")
	}
	server, local := bus.LoopbackNATSServer(*url)
	if !local {
		return fmt.Errorf("the URL names no server on this machine's loopback that fixturebuckets can read (127.0.0.1, localhost or ::1): a fixture provisions only its own server")
	}
	options := []nats.Option{nats.Name("fixturebuckets")}
	if *seedFile != "" {
		seed, err := nats.NkeyOptionFromSeed(*seedFile)
		if err != nil {
			return fmt.Errorf("-seed-file holds no nkey user's seed that fixturebuckets can read: %w", err)
		}
		options = append(options, seed)
	}
	provision := []testnats.ProvisionOption{
		testnats.WithInputs(topology.Inputs{SessionMaxAge: *sessionMaxAge}),
		testnats.WithoutSessionConsumersBucket(),
	}
	if *replicas > 0 {
		provision = append(provision, testnats.WithReplicas(*replicas))
	}
	if *maxBytesCap > 0 {
		provision = append(provision, testnats.WithMaxBytesCap(*maxBytesCap))
	}
	for _, name := range rowOrder {
		provision = append(provision, testnats.WithRowMaxBytes(name, rowMaxBytes[name]))
	}

	conn, err := nats.Connect(*url, options...)
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), provisionWait)
	defer cancel()
	changes, err := testnats.Provision(ctx, conn, provision...)
	for _, change := range changes {
		fmt.Fprintln(stdout, change.String())
	}
	if err != nil {
		return err
	}
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		return err
	}
	if err := bustest.Mark(js); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "provisioned the server at %s: the topology table at version %s for a session age of %s, with %d changes, and the marker %s\n",
		server, topology.Version, *sessionMaxAge, len(changes), bustest.MarkerStream)
	return nil
}

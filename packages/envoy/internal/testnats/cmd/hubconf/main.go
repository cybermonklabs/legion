// Command hubconf writes the configuration of a cluster of nats-server processes behind the auth
// callout, for a script that starts the upstream nats-server binary itself:
// packages/envoy/scripts/topology-surface.sh, which runs the topology commands against nats-server
// 2.15.3 where testnats can start neither that release's image (the build cluster runs no nested
// container runtime) nor its code (this module links nats-server 2.15.1).
//
// It writes into a new directory, which it refuses when it exists already: the auth callout's
// keys, made as testnats.MakeCalloutKeys makes them, as keys/service.seed, keys/issuer.seed and
// keys/xkey.seed, the files natsd -callout-keys writes and calloutd -keys reads; the seed of each
// static user its arguments name, as users/<grant>.seed; and the configuration of each of -members
// cluster members as n<i>/nats.conf, with its JetStream store in n<i>/store. Each member listens
// for clients, routes and monitoring on ports of one loopback address, names every member's route
// (nats-server ignores the route to itself, and counts the routes to size the JetStream meta group
// when it starts), takes fileStoreLimit as its file store limit, and takes the authorization of
// testnats.CalloutConfig with those static users, so the hub's authorization is the one every
// callout test of the module starts. Every file is readable by its owner alone.
//
// Each argument names one static user by its grant: admin, every subject; revisions, the CI
// revisions reader and writer (revisionsGrant); topology, natsgrant.Topology(); and
// topology-without-consumer-create, Topology() less every consumer create, the grant of the control
// whose apply stops at its consumer create. testnats.StaticUser renders allow lists only, so a grant
// with a deny list is refused rather than rendered wider than it is.
//
// It prints one line for each thing the script reads, as words a shell's read splits:
//
//	keys <directory calloutd -keys takes>
//	user <grant> <seed file> <inbox prefix the grant subscribes>
//	member <server_name> <client URL> <monitoring URL> <configuration file>
//	declared <stream> <max_bytes>
//	dispatch-pulls-revisions <true or false>
//
// with a declared line for each row of topology.Declared(), its stream's byte limit at this head,
// and dispatch-pulls-revisions saying whether natsgrant.Dispatch publishes the pull of
// topology.DispatchCIRevisionsDurable (dispatchPullsRevisions).
//
// Ports: testport.LoopbackPorts picks an address of 127.0.0.0/8 at random and ports the kernel
// gave out free on it, and frees them before hubconf returns, so another program can take one
// before a member binds it. A member that then logs "address already in use" is the caller's to
// start again on a configuration hubconf writes anew, as topology-surface.sh does.
//
// It is a test fixture, not a product. Nothing deployed runs it: its members listen on loopback
// only and keep their stores wherever the caller says, and it lives under internal/testnats so
// nothing outside this module can import it.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
)

// fileStoreLimit is each member's JetStream max_file_store, 1 TiB as the topology tests give
// their clusters. The revisions stream reserves its byte limit on each of its 3 copies, past what a
// test machine's disk gives, and a member started without a limit takes 75% of its disk's free
// space and is given no copy of such a stream; nats-server takes an explicit limit as given, with
// no read of the disk (testnats.FileStoreLimit says where).
const fileStoreLimit testnats.FileStoreLimit = 1 << 40

// The subject spaces of NATS itself that a JetStream request and a consumer's acknowledgements are
// sent in, as natsgrant writes them: nats.go exports no name for them.
const (
	jsAPI = "$JS.API."
	jsAck = "$JS.ACK."
)

// revisionsInbox is the revisions user's inbox prefix, the one subscribe of its grant: a reader's
// replies under natsgrant.ReplyRoot, where no client subscribing _INBOX.> sees them.
const revisionsInbox = natsgrant.ReplyRoot + ".rig"

// dispatchMachine is the machine id dispatchPullsRevisions builds natsgrant.Dispatch's grant for. A
// durable's binding names the durable alone, so any valid machine id reads it.
const dispatchMachine = "hubconf"

// grants are the static users' grants by the word that names them.
var grants = map[string]func() (natsgrant.Permissions, error){
	"admin": func() (natsgrant.Permissions, error) {
		return natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}, nil
	},
	"revisions":                        func() (natsgrant.Permissions, error) { return revisionsGrant(), nil },
	"topology":                         func() (natsgrant.Permissions, error) { return natsgrant.Topology(), nil },
	"topology-without-consumer-create": topologyWithoutConsumerCreate,
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "hubconf: %v\n", err)
		os.Exit(1)
	}
}

// run parses -dir, -members and the grant words, writes the keys, the seeds and the members'
// configurations into -dir, and prints the lines the package comment lists to out.
func run(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("hubconf", flag.ContinueOnError)
	dirFlag := flags.String("dir", "", "the directory to write into, which must not exist yet")
	members := flags.Int("members", 3, "the number of cluster members, at least 2")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *dirFlag == "" {
		return errors.New("-dir is required")
	}
	if *members < 2 {
		return fmt.Errorf("-members is the number of a cluster's members, at least 2, not %d", *members)
	}
	words := flags.Args()
	for i, word := range words {
		if _, known := grants[word]; !known {
			return fmt.Errorf("no grant is named %q; the grants are admin, revisions, topology and topology-without-consumer-create", word)
		}
		if slices.Contains(words[:i], word) {
			return fmt.Errorf("the grant %s is named twice", word)
		}
	}
	dir, err := filepath.Abs(*dirFlag)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("-dir must name a directory that does not exist yet: %w", err)
	}
	var lines []string
	keys, err := testnats.MakeCalloutKeys()
	if err != nil {
		return fmt.Errorf("make the auth callout's keys: %w", err)
	}
	keysDir := filepath.Join(dir, "keys")
	if err := writeFiles(keysDir, map[string]string{
		"service.seed": keys.ServiceSeed, "issuer.seed": keys.IssuerSeed, "xkey.seed": keys.XKeySeed,
	}); err != nil {
		return err
	}
	lines = append(lines, "keys "+keysDir)
	users, userLines, err := staticUsers(filepath.Join(dir, "users"), words)
	if err != nil {
		return err
	}
	lines = append(lines, userLines...)
	authorization, ok := strings.CutPrefix(testnats.CalloutConfig(keys, users...), "jetstream {}\n")
	if !ok {
		return errors.New("testnats.CalloutConfig no longer begins with its own jetstream block, which each member's configuration replaces with one naming its store")
	}
	memberLines, err := writeMembers(dir, *members, authorization)
	if err != nil {
		return err
	}
	lines = append(lines, memberLines...)
	for _, store := range topology.Declared() {
		lines = append(lines, fmt.Sprintf("declared %s %d", store.Name(), store.Config().MaxBytes))
	}
	lines = append(lines, fmt.Sprintf("dispatch-pulls-revisions %t", dispatchPullsRevisions()))
	_, err = fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}

// staticUsers makes an nkey user for each grant word, writes its seed to dir as <word>.seed, and
// returns the users with their grants and a user line for each.
func staticUsers(dir string, words []string) ([]testnats.StaticUser, []string, error) {
	seeds := map[string]string{}
	var users []testnats.StaticUser
	var lines []string
	for _, word := range words {
		grant, err := grants[word]()
		if err != nil {
			return nil, nil, err
		}
		if len(grant.PublishDeny) > 0 || len(grant.SubscribeDeny) > 0 {
			return nil, nil, fmt.Errorf("the %s grant has a deny list, which testnats.StaticUser cannot render", word)
		}
		pair, err := nkeys.CreateUser()
		if err != nil {
			return nil, nil, err
		}
		seed, err := pair.Seed()
		if err != nil {
			return nil, nil, err
		}
		public, err := pair.PublicKey()
		if err != nil {
			return nil, nil, err
		}
		seeds[word+".seed"] = string(seed)
		users = append(users, testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe})
		lines = append(lines, fmt.Sprintf("user %s %s %s", word, filepath.Join(dir, word+".seed"), inboxPrefix(grant)))
	}
	return users, lines, writeFiles(dir, seeds)
}

// inboxPrefix is the inbox prefix a client of grant connects with: the prefix of its one subscribe
// where that is <prefix>.>, and nats.go's own otherwise, which a grant that subscribes > takes.
func inboxPrefix(grant natsgrant.Permissions) string {
	if len(grant.Subscribe) == 1 {
		if prefix, ok := strings.CutSuffix(grant.Subscribe[0], ".>"); ok && !strings.ContainsAny(prefix, "*> ") {
			return prefix
		}
	}
	return strings.TrimSuffix(nats.InboxPrefix, ".")
}

// writeMembers writes the configuration of each of n members into dir, each member's into a
// directory of its own, and returns a member line for each. Every member's ports are on one
// loopback address: a client port, a route port and a monitoring port each.
func writeMembers(dir string, n int, authorization string) ([]string, error) {
	host, ports, err := testport.LoopbackPorts(3 * n)
	if err != nil {
		return nil, fmt.Errorf("pick the members' ports: %w", err)
	}
	address := func(port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }
	routes := make([]string, n)
	for i := range n {
		routes[i] = fmt.Sprintf("%q", "nats-route://"+address(ports[3*i+1]))
	}
	var lines []string
	for i := range n {
		name := fmt.Sprintf("n%d", i+1)
		memberDir := filepath.Join(dir, name)
		client, route, monitor := address(ports[3*i]), address(ports[3*i+1]), address(ports[3*i+2])
		config := fmt.Sprintf(`server_name: %q
listen: %q
http: %q
jetstream { store_dir: %q, max_file_store: %d }
cluster {
  name: "hubconf"
  listen: %q
  no_advertise: true
  routes: [ %s ]
}
%s`, name, client, monitor, filepath.Join(memberDir, "store"), int64(fileStoreLimit), route, strings.Join(routes, ", "), authorization)
		if err := writeFiles(memberDir, map[string]string{"nats.conf": config}); err != nil {
			return nil, err
		}
		lines = append(lines, fmt.Sprintf("member %s nats://%s http://%s %s", name, client, monitor, filepath.Join(memberDir, "nats.conf")))
	}
	return lines, nil
}

// writeFiles makes dir and writes each file of files into it, each readable by its owner alone.
func writeFiles(dir string, files map[string]string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}

// revisionsPull is the subject a pull from topology.DispatchCIRevisionsDurable is sent on.
func revisionsPull() string {
	return jsAPI + "CONSUMER.MSG.NEXT." + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable
}

// revisionsGrant is the grant of the revisions user, which writes and reads CI revisions as the CI
// evidence publisher and Dispatch's reader do: it publishes revisions (topology.
// CIRevisionsSubjectPrefix), pulls from topology.DispatchCIRevisionsDurable and acknowledges what
// that durable delivers, and subscribes its own inbox prefix alone (revisionsInbox).
func revisionsGrant() natsgrant.Permissions {
	return natsgrant.Permissions{
		Publish: []string{
			topology.CIRevisionsSubjectPrefix + ">",
			revisionsPull(),
			jsAck + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable + ".>",
		},
		Subscribe: []string{revisionsInbox + ".>"},
	}
}

// topologyWithoutConsumerCreate is natsgrant.Topology() less every consumer create it publishes,
// and refuses a Topology() that publishes none, whose copy would be no cut.
func topologyWithoutConsumerCreate() (natsgrant.Permissions, error) {
	grant := natsgrant.Topology()
	before := len(grant.Publish)
	grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool {
		return strings.HasPrefix(subject, jsAPI+"CONSUMER.CREATE.")
	})
	if len(grant.Publish) == before {
		return grant, errors.New("natsgrant.Topology() publishes no consumer create, so topology-without-consumer-create would be Topology() itself")
	}
	return grant, nil
}

// dispatchPullsRevisions reports whether natsgrant.Dispatch's grant lets Dispatch pull from
// topology.DispatchCIRevisionsDurable: an allow entry admits the pull's subject and no deny entry
// names it.
func dispatchPullsRevisions() bool {
	grant := natsgrant.Dispatch(dispatchMachine)
	pull := revisionsPull()
	admits := func(pattern string) bool { return matches(pattern, pull) }
	return slices.ContainsFunc(grant.Publish, admits) && !slices.ContainsFunc(grant.PublishDeny, admits)
}

// matches reports whether pattern admits subject, which holds no wildcard, as nats-server reads a
// permission: * stands for one token, and a > that ends the pattern for one or more.
func matches(pattern, subject string) bool {
	want, got := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range want {
		if token == ">" && i == len(want)-1 {
			return len(got) > i
		}
		if i >= len(got) || (token != "*" && token != got[i]) {
			return false
		}
	}
	return len(want) == len(got)
}

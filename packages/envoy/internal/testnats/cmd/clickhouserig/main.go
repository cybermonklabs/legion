// Command clickhouserig is the Go half of scripts/clickhouse-identity-rig.sh, which shows on a
// throwaway NATS cluster and a ClickHouse server that the event store's reader, Redpanda Connect,
// reads ClickHouse's durables through the identity the NATS auth service admits it by
// (natscallout's decideClickHouse), across restarts and a credential rotation. Each subcommand does
// one step the script names, and prints what it saw on stdout, one line per fact:
//
//	keys     makes every key of the rig: the auth callout's three, ClickHouse's issuer and two user
//	         keys, and the static users' seeds, and writes their public keys to keys.env
//	jwt      issues ClickHouse's user JWT, signed by its issuer, and writes it in place of the old
//	         one in one rename
//	config   writes each cluster member's nats-server configuration, every client in the global
//	         account behind the auth callout as the hub keeps them, or the password-user server's
//	         (-global)
//	setup    makes the notification stream (testnatsstream.Provision), ClickHouse's durable as the
//	         listener makes it (bus.Client.EnsureClickHouseDurable), then the lane of the listener's
//	         record of a refused message's end, and the CI stream with the durables no code here makes
//	recreate deletes a durable and creates it again, from the stream's first message or its next
//	publish  publishes numbered messages until it is stopped, and writes the id of each one a
//	         stream acknowledged
//	nonce    a nonce published on a reply subject by the subscriber's peer, one published on the
//	         same subject by another identity, and which of them the subscriber received
//	pull     a pull from one durable as one identity, and the messages it drew
//	subjects the subjects the reader's own connections published and subscribed, read from the
//	         servers' trace logs, judged against natsgrant.ClickHouse
//
// It is a test fixture, not a product, and lives under internal/testnats so nothing outside this
// module can import it. Every key it makes is the rig's own and lives as long as the rig's work
// directory.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: clickhouserig keys|jwt|config|setup|recreate|publish|nonce|pull|subjects [flags]")
		os.Exit(2)
	}
	commands := map[string]func([]string) error{
		"keys": keys, "jwt": mint, "config": writeConfig, "setup": setup, "recreate": recreate, "publish": publish,
		"nonce": nonce, "pull": pull, "subjects": subjects,
	}
	command, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprintf(os.Stderr, "clickhouserig: no subcommand %q\n", os.Args[1])
		os.Exit(2)
	}
	if err := command(os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "clickhouserig %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}

const otherDurable = "other-durable"

const refusedMessageEndLane = "notifications.envoy.refused_message_end.>"

func keys(args []string) error {
	flags := flag.NewFlagSet("keys", flag.ContinueOnError)
	dir := flags.String("dir", "", "the keys directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("-dir is required")
	}
	callout, err := testnats.MakeCalloutKeys()
	if err != nil {
		return err
	}
	if err := callout.WriteSeeds(*dir); err != nil {
		return err
	}
	env := []string{"SERVICE_PUBLIC=" + callout.ServicePublic, "CALLOUT_ISSUER=" + callout.IssuerPublic, "CALLOUT_XKEY=" + callout.XKeyPublic}
	for _, key := range []struct {
		name   string
		create func() (nkeys.KeyPair, error)
	}{
		{"clickhouse-issuer", nkeys.CreateAccount}, {"clickhouse-user", nkeys.CreateUser}, {"clickhouse-user2", nkeys.CreateUser},
		{"admin", nkeys.CreateUser}, {"other", nkeys.CreateUser},
	} {
		pair, err := key.create()
		if err != nil {
			return err
		}
		seed, _ := pair.Seed()
		public, _ := pair.PublicKey()
		if err := os.WriteFile(filepath.Join(*dir, key.name+".seed"), seed, 0o600); err != nil {
			return err
		}
		env = append(env, strings.ToUpper(strings.ReplaceAll(key.name, "-", "_"))+"_PUBLIC="+public)
	}
	return os.WriteFile(filepath.Join(*dir, "keys.env"), []byte(strings.Join(env, "\n")+"\n"), 0o600)
}

func readPair(path string) (nkeys.KeyPair, error) {
	seed, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return nkeys.FromSeed([]byte(strings.TrimSpace(string(seed))))
}

func publicOf(dir, name string) (string, error) {
	pair, err := readPair(filepath.Join(dir, name+".seed"))
	if err != nil {
		return "", err
	}
	return pair.PublicKey()
}

func calloutKeys(dir string) (testnats.CalloutKeys, error) {
	var keys testnats.CalloutKeys
	for _, key := range []struct {
		file         string
		seed, public *string
	}{
		{"service.seed", &keys.ServiceSeed, &keys.ServicePublic},
		{"issuer.seed", &keys.IssuerSeed, &keys.IssuerPublic},
		{"xkey.seed", &keys.XKeySeed, &keys.XKeyPublic},
	} {
		pair, err := readPair(filepath.Join(dir, key.file))
		if err != nil {
			return testnats.CalloutKeys{}, err
		}
		seed, err := pair.Seed()
		if err != nil {
			return testnats.CalloutKeys{}, err
		}
		public, err := pair.PublicKey()
		if err != nil {
			return testnats.CalloutKeys{}, err
		}
		*key.seed, *key.public = string(seed), public
	}
	return keys, nil
}

func mint(args []string) error {
	flags := flag.NewFlagSet("jwt", flag.ContinueOnError)
	issuerSeed := flags.String("issuer", "", "the issuer's seed file")
	userSeed := flags.String("user", "", "the user's seed file")
	life := flags.Duration("life", 30*24*time.Hour, "how long after now the JWT expires")
	out := flags.String("out", "", "the file the JWT is written to")
	if err := flags.Parse(args); err != nil {
		return err
	}
	issuer, err := readPair(*issuerSeed)
	if err != nil {
		return fmt.Errorf("-issuer: %w", err)
	}
	user, err := readPair(*userSeed)
	if err != nil {
		return fmt.Errorf("-user: %w", err)
	}
	public, _ := user.PublicKey()
	claims := jwt.NewUserClaims(public)
	claims.Name = "clickhouse"
	claims.Expires = time.Now().Add(*life).Unix()
	encoded, err := claims.Encode(issuer)
	if err != nil {
		return err
	}
	temporary := *out + ".new"
	if err := os.WriteFile(temporary, []byte(encoded), 0o644); err != nil {
		return err
	}
	if err := os.Rename(temporary, *out); err != nil {
		return err
	}
	fmt.Printf("jwt: wrote %s for user %s, expires %s\n", *out, public, time.Unix(claims.Expires, 0).UTC().Format(time.RFC3339))
	return nil
}

func configList(subjects []string) string {
	items := make([]string, len(subjects))
	for i, subject := range subjects {
		items[i] = strconv.Quote(subject)
	}
	return "[" + strings.Join(items, ", ") + "]"
}

func writeConfig(args []string) error {
	flags := flag.NewFlagSet("config", flag.ContinueOnError)
	dir := flags.String("dir", "", "where the configurations go")
	keyDir := flags.String("keys", "", "the keys directory")
	servers := flags.Int("servers", 3, "the cluster's members")
	clientPort := flags.Int("client-port", 4222, "the first member's client port")
	clusterPort := flags.Int("cluster-port", 6222, "the first member's route port")
	monitorPort := flags.Int("monitor-port", 8222, "the first member's monitoring port")
	global := flags.Bool("global", false, "write the global-account server's configuration")
	passwords := flags.String("passwords", "", "the global server's passwords, one name=password a line")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *global {
		return writeGlobalConfig(*dir, *passwords, *clientPort, *monitorPort)
	}
	keys, err := calloutKeys(*keyDir)
	if err != nil {
		return err
	}
	admin, err := publicOf(*keyDir, "admin")
	if err != nil {
		return err
	}
	other, err := publicOf(*keyDir, "other")
	if err != nil {
		return err
	}
	second := secondIdentityGrant()
	authorization := testnats.CalloutAuthorization(keys,
		testnats.StaticUser{NKey: admin, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: other, Publish: second.Publish, Subscribe: second.Subscribe})
	grantJSON, err := json.Marshal(second)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*dir, "second-grant.json"), grantJSON, 0o600); err != nil {
		return err
	}
	for n := 1; n <= *servers; n++ {
		var routes []string
		for peer := 1; peer <= *servers; peer++ {
			if peer != n {
				routes = append(routes, fmt.Sprintf("nats://127.0.0.1:%d", *clusterPort+peer-1))
			}
		}
		conf := fmt.Sprintf(`server_name: n%d
listen: 127.0.0.1:%d
http: 127.0.0.1:%d
debug: true
trace: true
logfile: %q
jetstream { store_dir: %q }
cluster {
  name: rig
  listen: 127.0.0.1:%d
  routes: %s
}
%s`, n, *clientPort+n-1, *monitorPort+n-1, filepath.Join(*dir, fmt.Sprintf("n%d.log", n)), filepath.Join(*dir, fmt.Sprintf("n%d", n)),
			*clusterPort+n-1, configList(routes), authorization)
		if err := os.WriteFile(filepath.Join(*dir, fmt.Sprintf("n%d.conf", n)), []byte(conf), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func secondIdentityGrant() natsgrant.Permissions {
	return natsgrant.Permissions{
		Publish:   []string{"notifications.>", "$JS.API.>", "$JS.ACK.>", "_INBOX.>"},
		Subscribe: []string{"_INBOX.>"},
	}
}

func writeGlobalConfig(dir, passwordFile string, clientPort, monitorPort int) error {
	raw, err := os.ReadFile(passwordFile)
	if err != nil {
		return err
	}
	passwords := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		name, password, _ := strings.Cut(line, "=")
		passwords[name] = password
	}
	var pulls []string
	for _, durable := range []string{bus.ClickHouseDurable, "rp-reader"} {
		pulls = append(pulls, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+durable, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+durable, "$JS.ACK."+bus.Stream+"."+durable+".>")
	}
	user := func(name string, publish, subscribe []string) string {
		return fmt.Sprintf("{ user: %q, password: %q, permissions: { publish: { allow: %s }, subscribe: { allow: %s } } }", name, passwords[name], configList(publish), configList(subscribe))
	}
	conf := fmt.Sprintf(`server_name: global
listen: 127.0.0.1:%d
http: 127.0.0.1:%d
debug: true
trace: true
logfile: %q
jetstream { store_dir: %q }
authorization {
  users: [
    %s
  ]
}
`, clientPort, monitorPort, filepath.Join(dir, "global.log"), filepath.Join(dir, "global"), strings.Join([]string{
		user("rigadmin", []string{">"}, []string{">"}),
		user("chprefix", pulls, []string{"_INBOX_clickhouse.>"}),
		user("chinbox", pulls, []string{"_INBOX.>"}),
		user("other", []string{"_INBOX.>"}, []string{"_INBOX.>"}),
	}, "\n    "))
	return os.WriteFile(filepath.Join(dir, "global.conf"), []byte(conf), 0o600)
}

type authFlags struct {
	seedFile, user, password string
}

func (a *authFlags) register(flags *flag.FlagSet, prefix string) {
	flags.StringVar(&a.seedFile, prefix+"seed", "", "an nkey seed file")
	flags.StringVar(&a.user, prefix+"user", "", "a user name")
	flags.StringVar(&a.password, prefix+"password", "", "the user's password")
}

func (a authFlags) connect(urls, name string, errs chan<- error) (*nats.Conn, error) {
	options := []nats.Option{nats.Name(name), nats.MaxReconnects(-1), nats.ReconnectWait(200 * time.Millisecond), nats.Timeout(5 * time.Second)}
	switch {
	case a.seedFile != "":
		option, err := nats.NkeyOptionFromSeed(a.seedFile)
		if err != nil {
			return nil, err
		}
		options = append(options, option)
	case a.user != "":
		options = append(options, nats.UserInfo(a.user, a.password))
	default:
		return nil, errors.New("no credential: give a seed file, or a user and password")
	}
	if errs != nil {
		options = append(options, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			select {
			case errs <- err:
			default:
			}
		}))
	}
	return nats.Connect(urls, options...)
}

func (a authFlags) busServers(urls string) []string {
	servers := strings.Split(urls, ",")
	if a.seedFile == "" {
		for i, server := range servers {
			servers[i] = strings.Replace(server, "://", "://"+a.user+":"+a.password+"@", 1)
		}
	}
	return servers
}

func (a authFlags) busEnvironment(name string) (string, bool) {
	if name == "NATS_NKEY_SEED_FILE" && a.seedFile != "" {
		return a.seedFile, true
	}
	return "", false
}

func durableConfig(durable string, filters []string) *nats.ConsumerConfig {
	cfg := bus.ClickHouseDurableConfig()
	cfg.Durable, cfg.FilterSubjects, cfg.FilterSubject = durable, nil, ""
	if len(filters) == 1 {
		cfg.FilterSubject = filters[0]
	} else {
		cfg.FilterSubjects = filters
	}
	return &cfg
}

type streamDurable struct {
	stream string
	cfg    *nats.ConsumerConfig
}

func setup(args []string) error {
	flags := flag.NewFlagSet("setup", flag.ContinueOnError)
	urls := flags.String("urls", "", "the servers")
	replicas := flags.Int("replicas", 3, "each stream's copies")
	global := flags.Bool("global", false, "set up the global-account server")
	var auth authFlags
	auth.register(flags, "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	servers := auth.busServers(*urls)
	stream, err := testnatsstream.Provision(servers, testnatsstream.Settings{Replicas: *replicas, Environment: auth.busEnvironment})
	if err != nil {
		return err
	}
	fmt.Printf("setup: stream %s provisioned, %d copies\n", bus.Stream, stream.Replicas)
	owner, err := bus.ConnectOwningStream(servers, bus.WithReplicas(*replicas), bus.WithEnvironment(auth.busEnvironment), bus.WithName("rig-setup"))
	if err != nil {
		return err
	}
	err = owner.EnsureClickHouseDurable(context.Background())
	owner.Close()
	if err != nil {
		return fmt.Errorf("create ClickHouse's durable as the listener does: %w", err)
	}
	nc, err := auth.connect(*urls, "rig-setup", nil)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		return err
	}
	info, err := js.ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
	if err != nil {
		return err
	}
	fmt.Printf("setup: durable %s on %s created by bus.Client.EnsureClickHouseDurable, filters %v, while the stream carries %s: %t\n",
		info.Name, bus.Stream, info.Config.FilterSubjects, refusedMessageEndLane, carries(stream.Subjects, refusedMessageEndLane))
	if !carries(stream.Subjects, refusedMessageEndLane) {
		stream.Subjects = append(stream.Subjects, refusedMessageEndLane)
		if _, err := js.UpdateStream(&stream); err != nil {
			return fmt.Errorf("add %s to the stream: %w", refusedMessageEndLane, err)
		}
		fmt.Printf("setup: the stream now carries %s\n", refusedMessageEndLane)
	}
	var durables []streamDurable
	if *global {
		durables = append(durables, streamDurable{bus.Stream, durableConfig("rp-reader", []string{bus.DispatchTopicPrefix + ">"})})
	} else {
		ci := nats.StreamConfig{Name: topology.CIEventsStream, Subjects: []string{topology.CIEventsSubjects}, Storage: nats.FileStorage, Replicas: *replicas, MaxAge: 72 * time.Hour, Discard: nats.DiscardOld, Duplicates: 2 * time.Minute}
		if _, err := js.AddStream(&ci); err != nil {
			return fmt.Errorf("create stream %s: %w", ci.Name, err)
		}
		fmt.Printf("setup: stream %s, %d copies, subjects %v, made by the rig in place of the webhook listener, which makes it with ENVOY_CI_LANE on\n", ci.Name, ci.Replicas, ci.Subjects)
		durables = append(durables,
			streamDurable{topology.CIEventsStream, durableConfig(natsgrant.ClickHouseCIDurable, []string{topology.CIEventsSubjects})},
			streamDurable{bus.Stream, &nats.ConsumerConfig{Durable: otherDurable, AckPolicy: nats.AckExplicitPolicy, DeliverPolicy: nats.DeliverAllPolicy}})
	}
	for _, durable := range durables {
		info, err := js.AddConsumer(durable.stream, durable.cfg)
		if err != nil {
			return fmt.Errorf("create durable %s on %s: %w", durable.cfg.Durable, durable.stream, err)
		}
		fmt.Printf("setup: durable %s on %s made by the rig, filters %v%v\n", info.Name, durable.stream, info.Config.FilterSubjects, info.Config.FilterSubject)
	}
	return nil
}

func carries(subjects []string, filter string) bool {
	return slices.ContainsFunc(subjects, func(subject string) bool { return bus.SubjectContains(subject, filter) })
}

func recreate(args []string) error {
	flags := flag.NewFlagSet("recreate", flag.ContinueOnError)
	urls := flags.String("urls", "", "the servers")
	stream := flags.String("stream", bus.Stream, "the stream")
	durable := flags.String("durable", bus.ClickHouseDurable, "the durable")
	deliver := flags.String("deliver", "all", "the deliver policy of the new durable: all or new")
	var auth authFlags
	auth.register(flags, "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	policies := map[string]nats.DeliverPolicy{"all": nats.DeliverAllPolicy, "new": nats.DeliverNewPolicy}
	policy, ok := policies[*deliver]
	if !ok {
		return fmt.Errorf("-deliver %q: want all or new", *deliver)
	}
	nc, err := auth.connect(*urls, "rig-recreate", nil)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		return err
	}
	if err := js.DeleteConsumer(*stream, *durable); err != nil {
		return fmt.Errorf("delete %s: %w", *durable, err)
	}
	cfg := durableConfig(*durable, bus.ClickHouseFilters())
	cfg.DeliverPolicy = policy
	info, err := js.AddConsumer(*stream, cfg)
	if err != nil {
		return fmt.Errorf("create %s again: %w", *durable, err)
	}
	fmt.Printf("recreate: durable %s on %s created again, deliver %s, %d messages pending\n", info.Name, *stream, *deliver, info.NumPending)
	return nil
}

type publishSubject struct {
	subject string
	read    bool
}

var publishSubjects = []publishSubject{
	{"notifications.dispatch.issue.RIG.RIG-1.updated", true},
	{"notifications.legion.rig.state", true},
	{"notifications.legion.rig.worker", true},
	{"notifications.github.pull_request.rig", true},
	{"notifications.envoy.refused_message_end.ses_rig", true},
	{"notifications.ci.workflow_job.rig", true},
	{"notifications.agent.rig.ses_rig", false},
}

func publish(args []string) error {
	flags := flag.NewFlagSet("publish", flag.ContinueOnError)
	urls := flags.String("urls", "", "the servers")
	out := flags.String("out", "", "the file each acknowledged id is written to")
	run := flags.String("run", "run", "the prefix of every id")
	every := flags.Duration("every", 50*time.Millisecond, "the wait between two publishes")
	duration := flags.Duration("for", time.Hour, "how long to publish")
	global := flags.Bool("global", false, "publish only the notification stream's subjects")
	var auth authFlags
	auth.register(flags, "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	nc, err := auth.connect(*urls, "rig-publisher", nil)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(5 * time.Second))
	if err != nil {
		return err
	}
	file, err := os.OpenFile(*out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *duration)
	defer cancel()
	subjectsUsed := publishSubjects
	if *global {
		subjectsUsed = slices.DeleteFunc(slices.Clone(publishSubjects), func(s publishSubject) bool {
			return strings.HasPrefix(s.subject, "notifications.ci.")
		})
	}
	for n := 0; ctx.Err() == nil; n++ {
		target := subjectsUsed[n%len(subjectsUsed)]
		id := fmt.Sprintf("%s-%06d", *run, n)
		body, _ := json.Marshal(map[string]string{"id": id, "subject": target.subject})
		deadline := time.Now().Add(time.Minute)
		for {
			ack, err := js.Publish(target.subject, body, nats.MsgId(id))
			if err == nil {
				fmt.Fprintf(file, "%s\t%s\t%t\t%s\t%d\t%s\n", id, target.subject, target.read, ack.Stream, ack.Sequence, time.Now().UTC().Format(time.RFC3339Nano))
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("publish %s on %s: no acknowledgement within a minute: %w", id, target.subject, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
		select {
		case <-ctx.Done():
		case <-time.After(*every):
		}
	}
	return nil
}

func nonce(args []string) error {
	flags := flag.NewFlagSet("nonce", flag.ContinueOnError)
	urls := flags.String("urls", "", "the servers")
	wait := flags.Duration("wait", 3*time.Second, "how long the subscriber waits")
	var subscriber, peer, foreign authFlags
	subscriber.register(flags, "")
	peer.register(flags, "peer-")
	foreign.register(flags, "foreign-")
	if err := flags.Parse(args); err != nil {
		return err
	}
	subject := "_INBOX.rignonce." + nuid.Next()
	own, other := "own-"+nuid.Next(), "foreign-"+nuid.Next()
	sub, err := subscriber.connect(*urls, "rig-nonce-subscriber", nil)
	if err != nil {
		return fmt.Errorf("subscriber: %w", err)
	}
	defer sub.Close()
	messages := make(chan string, 16)
	if _, err := sub.Subscribe(subject, func(msg *nats.Msg) { messages <- string(msg.Data) }); err != nil {
		return err
	}
	if err := sub.Flush(); err != nil {
		return err
	}
	for _, publisher := range []struct {
		name string
		auth authFlags
		body string
	}{{"peer", peer, own}, {"foreign", foreign, other}} {
		nc, err := publisher.auth.connect(*urls, "rig-nonce-"+publisher.name, nil)
		if err != nil {
			return fmt.Errorf("%s: %w", publisher.name, err)
		}
		if err := nc.Publish(subject, []byte(publisher.body)); err != nil {
			nc.Close()
			return err
		}
		if err := nc.Flush(); err != nil {
			nc.Close()
			return err
		}
		nc.Close()
	}
	received := map[string]int{}
	timeout := time.After(*wait)
	for done := false; !done; {
		select {
		case body := <-messages:
			received[body]++
		case <-timeout:
			done = true
		}
	}
	verdict := "holds"
	if received[own] != 1 || received[other] != 0 {
		verdict = "fails"
	}
	fmt.Printf("nonce: subject %s: own nonce received %d, foreign nonce received %d; isolation assertion %s\n", subject, received[own], received[other], verdict)
	return nil
}

func pull(args []string) error {
	flags := flag.NewFlagSet("pull", flag.ContinueOnError)
	urls := flags.String("urls", "", "the servers")
	stream := flags.String("stream", bus.Stream, "the stream")
	durable := flags.String("durable", "", "the durable")
	batch := flags.Int("batch", 5, "the messages asked for")
	wait := flags.Duration("wait", 3*time.Second, "how long the pull waits")
	var auth authFlags
	auth.register(flags, "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	errs := make(chan error, 16)
	nc, err := auth.connect(*urls, "rig-pull", errs)
	if err != nil {
		return err
	}
	defer nc.Close()
	inbox := nats.NewInbox()
	messages := make(chan *nats.Msg, *batch+4)
	if _, err := nc.ChanSubscribe(inbox, messages); err != nil {
		return err
	}
	request, _ := json.Marshal(map[string]any{"batch": *batch, "expires": wait.Nanoseconds()})
	subject := "$JS.API.CONSUMER.MSG.NEXT." + *stream + "." + *durable
	if err := nc.PublishRequest(subject, inbox, request); err != nil {
		return err
	}
	drawn := 0
	var notes []string
	timeout := time.After(*wait + time.Second)
	for done := false; !done; {
		select {
		case msg := <-messages:
			if status := msg.Header.Get("Status"); status != "" {
				notes = append(notes, "status "+status+" "+msg.Header.Get("Description"))
				continue
			}
			drawn++
			_ = msg.Nak()
		case err := <-errs:
			notes = append(notes, "error: "+err.Error())
		case <-timeout:
			done = true
		}
	}
	fmt.Printf("pull: %s.%s drew %d messages; %s\n", *stream, *durable, drawn, strings.Join(append(notes, "no other note"), "; "))
	return nil
}

var traceLine = regexp.MustCompile(`- cid:(\d+) - .*<<- \[(CONNECT|PUB|HPUB|SUB) (.*)\]$`)

func normalized(subject string) string {
	switch {
	case strings.HasPrefix(subject, "_INBOX."):
		return "_INBOX.>"
	case strings.HasPrefix(subject, "$JS.ACK."):
		tokens := strings.Split(subject, ".")
		if len(tokens) > 4 {
			return strings.Join(tokens[:4], ".") + ".>"
		}
	}
	return subject
}

func subjects(args []string) error {
	flags := flag.NewFlagSet("subjects", flag.ContinueOnError)
	lang := flags.String("lang", "go", "the client language the reader's CONNECT names")
	namePrefix := flags.String("name-prefix", "rp_clickhouse_", "the start of the reader's CONNECT name; empty takes any name")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var logs []io.Reader
	for _, path := range flags.Args() {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		logs = append(logs, file)
	}
	lines, err := judgeSubjects(logs, *lang, *namePrefix)
	for _, line := range lines {
		fmt.Println(line)
	}
	return err
}

func judgeSubjects(logs []io.Reader, lang, namePrefix string) ([]string, error) {
	grant := natsgrant.ClickHouse()
	published, subscribed := map[string]bool{}, map[string]bool{}
	outside := map[string]bool{}
	connects := 0
	for _, log := range logs {
		reader := map[string]bool{}
		scanner := bufio.NewScanner(log)
		scanner.Buffer(make([]byte, 1<<20), 1<<24)
		for scanner.Scan() {
			text := scanner.Text()
			if strings.Contains(text, "Starting nats-server") {
				clear(reader)
				continue
			}
			match := traceLine.FindStringSubmatch(text)
			if match == nil {
				continue
			}
			cid, verb, rest := match[1], match[2], match[3]
			if verb == "CONNECT" {
				reader[cid] = strings.Contains(rest, `"lang":"`+lang+`"`) && strings.Contains(rest, `"user":"clickhouse"`) &&
					(namePrefix == "" || strings.Contains(rest, `"name":"`+namePrefix))
				if reader[cid] {
					connects++
				}
				continue
			}
			fields := strings.Fields(rest)
			if !reader[cid] || len(fields) == 0 {
				continue
			}
			subject, allowed, seen := fields[0], grant.Publish, published
			if verb == "SUB" {
				allowed, seen = grant.Subscribe, subscribed
			}
			seen[normalized(subject)] = true
			if !slices.ContainsFunc(allowed, func(entry string) bool { return bus.SubjectContains(entry, subject) }) {
				outside[verb+" "+subject] = true
			}
		}
		if err := scanner.Err(); err != nil {
			return nil, err
		}
	}
	if connects == 0 {
		return []string{"subjects: UNKNOWN: no connection of the reader found in the trace logs"}, nil
	}
	lines := []string{fmt.Sprintf("subjects: %d CONNECTs of the reader", connects)}
	for _, subject := range slices.Sorted(maps.Keys(published)) {
		lines = append(lines, "subjects: PUB "+subject)
	}
	for _, subject := range slices.Sorted(maps.Keys(subscribed)) {
		lines = append(lines, "subjects: SUB "+subject)
	}
	if len(outside) > 0 {
		return append(lines, "subjects: FAIL outside natsgrant.ClickHouse: "+strings.Join(slices.Sorted(maps.Keys(outside)), ", ")), nil
	}
	return append(lines, "subjects: PASS every subject the reader published and subscribed is in natsgrant.ClickHouse"), nil
}

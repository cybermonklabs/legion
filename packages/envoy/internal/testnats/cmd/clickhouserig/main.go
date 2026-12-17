// Command clickhouserig is the Go half of scripts/clickhouse-identity-rig.sh, which shows on a
// throwaway NATS cluster and a ClickHouse server that ClickHouse's NATS table engine reads its own
// durables through the identity the NATS auth service admits it by (natscallout's
// decideClickHouse), and reaches nothing of another account's. Each subcommand does one step the
// script names, and prints what it saw on stdout, one line per fact:
//
//	keys     makes every key of the rig: the auth callout's three, ClickHouse's issuer and user,
//	         and the static users' seeds, and writes their public keys to keys.env
//	creds    issues ClickHouse's user JWT, signed by its issuer, and writes the credentials file
//	         in place of the old one in one rename
//	config   writes each cluster member's nats-server configuration in the hub's accounts layout,
//	         or the global-account server's (-global)
//	setup    creates the two streams and the durables the readers bind
//	publish  publishes numbered messages until it is stopped, and writes the id of each one a
//	         stream acknowledged
//	nonce    step (3): a nonce published inside the subscriber's account, and one published on the
//	         same subject from another account, and which of them the subscriber received
//	pull     step (4): a pull from one durable as one identity, and the messages it drew
//	subjects the subjects ClickHouse's own connections published and subscribed, read from the
//	         servers' trace logs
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
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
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
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: clickhouserig keys|creds|config|setup|publish|nonce|pull|subjects [flags]")
		os.Exit(2)
	}
	commands := map[string]func([]string) error{
		"keys": keys, "creds": creds, "config": writeConfig, "setup": setup, "publish": publish,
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

// The static users of the rig, each an nkey seed file of the keys directory: admin and other sit
// in the account every client sits in (ENVOY), admin with every subject and other, the second
// identity, with the stream subjects, its own durable and replies; peer sits in CLICKHOUSE beside
// ClickHouse's reader and publishes only replies; control sits in ENVOY with ClickHouse's grant,
// the negative control's reader in the shared account.
var staticUsers = []string{"admin", "other", "peer", "control"}

// The accounts of the hub's layout: JetStream's, which no client sits in, the clients', and
// ClickHouse's own.
const (
	jetStreamAccount = "JETSTREAM"
	clientsAccount   = "ENVOY"
)

// otherDurable is the second identity's durable of the notification stream.
const otherDurable = "other-durable"

// keys makes every key of the rig in dir.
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
		{"clickhouse-issuer", nkeys.CreateAccount}, {"clickhouse-user", nkeys.CreateUser},
		{"admin", nkeys.CreateUser}, {"other", nkeys.CreateUser}, {"peer", nkeys.CreateUser}, {"control", nkeys.CreateUser},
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

// readPair is the key pair of the seed file at path.
func readPair(path string) (nkeys.KeyPair, error) {
	seed, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return nkeys.FromSeed([]byte(strings.TrimSpace(string(seed))))
}

// creds issues ClickHouse's user JWT for the user seed, signed by the issuer seed, expiring -life
// after now, and writes the credentials file at -out by a rename, so a reader never sees half a
// file. -issued moves the issue time back from now, for a JWT that lives longer than it seems.
func creds(args []string) error {
	flags := flag.NewFlagSet("creds", flag.ContinueOnError)
	issuerSeed := flags.String("issuer", "", "the issuer's seed file")
	userSeed := flags.String("user", "", "the user's seed file")
	life := flags.Duration("life", 30*24*time.Hour, "how long after now the JWT expires")
	out := flags.String("out", "", "the credentials file")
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
	seed, _ := user.Seed()
	config, err := jwt.FormatUserConfig(encoded, seed)
	if err != nil {
		return err
	}
	temporary := *out + ".new"
	if err := os.WriteFile(temporary, config, 0o644); err != nil {
		return err
	}
	if err := os.Rename(temporary, *out); err != nil {
		return err
	}
	fmt.Printf("creds: wrote %s, expires %s\n", *out, time.Unix(claims.Expires, 0).UTC().Format(time.RFC3339))
	return nil
}

// quoted is subjects as a nats-server configuration list.
func quoted(subjects []string) string {
	items := make([]string, len(subjects))
	for i, subject := range subjects {
		items[i] = fmt.Sprintf("%q", subject)
	}
	return "[" + strings.Join(items, ", ") + "]"
}

// publicOf is the public key of the seed file name in dir.
func publicOf(dir, name string) (string, error) {
	pair, err := readPair(filepath.Join(dir, name+".seed"))
	if err != nil {
		return "", err
	}
	return pair.PublicKey()
}

// clickHouseImports are the subjects CLICKHOUSE imports from JETSTREAM: for each of ClickHouse's
// durables, its info, its pull and its acknowledgements, ClickHouse's grant's publish list.
func clickHouseImports() []string {
	return natsgrant.ClickHouse().Publish
}

// writeConfig writes each member's configuration into -dir, n1.conf to n<servers>.conf: the hub's
// accounts layout, JETSTREAM holding JetStream and exporting the JetStream API, acknowledgements
// and the stream subjects as services and the reply roots as streams; ENVOY holding the auth
// service's user and the static users admin, other and control, importing all of that, and running
// the auth callout; and CLICKHOUSE holding peer and importing only clickHouseImports. With -global
// it writes global.conf instead: one server with every user in $G, users by name and password from
// -passwords, which ClickHouse's engine and Redpanda Connect each take, as the hub keeps every
// client today.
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
	keyEnv := map[string]string{}
	for _, name := range append([]string{"service"}, staticUsers...) {
		public, err := publicOf(*keyDir, name)
		if err != nil {
			return err
		}
		keyEnv[name] = public
	}
	issuer, err := publicOf(*keyDir, "issuer")
	if err != nil {
		return err
	}
	xkey, err := readPair(filepath.Join(*keyDir, "xkey.seed"))
	if err != nil {
		return err
	}
	xkeyPublic, _ := xkey.PublicKey()
	user := func(name string, publish, subscribe []string) string {
		return fmt.Sprintf("{ nkey: %q, permissions: { publish: { allow: %s }, subscribe: { allow: %s } } }", keyEnv[name], quoted(publish), quoted(subscribe))
	}
	services := slices.Concat([]string{"$JS.API.>", "$JS.ACK.>", "$JS.FC.>", "$KV.>"}, streamSubjects(), []string{"notifications.ci.>"})
	var exports, envoyImports, chImports []string
	for _, service := range services {
		responses := ""
		if service == "$JS.API.>" {
			responses = ", response_type: stream"
		}
		exports = append(exports, fmt.Sprintf("{ service: %q%s }", service, responses))
		envoyImports = append(envoyImports, fmt.Sprintf("{ service: { account: %q, subject: %q } }", jetStreamAccount, service))
	}
	for _, stream := range []string{"_INBOX.>", "_INBOX_envoy.>"} {
		exports = append(exports, fmt.Sprintf("{ stream: %q }", stream))
		envoyImports = append(envoyImports, fmt.Sprintf("{ stream: { account: %q, subject: %q } }", jetStreamAccount, stream))
	}
	for _, subject := range clickHouseImports() {
		chImports = append(chImports, fmt.Sprintf("{ service: { account: %q, subject: %q } }", jetStreamAccount, subject))
	}
	control := natsgrant.ClickHouse()
	envoyUsers := []string{
		user("service", []string{"$SYS._INBOX.>"}, []string{"$SYS.REQ.USER.AUTH"}),
		user("admin", []string{">"}, []string{">"}),
		user("other", []string{"notifications.>", "$JS.API.>", "$JS.ACK.>", "_INBOX.>"}, []string{"_INBOX.>"}),
		user("control", control.Publish, control.Subscribe),
	}
	authUsers := []string{}
	for _, name := range append([]string{"service"}, staticUsers...) {
		authUsers = append(authUsers, fmt.Sprintf("%q", keyEnv[name]))
	}
	for n := 1; n <= *servers; n++ {
		var routes []string
		for other := 1; other <= *servers; other++ {
			if other != n {
				routes = append(routes, fmt.Sprintf("nats://127.0.0.1:%d", *clusterPort+other-1))
			}
		}
		conf := fmt.Sprintf(`server_name: n%[1]d
listen: 127.0.0.1:%[2]d
http: 127.0.0.1:%[3]d
debug: true
trace: true
logfile: %[4]q
jetstream { store_dir: %[5]q }
cluster {
  name: rig
  listen: 127.0.0.1:%[6]d
  routes: %[7]s
}
accounts {
  %[8]q {
    jetstream: enabled
    exports: [
      %[9]s
    ]
  }
  %[10]q {
    users: [
      %[11]s
    ]
    imports: [
      %[12]s
    ]
  }
  %[13]q {
    users: [
      %[14]s
    ]
    imports: [
      %[15]s
    ]
  }
}
authorization {
  timeout: 2
  auth_callout {
    issuer: %[16]q
    account: %[10]q
    auth_users: [ %[17]s ]
    xkey: %[18]q
  }
}
`, n, *clientPort+n-1, *monitorPort+n-1, filepath.Join(*dir, fmt.Sprintf("n%d.log", n)), filepath.Join(*dir, fmt.Sprintf("n%d", n)),
			*clusterPort+n-1, quoted(routes), jetStreamAccount, strings.Join(exports, "\n      "), clientsAccount,
			strings.Join(envoyUsers, "\n      "), strings.Join(envoyImports, "\n      "), natsgrant.ClickHouseAccount,
			user("peer", []string{"_INBOX.>"}, []string{"_INBOX.>"}), strings.Join(chImports, "\n      "),
			issuer, strings.Join(authUsers, ", "), xkeyPublic)
		if err := os.WriteFile(filepath.Join(*dir, fmt.Sprintf("n%d.conf", n)), []byte(conf), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// streamSubjects is every subject the rig's notification stream carries: the stream's own
// (bus.StreamCarriedSubjects), and the listener's record of a refused message's end, which
// ClickHouse's durable filters once the stream carries it.
func streamSubjects() []string {
	return append(bus.StreamCarriedSubjects(), "notifications.envoy.refused_message_end.>")
}

// writeGlobalConfig writes global.conf into dir: one server with JetStream and every user in $G,
// by name and password: rigadmin with every subject; chprefix and chinbox, each with ClickHouse's
// pulls of its two durables in this server (clickhouse-notifications for ClickHouse's engine and
// rp-reader for Redpanda Connect), chprefix subscribing only its own inbox prefix,
// _INBOX_clickhouse.>, and chinbox every reply inbox, _INBOX.>; and other, which publishes and
// subscribes replies.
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
		return fmt.Sprintf("{ user: %q, password: %q, permissions: { publish: { allow: %s }, subscribe: { allow: %s } } }", name, passwords[name], quoted(publish), quoted(subscribe))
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

// authFlags are the ways a subcommand's connection presents itself: a credentials file, an nkey
// seed file, or a user and password.
type authFlags struct {
	credsFile, seedFile, user, password string
}

func (a *authFlags) register(flags *flag.FlagSet, prefix string) {
	flags.StringVar(&a.credsFile, prefix+"creds", "", "a credentials file")
	flags.StringVar(&a.seedFile, prefix+"seed", "", "an nkey seed file")
	flags.StringVar(&a.user, prefix+"user", "", "a user name")
	flags.StringVar(&a.password, prefix+"password", "", "the user's password")
}

// connect connects to urls as a, named name, reconnecting for as long as it runs. Every
// asynchronous error goes to errs, when it is not nil.
func (a authFlags) connect(urls, name string, errs chan<- error) (*nats.Conn, error) {
	options := []nats.Option{nats.Name(name), nats.MaxReconnects(-1), nats.ReconnectWait(200 * time.Millisecond), nats.Timeout(5 * time.Second)}
	switch {
	case a.credsFile != "":
		options = append(options, nats.UserCredentials(a.credsFile))
	case a.seedFile != "":
		option, err := nats.NkeyOptionFromSeed(a.seedFile)
		if err != nil {
			return nil, err
		}
		options = append(options, option)
	case a.user != "":
		options = append(options, nats.UserInfo(a.user, a.password))
	default:
		return nil, errors.New("no credential: give a credentials file, a seed file, or a user and password")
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

// durableConfig is the pull durable named durable over filters, as ClickHouse's durable is
// declared (bus.ClickHouseDurableConfig) but for its name and filters.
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

// setup creates the notification stream over streamSubjects and, unless -global, the CI stream over
// notifications.ci.>, each at -replicas copies, then ClickHouse's durable of each with every filter
// of bus.ClickHouseFilters, the second identity's durable over the whole notification stream, and
// on the global server Redpanda Connect's durable rp-reader with ClickHouse's filters.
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
	nc, err := auth.connect(*urls, "rig-setup", nil)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		return err
	}
	streams := []nats.StreamConfig{{Name: bus.Stream, Subjects: streamSubjects(), Storage: nats.FileStorage, Replicas: *replicas, MaxAge: 72 * time.Hour, Discard: nats.DiscardNew, Duplicates: 2 * time.Minute}}
	durables := []struct {
		stream string
		cfg    *nats.ConsumerConfig
	}{{bus.Stream, durableConfig(bus.ClickHouseDurable, bus.ClickHouseFilters())}}
	if *global {
		durables = append(durables, struct {
			stream string
			cfg    *nats.ConsumerConfig
		}{bus.Stream, durableConfig("rp-reader", []string{bus.DispatchTopicPrefix + ">"})})
	} else {
		streams = append(streams, nats.StreamConfig{Name: natsgrant.CIEventsStream, Subjects: []string{"notifications.ci.>"}, Storage: nats.FileStorage, Replicas: *replicas, MaxAge: 72 * time.Hour, Discard: nats.DiscardOld, Duplicates: 2 * time.Minute})
		durables = append(durables,
			struct {
				stream string
				cfg    *nats.ConsumerConfig
			}{natsgrant.CIEventsStream, durableConfig(natsgrant.ClickHouseCIDurable, []string{"notifications.ci.>"})},
			struct {
				stream string
				cfg    *nats.ConsumerConfig
			}{bus.Stream, &nats.ConsumerConfig{Durable: otherDurable, AckPolicy: nats.AckExplicitPolicy, DeliverPolicy: nats.DeliverAllPolicy}})
	}
	for i := range streams {
		if _, err := js.AddStream(&streams[i]); err != nil {
			return fmt.Errorf("create stream %s: %w", streams[i].Name, err)
		}
		fmt.Printf("setup: stream %s, %d copies, subjects %v\n", streams[i].Name, streams[i].Replicas, streams[i].Subjects)
	}
	for _, durable := range durables {
		info, err := js.AddConsumer(durable.stream, durable.cfg)
		if err != nil {
			return fmt.Errorf("create durable %s on %s: %w", durable.cfg.Durable, durable.stream, err)
		}
		fmt.Printf("setup: durable %s on %s, filters %v%v\n", info.Name, durable.stream, info.Config.FilterSubjects, info.Config.FilterSubject)
	}
	return nil
}

// publishSubjects are the subjects publish cycles through, each with whether ClickHouse's durables
// read it: one of each filter of ClickHouse's notification durable, CI's subject, and an agent's
// delivery copy, which no durable of ClickHouse's reads.
var publishSubjects = []struct {
	subject string
	read    bool
}{
	{"notifications.dispatch.issue.RIG.RIG-1.updated", true},
	{"notifications.legion.rig.state", true},
	{"notifications.legion.rig.worker", true},
	{"notifications.github.pull_request.rig", true},
	{"notifications.envoy.refused_message_end.ses_rig", true},
	{"notifications.ci.workflow_job.rig", true},
	{"notifications.agent.rig.ses_rig", false},
}

// publish publishes one message every -every to each subject of publishSubjects in turn, with a
// message id (Nats-Msg-Id) the stream drops a repeat of, until -for has passed or a signal stops
// it, and writes a line to -out for each message a stream acknowledged: its id, its subject,
// whether ClickHouse reads it, and the stream and sequence that stored it. A publish the stream did
// not acknowledge, during a member's restart, is sent again with the same id until it is, for at
// most a minute, so each id is stored once. -global publishes only the notification stream's
// subjects.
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
		subjectsUsed = slices.DeleteFunc(slices.Clone(publishSubjects), func(s struct {
			subject string
			read    bool
		}) bool {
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

// nonce is step (3): the subscriber subscribes a subject under _INBOX., the peer, a client of the
// subscriber's own account, publishes one nonce on it, and the foreign client, a client of another
// account, publishes a different nonce on the identical subject. It prints how many of each the
// subscriber received within -wait, and the verdict of the isolation assertion: it holds when the
// subscriber received its own nonce and no copy of the foreign one.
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

// pull is step (4): as the identity given, it asks -durable of -stream for up to -batch messages,
// waits -wait for them, gives each back (-NAK) so the durable's reader gets it again, and prints
// how many it drew and every asynchronous error the server sent the connection, a permissions
// violation among them.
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

// traceLine is one nats-server trace line of a client's protocol: its connection id, and what the
// client sent.
var traceLine = regexp.MustCompile(`- cid:(\d+) - .*<<- \[(CONNECT|PUB|HPUB|SUB) ([^\]]*)\]`)

// normalized is subject with the parts that differ between connections and messages written as a
// wildcard: a reply inbox and an acknowledgement's tokens past its stream and durable.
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

// subjects reads the servers' trace logs and prints every subject ClickHouse's own connections
// published or subscribed, each once, normalized: a connection is ClickHouse's when its CONNECT
// names the C client (libnats, "lang":"C") and carries a user JWT. A connection's id is the
// server's own, so each log is read apart.
func subjects(args []string) error {
	flags := flag.NewFlagSet("subjects", flag.ContinueOnError)
	if err := flags.Parse(args); err != nil {
		return err
	}
	published, subscribed := map[string]bool{}, map[string]bool{}
	connections := 0
	for _, path := range flags.Args() {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		clickHouse := map[string]bool{}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 1<<20), 1<<24)
		for scanner.Scan() {
			match := traceLine.FindStringSubmatch(scanner.Text())
			if match == nil {
				continue
			}
			cid, verb, rest := match[1], match[2], match[3]
			if verb == "CONNECT" {
				if strings.Contains(rest, `"lang":"C"`) && strings.Contains(rest, `"jwt":`) {
					clickHouse[cid] = true
					connections++
				}
				continue
			}
			if !clickHouse[cid] {
				continue
			}
			fields := strings.Fields(rest)
			if len(fields) == 0 {
				continue
			}
			if verb == "SUB" {
				subscribed[normalized(fields[0])] = true
			} else {
				published[normalized(fields[0])] = true
			}
		}
		file.Close()
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	if connections == 0 {
		fmt.Println("subjects: UNKNOWN: no ClickHouse connection found in the trace logs")
		return nil
	}
	fmt.Printf("subjects: %d ClickHouse connections\n", connections)
	for _, subject := range slices.Sorted(maps.Keys(published)) {
		fmt.Printf("subjects: PUB %s\n", subject)
	}
	for _, subject := range slices.Sorted(maps.Keys(subscribed)) {
		fmt.Printf("subjects: SUB %s\n", subject)
	}
	return nil
}

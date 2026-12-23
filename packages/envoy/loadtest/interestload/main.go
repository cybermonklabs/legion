// Command interestload measures what each retention costs the notification stream's publishers
// while session consumers are deleted, on a stream shaped like production's: a durable over every
// subject but CI copies (the retention durable's shape) and a CI reader that acknowledges every CI
// copy. It measures each retention of -retentions on the same servers, each on a stream of its
// own, so a server build's interest retention can be held to limits retention's publish rate.
//
// With -servers it measures the running cluster those client URLs name, such as a cluster of the
// server build under test, and -monitors names the same servers' monitoring URLs; without, it runs
// three servers of the nats-server module it is built with, in a cluster in this process. Before it
// measures, it names the build: for a running cluster, each server's name, version and git commit
// from its /varz, since the git commit identifies a build whose fork keeps upstream's version
// string, and it refuses to measure when the server it connects to, or any server that holds a copy
// of the measured stream (its leader and each replica), is not among those /varz names, so the
// builds it prints are the builds it measures; for the servers in this process, the nats-server
// module and version it is built with (their /varz would give this program's own git commit, which
// nats-server takes from the binary's build information). The servers in this process listen at a
// loopback address of their own (testloopback.LoopbackIP). It keeps three copies of the stream as
// production does, fills it with -stored messages of -payload bytes, and makes
// -consumers session-like consumers, each over one subject of its own. Each session consumer's ack
// floor lies -lag messages behind the stream's last message, drawn log-uniformly between 100 and
// -stored (so about 0.68 of them lie within the 100,000 messages a nats-server checks under the
// stream's write lock on a consumer delete of an interest stream, in the cleanupNoInterestMessages
// of its server/consumer.go). The first -active of them receive one publish in ten and acknowledge
// each one they get. For each rate of -rates it then publishes at that rate for -for, one in ten a
// CI copy and one in ten to an active session, while it deletes an idle session consumer every
// -delete-every and makes it again at the stream's end, as a session stop and a new session do. It
// prints, for each retention and rate, the publishes made, the publish acknowledgement times, the
// session acknowledgement times, the delete times, and the slowest deletes with their lag.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testport/testloopback"
)

const stream = "LOAD"

type settings struct {
	stored, consumers, active, payload int
	rates                              []float64
	length, deleteEvery                time.Duration
	seed                               uint64
}

func main() {
	var s settings
	var rates, retentions, servers, monitors string
	flag.IntVar(&s.stored, "stored", 2_500_000, "messages stored before the measurement")
	flag.IntVar(&s.consumers, "consumers", 873, "session-like consumers, each over one subject of its own")
	flag.IntVar(&s.active, "active", 50, "session consumers that receive publishes and acknowledge them")
	flag.IntVar(&s.payload, "payload", 512, "bytes of each message")
	flag.StringVar(&rates, "rates", "11.8,70.9", "publishes a second, one measurement each")
	flag.StringVar(&retentions, "retentions", "interest,limits", "the retentions measured, each on a stream of its own: interest, limits")
	flag.StringVar(&servers, "servers", "", "comma-separated client URLs of a running cluster to measure; empty runs three servers in this process")
	flag.StringVar(&monitors, "monitors", "", "with -servers, the comma-separated monitoring URLs (http://host:8222) of the same servers, whose /varz names each build")
	flag.DurationVar(&s.length, "for", 2*time.Minute, "how long each rate is measured")
	flag.DurationVar(&s.deleteEvery, "delete-every", 3100*time.Millisecond, "how often an idle session consumer is deleted and made again")
	flag.Uint64Var(&s.seed, "seed", 1, "the seed of the lags and the subjects")
	flag.Parse()
	for _, r := range strings.Split(rates, ",") {
		rate, err := strconv.ParseFloat(r, 64)
		if err != nil || rate <= 0 {
			fail("rate %q: %v", r, err)
		}
		s.rates = append(s.rates, rate)
	}
	var policies []nats.RetentionPolicy
	for _, name := range strings.Split(retentions, ",") {
		switch name {
		case "interest":
			policies = append(policies, nats.InterestPolicy)
		case "limits":
			policies = append(policies, nats.LimitsPolicy)
		default:
			fail("retention %q: want interest or limits", name)
		}
	}
	urls := strings.Split(servers, ",")
	var builds []build
	if servers == "" {
		root, err := os.MkdirTemp("", "interest-load-")
		if err != nil {
			fail("store: %v", err)
		}
		defer os.RemoveAll(root)
		var started []*natsserver.Server
		started, urls = startCluster(3, root)
		defer func() {
			for _, server := range started {
				server.Shutdown()
			}
		}()
		printModule()
	} else {
		if monitors == "" {
			fail("-servers needs -monitors: the git commit in each server's /varz is what identifies the build measured")
		}
		for _, monitor := range strings.Split(monitors, ",") {
			b, err := readBuild(monitor)
			if err != nil {
				fail("%v", err)
			}
			builds = append(builds, b)
			fmt.Println(b)
		}
	}
	nc, err := nats.Connect(strings.Join(urls, ","), nats.MaxReconnects(-1))
	if err != nil {
		fail("connect: %v", err)
	}
	defer nc.Close()
	if servers != "" {
		if err := measuredAmong(nc.ConnectedServerName(), builds); err != nil {
			fail("%v", err)
		}
	}
	fmt.Printf("measuring nats-server %s at %s\n", nc.ConnectedServerVersion(), nc.ConnectedUrlRedacted())
	js, err := nc.JetStream(nats.MaxWait(time.Minute), nats.PublishAsyncMaxPending(4000))
	if err != nil {
		fail("jetstream: %v", err)
	}
	for _, retention := range policies {
		measure(js, s, retention, builds)
	}
}

// measure makes the stream at retention, fills it, makes the session consumers, runs each rate,
// and deletes the stream. With builds, the /varz of a running cluster, it first refuses a stream
// whose leader or any replica is a server builds does not name.
func measure(js nats.JetStreamContext, s settings, retention nats.RetentionPolicy, builds []build) {
	cfg := &nats.StreamConfig{Name: stream, Subjects: []string{"load.>"}, MaxAge: 72 * time.Hour, Replicas: 3, Retention: retention}
	retry("create the stream", func() error { _, err := js.AddStream(cfg); return err })
	if builds != nil {
		info, err := placed(js, stream, cfg.Replicas, time.Minute)
		if err != nil {
			fail("%v", err)
		}
		if err := placedAmong(info, builds); err != nil {
			fail("%v", err)
		}
	}
	// The CI reader and the retention durable's shape exist before any message, so interest
	// retention stores what they cover.
	add(js, &nats.ConsumerConfig{Durable: "ci-reader", FilterSubject: "load.github.ci.>", AckPolicy: nats.AckExplicitPolicy})
	add(js, &nats.ConsumerConfig{Durable: "keep", FilterSubjects: []string{"load.other.>", "load.agent.>"}, AckPolicy: nats.AckExplicitPolicy, MaxDeliver: -1})
	began := time.Now()
	body := make([]byte, s.payload)
	for i := range s.stored {
		if _, err := js.PublishAsync("load.other."+strconv.Itoa(i%64), body); err != nil {
			fail("store %d: %v", i, err)
		}
		if i%4000 == 3999 {
			select {
			case <-js.PublishAsyncComplete():
			case <-time.After(5 * time.Minute):
				fail("store: no acknowledgement in 5 minutes at %d", i)
			}
		}
	}
	<-js.PublishAsyncComplete()
	info, err := js.StreamInfo(stream)
	if err != nil {
		fail("stream info: %v", err)
	}
	fmt.Printf("%s: stored %d messages (%d bytes) in %s\n", retention, info.State.Msgs, info.State.Bytes, time.Since(began).Round(time.Second))

	rng := rand.New(rand.NewPCG(s.seed, 0))
	last := info.State.LastSeq
	floors := make([]uint64, s.consumers)
	inside := 0
	began = time.Now()
	for i := range s.consumers {
		lag := uint64(10)
		if i >= s.active {
			lag = uint64(math.Exp(rng.Float64()*(math.Log(float64(s.stored))-math.Log(100)) + math.Log(100)))
		}
		lag = min(lag, last-1)
		if lag < 100_000 {
			inside++
		}
		floors[i] = last - lag
		add(js, session(i, floors[i]+1))
	}
	fmt.Printf("%s: made %d session consumers in %s; %d with an ack floor within 100,000 messages of the end\n",
		retention, s.consumers, time.Since(began).Round(time.Second), inside)

	for _, rate := range s.rates {
		run(js, retention, rate, s, floors, rng)
	}
	if err := js.DeleteStream(stream); err != nil {
		fmt.Fprintf(os.Stderr, "delete the stream: %v\n", err)
	}
}

// session is session consumer i, its ack floor at start-1.
func session(i int, start uint64) *nats.ConsumerConfig {
	return &nats.ConsumerConfig{
		Durable: "s-" + strconv.Itoa(i), FilterSubject: "load.agent." + strconv.Itoa(i),
		AckPolicy: nats.AckExplicitPolicy, DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: start,
	}
}

type deleted struct {
	lag  uint64
	took time.Duration
}

type samples struct {
	mu      sync.Mutex
	acks    []time.Duration
	deletes []deleted
}

func run(js nats.JetStreamContext, retention nats.RetentionPolicy, rate float64, s settings, floors []uint64, rng *rand.Rand) {
	ctx, cancel := context.WithTimeout(context.Background(), s.length)
	defer cancel()
	// The delete loop draws from a source of its own: a rand.Rand is not safe for two goroutines.
	pick := rand.New(rand.NewPCG(s.seed, uint64(rate*10)))
	var got samples
	var wg sync.WaitGroup
	pull := func(durable, subject string) {
		sub, err := js.PullSubscribe(subject, durable, nats.Bind(stream, durable))
		if err != nil {
			fail("bind %s: %v", durable, err)
		}
		defer sub.Unsubscribe()
		for ctx.Err() == nil {
			msgs, err := sub.Fetch(16, nats.MaxWait(time.Second))
			if err != nil && !errors.Is(err, nats.ErrTimeout) && !errors.Is(err, context.DeadlineExceeded) {
				continue
			}
			for _, m := range msgs {
				start := time.Now()
				if err := m.AckSync(nats.Context(ctx)); err == nil {
					got.mu.Lock()
					got.acks = append(got.acks, time.Since(start))
					got.mu.Unlock()
				}
			}
		}
	}
	for i := range s.active {
		wg.Go(func() { pull("s-"+strconv.Itoa(i), "load.agent."+strconv.Itoa(i)) })
	}
	wg.Go(func() { pull("ci-reader", "load.github.ci.>") })
	wg.Go(func() {
		// -delete-every 0 deletes nothing: the control that tells a delete's stall from the cost
		// of the publishes and acknowledgements alone.
		if s.deleteEvery <= 0 {
			return
		}
		tick := time.NewTicker(s.deleteEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			info, err := js.StreamInfo(stream)
			if err != nil {
				continue
			}
			i := s.active + pick.IntN(len(floors)-s.active)
			lag := info.State.LastSeq - floors[i]
			start := time.Now()
			if err := js.DeleteConsumer(stream, "s-"+strconv.Itoa(i)); err != nil {
				fmt.Fprintf(os.Stderr, "delete s-%d: %v\n", i, err)
				continue
			}
			took := time.Since(start)
			got.mu.Lock()
			got.deletes = append(got.deletes, deleted{lag: lag, took: took})
			got.mu.Unlock()
			floors[i] = info.State.LastSeq
			add(js, session(i, floors[i]+1))
		}
	})
	body := make([]byte, s.payload)
	var publishes []time.Duration
	tick := time.NewTicker(time.Duration(float64(time.Second) / rate))
	defer tick.Stop()
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
		if ctx.Err() != nil {
			break
		}
		msg := nats.NewMsg("load.other." + strconv.Itoa(n%64))
		switch n % 10 {
		case 0:
			msg.Subject = "load.agent." + strconv.Itoa(rng.IntN(s.active))
		case 1:
			msg.Subject = "load.github.ci." + strconv.Itoa(n%16)
		}
		msg.Data = body
		start := time.Now()
		if _, err := js.PublishMsg(msg); err != nil {
			fail("publish %d: %v", n, err)
		}
		publishes = append(publishes, time.Since(start))
	}
	wg.Wait()
	got.mu.Lock()
	defer got.mu.Unlock()
	took := make([]time.Duration, len(got.deletes))
	for i, d := range got.deletes {
		took[i] = d.took
	}
	fmt.Printf("%s at %.1f/s for %s: %d publishes (%.1f/s), publish ack p50 %s p99 %s max %s; %d session acks, p50 %s p99 %s max %s; %d deletes, p50 %s p99 %s max %s\n",
		retention, rate, s.length, len(publishes), float64(len(publishes))/s.length.Seconds(),
		quantile(publishes, 0.5), quantile(publishes, 0.99), quantile(publishes, 1),
		len(got.acks), quantile(got.acks, 0.5), quantile(got.acks, 0.99), quantile(got.acks, 1),
		len(got.deletes), quantile(took, 0.5), quantile(took, 0.99), quantile(took, 1))
	slices.SortFunc(got.deletes, func(a, b deleted) int { return int(b.took - a.took) })
	for _, d := range got.deletes[:min(5, len(got.deletes))] {
		fmt.Printf("  %s at %.1f/s: a delete %d messages behind the end took %s\n", retention, rate, d.lag, d.took.Round(time.Millisecond))
	}
}

// startCluster starts n servers of one cluster in this process, each with its JetStream store
// under root, at a loopback address of their own (testloopback.LoopbackIP), and returns them with their
// client URLs once the cluster answers.
func startCluster(n int, root string) ([]*natsserver.Server, []string) {
	host := testloopback.LoopbackIP().String()
	ports := make([]int, n)
	var holds []net.Listener
	for i := range n {
		l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			fail("port: %v", err)
		}
		holds = append(holds, l)
		ports[i] = l.Addr().(*net.TCPAddr).Port
	}
	var routes []*url.URL
	for _, p := range ports {
		routes = append(routes, &url.URL{Scheme: "nats", Host: net.JoinHostPort(host, strconv.Itoa(p))})
	}
	for _, l := range holds {
		_ = l.Close()
	}
	var servers []*natsserver.Server
	var urls []string
	for i := range n {
		opts := &natsserver.Options{
			ServerName: "load-" + strconv.Itoa(i), Host: host, Port: natsserver.RANDOM_PORT,
			JetStream: true, StoreDir: filepath.Join(root, strconv.Itoa(i)),
			JetStreamMaxMemory: 1 << 30, JetStreamMaxStore: 64 << 30,
			Cluster: natsserver.ClusterOpts{Name: "load", Host: host, Port: ports[i]},
			Routes:  routes, NoLog: true, NoSigs: true,
		}
		server, err := natsserver.NewServer(opts)
		if err != nil {
			fail("server %d: %v", i, err)
		}
		go server.Start()
		servers = append(servers, server)
	}
	for i, server := range servers {
		if !server.ReadyForConnections(time.Minute) {
			fail("server %d is not ready", i)
		}
		urls = append(urls, server.ClientURL())
	}
	return servers, urls
}

// printModule prints the nats-server module, and any replacement of it, that this program's
// in-process servers run.
func printModule() {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		fail("this program has no build information to name its nats-server module")
	}
	for _, dep := range info.Deps {
		if dep.Path != "github.com/nats-io/nats-server/v2" {
			continue
		}
		module := dep.Path + " " + dep.Version
		if dep.Replace != nil {
			module += " => " + dep.Replace.Path + " " + dep.Replace.Version
		}
		fmt.Printf("servers in this process: %s, nats-server %s\n", module, natsserver.VERSION)
		return
	}
	fail("this program's build information names no github.com/nats-io/nats-server/v2 module")
}

// build is what a server's /varz says of it.
type build struct {
	Monitor   string `json:"-"`
	Name      string `json:"server_name"`
	Version   string `json:"version"`
	GitCommit string `json:"git_commit"`
}

// String is the line the program prints for b. nats-server's git commit is the release's
// `-X github.com/nats-io/nats-server/v2/server.gitCommit=…` link flag (server/const.go:38-39,
// .goreleaser.yml:20 in v2.15.4), or the vcs.revision of the binary's build information, which
// overrides the flag when present (server/const.go:55-63). An empty one means the binary had
// neither, and the line says so.
func (b build) String() string {
	commit := b.GitCommit
	if commit == "" {
		commit = "none (the binary had neither a -X server.gitCommit link flag nor a vcs.revision in its build information)"
	}
	return fmt.Sprintf("server %s at %s: nats-server %s, git commit %s", b.Name, b.Monitor, b.Version, commit)
}

// readBuild reads monitor's /varz.
func readBuild(monitor string) (build, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(monitor, "/")+"/varz", nil)
	if err != nil {
		return build{}, fmt.Errorf("varz %s: %w", monitor, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return build{}, fmt.Errorf("varz %s: %w", monitor, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return build{}, fmt.Errorf("varz %s: %s", monitor, response.Status)
	}
	b := build{Monitor: monitor}
	if err := json.NewDecoder(response.Body).Decode(&b); err != nil {
		return build{}, fmt.Errorf("varz %s: %w", monitor, err)
	}
	return b, nil
}

// measuredAmong refuses a measurement whose connected server, by its name, is none of the servers
// whose /varz the program read: then the builds it printed describe other servers than the one it
// measures.
func measuredAmong(connected string, builds []build) error {
	names := make([]string, 0, len(builds))
	for _, b := range builds {
		if b.Name == connected {
			return nil
		}
		names = append(names, b.Name)
	}
	return fmt.Errorf("the server this program connected to, %q, is none of the servers -monitors names (%s): the builds printed above are not the build it would measure", connected, strings.Join(names, ", "))
}

// placed waits until the stream named name has its copies placed (hasCopies), and returns its
// information, or an error after within.
func placed(js nats.JetStreamContext, name string, replicas int, within time.Duration) (*nats.StreamInfo, error) {
	until := time.Now().Add(within)
	for {
		info, err := js.StreamInfo(name)
		if err == nil && hasCopies(info, replicas) {
			return info, nil
		}
		if time.Now().After(until) {
			return nil, fmt.Errorf("stream %s has no leader and %d replicas after %s: %v (last read %+v)", name, replicas-1, within, err, info)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// hasCopies reports whether info names the stream's leader and replicas-1 replicas.
func hasCopies(info *nats.StreamInfo, replicas int) bool {
	return info != nil && info.Cluster != nil && info.Cluster.Leader != "" && len(info.Cluster.Replicas) == replicas-1
}

// placedAmong refuses a measurement whose stream has its leader or a replica on a server, by its
// name, that none of builds names: those servers' builds were not printed, so the measurement could
// run partly on a build the program did not name.
func placedAmong(info *nats.StreamInfo, builds []build) error {
	if info.Cluster == nil {
		return fmt.Errorf("stream %s reports no cluster placement, so its servers cannot be held to the builds printed above", info.Config.Name)
	}
	named := make(map[string]bool, len(builds))
	names := make([]string, 0, len(builds))
	for _, b := range builds {
		named[b.Name] = true
		names = append(names, b.Name)
	}
	holders := []string{info.Cluster.Leader}
	for _, replica := range info.Cluster.Replicas {
		holders = append(holders, replica.Name)
	}
	var outside []string
	for _, holder := range holders {
		if !named[holder] {
			outside = append(outside, holder)
		}
	}
	if len(outside) > 0 {
		return fmt.Errorf("stream %s has copies on %s, which -monitors does not name (%s): the builds printed above are not every build the measurement runs on",
			info.Config.Name, strings.Join(outside, ", "), strings.Join(names, ", "))
	}
	return nil
}

func add(js nats.JetStreamContext, cfg *nats.ConsumerConfig) {
	retry("create "+cfg.Durable, func() error { _, err := js.AddConsumer(stream, cfg); return err })
}

// retry calls f until it succeeds, for at most two minutes: a new cluster elects its leaders first.
func retry(what string, f func() error) {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		err := f()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			fail("%s: %v", what, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func quantile(values []time.Duration, q float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return sorted[min(len(sorted)-1, int(q*float64(len(sorted)-1)+0.5))].Round(time.Microsecond)
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

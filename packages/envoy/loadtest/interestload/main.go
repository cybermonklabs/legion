package main

import (
	"context"
	"encoding/json"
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
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testport"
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
	var policies []jetstream.RetentionPolicy
	for _, name := range strings.Split(retentions, ",") {
		switch name {
		case "interest":
			policies = append(policies, jetstream.InterestPolicy)
		case "limits":
			policies = append(policies, jetstream.LimitsPolicy)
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
	js, err := jetstream.New(nc, jetstream.WithDefaultTimeout(time.Minute), jetstream.WithPublishAsyncMaxPending(4000))
	if err != nil {
		fail("jetstream: %v", err)
	}
	for _, retention := range policies {
		measure(js, s, retention, builds)
	}
}

func measure(js jetstream.JetStream, s settings, retention jetstream.RetentionPolicy, builds []build) {
	ctx := context.Background()
	cfg := jetstream.StreamConfig{Name: stream, Subjects: []string{"load.>"}, MaxAge: 72 * time.Hour, Replicas: 3, Retention: retention}
	retry("create the stream", func() error { _, err := js.CreateStream(ctx, cfg); return err })
	if builds != nil {
		info, err := placed(js, stream, cfg.Replicas, time.Minute)
		if err != nil {
			fail("%v", err)
		}
		if err := placedAmong(info, builds); err != nil {
			fail("%v", err)
		}
	}
	add(js, jetstream.ConsumerConfig{Durable: "ci-reader", FilterSubject: "load.github.ci.>", AckPolicy: jetstream.AckExplicitPolicy})
	add(js, jetstream.ConsumerConfig{Durable: "keep", FilterSubjects: []string{"load.other.>", "load.agent.>"}, AckPolicy: jetstream.AckExplicitPolicy, MaxDeliver: -1})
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
	info, err := streamInfo(ctx, js, stream)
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
	if err := js.DeleteStream(ctx, stream); err != nil {
		fmt.Fprintf(os.Stderr, "delete the stream: %v\n", err)
	}
}

func session(i int, start uint64) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable: "s-" + strconv.Itoa(i), FilterSubject: "load.agent." + strconv.Itoa(i),
		AckPolicy: jetstream.AckExplicitPolicy, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: start,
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

func run(js jetstream.JetStream, retention jetstream.RetentionPolicy, rate float64, s settings, floors []uint64, rng *rand.Rand) {
	ctx, cancel := context.WithTimeout(context.Background(), s.length)
	defer cancel()
	pick := rand.New(rand.NewPCG(s.seed, uint64(rate*10)))
	var got samples
	var wg sync.WaitGroup
	pull := func(durable string) {
		consumer, err := js.Consumer(ctx, stream, durable)
		if err != nil {
			fail("bind %s: %v", durable, err)
		}
		for ctx.Err() == nil {
			batch, err := consumer.Fetch(16, jetstream.FetchMaxWait(time.Second))
			if err != nil {
				continue
			}
			for m := range batch.Messages() {
				start := time.Now()
				if err := m.DoubleAck(ctx); err == nil {
					got.mu.Lock()
					got.acks = append(got.acks, time.Since(start))
					got.mu.Unlock()
				}
			}
		}
	}
	for i := range s.active {
		wg.Go(func() { pull("s-" + strconv.Itoa(i)) })
	}
	wg.Go(func() { pull("ci-reader") })
	wg.Go(func() {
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
			info, err := streamInfo(context.Background(), js, stream)
			if err != nil {
				continue
			}
			i := s.active + pick.IntN(len(floors)-s.active)
			lag := info.State.LastSeq - floors[i]
			start := time.Now()
			if err := js.DeleteConsumer(context.Background(), stream, "s-"+strconv.Itoa(i)); err != nil {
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
		if _, err := js.PublishMsg(context.Background(), msg); err != nil {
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

func startCluster(n int, root string) ([]*natsserver.Server, []string) {
	host := testport.LoopbackIP().String()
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

type build struct {
	Monitor   string `json:"-"`
	Name      string `json:"server_name"`
	Version   string `json:"version"`
	GitCommit string `json:"git_commit"`
}

func (b build) String() string {
	commit := b.GitCommit
	if commit == "" {
		commit = "none (the binary had neither a -X server.gitCommit link flag nor a vcs.revision in its build information)"
	}
	return fmt.Sprintf("server %s at %s: nats-server %s, git commit %s", b.Name, b.Monitor, b.Version, commit)
}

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

func streamInfo(ctx context.Context, js jetstream.JetStream, name string) (*jetstream.StreamInfo, error) {
	held, err := js.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return held.CachedInfo(), nil
}

func placed(js jetstream.JetStream, name string, replicas int, within time.Duration) (*jetstream.StreamInfo, error) {
	until := time.Now().Add(within)
	for {
		info, err := streamInfo(context.Background(), js, name)
		if err == nil && hasCopies(info, replicas) {
			return info, nil
		}
		if time.Now().After(until) {
			return nil, fmt.Errorf("stream %s has no leader and %d replicas after %s: %v (last read %+v)", name, replicas-1, within, err, info)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func hasCopies(info *jetstream.StreamInfo, replicas int) bool {
	return info != nil && info.Cluster != nil && info.Cluster.Leader != "" && len(info.Cluster.Replicas) == replicas-1
}

func placedAmong(info *jetstream.StreamInfo, builds []build) error {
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

func add(js jetstream.JetStream, cfg jetstream.ConsumerConfig) {
	retry("create "+cfg.Durable, func() error { _, err := js.CreateOrUpdateConsumer(context.Background(), stream, cfg); return err })
}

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

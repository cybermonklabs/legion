package fanouttest

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// RigConfig is the place of a rig's servers. StoreLimit is how many bytes each of them may store, or 0 for 1 TiB.
type RigConfig struct {
	Members    []string
	Word       string
	Server     string
	Archive    File
	Dir        string
	Held       []string
	StoreLimit int64
}

const (
	members      = 3
	maxFileStore = 1 << 40
)

// Rig is three clustered nats-server processes with the stores fan-out uses, each run by its Member.
type Rig struct {
	URLs, Monitors []string
	About          []MemberAbout
	Here           string
	StoreLimit     int64

	hosts   []string
	word    string
	ofLog   bool
	streams []string
	held    []string
	cluster string
	local   []*http.Server
	own     []*Member
	client  *http.Client
}

// URL is every member's client URL, comma-separated.
func (r *Rig) URL() string { return strings.Join(r.URLs, ",") }

func memberName(i int) string { return fmt.Sprintf("n%d", i+1) }

func (r *Rig) member(i int) string { return ServerName(r.ofLog, i) }

func (r *Rig) stands() []string {
	if r.streams == nil {
		return rigStreams
	}
	return r.streams
}

// OpenRig meets the three Members, whose servers Start then starts.
func OpenRig(ctx context.Context, cfg RigConfig) (*Rig, error) { return openRig(ctx, cfg, false) }

func openRig(ctx context.Context, cfg RigConfig, ofLog bool) (*Rig, error) {
	r := &Rig{hosts: cfg.Members, word: cfg.Word, ofLog: ofLog, held: cfg.Held, StoreLimit: cmp.Or(cfg.StoreLimit, maxFileStore), client: &http.Client{}, About: make([]MemberAbout, members)}
	var err error
	if r.Here, err = machineID(); err != nil {
		return nil, err
	}
	if len(cfg.Members) == 0 {
		r.word = rand.Text()
		for i := range members {
			dir := filepath.Join(cfg.Dir, r.member(i))
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err := errors.Join(err, os.MkdirAll(dir, 0o700)); err != nil {
				return nil, errors.Join(err, r.Stop())
			}
			member := NewMember(MemberConfig{Server: cfg.Server, Archive: cfg.Archive, Host: "127.0.0.1", Word: r.word, Dir: dir})
			server := &http.Server{Handler: member}
			go func() { _ = server.Serve(listener) }()
			r.hosts, r.own, r.local = append(r.hosts, listener.Addr().String()), append(r.own, member), append(r.local, server)
		}
	}
	if len(r.hosts) != members {
		return nil, fmt.Errorf("%d members, want %d", len(r.hosts), members)
	}
	if err := r.askEach(ctx, askAbout, memberAsk{}, func(i int) any { return &r.About[i] }); err != nil {
		return nil, errors.Join(err, r.Stop())
	}
	return r, nil
}

// Apart is whether a server runs on another machine than this process, whose clock can then differ.
func (r *Rig) Apart() bool {
	return slices.ContainsFunc(r.About, func(about MemberAbout) bool { return about.Machine != r.Here })
}

const askWithin = 45 * time.Second

func (r *Rig) ask(ctx context.Context, i int, what string, ask memberAsk, into any) error {
	failed := func(err error) error { return fmt.Errorf("ask the member of %s for %s: %w", r.member(i), what, err) }
	ctx, stop := context.WithTimeout(ctx, askWithin+ask.For)
	defer stop()
	body, err := json.Marshal(ask)
	if err != nil {
		return failed(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+r.hosts[i]+what, bytes.NewReader(body))
	if err != nil {
		return failed(err)
	}
	request.Header.Set(wordHeader, r.word)
	response, err := r.client.Do(request)
	if err != nil {
		return failed(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return failed(errors.New(strings.TrimSpace(string(text))))
	}
	if into == nil {
		_, err = io.Copy(io.Discard, response.Body)
	} else {
		err = json.NewDecoder(response.Body).Decode(into)
	}
	if err != nil {
		return failed(err)
	}
	return nil
}

func (r *Rig) askEach(ctx context.Context, what string, ask memberAsk, into func(i int) any) error {
	return r.askEachOf(ctx, what, func(int) memberAsk { return ask }, into)
}

func (r *Rig) askEachOf(ctx context.Context, what string, of func(i int) memberAsk, into func(i int) any) error {
	errs := make([]error, len(r.hosts))
	var wg sync.WaitGroup
	for i := range r.hosts {
		wg.Go(func() {
			ask, to := of(i), any(nil)
			if into != nil {
				to = into(i)
			}
			if what == askPorts {
				ask.Name = r.member(i)
			}
			ask.Held = slices.Contains(r.held, r.member(i))
			errs[i] = r.ask(ctx, i, what, ask, to)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Slow makes each synced write of the servers that the rig was opened to hold, and each timed write on their
// disks, wait for by before it starts. It is an error where the machine of one cannot make a write wait.
func (r *Rig) Slow(ctx context.Context, by time.Duration) error {
	return r.askEach(ctx, askSlow, memberAsk{Wait: by}, nil)
}

// Start starts three new servers on empty stores and returns once one JetStream meta leader holds the
// other two current. A port taken before a server binds it starts new servers on fresh ports.
func (r *Rig) Start(ctx context.Context) error {
	for range 3 {
		if err := r.launch(ctx); !errors.Is(err, errAddressInUse) {
			return err
		}
	}
	return errors.New("fanouttest: three starts of the rig each lost a port")
}

var errAddressInUse = errors.New("address already in use")

func memberConfig(name, listen, monitor, store string, fileStore int64, cluster, clusterListen string, routes []string) string {
	return fmt.Sprintf(`server_name: %q
listen: %q
http: %q
jetstream {
  store_dir: %q
  max_file_store: %d
  sync_interval: always
}
cluster {
  name: %q
  listen: %q
  no_advertise: true
  routes: [ %s ]
}
`, name, listen, monitor, store, fileStore, cluster, clusterListen, strings.Join(routes, ", "))
}

func (r *Rig) launch(ctx context.Context) error {
	ports := make([]memberPorts, members)
	if err := r.askEach(ctx, askPorts, memberAsk{}, func(i int) any { return &ports[i] }); err != nil {
		return err
	}
	r.URLs, r.Monitors, r.cluster = nil, nil, "fanout-pace-"+rand.Text()
	start := memberAsk{Cluster: r.cluster, MaxFileStore: r.StoreLimit}
	for _, at := range ports {
		r.URLs, r.Monitors = append(r.URLs, "nats://"+at.Client), append(r.Monitors, "http://"+at.Monitor)
		start.Routes = append(start.Routes, at.Cluster)
	}
	if err := r.askEach(ctx, askStart, start, nil); err != nil {
		return err
	}
	for _, ready := range []func(context.Context) error{r.awaitReady, r.awaitRoutes, r.requireSettings, r.awaitPlacement} {
		if err := ready(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (r *Rig) awaitRoutes(ctx context.Context) error {
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	last := "no member answered"
	for {
		lacking, err := r.lackingRoute(ctx, client)
		switch {
		case err == nil && lacking == "":
			return nil
		case err == nil:
			last = lacking
		case ctx.Err() == nil:
			last = err.Error()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the rig's members did not all reach each other: %s: %w", last, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

const systemAccount = "$SYS"

func (r *Rig) lackingRoute(ctx context.Context, client *http.Client) (string, error) {
	for i, monitor := range r.Monitors {
		var about struct {
			Cluster struct {
				Name     string `json:"name"`
				PoolSize int    `json:"pool_size"`
			} `json:"cluster"`
		}
		var has struct {
			Routes []struct {
				RemoteName string `json:"remote_name"`
				Account    string `json:"account"`
			} `json:"routes"`
		}
		if err := errors.Join(readJSON(ctx, client, monitor+"/varz", &about), readJSON(ctx, client, monitor+"/routez", &has)); err != nil {
			return "", fmt.Errorf("read the routes of member %s: %w", r.member(i), err)
		}
		if about.Cluster.Name != r.cluster {
			return "", fmt.Errorf("%s belongs to the cluster %q, not to this rig's %q", r.member(i), about.Cluster.Name, r.cluster)
		}
		for other := range r.Monitors {
			if other == i {
				continue
			}
			name, pool, system := r.member(other), 0, 0
			for _, route := range has.Routes {
				switch {
				case route.RemoteName != name:
				case route.Account == systemAccount:
					system++
				default:
					pool++
				}
			}
			if about.Cluster.PoolSize < 1 || pool < about.Cluster.PoolSize || system < 1 {
				return fmt.Sprintf("%s has %d of %d routes to %s, and %d for the system's account", r.member(i), pool, about.Cluster.PoolSize, name, system), nil
			}
		}
	}
	return "", nil
}

func (r *Rig) requireSettings(ctx context.Context) error {
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	for i, monitor := range r.Monitors {
		var info struct {
			Config struct {
				SyncAlways bool  `json:"sync_always"`
				MaxStore   int64 `json:"max_storage"`
			} `json:"config"`
		}
		if err := readJSON(ctx, client, monitor+"/jsz", &info); err != nil {
			return fmt.Errorf("read the settings of member %s: %w", r.member(i), err)
		}
		if !info.Config.SyncAlways {
			return fmt.Errorf("member %s does not sync each write: every server of the rig needs sync_interval: always", r.member(i))
		}
		if info.Config.MaxStore != r.StoreLimit {
			return fmt.Errorf("member %s may store %d bytes, want %d", r.member(i), info.Config.MaxStore, r.StoreLimit)
		}
	}
	return nil
}

func (r *Rig) awaitPlacement(ctx context.Context) error {
	conn, err := nats.Connect(r.URL(), nats.Name("fanout-pace-rig placement"))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	probe := &nats.StreamConfig{Name: "FANOUT_PACE_PLACEMENT", Subjects: []string{"fanout-pace.placement"}, Storage: nats.FileStorage, Replicas: 3}
	for {
		err := askLeader(ctx, func(ctx context.Context) error {
			_, err := js.AddStream(probe, nats.Context(ctx))
			return err
		})
		if err == nil {
			err = askLeader(ctx, func(ctx context.Context) error { return js.DeleteStream(probe.Name, nats.Context(ctx)) })
		}
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the rig's cluster places no stream of three copies: %w", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (r *Rig) awaitReady(ctx context.Context) error {
	client := &http.Client{Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	last := "no member answered"
	for {
		states, err := r.states(ctx)
		if err != nil {
			return err
		}
		for i, state := range states {
			if state.Ended != "" {
				if strings.Contains(state.Log, errAddressInUse.Error()) {
					return errAddressInUse
				}
				return fmt.Errorf("member %s exited before the cluster was ready (%s): %s", r.member(i), state.Ended, state.Log)
			}
		}
		leader, ok, err := r.metaLeader(client)
		if ok {
			return nil
		}
		if err != nil {
			last = err.Error()
		} else {
			last = leader
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the rig's cluster was not ready: %s: %w", last, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (r *Rig) metaLeader(client *http.Client) (string, bool, error) {
	leader, current := "", 0
	for i, monitor := range r.Monitors {
		var info struct {
			Meta struct {
				Leader   string
				Replicas []struct {
					Current, Offline bool
				}
			} `json:"meta_cluster"`
		}
		response, err := client.Get(monitor + "/jsz")
		if err != nil {
			return "", false, err
		}
		err = json.NewDecoder(response.Body).Decode(&info)
		_ = response.Body.Close()
		if err != nil {
			return "", false, err
		}
		if info.Meta.Leader == "" || (leader != "" && leader != info.Meta.Leader) {
			return fmt.Sprintf("member %s names meta leader %q", r.member(i), info.Meta.Leader), false, nil
		}
		leader = info.Meta.Leader
		if leader == r.member(i) {
			for _, replica := range info.Meta.Replicas {
				if replica.Current && !replica.Offline {
					current++
				}
			}
		}
	}
	return fmt.Sprintf("leader %s holds %d members current", leader, current), current == 2, nil
}

func lastLines(output string, n int) string {
	lines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

func (r *Rig) states(ctx context.Context) ([]memberState, error) {
	states := make([]memberState, len(r.hosts))
	return states, r.askEach(ctx, askState, memberAsk{}, func(i int) any { return &states[i] })
}

// Ended are the servers that ended by themselves, and how.
func (r *Rig) Ended(ctx context.Context) ([]string, error) {
	states, err := r.states(ctx)
	var ended []string
	for i, state := range states {
		if state.Ended != "" {
			ended = append(ended, r.member(i)+": "+state.Ended)
		}
	}
	return ended, err
}

// Cores are the cores that each server can run on.
func (r *Rig) Cores(ctx context.Context) ([]string, error) {
	states, err := r.states(ctx)
	var cores []string
	for _, state := range states {
		cores = append(cores, state.Cores)
	}
	return cores, err
}

// Logs are the logs of the servers that Start started last.
func (r *Rig) Logs(ctx context.Context) ([]string, error) {
	logs := make([]string, len(r.hosts))
	return logs, r.askEach(ctx, askLog, memberAsk{}, func(i int) any { return &logs[i] })
}

// Stop stops each server, and ends the Members of the rig's own.
func (r *Rig) Stop() error {
	err := r.askEach(context.Background(), askStop, memberAsk{}, nil)
	for i, server := range r.local {
		err = errors.Join(err, server.Close(), r.own[i].Stop())
	}
	r.client.CloseIdleConnections()
	return err
}

// LogStream is the configuration of the rig's ENVOY_NOTIFICATIONS: the one that the listener made, with
// the session list subjects added and with no delete and no purge allowed, as fan-out's reader of the
// log requires (logread.CheckSettings).
func LogStream(made nats.StreamConfig) nats.StreamConfig {
	cfg := made
	cfg.Subjects = append(slices.Clone(made.Subjects), native.SessionListPrefix+">")
	cfg.DenyDelete, cfg.DenyPurge = true, true
	return cfg
}

// MailboxStream is the rig's ENVOY_MAILBOXES under identity: the stream that topology declares, of at most maxBytes.
// Beyond them it refuses a copy, as production's does, unless KeepNewestCopies has changed it.
func MailboxStream(maxBytes int64, identity string) nats.StreamConfig {
	stores := topology.Declared()
	cfg := stores[slices.IndexFunc(stores, func(s topology.Store) bool { return s.Name() == native.MailboxStream })].Config()
	cfg.MaxBytes = maxBytes
	cfg.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
	return cfg
}

// FanoutMaxBytes caps the rig's envoy_fanout, as production's.
const FanoutMaxBytes = 1200 << 20

// FanoutBucket is the stream of envoy_fanout under identity: one value for each key, an age on each
// message (a row's Nats-TTL), no roll-up, no delete of a message and a purge allowed (spec-v105's
// "Rows, places and marks"), and at most FanoutMaxBytes, past which it refuses a write.
func FanoutBucket(identity string) nats.StreamConfig {
	cfg := topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.FanoutBucket, History: 1, Storage: nats.FileStorage, Replicas: 3, MaxBytes: FanoutMaxBytes}}.Config()
	cfg.AllowMsgTTL = true
	cfg.AllowRollup = false
	cfg.DenyDelete, cfg.DenyPurge = true, false
	cfg.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
	return cfg
}

func storesEnvironment(name string) (string, bool) {
	if name == bus.AllowRemoteEnvVar {
		return "1", true
	}
	return "", false
}

func onServers(ctx context.Context, urls []string, do func(nats.JetStreamContext) error) error {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace-rig"))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		return err
	}
	return do(js)
}

// DeleteStores deletes the stores that MakeStores made.
func (s *Sets) DeleteStores(ctx context.Context) error {
	for _, stream := range rigStreams {
		urls, err := s.urls(stream)
		if err != nil {
			return err
		}
		if err := onServers(ctx, urls, func(js nats.JetStreamContext) error { return js.DeleteStream(stream, nats.Context(ctx)) }); err != nil {
			return fmt.Errorf("delete %s: %w", stream, err)
		}
	}
	return nil
}

// MakeStores makes the stores of the rig at urls: ENVOY_NOTIFICATIONS as the listener makes it
// (bus.ConnectOwningStream with three copies) and then changed to LogStream, and ENVOY_MAILBOXES and
// envoy_fanout as MailboxStream and FanoutBucket, each under a new identity. urls must be the rig's own
// servers: they can be on other machines, so nothing here refuses one.
func MakeStores(ctx context.Context, urls []string, mailboxMaxBytes int64) error {
	return makeStores(ctx, func(string) ([]string, error) { return urls, nil }, mailboxMaxBytes)
}

// KeepNewestCopies has ENVOY_MAILBOXES at urls discard its oldest copies once it is full, so that a run can write more
// copies than its disk holds.
func KeepNewestCopies(ctx context.Context, urls []string) error {
	return onServers(ctx, urls, func(js nats.JetStreamContext) error {
		info, err := js.StreamInfo(native.MailboxStream, nats.Context(ctx))
		if err != nil {
			return err
		}
		info.Config.Discard = nats.DiscardOld
		_, err = js.UpdateStream(&info.Config, nats.Context(ctx))
		return err
	})
}

func makeStores(ctx context.Context, urlsOf func(stream string) ([]string, error), mailboxMaxBytes int64) error {
	beside := []nats.StreamConfig{MailboxStream(mailboxMaxBytes, id.New()), FanoutBucket(id.New())}
	at := map[string][]string{}
	for _, stream := range []string{bus.Stream, beside[0].Name, beside[1].Name} {
		urls, err := urlsOf(stream)
		if err != nil {
			return err
		}
		at[stream] = urls
	}
	client, err := bus.ConnectOwningStream(at[bus.Stream], bus.WithReplicas(3), bus.WithName("fanout-pace-rig"), bus.WithEnvironment(storesEnvironment))
	if err != nil {
		return fmt.Errorf("make ENVOY_NOTIFICATIONS as the listener does: %w", err)
	}
	client.Close()
	if err := onServers(ctx, at[bus.Stream], func(js nats.JetStreamContext) error {
		info, err := js.StreamInfo(bus.Stream, nats.Context(ctx))
		if err != nil {
			return err
		}
		logCfg := LogStream(info.Config)
		_, err = js.UpdateStream(&logCfg, nats.Context(ctx))
		return err
	}); err != nil {
		return fmt.Errorf("set ENVOY_NOTIFICATIONS's required settings: %w", err)
	}
	for _, cfg := range beside {
		if err := onServers(ctx, at[cfg.Name], func(js nats.JetStreamContext) error {
			_, err := js.AddStream(&cfg, nats.Context(ctx))
			return err
		}); err != nil {
			return fmt.Errorf("make %s: %w", cfg.Name, err)
		}
	}
	return nil
}

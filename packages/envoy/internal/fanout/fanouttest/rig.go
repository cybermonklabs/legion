package fanouttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// RigConfig is what StartRig starts.
type RigConfig struct {
	// Server is the nats-server binary each member runs: the hub's build
	// (@nats_hub_server_linux_amd64//:nats-server).
	Server string
	// Dir holds each member's configuration, store and log.
	Dir string
	// FileStore is each member's max_file_store.
	FileStore int64
	// MailboxMaxBytes caps ENVOY_MAILBOXES, which discards its oldest copies beyond it.
	MailboxMaxBytes int64
}

// Rig is three nats-server processes clustered on the loopback, with the stores fan-out uses.
type Rig struct {
	URLs, Monitors []string
	members        []*exec.Cmd
	exited         []chan error
	logs           []*os.File
}

// URL is every member's client URL, comma-separated.
func (r *Rig) URL() string { return strings.Join(r.URLs, ",") }

// StartRig starts the three members and returns once one JetStream meta leader holds the other
// two current. A port taken before a member binds it starts the members again on fresh ports.
func StartRig(ctx context.Context, cfg RigConfig) (*Rig, error) {
	if cfg.FileStore == 0 {
		cfg.FileStore = 1 << 40
	}
	for attempt := range 3 {
		r, err := launchRig(ctx, cfg, attempt)
		if err == nil {
			return r, nil
		}
		if !errors.Is(err, errAddressInUse) {
			return nil, err
		}
	}
	return nil, errors.New("fanouttest: three starts of the rig each lost a port")
}

var errAddressInUse = errors.New("address already in use")

func freePorts(n int) ([]int, error) {
	var ports []int
	var listeners []net.Listener
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, l)
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}

func launchRig(ctx context.Context, cfg RigConfig, attempt int) (*Rig, error) {
	ports, err := freePorts(9)
	if err != nil {
		return nil, err
	}
	address := func(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }
	var routes []string
	for i := range 3 {
		routes = append(routes, strconv.Quote("nats-route://"+address(ports[3*i+1])))
	}
	r := &Rig{}
	for i := range 3 {
		dir := filepath.Join(cfg.Dir, fmt.Sprintf("attempt%d", attempt), fmt.Sprintf("n%d", i+1))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			r.Stop()
			return nil, err
		}
		conf := fmt.Sprintf(`server_name: "n%d"
listen: %q
http: %q
jetstream { store_dir: %q, max_file_store: %d }
cluster {
  name: "fanout-pace"
  listen: %q
  no_advertise: true
  routes: [ %s ]
}
`, i+1, address(ports[3*i]), address(ports[3*i+2]), filepath.Join(dir, "store"), cfg.FileStore, address(ports[3*i+1]), strings.Join(routes, ", "))
		path := filepath.Join(dir, "nats.conf")
		if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
			r.Stop()
			return nil, err
		}
		log, err := os.Create(filepath.Join(dir, "nats.log"))
		if err != nil {
			r.Stop()
			return nil, err
		}
		cmd := exec.Command(cfg.Server, "-c", path)
		cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "NATS_") })
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Start(); err != nil {
			_ = log.Close()
			r.Stop()
			return nil, fmt.Errorf("start member n%d: %w", i+1, err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		r.URLs = append(r.URLs, "nats://"+address(ports[3*i]))
		r.Monitors = append(r.Monitors, "http://"+address(ports[3*i+2]))
		r.members, r.exited, r.logs = append(r.members, cmd), append(r.exited, exited), append(r.logs, log)
	}
	if err := r.awaitReady(ctx); err != nil {
		r.Stop()
		return nil, err
	}
	if err := r.awaitPlacement(ctx); err != nil {
		r.Stop()
		return nil, err
	}
	return r, nil
}

// awaitPlacement waits until the meta leader places a stream of three copies, as
// testnats/processhub's start does: a leader elected while routes still settle can find a member
// offline for a moment.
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
		_, err := js.AddStream(probe, nats.Context(ctx))
		if err == nil {
			err = js.DeleteStream(probe.Name, nats.Context(ctx))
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
		for i, exited := range r.exited {
			select {
			case err := <-exited:
				exited <- err
				log, _ := os.ReadFile(r.logs[i].Name())
				if strings.Contains(string(log), errAddressInUse.Error()) {
					return errAddressInUse
				}
				return fmt.Errorf("member n%d exited before the cluster was ready (%v): %s", i+1, err, lastLines(string(log), 20))
			default:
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

// metaLeader reports whether one meta leader, named alike by every member, counts both other
// members current and online.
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
			return fmt.Sprintf("member n%d names meta leader %q", i+1, info.Meta.Leader), false, nil
		}
		leader = info.Meta.Leader
		if leader == fmt.Sprintf("n%d", i+1) {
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

// Stop stops each member with SIGTERM, and with SIGKILL after 30 seconds, and closes its log.
func (r *Rig) Stop() {
	for _, m := range r.members {
		_ = m.Process.Signal(syscall.SIGTERM)
	}
	for i, exited := range r.exited {
		select {
		case err := <-exited:
			exited <- err
		case <-time.After(30 * time.Second):
			_ = r.members[i].Process.Kill()
			exited <- <-exited
		}
	}
	for _, log := range r.logs {
		_ = log.Close()
	}
}

// LogStream is the configuration of the rig's ENVOY_NOTIFICATIONS beyond the one the listener
// makes on main: it carries the session list subjects, and it allows no delete and no purge, as
// INFRA-7052's switch will set it (INFRA-7053 point 2's settings of the log).
func LogStream(made nats.StreamConfig) nats.StreamConfig {
	cfg := made
	cfg.Subjects = append(slices.Clone(made.Subjects), native.SessionListPrefix+">")
	cfg.DenyDelete, cfg.DenyPurge = true, true
	return cfg
}

// MailboxStream is the rig's ENVOY_MAILBOXES under identity: every native mailbox subject, three
// copies on file, its oldest copies discarded beyond maxBytes so that a whole day's copies fit the
// run's disk.
func MailboxStream(maxBytes int64, identity string) nats.StreamConfig {
	return nats.StreamConfig{
		Name:      native.MailboxStream,
		Subjects:  []string{native.SessionMailboxPrefix + ">", native.RoleMailboxPrefix + ">", native.MailboxFencePrefix + ">"},
		Retention: nats.LimitsPolicy,
		Storage:   nats.FileStorage,
		Replicas:  3,
		Discard:   nats.DiscardOld,
		MaxBytes:  maxBytes,
		MaxMsgs:   -1,
		Metadata:  map[string]string{bus.StreamIDMetadataKey: identity},
	}
}

// FanoutBucket is the stream of envoy_fanout: one value for each key, an age on each message (a
// row's Nats-TTL), no roll-up, no delete of a message and a purge allowed (spec-v105's "Rows,
// places and marks").
func FanoutBucket() nats.StreamConfig {
	cfg := topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.FanoutBucket, History: 1, Storage: nats.FileStorage, Replicas: 3}}.Config()
	cfg.AllowMsgTTL = true
	cfg.AllowRollup = false
	cfg.DenyDelete, cfg.DenyPurge = true, false
	return cfg
}

// MakeStores makes the stores of the rig at urls: ENVOY_NOTIFICATIONS as the listener makes it
// (bus.ConnectOwningStream with three copies) and then changed to LogStream, ENVOY_MAILBOXES as
// MailboxStream under a new identity, and envoy_fanout as FanoutBucket.
func MakeStores(ctx context.Context, urls []string, mailboxMaxBytes int64) error {
	noEnvironment := func(string) (string, bool) { return "", false }
	client, err := bus.ConnectOwningStream(urls, bus.WithReplicas(3), bus.WithName("fanout-pace-rig"), bus.WithEnvironment(noEnvironment))
	if err != nil {
		return fmt.Errorf("make ENVOY_NOTIFICATIONS as the listener does: %w", err)
	}
	client.Close()
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace-rig"))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		return err
	}
	info, err := js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return err
	}
	logCfg := LogStream(info.Config)
	if _, err := js.UpdateStream(&logCfg, nats.Context(ctx)); err != nil {
		return fmt.Errorf("set ENVOY_NOTIFICATIONS's required settings: %w", err)
	}
	mailboxes := MailboxStream(mailboxMaxBytes, id.New())
	if _, err := js.AddStream(&mailboxes, nats.Context(ctx)); err != nil {
		return fmt.Errorf("make %s: %w", native.MailboxStream, err)
	}
	bucket := FanoutBucket()
	if _, err := js.AddStream(&bucket, nats.Context(ctx)); err != nil {
		return fmt.Errorf("make %s: %w", bucket.Name, err)
	}
	return nil
}

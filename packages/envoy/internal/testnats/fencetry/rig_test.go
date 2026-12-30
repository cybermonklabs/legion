//go:build linux

package fencetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	serverEnv    = "FENCETRY_SERVER_CONFIG"
	smokeEnv     = "FENCETRY_SMOKE"
	logCutoffs   = bus.KeptTopicPrefix + "cutoff.small-"
	mailCutoffs  = native.RoleMailboxPrefix + "2.cutoff.small-"
	onSubjectHdr = "Nats-Expected-Last-Subject-Sequence-Subject"
	payloadBytes = 2048
	roles        = 100
	tryTimeout   = 2 * time.Second
	giveUp       = 60 * time.Second

	codeStale      = 10071
	codeBusy       = 10164
	codeInProgress = 10158
	codeStoreFull  = 10077
)

func TestMain(m *testing.M) {
	if config := os.Getenv(serverEnv); config != "" {
		if err := serve(config); err != nil {
			fmt.Fprintln(os.Stderr, "fencetry server:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func serve(config string) error {
	opts, err := natsserver.ProcessConfigFile(config)
	if err != nil {
		return err
	}
	opts.NoSigs = true
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		return err
	}
	srv.ConfigureLogger()
	ends := make(chan os.Signal, 1)
	signal.Notify(ends, syscall.SIGTERM)
	go func() {
		<-ends
		srv.Shutdown()
	}()
	srv.Start()
	srv.WaitForShutdown()
	return nil
}

func smoke() bool { return os.Getenv(smokeEnv) != "" }

func scaled(full, small int) int {
	if smoke() {
		return small
	}
	return full
}

func row(format string, args ...any) {
	fmt.Printf("%s ROW "+format+"\n", append([]any{time.Now().UTC().Format("15:04:05.000")}, args...)...)
}

type member struct {
	name, url, monitor string
	dir, config        string
	cmd                *exec.Cmd
}

func (m *member) start(t *testing.T) {
	t.Helper()
	m.cmd = exec.Command(os.Args[0])
	m.cmd.Env = append(os.Environ(), serverEnv+"="+m.config)
	m.cmd.Stdout, m.cmd.Stderr = os.Stdout, os.Stderr
	if err := m.cmd.Start(); err != nil {
		t.Fatal(err)
	}
}

func (m *member) restart(t *testing.T, between func()) {
	t.Helper()
	if err := m.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = m.cmd.Wait()
	between()
	m.start(t)
}

func (m *member) signal(t *testing.T, sig syscall.Signal, state string) {
	t.Helper()
	if err := m.cmd.Process.Signal(sig); err != nil {
		t.Fatalf("signal %s: %v", m.name, err)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Microsecond) {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", m.cmd.Process.Pid))
		if err != nil {
			t.Fatalf("read the state of %s: %v", m.name, err)
		}
		_, after, _ := strings.Cut(string(stat), ") ")
		if stopped := strings.HasPrefix(after, "T"); stopped == (state == "T") {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s is in state %.1s, want %s", m.name, after, state)
		}
	}
}

func (m *member) stop(t *testing.T) { t.Helper(); m.signal(t, syscall.SIGSTOP, "T") }
func (m *member) cont(t *testing.T) { t.Helper(); m.signal(t, syscall.SIGCONT, "R") }

type hub struct {
	members []*member
	conns   []*nats.Conn
	rtt     time.Duration
	stream  string
	split   bool
}

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func delayed(t *testing.T, target string, oneWay time.Duration) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	pipe := func(dst, src net.Conn) {
		type chunk struct {
			data []byte
			due  time.Time
		}
		chunks := make(chan chunk, 1<<14)
		go func() {
			defer close(chunks)
			for {
				buffer := make([]byte, 64<<10)
				n, err := src.Read(buffer)
				if n > 0 {
					chunks <- chunk{buffer[:n], time.Now().Add(oneWay)}
				}
				if err != nil {
					return
				}
			}
		}()
		for c := range chunks {
			if wait := time.Until(c.due); wait > 0 {
				pause := syscall.NsecToTimespec(int64(wait))
				_ = syscall.Nanosleep(&pause, nil)
			}
			if _, err := dst.Write(c.data); err != nil {
				break
			}
		}
		dst.Close()
		src.Close()
		for range chunks {
		}
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", target)
			if err != nil {
				client.Close()
				continue
			}
			go pipe(upstream, client)
			go pipe(client, upstream)
		}
	}()
	return listener.Addr().String()
}

const twoAccounts = `
accounts {
  STORES {
    jetstream: enabled
    users: [ { user: "stores", password: "stores" } ]
    exports: [ { service: "notifications.>", accounts: [ CLIENTS ] } ]
  }
  CLIENTS {
    users: [ { user: "clients", password: "clients" } ]
    imports: [ { service: { account: STORES, subject: "notifications.>" } } ]
  }
}
`

func startHub(t *testing.T, rtt time.Duration, extra ...string) *hub {
	t.Helper()
	if os.Getenv(serverEnv) != "" {
		t.Fatal("a server copy does not start servers")
	}
	h := &hub{rtt: rtt, split: len(extra) > 0}
	const n = 3
	listen := make([]string, n)
	routes := make([]string, n)
	for i := range n {
		listen[i] = freeAddress(t)
		routes[i] = listen[i]
		if rtt > 0 {
			routes[i] = delayed(t, listen[i], rtt/2)
		}
	}
	urls := make([]string, n)
	for i, route := range routes {
		urls[i] = strconv.Quote("nats-route://" + route)
	}
	dir := t.TempDir()
	for i := range n {
		name := fmt.Sprintf("n%d", i+1)
		client, monitor := freeAddress(t), freeAddress(t)
		config := fmt.Sprintf(`server_name: %q
listen: %q
http: %q
log_file: %q
jetstream { store_dir: %q, max_file_store: 20GB }
cluster { name: "fencetry", listen: %q, advertise: %q, no_advertise: true, routes: [ %s ] }
%s`, name, client, monitor, filepath.Join(dir, name+".log"), filepath.Join(dir, name), listen[i], routes[i], strings.Join(urls, ", "), strings.Join(extra, "\n"))
		path := filepath.Join(dir, name+".conf")
		if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		m := &member{name: name, url: "nats://" + client, monitor: "http://" + monitor, dir: filepath.Join(dir, name), config: path}
		m.start(t)
		t.Cleanup(func() {
			_ = m.cmd.Process.Kill()
			_ = m.cmd.Wait()
			if t.Failed() {
				log, _ := os.ReadFile(filepath.Join(dir, name+".log"))
				lines := strings.Split(string(log), "\n")
				fmt.Printf("--- last log lines of %s\n%s\n", name, strings.Join(lines[max(0, len(lines)-60):], "\n"))
			}
		})
		h.members = append(h.members, m)
	}
	for _, m := range h.members {
		if h.split {
			h.conns = append(h.conns, h.connect(t, m, nats.UserInfo("stores", "stores")))
			continue
		}
		h.conns = append(h.conns, h.connect(t, m))
	}
	t.Cleanup(func() {
		for _, conn := range h.conns {
			conn.Close()
		}
	})
	h.describe(t, dir)
	return h
}

func (h *hub) connect(t *testing.T, m *member, extra ...nats.Option) *nats.Conn {
	t.Helper()
	var last error
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		conn, err := nats.Connect(m.url, append([]nats.Option{nats.MaxReconnects(-1), nats.ReconnectWait(100 * time.Millisecond), nats.Timeout(10 * time.Second)}, extra...)...)
		if err == nil {
			return conn
		}
		last = err
	}
	t.Fatalf("connect to %s: %v", m.name, last)
	return nil
}

func (h *hub) describe(t *testing.T, dir string) {
	t.Helper()
	model := "unknown"
	if info, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for line := range strings.Lines(string(info)) {
			if name, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(name) == "model name" {
				model = strings.TrimSpace(value)
				break
			}
		}
	}
	kernel, _ := os.ReadFile("/proc/version")
	var fs syscall.Statfs_t
	_ = syscall.Statfs(dir, &fs)
	row("machine cpu=%q GOMAXPROCS=%d NumCPU=%d kernel=%.60q store=%s fstype=0x%x", model, runtime.GOMAXPROCS(0), runtime.NumCPU(), kernel, dir, fs.Type)
	module := "not in the build information"
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/nats-io/nats-server/v2" {
				module = dep.Path + " " + dep.Version
				if dep.Replace != nil {
					module += " => " + dep.Replace.Path + " " + dep.Replace.Version
				}
			}
		}
	}
	row("server module %s", module)
	row("servers version=%s processes=%d,%d,%d added-route-round-trip=%s", h.conns[0].ConnectedServerVersion(),
		h.members[0].cmd.Process.Pid, h.members[1].cmd.Process.Pid, h.members[2].cmd.Process.Pid, h.rtt)
}

func (h *hub) routeRTTs() string {
	var out []string
	for _, m := range h.members {
		response, err := http.Get(m.monitor + "/routez")
		if err != nil {
			out = append(out, m.name+"=?")
			continue
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		var routez struct {
			Routes []struct {
				RTT string `json:"rtt"`
			} `json:"routes"`
		}
		_ = json.Unmarshal(body, &routez)
		var rtts []string
		for _, route := range routez.Routes {
			rtts = append(rtts, route.RTT)
		}
		out = append(out, m.name+"="+strings.Join(rtts, ","))
	}
	return strings.Join(out, " ")
}

func (h *hub) js(t *testing.T, i int) nats.JetStreamContext {
	t.Helper()
	js, err := h.conns[i].JetStream(nats.MaxWait(5 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return js
}

func logConfig() *nats.StreamConfig {
	return &nats.StreamConfig{
		Name:         bus.Stream,
		Subjects:     bus.StreamCarriedSubjects(),
		Retention:    nats.LimitsPolicy,
		MaxConsumers: 24000,
		MaxAge:       contracts.DeliveryDuplicateWindow,
		Duplicates:   contracts.DeliveryDuplicateWindow,
		Discard:      nats.DiscardNew,
		Storage:      nats.FileStorage,
		Replicas:     3,
	}
}

func mailConfig() *nats.StreamConfig {
	return &nats.StreamConfig{
		Name:                 native.RoleMailboxStream,
		Subjects:             []string{native.RoleMailboxPrefix + ">"},
		Retention:            nats.LimitsPolicy,
		MaxMsgsPerSubject:    1,
		Discard:              nats.DiscardNew,
		DiscardNewPerSubject: true,
		AllowDirect:          true,
		Storage:              nats.FileStorage,
		Replicas:             3,
	}
}

func (h *hub) fresh(t *testing.T, config *nats.StreamConfig) {
	t.Helper()
	js := h.js(t, 0)
	if h.stream != "" {
		if err := js.DeleteStream(h.stream); err != nil {
			t.Logf("delete the stream: %v", err)
		}
	}
	h.stream = config.Name
	var last error
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if _, last = js.AddStream(config); last == nil {
			break
		}
	}
	if last != nil {
		t.Fatalf("add the stream: %v", last)
	}
	h.settled(t)
}

func (h *hub) settled(t *testing.T) *nats.StreamInfo {
	t.Helper()
	var state string
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		leader := ""
		var info *nats.StreamInfo
		agree := true
		for i := range h.members {
			js, err := h.conns[i].JetStream(nats.MaxWait(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			got, err := js.StreamInfo(h.stream)
			if err != nil {
				agree, state = false, err.Error()
				break
			}
			if leader != "" && got.Cluster.Leader != leader || got.Cluster.Leader == "" {
				agree, state = false, "the leader moves"
				break
			}
			leader, info = got.Cluster.Leader, got
			if len(got.Cluster.Replicas) != 2 {
				agree, state = false, "not two copies beside the leader"
				break
			}
			for _, peer := range got.Cluster.Replicas {
				if !peer.Current || peer.Offline || peer.Lag != 0 {
					agree, state = false, fmt.Sprintf("%s current=%t offline=%t lag=%d", peer.Name, peer.Current, peer.Offline, peer.Lag)
				}
			}
		}
		if agree {
			return info
		}
	}
	t.Fatalf("the stream did not settle: %s", state)
	return nil
}

func (h *hub) leader(t *testing.T) int {
	t.Helper()
	name := h.settled(t).Cluster.Leader
	return slices.IndexFunc(h.members, func(m *member) bool { return m.name == name })
}

func (h *hub) lead(t *testing.T, i int) {
	t.Helper()
	want := h.members[i].name
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if h.settled(t).Cluster.Leader == want {
			return
		}
		_, _ = h.conns[i].Request("$JS.API.STREAM.LEADER.STEPDOWN."+h.stream, fmt.Appendf(nil, `{"placement":{"preferred":%q}}`, want), 5*time.Second)
	}
	t.Fatalf("%s did not become the leader", want)
}

type cutoff struct {
	subject string
	each    bool
	seq     atomic.Uint64
	mu      sync.Mutex
	written []uint64
}

func (f *cutoff) wrote(seq uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.written, seq) {
		f.written = append(f.written, seq)
	}
	f.seq.Store(seq)
}

func (f *cutoff) on() string {
	if f.each {
		return f.subject + ".n.*"
	}
	return f.subject
}

func (f *cutoff) at(number int) string {
	if f.each {
		return fmt.Sprintf("%s.n.%d", f.subject, number)
	}
	return f.subject
}

type policy struct {
	name string
	wait func() time.Duration
}

var (
	atOnce = policy{"at once", func() time.Duration { return 0 }}
	random = policy{"1-5 ms", func() time.Duration { return time.Millisecond + rand.N(4*time.Millisecond) }}
)

type answer struct {
	seq         uint64
	duplicate   bool
	code        int
	description string
}

func decode(data []byte) (answer, error) {
	var ack struct {
		Seq       uint64 `json:"seq"`
		Duplicate bool   `json:"duplicate"`
		Error     *struct {
			ErrCode     int    `json:"err_code"`
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &ack); err != nil {
		return answer{}, fmt.Errorf("decode %q: %w", data, err)
	}
	if ack.Error != nil {
		return answer{code: ack.Error.ErrCode, description: ack.Error.Description}, nil
	}
	return answer{seq: ack.Seq, duplicate: ack.Duplicate}, nil
}

func roleSubject(role int) string {
	return contracts.AgentTopicPrefix + "fencetry-" + strconv.Itoa(role)
}

var body = []byte(strings.Repeat("x", payloadBytes))

func message(subject, id, onSubject string, on uint64) *nats.Msg {
	msg := &nats.Msg{Subject: subject, Data: body, Header: nats.Header{}}
	if id != "" {
		msg.Header.Set(nats.MsgIdHdr, id)
	}
	if onSubject != "" {
		msg.Header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(on, 10))
		if onSubject != subject {
			msg.Header.Set(onSubjectHdr, onSubject)
		}
	}
	return msg
}

func once(t *testing.T, conn *nats.Conn, msg *nats.Msg) answer {
	t.Helper()
	reply, err := conn.RequestMsg(msg, 5*time.Second)
	if err != nil {
		t.Fatalf("send %s: %v", msg.Subject, err)
	}
	got, err := decode(reply.Data)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

type outcome struct {
	id         string
	via        int
	took       time.Duration
	seq        uint64
	duplicate  bool
	tries      int
	busy       int
	inProgress int
	timeouts   int
	stale      int
	falseStale int
	there      bool
	other      map[string]int
	failed     string
}

func (o *outcome) note(what string) {
	if o.other == nil {
		o.other = map[string]int{}
	}
	o.other[what]++
}

type load struct {
	label     string
	cutoffs   []*cutoff
	again     policy
	readFirst bool
}

func (h *hub) address(role int, id string) (subject, msgID string) {
	if h.stream == native.RoleMailboxStream {
		return fmt.Sprintf("%s2.FENCETRY.role-%d.%s", native.RoleMailboxPrefix, role, id), ""
	}
	return roleSubject(role), id
}

func (h *hub) readCutoff(conn *nats.Conn, f *cutoff, o *outcome, from time.Time) uint64 {
	request := fmt.Appendf(nil, `{"last_by_subj":%q}`, f.on())
	for time.Since(from) < giveUp {
		reply, err := conn.Request("$JS.API.STREAM.MSG.GET."+h.stream, request, tryTimeout)
		if errors.Is(err, nats.ErrTimeout) {
			o.timeouts++
			continue
		}
		if err != nil {
			o.note("read: " + err.Error())
			time.Sleep(50 * time.Millisecond)
			continue
		}
		var got struct {
			Message *struct {
				Seq uint64 `json:"seq"`
			} `json:"message"`
			Error *struct {
				ErrCode int `json:"err_code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &got); err != nil {
			o.note("read: " + err.Error())
			continue
		}
		if got.Message != nil {
			return got.Message.Seq
		}
		if got.Error != nil && got.Error.ErrCode == 10037 {
			return 0
		}
		o.note(fmt.Sprintf("read: %s", reply.Data))
		time.Sleep(50 * time.Millisecond)
	}
	return 0
}

func (h *hub) send(via, role int, id string, l load, from time.Time) *outcome {
	subject, msgID := h.address(role, id)
	o := &outcome{id: id, via: via}
	if msgID == "" {
		o.id = subject
	}
	conn := h.conns[via]
	f := pick(l.cutoffs, role)
	var on uint64
	var onSubject string
	look := func() {
		if f == nil {
			return
		}
		onSubject = f.on()
		if l.readFirst {
			on = h.readCutoff(conn, f, o, from)
		} else {
			on = f.seq.Load()
		}
	}
	look()
	for time.Since(from) < giveUp {
		o.tries++
		ctx, cancel := context.WithTimeout(context.Background(), tryTimeout)
		reply, err := conn.RequestMsgWithContext(ctx, message(subject, msgID, onSubject, on))
		cancel()
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			o.timeouts++
			continue
		case err != nil:
			o.note(err.Error())
			time.Sleep(50 * time.Millisecond)
			continue
		}
		got, err := decode(reply.Data)
		if err != nil {
			o.failed = err.Error()
			return o
		}
		switch {
		case got.code == 0:
			o.took, o.seq, o.duplicate = time.Since(from), got.seq, got.duplicate
			return o
		case got.code == codeStoreFull && msgID == "" && o.timeouts > 0:
			o.took, o.there = time.Since(from), true
			return o
		case got.code == codeBusy:
			o.busy++
			if wait := l.again.wait(); wait > 0 {
				time.Sleep(wait)
			}
		case got.code == codeInProgress:
			o.inProgress++
			time.Sleep(25 * time.Millisecond)
		case got.code == codeStale:
			before := on
			look()
			if on == before {
				o.falseStale++
				time.Sleep(time.Millisecond)
			} else {
				o.stale++
			}
		default:
			o.note(fmt.Sprintf("%d %s", got.code, got.description))
			time.Sleep(50 * time.Millisecond)
		}
	}
	o.failed = "gave up after " + giveUp.String()
	return o
}

func (h *hub) writeCutoff(t *testing.T, conn *nats.Conn, f *cutoff) *outcome {
	t.Helper()
	old := f.seq.Load()
	number := len(f.written) + 1
	subject := f.at(number)
	id := fmt.Sprintf("cutoff-%s-after-%d", f.subject, old)
	from := time.Now()
	o := &outcome{id: id}
	for time.Since(from) < giveUp {
		o.tries++
		reply, err := conn.RequestMsg(message(subject, id, f.on(), old), tryTimeout)
		if errors.Is(err, nats.ErrTimeout) {
			o.timeouts++
			continue
		}
		if err != nil {
			o.note(err.Error())
			time.Sleep(20 * time.Millisecond)
			continue
		}
		got, err := decode(reply.Data)
		if err != nil {
			t.Fatal(err)
		}
		switch got.code {
		case 0:
			o.took, o.seq, o.duplicate = time.Since(from), got.seq, got.duplicate
			f.wrote(got.seq)
			if f.each && old > 0 {
				h.deleteCutoff(conn, f.at(number-1), old, o)
			}
			return o
		case codeBusy:
			o.busy++
		case codeInProgress:
			o.inProgress++
			time.Sleep(20 * time.Millisecond)
		default:
			o.note(fmt.Sprintf("%d %s", got.code, got.description))
			time.Sleep(20 * time.Millisecond)
		}
	}
	t.Fatalf("no new cutoff on %s within %s: %+v", f.subject, giveUp, o)
	return nil
}

func (h *hub) deleteCutoff(conn *nats.Conn, subject string, seq uint64, o *outcome) {
	for range 5 {
		reply, err := conn.Request("$JS.API.STREAM.PURGE."+h.stream, fmt.Appendf(nil, `{"filter":%q,"seq":%d}`, subject, seq+1), tryTimeout)
		if err != nil {
			o.note("delete: " + err.Error())
			time.Sleep(20 * time.Millisecond)
			continue
		}
		var got struct {
			Success bool `json:"success"`
		}
		if json.Unmarshal(reply.Data, &got) == nil && got.Success {
			return
		}
		o.note(fmt.Sprintf("delete: %s", reply.Data))
	}
}

type pushed struct {
	first, last answer
	busy        int
	unanswered  int
	other       map[string]int
}

func (h *hub) push(conn *nats.Conn, msg *nats.Msg) pushed {
	out := pushed{other: map[string]int{}}
	for from, tries := time.Now(), 0; time.Since(from) < giveUp; tries++ {
		reply, err := conn.RequestMsg(msg, tryTimeout)
		if err != nil {
			if errors.Is(err, nats.ErrTimeout) {
				out.unanswered++
			} else {
				out.other[err.Error()]++
				time.Sleep(10 * time.Millisecond)
			}
			if tries == 0 {
				out.first = answer{code: -1, description: err.Error()}
			}
			continue
		}
		got, err := decode(reply.Data)
		if err != nil {
			out.last = answer{code: -1, description: err.Error()}
			return out
		}
		if tries == 0 {
			out.first = got
		}
		switch got.code {
		case 0, codeStale, codeStoreFull:
			out.last = got
			return out
		case codeBusy:
			out.busy++
			time.Sleep(random.wait() / 4)
		default:
			out.other[strconv.Itoa(got.code)+" "+got.description]++
			time.Sleep(10 * time.Millisecond)
		}
	}
	out.last = answer{code: -1, description: "gave up"}
	return out
}

func (h *hub) cutoffs(t *testing.T, n int) []*cutoff {
	t.Helper()
	out := make([]*cutoff, n)
	for i := range n {
		out[i] = &cutoff{subject: logCutoffs + strconv.Itoa(i)}
		if h.stream == native.RoleMailboxStream {
			out[i] = &cutoff{subject: mailCutoffs + strconv.Itoa(i), each: true}
		}
		h.writeCutoff(t, h.conns[0], out[i])
	}
	return out
}

type outcomes []*outcome

func quantile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[min(len(sorted)-1, int(q*float64(len(sorted))))]
}

func ms(d time.Duration) string { return fmt.Sprintf("%.2f", float64(d)/float64(time.Millisecond)) }

func (all outcomes) String() string {
	var took []time.Duration
	var tries, most, busy, inProgress, timeouts, stale, falseStale, duplicates, there, failed int
	other := map[string]int{}
	for _, o := range all {
		tries += o.tries
		most = max(most, o.tries)
		busy += o.busy
		inProgress += o.inProgress
		timeouts += o.timeouts
		stale += o.stale
		falseStale += o.falseStale
		if o.duplicate {
			duplicates++
		}
		if o.there {
			there++
		}
		for what, n := range o.other {
			other[what] += n
		}
		if o.failed != "" {
			failed++
			other["failed: "+o.failed]++
			continue
		}
		took = append(took, o.took)
	}
	slices.Sort(took)
	out := fmt.Sprintf("sends=%d stored=%d p50=%sms p99=%sms longest=%sms tries/send=%.2f most-tries=%d 10164=%d 10071=%d",
		len(all), len(took), ms(quantile(took, .5)), ms(quantile(took, .99)), ms(quantile(took, 1)), float64(tries)/float64(max(1, len(all))), most, busy, stale)
	if timeouts+inProgress+falseStale+duplicates+there+failed+len(other) > 0 {
		out += fmt.Sprintf(" timeouts=%d 10158=%d 10071-on-current-cutoff=%d duplicate-acks=%d 10077-after-lost-answer=%d failed=%d other=%v", timeouts, inProgress, falseStale, duplicates, there, failed, other)
	}
	return out
}

func pick(cutoffs []*cutoff, role int) *cutoff {
	if len(cutoffs) == 0 {
		return nil
	}
	return cutoffs[(role*2654435761>>8)%len(cutoffs)]
}

func (h *hub) burst(n int, l load) (outcomes, time.Duration) {
	out := make(outcomes, n)
	release := make(chan struct{})
	var ready, done sync.WaitGroup
	var from time.Time
	for i := range n {
		ready.Add(1)
		done.Go(func() {
			role := rand.IntN(roles)
			id := fmt.Sprintf("%s-%d", l.label, i)
			ready.Done()
			<-release
			out[i] = h.send(i%len(h.conns), role, id, l, from)
		})
	}
	ready.Wait()
	from = time.Now()
	close(release)
	done.Wait()
	return out, time.Since(from)
}

func (h *hub) steady(rate int, span time.Duration, l load) (outcomes, time.Duration) {
	n := int(span.Seconds() * float64(rate))
	out := make(outcomes, n)
	gap := time.Second / time.Duration(rate)
	var done sync.WaitGroup
	from := time.Now()
	for i := range n {
		due := from.Add(time.Duration(i) * gap)
		time.Sleep(time.Until(due))
		done.Go(func() {
			out[i] = h.send(i%len(h.conns), rand.IntN(roles), fmt.Sprintf("%s-%d", l.label, i), l, due)
		})
	}
	done.Wait()
	return out, time.Since(from)
}

func cutoffOf(subject string) string {
	for _, prefix := range []string{logCutoffs, mailCutoffs} {
		if rest, ok := strings.CutPrefix(subject, prefix); ok {
			k, _, _ := strings.Cut(rest, ".")
			return prefix + k
		}
	}
	return ""
}

type stored struct {
	subject, id, onSubject string
	on                     uint64
	present                bool
}

func (h *hub) read(t *testing.T, last uint64) []stored {
	t.Helper()
	log := make([]stored, last+1)
	var next atomic.Uint64
	var readers sync.WaitGroup
	for r := range 12 {
		js := h.js(t, r%len(h.conns))
		readers.Go(func() {
			for {
				seq := next.Add(1)
				if seq > last {
					return
				}
				for {
					msg, err := js.GetMsg(h.stream, seq)
					if errors.Is(err, nats.ErrMsgNotFound) {
						break
					}
					if err != nil {
						time.Sleep(20 * time.Millisecond)
						continue
					}
					subject := msg.Subject
					entry := stored{subject: subject, id: msg.Header.Get(nats.MsgIdHdr), present: true}
					if entry.id == "" {
						entry.id = subject
					}
					if value := msg.Header.Get(nats.ExpectedLastSubjSeqHdr); value != "" {
						entry.on, _ = strconv.ParseUint(value, 10, 64)
						entry.onSubject = msg.Header.Get(onSubjectHdr)
						if entry.onSubject == "" {
							entry.onSubject = subject
						}
					}
					log[seq] = entry
					break
				}
			}
		})
	}
	readers.Wait()
	return log
}

func (h *hub) audit(t *testing.T, label string, sent outcomes, cutoffs []*cutoff, every bool) {
	t.Helper()
	known := map[uint64]string{}
	for _, f := range cutoffs {
		for _, seq := range f.written {
			known[seq] = f.subject
		}
	}
	copies := []int{h.leader(t)}
	if every {
		copies = []int{0, 1, 2}
	}
	var first []stored
	for _, i := range copies {
		if every {
			h.lead(t, i)
		}
		log := h.read(t, h.settled(t).State.LastSeq)
		newest := map[string]uint64{}
		at := map[string]uint64{}
		var holes, conditional, late, twice, missing, elsewhere, unanswered int
		for seq := uint64(1); seq < uint64(len(log)); seq++ {
			entry := log[seq]
			if base := known[seq]; base != "" && !entry.present {
				newest[base] = seq
			}
			if !entry.present {
				holes++
				continue
			}
			if entry.onSubject != "" {
				conditional++
				if newest[cutoffOf(entry.onSubject)] > entry.on {
					late++
					t.Errorf("LANDED LATE %s copy=%s: %s at sequence %d holds the condition %d, and the newest cutoff before it is %d", label, h.members[i].name, entry.id, seq, entry.on, newest[cutoffOf(entry.onSubject)])
				}
			}
			if base := cutoffOf(entry.subject); base != "" {
				newest[base] = seq
			}
			if other, seen := at[entry.id]; seen {
				twice++
				t.Errorf("STORED TWICE %s copy=%s: %s at %d and %d", label, h.members[i].name, entry.id, other, seq)
			}
			at[entry.id] = seq
		}
		for _, o := range sent {
			seq, held := at[o.id]
			switch {
			case o.there && !held:
				missing++
				t.Errorf("MISSING %s copy=%s: %s was answered as there and is not in the stream", label, h.members[i].name, o.id)
			case o.there:
			case o.seq == 0 && held:
				unanswered++
			case o.seq == 0:
			case !held:
				missing++
				t.Errorf("MISSING %s copy=%s: %s was answered as stored at %d and is not in the stream", label, h.members[i].name, o.id, o.seq)
			case seq != o.seq:
				elsewhere++
				t.Errorf("ELSEWHERE %s copy=%s: %s was answered as stored at %d and is at %d", label, h.members[i].name, o.id, o.seq, seq)
			}
		}
		differs := 0
		if first == nil {
			first = log
		} else if len(first) != len(log) {
			differs = max(len(first), len(log)) - min(len(first), len(log))
		} else {
			for seq := range log {
				if log[seq] != first[seq] {
					differs++
				}
			}
		}
		if differs > 0 {
			t.Errorf("COPIES DIFFER %s copy=%s: %d messages differ from the first copy read", label, h.members[i].name, differs)
		}
		row("audit %s | copy=%s messages=%d with-condition=%d stored-after-newer-cutoff=%d answered-stored-but-missing=%d at-another-sequence=%d stored-twice=%d stored-but-never-answered=%d holes=%d differs-from-first-copy=%d",
			label, h.members[i].name, len(log)-1, conditional, late, missing, elsewhere, twice, unanswered, holes, differs)
	}
}

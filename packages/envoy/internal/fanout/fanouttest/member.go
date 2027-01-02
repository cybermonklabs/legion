package fanouttest

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// MemberConfig is one server's place.
type MemberConfig struct {
	Server            string
	Archive           File
	Host              string
	Word              string
	Dir               string
	Node, MachineType string
}

// Member runs a server of a rig and reads the machine that it runs on. A rig asks it over HTTP for all
// that it needs of the server beside NATS's own ports, so the server can be on a machine of its own.
type Member struct {
	cfg  MemberConfig
	hold syncHold

	mu      sync.Mutex
	started int
	dir     string
	held    []net.Listener
	conf    memberPorts
	name    string
	server  *memberServer
	watches map[string]func() (any, error)
	busy    int
	asked   time.Time
}

type memberServer struct {
	cmd    *exec.Cmd
	exited chan struct{}
	err    error
}

// File is one that a run read.
type File struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// HashFile is path with its size and its sha256.
func HashFile(path string) (File, error) {
	file, err := os.Open(path)
	if err != nil {
		return File{}, err
	}
	defer file.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, file)
	if err != nil {
		return File{}, fmt.Errorf("read %s: %w", path, err)
	}
	return File{Path: path, Bytes: n, SHA256: hex.EncodeToString(sum.Sum(nil))}, nil
}

// MemberAbout is what a Member says of its server's program and machine. Machine tells one running machine
// from another.
type MemberAbout struct {
	Machine     string `json:"machine"`
	Node        string `json:"node,omitempty"`
	MachineType string `json:"machine_type,omitempty"`
	Program     File   `json:"program"`
	Archive     File   `json:"archive,omitzero"`
}

type memberPorts struct {
	Client  string `json:"client"`
	Cluster string `json:"cluster"`
	Monitor string `json:"monitor"`
}

type memberState struct {
	Ended string `json:"ended,omitempty"`
	Log   string `json:"log,omitempty"`
	Cores string `json:"cores,omitempty"`
}

type memberAsk struct {
	Name         string            `json:"name,omitempty"`
	Cluster      string            `json:"cluster,omitempty"`
	Routes       []string          `json:"routes,omitempty"`
	MaxFileStore int64             `json:"max_file_store,omitempty"`
	Of           string            `json:"of,omitempty"`
	Writers      int               `json:"writers,omitempty"`
	Every        time.Duration     `json:"every,omitempty"`
	For          time.Duration     `json:"for,omitempty"`
	Groups       map[string]string `json:"groups,omitempty"`
	Newest       int64             `json:"newest,omitempty"`
	Firsts       bool              `json:"firsts,omitempty"`
	Held         bool              `json:"held,omitempty"`
	Wait         time.Duration     `json:"wait,omitempty"`
}

const (
	askAbout      = "/about"
	askClock      = "/clock"
	askPorts      = "/ports"
	askStart      = "/start"
	askState      = "/state"
	askLog        = "/log"
	askStop       = "/stop"
	askTimeWrites = "/time-writes"
	askWatch      = "/watch"
	askWatched    = "/watched"
	askFiles      = "/files"
	askDrop       = "/drop"
	askSlow       = "/slow"

	ofDisk = "disk"
	ofUse  = "use"
)

// ServeMember answers for a new Member at the address listen until ctx ends or nobody has asked anything
// for idle, and then stops its server.
func ServeMember(ctx context.Context, listen string, cfg MemberConfig, idle time.Duration, log io.Writer) error {
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	member := NewMember(cfg)
	server := &http.Server{Handler: member}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	fmt.Fprintf(log, "pace server: answers at %s\n", listener.Addr())
	for {
		select {
		case <-ctx.Done():
			fmt.Fprintln(log, "pace server: told to end")
		case err := <-served:
			return errors.Join(err, member.Stop())
		case <-time.After(min(idle/4, time.Second)):
			if member.Idle() < idle {
				continue
			}
			fmt.Fprintf(log, "pace server: nobody asked anything for %s\n", idle)
		}
		return errors.Join(server.Close(), member.Stop())
	}
}

// NewMember is a Member that has no server yet.
func NewMember(cfg MemberConfig) *Member {
	return &Member{cfg: cfg, watches: map[string]func() (any, error){}, asked: time.Now()}
}

const wordHeader = "Pace-Word"

func (m *Member) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if m.cfg.Word == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get(wordHeader)), []byte(m.cfg.Word)) != 1 {
		http.Error(w, "the request does not hold this member's word", http.StatusForbidden)
		return
	}
	m.count(1)
	defer m.count(-1)
	var ask memberAsk
	if err := json.NewDecoder(r.Body).Decode(&ask); err != nil {
		http.Error(w, fmt.Sprintf("read what is asked: %v", err), http.StatusBadRequest)
		return
	}
	answer, err := m.answer(r.Context(), r.URL.Path, ask)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

func (m *Member) answer(ctx context.Context, what string, ask memberAsk) (any, error) {
	switch what {
	case askAbout:
		return m.about()
	case askClock:
		return time.Now(), nil
	case askPorts:
		return m.prepare(ask.Name)
	case askStart:
		return nil, m.start(ask)
	case askState:
		return m.state()
	case askLog:
		m.mu.Lock()
		defer m.mu.Unlock()
		log, err := os.ReadFile(filepath.Join(m.dir, "nats.log"))
		return string(log), err
	case askStop:
		return nil, m.Stop()
	case askTimeWrites:
		if ask.Writers < 1 || ask.Every <= 0 {
			return nil, fmt.Errorf("%d writers with a write every %s: want both above 0", ask.Writers, ask.Every)
		}
		timing, stop := context.WithTimeout(ctx, ask.For)
		defer stop()
		timed, err := timeSyncs(timing, m.cfg.Dir, m.holdOf(ask), ask.Writers, ask.Every)
		return syncTimes(timed), err
	case askFiles:
		return m.files(ask)
	case askDrop:
		return nil, m.drop(ask)
	case askSlow:
		if !ask.Held {
			return nil, nil
		}
		m.hold.wait.Store(int64(ask.Wait))
		return nil, m.hold.run(func() error { return nil })
	case askWatch:
		return nil, m.watch(ask)
	case askWatched:
		m.mu.Lock()
		stop := m.watches[ask.Of]
		delete(m.watches, ask.Of)
		m.mu.Unlock()
		if stop == nil {
			return nil, fmt.Errorf("nothing watches the %s", ask.Of)
		}
		return stop()
	}
	return nil, fmt.Errorf("%s is nothing that can be asked", what)
}

func (m *Member) count(by int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.busy += by
	m.asked = time.Now()
}

// Idle is how long nobody has asked anything.
func (m *Member) Idle() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.busy > 0 {
		return 0
	}
	return time.Since(m.asked)
}

func machineID() (string, error) {
	id, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(id)), err
}

func (m *Member) about() (MemberAbout, error) {
	about := MemberAbout{Node: m.cfg.Node, MachineType: m.cfg.MachineType, Archive: m.cfg.Archive}
	var err error
	if about.Machine, err = machineID(); err != nil {
		return about, err
	}
	about.Program, err = HashFile(m.cfg.Server)
	return about, err
}

func (m *Member) prepare(name string) (memberPorts, error) {
	if err := m.Stop(); err != nil {
		return memberPorts{}, err
	}
	m.hold.failed.Store(nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.started++
	m.name, m.dir = name, filepath.Join(m.cfg.Dir, fmt.Sprintf("start%d", m.started))
	if err := os.MkdirAll(m.cfg.Dir, 0o700); err != nil {
		return m.conf, err
	}
	if err := os.Mkdir(m.dir, 0o700); err != nil {
		return m.conf, fmt.Errorf("make an empty store: %w", err)
	}
	for _, address := range []*string{&m.conf.Client, &m.conf.Cluster, &m.conf.Monitor} {
		l, err := net.Listen("tcp", net.JoinHostPort(m.cfg.Host, "0"))
		if err != nil {
			return m.conf, err
		}
		m.held = append(m.held, l)
		*address = l.Addr().String()
	}
	return m.conf, nil
}

func (m *Member) holdOf(ask memberAsk) *syncHold {
	if ask.Held {
		return &m.hold
	}
	return nil
}

func (m *Member) start(ask memberAsk) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.held) == 0 {
		return errors.New("no ports are held for a server")
	}
	m.release()
	var quoted []string
	for _, route := range ask.Routes {
		quoted = append(quoted, strconv.Quote("nats-route://"+route))
	}
	conf := filepath.Join(m.dir, "nats.conf")
	if err := os.WriteFile(conf, []byte(memberConfig(m.name, m.conf.Client, m.conf.Monitor, filepath.Join(m.dir, "store"), ask.MaxFileStore, ask.Cluster, m.conf.Cluster, quoted)), 0o600); err != nil {
		return err
	}
	log, err := os.Create(filepath.Join(m.dir, "nats.log"))
	if err != nil {
		return err
	}
	cmd := exec.Command(m.cfg.Server, "-c", conf)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "NATS_") })
	cmd.Stdout, cmd.Stderr = log, log
	if err := errors.Join(m.holdOf(ask).run(cmd.Start), log.Close()); err != nil {
		return fmt.Errorf("start the server: %w", err)
	}
	server := &memberServer{cmd: cmd, exited: make(chan struct{})}
	m.server = server
	go func() {
		server.err = cmd.Wait()
		close(server.exited)
	}()
	return nil
}

func (m *Member) release() {
	for _, l := range m.held {
		_ = l.Close()
	}
	m.held = nil
}

func (m *Member) running() (*memberServer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.server == nil {
		return nil, errors.New("no server was started")
	}
	return m.server, nil
}

func (m *Member) state() (memberState, error) {
	if err := m.hold.failure(); err != nil {
		return memberState{}, err
	}
	server, err := m.running()
	if err != nil {
		return memberState{}, err
	}
	cores, err := AllowedCores(fmt.Sprintf("/proc/%d/status", server.cmd.Process.Pid))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		<-server.exited
	}
	select {
	case <-server.exited:
		ended := "exit status 0"
		if server.err != nil {
			ended = server.err.Error()
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		log, _ := os.ReadFile(filepath.Join(m.dir, "nats.log"))
		return memberState{Ended: ended, Log: lastLines(string(log), 20)}, nil
	default:
		return memberState{Cores: cores}, err
	}
}

func (m *Member) watch(ask memberAsk) error {
	of := ask.Of
	var stop func() (any, error)
	switch of {
	case ofDisk:
		watched, err := watchDisk(m.cfg.Dir, m.holdOf(ask))
		if err != nil {
			return err
		}
		stop = func() (any, error) { return watched() }
	case ofUse:
		server, err := m.running()
		if err != nil {
			return err
		}
		watched, err := watchUse(m.name, server.cmd.Process.Pid)
		if err != nil {
			return err
		}
		stop = func() (any, error) { return watched() }
	default:
		return fmt.Errorf("%q is nothing that can be watched", of)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.watches[of] != nil {
		_, _ = stop()
		return fmt.Errorf("the %s is watched already", of)
	}
	m.watches[of] = stop
	return nil
}

// Stop ends each watch, and stops the server with SIGTERM, and with SIGKILL after 30 seconds.
func (m *Member) Stop() error {
	m.hold.wait.Store(0)
	m.mu.Lock()
	server, watches := m.server, m.watches
	m.server, m.watches = nil, map[string]func() (any, error){}
	m.release()
	m.mu.Unlock()
	for _, stop := range watches {
		_, _ = stop()
	}
	if server == nil {
		return nil
	}
	_ = server.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-server.exited:
	case <-time.After(30 * time.Second):
		_ = server.cmd.Process.Kill()
		<-server.exited
		return errors.New("the server did not stop within 30 s, and was killed")
	}
	return nil
}

package tlstimeout

import (
	"cmp"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/redact"
)

// Recorder writes the record of a TLS handshake timeout, or of the stall the Legion leak guard's
// own bound meets before it (Event), at the moment it is met (RecordContext). Client, Stderr, Start
// and ChildCPU are a caller's own (`legion` sets ChildCPU for the real gh `legion gh` ran); every
// other field is a seam a test fills and the binaries leave zero.
type Recorder struct {
	Client     string
	Stderr     io.Writer
	Start      func(cmd *exec.Cmd) (done func(), err error)
	Curl       string
	StampDir   string
	Bound      time.Duration
	Now        func() time.Time
	CgroupRoot string
	ChildCPU   func() (user, sys time.Duration, ok bool)
}

// Record is RecordContext of a TLS handshake timeout (HandshakeTimeout) under a context that never
// ends, for a caller with no end of its own to stop the probes at: the HTTP transports
// (Transport).
func (r *Recorder) Record(host string) { r.RecordContext(context.Background(), host, HandshakeTimeout) }

// Event is what a record is made for, one of two events, which the record's line names in the key
// after the host (event=):
//
//   - HandshakeTimeout, `handshake_timeout`, the zero Event: a Go client's own `net/http: TLS
//     handshake timeout`, as the HTTP transports meet it (Transport) and as `legion gh` reads it
//     off the line gh prints for it (HostInLine).
//   - GuardBound, `guard_bound`: the Legion leak guard's own bound (8 s, and not one a caller's
//     deadline shortened) stopping its gh read of a repository's visibility before GitHub sent
//     any answer. It is the same fault met sooner: gh prints its timeout only once net/http's 10 s
//     have run out, so the guard, which then reads with curl, stops gh before gh could print it,
//     and a push, whose only Go TLS client is that read, would otherwise record nothing.
type Event int

const (
	HandshakeTimeout Event = iota
	GuardBound
)

func (e Event) word() string {
	switch e {
	case HandshakeTimeout:
		return "handshake_timeout"
	case GuardBound:
		return "guard_bound"
	default:
		return "-"
	}
}

const (
	defaultCurl   = "/usr/bin/curl"
	defaultBound  = 5 * time.Second
	defaultEvery  = time.Minute
	defaultCgroup = "/sys/fs/cgroup"
	lineBytes     = 2048
)

var probeTemplate = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	ForceAttemptHTTP2:     true,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: time.Second,
	DisableKeepAlives:     true,
}

var probeDialer = &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}

func clientWord(client string) bool {
	if client == "" {
		return false
	}
	for _, r := range client {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func (r *Recorder) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Recorder) bound() time.Duration {
	if r.Bound > 0 {
		return r.Bound
	}
	return defaultBound
}

func (r *Recorder) curl() string { return cmp.Or(r.Curl, defaultCurl) }

func (r *Recorder) stampDir() string {
	return cmp.Or(r.StampDir, filepath.Join(os.TempDir(), "legion-tls-timeout"))
}

func (r *Recorder) cgroupRoot() string { return cmp.Or(r.CgroupRoot, defaultCgroup) }

type observed struct {
	goProbe goPhases
	curl    curlPhases
	self    cpuFigures
	child   *cpuFigures
	cgroup  cgroupFigures
	bound   time.Duration
	at      time.Time
}

type moment struct {
	at   time.Duration
	seen bool
}

func (m moment) word() string {
	if !m.seen {
		return "-"
	}
	return secondsWord(m.at)
}

type goPhases struct {
	dns, connect, tlsStart, tlsDone moment
	version, curve                  string
	said                            string
}

type goProbe struct {
	started   time.Time
	mu        sync.Mutex
	ended     bool
	connected bool
	phases    goPhases
}

func newGoProbe(started time.Time) *goProbe { return &goProbe{started: started} }

func (p *goProbe) at(m *moment) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ended {
		*m = moment{at: time.Since(p.started), seen: true}
	}
}

func (p *goProbe) trace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		DNSDone: func(httptrace.DNSDoneInfo) { p.at(&p.phases.dns) },
		ConnectDone: func(_, _ string, err error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.ended || p.connected {
				return
			}
			p.phases.connect = moment{at: time.Since(p.started), seen: true}
			p.connected = err == nil
		},
		TLSHandshakeStart: func() { p.at(&p.phases.tlsStart) },
		TLSHandshakeDone: func(state tls.ConnectionState, err error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.ended {
				return
			}
			p.phases.tlsDone = moment{at: time.Since(p.started), seen: true}
			if err == nil {
				p.phases.version = strings.ReplaceAll(tls.VersionName(state.Version), " ", "")
				p.phases.curve = state.CurveID.String()
			}
		},
	}
}

func (p *goProbe) end() goPhases {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = true
	return p.phases
}

func probeGo(ctx context.Context, host string, started time.Time) goPhases {
	transport := probeTemplate.Clone()
	var mu sync.Mutex
	var dialed []net.Conn
	transport.DialContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
		dialCtx, cancel := context.WithCancel(dialCtx)
		defer cancel()
		defer context.AfterFunc(ctx, cancel)()
		conn, err := probeDialer.DialContext(dialCtx, network, address)
		if conn != nil {
			mu.Lock()
			dialed = append(dialed, conn)
			mu.Unlock()
		}
		return conn, err
	}
	probe := newGoProbe(started)
	address := "https://" + host + "/"
	request, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, probe.trace()), http.MethodGet, address, nil)
	if err == nil {
		var response *http.Response
		if response, err = transport.RoundTrip(request); response != nil {
			_ = response.Body.Close()
		}
	}
	phases := probe.end()
	mu.Lock()
	for _, conn := range dialed {
		_ = conn.Close()
	}
	mu.Unlock()
	transport.CloseIdleConnections()
	if err != nil {
		phases.said = redact.Cause(err, address).Error()
	}
	return phases
}

type curlPhases struct {
	timings [4]moment
	exit    int
	exited  bool
}

const curlWrites = "%{time_namelookup} %{time_connect} %{time_appconnect} %{time_total}"

const curlOutBytes = 256

const curlMargin = 500 * time.Millisecond

func probeCurl(ctx context.Context, start func(*exec.Cmd) (func(), error), curl, host string, bound time.Duration) curlPhases {
	ctx, cancel := context.WithTimeout(ctx, bound+curlMargin)
	defer cancel()
	command := exec.CommandContext(ctx, curl, "-q", "--no-netrc", "--globoff", "-sS", "-o", os.DevNull,
		"--max-time", strconv.FormatFloat(bound.Seconds(), 'f', -1, 64), "-w", curlWrites, "https://"+host+"/")
	command.Env = curlEnviron(os.Environ())
	out := &cappedBuffer{max: curlOutBytes}
	command.Stdout = out
	command.WaitDelay = 250 * time.Millisecond
	if done, err := start(command); err == nil {
		_ = command.Wait()
		done()
	}
	var seen curlPhases
	if state := command.ProcessState; state != nil && state.Exited() {
		seen.exit, seen.exited = state.ExitCode(), true
	}
	if fields := strings.Fields(string(out.data)); len(fields) == len(seen.timings) {
		for i, field := range fields {
			value, err := strconv.ParseFloat(field, 64)
			if err == nil && value > 0 {
				seen.timings[i] = moment{at: time.Duration(value * float64(time.Second)), seen: true}
			}
		}
	}
	return seen
}

var curlProxyNames = map[string]bool{
	"http_proxy": true, "HTTP_PROXY": true, "https_proxy": true, "HTTPS_PROXY": true,
	"all_proxy": true, "ALL_PROXY": true, "no_proxy": true, "NO_PROXY": true,
}

func curlEnviron(environ []string) []string {
	var kept []string
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		switch {
		case name == "PATH" || name == "HOME" || name == "TMPDIR":
			kept = append(kept, entry)
		case curlProxyNames[name] && value != "" && !strings.Contains(value, "@"):
			kept = append(kept, entry)
		}
	}
	return kept
}

type cappedBuffer struct {
	max  int
	data []byte
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - len(b.data); room > 0 {
		b.data = append(b.data, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

type cpuFigures struct {
	user, sys time.Duration
	ok        bool
}

type cgroupFigures struct {
	quota, period, usage, pids string
}

func readCgroup(root string) cgroupFigures {
	var c cgroupFigures
	if limit, ok := readText(filepath.Join(root, "cpu.max")); ok {
		if fields := strings.Fields(limit); len(fields) == 2 {
			c.quota, c.period = quotaWord(fields[0]), countWord(fields[1])
		}
	} else {
		quota, _ := readText(filepath.Join(root, "cpu", "cpu.cfs_quota_us"))
		period, _ := readText(filepath.Join(root, "cpu", "cpu.cfs_period_us"))
		c.quota, c.period = quotaWord(quota), countWord(period)
	}
	if stat, ok := readText(filepath.Join(root, "cpu.stat")); ok {
		for line := range strings.Lines(stat) {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), "usage_usec "); ok {
				c.usage = usageWord(value, time.Microsecond)
			}
		}
	} else if usage, ok := readText(filepath.Join(root, "cpuacct", "cpuacct.usage")); ok {
		c.usage = usageWord(usage, time.Nanosecond)
	}
	pids, ok := readText(filepath.Join(root, "pids.current"))
	if !ok {
		pids, _ = readText(filepath.Join(root, "pids", "pids.current"))
	}
	c.pids = countWord(pids)
	return c
}

func readText(path string) (string, bool) {
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 4096))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(data)), true
}

func countWord(text string) string {
	if _, err := strconv.ParseUint(text, 10, 64); err != nil {
		return ""
	}
	return text
}

func quotaWord(text string) string {
	if text == "max" || text == "-1" {
		return "max"
	}
	return countWord(text)
}

func usageWord(text string, unit time.Duration) string {
	value, err := strconv.ParseUint(strings.TrimSpace(text), 10, 64)
	if err != nil {
		return ""
	}
	return strconv.FormatFloat(float64(value)*unit.Seconds(), 'f', 3, 64)
}

func secondsWord(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', 3, 64)
}

func figure(word string) string {
	if word == "" {
		return "-"
	}
	return word
}

func cpuWords(c cpuFigures) (string, string) {
	if !c.ok {
		return "-", "-"
	}
	return secondsWord(c.user), secondsWord(c.sys)
}

func printedHost(host string) string {
	if plainHost(host) {
		return host
	}
	return strconv.Quote(host)
}

func recordLine(client, host string, event Event, seen observed) string {
	exit := "-"
	if seen.curl.exited {
		exit = strconv.Itoa(seen.curl.exit)
	}
	selfUser, selfSys := cpuWords(seen.self)
	pairs := func(said string) string {
		var b strings.Builder
		write := func(key, value string) {
			b.WriteByte(' ')
			b.WriteString(key)
			b.WriteByte('=')
			b.WriteString(value)
		}
		b.WriteString(client + ": tls handshake timeout recorded:")
		write("host", host)
		write("event", event.word())
		write("go_dns_s", seen.goProbe.dns.word())
		write("go_connect_s", seen.goProbe.connect.word())
		write("go_tls_start_s", seen.goProbe.tlsStart.word())
		write("go_tls_done_s", seen.goProbe.tlsDone.word())
		write("go_tls_version", figure(seen.goProbe.version))
		write("go_tls_curve", figure(seen.goProbe.curve))
		if said == "" {
			write("go_error", "-")
		} else {
			write("go_error", strconv.Quote(said))
		}
		for i, key := range []string{"curl_namelookup_s", "curl_connect_s", "curl_appconnect_s", "curl_total_s"} {
			write(key, seen.curl.timings[i].word())
		}
		write("curl_exit", exit)
		write("proc_user_s", selfUser)
		write("proc_sys_s", selfSys)
		if seen.child != nil {
			user, sys := cpuWords(*seen.child)
			write("child_user_s", user)
			write("child_sys_s", sys)
		}
		write("cpu_quota_us", figure(seen.cgroup.quota))
		write("cpu_period_us", figure(seen.cgroup.period))
		write("cpu_usage_s", figure(seen.cgroup.usage))
		write("pids", figure(seen.cgroup.pids))
		write("bound_s", secondsWord(seen.bound))
		write("at", seen.at.UTC().Format(time.RFC3339))
		b.WriteByte('\n')
		return b.String()
	}
	said := seen.goProbe.said
	line := pairs(said)
	if len(line) > lineBytes && said != "" {
		said = cutToQuote(said, lineBytes-(len(line)-len(strconv.Quote(said))))
		line = pairs(said)
	}
	return line
}

func cutToQuote(said string, room int) string {
	used := len(`""`)
	for i := 0; i < len(said); {
		_, size := utf8.DecodeRuneInString(said[i:])
		if used += len(strconv.Quote(said[i:i+size])) - len(`""`); used > room {
			return said[:i]
		}
		i += size
	}
	return said
}

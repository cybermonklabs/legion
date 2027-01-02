package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/listenerclient"
)

type stackFile struct {
	Name          string     `json:"name"`
	Root          string     `json:"root"`
	DispatchToken string     `json:"dispatch_token"`
	ListenerToken string     `json:"listener_token"`
	Ports         stackPorts `json:"ports"`
	PIDs          stackPIDs  `json:"pids"`
	PGDirect      bool       `json:"pg_direct"`
	EnvoyRTT      string     `json:"envoy_rtt"`
}

type stackPorts struct {
	Postgres    int `json:"postgres"`
	Proxy       int `json:"proxy"`
	ProxyStats  int `json:"proxy_stats"`
	NATS        int `json:"nats"`
	NATSMonitor int `json:"nats_monitor"`
	Listener    int `json:"listener"`
	RoleService int `json:"role_service"`
	Dispatch    int `json:"dispatch"`
	Pprof       int `json:"pprof"`

	Metrics json.RawMessage `json:"metrics,omitempty"`
}

type stackPIDs struct {
	Postgres    int `json:"postgres"`
	Proxy       int `json:"proxy"`
	NATS        int `json:"nats"`
	Calloutd    int `json:"calloutd"`
	Listener    int `json:"listener"`
	RoleService int `json:"role_service"`
	EnvoyProxy  int `json:"envoy_proxy"`
	Dispatch    int `json:"dispatch"`
}

func (p stackPIDs) byName() map[string]int {
	return map[string]int{
		"postgres": p.Postgres, "proxy": p.Proxy, "nats": p.NATS, "calloutd": p.Calloutd,
		"listener": p.Listener, "role_service": p.RoleService, "envoy_proxy": p.EnvoyProxy, "dispatch": p.Dispatch,
	}
}

func loadStack(path string) (*stackFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st stackFile
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("stack file %s: %w", path, err)
	}
	missing := []string{}
	for _, field := range []struct {
		name  string
		empty bool
	}{
		{"name", st.Name == ""}, {"dispatch_token", st.DispatchToken == ""}, {"listener_token", st.ListenerToken == ""},
		{"ports.postgres", st.Ports.Postgres == 0}, {"ports.nats", st.Ports.NATS == 0},
		{"ports.nats_monitor", st.Ports.NATSMonitor == 0}, {"ports.listener", st.Ports.Listener == 0},
		{"ports.dispatch", st.Ports.Dispatch == 0}, {"ports.pprof", st.Ports.Pprof == 0},
	} {
		if field.empty {
			missing = append(missing, field.name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("stack file %s lacks %s", path, strings.Join(missing, ", "))
	}
	return &st, nil
}

func warnRetiredStackKeys(path string, st *stackFile) {
	if st == nil || len(st.Ports.Metrics) == 0 {
		return
	}
	slog.Warn("loadgen: ports.metrics is retired. Read ports.dispatch instead. Dispatch serves /metrics on its API port.",
		"file", path, "field", "ports.metrics", "replacement", "ports.dispatch", "would_refuse", true)
}

type endpoints struct {
	dispatch, listener, nats, natsMon, pprof, pg string
	metrics                                      string
	token, listenerToken                         string
	natsServerName                               string
	pids                                         map[string]int
	stack                                        string
	pgDirect                                     bool
	envoyRTT                                     string
	proxyStats                                   string
}

type endpointFlags struct {
	stack                                   string
	url, listener, nats, natsMon, pprof, pg string
	metrics                                 string
	pgGiven                                 argvFlag
	token, listenerToken                    string
	tokenGiven, listenerTokenGiven          removedFlag
	tokenFile, listenerTokenFile, pgFile    string
	natsServerName                          string
	allowForeign                            bool
}

func (f *endpointFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.stack, "stack", "", "stack.json path (default $LOADTEST_ROOT/stack.json)")
	fs.StringVar(&f.url, "url", "", "Dispatch base URL (default: the stack's; required with -allow-foreign)")
	fs.StringVar(&f.listener, "listener", "", "listener base URL (default: the stack's; required with -allow-foreign)")
	fs.StringVar(&f.nats, "nats", "", "NATS URL (default: the stack's; required with -allow-foreign)")
	fs.StringVar(&f.natsMon, "nats-mon", "", "NATS monitoring URL (default: the stack's; required with -allow-foreign)")
	fs.StringVar(&f.pprof, "pprof", "", "Dispatch pprof base URL (default: the stack's; required with -allow-foreign)")
	fs.StringVar(&f.metrics, "metrics", "", "Dispatch base URL that serves /metrics (default: the stack's Dispatch API; optional with -allow-foreign)")
	f.pgGiven.register(fs, "pg", &f.pg, pgValueRefusal, "direct Postgres URL of the dispatch database, with no password in it (default: the stack's; required with -allow-foreign, or -pg-file)")
	fs.StringVar(&f.pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.StringVar(&f.tokenFile, "token-file", "", "file holding the Dispatch agent bearer (default: the stack's; required with -allow-foreign)")
	fs.StringVar(&f.listenerTokenFile, "listener-token-file", "", "file holding the listener bearer (default: the stack's; required with -allow-foreign)")
	f.tokenGiven.register(fs, "token", "-token-file")
	f.listenerTokenGiven.register(fs, "listener-token", "-listener-token-file")
	fs.StringVar(&f.natsServerName, "nats-server-name", "", "with -allow-foreign: the NATS server_name to expect (empty skips the check)")
	fs.BoolVar(&f.allowForeign, "allow-foreign", false, "target another stack, such as a cluster copy: nothing then comes from stack.json, and each endpoint and token flag but -metrics is required")
}

type removedFlag struct {
	flag, fileFlag string
	given          bool
}

func (r *removedFlag) String() string   { return "" }
func (r *removedFlag) Set(string) error { r.given = true; return nil }

func (r *removedFlag) register(fs *flag.FlagSet, name, fileFlag string) {
	r.flag, r.fileFlag = "-"+name, fileFlag
	fs.Var(r, name, "removed, and refused: give "+fileFlag+" instead, since a value on the command line is readable by every user of the machine")
}

func (r *removedFlag) refusal() error {
	if !r.given {
		return nil
	}
	return r.refusalOf("")
}

func (r *removedFlag) refusalOf(string) error {
	return &removedFlagError{Flag: r.flag, FileFlag: r.fileFlag}
}

type argvFlag struct {
	value   *string
	check   func(string) error
	refused error
}

func (a *argvFlag) String() string {
	if a.value == nil {
		return ""
	}
	return *a.value
}

func (a *argvFlag) Set(v string) error {
	*a.value = v
	if a.refused == nil {
		a.refused = a.check(v)
	}
	return nil
}

func (a *argvFlag) register(fs *flag.FlagSet, name string, value *string, check func(string) error, usage string) {
	a.value, a.check = value, check
	fs.Var(a, name, usage)
}

func (a *argvFlag) refusal() error { return a.refused }

func (a *argvFlag) refusalOf(v string) error { return a.check(v) }

type commandLineForm interface {
	refusal() error
	refusalOf(value string) error
}

func parseArgs(fs *flag.FlagSet, args []string) error {
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	var refused error
	fs.VisitAll(func(f *flag.Flag) {
		if form, ok := f.Value.(commandLineForm); ok && refused == nil {
			refused = form.refusal()
		}
	})
	if refused != nil {
		return refused
	}
	rest := fs.Args()
	for i, arg := range rest {
		name, value, hasValue, ok := flagIn(arg)
		if !ok {
			continue
		}
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		form, ok := f.Value.(commandLineForm)
		if !ok {
			continue
		}
		if !hasValue && i+1 < len(rest) {
			value = rest[i+1]
		}
		if err := form.refusalOf(value); err != nil {
			return err
		}
	}
	return nil
}

func flagIn(arg string) (name, value string, hasValue, ok bool) {
	s, found := strings.CutPrefix(arg, "-")
	if !found {
		return "", "", false, false
	}
	s = strings.TrimPrefix(s, "-")
	if s == "" || s[0] == '-' || s[0] == '=' {
		return "", "", false, false
	}
	name, value, hasValue = strings.Cut(s, "=")
	return name, value, hasValue, true
}

type credentialFile struct {
	flag, fileFlag, path string
	value                *string
}

func readCredentials(creds ...credentialFile) error {
	for _, c := range creds {
		if c.path == "" {
			continue
		}
		if *c.value != "" {
			return &bothCredentialFormsError{Flag: c.flag, FileFlag: c.fileFlag}
		}
		b, err := os.ReadFile(c.path)
		if err != nil {
			return fmt.Errorf("%s: %w", c.fileFlag, err)
		}
		v := strings.TrimRightFunc(string(b), unicode.IsSpace)
		if v == "" {
			return fmt.Errorf("%s %s holds no credential: the file is empty", c.fileFlag, c.path)
		}
		*c.value = v
	}
	return nil
}

func (f *endpointFlags) readCredentialFiles() error {
	return readCredentials(
		credentialFile{"-token", "-token-file", f.tokenFile, &f.token},
		credentialFile{"-listener-token", "-listener-token-file", f.listenerTokenFile, &f.listenerToken},
		credentialFile{"-pg", "-pg-file", f.pgFile, &f.pg},
	)
}

type removedFlagError struct {
	Flag, FileFlag string
}

func (e *removedFlagError) Error() string {
	return fmt.Sprintf("%s is removed: a value on the command line is readable by every user of the machine (/proc/<pid>/cmdline), so give the credential in a file of mode 600 with %s <path>", e.Flag, e.FileFlag)
}

type pgPasswordError struct {
	Flag, FileFlag string
}

func (e *pgPasswordError) Error() string {
	return fmt.Sprintf("%s sets a password, and a value on the command line is readable by every user of the machine (/proc/<pid>/cmdline): give the connection string in a file of mode 600 with %s <path>, or give %s one with no password in it", e.Flag, e.FileFlag, e.Flag)
}

var pgPasswordKey = regexp.MustCompile(`(?i)(^|[^a-z0-9_])(ssl)?password[\t\n\v\f\r ]*=`)

func pgValueRefusal(raw string) error {
	if pgUserinfoPassword(raw) || pgPasswordKey.MatchString(percentDecoded(raw)) {
		return &pgPasswordError{Flag: "-pg", FileFlag: "-pg-file"}
	}
	return nil
}

func pgUserinfoPassword(raw string) bool {
	p, ok := strings.CutPrefix(raw, "postgresql://")
	if !ok {
		if p, ok = strings.CutPrefix(raw, "postgres://"); !ok {
			return false
		}
	}
	i := strings.IndexAny(p, "@/")
	if i < 0 || p[i] != '@' {
		return false
	}
	_, password, _ := strings.Cut(p[:i], ":")
	return password != ""
}

func percentDecoded(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

type bothCredentialFormsError struct {
	Flag, FileFlag string
}

func (e *bothCredentialFormsError) Error() string {
	return fmt.Sprintf("%s and %s both give the same credential; pass one of them", e.Flag, e.FileFlag)
}

var urlFlags = []string{"-url", "-listener", "-nats", "-nats-mon", "-pprof", "-metrics", "-pg"}

func redactURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" {
		return redacted
	}
	return withoutCredentials(u).String()
}

func redactEndpoint(flag, raw string) string {
	if flag == "-pg" {
		return redactPG(raw)
	}
	if flag != "-nats" {
		return redactURL(raw)
	}
	servers := strings.Split(raw, ",")
	for i, server := range servers {
		u, scheme, err := parseNATSServer(server)
		if err != nil {
			servers[i] = redacted
			continue
		}
		servers[i] = withoutCredentials(u).String()
		if !scheme {
			servers[i] = strings.TrimPrefix(servers[i], natsScheme)
		}
	}
	return strings.Join(servers, ",")
}

func withoutCredentials(u *url.URL) *url.URL {
	u.User = nil
	if q := u.Query(); q.Has("password") {
		q.Del("password")
		u.RawQuery = q.Encode()
	}
	return u
}

func parsePG(raw string) (config *pgconn.Config, ok bool) {
	if !strings.HasPrefix(raw, "postgres://") && !strings.HasPrefix(raw, "postgresql://") {
		return nil, false
	}
	config, err := pgconn.ParseConfig(raw)
	return config, err == nil
}

func redactPG(raw string) string {
	config, ok := parsePG(raw)
	if !ok {
		return redacted
	}
	addrs := []string{net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port)))}
	for _, fb := range config.Fallbacks {
		addrs = append(addrs, net.JoinHostPort(fb.Host, strconv.Itoa(int(fb.Port))))
	}
	return "postgres://" + strings.Join(slices.Compact(addrs), ",") + "/" + url.PathEscape(config.Database)
}

const natsScheme = "nats://"

func parseNATSServer(server string) (u *url.URL, scheme bool, err error) {
	server = strings.TrimSpace(server)
	scheme = strings.Contains(server, "://")
	if !scheme {
		server = natsScheme + server
	}
	u, err = url.Parse(server)
	return u, scheme, err
}

func isEndpointURL(flag, v string) bool {
	switch flag {
	case "-pg":
		_, ok := parsePG(v)
		return ok
	case "-nats":
		for _, server := range strings.Split(v, ",") {
			if u, _, err := parseNATSServer(server); err != nil || u.Host == "" {
				return false
			}
		}
		return true
	default:
		u, err := url.Parse(strings.TrimSpace(v))
		return err == nil && u.Scheme != "" && u.Host != ""
	}
}

type foreignFlagError struct {
	Flag string
}

func (e *foreignFlagError) Error() string {
	return fmt.Sprintf("%s differs from stack.json; it would target something other than the local stack, so it is refused (pass -allow-foreign to target another stack on purpose)", e.Flag)
}

type missingForeignFlagError struct {
	Flag string
	All  []string
}

func (e *missingForeignFlagError) Error() string {
	return fmt.Sprintf("%s is required with -allow-foreign: a foreign run takes no endpoint or token from stack.json, so give every one of %s", e.Flag, strings.Join(e.All, ", "))
}

func (f endpointFlags) resolve() (endpoints, error) {
	path := f.stack
	if path == "" {
		path = filepath.Join(loadtestRoot(), "stack.json")
	}
	st, err := loadStack(path)
	if err != nil {
		if !f.allowForeign || f.stack != "" || !errors.Is(err, fs.ErrNotExist) {
			return endpoints{}, fmt.Errorf("read stack: %w", err)
		}
	}
	warnRetiredStackKeys(path, st)
	e, err := resolveEndpoints(f, st)
	e.stack = path
	return e, err
}

func resolveEndpoints(f endpointFlags, st *stackFile) (endpoints, error) {
	if st == nil && !f.allowForeign {
		return endpoints{}, fmt.Errorf("no stack.json, and -allow-foreign is not set")
	}
	if err := f.readCredentialFiles(); err != nil {
		return endpoints{}, err
	}
	var e endpoints
	var sv stackFile
	if st != nil {
		sv = *st
		e.pgDirect = st.PGDirect && !f.allowForeign
		if !f.allowForeign {
			e.envoyRTT = st.EnvoyRTT
		}
	}
	local := func(scheme string, port int) string { return fmt.Sprintf("%s://127.0.0.1:%d", scheme, port) }
	fields := []struct {
		flag, given, stack string
		dst                *string
		optional           bool
	}{
		{"-url", strings.TrimRight(f.url, "/"), local("http", sv.Ports.Dispatch), &e.dispatch, false},
		{"-listener", strings.TrimRight(f.listener, "/"), local("http", sv.Ports.Listener), &e.listener, false},
		{"-nats", f.nats, local("nats", sv.Ports.NATS), &e.nats, false},
		{"-nats-mon", strings.TrimRight(f.natsMon, "/"), local("http", sv.Ports.NATSMonitor), &e.natsMon, false},
		{"-pprof", strings.TrimRight(f.pprof, "/"), local("http", sv.Ports.Pprof), &e.pprof, false},
		{"-metrics", strings.TrimRight(f.metrics, "/"), local("http", sv.Ports.Dispatch), &e.metrics, true},
		{"-pg", f.pg, fmt.Sprintf("postgres://postgres@127.0.0.1:%d/dispatch?sslmode=disable", sv.Ports.Postgres), &e.pg, false},
		{"-token-file", f.token, sv.DispatchToken, &e.token, false},
		{"-listener-token-file", f.listenerToken, sv.ListenerToken, &e.listenerToken, false},
	}
	var all []string
	for _, field := range fields {
		if !field.optional {
			all = append(all, field.flag)
		}
	}
	for _, field := range fields {
		switch {
		case f.allowForeign && field.given == "" && field.optional:
		case f.allowForeign && field.given == "":
			return endpoints{}, &missingForeignFlagError{Flag: field.flag, All: all}
		case !f.allowForeign && field.given != "" && field.given != field.stack:
			return endpoints{}, &foreignFlagError{Flag: field.flag}
		case field.given != "":
			if slices.Contains(urlFlags, field.flag) && !isEndpointURL(field.flag, field.given) {
				if field.flag == "-pg" {
					return endpoints{}, errors.New("-pg is not a postgres:// or postgresql:// URL that pgx accepts")
				}
				return endpoints{}, fmt.Errorf("%s is not a URL with a scheme and a host (for -nats, a comma-separated list of servers)", field.flag)
			}
			*field.dst = field.given
		default:
			*field.dst = field.stack
		}
	}
	if f.natsServerName != "" && !f.allowForeign {
		return endpoints{}, fmt.Errorf("-nats-server-name applies only with -allow-foreign; the stack's name is expected otherwise")
	}
	e.pids = map[string]int{}
	if f.allowForeign {
		e.natsServerName = f.natsServerName
		return e, nil
	}
	e.natsServerName = st.Name
	if st.Ports.ProxyStats > 0 {
		e.proxyStats = fmt.Sprintf("http://127.0.0.1:%d", st.Ports.ProxyStats)
	}
	for name, pid := range st.PIDs.byName() {
		if pid > 0 {
			e.pids[name] = pid
		}
	}
	return e, nil
}

func checkStack(ctx context.Context, e endpoints) error {
	return checkStackAt(ctx, e, "/api/v2/projects")
}

func checkStackAt(ctx context.Context, e endpoints, projects string) error {
	client := &http.Client{Timeout: 10 * time.Second}
	if err := checkNATSServerName(ctx, client, e.natsMon, e.natsServerName); err != nil {
		return err
	}
	status, body, err := guardGet(ctx, client, e.dispatch+projects, e.token)
	if err != nil {
		return fmt.Errorf("guard: dispatch check failed: %w", err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("guard: dispatch check failed: GET %s%s with the stack's agent token answered %d %s", redactURL(e.dispatch), projects, status, trunc(body))
	}
	listener := newListenerClient(e.listener, e.listenerToken, client)
	_, err = listener.Call(ctx, http.MethodGet, listenerSessionsRoute, nil, nil)
	var refusal *listenerclient.Refusal
	if errors.As(err, &refusal) {
		return fmt.Errorf("guard: listener check failed: GET %s%s with the stack's listener token answered %d %s", redactURL(e.listener), listenerSessionsRoute, refusal.Status, trunc(refusal.Body))
	}
	if err != nil {
		return fmt.Errorf("guard: listener check failed: %w", err)
	}
	other := make([]byte, 16)
	_, _ = rand.Read(other)
	listener.Token = hex.EncodeToString(other)
	status, err = listener.Call(ctx, http.MethodGet, listenerSessionsRoute, nil, nil)
	if err == nil {
		return fmt.Errorf("guard: listener check failed: %s%s answers %d to a token that is not the stack's, so it does not hold the stack's token", redactURL(e.listener), listenerSessionsRoute, status)
	}
	if !errors.As(err, &refusal) {
		return fmt.Errorf("guard: listener check failed: %w", err)
	}
	if refusal.Status != http.StatusUnauthorized {
		return fmt.Errorf("guard: listener check failed: %s%s answered %d to a token that is not the stack's, want 401", redactURL(e.listener), listenerSessionsRoute, refusal.Status)
	}
	return nil
}

func checkNATSServerName(ctx context.Context, client *http.Client, monURL, name string) error {
	if name == "" {
		return nil
	}
	var varz struct {
		ServerName string `json:"server_name"`
	}
	status, body, err := guardGet(ctx, client, monURL+"/varz", "")
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("GET %s/varz answered %d", redactURL(monURL), status)
	}
	if err == nil {
		err = json.Unmarshal(body, &varz)
	}
	if err != nil {
		return fmt.Errorf("guard: nats check failed: %w", err)
	}
	if varz.ServerName != name {
		return fmt.Errorf("guard: nats check failed: %s/varz server_name is %q, want %q", redactURL(monURL), varz.ServerName, name)
	}
	return nil
}

func guardGet(ctx context.Context, client *http.Client, url, bearer string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, err
}

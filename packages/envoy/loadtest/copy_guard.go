package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var cloudSQLAllowedDatabases = map[string]bool{
	"dispatch":       true,
	copyRankDatabase: true,
	"postgres":       true,
	"template0":      true,
	"template1":      true,
	"cloudsqladmin":  true,
}

const neighbourDatabasePrefix = "loadtest_neighbour_"

var inClusterAllowedDatabases = map[string]bool{
	"dispatch":       true,
	"dispatch_seed":  true,
	copyRankDatabase: true,
	"postgres":       true,
	"template0":      true,
	"template1":      true,
}

type copyTargetInfo struct {
	Instance        string
	Tier            string
	PostgresVersion string
	DatabaseName    string
}

type copyTargetProbe interface {
	serverAddr(ctx context.Context) (string, error)
	currentDatabase(ctx context.Context) (string, error)
	listDatabases(ctx context.Context) ([]string, error)
	serverVersion(ctx context.Context) (string, error)
}

type pgCopyProbe struct {
	pool *store.Pool
}

func (p pgCopyProbe) serverAddr(ctx context.Context) (string, error) {
	var addr *string
	if err := p.pool.QueryRow(ctx, `select host(inet_server_addr())`).Scan(&addr); err != nil {
		return "", fmt.Errorf("read inet_server_addr(): %w", err)
	}
	if addr == nil {
		return "", nil
	}
	return strings.TrimSpace(*addr), nil
}

func (p pgCopyProbe) currentDatabase(ctx context.Context) (string, error) {
	var name string
	if err := p.pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		return "", fmt.Errorf("read current_database(): %w", err)
	}
	return name, nil
}

func (p pgCopyProbe) listDatabases(ctx context.Context) ([]string, error) {
	rows, err := p.pool.Query(ctx, `select datname from pg_database order by datname`)
	if err != nil {
		return nil, fmt.Errorf("list pg_database: %w", err)
	}
	defer rows.Close()
	var dbs []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan pg_database.datname: %w", err)
		}
		dbs = append(dbs, name)
	}
	return dbs, rows.Err()
}

func (p pgCopyProbe) serverVersion(ctx context.Context) (string, error) {
	var ver string
	if err := p.pool.QueryRow(ctx, `show server_version`).Scan(&ver); err != nil {
		return "", fmt.Errorf("read server_version: %w", err)
	}
	return ver, nil
}

// requireEveryRow refuses a login that row security holds on a table of public. PostgreSQL leaves out
// the rows that a policy hides and reports nothing, so the census and the scrub would miss them.
func requireEveryRow(ctx context.Context, pool *store.Pool) error {
	var login string
	var held []string
	if err := pool.QueryRow(ctx, `select current_user::text, coalesce((select array_agg(relname::text order by relname) from pg_class
		where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') and row_security_active(oid)), '{}')`).Scan(&login, &held); err != nil {
		return fmt.Errorf("read which tables' row security holds the login: %w", err)
	}
	if len(held) > 0 {
		return fmt.Errorf("refusing the login %s: row security can hide rows of %s from it, and the copy would miss them: use the tables' owner or a superuser",
			login, strings.Join(held, ", "))
	}
	return nil
}

// copySessionSetting has PostgreSQL fail a statement whose rows a policy would filter, so a session
// that opens after requireEveryRow cannot read a part of a table either.
const copySessionSetting = "row_security=off"

func openCopyStore(ctx context.Context, dsn string) (*store.Store, error) {
	opened, err := store.Open(ctx, dsnWithSetting(dsn, copySessionSetting))
	if err != nil {
		return nil, err
	}
	defer opened.Pool.Close()
	return quietSearchWrites(ctx, opened)
}

// quietSearchWrites opens a second pool on database whose sessions write none of the lines that
// store.Open has a session write for each searchable item it commits. A line names the item, by a key
// that can be a private project's, and a copy would write one for each item of each replica.
// store.Open sets this over the DSN's own settings, so the DSN cannot turn it off.
func quietSearchWrites(ctx context.Context, database *store.Store) (*store.Store, error) {
	config := database.Pool.Config()
	config.ConnConfig.RuntimeParams["dispatch.search_write_stamps"] = "off"
	noteIndexWorkers(config.ConnConfig)
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open the copy's sessions: %w", err)
	}
	return &store.Store{Pool: store.NewPool(pool)}, nil
}

func dsnWithSetting(dsn, setting string) string {
	switch {
	case !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://"):
		return dsn + " " + setting
	case strings.Contains(dsn, "?"):
		return dsn + "&" + setting
	}
	return dsn + "?" + setting
}

type copyTarget interface {
	targetKind() string
	targetDSN() string
	existingStore() *store.Store
	guard(ctx context.Context, probe copyTargetProbe) (copyTargetInfo, error)
}

type cloudSQLCopyTarget struct {
	DSN            string
	Instance       string
	ProdAddress    string
	InstancePrefix string
	RestoreCreate  bool
}

func (t cloudSQLCopyTarget) targetKind() string          { return "cloudsql" }
func (t cloudSQLCopyTarget) targetDSN() string           { return t.DSN }
func (t cloudSQLCopyTarget) existingStore() *store.Store { return nil }

func (t cloudSQLCopyTarget) hostAddr() (netip.Addr, error) {
	if strings.TrimSpace(t.Instance) == "" {
		return netip.Addr{}, errors.New("cloudsql target requires -instance (Cloud SQL instance name)")
	}
	if strings.TrimSpace(t.ProdAddress) == "" {
		return netip.Addr{}, errors.New("cloudsql target requires -prod-address (production Cloud SQL IP to refuse)")
	}
	prodAddr, err := netip.ParseAddr(strings.TrimSpace(t.ProdAddress))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("cloudsql target -prod-address %q is not a valid IP address: %w", t.ProdAddress, err)
	}
	if strings.TrimSpace(t.InstancePrefix) == "" {
		return netip.Addr{}, errors.New("cloudsql target requires -instance-prefix (clone name prefix)")
	}
	if !strings.HasPrefix(t.Instance, t.InstancePrefix) {
		return netip.Addr{}, fmt.Errorf("refusing Cloud SQL instance %q: name does not have required clone prefix %q", t.Instance, t.InstancePrefix)
	}
	cfg, err := pgx.ParseConfig(t.DSN)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("cloudsql target DSN does not parse: %w", err)
	}
	if err := oneDSNHost(cfg); err != nil {
		return netip.Addr{}, fmt.Errorf("refusing Cloud SQL target: %w", err)
	}
	host := strings.TrimSpace(cfg.Host)
	hostAddr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("refusing Cloud SQL target: DSN host %q is not an IP address", host)
	}
	if hostAddr == prodAddr {
		return netip.Addr{}, fmt.Errorf("refusing Cloud SQL target: DSN host %s matches production address %s", hostAddr, prodAddr)
	}
	return hostAddr, nil
}

func oneDSNHost(cfg *pgx.ConnConfig) error {
	for _, next := range cfg.Fallbacks {
		if next.Host != cfg.Host {
			return fmt.Errorf("the DSN host %q has a second host %q beside it, and a connection may go to either", cfg.Host, next.Host)
		}
	}
	return nil
}

func (t cloudSQLCopyTarget) guard(ctx context.Context, probe copyTargetProbe) (copyTargetInfo, error) {
	hostAddr, err := t.hostAddr()
	if err != nil {
		return copyTargetInfo{}, err
	}

	rawAddr, err := probe.serverAddr(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if rawAddr == "" {
		return copyTargetInfo{}, errors.New("refusing Cloud SQL target: inet_server_addr() returned empty (not a TCP connection)")
	}
	serverAddr, err := netip.ParseAddr(rawAddr)
	if err != nil {
		return copyTargetInfo{}, fmt.Errorf("parse inet_server_addr() %q: %w", rawAddr, err)
	}
	if serverAddr != hostAddr {
		return copyTargetInfo{}, fmt.Errorf("refusing Cloud SQL target: inet_server_addr() %s is not the DSN host %s", serverAddr, hostAddr)
	}

	dbs, err := probe.listDatabases(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	held := dbs
	if strings.HasPrefix(t.Instance, t.InstancePrefix) {
		held = slices.DeleteFunc(slices.Clone(dbs), func(db string) bool { return strings.HasPrefix(db, neighbourDatabasePrefix) })
	}
	if err := checkAllowedDatabases("cloudsql", held, cloudSQLAllowedDatabases); err != nil {
		return copyTargetInfo{}, err
	}

	curDB, err := probe.currentDatabase(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	emptyScratch := t.RestoreCreate && curDB == "postgres" && !slices.Contains(dbs, "dispatch")
	if curDB != "dispatch" && curDB != copyRankDatabase && !emptyScratch {
		return copyTargetInfo{}, fmt.Errorf("refusing Cloud SQL target: current_database() is %q, want \"dispatch\" or its ranking copy %q, or, with -restore-create on an instance holding no dispatch, \"postgres\"", curDB, copyRankDatabase)
	}

	pgVer, err := probe.serverVersion(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	return copyTargetInfo{
		Instance:        t.Instance,
		Tier:            "cloudsql",
		PostgresVersion: pgVer,
		DatabaseName:    curDB,
	}, nil
}

type inClusterRunLabels struct {
	ServiceRun string
	LockRun    string
}

type inClusterCopyTarget struct {
	DSN             string
	Namespace       string
	ServiceName     string
	LookupRunLabels func(ctx context.Context, namespace, serviceName string) (inClusterRunLabels, error)
}

func (t inClusterCopyTarget) targetKind() string          { return "incluster" }
func (t inClusterCopyTarget) targetDSN() string           { return t.DSN }
func (t inClusterCopyTarget) existingStore() *store.Store { return nil }

func (t inClusterCopyTarget) guard(ctx context.Context, probe copyTargetProbe) (copyTargetInfo, error) {
	ns := strings.TrimSpace(t.Namespace)
	if ns == "" {
		return copyTargetInfo{}, errors.New("incluster target requires -namespace")
	}
	svc := strings.TrimSpace(t.ServiceName)
	if svc == "" {
		svc = copyDefaultPGService
	}
	cfg, err := pgx.ParseConfig(t.DSN)
	if err != nil {
		return copyTargetInfo{}, errors.New("incluster target DSN does not parse")
	}
	if err := oneDSNHost(cfg); err != nil {
		return copyTargetInfo{}, fmt.Errorf("refusing incluster target: %w", err)
	}
	host := strings.ToLower(strings.TrimSuffix(cfg.Host, "."))
	wantShort := strings.ToLower(svc + "." + ns + ".svc")
	wantFull := wantShort + ".cluster.local"
	if host != wantShort && host != wantFull {
		return copyTargetInfo{}, fmt.Errorf("refusing incluster target: DSN host %q must be %q or %q", host, wantShort, wantFull)
	}

	lookup := t.LookupRunLabels
	if lookup == nil {
		lookup = readInClusterRunLabels
	}
	labels, err := lookup(ctx, ns, svc)
	if err != nil {
		return copyTargetInfo{}, fmt.Errorf("incluster target guard: %w", err)
	}
	if strings.TrimSpace(labels.ServiceRun) == "" {
		return copyTargetInfo{}, fmt.Errorf("refusing incluster target: service %s/%s lacks label dispatch-loadtest/run", ns, svc)
	}
	if strings.TrimSpace(labels.LockRun) == "" {
		return copyTargetInfo{}, fmt.Errorf("refusing incluster target: lock ConfigMap %s/dispatch-loadtest-lock holds no run id", ns)
	}
	if labels.ServiceRun != labels.LockRun {
		return copyTargetInfo{}, fmt.Errorf("refusing incluster target: service %s/%s run label %q does not match lock %q", ns, svc, labels.ServiceRun, labels.LockRun)
	}

	dbs, err := probe.listDatabases(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if err := checkAllowedDatabases("incluster", dbs, inClusterAllowedDatabases); err != nil {
		return copyTargetInfo{}, err
	}

	curDB, err := probe.currentDatabase(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if curDB != "dispatch" && curDB != "dispatch_seed" && curDB != copyRankDatabase {
		return copyTargetInfo{}, fmt.Errorf("refusing incluster target: current_database() is %q, want \"dispatch\", \"dispatch_seed\" or %q", curDB, copyRankDatabase)
	}

	pgVer, err := probe.serverVersion(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	return copyTargetInfo{
		Instance:        host,
		Tier:            "incluster",
		PostgresVersion: pgVer,
		DatabaseName:    curDB,
	}, nil
}

func readInClusterRunLabels(ctx context.Context, namespace, serviceName string) (inClusterRunLabels, error) {
	host := os.Getenv("KUBERNETES_SERVICE_HOST")
	port := os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return inClusterRunLabels{}, errors.New("incluster guard requires Kubernetes in-cluster environment (KUBERNETES_SERVICE_HOST/PORT)")
	}
	tokenBytes, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/token")
	if err != nil {
		return inClusterRunLabels{}, fmt.Errorf("read serviceaccount token: %w", err)
	}
	caBytes, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/ca.crt")
	if err != nil {
		return inClusterRunLabels{}, fmt.Errorf("read serviceaccount ca.crt: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caBytes) {
		return inClusterRunLabels{}, errors.New("parse serviceaccount ca.crt")
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		},
	}
	base := "https://" + net.JoinHostPort(host, port)
	return fetchInClusterRunLabels(ctx, client, base, strings.TrimSpace(string(tokenBytes)), namespace, serviceName)
}

func fetchInClusterRunLabels(ctx context.Context, client *http.Client, baseURL, bearer, namespace, serviceName string) (inClusterRunLabels, error) {
	getJSON := func(path string, dst any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(baseURL, "/")+path, nil)
		if err != nil {
			return err
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("GET %s answered HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
		}
		return json.Unmarshal(body, dst)
	}

	var svc struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := getJSON("/api/v1/namespaces/"+url.PathEscape(namespace)+"/services/"+url.PathEscape(serviceName), &svc); err != nil {
		return inClusterRunLabels{}, fmt.Errorf("read postgres Service %s/%s: %w", namespace, serviceName, err)
	}

	var lockCM struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
		Data map[string]string `json:"data"`
	}
	if err := getJSON("/api/v1/namespaces/"+url.PathEscape(namespace)+"/configmaps/dispatch-loadtest-lock", &lockCM); err != nil {
		return inClusterRunLabels{}, fmt.Errorf("read lock ConfigMap %s/dispatch-loadtest-lock: %w", namespace, err)
	}

	lockRun := strings.TrimSpace(lockCM.Data["run"])
	if lockRun == "" {
		lockRun = strings.TrimSpace(lockCM.Metadata.Labels["dispatch-loadtest/run"])
	}
	return inClusterRunLabels{
		ServiceRun: strings.TrimSpace(svc.Metadata.Labels["dispatch-loadtest/run"]),
		LockRun:    lockRun,
	}, nil
}

const serverRestartWait = 5 * time.Minute

func awaitMaxWorkerProcesses(ctx context.Context, server *pgx.ConnConfig, want int, wait time.Duration) error {
	end := time.Now().Add(wait)
	for {
		held, err := readMaxWorkerProcesses(ctx, server)
		if err == nil && held == want {
			return nil
		}
		if !time.Now().Before(end) {
			if err != nil {
				return fmt.Errorf("read the server's max_worker_processes, for %s: %w", wait, err)
			}
			return fmt.Errorf("max_worker_processes is %d on the server after %s, not %d", held, wait, want)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func readMaxWorkerProcesses(ctx context.Context, server *pgx.ConnConfig) (held int, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, server)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, conn.Close(ctx)) }()
	err = conn.QueryRow(ctx, `select setting::int from pg_settings where name = 'max_worker_processes'`).Scan(&held)
	return held, err
}

// deadlockTimeoutWait is how long the server may take to run with a flag whose Cloud SQL operation has ended.
// The guard reads the setting back after a multiply of many hours too, which one early reading would lose.
const deadlockTimeoutWait = time.Minute

func requireDeadlockTimeout(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, want, wait time.Duration) error {
	end := time.Now().Add(wait)
	for {
		var ms int64
		if err := q.QueryRow(ctx, `select setting::bigint from pg_settings where name = 'deadlock_timeout'`).Scan(&ms); err != nil {
			return fmt.Errorf("read the server's deadlock_timeout: %w", err)
		}
		held := time.Duration(ms) * time.Millisecond
		if held == want {
			return nil
		}
		if !time.Now().Before(end) {
			return fmt.Errorf("deadlock_timeout is %s on the server after %s, not %s", held, wait, want)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func checkAllowedDatabases(kind string, dbs []string, allowed map[string]bool) error {
	var foreign []string
	for _, db := range dbs {
		if !allowed[db] {
			foreign = append(foreign, db)
		}
	}
	if len(foreign) > 0 {
		slices.Sort(foreign)
		return fmt.Errorf("refusing %s target: server holds disallowed database(s): %s", kind, strings.Join(foreign, ", "))
	}
	return nil
}

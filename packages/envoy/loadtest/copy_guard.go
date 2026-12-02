package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// cloudSQLAdminBase is the default Cloud SQL Admin API base URL.
const cloudSQLAdminBase = "https://sqladmin.googleapis.com"

// cloudSQLAllowedDatabases are the only databases a Cloud SQL clone target may hold once
// pre-copy database cleanup has removed broker and legion_*.
var cloudSQLAllowedDatabases = map[string]bool{
	"dispatch":      true,
	"postgres":      true,
	"template0":     true,
	"template1":     true,
	"cloudsqladmin": true,
}

// inClusterAllowedDatabases are the only databases an in-cluster Postgres copy pod may hold.
var inClusterAllowedDatabases = map[string]bool{
	"dispatch":      true,
	"dispatch_seed": true,
	"postgres":      true,
	"template0":     true,
	"template1":     true,
}

// copyTargetInfo carries metadata observed by a target's guard before any write runs.
type copyTargetInfo struct {
	Instance        string
	Tier            string
	PostgresVersion string
	DatabaseName    string
	DataDiskBytes   int64
}

// copyTargetProbe reads read-only identity facts from the target Postgres server.
// Production uses pgCopyProbe backed by a live *pgxpool.Pool; unit tests may supply a fake probe
// to verify allowed-database pass/fail boundaries when the shared pod Postgres holds legion_test.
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

// copyTarget is one target kind accepted by copyDatabase. Each target enforces its own pre-write
// guard before any table is read for mutation or written.
type copyTarget interface {
	targetKind() string
	targetDSN() string
	// existingStore returns a *store.Store already owned by the caller (used by the storetest
	// test target), or nil when copyDatabase should open and close its own store from targetDSN.
	existingStore() *store.Store
	guard(ctx context.Context, probe copyTargetProbe) (copyTargetInfo, error)
}

// cloudSQLCopyTarget guards a Cloud SQL clone target (-target cloudsql).
// ProdAddress and InstancePrefix are REQUIRED inputs (flags), never defaults or constants in code.
type cloudSQLCopyTarget struct {
	DSN            string
	Project        string
	Instance       string
	ProdAddress    string
	InstancePrefix string
	// AdminBaseURL overrides cloudSQLAdminBase for httptest Admin API tests.
	AdminBaseURL string
	HTTPClient   *http.Client
	TokenSource  func(context.Context) (oauth2.TokenSource, error)
}

func (t cloudSQLCopyTarget) targetKind() string          { return "cloudsql" }
func (t cloudSQLCopyTarget) targetDSN() string           { return t.DSN }
func (t cloudSQLCopyTarget) existingStore() *store.Store { return nil }

type cloudSQLInstanceResponse struct {
	Name            string `json:"name"`
	DatabaseVersion string `json:"databaseVersion"`
	IPAddresses     []struct {
		IPAddress string `json:"ipAddress"`
		Type      string `json:"type"`
	} `json:"ipAddresses"`
	Settings struct {
		Tier           string `json:"tier"`
		DataDiskSizeGb string `json:"dataDiskSizeGb"`
	} `json:"settings"`
}

func (t cloudSQLCopyTarget) guard(ctx context.Context, probe copyTargetProbe) (copyTargetInfo, error) {
	if strings.TrimSpace(t.Project) == "" {
		return copyTargetInfo{}, errors.New("cloudsql target requires -project (Google Cloud project)")
	}
	if strings.TrimSpace(t.Instance) == "" {
		return copyTargetInfo{}, errors.New("cloudsql target requires -instance (Cloud SQL instance name)")
	}
	if strings.TrimSpace(t.ProdAddress) == "" {
		return copyTargetInfo{}, errors.New("cloudsql target requires -prod-address (production Cloud SQL IP to refuse)")
	}
	prodAddr, err := netip.ParseAddr(strings.TrimSpace(t.ProdAddress))
	if err != nil {
		return copyTargetInfo{}, fmt.Errorf("cloudsql target -prod-address %q is not a valid IP address: %w", t.ProdAddress, err)
	}
	if strings.TrimSpace(t.InstancePrefix) == "" {
		return copyTargetInfo{}, errors.New("cloudsql target requires -instance-prefix (clone name prefix)")
	}
	if !strings.HasPrefix(t.Instance, t.InstancePrefix) {
		return copyTargetInfo{}, fmt.Errorf("refusing Cloud SQL instance %q: name does not have required clone prefix %q", t.Instance, t.InstancePrefix)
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
	if serverAddr == prodAddr {
		return copyTargetInfo{}, fmt.Errorf("refusing Cloud SQL target: inet_server_addr() %s matches production address %s", serverAddr, prodAddr)
	}

	inst, err := t.fetchInstance(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if inst.Name != t.Instance {
		return copyTargetInfo{}, fmt.Errorf("refusing Cloud SQL target: instances.get returned name %q, want %q", inst.Name, t.Instance)
	}
	if !strings.HasPrefix(inst.Name, t.InstancePrefix) {
		return copyTargetInfo{}, fmt.Errorf("refusing Cloud SQL target: instances.get name %q does not have required prefix %q", inst.Name, t.InstancePrefix)
	}

	matchedServer := false
	var listedAddrs []string
	for _, entry := range inst.IPAddresses {
		addr, parseErr := netip.ParseAddr(strings.TrimSpace(entry.IPAddress))
		if parseErr != nil {
			continue
		}
		listedAddrs = append(listedAddrs, addr.String())
		if addr == prodAddr {
			return copyTargetInfo{}, fmt.Errorf("refusing Cloud SQL instance %q: instances.get lists production address %s", t.Instance, prodAddr)
		}
		if addr == serverAddr {
			matchedServer = true
		}
	}
	if !matchedServer {
		return copyTargetInfo{}, fmt.Errorf("refusing Cloud SQL target: inet_server_addr() %s is not among instance %q addresses %v", serverAddr, t.Instance, listedAddrs)
	}

	dbs, err := probe.listDatabases(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if err := checkAllowedDatabases("cloudsql", dbs, cloudSQLAllowedDatabases); err != nil {
		return copyTargetInfo{}, err
	}

	curDB, err := probe.currentDatabase(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if curDB != "dispatch" {
		return copyTargetInfo{}, fmt.Errorf("refusing Cloud SQL target: current_database() is %q, want \"dispatch\"", curDB)
	}

	pgVer, err := probe.serverVersion(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	var diskBytes int64
	if gb, err := strconv.ParseInt(strings.TrimSpace(inst.Settings.DataDiskSizeGb), 10, 64); err == nil && gb > 0 {
		diskBytes = gb << 30
	}
	return copyTargetInfo{
		Instance:        inst.Name,
		Tier:            inst.Settings.Tier,
		PostgresVersion: pgVer,
		DatabaseName:    curDB,
		DataDiskBytes:   diskBytes,
	}, nil
}

func (t cloudSQLCopyTarget) fetchInstance(ctx context.Context) (cloudSQLInstanceResponse, error) {
	tsFn := t.TokenSource
	if tsFn == nil {
		tsFn = googleTokenSource
	}
	ts, err := tsFn(ctx)
	if err != nil {
		return cloudSQLInstanceResponse{}, fmt.Errorf("cloudsql guard token source: %w", err)
	}
	bearer, err := cloudsqlBearer(ts)
	if err != nil {
		return cloudSQLInstanceResponse{}, fmt.Errorf("cloudsql guard token: %w", err)
	}
	base := strings.TrimSuffix(t.AdminBaseURL, "/")
	if base == "" {
		base = cloudSQLAdminBase
	}
	endpoint, err := url.JoinPath(base, "sql", "v1beta4", "projects", t.Project, "instances", t.Instance)
	if err != nil {
		return cloudSQLInstanceResponse{}, fmt.Errorf("build Cloud SQL instances.get URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return cloudSQLInstanceResponse{}, fmt.Errorf("build Cloud SQL instances.get request: %w", err)
	}
	req.Header.Set("Authorization", bearer)
	client := t.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return cloudSQLInstanceResponse{}, fmt.Errorf("Cloud SQL instances.get %s/%s: %w", t.Project, t.Instance, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return cloudSQLInstanceResponse{}, fmt.Errorf("read Cloud SQL instances.get response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return cloudSQLInstanceResponse{}, fmt.Errorf("Cloud SQL instances.get %s/%s answered HTTP %d: %s", t.Project, t.Instance, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out cloudSQLInstanceResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return cloudSQLInstanceResponse{}, fmt.Errorf("decode Cloud SQL instances.get response: %w", err)
	}
	return out, nil
}

// inClusterRunLabels holds the run labels observed on the Postgres Service and the copy's lock
// ConfigMap (dispatch-loadtest-lock) in the target namespace.
type inClusterRunLabels struct {
	ServiceRun string
	LockRun    string
}

// inClusterCopyTarget guards the cluster copy's own Postgres pod (-target incluster).
// The DSN's host must be the Postgres Service of the copy's own namespace, whose
// dispatch-loadtest/run label matches the copy's lock ConfigMap (dispatch-loadtest-lock), and the
// server may hold only dispatch, dispatch_seed, postgres, template0 and template1.
type inClusterCopyTarget struct {
	DSN         string
	Namespace   string
	ServiceName string
	// LookupRunLabels reads the Service's dispatch-loadtest/run label and the lock ConfigMap's
	// run id from Kubernetes. Nil uses readInClusterRunLabels (the pod's in-cluster ServiceAccount).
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
		svc = "postgres"
	}
	u, err := url.Parse(t.DSN)
	if err != nil {
		return copyTargetInfo{}, errors.New("incluster target DSN does not parse")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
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
	if curDB != "dispatch" && curDB != "dispatch_seed" {
		return copyTargetInfo{}, fmt.Errorf("refusing incluster target: current_database() is %q, want \"dispatch\" or \"dispatch_seed\"", curDB)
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

// readInClusterRunLabels queries the Kubernetes API from inside the copy's runner pod to read
// Service/<serviceName>'s dispatch-loadtest/run label and ConfigMap/dispatch-loadtest-lock's run id.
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
	base := "https://" + host + ":" + port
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
		defer resp.Body.Close()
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

// checkAllowedDatabases refuses a Postgres server holding any database outside allowed.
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

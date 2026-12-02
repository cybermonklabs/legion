package main

import (
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type fakeCopyProbe struct {
	addr    string
	curDB   string
	dbs     []string
	version string
}

func (f fakeCopyProbe) serverAddr(context.Context) (string, error)      { return f.addr, nil }
func (f fakeCopyProbe) currentDatabase(context.Context) (string, error) { return f.curDB, nil }
func (f fakeCopyProbe) listDatabases(context.Context) ([]string, error) { return f.dbs, nil }
func (f fakeCopyProbe) serverVersion(context.Context) (string, error)   { return f.version, nil }

// TestCopyRefusesProductionAndAForeignDatabase exercises the Cloud SQL guard against both real
// Postgres (inet_server_addr() and pg_database on storetest.Open) and an httptest Cloud SQL
// Admin API, proving that production's address, a mismatched instances.get address, an instance
// outside the required prefix, and any disallowed database (broker, legion_*, legion_test) are
// refused before any write, while a clean clone passes -check-target.
func TestCopyRefusesProductionAndAForeignDatabase(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()

	// Real Postgres server address on storetest.Open (e.g. 127.0.0.1).
	realProbe := pgCopyProbe{pool: database.Pool}
	realAddr, err := realProbe.serverAddr(ctx)
	if err != nil || realAddr == "" {
		t.Fatalf("read real inet_server_addr(): addr=%q err=%v", realAddr, err)
	}

	var apiResp cloudSQLInstanceResponse
	adminSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+cloudsqlTestToken {
			http.Error(w, "missing bearer", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(apiResp)
	}))
	defer adminSrv.Close()

	baseTarget := func() cloudSQLCopyTarget {
		return cloudSQLCopyTarget{
			Project:        "example-project",
			Instance:       "loadtest-clone-001",
			ProdAddress:    "192.0.2.10",
			InstancePrefix: "loadtest-clone-",
			AdminBaseURL:   adminSrv.URL,
			HTTPClient:     adminSrv.Client(),
			TokenSource:    cloudsqlTestTokens,
		}
	}

	t.Run("refuses when real inet_server_addr matches prod-address", func(t *testing.T) {
		tgt := baseTarget()
		tgt.ProdAddress = realAddr
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: realProbe}); err == nil || !strings.Contains(err.Error(), "production address") {
			t.Fatalf("expected production address refusal, got: %v", err)
		}
	})

	t.Run("refuses when instance name lacks required prefix", func(t *testing.T) {
		tgt := baseTarget()
		tgt.Instance = "example-prod-instance"
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: realProbe}); err == nil || !strings.Contains(err.Error(), "prefix") {
			t.Fatalf("expected instance prefix refusal, got: %v", err)
		}
	})

	t.Run("refuses when instances.get names a different IP than real inet_server_addr", func(t *testing.T) {
		apiResp = cloudSQLInstanceResponse{
			Name:            "loadtest-clone-001",
			DatabaseVersion: "POSTGRES_18",
		}
		apiResp.IPAddresses = []struct {
			IPAddress string `json:"ipAddress"`
			Type      string `json:"type"`
		}{{IPAddress: "198.51.100.77", Type: "PRIVATE"}}
		tgt := baseTarget()
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: realProbe}); err == nil || !strings.Contains(err.Error(), "not among instance") {
			t.Fatalf("expected address mismatch refusal, got: %v", err)
		}
	})

	t.Run("refuses when real server holds foreign databases", func(t *testing.T) {
		apiResp = cloudSQLInstanceResponse{
			Name:            "loadtest-clone-001",
			DatabaseVersion: "POSTGRES_18",
		}
		apiResp.IPAddresses = []struct {
			IPAddress string `json:"ipAddress"`
			Type      string `json:"type"`
		}{{IPAddress: realAddr, Type: "PRIVATE"}}
		tgt := baseTarget()
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: realProbe}); err == nil || !strings.Contains(err.Error(), "disallowed database") {
			t.Fatalf("expected foreign database refusal on test server holding legion_test/dispatch_test_*, got: %v", err)
		}
	})

	t.Run("refuses clone that still holds broker or legion database", func(t *testing.T) {
		apiResp = cloudSQLInstanceResponse{
			Name:            "loadtest-clone-001",
			DatabaseVersion: "POSTGRES_18",
		}
		apiResp.IPAddresses = []struct {
			IPAddress string `json:"ipAddress"`
			Type      string `json:"type"`
		}{{IPAddress: "198.51.100.20", Type: "PRIVATE"}}
		tgt := baseTarget()
		for _, foreign := range []string{"broker", "legion_prod"} {
			probe := fakeCopyProbe{
				addr:    "198.51.100.20",
				curDB:   "dispatch",
				dbs:     []string{"cloudsqladmin", "dispatch", foreign, "postgres", "template0", "template1"},
				version: "18.7",
			}
			if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: probe}); err == nil || !strings.Contains(err.Error(), foreign) {
				t.Fatalf("expected refusal naming %q, got: %v", foreign, err)
			}
		}
	})

	t.Run("passes clean Cloud SQL clone under -check-target", func(t *testing.T) {
		apiResp = cloudSQLInstanceResponse{
			Name:            "loadtest-clone-001",
			DatabaseVersion: "POSTGRES_18",
		}
		apiResp.Settings.Tier = "db-custom-16-53248"
		apiResp.Settings.DataDiskSizeGb = "500"
		apiResp.IPAddresses = []struct {
			IPAddress string `json:"ipAddress"`
			Type      string `json:"type"`
		}{{IPAddress: "198.51.100.20", Type: "PRIVATE"}}
		tgt := baseTarget()
		probe := fakeCopyProbe{
			addr:    "198.51.100.20",
			curDB:   "dispatch",
			dbs:     []string{"cloudsqladmin", "dispatch", "postgres", "template0", "template1"},
			version: "18.7",
		}
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: probe}); err != nil {
			t.Fatalf("expected clean Cloud SQL clone to pass guard, got: %v", err)
		}
	})
}

// TestTheInClusterTargetMustBeTheCopysOwnPostgres proves that -target incluster refuses any DSN
// whose host is not the copy's own namespace Postgres Service, any Service whose
// dispatch-loadtest/run label does not match the dispatch-loadtest-lock ConfigMap, and any
// database outside {dispatch, dispatch_seed, postgres, template0, template1}.
func TestTheInClusterTargetMustBeTheCopysOwnPostgres(t *testing.T) {
	ctx := context.Background()

	var svcRunLabel, lockRun string
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces/loadtest-ns/services/postgres":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"metadata": map[string]any{
					"labels": map[string]string{"dispatch-loadtest/run": svcRunLabel},
				},
			})
		case "/api/v1/namespaces/loadtest-ns/configmaps/dispatch-loadtest-lock":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]string{"run": lockRun},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer k8sSrv.Close()

	lookup := func(ctx context.Context, ns, svc string) (inClusterRunLabels, error) {
		return fetchInClusterRunLabels(ctx, k8sSrv.Client(), k8sSrv.URL, "k8s-token", ns, svc)
	}

	cleanProbe := fakeCopyProbe{
		addr:    "10.0.0.5",
		curDB:   "dispatch",
		dbs:     []string{"dispatch", "dispatch_seed", "postgres", "template0", "template1"},
		version: "18.7",
	}

	svcRunLabel = "run-20261202-a"
	lockRun = "run-20261202-a"

	t.Run("accepts matching postgres service, run label, and allowed databases", func(t *testing.T) {
		for _, host := range []string{"postgres.loadtest-ns.svc", "postgres.loadtest-ns.svc.cluster.local"} {
			tgt := inClusterCopyTarget{
				DSN:             "postgres://dispatch:secret@" + host + ":5432/dispatch?sslmode=disable",
				Namespace:       "loadtest-ns",
				ServiceName:     "postgres",
				LookupRunLabels: lookup,
			}
			if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: cleanProbe}); err != nil {
				t.Fatalf("host %q: expected pass, got %v", host, err)
			}
		}
	})

	t.Run("refuses foreign host or another namespace", func(t *testing.T) {
		for _, badHost := range []string{"127.0.0.1", "dispatch.example.internal", "postgres.other-ns.svc", "postgres"} {
			tgt := inClusterCopyTarget{
				DSN:             "postgres://dispatch:secret@" + badHost + ":5432/dispatch?sslmode=disable",
				Namespace:       "loadtest-ns",
				ServiceName:     "postgres",
				LookupRunLabels: lookup,
			}
			if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: cleanProbe}); err == nil || !strings.Contains(err.Error(), "DSN host") {
				t.Fatalf("host %q: expected DSN host refusal, got %v", badHost, err)
			}
		}
	})

	t.Run("refuses mismatched run label between Service and lock ConfigMap", func(t *testing.T) {
		svcRunLabel = "run-other"
		lockRun = "run-20261202-a"
		tgt := inClusterCopyTarget{
			DSN:             "postgres://dispatch:secret@postgres.loadtest-ns.svc:5432/dispatch?sslmode=disable",
			Namespace:       "loadtest-ns",
			ServiceName:     "postgres",
			LookupRunLabels: lookup,
		}
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: cleanProbe}); err == nil || !strings.Contains(err.Error(), "does not match lock") {
			t.Fatalf("expected run label mismatch refusal, got: %v", err)
		}
		svcRunLabel = "run-20261202-a"
	})

	t.Run("refuses disallowed database on incluster server", func(t *testing.T) {
		tgt := inClusterCopyTarget{
			DSN:             "postgres://dispatch:secret@postgres.loadtest-ns.svc:5432/dispatch?sslmode=disable",
			Namespace:       "loadtest-ns",
			ServiceName:     "postgres",
			LookupRunLabels: lookup,
		}
		badProbe := fakeCopyProbe{
			addr:    "10.0.0.5",
			curDB:   "dispatch",
			dbs:     []string{"broker", "dispatch", "postgres", "template0", "template1"},
			version: "18.7",
		}
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: badProbe}); err == nil || !strings.Contains(err.Error(), "broker") {
			t.Fatalf("expected disallowed database refusal, got: %v", err)
		}
	})
}

// TestNoFlagBuildsATestTarget proves that no command-line flag or -target value can construct a
// test target or bypass the production guard, and that storeTestCopyTarget itself refuses any
// database outside storetest's dispatch_test_* prefix.
func TestNoFlagBuildsATestTarget(t *testing.T) {
	dir := t.TempDir()
	dsnPath := filepath.Join(dir, "dsn")
	if err := os.WriteFile(dsnPath, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify no registered flag name looks like a test-target or guard-bypass flag.
	var cfg copyCLIConfig
	fs := newCopyFlagSet(&cfg)
	fs.VisitAll(func(f *flag.Flag) {
		lower := strings.ToLower(f.Name)
		for _, forbidden := range []string{"test", "storetest", "bypass", "skip-guard", "allow-prod", "no-guard"} {
			if strings.Contains(lower, forbidden) {
				t.Errorf("copy FlagSet exposes forbidden flag -%s", f.Name)
			}
		}
	})

	// Verify every non-cloudsql/non-incluster -target value is refused by parseCopyCLI.
	for _, badTarget := range []string{"", "test", "storetest", "dispatch_test", "local", "postgres"} {
		args := []string{"-dsn-file", dsnPath, "-target", badTarget, "-check-target"}
		if _, _, err := parseCopyCLI(args); err == nil {
			t.Errorf("parseCopyCLI accepted -target=%q; want refusal", badTarget)
		}
	}

	// Verify cloudsql refuses missing required guard inputs (-prod-address, -instance-prefix, -project, -instance).
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing -project", []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-instance", "loadtest-clone-1", "-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-clone-", "-check-target"}, "-project"},
		{"missing -instance", []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-project", "example-project", "-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-clone-", "-check-target"}, "-instance"},
		{"missing -prod-address", []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-project", "example-project", "-instance", "loadtest-clone-1", "-instance-prefix", "loadtest-clone-", "-check-target"}, "-prod-address"},
		{"missing -instance-prefix", []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-project", "example-project", "-instance", "loadtest-clone-1", "-prod-address", "192.0.2.10", "-check-target"}, "-instance-prefix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := parseCopyCLI(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parseCopyCLI(%v) = %v, want error naming %s", tc.args, err, tc.want)
			}
		})
	}

	// Verify storeTestCopyTarget refuses any database not prefixed with dispatch_test_.
	stTarget := storeTestCopyTarget{}
	nonTestProbe := fakeCopyProbe{curDB: "dispatch", version: "18.7"}
	if _, err := stTarget.guard(context.Background(), nonTestProbe); err == nil || !strings.Contains(err.Error(), "dispatch_test_") {
		t.Fatalf("storeTestCopyTarget on \"dispatch\" = %v, want dispatch_test_ prefix refusal", err)
	}
}

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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

// TestCopyRefusesProductionAndAForeignDatabase exercises the Cloud SQL guard, which makes no
// Google read: the instance name is -instance and the instance's private address is the DSN's
// host. The fakes prove that production's address as the DSN host, an instance outside the
// required prefix, an inet_server_addr() unlike the DSN host, and a DSN host that is not an IP are
// refused. On storetest.Open, the real pgCopyProbe reads the test server's own address over TCP
// (inet_server_addr()) and proves that a server holding a database outside the allowed set is
// refused, while a clean clone whose probe sees only the allowed set passes -check-target, all
// before any write.
func TestCopyRefusesProductionAndAForeignDatabase(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()

	realProbe := pgCopyProbe{pool: database.Pool}
	realAddr, err := realProbe.serverAddr(ctx)
	if err != nil || realAddr == "" {
		t.Fatalf("read real inet_server_addr(): addr=%q err=%v", realAddr, err)
	}

	dsnForHost := func(host string) string {
		return "postgres://dispatch:secret@" + net.JoinHostPort(host, "5432") + "/dispatch?sslmode=disable"
	}
	baseTarget := func() cloudSQLCopyTarget {
		return cloudSQLCopyTarget{
			DSN:            dsnForHost("198.51.100.20"),
			Instance:       "loadtest-clone-001",
			ProdAddress:    "192.0.2.10",
			InstancePrefix: "loadtest-clone-",
		}
	}
	allowedProbe := func(addr string) fakeCopyProbe {
		return fakeCopyProbe{
			addr:    addr,
			curDB:   "dispatch",
			dbs:     []string{"cloudsqladmin", "dispatch", "postgres", "template0", "template1"},
			version: "18.7",
		}
	}

	t.Run("refuses when the DSN host is production's address", func(t *testing.T) {
		tgt := baseTarget()
		tgt.DSN = dsnForHost("192.0.2.10")
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: allowedProbe("192.0.2.10")}); err == nil || !strings.Contains(err.Error(), "matches production address") {
			t.Fatalf("expected production address refusal, got: %v", err)
		}
	})

	t.Run("refuses when the DSN host is not an IP address", func(t *testing.T) {
		tgt := baseTarget()
		tgt.DSN = "postgres://dispatch:secret@dispatch.example.internal:5432/dispatch?sslmode=disable"
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: allowedProbe("198.51.100.20")}); err == nil || !strings.Contains(err.Error(), "is not an IP address") {
			t.Fatalf("expected non-IP DSN host refusal, got: %v", err)
		}
	})

	t.Run("refuses when a second DSN host stands beside the clone's", func(t *testing.T) {
		tgt := baseTarget()
		tgt.DSN = "postgres://dispatch:secret@198.51.100.20:5432,192.0.2.10:5432/dispatch?sslmode=disable"
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: allowedProbe("198.51.100.20")}); err == nil || !strings.Contains(err.Error(), "192.0.2.10") {
			t.Fatalf("expected a refusal that names the second host, got: %v", err)
		}
	})

	t.Run("refuses when instance name lacks required prefix", func(t *testing.T) {
		tgt := baseTarget()
		tgt.Instance = "example-prod-instance"
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: allowedProbe("198.51.100.20")}); err == nil || !strings.Contains(err.Error(), "prefix") {
			t.Fatalf("expected instance prefix refusal, got: %v", err)
		}
	})

	t.Run("refuses when inet_server_addr is not the DSN host", func(t *testing.T) {
		tgt := baseTarget()
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: allowedProbe("198.51.100.77")}); err == nil || !strings.Contains(err.Error(), "is not the DSN host") {
			t.Fatalf("expected inet_server_addr mismatch refusal, got: %v", err)
		}
	})

	t.Run("refuses when the real server holds a database outside the allowed set", func(t *testing.T) {
		tgt := baseTarget()
		tgt.DSN = dsnForHost(realAddr)
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: realProbe}); err == nil || !strings.Contains(err.Error(), "disallowed database") {
			t.Fatalf("expected disallowed database refusal on the test server holding legion_test/dispatch_test_*, got: %v", err)
		}
	})

	t.Run("passes clean Cloud SQL clone under -check-target", func(t *testing.T) {
		tgt := baseTarget()
		tgt.DSN = dsnForHost(realAddr)
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: allowedProbe(realAddr)}); err != nil {
			t.Fatalf("expected clean Cloud SQL clone to pass guard, got: %v", err)
		}
	})
}

// TestTheInClusterTargetMustBeTheCopysOwnPostgres proves that -target incluster refuses any DSN
// whose host is not the copy's own namespace Postgres Service, any Service whose
// dispatch-loadtest/run label does not match the dispatch-loadtest-lock ConfigMap, and any
// database outside {dispatch, dispatch_seed, dispatch_rank, postgres, template0, template1}. The
// labels -service-run and -lock-run hand it, from a pod that mounts no ServiceAccount token, are
// held to the same rule, and one of the two alone is refused.
func TestTheInClusterTargetMustBeTheCopysOwnPostgres(t *testing.T) {
	t.Parallel()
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
				DSN:             "postgres://dispatch:secret@" + host + ":5432/dispatch?sslmode=prefer",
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
		for _, badHost := range []string{"127.0.0.1", "dispatch.example.internal", "postgres.other-ns.svc", "postgres", "postgres.loadtest-ns.svc:5432,dispatch.example.internal"} {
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

	t.Run("refuses a host= query parameter that overrides the DSN host", func(t *testing.T) {
		tgt := inClusterCopyTarget{
			DSN:             "postgres://dispatch:secret@postgres.loadtest-ns.svc:5432/dispatch?host=127.0.0.1&sslmode=disable",
			Namespace:       "loadtest-ns",
			ServiceName:     "postgres",
			LookupRunLabels: lookup,
		}
		if _, err := copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: cleanProbe}); err == nil || !strings.Contains(err.Error(), "DSN host") {
			t.Fatalf("expected DSN host refusal for a host= override, got %v", err)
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

	t.Run("holds the labels -service-run and -lock-run hand it to the same rule", func(t *testing.T) {
		dsn := "postgres://dispatch:secret@postgres.loadtest-ns.svc:5432/dispatch?sslmode=disable"
		for _, c := range []struct {
			serviceRun, lockRun, refusal string
		}{
			{"run-20261202-a", "run-20261202-a", ""},
			{"run-other", "run-20261202-a", "does not match lock"},
			{"run-20261202-a", "", "-service-run and -lock-run"},
			{"", "run-20261202-a", "-service-run and -lock-run"},
		} {
			tgt, err := buildCopyTargetFromConfig(copyCLIConfig{target: "incluster", namespace: "loadtest-ns", pgService: "postgres", serviceRun: c.serviceRun, lockRun: c.lockRun}, dsn)
			if err == nil {
				_, err = copyDatabase(ctx, tgt, copyOptions{CheckTargetOnly: true, Probe: cleanProbe})
			}
			if c.refusal == "" && err != nil {
				t.Errorf("-service-run %q -lock-run %q: expected pass, got %v", c.serviceRun, c.lockRun, err)
			}
			if c.refusal != "" && (err == nil || !strings.Contains(err.Error(), c.refusal)) {
				t.Errorf("-service-run %q -lock-run %q: expected a refusal naming %q, got %v", c.serviceRun, c.lockRun, c.refusal, err)
			}
		}
		if _, err := buildCopyTargetFromConfig(copyCLIConfig{target: "cloudsql", instance: "loadtest-clone-001", prodAddress: "192.0.2.10", instancePrefix: "loadtest-clone-", serviceRun: "run-20261202-a", lockRun: "run-20261202-a"}, "postgres://dispatch:secret@198.51.100.20:5432/dispatch"); err == nil || !strings.Contains(err.Error(), "-target incluster") {
			t.Errorf("-target cloudsql took -service-run and -lock-run, or refused them without naming -target incluster: %v", err)
		}
	})
}

// TestTheGuardAdmitsTheRankingCopyTheCopyMakes settles why each target's guard admits
// dispatch_rank beside dispatch: it is the ranking copy, which loadgen copy -make-rank-copy makes
// on the target's own server, from the target, once the guard on dispatch has passed
// (rankCopyDatabase), and which cluster.sh copy guards again before the ranking Dispatch starts on
// it. So the guard passes a server holding it, on dispatch and on the ranking copy itself, and
// still refuses each other database beside them: a production instance's broker, and a database
// named like the ranking copy that the copy does not make.
func TestTheGuardAdmitsTheRankingCopyTheCopyMakes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const addr = "198.51.100.20"
	targets := []struct {
		name   string
		target copyTarget
		held   []string
	}{
		{"cloudsql", cloudSQLCopyTarget{
			DSN:      "postgres://dispatch:secret@" + addr + ":5432/dispatch?sslmode=disable",
			Instance: "loadtest-clone-001", ProdAddress: "192.0.2.10", InstancePrefix: "loadtest-clone-",
		}, []string{"cloudsqladmin", "dispatch", "postgres", "template0", "template1"}},
		{"incluster", inClusterCopyTarget{
			DSN:       "postgres://dispatch:secret@postgres.loadtest-ns.svc:5432/dispatch?sslmode=disable",
			Namespace: "loadtest-ns", ServiceName: "postgres",
			LookupRunLabels: func(context.Context, string, string) (inClusterRunLabels, error) {
				return inClusterRunLabels{ServiceRun: "run-a", LockRun: "run-a"}, nil
			},
		}, []string{"dispatch", "postgres", "template0", "template1"}},
	}
	for _, tc := range targets {
		ranked := append(slices.Clone(tc.held), copyRankDatabase)
		for _, current := range []string{"dispatch", copyRankDatabase} {
			probe := fakeCopyProbe{addr: addr, curDB: current, dbs: ranked, version: "18.7"}
			if _, err := copyDatabase(ctx, tc.target, copyOptions{CheckTargetOnly: true, Probe: probe}); err != nil {
				t.Errorf("%s: the guard on %s refuses a server that holds the ranking copy the copy makes: %v", tc.name, current, err)
			}
		}
		for _, other := range []string{"broker", copyRankDatabase + "_old"} {
			probe := fakeCopyProbe{addr: addr, curDB: copyRankDatabase, dbs: append(slices.Clone(ranked), other), version: "18.7"}
			if _, err := copyDatabase(ctx, tc.target, copyOptions{CheckTargetOnly: true, Probe: probe}); err == nil || !strings.Contains(err.Error(), other) {
				t.Errorf("%s: the guard on the ranking copy of a server that also holds %s answered %v, want a refusal naming %s", tc.name, other, err, other)
			}
		}
	}
}

// TestTheCloudSQLGuardAdmitsTheNeighbourDatabasesOnAScratchInstanceAlone: the guard runs again at
// each run's start, after loadgen neighbour-seed has made its databases, so on an instance of the
// scratch prefix it admits the databases of neighbourDatabasePrefix beside dispatch; on an
// instance outside that prefix it refuses them, and it still refuses every other extra database,
// production's own neighbours among them.
func TestTheCloudSQLGuardAdmitsTheNeighbourDatabasesOnAScratchInstanceAlone(t *testing.T) {
	ctx := context.Background()
	const addr = "198.51.100.20"
	scratch := cloudSQLCopyTarget{
		DSN:      "postgres://dispatch:secret@" + addr + ":5432/dispatch?sslmode=disable",
		Instance: "loadtest-clone-001", ProdAddress: "192.0.2.10", InstancePrefix: "loadtest-clone-",
	}
	clone := []string{"cloudsqladmin", "dispatch", "postgres", "template0", "template1"}
	withNeighbours := append(slices.Clone(clone), "loadtest_neighbour_broker", "loadtest_neighbour_legion_alpha")
	probe := func(dbs []string) fakeCopyProbe {
		return fakeCopyProbe{addr: addr, curDB: "dispatch", dbs: dbs, version: "18.7"}
	}

	if _, err := copyDatabase(ctx, scratch, copyOptions{CheckTargetOnly: true, Probe: probe(withNeighbours)}); err != nil {
		t.Fatalf("the guard on a scratch instance holding the neighbour databases refused it: %v", err)
	}
	outside := scratch
	outside.Instance = "example-prod-instance"
	if _, err := copyDatabase(ctx, outside, copyOptions{CheckTargetOnly: true, Probe: probe(withNeighbours)}); err == nil {
		t.Error("the guard passed the neighbour databases on an instance outside the scratch prefix")
	}
	for _, other := range []string{"broker", "legion_infra", "zq7w_unlisted", "neighbour_broker"} {
		if _, err := copyDatabase(ctx, scratch, copyOptions{CheckTargetOnly: true, Probe: probe(append(slices.Clone(withNeighbours), other))}); err == nil || !strings.Contains(err.Error(), other) {
			t.Errorf("the guard on a scratch instance that also holds %s answered %v, want a refusal naming it", other, err)
		}
	}
}

// TestTheRestoreCreateStepGuardsAnEmptyScratchInstanceFromPostgres: a scratch instance Cloud SQL
// has just made holds no dispatch, and the restore's create step runs the guard before it makes
// one, from the instance's postgres database. So with -restore-create the guard takes postgres as
// the current database on an instance holding no dispatch, after every other check has passed, and
// nowhere else: not once dispatch exists, not without the flag (any other step), and not on an
// instance outside the prefix or at production's address.
func TestTheRestoreCreateStepGuardsAnEmptyScratchInstanceFromPostgres(t *testing.T) {
	ctx := context.Background()
	const addr = "198.51.100.20"
	empty := []string{"cloudsqladmin", "postgres", "template0", "template1"}
	scratch := func(restoreCreate bool) cloudSQLCopyTarget {
		return cloudSQLCopyTarget{
			DSN:      "postgres://dispatch:secret@" + addr + ":5432/postgres?sslmode=disable",
			Instance: "loadtest-clone-001", ProdAddress: "192.0.2.10", InstancePrefix: "loadtest-clone-",
			RestoreCreate: restoreCreate,
		}
	}
	onPostgres := func(addr string, dbs []string) fakeCopyProbe {
		return fakeCopyProbe{addr: addr, curDB: "postgres", dbs: dbs, version: "18.7"}
	}

	if _, err := copyDatabase(ctx, scratch(true), copyOptions{CheckTargetOnly: true, Probe: onPostgres(addr, empty)}); err != nil {
		t.Fatalf("-restore-create on an empty scratch instance's postgres was refused: %v", err)
	}

	outsidePrefix := scratch(true)
	outsidePrefix.Instance = "example-prod-instance"
	atProduction := scratch(true)
	atProduction.DSN = "postgres://dispatch:secret@192.0.2.10:5432/postgres?sslmode=disable"
	for _, refused := range []struct {
		what   string
		target cloudSQLCopyTarget
		probe  fakeCopyProbe
		want   string
	}{
		{"-restore-create on an instance that holds dispatch", scratch(true), onPostgres(addr, append(slices.Clone(empty), "dispatch")), "current_database()"},
		{"postgres without -restore-create", scratch(false), onPostgres(addr, empty), "current_database()"},
		{"-restore-create on an instance outside the prefix", outsidePrefix, onPostgres(addr, empty), "prefix"},
		{"-restore-create at production's address", atProduction, onPostgres("192.0.2.10", empty), "matches production address"},
		{"-restore-create on another server than the DSN's", scratch(true), onPostgres("198.51.100.77", empty), "is not the DSN host"},
		{"-restore-create on an instance that holds a foreign database", scratch(true), onPostgres(addr, append(slices.Clone(empty), "broker")), "broker"},
	} {
		_, err := copyDatabase(ctx, refused.target, copyOptions{CheckTargetOnly: true, Probe: refused.probe})
		if err == nil || !strings.Contains(err.Error(), refused.want) {
			t.Errorf("%s: the guard answered %v, want a refusal naming %q", refused.what, err, refused.want)
			continue
		}
		t.Logf("%s: refused: %v", refused.what, err)
	}
}

// TestRestoreCreateIsTheCloudSQLCheckTargetsAlone: -restore-create reaches the Cloud SQL guard
// of -check-target alone; with -target incluster or with any mode that writes, it is refused
// before anything connects.
func TestRestoreCreateIsTheCloudSQLCheckTargetsAlone(t *testing.T) {
	dsnPath := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsnPath, []byte("postgres://user@198.51.100.20:5432/postgres?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cloudsql := []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-instance", "loadtest-clone-1", "-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-clone-"}
	target, _, err := parseCopyCLI(append(slices.Clone(cloudsql), "-check-target", "-restore-create"))
	if err != nil {
		t.Fatalf("-check-target -restore-create on -target cloudsql was refused: %v", err)
	}
	if got, ok := target.(cloudSQLCopyTarget); !ok || !got.RestoreCreate {
		t.Fatalf("-restore-create built %#v, want a Cloud SQL target with the restore's create step", target)
	}
	if target, _, err := parseCopyCLI(append(slices.Clone(cloudsql), "-check-target")); err != nil || target.(cloudSQLCopyTarget).RestoreCreate {
		t.Fatalf("-check-target alone built %#v (%v), want no restore create step", target, err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"-target incluster", []string{"-dsn-file", dsnPath, "-target", "incluster", "-namespace", "loadtest-ns", "-check-target", "-restore-create"}},
		{"the multiply", append(slices.Clone(cloudsql), "-restore-create", "-multiple", "2", "-private-projects", "none", "-out", t.TempDir())},
		{"-make-rank-copy", append(slices.Clone(cloudsql), "-restore-create", "-make-rank-copy")},
		{"-drop-rank-copy", append(slices.Clone(cloudsql), "-restore-create", "-drop-rank-copy")},
	} {
		if _, _, err := parseCopyCLI(tc.args); err == nil || !strings.Contains(err.Error(), "-restore-create") {
			t.Errorf("-restore-create with %s answered %v, want a refusal naming -restore-create", tc.name, err)
		}
	}
}

// TestTheTargetGuardHoldsTheAuthProxyToTheDirectAddress: with -proxy-address, the guard's proof takes
// a proxy that forwards to the server the DSN's own address reaches, refuses one that reaches another
// server, or the same start on a server that does not hold the direct session, naming both sides, and
// refuses a proxy that takes no connection.
func TestTheTargetGuardHoldsTheAuthProxyToTheDirectAddress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := storetest.Open(t).Pool.Config().ConnString()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			client, err := proxy.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))))
			if err != nil {
				_ = client.Close()
				continue
			}
			go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
			go func() { _, _ = io.Copy(client, server); _ = client.Close() }()
		}
	}()
	address := proxy.Addr().String()
	if err := proveProxyInstance(ctx, dsn, address, newLogger("test")); err != nil {
		t.Errorf("a proxy that forwards to the DSN's own server was refused: %v", err)
	}
	if err := proxy.Close(); err != nil {
		t.Fatal(err)
	}
	if err := proveProxyInstance(ctx, dsn, address, newLogger("test")); err == nil || !strings.Contains(err.Error(), address) {
		t.Errorf("a proxy that takes no connection answered %v, want a refusal naming %s", err, address)
	}

	at := time.Date(2026, 12, 22, 9, 0, 0, 123456000, time.UTC)
	for _, other := range []struct {
		what   string
		proxy  proxyReading
		naming []string
	}{
		{"another server", proxyReading{Started: at.Add(-time.Microsecond)}, []string{"198.51.100.20:5432", "2026-12-22T09:00:00.123456Z", "127.0.0.1:5432", "2026-12-22T09:00:00.123455Z"}},
		{"a server of the same start without the direct session", proxyReading{Started: at}, []string{"198.51.100.20:5432", "127.0.0.1:5432", "session"}},
	} {
		err := proxyDifference("198.51.100.20:5432", at, "127.0.0.1:5432", other.proxy)
		for _, want := range other.naming {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s answered %v, want a refusal naming %s", other.what, err, want)
			}
		}
	}
}

// TestTheProxyAddressIsTheCloudSQLCheckTargetsAlone: -proxy-address reaches the Cloud SQL guard of
// -check-target alone, and is an address with its port.
func TestTheProxyAddressIsTheCloudSQLCheckTargetsAlone(t *testing.T) {
	dsnPath := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsnPath, []byte("postgres://user@198.51.100.20:5432/dispatch?sslmode=require\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cloudsql := []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-instance", "loadtest-clone-1", "-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-clone-"}
	if _, opts, err := parseCopyCLI(append(slices.Clone(cloudsql), "-check-target", "-proxy-address", "127.0.0.1:5432")); err != nil || opts.ProxyAddress != "127.0.0.1:5432" {
		t.Fatalf("-check-target -proxy-address on -target cloudsql gave the proxy %q (%v)", opts.ProxyAddress, err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"-target incluster", []string{"-dsn-file", dsnPath, "-target", "incluster", "-namespace", "loadtest-ns", "-check-target", "-proxy-address", "127.0.0.1:5432"}},
		{"-drop-rank-copy", append(slices.Clone(cloudsql), "-proxy-address", "127.0.0.1:5432", "-drop-rank-copy")},
		{"no port", append(slices.Clone(cloudsql), "-check-target", "-proxy-address", "127.0.0.1")},
		{"no port number", append(slices.Clone(cloudsql), "-check-target", "-proxy-address", "127.0.0.1:postgres")},
	} {
		if _, _, err := parseCopyCLI(tc.args); err == nil || !strings.Contains(err.Error(), "-proxy-address") {
			t.Errorf("-proxy-address with %s answered %v, want a refusal naming -proxy-address", tc.name, err)
		}
	}
}

// TestTheDeadlockTimeoutIsTheCloudSQLCheckTargetsAlone: -deadlock-timeout reaches the Cloud SQL guard of
// -check-target alone.
func TestTheDeadlockTimeoutIsTheCloudSQLCheckTargetsAlone(t *testing.T) {
	dsnPath := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsnPath, []byte("postgres://user@198.51.100.20:5432/dispatch?sslmode=require\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cloudsql := []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-instance", "loadtest-clone-1", "-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-clone-"}
	if _, opts, err := parseCopyCLI(append(slices.Clone(cloudsql), "-check-target", "-max-worker-processes", "32")); err != nil || opts.WorkerProcesses != 32 {
		t.Errorf("-check-target -max-worker-processes on -target cloudsql gave %d (%v)", opts.WorkerProcesses, err)
	}
	if _, _, err := parseCopyCLI(append(slices.Clone(cloudsql), "-max-worker-processes", "32")); err == nil || !strings.Contains(err.Error(), "-max-worker-processes") {
		t.Errorf("-max-worker-processes on a multiply answered %v, want a refusal naming it", err)
	}
	if _, opts, err := parseCopyCLI(append(slices.Clone(cloudsql), "-check-target", "-deadlock-timeout", "10s")); err != nil || opts.DeadlockTimeout != 10*time.Second {
		t.Fatalf("-check-target -deadlock-timeout on -target cloudsql gave %s (%v)", opts.DeadlockTimeout, err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"-target incluster", []string{"-dsn-file", dsnPath, "-target", "incluster", "-namespace", "loadtest-ns", "-check-target", "-deadlock-timeout", "10s"}},
		{"-drop-rank-copy", append(slices.Clone(cloudsql), "-deadlock-timeout", "10s", "-drop-rank-copy")},
	} {
		if _, _, err := parseCopyCLI(tc.args); err == nil || !strings.Contains(err.Error(), "-deadlock-timeout") {
			t.Errorf("-deadlock-timeout with %s answered %v, want a refusal naming -deadlock-timeout", tc.name, err)
		}
	}
}

// A change of max_worker_processes restarts the server, so the read takes a connection that is refused as not yet.
func TestTheTargetGuardWaitsForTheServersWorkerProcesses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	cfg, err := pgx.ParseConfig(pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	var held int
	if err := pool.QueryRow(ctx, `select setting::int from pg_settings where name = 'max_worker_processes'`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	restarting, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restarting.Close() }()
	refused := make(chan struct{})
	go func() {
		first := true
		for {
			client, err := restarting.Accept()
			if err != nil {
				return
			}
			if first {
				first = false
				_ = client.Close()
				close(refused)
				continue
			}
			server, err := net.Dial("tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))))
			if err != nil {
				_ = client.Close()
				continue
			}
			go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
			go func() { _, _ = io.Copy(client, server); _ = client.Close() }()
		}
	}()
	through := cfg.Copy()
	address := restarting.Addr().(*net.TCPAddr)
	through.Host, through.Port, through.Fallbacks = address.IP.String(), uint16(address.Port), nil
	if err := awaitMaxWorkerProcesses(ctx, through, held, time.Minute); err != nil {
		t.Errorf("a server that refused its first connection and holds %d was refused: %v", held, err)
	}
	select {
	case <-refused:
	default:
		t.Error("no connection was refused, so the wait for a restart was not tried")
	}
	if err := awaitMaxWorkerProcesses(ctx, cfg, held+1, 0); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("max_worker_processes is %d", held)) || !strings.Contains(err.Error(), fmt.Sprintf("not %d", held+1)) {
		t.Errorf("a server at %d answered %v, want a refusal naming it and %d", held, err, held+1)
	}
}

// TestTheTargetGuardHoldsTheServerToTheDeadlockTimeout: the guard takes the server's own deadlock_timeout,
// waits for a change that has not reached the server yet, and refuses another value, naming both.
func TestTheTargetGuardHoldsTheServerToTheDeadlockTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := storetest.Open(t).Pool.Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := requireDeadlockTimeout(ctx, pool, time.Second, 0); err != nil {
		t.Errorf("a server at PostgreSQL's default was refused at 1s: %v", err)
	}
	if err := requireDeadlockTimeout(ctx, pool, 10*time.Second, 0); err == nil || !strings.Contains(err.Error(), "deadlock_timeout is 1s") || !strings.Contains(err.Error(), "not 10s") {
		t.Errorf("a server at 1s answered %v, want a refusal naming 1s and 10s", err)
	}
	changed := make(chan error, 1)
	time.AfterFunc(200*time.Millisecond, func() {
		_, err := pool.Exec(ctx, "set deadlock_timeout = '10s'")
		changed <- err
	})
	if err := requireDeadlockTimeout(ctx, pool, 10*time.Second, time.Minute); err != nil {
		t.Errorf("a server that came to 10s within the wait was refused: %v", err)
	}
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
}

// TestNoFlagBuildsATestTarget proves that no command-line flag or -target value can construct a
// test target or bypass the production guard, and that storeTestCopyTarget itself refuses any
// database outside storetest's dispatch_test_* prefix.
func TestNoFlagBuildsATestTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dsnPath := filepath.Join(dir, "dsn")
	if err := os.WriteFile(dsnPath, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}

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

	for _, badTarget := range []string{"", "test", "storetest", "dispatch_test", "local", "postgres"} {
		args := []string{"-dsn-file", dsnPath, "-target", badTarget, "-check-target"}
		if _, _, err := parseCopyCLI(args); err == nil {
			t.Errorf("parseCopyCLI accepted -target=%q; want refusal", badTarget)
		}
	}

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing -instance", []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-clone-", "-check-target"}, "-instance"},
		{"missing -prod-address", []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-instance", "loadtest-clone-1", "-instance-prefix", "loadtest-clone-", "-check-target"}, "-prod-address"},
		{"missing -instance-prefix", []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-instance", "loadtest-clone-1", "-prod-address", "192.0.2.10", "-check-target"}, "-instance-prefix"},
		{"passing -project is an unknown flag", []string{"-dsn-file", dsnPath, "-target", "cloudsql", "-project", "example-project", "-instance", "loadtest-clone-1", "-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-clone-", "-check-target"}, "flag provided but not defined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := parseCopyCLI(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parseCopyCLI(%v) = %v, want error naming %s", tc.args, err, tc.want)
			}
		})
	}

	stTarget := storeTestCopyTarget{}
	nonTestProbe := fakeCopyProbe{curDB: "dispatch", version: "18.7"}
	if _, err := stTarget.guard(context.Background(), nonTestProbe); err == nil || !strings.Contains(err.Error(), "dispatch_test_") {
		t.Fatalf("storeTestCopyTarget on \"dispatch\" = %v, want dispatch_test_ prefix refusal", err)
	}
}

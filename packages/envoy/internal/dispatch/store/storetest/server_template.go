package storetest

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testservicetiming"
)

type scheme struct {
	prefix     string
	suffix     string
	buildClass string
	holdClass  string
}

var openScheme = scheme{
	prefix:     "dispatch_shared_v1_",
	suffix:     templateSuffix,
	buildClass: "envoy dispatch storetest template build",
	holdClass:  "envoy dispatch storetest template hold",
}

var openSet = struct {
	scheme  scheme
	digest  func() (string, error)
	migrate func(databaseURL string) error
}{openScheme, sync.OnceValues(templateDigest), migrateWithThisTree}

const bazelTemplateEnv = "DISPATCH_TEST_BAZEL_TEMPLATE"

// BazelTemplateTime is the time that the clock of the snapshot action's server stands at: the newest
// migration's. So a row that a migration writes with now() is later than every row that a migration
// dates itself, as in a served database.
func BazelTemplateTime() (time.Time, error) {
	set, err := store.EmbeddedMigrations()
	if err != nil {
		return time.Time{}, err
	}
	newest := slices.MaxFunc(set, func(a, b pgmigrate.Migration) int { return cmp.Compare(a.Version, b.Version) })
	at, err := time.Parse("20060102150405", strconv.Itoa(newest.Version))
	if err != nil {
		return time.Time{}, fmt.Errorf("read the time in the name of the newest migration %s: %w", newest.Name, err)
	}
	return at, nil
}

// BuildBazelTemplate makes Open's template on the snapshot action's private PostgreSQL server.
func BuildBazelTemplate(socketDir string) (string, error) {
	server := url.URL{
		Scheme:   "postgres",
		User:     url.User("postgres"),
		RawQuery: url.Values{"host": {socketDir}, "sslmode": {"disable"}}.Encode(),
	}
	c, err := openTemplateConn(server, time.Time{}, false)
	if err != nil {
		return "", err
	}
	defer c.conn.Close(context.Background())
	// The catalog's files keep the build's name.
	c.suffix = func() (string, error) { return "snapshot", nil }
	digest, err := openSet.digest()
	if err != nil {
		return "", err
	}
	name, made, _, err := serverTemplate(c, openSet.scheme, digest, emptyTemplate, openSet.migrate, time.Time{}, false)
	if err != nil {
		return "", err
	}
	if !made {
		return "", fmt.Errorf("the snapshot server already has template %s", name)
	}
	if _, err := c.conn.Exec(context.Background(), "comment on database "+pgx.Identifier{name}.Sanitize()+" is '"+digest+"'"); err != nil {
		return "", fmt.Errorf("mark the snapshot template %s: %w", name, err)
	}
	return name, nil
}

var templateForm = strings.Join(slices.Concat([]string{testdb.WithoutJIT("<template>")}, templateSteps, searchIndexStatements(), retiredIndexSteps(), []string{textTreePartitionStep, facts.HandWrittenRows}), "\n")

var textTreePartitionStep = fmt.Sprintf("partition text_trees for version %d", pmdoc.DisplayTreeVersion)

func searchIndexStatements() []string {
	var statements []string
	for _, index := range store.SearchIndexes() {
		statements = append(statements, index.Statement)
	}
	return statements
}

func retiredIndexSteps() []string {
	var steps []string
	for _, name := range store.RetiredIndexes() {
		steps = append(steps, "retire "+name)
	}
	return steps
}

func templateDigest() (string, error) { return digestOf(templateForm) }

func digestOf(form string) (string, error) {
	migrations, err := MigrationsDigest()
	if err != nil {
		return "", err
	}
	recorded, err := recordedTexts()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(migrations + "\x00" + form + "\x00" + recorded))
	return hex.EncodeToString(sum[:]), nil
}

// MigrationsDigest is one digest of the name and the text of each file of the embedded set.
func MigrationsDigest() (string, error) {
	h := sha256.New()
	err := fs.WalkDir(store.Migrations(), "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(store.Migrations(), path)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", path, len(data))
		h.Write(data)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("digest the embedded migrations: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func recordedTexts() (string, error) {
	set, err := store.EmbeddedMigrations()
	if err != nil {
		return "", err
	}
	var lines strings.Builder
	for _, m := range set {
		fmt.Fprintf(&lines, "%d %s\n", m.Version, m.AppliedChecksum())
	}
	return lines.String(), nil
}

func loginKey(login string) string {
	sum := sha256.Sum256([]byte(login))
	return hex.EncodeToString(sum[:6])
}

func (s scheme) templateName(digest, login string) string {
	return s.prefix + digest[:16] + "_" + loginKey(login) + s.suffix
}

func (s scheme) buildPrefix(login string) string {
	return s.prefix + "build_" + loginKey(login) + "_"
}

func (s scheme) namesTemplate(name, key string) bool {
	digest, ok := strings.CutPrefix(name, s.prefix)
	if !ok {
		return false
	}
	digest, ok = strings.CutSuffix(digest, "_"+key+s.suffix)
	return ok && len(digest) == 16 && strings.Trim(digest, "0123456789abcdef") == ""
}

type templateConn struct {
	mu     sync.Mutex
	server url.URL
	conn   *pgx.Conn
	held   map[string]bool
	suffix func() (string, error)
}

func openTemplateConn(server url.URL, end time.Time, bounded bool) (*templateConn, error) {
	conn, err := connectTemplate(server, end, bounded)
	if err != nil {
		return nil, err
	}
	return &templateConn{server: server, conn: conn, held: map[string]bool{}, suffix: randomSuffix}, nil
}

func connectTemplate(server url.URL, end time.Time, bounded bool) (*pgx.Conn, error) {
	return connectPostgres(server, templateApplicationName(os.Getpid()), "template", end, bounded)
}

func templateApplicationName(pid int) string {
	return "storetest template " + strconv.Itoa(pid)
}

func (c *templateConn) reconnectWhereLost(end time.Time, bounded bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.conn.IsClosed() {
		ctx, cancel := context.Background(), func() {}
		if bounded {
			ctx, cancel = context.WithTimeout(ctx, testdb.TimeoutUntil(end))
		}
		err := c.conn.Ping(ctx)
		cancel()
		if err == nil {
			return nil
		}
		closeWithin(c.conn)
	}
	advisorystore.ReportClosed(c.conn)
	conn, err := connectTemplate(c.server, end, bounded)
	if err != nil {
		return err
	}
	c.conn, c.held = conn, map[string]bool{}
	return nil
}

func serverTemplate(c *templateConn, s scheme, digest, from string, migrate func(databaseURL string) error, end time.Time, bounded bool) (name string, made bool, swept []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx := context.Background()
	var login string
	if err := c.conn.QueryRow(ctx, "select current_user").Scan(&login); err != nil {
		return "", false, nil, fmt.Errorf("read the login: %w", err)
	}
	name = s.templateName(digest, login)
	if !c.held[name] {
		if _, err := templateHold(s, name, advisorystore.Shared).Exec(ctx, c.conn); err != nil {
			return "", false, nil, fmt.Errorf("take the hold on the template %s, pg_advisory_lock_shared(hashtext('%s'), hashtext('%s')): %w", name, s.holdClass, name, err)
		}
		c.held[name] = true
	}
	if migrate == nil {
		// A service with a declared snapshot must never migrate a replacement.
		var present bool
		err := c.conn.QueryRow(ctx, `select exists (
			select from pg_database
			where datname = $1 and not datallowconn and datconnlimit <> -2
				and shobj_description(oid, 'pg_database') = $2
		)`, name, digest).Scan(&present)
		if err != nil {
			return "", false, nil, fmt.Errorf("read the Bazel snapshot's template %s: %w", name, err)
		}
		if !present {
			return "", false, nil, fmt.Errorf("Bazel snapshot has no current template %s", name)
		}
		return name, false, nil, nil
	}
	found, err := c.exists(name)
	if err != nil {
		return "", false, nil, err
	}
	if found {
		return name, false, nil, nil
	}
	if made, err = c.buildUnderLock(s, name, login, from, migrate, end, bounded); err != nil {
		return "", false, nil, err
	}
	if !made {
		return name, false, nil, nil
	}
	return name, true, c.sweep(s, name, login), nil
}

func (c *templateConn) exists(name string) (bool, error) {
	var found bool
	if err := c.conn.QueryRow(context.Background(), "select exists (select from pg_database where datname = $1 and datconnlimit <> -2)", name).Scan(&found); err != nil {
		return false, fmt.Errorf("look for the template %s: %w", name, err)
	}
	return found, nil
}

func (c *templateConn) buildUnderLock(s scheme, name, login, from string, migrate func(databaseURL string) error, end time.Time, bounded bool) (made bool, err error) {
	if err := c.waitForBuildLock(s, end, bounded); err != nil {
		return false, err
	}
	defer func() {
		if unlockErr := c.releaseBuildLock(s); unlockErr != nil {
			err = errors.Join(err, unlockErr)
		}
	}()
	if found, err := c.exists(name); err != nil || found {
		return false, err
	}
	ctx := context.Background()
	if _, err := c.conn.Exec(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
		return false, fmt.Errorf("drop the invalid template %s: %w", name, err)
	}
	if err := c.dropUnfinishedBuilds(s, login); err != nil {
		return false, err
	}
	suffix, err := c.suffix()
	if err != nil {
		return false, err
	}
	build := s.buildPrefix(login) + suffix
	if _, err := c.conn.Exec(ctx, cloneStatement(build, from)); err != nil {
		return false, fmt.Errorf("create the template's build %s: %w", build, err)
	}
	if _, err := c.conn.Exec(ctx, testdb.WithoutJIT(build)); err != nil {
		return false, fmt.Errorf("turn JIT off on the template's build %s: %w", build, err)
	}
	connect, err := testdb.WithConnectEnd(databaseURL(c.server, build), end, bounded)
	if err != nil {
		return false, err
	}
	if err := migrate(connect); err != nil {
		return false, fmt.Errorf("migrate the template's build %s: %w", build, err)
	}
	if err := c.endSessionsOn(build); err != nil {
		return false, err
	}
	for _, statement := range []string{
		"alter database " + build + " with allow_connections false",
		"alter database " + build + " rename to " + name,
	} {
		if _, err := c.conn.Exec(ctx, statement); err != nil {
			return false, fmt.Errorf("finish the template (%s): %w", statement, err)
		}
	}
	return true, nil
}

func buildLock(s scheme) string {
	return fmt.Sprintf("class %q", s.buildClass)
}

func templateBuild(s scheme) advisorystore.Take {
	return advisorystore.TakeOf(&advisorystore.StoretestTemplateBuild, advisorystore.Exclusive, advisorystore.Session, s.buildClass)
}

func templateHold(s scheme, name string, mode advisorystore.Mode) advisorystore.Take {
	return advisorystore.TakeOf(&advisorystore.StoretestTemplateHold, mode, advisorystore.Session, s.holdClass, name)
}

func (c *templateConn) releaseBuildLock(s scheme) error {
	if _, err := templateBuild(s).Unlock().Try(context.Background(), c.conn); err != nil {
		return fmt.Errorf("release the template build lock %s: %w", buildLock(s), err)
	}
	return nil
}

func (c *templateConn) waitForBuildLock(s scheme, end time.Time, bounded bool) error {
	ctx := context.Background()
	bound := "no"
	if bounded {
		timeout := min(testdb.TimeoutUntil(end), lockTimeoutMax)
		bound = "a " + timeout.String()
		if _, err := c.conn.Exec(ctx, "select set_config('lock_timeout', $1, false)", strconv.FormatInt(timeout.Milliseconds(), 10)+"ms"); err != nil {
			return fmt.Errorf("bound the wait for the template build lock %s: %w", buildLock(s), err)
		}
	}
	began := time.Now()
	_, err := templateBuild(s).Exec(ctx, c.conn)
	waited := time.Since(began)
	if bounded {
		if _, resetErr := c.conn.Exec(ctx, "reset lock_timeout"); resetErr != nil && err == nil {
			_ = c.releaseBuildLock(s)
			err = fmt.Errorf("reset lock_timeout after the wait: %w", resetErr)
		}
	}
	if err != nil {
		return fmt.Errorf("wait for the template build lock %s (waited %s of %s bound): %w", buildLock(s), waited.Round(time.Millisecond), bound, err)
	}
	return nil
}

const lockTimeoutMax = 2147483647 * time.Millisecond

func (c *templateConn) dropUnfinishedBuilds(s scheme, login string) error {
	ctx := context.Background()
	rows, err := c.conn.Query(ctx, `select datname from pg_database
		where datdba = (select oid from pg_roles where rolname = current_user) and starts_with(datname, $1)`, s.buildPrefix(login))
	if err != nil {
		return fmt.Errorf("list the unfinished template builds: %w", err)
	}
	builds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the unfinished template builds: %w", err)
	}
	for _, build := range builds {
		if _, err := c.conn.Exec(ctx, "drop database if exists "+pgx.Identifier{build}.Sanitize()+" with (force)"); err != nil {
			return fmt.Errorf("drop the unfinished template build %s: %w", build, err)
		}
	}
	return nil
}

func (c *templateConn) endSessionsOn(build string) error {
	ctx, cancel := testwait.MainReadingContext()
	defer cancel()
	var listed int
	var readErr error
	err := testwait.InHelper("storetest", "the client sessions on the template's build "+build+" to end", func() bool {
		if _, readErr = c.conn.Exec(ctx, `select pg_terminate_backend(pid) from pg_stat_activity
			where datname = $1 and backend_type = 'client backend' and usename = current_user`, build); readErr == nil {
			readErr = c.conn.QueryRow(ctx, `select count(*) from pg_stat_activity
				where datname = $1 and backend_type = 'client backend'`, build).Scan(&listed)
		}
		if readErr != nil {
			return c.conn.IsClosed()
		}
		return listed == 0
	})
	switch {
	case readErr != nil && err != nil:
		return fmt.Errorf("%w; its last read failed: %w", err, readErr)
	case readErr != nil:
		return fmt.Errorf("end the sessions on the template's build %s: %w", build, readErr)
	}
	return err
}

func (c *templateConn) sweep(s scheme, name, login string) []string {
	ctx := context.Background()
	rows, err := c.conn.Query(ctx, `select datname from pg_database
		where datdba = (select oid from pg_roles where rolname = current_user) and starts_with(datname, $1) and datname <> $2
		order by datname`, s.prefix, name)
	if err == nil {
		var names []string
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err == nil {
			return c.sweepEach(s, names, loginKey(login))
		}
	}
	fmt.Fprintf(os.Stderr, "storetest: could not list the templates to sweep after making %s: %v\n", name, err)
	return nil
}

func (c *templateConn) sweepEach(s scheme, names []string, key string) []string {
	ctx := context.Background()
	var swept []string
	for _, other := range names {
		if !s.namesTemplate(other, key) || c.held[other] {
			continue
		}
		hold := templateHold(s, other, advisorystore.Tried)
		free, err := hold.Try(ctx, c.conn)
		if err != nil {
			fmt.Fprintf(os.Stderr, "storetest: could not sweep %s: take its hold key: %v\n", other, err)
			return swept
		}
		if !free {
			continue
		}
		_, dropErr := c.conn.Exec(ctx, "drop database "+pgx.Identifier{other}.Sanitize()+" with (force)")
		_, unlockErr := hold.Unlock().Try(ctx, c.conn)
		switch {
		case store.ReadSQLState(dropErr).Is(pgerrcode.InvalidCatalogName):
		case dropErr != nil:
			fmt.Fprintf(os.Stderr, "storetest: could not sweep %s: %v\n", other, dropErr)
		default:
			swept = append(swept, other)
			fmt.Fprintf(os.Stderr, "storetest: swept %s, which no running test process holds\n", other)
		}
		if unlockErr != nil {
			fmt.Fprintf(os.Stderr, "storetest: could not release the hold key of %s after its sweep: %v\n", other, unlockErr)
			return swept
		}
	}
	return swept
}

var openConn struct {
	sync.Mutex
	conn *templateConn
}

func resolveOpen(end time.Time, bounded bool) (string, error) {
	return resolveOpenTiming(end, bounded, true)
}

func resolveOpenTiming(end time.Time, bounded, record bool) (string, error) {
	began := time.Now()
	name, made, host, err := findOrMakeOpen(end, bounded)
	elapsed := time.Since(began)
	took := elapsed.Round(time.Millisecond)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "storetest: Open's template on %s could not be made after %s: %v\n", host, took, err)
	case made:
		fmt.Fprintf(os.Stderr, "storetest: Open's template %s on %s made in %s\n", name, host, took)
	case os.Getenv(bazelTemplateEnv) == "1":
		fmt.Fprintf(os.Stderr, "storetest: Open's template %s on %s found in %s (Bazel snapshot)\n", name, host, took)
	default:
		fmt.Fprintf(os.Stderr, "storetest: Open's template %s on %s found in %s\n", name, host, took)
	}
	if record && made && err == nil {
		err = testservicetiming.Template(elapsed, testdb.Endpoint(os.Getenv(DatabaseURLEnv)))
	}
	return name, err
}

func findOrMakeOpen(end time.Time, bounded bool) (name string, made bool, host string, err error) {
	c, digest, host, err := connectionAndDigest(openSet.digest, end, bounded)
	if err != nil {
		return "", false, host, err
	}
	from, migrate := emptyTemplate, openSet.migrate
	if os.Getenv(bazelTemplateEnv) == "1" {
		snapshot := openSet.scheme
		snapshot.suffix = ""
		name, _, _, err = serverTemplate(c, snapshot, digest, emptyTemplate, nil, end, bounded)
		if err != nil || !withoutOwableIndexes {
			return name, false, host, err
		}
		from, migrate = name, dropOwableIndexesIn
	}
	name, made, _, err = serverTemplate(c, openSet.scheme, digest, from, migrate, end, bounded)
	return name, made, host, err
}

func connectionAndDigest(digestOf func() (string, error), end time.Time, bounded bool) (c *templateConn, digest, host string, err error) {
	raw, set, err := serverFromEnv()
	if err != nil {
		return nil, "", "", err
	}
	if !set {
		return nil, "", "", errors.New(DatabaseURLEnv + " is unset")
	}
	server, _ := url.Parse(raw)
	if c, err = templateConnection(*server, end, bounded); err != nil {
		return nil, "", server.Host, err
	}
	digest, err = digestOf()
	return c, digest, server.Host, err
}

// onServer holds a serverTemplateAsk by the prefix that ServerTemplate was given.
var onServer sync.Map

type serverTemplateAsk struct {
	digest func() (string, error)
	mu     sync.Mutex
	name   string
	failed error
}

// ServerTemplate returns the name of a template that belongs to the server, as Open's does, for a
// package whose tests make their own copies: the store package's, which Open's callers import. The
// first call, which can be MakeServerTemplate's, finds it or makes it with migrate, and this
// process holds it until it ends. Each later call looks for it again, and makes it again where the
// hold was lost with the template connection and a sweep dropped it. A template that the first call
// could not make is not tried again. prefix begins the names of this kind of template and of no
// other, and form names each step of migrate that the embedded migrations do not show.
//
// The store package's template of the newest version is named dispatch_store_v1_<16 hex>_<12 hex>,
// and each test process of that login copies the same one, also where each test runs in a process
// of its own. Its name covers the migration files, form and the text recorded as applied for each
// version, but follows neither the Go code of Store.Migrate and BuildSearchIndexes nor whether the
// server loads pg_textsearch. After a change to those that leaves the migration files, form and
// recorded texts as they are, a run on a server that outlives runs finds the template that an older
// runner built, and uses it. On such a server, drop that template by hand
// when no run is going: drop database <name> with (force), with the name in the binary's found
// line. The next run then makes it again with the new runner.
func ServerTemplate(t testing.TB, prefix, form string, migrate func(databaseURL string) error) string {
	t.Helper()
	end, bounded := testdb.ConnectEnd(t)
	name, err := findOrMakeOnServer(prefix, form, migrate, end, bounded)
	if err != nil {
		t.Fatalf("find or make the server's template %s…: %v", prefix, err)
	}
	return name
}

// MakeServerTemplate finds or makes ServerTemplate's template for a TestMain, before the tests, so
// that its time is no part of the time of whichever test asks first. Each test that asks for a
// template that could not be made fails with the error that this answers.
func MakeServerTemplate(prefix, form string, migrate func(databaseURL string) error) error {
	end, bounded := testwait.MainGiveUpAt()
	_, err := findOrMakeOnServer(prefix, form, migrate, end, bounded)
	return err
}

func findOrMakeOnServer(prefix, form string, migrate func(databaseURL string) error, end time.Time, bounded bool) (string, error) {
	kept, _ := onServer.LoadOrStore(prefix, &serverTemplateAsk{digest: sync.OnceValues(func() (string, error) {
		return digestOf(testdb.WithoutJIT("<template>") + "\n" + form)
	})})
	ask := kept.(*serverTemplateAsk)
	ask.mu.Lock()
	defer ask.mu.Unlock()
	if ask.failed != nil {
		return "", ask.failed
	}
	began := time.Now()
	s := scheme{prefix: prefix, suffix: templateSuffix, buildClass: prefix + " build", holdClass: prefix + " hold"}
	build := migrate
	if withoutOwableIndexes {
		build = func(databaseURL string) error {
			if err := migrate(databaseURL); err != nil {
				return err
			}
			return dropOwableIndexesIn(databaseURL)
		}
	}
	var name string
	var made bool
	c, digest, host, err := connectionAndDigest(ask.digest, end, bounded)
	if err == nil {
		name, made, _, err = serverTemplate(c, s, digest, emptyTemplate, build, end, bounded)
	}
	if err != nil {
		if ask.name == "" {
			ask.failed = err
		}
		return "", err
	}
	if made || ask.name == "" {
		how := "found"
		if made {
			how = "made"
		}
		fmt.Fprintf(os.Stderr, "storetest: the template %s on %s %s in %s\n", name, host, how, time.Since(began).Round(time.Millisecond))
	}
	ask.name = name
	return name, nil
}

func templateConnection(server url.URL, end time.Time, bounded bool) (*templateConn, error) {
	openConn.Lock()
	defer openConn.Unlock()
	if openConn.conn != nil {
		return openConn.conn, openConn.conn.reconnectWhereLost(end, bounded)
	}
	c, err := openTemplateConn(server, end, bounded)
	if err != nil {
		return nil, err
	}
	openConn.conn = c
	return c, nil
}

func listSharedTemplates(bound time.Time) {
	openConn.Lock()
	c := openConn.conn
	openConn.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithDeadline(context.Background(), bound)
	defer cancel()
	rows, err := c.conn.Query(ctx, "select datname from pg_database where starts_with(datname, $1)", openSet.scheme.prefix)
	var names []string
	if err == nil {
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "storetest: the shared templates on %s could not be read after this binary's tests: %v\n", c.server.Host, err)
		return
	}
	slices.Sort(names)
	fmt.Fprintf(os.Stderr, "storetest: shared templates on %s after this binary's tests: %s\n", c.server.Host, namesOrNone(names))
}

func namesOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

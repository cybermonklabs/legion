package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The owner check of added migrations runs them on a scratch database of a Postgres server whose
// role is a superuser: a copy of a template that holds the base's migrations, run once per base set
// and kept on the server (scratchServer.template). Each run of the check makes its own copy and its
// own roles, and drops both when it ends (scratchRun).
//
// The databases the check makes are named by these prefixes. A template is templatePrefix and the
// first 16 hex of its set's digest (setDigests); a template being built is buildPrefix and 16
// random hex; a run's copy is runPrefix and 16 random hex. To drop the templates by hand:
//
//	select format('drop database %I with (force);', datname) from pg_database where datname like 'em\_template\_v1\_%';
const (
	templatePrefix = "em_template_v1_"
	buildPrefix    = templatePrefix + "build_"
	runPrefix      = "em_run_"
	// buildClass is the build lock's class, pg_advisory_lock(hashtext(buildClass), 0), and
	// holdClass the class of the hold each process keeps on a template it uses,
	// pg_advisory_lock_shared(hashtext(holdClass), hashtext(<template>)): the two-key forms, which
	// never meet storetest's or Dispatch's one-key locks.
	buildClass = "envoy edited-migrations template build"
	holdClass  = "envoy edited-migrations template hold"
	// versionTable is the table Dispatch's runner records each applied migration in.
	versionTable = "schema_migrations"
	// buildLockTimeoutCap is the standalone server-side lock_timeout cap for waiting on the
	// template build lock.
	buildLockTimeoutCap = 10 * time.Minute
	// holdCleanupTimeout bounds lock_timeout restore, advisory unlock, and connection close when
	// cleaning up after a canceled or timed-out caller context.
	holdCleanupTimeout = 5 * time.Second
	// runCleanupTimeout bounds dropping a scratch run's database and roles after the caller's
	// context may already have ended.
	runCleanupTimeout = 30 * time.Second
)

// versionTableDDL is the version table Dispatch's runner creates before it applies anything
// (internal/dispatch/store's prepareVersionTable), so a template holds the table its record names.
var versionTableDDL = `create table if not exists schema_migrations (
	version bigint primary key,
	applied_at timestamptz not null default now(),
	` + pgmigrate.IdentityColumns + `
)`

// templateForm names how a template is built, so a change to it moves every template's name as a
// change to a migration does.
var templateForm = "em v1: " + versionTableDDL + "; pgmigrate.Exec and ExecNonTransactional, then pgmigrate.Record"

// scratch is the server the check runs added migrations on: run sets its URL from --postgres, and
// the package's tests from DISPATCH_TEST_DATABASE_URL. A run that needs it and finds no URL cannot
// take the check.
var scratch = &scratchServer{}

// scratchServer is one Postgres server: the connection that holds this process's templates and
// takes the build lock, and the pool its runs make and drop their databases and roles through.
type scratchServer struct {
	url string
	// buildLockTimeout caps the server-side lock_timeout for the template build lock; zero is
	// buildLockTimeoutCap.
	buildLockTimeout time.Duration

	mu    sync.Mutex
	hold  *pgx.Conn
	held  map[string]bool
	admin *pgxpool.Pool
}

// configure points the server at url and closes any connection to a server it named before.
func (s *scratchServer) configure(url string) {
	s.close()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.url = url
}

// invalidateHold closes s.hold and clears every recorded template hold. s.mu is held.
func (s *scratchServer) invalidateHold() {
	if s.hold != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), holdCleanupTimeout)
		_ = s.hold.Close(cleanupCtx)
		cancel()
		s.hold = nil
	}
	s.held = nil
}

// close closes the server's connections, which releases this process's holds on its templates.
func (s *scratchServer) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidateHold()
	if s.admin != nil {
		s.admin.Close()
		s.admin = nil
	}
}

// databaseURL is the server's URL naming database.
func (s *scratchServer) databaseURL(database string) (string, error) {
	server, err := url.Parse(s.url)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		return "", errors.New("the Postgres URL does not parse")
	}
	server.Path, server.RawPath = "/"+database, ""
	query := server.Query()
	query.Del("dbname")
	query.Del("database")
	server.RawQuery = query.Encode()
	return server.String(), nil
}

// connect opens the hold connection and the admin pool where they are not open. s.mu is held.
func (s *scratchServer) connect(ctx context.Context) error {
	if s.url == "" {
		return errors.New("no Postgres server is given: pass --postgres <url> naming a server whose role is a superuser")
	}
	admin, err := s.databaseURL("postgres")
	if err != nil {
		return err
	}
	if s.hold == nil || s.hold.IsClosed() {
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			return fmt.Errorf("connect to the Postgres server: %w", err)
		}
		var superuser bool
		if err := conn.QueryRow(ctx, "select rolsuper from pg_catalog.pg_roles where rolname = current_user").Scan(&superuser); err != nil || !superuser {
			_ = conn.Close(ctx)
			if err == nil {
				err = errors.New("its role is not a superuser")
			}
			return fmt.Errorf("the Postgres server cannot run the check: %w", err)
		}
		s.hold, s.held = conn, map[string]bool{}
	}
	if s.admin == nil {
		config, err := pgxpool.ParseConfig(admin)
		if err != nil {
			return errors.New("the Postgres URL does not parse")
		}
		config.MaxConns = 4
		if s.admin, err = pgxpool.NewWithConfig(ctx, config); err != nil {
			return fmt.Errorf("connect to the Postgres server: %w", err)
		}
	}
	return nil
}

// setDigests is the digest of each prefix of set, from the empty one to the whole set: each the
// SHA-256 of the one before it and the next migration's version, name, checksum and transaction
// mode, from templateForm's. A template is named by the digest of its whole set, so a build finds
// the template of the longest prefix of its set that the server holds and starts from it.
func setDigests(set []pgmigrate.Migration) []string {
	sum := sha256.Sum256([]byte(templateForm))
	digests := []string{hex.EncodeToString(sum[:])}
	for _, migration := range set {
		sum = sha256.Sum256(fmt.Appendf(sum[:], "\x00%d\x00%s\x00%s\x00%t", migration.Version, migration.Name, migration.Checksum, migration.NonTransactional))
		digests = append(digests, hex.EncodeToString(sum[:]))
	}
	return digests
}

func templateName(digest string) string { return templatePrefix + digest[:16] }

// template answers the name of the template that holds set, migrated in version order: the one
// the server holds, else one it builds. It takes this process's hold on the template before it
// looks, so no other process's sweep drops it while this process runs.
//
// A build takes the build lock, looks again, drops what a build cut off left (a database of the
// template's name that a drop left invalid, and every unfinished build), then copies the template
// of the longest prefix of set that the server holds (template1 where it holds none), applies the
// rest of set with pgmigrate's runners, closes the build to connections and renames it. It then
// sweeps: it drops each other template that no running process holds.
func (s *scratchServer) template(ctx context.Context, set []pgmigrate.Migration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.connect(ctx); err != nil {
		return "", err
	}
	// A cancelled wait closes the hold connection, and every template hold went with it: clear them
	// here, once, for every path out of this function.
	defer func() {
		if s.hold != nil && s.hold.IsClosed() {
			s.invalidateHold()
		}
	}()
	digests := setDigests(set)
	name := templateName(digests[len(set)])
	if err := s.takeHold(ctx, name); err != nil {
		return "", err
	}
	if found, err := s.exists(ctx, name); err != nil || found {
		return name, err
	}
	if err := s.build(ctx, name, set, digests); err != nil {
		return "", err
	}
	s.sweep(ctx, name)
	return name, nil
}

func (s *scratchServer) takeHold(ctx context.Context, name string) error {
	if s.held[name] {
		return nil
	}
	if _, err := s.hold.Exec(ctx, "select pg_advisory_lock_shared(hashtext($1), hashtext($2))", holdClass, name); err != nil {
		return fmt.Errorf("take the hold on the template %s: %w", name, err)
	}
	s.held[name] = true
	return nil
}

// exists reports whether a valid database named name is on the server: a drop cut off leaves one
// marked invalid (datconnlimit -2), which no copy can be made of.
func (s *scratchServer) exists(ctx context.Context, name string) (bool, error) {
	var found bool
	if err := s.hold.QueryRow(ctx, "select exists (select from pg_catalog.pg_database where datname = $1 and datconnlimit <> -2)", name).Scan(&found); err != nil {
		return false, fmt.Errorf("look for the template %s: %w", name, err)
	}
	return found, nil
}

// buildLockWait returns the server-side lock_timeout for acquiring the template build lock: the
// lesser of limit (buildLockTimeoutCap when non-positive) and ctx's deadline measured from now,
// truncated to whole milliseconds and clamped to at least 1 ms because PostgreSQL treats 0ms as
// unbounded.
func buildLockWait(ctx context.Context, now time.Time, limit time.Duration) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if limit <= 0 {
		limit = buildLockTimeoutCap
	}
	bound := limit
	if deadline, ok := ctx.Deadline(); ok {
		remaining := deadline.Sub(now)
		if remaining <= 0 {
			return 0, context.DeadlineExceeded
		}
		bound = min(bound, remaining)
	}
	if bound < time.Millisecond {
		return time.Millisecond, nil
	}
	return bound.Truncate(time.Millisecond), nil
}

// acquireBuildLock acquires the server-wide template build lock on s.hold under a temporary
// server-side lock_timeout bounded by buildLockWait. On an ordinary server-side lock timeout it
// restores the connection's previous lock_timeout and keeps s.hold and its recorded template
// holds. A connection that cancellation closed is cleared by template's deferred check; one that
// stays open but fails to restore the setting is cleared here. The primary failure is never
// overridden.
func (s *scratchServer) acquireBuildLock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("take the template build lock: %w", err)
	}
	var previous string
	if err := s.hold.QueryRow(ctx, "select pg_catalog.current_setting('lock_timeout')").Scan(&previous); err != nil {
		return fmt.Errorf("read lock_timeout before taking the template build lock: %w", err)
	}
	bound, err := buildLockWait(ctx, time.Now(), s.buildLockTimeout)
	if err != nil {
		return fmt.Errorf("take the template build lock: %w", err)
	}
	setting := strconv.FormatInt(bound.Milliseconds(), 10) + "ms"
	if _, err := s.hold.Exec(ctx, "select pg_catalog.set_config('lock_timeout', $1, false)", setting); err != nil {
		return fmt.Errorf("set lock_timeout %s for the template build lock: %w", bound, err)
	}
	_, lockErr := s.hold.Exec(ctx, "select pg_advisory_lock(hashtext($1), 0)", buildClass)
	if s.hold.IsClosed() {
		if lockErr != nil {
			return fmt.Errorf("take the template build lock (lock_timeout %s): %w", bound, lockErr)
		}
		return fmt.Errorf("take the template build lock (lock_timeout %s): hold connection closed", bound)
	}
	restoreCtx, cancel := context.WithTimeout(context.Background(), holdCleanupTimeout)
	_, restoreErr := s.hold.Exec(restoreCtx, "select pg_catalog.set_config('lock_timeout', $1, false)", previous)
	cancel()
	if restoreErr != nil {
		s.invalidateHold()
		if lockErr != nil {
			return errors.Join(
				fmt.Errorf("take the template build lock (lock_timeout %s): %w", bound, lockErr),
				fmt.Errorf("restore lock_timeout: %w", restoreErr),
			)
		}
		return fmt.Errorf("restore lock_timeout after taking the template build lock: %w", restoreErr)
	}
	if lockErr != nil {
		return fmt.Errorf("take the template build lock (lock_timeout %s): %w", bound, lockErr)
	}
	return nil
}

func (s *scratchServer) build(ctx context.Context, name string, set []pgmigrate.Migration, digests []string) (err error) {
	if err := s.acquireBuildLock(ctx); err != nil {
		return err
	}
	defer func() {
		if s.hold == nil || s.hold.IsClosed() {
			return
		}
		unlockCtx, cancel := context.WithTimeout(context.Background(), holdCleanupTimeout)
		defer cancel()
		if _, unlockErr := s.hold.Exec(unlockCtx, "select pg_advisory_unlock(hashtext($1), 0)", buildClass); unlockErr != nil {
			s.invalidateHold()
			err = errors.Join(err, fmt.Errorf("release the template build lock: %w", unlockErr))
		}
	}()
	if found, err := s.exists(ctx, name); err != nil || found {
		return err
	}
	rows, err := s.hold.Query(ctx, "select datname, datconnlimit <> -2 from pg_catalog.pg_database where starts_with(datname, $1)", templatePrefix)
	if err != nil {
		return fmt.Errorf("list the templates: %w", err)
	}
	valid := map[string]bool{}
	var leftovers []string
	var database string
	var ok bool
	if _, err := pgx.ForEachRow(rows, []any{&database, &ok}, func() error {
		if strings.HasPrefix(database, buildPrefix) || database == name || !ok {
			leftovers = append(leftovers, database)
		} else {
			valid[database] = true
		}
		return nil
	}); err != nil {
		return fmt.Errorf("list the templates: %w", err)
	}
	// Under the build lock no build can still be running: each one listed was cut off.
	for _, leftover := range leftovers {
		if _, err := s.hold.Exec(ctx, "drop database if exists "+pgx.Identifier{leftover}.Sanitize()+" with (force)"); err != nil {
			return fmt.Errorf("drop the unfinished template %s: %w", leftover, err)
		}
	}
	from, start := "template1", 0
	for k := len(set) - 1; k >= 0; k-- {
		if prefix := templateName(digests[k]); valid[prefix] {
			if err := s.takeHold(ctx, prefix); err != nil {
				return err
			}
			from, start = prefix, k
			break
		}
	}
	suffix, err := randomHex(8)
	if err != nil {
		return err
	}
	build := buildPrefix + suffix
	if _, err := s.hold.Exec(ctx, "create database "+pgx.Identifier{build}.Sanitize()+" template "+pgx.Identifier{from}.Sanitize()+" strategy file_copy"); err != nil {
		return fmt.Errorf("create the template build %s from %s: %w", build, from, err)
	}
	if _, err := s.hold.Exec(ctx, testdb.WithoutJIT(build)); err != nil {
		return fmt.Errorf("turn JIT off on the template build %s: %w", build, err)
	}
	buildURL, err := s.databaseURL(build)
	if err != nil {
		return err
	}
	if err := migrateSet(ctx, buildURL, set[start:], from == "template1"); err != nil {
		return fmt.Errorf("migrate the template build %s: %w", build, err)
	}
	// PostgreSQL renames no database another session is on, and copies none either: the build refuses
	// connections from here on, and each session migrateSet's closed connection may still hold ends.
	if _, err := s.hold.Exec(ctx, "alter database "+pgx.Identifier{build}.Sanitize()+" with allow_connections false"); err != nil {
		return fmt.Errorf("close the template build %s to connections: %w", build, err)
	}
	for {
		var sessions int
		if err := s.hold.QueryRow(ctx, `select count(pg_terminate_backend(pid)) from pg_catalog.pg_stat_activity
			where datname = $1 and pid <> pg_backend_pid()`, build).Scan(&sessions); err != nil {
			return fmt.Errorf("end the sessions on the template build %s: %w", build, err)
		}
		if sessions == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	if _, err := s.hold.Exec(ctx, "alter database "+pgx.Identifier{build}.Sanitize()+" rename to "+pgx.Identifier{name}.Sanitize()); err != nil {
		return fmt.Errorf("finish the template %s: %w", name, err)
	}
	return nil
}

// sweep drops each template but name that no running process holds: one whose hold key it takes
// without waiting. A process whose hold waited on that key finds its template gone and builds it
// again. A sweep that fails writes why to stderr and leaves the rest: the template is made all the
// same.
func (s *scratchServer) sweep(ctx context.Context, name string) {
	rows, err := s.hold.Query(ctx, "select datname from pg_catalog.pg_database where starts_with(datname, $1) and not starts_with(datname, $2) and datname <> $3", templatePrefix, buildPrefix, name)
	var others []string
	if err == nil {
		others, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "edited-migrations: could not list the templates to sweep: %v\n", err)
		return
	}
	for _, other := range others {
		if s.held[other] {
			continue
		}
		var free bool
		if err := s.hold.QueryRow(ctx, "select pg_try_advisory_lock(hashtext($1), hashtext($2))", holdClass, other).Scan(&free); err != nil {
			fmt.Fprintf(os.Stderr, "edited-migrations: could not sweep %s: %v\n", other, err)
			return
		}
		if !free {
			continue
		}
		_, dropErr := s.hold.Exec(ctx, "drop database "+pgx.Identifier{other}.Sanitize()+" with (force)")
		_, unlockErr := s.hold.Exec(ctx, "select pg_advisory_unlock(hashtext($1), hashtext($2))", holdClass, other)
		var pgError *pgconn.PgError
		if dropErr != nil && !(errors.As(dropErr, &pgError) && pgError.Code == "3D000") {
			fmt.Fprintf(os.Stderr, "edited-migrations: could not sweep %s: %v\n", other, dropErr)
		}
		if unlockErr != nil {
			fmt.Fprintf(os.Stderr, "edited-migrations: could not release the hold key of %s: %v\n", other, unlockErr)
			return
		}
	}
}

// migrateSet applies set in version order to the database databaseURL names, as Dispatch's runner
// does: each transactional migration with pgmigrate.Exec in a transaction of its own, each marked
// one with pgmigrate.ExecNonTransactional, each recorded in the version table, which fresh says to
// create first.
func migrateSet(ctx context.Context, databaseURL string, set []pgmigrate.Migration, fresh bool) error {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if fresh {
		if _, err := conn.Exec(ctx, versionTableDDL); err != nil {
			return fmt.Errorf("create the version table: %w", err)
		}
	}
	for _, migration := range set {
		if migration.NonTransactional {
			if err := pgmigrate.ExecNonTransactional(ctx, conn, migration, nil); err != nil {
				return err
			}
			if err := pgmigrate.Record(ctx, conn, versionTable, migration); err != nil {
				return err
			}
			continue
		}
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := pgmigrate.Exec(ctx, tx, migration, nil); err != nil {
				return err
			}
			return pgmigrate.Record(ctx, tx, versionTable, migration)
		}); err != nil {
			return err
		}
	}
	return nil
}

func randomHex(n int) (string, error) {
	bytes := make([]byte, n)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("random name: %w", err)
	}
	return hex.EncodeToString(bytes), nil
}

// scratchRun is one run's copy of a template and its roles, each named by the run's own prefix,
// since roles are the server's, not a database's: one role for each owner ID, which owns that
// owner's objects and logs in to run that owner's files, and one NOLOGIN role for unowned. No owner's
// role is a superuser or has another attribute: it holds its own objects and, on each other owner's
// relation, only what the run grants (grantReads), so PostgreSQL refuses each write of another
// owner's table that a file makes, on whatever path it runs (judge). The check's own acts that need
// a superuser inside a file's transaction go through the run's schema of the check (checkSchema),
// and each statement it runs for a file there is bound to a token that super writes and commits.
type scratchRun struct {
	server    *scratchServer
	database  string
	url       string
	password  string            // every login role's password
	super     *pgx.Conn         // the superuser connection to the run's database that writes the tokens
	roles     map[string]string // owner ID → role
	owners    map[uint32]string // role OID → owner ID, an execution role's (executionRoles) included
	execution map[uint32]bool   // the OIDs of the execution roles
	platform  uint32            // the role OID of platform, the owner of a schema, an extension, an event trigger and a publication
}

// unowned is the owner ID of an object that no record or owner file names.
const unowned = "unowned"

// newRun copies template into a database of its own and makes a role for each of owners and for
// unowned. Whatever it made before an error it drops.
func (s *scratchServer) newRun(ctx context.Context, template string, owners []string) (run *scratchRun, err error) {
	s.mu.Lock()
	err = s.connect(ctx)
	admin := s.admin
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	suffix, err := randomHex(8)
	if err != nil {
		return nil, err
	}
	run = &scratchRun{server: s, database: runPrefix + suffix, roles: map[string]string{}, owners: map[uint32]string{}, execution: map[uint32]bool{}}
	if run.url, err = s.databaseURL(run.database); err != nil {
		return nil, err
	}
	if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{run.database}.Sanitize()+" template "+pgx.Identifier{template}.Sanitize()+" strategy file_copy"); err != nil {
		return nil, fmt.Errorf("copy the template %s: %w", template, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, run.close())
		}
	}()
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(run.database)); err != nil {
		return run, fmt.Errorf("turn JIT off on %s: %w", run.database, err)
	}
	names := append(slices.Sorted(maps.Keys(setOf(owners))), unowned)
	names = slices.Compact(names)
	if run.password, err = randomHex(16); err != nil {
		return run, err
	}
	var create strings.Builder
	for _, owner := range names {
		role := "em_" + suffix[:8] + "_" + owner
		run.roles[owner] = role
		if owner == unowned {
			fmt.Fprintf(&create, "create role %s nologin;\n", pgx.Identifier{role}.Sanitize())
			continue
		}
		fmt.Fprintf(&create, "create role %s login nosuperuser nocreaterole nocreatedb noreplication nobypassrls password '%s';\n",
			pgx.Identifier{role}.Sanitize(), run.password)
	}
	if _, err := admin.Exec(ctx, create.String()); err != nil {
		return run, fmt.Errorf("create the owners' roles: %w", err)
	}
	rows, err := admin.Query(ctx, "select oid, rolname from pg_catalog.pg_roles where starts_with(rolname, $1)", "em_"+suffix[:8]+"_")
	if err != nil {
		return run, fmt.Errorf("read the owners' roles: %w", err)
	}
	byRole := map[string]string{}
	for owner, role := range run.roles {
		byRole[role] = owner
	}
	var oid uint32
	var role string
	if _, err := pgx.ForEachRow(rows, []any{&oid, &role}, func() error {
		if owner, ok := byRole[role]; ok {
			run.owners[oid] = owner
			if owner == "platform" {
				run.platform = oid
			}
		}
		return nil
	}); err != nil {
		return run, fmt.Errorf("read the owners' roles: %w", err)
	}
	if run.super, err = pgx.Connect(ctx, run.url); err != nil {
		return run, fmt.Errorf("connect to the scratch database: %w", err)
	}
	if err := run.makeCheckSchema(ctx); err != nil {
		return run, err
	}
	return run, nil
}

func setOf(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

// close drops the run's database, ending every session still on it, and then its roles: the owners'
// and the execution roles (executionRoles), which carry the run's prefix.
func (r *scratchRun) close() error {
	r.server.mu.Lock()
	admin := r.server.admin
	r.server.mu.Unlock()
	if admin == nil {
		return errors.New("the run's server connection is closed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), runCleanupTimeout)
	defer cancel()
	var errs []error
	if r.super != nil {
		errs = append(errs, r.super.Close(ctx))
	}
	if _, err := admin.Exec(ctx, "drop database if exists "+pgx.Identifier{r.database}.Sanitize()+" with (force)"); err != nil {
		errs = append(errs, fmt.Errorf("drop %s: %w", r.database, err))
	}
	if len(r.roles) > 0 {
		var roles string
		if err := admin.QueryRow(ctx, "select coalesce(string_agg(pg_catalog.quote_ident(rolname), ', ' order by rolname), '') from pg_catalog.pg_roles where starts_with(rolname, $1)",
			r.rolePrefix()).Scan(&roles); err != nil {
			errs = append(errs, fmt.Errorf("read the run's roles: %w", err))
		} else if roles != "" {
			if _, err := admin.Exec(ctx, "drop role if exists "+roles); err != nil {
				errs = append(errs, fmt.Errorf("drop the run's roles: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}

// rolePrefix is the prefix of every role of the run.
func (r *scratchRun) rolePrefix() string { return strings.TrimSuffix(r.roles[unowned], unowned) }

// owner is the owner ID whose role is oid, or "" for a role that marks no owner.
func (r *scratchRun) owner(oid uint32) string { return r.owners[oid] }

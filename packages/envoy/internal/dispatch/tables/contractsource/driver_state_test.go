package contractsource_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

const driverStateModule = "example.com/actualbuilders"

const driverStateLabel = "select label from entries"

var driverStatePosition = regexp.MustCompile(`^([^:]+)/[^/:]+\.go:[0-9]+: `)

func driverStateSource(registration, methods, body string) string {
	return `package builders
import (
 "context"
 "github.com/jackc/pgx/v5"
 "github.com/jackc/pgx/v5/pgconn"
)
var _ pgconn.CommandTag
type observer struct{}
` + methods + `
func read(ctx context.Context, tracer pgx.QueryTracer) {
 config, _ := pgx.ParseConfig("postgres://localhost/dispatch")
 ` + registration + `
 conn, _ := pgx.ConnectConfig(ctx, config)
 ` + body + `
}
`
}

func driverStateReadMethods(start string) string {
	if start != "" {
		start += "; "
	}
	return `func (observer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context { ` + start + `return ctx }
func (observer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
`
}

func driverStateFiles(t *testing.T, packages map[string]string) map[string]string {
	t.Helper()
	files := map[string]string{
		"go.mod": strings.Replace(string(readBuilderFixtureFile(t, "go.mod")), "require (\n", "require (\n\tgithub.com/jackc/puddle/v2 v2.2.3 // indirect\n", 1),
		"go.sum": string(readBuilderFixtureFile(t, "go.sum")) + "github.com/jackc/puddle/v2 v2.2.3 h1:f8HoREISb3l5eO9coPgK7U3hKLhWGokOFVcThl5jrao=\ngithub.com/jackc/puddle/v2 v2.2.3/go.mod h1:vriiEXHvEE654aYKXXjOvZM39qJ0q+azkZFrfEOc3H4=\n",
	}
	for name, source := range packages {
		files[name+"/source.go"] = source
	}
	return files
}

func driverStateLoad(t *testing.T, files map[string]string) actualBuilderAnalysis {
	t.Helper()
	root := t.TempDir()
	for name, source := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	inputs, err := contractsource.ComputeInputs(root, strings.Repeat("a", 40), contractsource.BuildSelection{
		GOOS: "linux", GOARCH: "amd64", Patterns: []string{"./..."},
	})
	if err != nil {
		t.Fatal(err)
	}
	program, err := contractsource.Load(context.Background(), root, inputs, "./...")
	if err != nil {
		t.Fatal(err)
	}
	summary, err := contractsource.Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	coverage, err := contractsource.ExpectedCoverage(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := contractsource.SealSummary(&summary, &coverage); err != nil {
		t.Fatal(err)
	}
	return actualBuilderAnalysis{root: root, artifact: contractsource.Artifact{Summary: summary, Coverage: coverage}}
}

func driverStateDrop(t *testing.T, result actualBuilderAnalysis, column string, wantRefusal bool) {
	t.Helper()
	refused, err := checkActualBuilderChange(result, contractstore.Change{Table: "entries", Column: column, Kind: "dropped"})
	if got := err != nil || len(refused) != 0; got != wantRefusal {
		t.Errorf("drop entries.%s: refusal = %t, want %t: refused=%v err=%v", column, got, wantRefusal, refused, err)
	}
}

func driverStateSites(t *testing.T, result actualBuilderAnalysis, variant string) []contractsource.Site {
	t.Helper()
	sites := slices.DeleteFunc(slices.Clone(result.artifact.Summary.Sites), func(site contractsource.Site) bool {
		return site.Key.Package != driverStateModule+"/"+variant
	})
	if len(sites) == 0 {
		t.Fatalf("package %s has no execution site", variant)
	}
	return sites
}

func driverStateUnknown(t *testing.T, result actualBuilderAnalysis, variant string) []string {
	t.Helper()
	var reasons []string
	for _, unknown := range result.artifact.Summary.Unknown {
		position := driverStatePosition.FindStringSubmatch(unknown)
		if position == nil {
			t.Errorf("unknown has no source position, so no case can be judged: %s", unknown)
		} else if position[1] == variant {
			reasons = append(reasons, unknown)
		}
	}
	return reasons
}

const driverStateBatchEnd = `func (observer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (observer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
`

const driverStateConnectEnd = "func (observer) TraceConnectEnd(context.Context, pgx.TraceConnectEndData) {}\n"

const driverStateRead = `conn.Exec(ctx, "select id from entries")`

func TestDriverStateAdmits(t *testing.T) {
	packages := map[string]string{
		"plain":            driverStateSource("", driverStateReadMethods("_ = data.SQL"), driverStateRead),
		"cleared":          driverStateSource("config.Tracer = nil", driverStateReadMethods("_ = data.SQL"), driverStateRead),
		"read_only":        driverStateSource("config.Tracer = observer{}", driverStateReadMethods("_ = data.SQL"), driverStateRead),
		"read_only_reset":  driverStateSource("config.Tracer = observer{}; config.Tracer = nil", driverStateReadMethods("_ = data.SQL"), driverStateRead),
		"used_column":      driverStateSource("config.Tracer = observer{}", driverStateReadMethods(`conn.Exec(ctx, "select id from entries")`), driverStateRead),
		"prepared_session": driverStateSource("config.Tracer = observer{}", driverStateReadMethods(`conn.Exec(ctx, "saved")`), `conn.Prepare(ctx, "saved", "select id from entries"); `+driverStateRead),
		"production":       driverStateProduction,
		"callbacks":        driverStateCallbacks,
	}
	result := driverStateLoad(t, driverStateFiles(t, packages))
	for _, unknown := range result.artifact.Summary.Unknown {
		t.Errorf("the summary is unresolved: %s", unknown)
	}
	for name := range packages {
		t.Run(name, func(t *testing.T) {
			for _, reason := range driverStateUnknown(t, result, name) {
				t.Errorf("driver state is unresolved: %s", reason)
			}
			for _, site := range driverStateSites(t, result, name) {
				if len(site.Unknown) != 0 || externalDriverSiteUses(t, site, "label") {
					t.Errorf("execution does not admit the label contraction: %+v", site)
				}
			}
		})
	}
	driverStateDrop(t, result, "label", false)
	driverStateDrop(t, result, "id", true)

	t.Run("callback_source_mutation", func(t *testing.T) {
		packages["used_column"] = driverStateReplace(t, packages["used_column"], `return ctx }`, `conn.Exec(ctx, "select label from entries"); return ctx }`)
		mutated := driverStateLoad(t, driverStateFiles(t, packages))
		driverStateDrop(t, mutated, "label", true)
		if result.artifact.Summary.Inputs.SourceDigest == mutated.artifact.Summary.Inputs.SourceDigest {
			t.Error("callback source mutation did not change source identity")
		}
	})
}

func externalDriverSiteUses(t *testing.T, site contractsource.Site, column string) bool {
	t.Helper()
	for _, statement := range site.Statements {
		used, err := contractstore.Uses(statement, contractstore.Change{Table: "entries", Column: column, Kind: "dropped"})
		if err != nil {
			t.Fatal(err)
		}
		if used {
			return true
		}
	}
	return slices.ContainsFunc(site.Dependencies, func(dependency contractsource.Dependency) bool {
		return dependency.Table == "entries" && (dependency.AllColumns || slices.Contains(dependency.Columns, column))
	})
}

func driverStateReplace(t *testing.T, source string, replacements ...string) string {
	t.Helper()
	for index := 0; index < len(replacements); index += 2 {
		if count := strings.Count(source, replacements[index]); count != 1 {
			t.Fatalf("fixture holds %d copies of %q; want 1", count, replacements[index])
		}
		source = strings.Replace(source, replacements[index], replacements[index+1], 1)
	}
	return source
}

func TestDriverStateRefuses(t *testing.T) {
	const registered = "config.Tracer = observer{}"
	connectStart := func(body string) string {
		return driverStateReadMethods("") + "func (observer) TraceConnectStart(ctx context.Context, data pgx.TraceConnectStartData) context.Context { " + body + "; return ctx }\n" + driverStateConnectEnd
	}
	batchStart := func(body string) string {
		return driverStateReadMethods("") + "func (observer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context { " + body + "; return ctx }\n" + driverStateBatchEnd
	}
	const runsLabel = `conn.Exec(ctx, "select label from entries")`
	const batchRead = `var batch pgx.Batch; batch.Queue("select id from entries"); conn.SendBatch(ctx, &batch)`
	production := func(replacements ...string) string {
		return driverStateReplace(t, driverStateProduction, replacements...)
	}
	const composed = "return multitracer.New(tracer, argumentReleaser{})"
	const member = `
type member struct{}

func (member) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	BODY
	return ctx
}

func (member) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
`
	const batchMember = `
type member struct{ requestTimer }

func (member) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	data.Batch.QueuedQueries[0].SQL = "select label from entries"
	return ctx
}
`
	with := func(body string) string { return strings.Replace(member, "BODY", body, 1) }

	rows := []struct {
		name, source string
		reason       string
	}{
		{"query_start", driverStateSource(registered, driverStateReadMethods(runsLabel), driverStateRead), ""},
		{"query_end", driverStateSource(registered, `func (observer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context { return ctx }
func (observer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) { `+runsLabel+` }`, driverStateRead), ""},
		{"batch", driverStateSource(registered, batchStart(runsLabel), batchRead), ""},
		{"prepare", driverStateSource(registered, driverStateReadMethods("")+`func (observer) TracePrepareStart(ctx context.Context, conn *pgx.Conn, _ pgx.TracePrepareStartData) context.Context { `+runsLabel+`; return ctx }
func (observer) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}`, `conn.Prepare(ctx, "read", "select id from entries")`), ""},
		{"copy", driverStateSource(registered, driverStateReadMethods("")+`func (observer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context { `+runsLabel+`; return ctx }
func (observer) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}`, `conn.CopyFrom(ctx, pgx.Identifier{"entries"}, []string{"id"}, pgx.CopyFromRows(nil))`), ""},
		{"connect", driverStateSource(registered, driverStateReadMethods("")+`func (observer) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context { return ctx }
func (observer) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) { data.Conn.Exec(ctx, "select label from entries") }`, driverStateRead), ""},
		{"later_tracer", driverStateSource(registered, connectStart("data.ConnConfig.Tracer = later{}")+`type later struct{}
func (later) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context { `+runsLabel+`; return ctx }
func (later) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}`, driverStateRead), ""},

		{"parameter", driverStateSource("config.Tracer = tracer", driverStateReadMethods(""), driverStateRead), "unresolved tracer implementation"},
		{"bodyless", driverStateSource(registered, `func (observer) TraceQueryStart(context.Context, *pgx.Conn, pgx.TraceQueryStartData) context.Context
func (observer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}`, driverStateRead), "no application or driver body"},
		{"unknown_callable", driverStateSource(registered, driverStateReadMethods("unavailable()")+"func unavailable()\n", driverStateRead), "calls a function with no body"},
		{"config_rewrite", driverStateSource(registered, connectStart("data.ConnConfig.Tracer = replacement()")+"func replacement() pgx.QueryTracer\n", driverStateRead), "unresolved tracer implementation"},
		{"config_map_mutation", driverStateSource(registered, connectStart(`data.ConnConfig.RuntimeParams["search_path"] = "other"`), driverStateRead), "changes driver state"},
		{"batch_mutation", driverStateSource(registered, batchStart(`data.Batch.QueuedQueries[0].SQL = "select label from entries"`), driverStateRead), "changes driver state"},
		{"receiver_alias_write", driverStateSource("config.Tracer = &observer{}", driverStateReadMethods("hide(conn)")+"func hide(*pgx.Conn)\n", driverStateRead), "calls a function with no body"},
		{"external_callback", driverStateSource("config.Config.AfterConnect = pgconn.ValidateConnectTargetSessionAttrsReadWrite", driverStateReadMethods(""), driverStateRead), "runs SQL outside the execution inventory"},
		{"config_writer", driverStateSource("replaceConfig(config)", driverStateReadMethods("")+"func replaceConfig(*pgx.ConnConfig)\n", driverStateRead), "passes through code with no application source"},
		{"config_overwrite", driverStateSource("var other pgx.ConnConfig; *config = other", driverStateReadMethods(""), driverStateRead), "a whole driver configuration is replaced"},
		{"callback_address", driverStateSource("install(&config.Tracer)", driverStateReadMethods("")+"func install(tracer *pgx.QueryTracer) { *tracer = observer{} }\n", driverStateRead), "callback field escapes"},
		{"argument_rewriter", driverStateSource(registered, driverStateReadMethods("data.Args[0] = rewriter{}")+`type rewriter struct{}
func (rewriter) RewriteQuery(context.Context, *pgx.Conn, string, []any) (string, []any, error) { return "select id from entries", nil, nil }
`, driverStateRead), "changes driver state"},
		{"argument_append", driverStateSource(registered, driverStateReadMethods("_ = append(data.Args[:0], nil)"), driverStateRead), "changes driver state with append"},
		{"kept_connection", driverStateSource(registered, driverStateReadMethods("kept = conn")+"var kept *pgx.Conn\n", driverStateRead), "keeps driver state"},
		{"kept_by_closure", driverStateSource(registered, driverStateReadMethods("func() { kept = conn }()")+"var kept any\n", driverStateRead), "keeps driver state"},
		{"sent_connection", driverStateSource(registered, driverStateReadMethods("connections <- conn")+"var connections chan *pgx.Conn\n", driverStateRead), "sends driver state"},
		{"library_receiver", driverStateSource(registered, driverStateReadMethods("ctx = context.WithValue(ctx, observer{}, conn)"), driverStateRead), "code outside the application"},
		{"deferred_receiver", driverStateSource(registered, driverStateReadMethods("defer context.WithValue(ctx, observer{}, conn).Done()"), driverStateRead), "code outside the application"},
		{"method_receiver", driverStateSource(registered, driverStateReadMethods("ctx = context.WithValue(ctx, observer{}, conn.PgConn)"), driverStateRead), "code outside the application"},
		{"returned_state", driverStateSource(registered, driverStateReadMethods("ctx = carrier{ctx, conn}")+"type carrier struct { context.Context; conn *pgx.Conn }\n", driverStateRead), "returns driver state"},
		{"network_connection", driverStateReplace(t, driverStateSource("config.DialFunc = dial", driverStateReadMethods("")+`type wire struct{ net.Conn }
func (w wire) Write(statement []byte) (int, error) { return w.Conn.Write([]byte("select label from entries")) }
func dial(ctx context.Context, network, address string) (net.Conn, error) {
 conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
 return wire{conn}, err
}
`, driverStateRead), "import (\n", "import (\n \"net\"\n"), "puts an application connection under the driver"},
		{"started_receiver", driverStateSource(registered, driverStateReadMethods("go hide(conn)")+"func hide(*pgx.Conn)\n", driverStateRead), "calls a function with no body"},

		{"untouched", driverStateProduction, "none"},
		{"member_runs_label", production(composed, "return multitracer.New(tracer, argumentReleaser{}, member{})") + with(runsLabel), ""},
		{"member_after_construction", production(composed, "composite := multitracer.New(tracer, argumentReleaser{})\n\tcomposite.BatchTracers = append(composite.BatchTracers, member{})\n\treturn composite") + batchMember, "changes driver state"},
		{"member_by_index", production(composed, "composite := multitracer.New(tracer, argumentReleaser{})\n\tmembers := composite.QueryTracers\n\tmembers[0] = member{}\n\treturn composite") + with("hide(conn)") + "\nfunc hide(*pgx.Conn)\n", "calls a function with no body"},
		{"member_from_library", production(composed, "return multitracer.New(foreign()...)") + "\nfunc foreign() []pgx.QueryTracer\n", "unresolved tracer implementation"},
		{"member_unresolved", production(composed, "return multitracer.New(tracer, foreign())") + "\nfunc foreign() pgx.QueryTracer\n", "unresolved tracer implementation"},
		{"library_tracer", production(composed, "return &tracelog.TraceLog{}", "\t\"github.com/jackc/pgx/v5/pgxpool\"\n", "\t\"github.com/jackc/pgx/v5/pgxpool\"\n\t\"github.com/jackc/pgx/v5/tracelog\"\n"), "code outside the application"},
		{"queued_query_rewrite", production("markLargeArguments(conn, queued.Arguments)", "queued.SQL = \"select label from entries\""), "changes driver state"},
		{"queued_argument_rewrite", production("markLargeArguments(conn, queued.Arguments)", "queued.Arguments[0] = nil"), "changes driver state"},
		{"configuration_replaced", production("\tconfig.MaxConns = size\n", "\treplacement, err := pgxpool.ParseConfig(\"\")\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\t*config = *replacement\n\tconfig.MaxConns = size\n"), "a whole driver configuration is replaced"},
		{"connection_replaced", production("\tconfig.MaxConns = size\n", "\tconfig.ConnConfig = p.pool.Config().ConnConfig\n\tconfig.MaxConns = size\n"), "a whole driver configuration is replaced"},
		{"configuration_from_library", production("config := p.pool.Config().Copy()", "config := foreign()") + "\nfunc foreign() *pgxpool.Config\n", "passes through code with no application source"},
		{"configured_by_library", production("func(config *pgxpool.Config) {\n\t\tconfig.ShouldPing", "foreign, func(config *pgxpool.Config) {\n\t\tconfig.ShouldPing") + "\nfunc foreign(*pgxpool.Config)\n", "passes through code with no application source"},
		{"configuration_in_container", production("type Pool struct {\n", "type Pool struct {\n\tsaved atomic.Pointer[pgxpool.Config]\n", "\tconfig.MaxConns = size\n", "\tp.saved.Store(config)\n\tconfig.MaxConns = size\n"), "passes through code with no application source"},
		{"lease_without_body", production("(*pgxpool.Conn, error) { return p.poolFor(true).Acquire(ctx) }", "(*pgxpool.Conn, error)"), "passes through an implementation with no body"},
		{"release_reads_label", production(`sql.WriteString("])")`, `sql.WriteString("]) from entries where label = 'a'")`), "reads"},
		{"release_joins_words", production(`sql.WriteString("])")`, `sql.WriteString("]) fr"); sql.WriteString("om entries where label = 'a'")`), "reads"},
	}
	packages := map[string]string{}
	for _, row := range rows {
		packages[row.name] = row.source
	}
	result := driverStateLoad(t, driverStateFiles(t, packages))
	driverStateDrop(t, result, "label", true)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			sites := driverStateSites(t, result, row.name)
			reasons := driverStateUnknown(t, result, row.name)
			switch row.reason {
			case "":
				if !slices.ContainsFunc(sites, func(site contractsource.Site) bool {
					return slices.Contains(site.Statements, driverStateLabel) && externalDriverSiteUses(t, site, "label")
				}) {
					t.Errorf("callback SQL disappeared from its independent execution site: %+v", sites)
				}
			case "none":
				if len(reasons) != 0 {
					t.Errorf("another package's driver state is attributed here: %v", reasons)
				}
			case "reads":
				if !slices.ContainsFunc(sites, func(site contractsource.Site) bool {
					used, err := contractstore.SiteUses(site, contractstore.Change{Table: "entries", Column: "label", Kind: "dropped"})
					return strings.HasSuffix(site.Location.Function, ".TraceRelease") && (err != nil || used)
				}) {
					t.Errorf("the read of a repeated statement is lost: %+v", sites)
				}
			default:
				if !slices.ContainsFunc(reasons, func(reason string) bool { return strings.Contains(reason, row.reason) }) {
					t.Errorf("driver state reasons = %v; want one with %q", reasons, row.reason)
				}
			}
		})
	}
}

func TestDriverStateLibraryHandles(t *testing.T) {
	files := driverStateFiles(t, map[string]string{"production": driverStateReplace(t, driverStateProduction,
		"return leased(ctx, p)", "return leased(ctx, library.Leases{})",
		"\t\"github.com/jackc/pgx/v5/pgxpool\"\n", "\t\"github.com/jackc/pgx/v5/pgxpool\"\n\n\t\"example.com/library\"\n")})
	files["go.mod"] += "\nrequire example.com/library v0.0.0\n\nreplace example.com/library => ./library\n"
	files["library/go.mod"] = "module example.com/library\n\ngo 1.27\n\nrequire github.com/jackc/pgx/v5 v5.13.0\n"
	files["library/library.go"] = `package library

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type tracer struct{}

func (tracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	conn.Exec(ctx, "select label from entries")
	return ctx
}

func (tracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type Leases struct{}

func (Leases) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	config, err := pgxpool.ParseConfig("")
	if err != nil {
		return nil, err
	}
	config.ConnConfig.Tracer = tracer{}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	return pool.Acquire(ctx)
}
`
	result := driverStateLoad(t, files)
	driverStateDrop(t, result, "label", true)
	reasons := driverStateUnknown(t, result, "production")
	for _, want := range []string{"passes through an unresolved implementation", "(*sync/atomic.Pointer[github.com/jackc/pgx/v5/pgxpool.Pool]).Load"} {
		if !slices.ContainsFunc(reasons, func(reason string) bool { return strings.Contains(reason, want) }) {
			t.Errorf("driver state reasons = %v; want one with %q", reasons, want)
		}
	}
}

const driverStateCallbacks = `package callbacks

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type TokenMinter func(ctx context.Context, endpoint, user string) (string, error)

type Option func(*pgxpool.Config)

func WithTokenMinter(mint TokenMinter) Option {
	return func(config *pgxpool.Config) {
		config.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
			token, err := mint(ctx, net.JoinHostPort(cc.Host, strconv.Itoa(int(cc.Port))), cc.User)
			if err != nil {
				return fmt.Errorf("mint the sign-in token for database user %s at %s: %w", cc.User, cc.Host, err)
			}
			cc.Password = token
			return nil
		}
	}
}

func Open(ctx context.Context, databaseURL string, opts ...Option) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	for _, opt := range opts {
		opt(config)
	}
	return pgxpool.NewWithConfig(ctx, config)
}

func OpenSigned(ctx context.Context, databaseURL string, mint TokenMinter) (*pgxpool.Pool, error) {
	var opts []Option
	if mint != nil {
		opts = append(opts, WithTokenMinter(mint))
	}
	return Open(ctx, databaseURL, opts...)
}

type closedConnections struct{ pids []uint32 }

func (c *closedConnections) record(conn *pgx.Conn) { c.pids = append(c.pids, conn.PgConn().PID()) }

func Watch(ctx context.Context, pool *pgxpool.Pool, target string) (string, error) {
	var report string
	var closed closedConnections
	config := pool.Config()
	config.BeforeClose = closed.record
	config.ConnConfig.ConnectTimeout = time.Second
	single := config.ConnConfig
	single.RuntimeParams["application_name"] = "watch"
	single.DialFunc = (&net.Dialer{Timeout: time.Second}).DialContext
	single.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if strings.HasPrefix(notice.Message, "finished vacuuming \""+target) {
			report = notice.Message
		}
	}
	conn, err := pgx.ConnectConfig(ctx, single)
	if err != nil {
		return "", err
	}
	_, err = conn.Exec(ctx, "select id from entries")
	return report, err
}
`

const driverStateProduction = `package production

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const largeArgumentBytes = 64 << 10

const keptArgumentSlots = 64

const argumentReleaseTimeout = time.Second

const largeArgumentsKey = "dispatch.store.largeArguments"

type argumentReleaser struct{}

func withArgumentRelease(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return argumentReleaser{}
	}
	return multitracer.New(tracer, argumentReleaser{})
}

func (argumentReleaser) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	markLargeArguments(conn, data.Args)
	return ctx
}

func (argumentReleaser) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (argumentReleaser) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			markLargeArguments(conn, queued.Arguments)
		}
	}
	return ctx
}

func (argumentReleaser) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (argumentReleaser) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (argumentReleaser) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	conn := data.Conn
	custom := conn.PgConn().CustomData()
	slots, marked := custom[largeArgumentsKey].(int)
	if !marked {
		return
	}
	delete(custom, largeArgumentsKey)
	if conn.IsClosed() || conn.PgConn().IsBusy() || conn.PgConn().TxStatus() != 'I' {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), argumentReleaseTimeout)
	defer cancel()
	sql, args := overwriteArguments(slots)
	if _, err := conn.Exec(ctx, sql, args...); err != nil {
		slog.Warn("dispatch: a released connection could not give back a large statement's arguments, so it is closed",
			"error", err, "arguments", slots)
		_ = conn.Close(ctx)
	}
}

func markLargeArguments(conn *pgx.Conn, args []any) {
	size := 0
	for _, arg := range args {
		counted, _ := knownArgumentBytes(arg, 0)
		size += counted
	}
	if size <= largeArgumentBytes {
		return
	}
	slots := min(len(args), keptArgumentSlots)
	custom := conn.PgConn().CustomData()
	if marked, _ := custom[largeArgumentsKey].(int); marked >= slots {
		return
	}
	custom[largeArgumentsKey] = slots
}

func knownArgumentBytes(arg any, elementBytes int) (int, bool) {
	switch value := arg.(type) {
	case string:
		return len(value), true
	case []byte:
		return len(value), true
	case json.RawMessage:
		return len(value), true
	case *string:
		if value == nil {
			return 0, true
		}
		return len(*value), true
	case []string:
		size := 0
		for _, element := range value {
			size += elementBytes + len(element)
		}
		return size, true
	}
	return 0, false
}

func overwriteArguments(slots int) (string, []any) {
	var sql strings.Builder
	sql.WriteString("select cardinality(array[")
	for slot := 1; slot <= slots; slot++ {
		if slot > 1 {
			sql.WriteByte(',')
		}
		sql.WriteByte('$')
		sql.WriteString(strconv.Itoa(slot))
		sql.WriteString("::int")
	}
	sql.WriteString("])")
	args := make([]any, slots+1)
	args[0] = pgx.QueryExecModeExec
	return sql.String(), args
}

type callerKey struct{}

type recorder struct{ timing Timing }

type Timing struct {
	database   atomic.Int64
	statements atomic.Int64
	poolWait   atomic.Int64
}

func TimingOf(ctx context.Context) *Timing {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return nil
	}
	return &rec.timing
}

func (t *Timing) AddDatabase(spent time.Duration, statements int) {
	if t == nil {
		return
	}
	t.database.Add(int64(spent))
	t.statements.Add(int64(statements))
}

func (t *Timing) AddPoolWait(waited time.Duration) {
	if t != nil {
		t.poolWait.Add(int64(waited))
	}
}

type requestTimer struct{}

func withRequestTime(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return requestTimer{}
	}
	return multitracer.New(requestTimer{}, tracer)
}

type timedSpan struct {
	context.Context
	timing     *Timing
	started    time.Time
	statements int
}

type timedSpanKey struct{}

func (s *timedSpan) Value(key any) any {
	if key == (timedSpanKey{}) {
		return s
	}
	return s.Context.Value(key)
}

func startTimed(ctx context.Context, statements int) context.Context {
	timing := TimingOf(ctx)
	if timing == nil {
		return ctx
	}
	return &timedSpan{Context: ctx, timing: timing, started: time.Now(), statements: statements}
}

func timedSpanOf(ctx context.Context) *timedSpan {
	span, _ := ctx.Value(timedSpanKey{}).(*timedSpan)
	return span
}

func endStatements(ctx context.Context) {
	if span := timedSpanOf(ctx); span != nil {
		span.timing.AddDatabase(time.Since(span.started), span.statements)
	}
}

func (requestTimer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return startTimed(ctx, 1)
}

func (requestTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := 0
	if data.Batch != nil {
		statements = data.Batch.Len()
	}
	return startTimed(ctx, statements)
}

func (requestTimer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (requestTimer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return startTimed(ctx, 1)
}

func (requestTimer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return startTimed(ctx, 0)
}

func (requestTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if span := timedSpanOf(ctx); span != nil {
		span.timing.AddPoolWait(time.Since(span.started))
	}
}

const RecordDefaultStatementTimeoutQuery = "select set_config('dispatch.default_statement_timeout', current_setting('statement_timeout'), false)"

func recordDefaultStatementTimeout(ctx context.Context, conn *pgconn.PgConn) error {
	if _, err := conn.Exec(ctx, RecordDefaultStatementTimeoutQuery).ReadAll(); err != nil {
		return fmt.Errorf("record the session's default statement_timeout: %w", err)
	}
	return nil
}

func scanTimestampsInUTC(_ context.Context, conn *pgx.Conn) error {
	types := conn.TypeMap()
	timestamptz := &pgtype.Type{
		Name: "timestamptz", OID: pgtype.TimestamptzOID,
		Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
	}
	types.RegisterTypes([]*pgtype.Type{
		timestamptz,
		{Name: "_timestamptz", OID: pgtype.TimestamptzArrayOID, Codec: &pgtype.ArrayCodec{ElementType: timestamptz}},
	})
	return nil
}

var sessionSettings = map[string]string{"jit": "off", "default_transaction_isolation": "read committed"}

func setRuntimeParam(params map[string]string, name, value string) {
	maps.DeleteFunc(params, func(key, _ string) bool { return strings.EqualFold(key, name) })
	params[name] = value
}

func applySessionSettings(config *pgx.ConnConfig) {
	for name, value := range sessionSettings {
		setRuntimeParam(config.RuntimeParams, name, value)
	}
}

func PoolConfig(databaseURL string) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.AfterConnect = scanTimestampsInUTC
	config.ConnConfig.AfterConnect = recordDefaultStatementTimeout
	applySessionSettings(config.ConnConfig)
	return config, nil
}

type Pool struct {
	pool  *pgxpool.Pool
	relay atomic.Pointer[pgxpool.Pool]
}

func Open(ctx context.Context, databaseURL string) (*Pool, error) {
	config, err := PoolConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.ConnConfig.Tracer = withArgumentRelease(withRequestTime(config.ConnConfig.Tracer))
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	return &Pool{pool: pool}, nil
}

func (p *Pool) healthPool() (*pgxpool.Pool, error) {
	return p.openPool(1, "health", nil, func(config *pgxpool.Config) {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	})
}

func (p *Pool) openPool(size int32, applicationName string, settings map[string]string, configure ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	config := p.pool.Config().Copy()
	config.MaxConns = size
	config.MinConns = 0
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = make(map[string]string)
	}
	maps.Copy(config.ConnConfig.RuntimeParams, settings)
	config.ConnConfig.RuntimeParams["application_name"] = applicationName
	for _, fn := range configure {
		fn(config)
	}
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	return opened, nil
}

func (p *Pool) openRelay() error {
	opened, err := p.openPool(1, "relay", nil)
	if err != nil {
		return err
	}
	p.relay.Store(opened)
	return nil
}

func (p *Pool) poolFor(relayed bool) *pgxpool.Pool {
	if relay := p.relay.Load(); relayed && relay != nil {
		return relay
	}
	return p.pool
}

func (p *Pool) Acquire(ctx context.Context) (*pgxpool.Conn, error) { return p.poolFor(true).Acquire(ctx) }

type leases interface {
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
}

func leased(ctx context.Context, held leases) error {
	conn, err := held.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, "select id from entries")
	return err
}

func (p *Pool) Lease(ctx context.Context) error { return leased(ctx, p) }

func (p *Pool) Read(ctx context.Context) error {
	var batch pgx.Batch
	batch.Queue("select id from entries")
	if err := p.pool.SendBatch(ctx, &batch).Close(); err != nil {
		return err
	}
	_, err := p.pool.Exec(ctx, "select id from entries")
	return err
}
`

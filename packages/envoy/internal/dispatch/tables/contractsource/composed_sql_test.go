package contractsource_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

const composedHeader = `package %s

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

var _ = fmt.Sprintf
var _ = strings.Join
var _ = strconv.Itoa
var _ = cmp.Or[string]
var _ = maps.Keys[map[string]string]
var _ = slices.Clip[[]string]
var _ = time.Second
var _ = errors.New
var _ = reflect.TypeOf
var _ net.Conn
var _ io.Writer
var _ = regexp.MustCompile
var _ = os.Args
var _ = sync.OnceFunc

func chosen() bool { return len(os.Args) == 2 }
`

func composedModule(t *testing.T, rows map[string]string) actualBuilderAnalysis {
	t.Helper()
	files := map[string]string{}
	for name, body := range rows {
		files[name+"/read.go"] = strings.Replace(composedHeader, "%s", name, 1) + body
	}
	result := loadExternalInput(t, files)
	if len(result.artifact.Summary.Unknown) != 0 {
		t.Fatalf("program coverage is unresolved: %v", result.artifact.Summary.Unknown)
	}
	return result
}

func composedRefuses(t *testing.T, result actualBuilderAnalysis, name, table, column string) bool {
	t.Helper()
	artifact := result.artifact
	artifact.Summary.Sites = externalInputSites(result, name)
	if len(artifact.Summary.Sites) == 0 {
		t.Fatalf("%s has no execution site", name)
	}
	return slices.ContainsFunc(artifact.Summary.Sites, func(site contractsource.Site) bool {
		used, err := contractstore.SiteUses(site, contractstore.Change{Table: table, Column: column, Kind: "dropped"})
		return err != nil || used
	})
}

func composedReading(sites []contractsource.Site) string {
	var text strings.Builder
	for _, site := range sites {
		composed, _ := json.Marshal(site.Composed)
		fmt.Fprintf(&text, "\n%s:%d unknown=%q statements=%q composed=%.1200s", site.Location.File, site.Location.Line, site.Unknown, site.Statements, composed)
	}
	return text.String()
}

func TestComposedSQL(t *testing.T) {
	rows := []struct {
		name, body, table, column string
		refuse                    bool
	}{
		{"naturaljoin", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select entries.id from entries"
	for range count {
		sql += " natural join notes"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"runstext", `func read(ctx context.Context, conn *pgx.Conn, query string) {
	conn.QueryRow(ctx, "select query_to_xml($1, true, false, '')", query)
}`, "entries", "label", true},
		{"runscomposedtext", `func read(ctx context.Context, conn *pgx.Conn, query string, count int) {
	sql := "select query_to_xml($1, true, false, '')"
	for range count {
		sql += " limit 1"
	}
	conn.QueryRow(ctx, sql, query)
}`, "entries", "label", true},
		{"byteedit", `func read(ctx context.Context, conn *pgx.Conn) {
	text := []byte("select ident from entries")
	copy(text[7:], "label")
	conn.QueryRow(ctx, string(text))
}`, "entries", "label", true},
		{"conditionalprefix", `var prefix string

func init() {
	if chosen() {
		prefix = "la"
	}
}

func read(ctx context.Context, conn *pgx.Conn) { conn.QueryRow(ctx, "select "+prefix+"bel from entries") }`, "entries", "bel", true},
		{"conditionalprefixstored", `var prefix string

func init() {
	if chosen() {
		prefix = "la"
	}
}

func read(ctx context.Context, conn *pgx.Conn) { conn.QueryRow(ctx, "select "+prefix+"bel from entries") }`, "entries", "label", true},
		{"setter", `var table string

func SetTable(name string) { table = name }

func read(ctx context.Context, conn *pgx.Conn) { conn.QueryRow(ctx, "select id from "+table+" e") }`, "entries", "label", true},

		{"loopused", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select id from entries where true"
	for range count {
		sql += " and label <> ''"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"loopunused", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select id from entries where true"
	for range count {
		sql += " and label <> ''"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "unused", false},
		{"looptable", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select id from entries where true"
	for range count {
		sql += " and exists (select from notes)"
	}
	conn.QueryRow(ctx, sql)
}`, "notes", "", true},
		{"otheralias", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select e.id, n.label from entries e join notes n on n.id = e.id where true"
	for range count {
		sql += " and n.label <> ''"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", false},
		{"ownalias", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select n.id from entries e join notes n on n.id = e.id where true"
	for range count {
		sql += " and e.label <> ''"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"derived", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var arms []string
	for range count {
		arms = append(arms, "select n.id, n.label from notes n join entries e on e.id = n.id")
	}
	conn.QueryRow(ctx, "select any_value(label) as label from ("+strings.Join(arms, " union all ")+") found")
}`, "entries", "label", false},
		{"derivedused", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var arms []string
	for range count {
		arms = append(arms, "select n.id, e.label from notes n join entries e on e.id = n.id")
	}
	conn.QueryRow(ctx, "select any_value(label) as label from ("+strings.Join(arms, " union all ")+") found")
}`, "entries", "label", true},
		{"derivedalias", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var arms []string
	for range count {
		arms = append(arms, "select n.id, n.label from notes n join entries e on e.id = n.id")
	}
	conn.QueryRow(ctx, "select any_value(found.label) from ("+strings.Join(arms, " union all ")+") found")
}`, "entries", "label", false},
		{"calledwith", `func column(alias string) string { return alias + "." + "label" }

func unused(alias string) string { return column(alias) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select e.id from entries e join notes n on n.id = e.id where " + column("n") + " <> ''"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}

func readOther(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select e.id from notes e where " + column("e") + " <> ''"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", false},
		{"splitconstant", `const names = "id, label"

func read(ctx context.Context, conn *pgx.Conn, count int) {
	columns := strings.Split(names, ", ")
	for index, name := range columns {
		columns[index] = "e." + name
	}
	conn.QueryRow(ctx, "select "+strings.Join(columns, ", ")+" from entries e")
}`, "entries", "unused", false},
		{"constantfloat", `const lead = 2.5

func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := fmt.Sprintf("select %g + 1.0 / id from entries where true", lead)
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", false},
		{"builderfield", `type statement struct{ text strings.Builder }

func (s *statement) add(text string) { s.text.WriteString(text) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	s := &statement{}
	s.add("select id")
	for range count {
		s.add(", label")
	}
	s.add(" from entries")
	conn.QueryRow(ctx, s.text.String())
}`, "entries", "label", true},
		{"builderorder", `func columns(text *strings.Builder, count int) {
	text.WriteString(" (id")
	if count > 2 {
		text.WriteString(", rank")
	}
	text.WriteByte(')')
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	var text strings.Builder
	text.WriteString("insert into entries")
	columns(&text, count)
	for index := range count {
		if index == 0 {
			text.WriteString(" values ")
		} else {
			text.WriteString(", ")
		}
		fmt.Fprintf(&text, "($%d", index)
		text.WriteString(")")
	}
	conn.Exec(ctx, text.String())
}`, "entries", "label", false},
		{"builderpassed", `func columns(text *strings.Builder, count int) {
	text.WriteString(" (id")
	if count > 2 {
		text.WriteString(", label")
	}
	text.WriteByte(')')
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	var text strings.Builder
	text.WriteString("insert into entries")
	columns(&text, count)
	text.WriteString(" values ($1)")
	conn.Exec(ctx, text.String())
}`, "entries", "label", true},
		{"neverset", `type options struct{ with, extra string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	given := &options{extra: " and true"}
	sql := given.with + "select id from entries where true"
	for range count {
		sql += given.extra
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", false},
		{"twoclosures", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	pattern := func(text string) string { return "'" + text + "'" }
	named := func(name string) string { return name + ".id" }
	both := func() string { return named("e") + " from entries e where e.id ~ " + pattern("e.label from") }
	sql := "select " + both()
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", false},
		{"closureresult", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	columns := func() string { return "label" }
	if count > 2 {
		columns = func() string { return "id" }
	}
	both := func() string { return "select " + columns() + " from entries where true" }
	sql := both()
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"closurefield", `type writer struct{ column func(string) string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	w := &writer{column: func(name string) string { return name }}
	other := &writer{}
	other.column = w.column
	sql := "select " + other.column("label") + " from entries where true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"interfacereceiver", `type names []string

func (n names) text() string { return strings.Join(n, ", ") }

type texter interface{ text() string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	var columns texter = names{"id", "label"}
	sql := "select " + columns.text() + " from entries where true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"methodvalue", `type names []string

func (n names) text() string { return strings.Join(n, ", ") }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	columns := names{"id", "label"}.text
	both := func() string { return "select " + columns() + " from entries where true" }
	sql := both()
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"methodexpression", `type names []string

func (n names) text(more string) string { return strings.Join(n, ", ") + more }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	columns := names.text
	both := func(more string) string { return "select " + columns(names{"id"}, more) + " from entries where true" }
	sql := both(", label")
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"librarycallback", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	column := ""
	keep := func(name string) string { column = name; return name }
	_ = os.Expand("$label", keep)
	sql := "select " + column + " from entries where true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"heldbylibrary", `type store struct{ conn *pgx.Conn }

func (s *store) query(ctx context.Context, sql string) { s.conn.QueryRow(ctx, sql) }

type key struct{}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	s := &store{conn}
	ctx = context.WithValue(ctx, key{}, s)
	sql := "select id from entries where true"
	for range count {
		sql += " and true"
	}
	s.query(ctx, sql)
}`, "entries", "label", false},
		{"decidedbranch", `type request struct{ columns, more string }

func text(r request, count int) string {
	var sql strings.Builder
	sql.WriteString("select " + r.columns)
	if r.more != "" {
		sql.WriteString(", label")
	}
	sql.WriteString(" from entries where true")
	for range count {
		sql.WriteString(" and true")
	}
	if r.more == "" {
		return sql.String()
	}
	return "select label from entries"
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, text(request{columns: "id"}, count))
}`, "entries", "label", false},
		{"undecidedbranch", `func text(more string, count int) string {
	var sql strings.Builder
	sql.WriteString("select id")
	for range count {
		if more != "" {
			sql.WriteString(", label")
		}
		more = "more"
	}
	sql.WriteString(" from entries where true")
	return sql.String()
}

func read(ctx context.Context, conn *pgx.Conn, count int) { conn.QueryRow(ctx, text("", count)) }`, "entries", "label", true},
		{"oncevalues", `var columns = sync.OnceValues(func() (string, string) { return "id", "label" })

func read(ctx context.Context, conn *pgx.Conn, count int) {
	first, _ := columns()
	sql := "select " + first + " from entries where true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", false},
		{"oncevaluesused", `var columns = sync.OnceValues(func() (string, string) { return "id", "label" })

func read(ctx context.Context, conn *pgx.Conn, count int) {
	_, second := columns()
	sql := "select " + second + " from entries where true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"quotedruntime", `func quote(text string) string { return "'" + strings.ReplaceAll(text, "'", "''") + "'" }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from entries where id = "+quote(os.Args[1]))
}`, "entries", "label", false},
		{"unquotedruntime", `func quote(text string) string { return "'" + strings.ReplaceAll(text, "'", "''") + "'" }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from entries where id = "+strings.Trim(quote(os.Args[1]), "'"))
}`, "entries", "label", true},
		{"requotedruntime", `func quote(text string) string { return "'" + strings.ReplaceAll(strings.ReplaceAll(text, "'", "''"), "\"", "'") + "'" }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from entries where id = "+quote(os.Args[1]))
}`, "entries", "label", true},
		{"escapedruntime", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from entries where id = E'"+strings.ReplaceAll(os.Args[1], "'", "''")+"'")
}`, "entries", "label", true},
		{"castruntime", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select '"+strings.ReplaceAll(os.Args[1], "'", "''")+"'::regclass")
}`, "entries", "label", true},
		{"listedbycaller", `func listed(names []string) string { return strings.Join(names, ", ") }

func shown() string { return listed(os.Args) + listed([]string{"label"}) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select "+listed([]string{"id", "name"})+" from entries where id = $1 or "+fmt.Sprint(count))
	conn.QueryRow(ctx, "select "+listed([]string{"id", "name"})+" from entries")
}`, "entries", "label", false},
		{"listedbycalleralone", `func listed(names []string) string { return strings.Join(names, ", ") }

func shown() string { return listed(os.Args) + listed([]string{"label"}) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select "+listed([]string{"id", "name"})+" from entries")
}`, "entries", "label", false},
		{"formattedfloat", `const share = 0.5

func decimal(value float64) string { return strconv.FormatFloat(value, 'f', -1, 64) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id >= "+decimal(float64(count)/2)+" * name from entries where name < "+decimal(share))
}`, "entries", "label", false},
		{"initializedbeside", `var start = "select id " + part

var part = after("name")

func after(column string) string { return ", " + column + " " }

func rename(name *string) { *name = os.Args[1] }

func other() string {
	name := ""
	rename(&name)
	return name
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, start+"from entries")
}`, "entries", "label", false},
		{"genericquery", `func collect[T any](ctx context.Context, conn *pgx.Conn, query string, scan func(*T)) {
	conn.QueryRow(ctx, query)
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	collect(ctx, conn, "select id from entries", func(*int) {})
	collect(ctx, conn, "select name from entries", func(*string) {})
}`, "entries", "label", false},
		{"genericused", `func collect[T any](ctx context.Context, conn *pgx.Conn, query string, scan func(*T)) {
	conn.QueryRow(ctx, query)
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	collect(ctx, conn, "select id from entries", func(*int) {})
	collect(ctx, conn, "select label from entries", func(*string) {})
}`, "entries", "label", true},
		{"genericwritten", `var column = "id"

func set[T any](value T, name string) { column = name }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	set(1, "label")
	conn.QueryRow(ctx, "select "+column+" from entries")
}`, "entries", "label", true},
		{"queuedread", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var batch pgx.Batch
	batch.Queue("select id from notes")
	for _, queued := range batch.QueuedQueries {
		conn.QueryRow(ctx, queued.SQL)
	}
}`, "notes", "title", false},
		{"queuedused", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var batch pgx.Batch
	batch.Queue("select label from entries")
	for _, queued := range batch.QueuedQueries {
		conn.QueryRow(ctx, queued.SQL)
	}
}`, "entries", "label", true},
		{"tracedarguments", `type tracer struct{}

func (tracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	size(data.Args)
	return ctx
}

func (tracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func size(arguments []any) int {
	total := 0
	for _, argument := range arguments {
		if names, ok := argument.([]string); ok {
			total += len(names)
		}
	}
	return total
}

func kinds() []string { return []string{"id", "name"} }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	arguments := []any{kinds()}
	size(arguments)
	conn.QueryRow(ctx, "select "+strings.Join(kinds(), ", ")+" from entries where id = any($1)", arguments...)
}`, "entries", "label", false},
		{"sprint", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from entries limit $"+fmt.Sprint(count+1))
}`, "entries", "label", false},
		{"sprintnames", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select "+fmt.Sprint("la", "bel")+" from entries limit "+fmt.Sprint(count, 1))
}`, "entries", "label", true},
		{"firstset", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	column := ""
	if chosen() {
		column = "name"
	}
	conn.QueryRow(ctx, "select "+cmp.Or(column, "id")+" from entries")
}`, "entries", "label", false},
		{"firstsetused", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	column := ""
	if chosen() {
		column = "name"
	}
	conn.QueryRow(ctx, "select "+cmp.Or(column, "label")+" from entries")
}`, "entries", "label", true},
		{"clipped", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	columns := append(slices.Clip([]string{"id"}), "name")
	conn.QueryRow(ctx, "select "+strings.Join(columns, ", ")+" from entries")
}`, "entries", "label", false},
		{"clippedused", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	columns := append(slices.Clip([]string{"label"}), "name")
	conn.QueryRow(ctx, "select "+strings.Join(columns, ", ")+" from entries")
}`, "entries", "label", true},
		{"sortedkeys", `var columns = map[string]int{"id": 1, "name": 2}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	names := slices.SortedFunc(maps.Keys(columns), func(a, b string) int { return columns[a] - columns[b] })
	conn.QueryRow(ctx, "select "+strings.Join(names, ", ")+" from entries")
}`, "entries", "label", false},
		{"quotedduration", `const bound = 5 * time.Second

func limit(value time.Duration) string { return fmt.Sprintf("select id from entries where age < '%s'::interval", value) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, limit(bound))
}`, "entries", "label", false},
		{"bareduration", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, fmt.Sprintf("select %v from entries", time.Duration(count)))
}`, "entries", "label", true},
		{"boundmethod", `type scope struct{ prefix string }

func (s scope) column(name string) string { return s.prefix + "." + name }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	column := scope{"e"}.column
	conn.QueryRow(ctx, "select "+column("id")+" from entries e")
}`, "entries", "label", false},
		{"boundmethodused", `type scope struct{ prefix string }

func (s scope) column(name string) string { return s.prefix + "." + name }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	column := scope{"e"}.column
	conn.QueryRow(ctx, "select "+column("label")+" from entries e")
}`, "entries", "label", true},
		{"replacedone", `func build(second bool) string {
	filters, arm := "where a = 1 and id = 2", "a = 1"
	if second {
		filters, arm = "where b = 1 and id = 2", "b = 1"
	}
	return "select id from entries " + strings.Replace(filters, arm, "name = 3", 1)
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, build(chosen()))
}`, "entries", "label", false},
		{"replacedoneused", `func build(second bool) string {
	filters, arm := "where a = 1 and id = 2", "a = 1"
	if second {
		filters, arm = "where b = 1 and id = 2", "b = 1"
	}
	return "select id from entries " + strings.Replace(filters, arm, "label = 3", 1)
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, build(chosen()))
}`, "entries", "label", true},
		{"forwardedtagged", `type tagged struct{ *pgx.Conn }

func (q tagged) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.Conn.QueryRow(ctx, "/* tagged */ "+sql, args...)
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	tagged{conn}.QueryRow(ctx, "select id from notes")
}`, "notes", "title", false},
		{"forwardedtaggedused", `type tagged struct{ *pgx.Conn }

func (q tagged) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.Conn.QueryRow(ctx, "/* tagged */ "+sql, args...)
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	tagged{conn}.QueryRow(ctx, "select label from entries")
}`, "entries", "label", true},
		{"forwardedextended", `type tagged struct{ *pgx.Conn }

func (q tagged) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.Conn.QueryRow(ctx, sql+" and label = 1", args...)
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	tagged{conn}.QueryRow(ctx, "select id from entries where true")
}`, "entries", "label", true},
		{"forwardedspliced", `type bound struct{ *pgx.Conn }

func (q bound) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.Conn.QueryRow(ctx, bind(sql, len(args)), args...)
}

func bind(sql string, at int) string {
	list := "found as (select n.id from notes n where n.kind = 1)"
	if at == 0 {
		return sql
	}
	if at > 9 {
		return sql[:at] + " " + list + "," + sql[at:]
	}
	return sql[:at] + "with " + list + "\n" + sql[at:]
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	bound{conn}.QueryRow(ctx, "select id from entries")
}`, "entries", "label", false},
		{"forwardedsplicedused", `type bound struct{ *pgx.Conn }

func (q bound) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.Conn.QueryRow(ctx, bind(sql, len(args)), args...)
}

func bind(sql string, at int) string {
	return sql[:at] + "with found as (select e.label from entries e)\n" + sql[at:]
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	bound{conn}.QueryRow(ctx, "select id from entries")
}`, "entries", "label", true},
		{"forwardedsplicedouter", `type bound struct{ *pgx.Conn }

func (q bound) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.Conn.QueryRow(ctx, bind(sql, len(args)), args...)
}

func bind(sql string, at int) string {
	return sql[:at] + "with found as (select n.id from notes n where label = 1)\n" + sql[at:]
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	bound{conn}.QueryRow(ctx, "select id from entries")
}`, "entries", "label", true},
		{"forwardedcut", `type bound struct{ *pgx.Conn }

func (q bound) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.Conn.QueryRow(ctx, sql[:len(args)]+"label"+sql[count():], args...)
}

func count() int { return len(os.Args) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	bound{conn}.QueryRow(ctx, "select id from entries")
}`, "entries", "label", true},
		{"passedbatch", `func send(ctx context.Context, conn *pgx.Conn, batch *pgx.Batch) { conn.SendBatch(ctx, batch) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	first, second := &pgx.Batch{}, &pgx.Batch{}
	first.Queue("select id from notes")
	second.Queue("select id from notes where id = 2")
	send(ctx, conn, first)
	send(ctx, conn, second)
}`, "notes", "title", false},
		{"passedbatchused", `func send(ctx context.Context, conn *pgx.Conn, batch *pgx.Batch) { conn.SendBatch(ctx, batch) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	first, second := &pgx.Batch{}, &pgx.Batch{}
	first.Queue("select id from entries")
	second.Queue("select label from entries")
	send(ctx, conn, first)
	send(ctx, conn, second)
}`, "entries", "label", true},
		{"computedformat", `func build(shape string) string { return fmt.Sprintf(shape, "id", count("x")) }

func count(name string) int { return len(name) + len(os.Args) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, build("select %s from entries limit %d"))
	conn.QueryRow(ctx, build("select max(%s) from entries limit %d"))
}`, "entries", "label", false},
		{"computedformatused", `func build(shape string) string { return fmt.Sprintf(shape, "id") }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, build("select %s from entries"))
	conn.QueryRow(ctx, build("select %s, label from entries"))
}`, "entries", "label", true},
		{"placeholders", `var placeholder = regexp.MustCompile("\\$([0-9]+)")

func bind(fragment string, values ...string) string {
	return placeholder.ReplaceAllStringFunc(fragment, func(found string) string {
		at, _ := strconv.Atoi(found[1:])
		if at > len(values) {
			panic(found)
		}
		return values[at-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from entries where "+bind("$1 = $2", "id", "name"))
}`, "entries", "label", false},
		{"placeholdersused", `var placeholder = regexp.MustCompile("\\$([0-9]+)")

func bind(fragment string, values ...string) string {
	return placeholder.ReplaceAllStringFunc(fragment, func(found string) string { return values[len(found)] })
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from entries where "+bind("$1 = $2", "id", "label"))
}`, "entries", "label", true},
		{"namedkind", `type kind string

func (k kind) block() string { return string(k) + "_block" }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	for _, held := range []kind{"id", "name"} {
		conn.QueryRow(ctx, fmt.Sprintf("select %s from entries", held))
	}
}`, "entries", "label", false},
		{"spelledkind", `type kind string

func (k kind) String() string { return "label" }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	for _, held := range []kind{"id", "name"} {
		conn.QueryRow(ctx, fmt.Sprintf("select %s from entries", held))
	}
}`, "entries", "label", true},
		{"wrappederror", `type shown struct{ Column string }

func (s *shown) Error() string { return s.Column }

func column(err error) string {
	if found, ok := err.(*shown); ok {
		return found.Column
	}
	return "id"
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select "+column(&shown{"name"})+column(errors.New("x"))+" from entries")
}`, "entries", "label", false},
		{"measured", `func size(argument any) int { return held(reflect.ValueOf(argument)) }

func held(value reflect.Value) int {
	switch value.Kind() {
	case reflect.Slice:
		total := 0
		for index := range value.Len() {
			total += held(value.Index(index))
		}
		return total
	case reflect.String:
		return value.Len()
	}
	return 1
}

func kinds() []string { return []string{"id", "name"} }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	size(kinds())
	conn.QueryRow(ctx, "select "+strings.Join(kinds(), ", ")+" from entries where id = any($1)", kinds())
}`, "entries", "label", false},
		{"reflected", `func rename(argument any) { change(reflect.ValueOf(argument).Index(0)) }

func change(value reflect.Value) { value.SetString(os.Args[1]) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	names := []string{"id", "name"}
	rename(names)
	conn.QueryRow(ctx, "select "+strings.Join(names, ", ")+" from entries")
}`, "entries", "label", true},
		{"outsideerror", `type failure struct{ Column string }

func (f *failure) Error() string { return f.Column }

func column(err error) string {
	var found *failure
	if err != pgx.ErrNoRows && errors.As(err, &found) {
		return found.Column
	}
	return "id"
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select "+column(&failure{"name"})+" from entries")
}`, "entries", "label", false},
		{"rawclosed", `func unwrap(conn net.Conn) net.Conn {
	for {
		inner, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			return conn
		}
		conn = inner.NetConn()
	}
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from entries")
	unwrap(conn.PgConn().Conn()).Close()
}`, "entries", "label", false},
		{"rawwritten", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from entries")
	conn.PgConn().Conn().Write([]byte(os.Args[1]))
}`, "entries", "label", true},
		{"unansweredwritten", `type tables struct{ items, unset string }

func named(kind string) tables { return tables{items: "entries"} }

func load(ctx context.Context, conn *pgx.Conn, find func() tables) {
	conn.QueryRow(ctx, "select id from "+find().items)
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from "+named("x").items)
}`, "entries", "label", true},
		{"unansweredunset", `type tables struct{ items, unset string }

func load(ctx context.Context, conn *pgx.Conn, find func() tables) {
	conn.QueryRow(ctx, "select id from "+find().unset)
}`, "entries", "label", true},
		{"unansweredexported", `type Tables struct{ Items string }

func named(kind string) Tables { return Tables{Items: "entries"} }

func load(ctx context.Context, conn *pgx.Conn, find func() Tables) {
	conn.QueryRow(ctx, "select id from "+find().Items)
}`, "entries", "label", true},
		{"boxedapart", `func kinds() []string { return []string{"id", "name"} }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	fmt.Println(kinds(), os.Args, []string{"label"})
	conn.QueryRow(ctx, "select "+strings.Join(kinds(), ", ")+" from entries where id = any($1) or id = any($2)", kinds(), os.Args)
}`, "entries", "label", false},
		{"boxedwritten", `func rename(value any) {
	if names, ok := value.([]string); ok {
		names[0] = "label"
	}
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	names := []string{"id", "name"}
	rename(names)
	conn.QueryRow(ctx, "select "+strings.Join(names, ", ")+" from entries")
}`, "entries", "label", true},
		{"boxedread", `func joined(value any) string {
	names, _ := value.([]string)
	return strings.Join(names, ", ")
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select "+joined([]string{"id", "label"})+" from entries")
}`, "entries", "label", true},
		{"boxedreadunused", `func joined(value any) string {
	names, _ := value.([]string)
	return strings.Join(names, ", ")
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select "+joined([]string{"id", "name"})+" from entries")
}`, "entries", "label", false},
		{"boxedpointer", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	name := "id"
	var target any = &name
	fmt.Sscan(os.Args[1], target)
	conn.QueryRow(ctx, "select "+name+" from entries")
}`, "entries", "label", true},
		{"boxedreceiver", `type list []string

func (l list) rename() { l[0] = "label" }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	names := list{"id", "name"}
	var value interface{ rename() } = names
	value.rename()
	conn.QueryRow(ctx, "select "+strings.Join(names, ", ")+" from entries")
}`, "entries", "label", true},
		{"boxedfunction", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var held any = func(name *string) { *name = "label" }
	name := "id"
	held.(func(*string))(&name)
	conn.QueryRow(ctx, "select "+name+" from entries")
}`, "entries", "label", true},
		{"rangedbycaller", `func listed(names []string) string {
	var text strings.Builder
	for _, name := range names {
		text.WriteString(", e." + name)
	}
	return text.String()
}

func shown() string { return listed(os.Args) + listed([]string{"label"}) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select e.id"+listed([]string{"id", "name"})+" from entries e")
}`, "entries", "label", false},
		{"writtenbycallee", `func fill(names []string) { names[0] = "label" }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	names := []string{"id", "name"}
	fill(names)
	conn.QueryRow(ctx, "select "+strings.Join(names, ", ")+" from entries")
}`, "entries", "label", true},
		{"writtenafterreturn", `func same(names []string) []string { return names }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	names := []string{"id", "name"}
	same(names)[0] = "label"
	conn.QueryRow(ctx, "select "+strings.Join(names, ", ")+" from entries")
}`, "entries", "label", true},
		{"sparselist", `func listed(names []string) string { return "select id " + names[2] + " from entries e" }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	names := make([]string, 3)
	names[count] = ", e.name"
	conn.QueryRow(ctx, listed(names))
}`, "entries", "name", true},
		{"formatrewritten", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	operands := []any{"id", count}
	operands[0] = "label"
	conn.QueryRow(ctx, fmt.Sprintf("select %s from entries where id > %d", operands...))
}`, "entries", "label", true},
		{"formatfilled", `func fill(operands []any) { operands[0] = "label" }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	operands := []any{"id", count}
	fill(operands)
	conn.QueryRow(ctx, fmt.Sprintf("select %s from entries where id > %d", operands...))
}`, "entries", "label", true},
		{"formattwice", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	operands := []any{"id", count}
	fmt.Println(operands...)
	conn.QueryRow(ctx, fmt.Sprintf("select %s from entries where id > %d", operands...))
}`, "entries", "label", false},
		{"joinedinorder", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, strings.Join([]string{"select e.id", fmt.Sprintf("from entries e where e.id > %d", count), "limit 1"}, " "))
}`, "entries", "label", false},
		{"cutprefix", `var project = strings.TrimSpace(" left join notes n on n.id = e.id ")

func read(ctx context.Context, conn *pgx.Conn, count int) {
	const joined = " left join notes n on "
	on, found := strings.CutPrefix(strings.TrimRight(joined+"e.id = n.id ", " "), joined)
	if found {
		on, _ = strings.CutPrefix(joined+"e.id = n.id", joined)
	}
	conn.QueryRow(ctx, "select e.id from entries e where "+on)
}`, "entries", "label", true},
		{"cutprefixconstant", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	const joined = " left join notes n on "
	on, _ := strings.CutPrefix(joined+"e.id = n.id", joined)
	conn.QueryRow(ctx, "select e.id from entries e, notes n where "+on)
}`, "entries", "label", false},
		{"journal", `var plain = strings.NewReplacer("/*check*/", "", "/*other*/", "")

type journal struct{ table string }

func (j journal) bind(sql string, count int) string {
	if j.table == "" {
		return plain.Replace(sql)
	}
	return strings.NewReplacer("notes", j.table, "/*check*/", fmt.Sprintf(" and id = $%d", count)).Replace(sql)
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	j := journal{}
	if count > 2 {
		j.table = "entries"
	}
	conn.QueryRow(ctx, j.bind("select id from notes where true/*check*/", count))
}`, "entries", "label", false},
		{"journaltable", `type journal struct{ table string }

func (j journal) bind(sql string) string { return strings.NewReplacer("notes", j.table).Replace(sql) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, journal{"entries"}.bind("select label from notes"))
}`, "entries", "label", true},
		{"replacedonce", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, strings.Replace("select name from entries where name is null", "name", "label", count-count+1))
	conn.QueryRow(ctx, strings.Replace("select name, id from entries", "name", "label", 1))
}`, "entries", "label", true},
		{"replacedlooped", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select name from entries"
	for range count {
		sql = strings.ReplaceAll(sql, "name", "label")
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"replacedacross", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select id, la"
	if chosen() {
		sql += "bel"
	}
	for range count {
		sql += ", id"
	}
	conn.QueryRow(ctx, strings.ReplaceAll(sql+" from entries", "label", "name"))
}`, "entries", "label", false},
		{"replacedcaptured", `func texts(second bool, arm string) string {
	filters, first := "where a = 1 and id = 2", "a = 1"
	if second {
		filters, first = "where b = 1 and id = 2", "b = 1"
	}
	filters = strings.Replace(filters, first, arm, 1)
	build := func(paged bool) string {
		filters := filters
		if paged {
			filters += " limit 1"
		}
		return "select id from entries " + filters
	}
	return build(second) + " union all (" + build(!second) + ")"
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	arm := "name = 3"
	for range count {
		arm += " or id = 4"
	}
	conn.QueryRow(ctx, texts(chosen(), arm))
}`, "entries", "label", false},
		{"writtenaftercapture", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	column := "id"
	run := func() {
		conn.QueryRow(ctx, "select "+column+" from entries")
	}
	run()
	column = "label"
	run()
}`, "entries", "label", true},
		{"writteninclosure", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	column := "id"
	change := func() { column = "label" }
	change()
	conn.QueryRow(ctx, "select "+column+" from entries")
}`, "entries", "label", true},
		{"writteninloop", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	column := "id"
	run := func() {
		conn.QueryRow(ctx, "select "+column+" from entries")
	}
	for range count {
		run()
		column = "label"
	}
}`, "entries", "label", true},
		{"unwritten", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var column string
	run := func() { conn.QueryRow(ctx, "select id, "+column+" from entries") }
	if chosen() {
		column = "name"
	}
	run()
}`, "entries", "label", false},
		{"scriptlines", `const script = "-- counts\nselect count(*) from notes\n where title = :'title';\nselect id\n from notes where id = :'id';\n"

var scriptVariable = regexp.MustCompile(":'([a-z]+)'")

func statements(text string, known map[string]bool) []string {
	var found []string
	var current strings.Builder
	for line := range strings.Lines(text) {
		current.WriteString(line)
		if strings.HasSuffix(strings.TrimSpace(line), ";") {
			names := 0
			found = append(found, scriptVariable.ReplaceAllStringFunc(current.String(), func(match string) string {
				if !known[match] {
					return match
				}
				names++
				return "$" + strconv.Itoa(names)
			}))
			current.Reset()
		}
	}
	return found
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	for _, statement := range statements(script, map[string]bool{":'id'": true}) {
		conn.QueryRow(ctx, statement)
	}
}`, "entries", "label", false},
		{"scriptrows", `const rowScript = "-- counts\nwith c as (\n select id,\n name\n from entries\n where id = :'id'\n)\nselect c.id, 'end;' from c\n order by id;\nselect n.id\n from notes n;\n"

var rowVariable = regexp.MustCompile(":'([a-z]+)'")

func rowStatements(text string) []string {
	var found []string
	var current strings.Builder
	for line := range strings.Lines(text) {
		current.WriteString(line)
		if strings.HasSuffix(strings.TrimSpace(line), ";") {
			found = append(found, rowVariable.ReplaceAllStringFunc(current.String(), func(string) string { return "$1" }))
			current.Reset()
		}
	}
	return found
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	for _, statement := range rowStatements(rowScript) {
		conn.QueryRow(ctx, statement)
	}
}`, "entries", "label", false},
		{"scriptrowsused", `const usedRowScript = "with c as (\n select id,\n label\n from entries\n)\nselect c.id from c\n order by id;\nselect n.id\n from notes n;\n"

func read(ctx context.Context, conn *pgx.Conn, count int) {
	var current strings.Builder
	for line := range strings.Lines(usedRowScript) {
		current.WriteString(line)
		if strings.HasSuffix(strings.TrimSpace(line), ";") {
			conn.QueryRow(ctx, current.String())
			current.Reset()
		}
	}
}`, "entries", "label", true},
		{"scriptpicked", `const pickedScript = "select id\n from entries;\nselect label\n from notes;\n"

func read(ctx context.Context, conn *pgx.Conn, count int) {
	lines := strings.SplitAfter(pickedScript, "\n")
	sql := ""
	for range count {
		sql += lines[count]
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"separated", `type arm struct{ where, kind string }

func (a arm) sql() string {
	where := a.where
	if a.kind != "" {
		if where != "" {
			where += " and "
		}
		where += "kind = '" + a.kind + "'"
	}
	if len(where) > 0 {
		where += " and "
	}
	return "select id from entries where " + where + "id is not null"
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	arms := []arm{{where: "name is null"}, {kind: "ask"}, {where: "id = 1", kind: "ask"}, {}}
	conn.QueryRow(ctx, arms[count].sql())
}`, "entries", "label", false},
		{"separatedused", `type usedArm struct{ where, kind string }

func (a usedArm) sql() string {
	where := a.where
	if where != "" {
		where += " and "
	}
	return "select id from entries where " + where + "id is not null"
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	arms := []usedArm{{where: "name is null"}, {where: "label = 1"}, {}}
	conn.QueryRow(ctx, arms[count].sql())
}`, "entries", "label", true},
		{"parametertable", `func columns(ctx context.Context, conn *pgx.Conn, table string) {
	conn.QueryRow(ctx, "select attname from pg_attribute where attrelid = $2::text::regclass and attnum > $1", 0, table)
}

func read(ctx context.Context, conn *pgx.Conn, count int) { columns(ctx, conn, "public.entries") }`, "entries", "label", true},
		{"parameterothertable", `func columns(ctx context.Context, conn *pgx.Conn, table string) {
	conn.QueryRow(ctx, "select attname from pg_attribute where attrelid = $2::text::regclass and attnum > $1", 0, table)
}

func read(ctx context.Context, conn *pgx.Conn, count int) { columns(ctx, conn, "public.notes") }`, "entries", "label", false},
		{"parameterunknown", `func columns(ctx context.Context, conn *pgx.Conn, table string) {
	conn.QueryRow(ctx, "select attname from pg_attribute where attrelid = $2::text::regclass and attnum > $1", 0, table)
}

func read(ctx context.Context, conn *pgx.Conn, count int) { columns(ctx, conn, os.Args[1]) }`, "entries", "label", true},
		{"parameterqueued", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	batch := &pgx.Batch{}
	batch.Queue("select $1::regclass", "public.entries")
	conn.SendBatch(ctx, batch)
}`, "entries", "label", true},
		{"parametermode", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select $1::regclass", pgx.QueryExecModeExec, "public.notes")
}`, "entries", "label", true},
		{"parameterquery", `var countedNotes = strings.ReplaceAll("select words from notes where kind = {kind}", "{kind}", "%1$L")

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select word from ts_stat(format($2::text, $1::text))", "it's", countedNotes)
}`, "entries", "label", false},
		{"parameterqueryused", `var countedLabels = strings.ReplaceAll("select words from entries where label = {kind}", "{kind}", "%1$L")

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select word from ts_stat(format($2::text, $1::text))", "it's", countedLabels)
}`, "entries", "label", true},
		{"parametercatalog", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var part string
	conn.QueryRow(ctx, "select c.relname from pg_class c").Scan(&part)
	for _, table := range []string{"notes", pgx.Identifier{"public", part}.Sanitize()} {
		conn.QueryRow(ctx, "select 1 from pg_index where indrelid = $1::regclass", table)
	}
}`, "entries", "label", false},
		{"parametercatalogpassed", `type builder struct{ conn *pgx.Conn }

func state(ctx context.Context, conn *pgx.Conn, table, name string) {
	conn.QueryRow(ctx, "select 1 from pg_index i join pg_class c on c.oid = i.indexrelid where i.indrelid = $1::regclass and c.relname = $2", table, name)
}

func (b *builder) outlive(ctx context.Context, name, table string, run func(func()) error) error {
	done := make(chan error, 1)
	go func() { done <- run(func() {}) }()
	go func() {
		<-done
		b.ended(name, table)
	}()
	return nil
}

func (b *builder) ended(name, table string) { state(context.Background(), b.conn, table, name) }

func (b *builder) build(ctx context.Context, part, name string) error {
	table := pgx.Identifier{"public", part}.Sanitize()
	state(ctx, b.conn, table, name)
	return b.outlive(ctx, name, table, func(sent func()) error { sent(); return nil })
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	rows, _ := conn.Query(ctx, "select c.relname, coalesce(n.id::text, ''), true from pg_inherits h join pg_class c on c.oid = h.inhrelid left join notes n on true where h.inhparent = 'public.notes'::regclass")
	var parts []string
	for rows.Next() {
		var name, note string
		var ready bool
		_ = rows.Scan(&name, &note, &ready)
		if note != "" {
			parts = append(parts, name)
		}
	}
	b := &builder{conn}
	for _, part := range parts {
		_ = b.build(ctx, part, part+"_hnsw")
	}
	state(ctx, conn, "notes", "notes_key")
	_ = b.outlive(ctx, "notes_key", "notes", func(sent func()) error { return nil })
}`, "entries", "label", false},
		{"parametercatalogbeside", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var part string
	conn.QueryRow(ctx, "select relname from pg_class c join notes n on n.id = c.oid").Scan(&part)
	conn.QueryRow(ctx, "select 1 from pg_index where indrelid = $1::regclass", part)
}`, "entries", "label", true},
		{"parametercatalogquery", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var part string
	conn.QueryRow(ctx, "select c.relname from pg_class c").Scan(&part)
	conn.QueryRow(ctx, "select word from ts_stat($1)", "select words from "+pgx.Identifier{"public", part}.Sanitize())
}`, "entries", "label", true},
		{"identifierinorder", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select n.id from " + pgx.Identifier{"public", "notes"}.Sanitize() + " n join private.\"entries\" e on true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", false},
		{"expressionamongothers", `var ownExpression = regexp.MustCompile("[$]([0-9]+)")

func read(ctx context.Context, conn *pgx.Conn, count int) {
	others := make([]*regexp.Regexp, len(os.Args))
	for index, text := range os.Args {
		others[index] = regexp.MustCompile(text)
	}
	values := []string{"id", "name"}
	conn.QueryRow(ctx, ownExpression.ReplaceAllStringFunc("select $1 from entries where $2 is null", func(found string) string {
		at, _ := strconv.Atoi(found[1:])
		return values[at-1]
	}))
}`, "entries", "label", false},
		{"expressionchanged", `var changedExpression = regexp.MustCompile("[$]([0-9]+)")

func change(at **regexp.Regexp) { *at = regexp.MustCompile("id") }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	change(&changedExpression)
	conn.QueryRow(ctx, changedExpression.ReplaceAllStringFunc("select id from entries", func(string) string { return "label" }))
}`, "entries", "label", true},
		{"scriptlinesused", `const usedScript = "select count(*) from notes;\nselect label\n from entries;\n"

func read(ctx context.Context, conn *pgx.Conn, count int) {
	var current strings.Builder
	for line := range strings.Lines(usedScript) {
		current.WriteString(line)
		conn.QueryRow(ctx, current.String())
	}
}`, "entries", "label", true},
		{"scriptcutname", `const cutScript = "select id from ent|ries|notes"

func read(ctx context.Context, conn *pgx.Conn, count int) {
	var current strings.Builder
	for _, part := range strings.Split(cutScript, "|") {
		current.WriteString(part)
	}
	conn.QueryRow(ctx, current.String())
}`, "entries", "label", true},
		{"settingslist", `var settings = []struct{ name, value string }{{"enable_sort", "off"}, {"work_mem", "1"}}

var planned = func() string {
	set := make([]string, 0, len(settings))
	for _, setting := range settings {
		set = append(set, "set local "+setting.name+" = "+setting.value)
	}
	return strings.Join(set, "; ")
}()

func check(given []string) {
	for _, field := range []struct{ name, value string }{{given[0], given[1]}} {
		fmt.Println(field.name, field.value)
	}
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	check(os.Args)
	conn.Exec(ctx, planned)
}`, "entries", "label", false},
		{"settingslistused", `var usedSettings = []struct{ list, table string }{{"id", "entries"}, {"label", "entries"}}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	var set []string
	for _, setting := range usedSettings {
		set = append(set, "select "+setting.list+" from "+setting.table)
	}
	conn.QueryRow(ctx, strings.Join(set, " union "))
}`, "entries", "label", true},
		{"settingslistwritten", `var writtenSettings = []struct{ list, from string }{{"id", "entries"}, {"name", "entries"}}

func rename(at int, list string) { writtenSettings[at].list = list }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	rename(0, "label")
	var set []string
	for _, setting := range writtenSettings {
		set = append(set, "select "+setting.list+" from "+setting.from)
	}
	conn.QueryRow(ctx, strings.Join(set, " union "))
}`, "entries", "label", true},
		{"settingslistreplaced", `var replacedSettings = []struct{ list, into string }{{"id", "entries"}, {"name", "entries"}}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	if chosen() {
		replacedSettings = []struct{ list, into string }{{"label", "entries"}}
	}
	var set []string
	for _, setting := range replacedSettings {
		set = append(set, "select "+setting.list+" from "+setting.into)
	}
	conn.QueryRow(ctx, strings.Join(set, " union "))
}`, "entries", "label", true},
		{"placeholderparts", `var placeholder = regexp.MustCompile("\\$([0-9]+)")

func bind(fragment string, values ...string) string {
	return placeholder.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	fragment := "select e.id from entries e, notes n where e.id = $1"
	for index := range count {
		fragment += " or e.name = $" + strconv.Itoa(index) + " or e.name = any($2::text[])"
	}
	conn.QueryRow(ctx, bind(fragment, "e.id", "n.names"))
}`, "entries", "label", false},
		{"placeholderpartsused", `var placeholderUsed = regexp.MustCompile("\\$([0-9]+)")

func bind(fragment string, values ...string) string {
	return placeholderUsed.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	fragment := "select id from entries where id = $1"
	for range count {
		fragment += " or name = $12"
	}
	conn.QueryRow(ctx, bind(fragment, "(select max(label) from entries)"))
}`, "entries", "label", true},
		{"copycallers", `func fill(ctx context.Context, conn *pgx.Conn, table string, columns []string) {
	conn.CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromRows(nil))
}

func read(ctx context.Context, conn *pgx.Conn, count int, name string) {
	fill(ctx, conn, "entries", []string{"id", "name"})
	fill(ctx, conn, "notes", []string{"id", "label"})
}`, "entries", "label", false},
		{"copycallersused", `func fill(ctx context.Context, conn *pgx.Conn, table string, columns []string) {
	conn.CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromRows(nil))
}

func read(ctx context.Context, conn *pgx.Conn, count int, name string) {
	fill(ctx, conn, "entries", []string{"id", "name"})
	fill(ctx, conn, "entries", []string{"id", "label"})
}`, "entries", "label", true},
		{"copycallersopen", `func fill(ctx context.Context, conn *pgx.Conn, table string, columns []string) {
	conn.CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromRows(nil))
}

func read(ctx context.Context, conn *pgx.Conn, count int, name string) {
	fill(ctx, conn, "entries", []string{"id", "name"})
	fill(ctx, conn, name, []string{"id"})
}`, "entries", "label", true},
		{"placeholderquoted", `var placeholderQuoted = regexp.MustCompile("\\$([0-9]+)")

func bind(fragment string, values ...string) string {
	return placeholderQuoted.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int, name string) {
	fragment := "select id from entries where name = '" + strings.ReplaceAll(name, "'", "''") + "'"
	for index := range count {
		fragment += " or name = $" + strconv.Itoa(index)
	}
	conn.QueryRow(ctx, bind(fragment, "lower($1)", "''", "null"))
}`, "entries", "label", false},
		{"placeholderquotedused", `var placeholderQuotedUsed = regexp.MustCompile("\\$([0-9]+)")

func bind(fragment string, values ...string) string {
	return placeholderQuotedUsed.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int, name string) {
	fragment := "select id from entries where name = '" + strings.ReplaceAll(name, "'", "''") + "'"
	for index := range count {
		fragment += " or name = $" + strconv.Itoa(index)
	}
	conn.QueryRow(ctx, bind(fragment, "lower($1)", "'||label||'", "null"))
}`, "entries", "label", true},
		{"placeholdertime", `var placeholderTime = regexp.MustCompile("\\$([0-9]+)")

func bind(fragment string, values ...string) string {
	return placeholderTime.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int, at time.Time) {
	fragment := "select id from entries where at < '" + at.Format("2006-01-02T15:04:05.999999Z07:00") + "'"
	for index := range count {
		fragment += " or name = $" + strconv.Itoa(index)
	}
	conn.QueryRow(ctx, bind(fragment, "coalesce($1, 'id')", "name || 'x'"))
}`, "entries", "label", false},
		{"placeholdertimeused", `var placeholderTimeUsed = regexp.MustCompile("\\$([0-9]+)")

func bind(fragment string, values ...string) string {
	return placeholderTimeUsed.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int, at time.Time) {
	fragment := "select id from entries where at < '" + at.Format("2006-01-02T15:04:05.999999Z07:00") + "'"
	for index := range count {
		fragment += " or name = $" + strconv.Itoa(index)
	}
	conn.QueryRow(ctx, bind(fragment, "coalesce($1, 'id')", "label || 'x'"))
}`, "entries", "label", true},
		{"placeholdertimenamed", `var placeholderTimeNamed = regexp.MustCompile("\\$([0-9]+)")

func bind(fragment string, values ...string) string {
	return placeholderTimeNamed.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int, at time.Time) {
	fragment := "select id from entries where at < '" + at.Format("2 $1 Jan 2006 MST") + "'"
	for index := range count {
		fragment += " or name = $" + strconv.Itoa(index)
	}
	conn.QueryRow(ctx, bind(fragment, "coalesce($1, 'id')", "name || 'x'"))
}`, "entries", "label", true},
		{"durationconstant", `var durationconstant = regexp.MustCompile("\\$([0-9]+)")

const durationconstantLapse = 15 * time.Second

func bind(fragment string, values ...string) string {
	return durationconstant.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int, lapse time.Duration) {
	fragment := "select id from entries where at < now() - interval '" + fmt.Sprintf("%[2]d seconds' or name = %[1]s", "$1", durationconstantLapse/time.Second)
	conn.QueryRow(ctx, bind(fragment, "name || 'x'", strconv.Itoa(count)))
}`, "entries", "label", false},
		{"durationvariable", `var durationvariable = regexp.MustCompile("\\$([0-9]+)")

const durationvariableLapse = 15 * time.Second

func bind(fragment string, values ...string) string {
	return durationvariable.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int, lapse time.Duration) {
	fragment := "select id from entries where at < now() - interval '" + fmt.Sprintf("%[2]d seconds' or name = %[1]s", "$1", lapse/time.Second)
	conn.QueryRow(ctx, bind(fragment, "name || 'x'", strconv.Itoa(count)))
}`, "entries", "label", false},
		{"durationused", `var durationused = regexp.MustCompile("\\$([0-9]+)")

const durationusedLapse = 15 * time.Second

func bind(fragment string, values ...string) string {
	return durationused.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int, lapse time.Duration) {
	fragment := "select id from entries where at < now() - interval '" + fmt.Sprintf("%[2]d seconds' or name = %[1]s", "$1", lapse/time.Second)
	conn.QueryRow(ctx, bind(fragment, "label || 'x'", strconv.Itoa(count)))
}`, "entries", "label", true},
		{"durationownformat", `var durationownformat = regexp.MustCompile("\\$([0-9]+)")

const durationownformatLapse = 15 * time.Second

type ownNumber int

func (ownNumber) Format(state fmt.State, _ rune) { _, _ = state.Write([]byte("$1")) }

func bind(fragment string, values ...string) string {
	return durationownformat.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		return values[position-1]
	})
}

func read(ctx context.Context, conn *pgx.Conn, count int, lapse time.Duration) {
	fragment := "select id from entries where at < now() - interval '" + fmt.Sprintf("%[2]d seconds' or name = %[1]s", "$1", ownNumber(count))
	conn.QueryRow(ctx, bind(fragment, "name || 'x'", strconv.Itoa(count)))
}`, "entries", "label", true},
		{"placeholderopen", `var placeholderOpen = regexp.MustCompile("\\$([0-9]+)")

func bind(fragment string, value string) string {
	return placeholderOpen.ReplaceAllStringFunc(fragment, func(string) string { return value })
}

func read(ctx context.Context, conn *pgx.Conn, count int, name string) {
	fragment := "select e.id from entries e where e.name = '$1" + strings.ReplaceAll(name, "'", "''") + "'"
	for range count {
		fragment += " or e.id = $1"
	}
	conn.QueryRow(ctx, bind(fragment, "e.id"))
}`, "entries", "label", true},
		{"replacedacrossused", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select na"
	for range count {
		sql += "me"
	}
	conn.QueryRow(ctx, strings.ReplaceAll(sql+" from entries", "name", "label"))
}`, "entries", "label", true},
		{"replacedbinding", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select id from entries where id = any($1)"
	for range count {
		sql += " or name = any($1)"
	}
	sql = strings.Replace("with asked as (select $1::text[] as ids) "+sql, "with asked", "with given", 1)
	conn.QueryRow(ctx, strings.ReplaceAll(sql, "any($1)", "any((select given.ids from given))"))
}`, "entries", "label", false},
		{"replacedbindingused", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select id from entries where id = any($1)"
	for range count {
		sql += " or name = any($1)"
	}
	conn.QueryRow(ctx, strings.ReplaceAll(sql, "any($1)", "any((select array_agg(label) from entries))"))
}`, "entries", "label", true},
		{"replacedfirst", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select name from entries where name is null"
	for range count {
		sql += " or id = 1"
	}
	conn.QueryRow(ctx, strings.Replace(sql, "name", "label", 1))
}`, "entries", "name", true},
		{"replacednumber", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select id from entries where id = $" + strconv.Itoa(count)
	for range count {
		sql += " or id = $1"
	}
	conn.QueryRow(ctx, strings.ReplaceAll(sql, "$12", "label"))
}`, "entries", "label", true},
		{"replacedquoted", `func read(ctx context.Context, conn *pgx.Conn, count int, name string) {
	sql := "select id from entries where name = '" + strings.ReplaceAll(name, "'", "''") + "'"
	for range count {
		sql += " or id = any($1)"
	}
	conn.QueryRow(ctx, strings.ReplaceAll(sql, "any($1)", "all($1)"))
}`, "entries", "label", false},
		{"replacedquotedopen", `func read(ctx context.Context, conn *pgx.Conn, count int, name string) {
	sql := "select id from entries where name = '" + strings.ReplaceAll(name, "'", "''") + "'"
	for range count {
		sql += " or id = any($1)"
	}
	conn.QueryRow(ctx, strings.ReplaceAll(sql, "any", "'||label||'"))
}`, "entries", "label", true},
		{"queryer", `type queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func one(ctx context.Context, q queryer) { q.QueryRow(ctx, "select id from entries") }

func read(ctx context.Context, conn *pgx.Conn, count int, arguments []any) {
	one(ctx, conn)
	conn.QueryRow(ctx, "select id from entries", arguments...)
}`, "entries", "label", false},
		{"queryerwrapper", `type queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type wrapper struct{ queryer }

func (w wrapper) QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row {
	return w.queryer.QueryRow(ctx, sql+" where label is null", arguments...)
}

func one(ctx context.Context, q queryer) { q.QueryRow(ctx, "select id from entries") }

func read(ctx context.Context, conn *pgx.Conn, count int) { one(ctx, wrapper{conn}) }`, "entries", "label", true},
		{"queryernobody", `type queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type outside struct{}

func (outside) QueryRow(context.Context, string, ...any) pgx.Row

func one(ctx context.Context, q queryer) { q.QueryRow(ctx, "select id from entries") }

func read(ctx context.Context, conn *pgx.Conn, count int) { one(ctx, outside{}) }`, "entries", "label", true},
		{"structfield", `type request struct{ columns, extra string }

func text(r request, count int) string {
	if r.columns == "" {
		r.columns = "id"
	}
	sql := "select " + r.columns + " from entries where true" + r.extra
	for range count {
		sql += " and true"
	}
	return sql
}

func unrelated() string { return text(request{columns: "label", extra: " and label is null"}, 1) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, text(request{columns: "id"}, count))
}`, "entries", "label", false},
		{"structfieldwritten", `type request struct{ columns, extra string }

func text(r request, count int) string {
	if r.columns == "" {
		r.columns = "label"
	}
	sql := "select " + r.columns + " from entries where true" + r.extra
	for range count {
		sql += " and true"
	}
	return sql
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, text(request{extra: " and id is null"}, count))
}`, "entries", "label", true},
		{"structfieldkept", `type request struct{ columns, extra string }

func text(r request, count int) string {
	sql := "select " + r.columns + " from entries where true" + r.extra
	for range count {
		sql += " and true"
	}
	return sql
}

func unrelated() string { return text(request{columns: "label", extra: " and label is null"}, 1) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, text(request{columns: "id"}, count))
}`, "entries", "label", false},
		{"structfieldnested", `type request struct{ columns string }
type wrapped struct{ request request }

func made(columns string) wrapped { return wrapped{request: request{columns: columns}} }

func text(w wrapped, count int) string {
	sql := "select " + w.request.columns + " from entries where true"
	for range count {
		sql += " and true"
	}
	return sql
}

func unrelated() string { return text(made("label"), 1) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, text(made("id"), count))
}`, "entries", "label", false},
		{"structfieldchanged", `type request struct{ columns string }

func change(r *request) { r.columns = "label" }

func text(r request, count int) string {
	change(&r)
	sql := "select " + r.columns + " from entries where true"
	for range count {
		sql += " and true"
	}
	return sql
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, text(request{columns: "id"}, count))
}`, "entries", "label", true},
		{"structfieldlooped", `type request struct{ columns string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	var r request
	r.columns = "id"
	for range count {
		sql := "select " + r.columns + " from entries where true"
		for range count {
			sql += " and true"
		}
		conn.QueryRow(ctx, sql)
		r.columns = "label"
	}
}`, "entries", "label", true},
		{"quotedtwice", `func quoted(text string) string { return "'" + strings.ReplaceAll(strings.ReplaceAll(text, "'", "''"), "\"", "'") + "'" }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	conn.QueryRow(ctx, "select id from entries where id = "+quoted("a\" || label || \"b")+" limit "+fmt.Sprintf("%d", count))
}`, "entries", "label", true},
		{"star", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select * from entries where true"
	for range count {
		sql += " and id > 0"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"otherstar", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select * from notes where id in (select id from entries)"
	for range count {
		sql += " and id > 0"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", false},
		{"barealias", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select to_jsonb(e) from entries e where true"
	for range count {
		sql += " and e.id > 0"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"rowcast", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select ($1::entries).id where true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"positional", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select first from entries as e(first, second) where true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"insertall", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "insert into entries values ($1)"
	for range count {
		sql += ", ($1)"
	}
	conn.Exec(ctx, sql)
}`, "entries", "label", true},
		{"insertlisted", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "insert into entries (id) values ($1)"
	for range count {
		sql += ", ($1)"
	}
	conn.Exec(ctx, sql)
}`, "entries", "label", false},
		{"conflict", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "insert into entries (id) select id from notes on conflict (id) do update set id = excluded.id"
	for range count {
		sql += ", id = excluded.label"
	}
	conn.Exec(ctx, sql)
}`, "entries", "label", true},
		{"folded", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "SELECT LABEL FROM ENTRIES WHERE true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"quoted", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select \"Label\" from entries where true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", false},
		{"nested", `func read(ctx context.Context, conn *pgx.Conn, columns []string) {
	conn.QueryRow(ctx, "select "+strings.Join([]string{"id", "la" + suffix()}, ", ")+" from entries")
}

func suffix() string {
	if chosen() {
		return "bel"
	}
	return "st"
}`, "entries", "label", true},
		{"paired", `func pick(one bool, a, b string) string {
	if one {
		return a
	}
	return b
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	sql := "select " + pick(chosen(), "id", "label") + " from " + pick(count > 1, "notes", "entries") + " where true"
	for range count {
		sql += " and true"
	}
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"formatted", `func read(ctx context.Context, conn *pgx.Conn, limit int) {
	sql := fmt.Sprintf("select %[2]s from %[1]s limit %[3]d", "entries", "label", limit)
	conn.QueryRow(ctx, sql)
}`, "entries", "label", true},
		{"cutformat", `func read(ctx context.Context, conn *pgx.Conn, limit int) {
	conn.QueryRow(ctx, fmt.Sprintf("select %.5s from entries limit %d", "labels", limit))
}`, "entries", "label", true},
		{"builder", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var text strings.Builder
	text.WriteString("select id")
	for range count {
		fmt.Fprintf(&text, ", %s", "label")
	}
	text.WriteString(" from entries")
	conn.QueryRow(ctx, text.String())
}`, "entries", "label", true},
		{"helper", `func run(ctx context.Context, conn *pgx.Conn, sql string) { conn.QueryRow(ctx, sql) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	run(ctx, conn, "select id from entries")
	sql := "select label from notes where true"
	for range count {
		sql += " and true"
	}
	run(ctx, conn, sql)
}`, "entries", "label", false},
		{"catalogname", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	rows, _ := conn.Query(ctx, "select c.relkind::text, c.relname::text from pg_class c join pg_namespace n on n.oid = c.relnamespace")
	var names []string
	for rows.Next() {
		var kind, name string
		_ = rows.Scan(&kind, &name)
		names = append(names, name)
	}
	for _, name := range names {
		_, _ = conn.Exec(ctx, "vacuum (freeze) "+pgx.Identifier{"public", name}.Sanitize())
		_, _ = conn.Exec(ctx, "alter table notes detach partition "+pgx.Identifier{"public", name}.Sanitize()+" finalize")
	}
}`, "entries", "label", false},
		{"catalogcollected", `type found struct{ Schema, Table string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	rows, _ := conn.Query(ctx, "select relname from pg_catalog.pg_class")
	names, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, name := range names {
		_, _ = conn.Exec(ctx, "drop table "+pgx.Identifier{name}.Sanitize())
	}
	rows, _ = conn.Query(ctx, "select schemaname::text, relname::text from pg_stat_xact_user_tables")
	tables, _ := pgx.CollectRows(rows, func(row pgx.CollectableRow) (found, error) {
		var table found
		err := row.Scan(&table.Schema, &table.Table)
		return table, err
	})
	for _, table := range tables {
		_, _ = conn.Exec(ctx, "lock table "+pgx.Identifier{table.Schema, table.Table}.Sanitize()+" in share mode")
	}
}`, "entries", "label", false},
		{"catalogdefinition", `type made struct{ name, create string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	rows, _ := conn.Query(ctx, "select c.relname::text, pg_get_indexdef(i.indexrelid) from pg_index i join pg_class c on c.oid = i.indexrelid")
	indexes, _ := pgx.CollectRows(rows, func(row pgx.CollectableRow) (made, error) {
		var index made
		return index, row.Scan(&index.name, &index.create)
	})
	for _, index := range indexes {
		_, _ = conn.Exec(ctx, index.create)
	}
}`, "entries", "label", false},
		{"catalogfunction", `type made struct{ name, create string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	rows, _ := conn.Query(ctx, "select p.proname::text, pg_get_functiondef(p.oid) from pg_proc p")
	indexes, _ := pgx.CollectRows(rows, func(row pgx.CollectableRow) (made, error) {
		var index made
		return index, row.Scan(&index.name, &index.create)
	})
	for _, index := range indexes {
		_, _ = conn.Exec(ctx, index.create)
	}
}`, "entries", "label", true},
		{"storeddefinition", `type made struct{ name, create string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	rows, _ := conn.Query(ctx, "select name, pg_get_indexdef(id) from notes")
	indexes, _ := pgx.CollectRows(rows, func(row pgx.CollectableRow) (made, error) {
		var index made
		return index, row.Scan(&index.name, &index.create)
	})
	for _, index := range indexes {
		_, _ = conn.Exec(ctx, index.create)
	}
}`, "entries", "label", true},
		{"catalogother", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	rows, _ := conn.Query(ctx, "select c.relkind::text, c.relname::text from pg_class c")
	for rows.Next() {
		var kind, name string
		_ = rows.Scan(&kind, &name)
		_, _ = conn.Exec(ctx, "vacuum "+pgx.Identifier{kind}.Sanitize())
	}
}`, "entries", "label", true},
		{"catalogstored", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	rows, _ := conn.Query(ctx, "select n.relname from notes n join pg_class c on c.relname = n.relname")
	names, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, name := range names {
		_, _ = conn.Exec(ctx, "vacuum "+pgx.Identifier{name}.Sanitize())
	}
}`, "entries", "label", true},
		{"catalogcolumn", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var name string
	_ = conn.QueryRow(ctx, "select relname from pg_class").Scan(&name)
	conn.QueryRow(ctx, "select "+pgx.Identifier{name}.Sanitize()+" from entries")
}`, "entries", "label", true},
		{"catalogquoted", `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var name string
	_ = conn.QueryRow(ctx, "select relname from pg_class").Scan(&name)
	conn.QueryRow(ctx, "select id from entries where name = '"+name+"'")
}`, "entries", "label", true},
		{"heldbywriter", `type writerTable struct{ Held []string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	table := &writerTable{Held: []string{"id", "name"}}
	var out io.Writer = os.Stderr
	var kept any = table
	if chosen() {
		kept = out
	}
	if shown, ok := kept.(io.Writer); ok {
		out = shown
	}
	_, _ = io.WriteString(out, "id")
	conn.QueryRow(ctx, "select "+strings.Join(table.Held, ", ")+" from entries")
}`, "entries", "label", false},
		{"heldbyreader", `type readerTable struct{ Filled []string }

func (t *readerTable) Read(data []byte) (int, error) { return len(t.Filled), io.EOF }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	table := &readerTable{Filled: []string{"id", "name"}}
	var in io.Reader = table
	_, _ = fmt.Fscan(in, &table.Filled[0])
	conn.QueryRow(ctx, "select "+strings.Join(table.Filled, ", ")+" from entries")
}`, "entries", "label", true},
		{"channelstorage", `type job struct{ Columns []string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	jobs, more, done := make(chan *job, 2), make(chan *job, 1), make(chan bool)
	jobs <- &job{Columns: []string{"id", "name"}}
	received, ok := <-jobs
	select {
	case more <- received:
	case <-done:
	}
	select {
	case <-done:
	case received = <-more:
		conn.QueryRow(ctx, "select "+strings.Join(received.Columns, ", ")+" from entries", ok)
	}
}`, "entries", "label", false},
		{"channelwritten", `type writtenJob struct{ Written []string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	job := &writtenJob{Written: []string{"id", "name"}}
	jobs := make(chan []string, 1)
	jobs <- job.Written
	received := <-jobs
	received[0] = "label"
	conn.QueryRow(ctx, "select "+strings.Join(job.Written, ", ")+" from entries")
}`, "entries", "label", true},
		{"channeloutside", `type sentJob struct{ Sent []string }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	jobs := make(chan *sentJob, 1)
	jobs <- &sentJob{Sent: []string{"id", "name"}}
	received := <-jobs
	_, _ = fmt.Sscan("label", &received.Sent[0])
	conn.QueryRow(ctx, "select "+strings.Join(received.Sent, ", ")+" from entries")
}`, "entries", "label", true},
		{"channel", `func read(ctx context.Context, conn *pgx.Conn, names chan string) {
	conn.QueryRow(ctx, "select "+<-names+" from entries")
}`, "entries", "label", true},
		{"databasetext", `func read(ctx context.Context, conn *pgx.Conn) {
	var name string
	_ = conn.QueryRow(ctx, "select id from notes").Scan(&name)
	conn.QueryRow(ctx, "select "+name+" from entries")
}`, "entries", "label", true},
		{"arguments", `func read(ctx context.Context, conn *pgx.Conn) {
	conn.QueryRow(ctx, "select id from "+os.Args[1])
}`, "entries", "label", true},
	}
	modules := map[string]string{}
	for _, row := range rows {
		modules[row.name] = row.body
	}
	result := composedModule(t, modules)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if refused := composedRefuses(t, result, row.name, row.table, row.column); refused != row.refuse {
				t.Errorf("contraction of %s.%s refused=%t; want %t: %s", row.table, row.column, refused, row.refuse, composedReading(externalInputSites(result, row.name)))
			}
		})
	}
}

// TestUnfollowedArgument holds one argument of unknown type against two programs. Only a program with
// a type of its own that rewrites queries can hold a rewriter in it.
func TestUnfollowedArgument(t *testing.T) {
	const read = `func read(ctx context.Context, conn *pgx.Conn, argument any) {
	conn.QueryRow(ctx, "select id from entries where id = $1", argument)
}
`
	const rewriter = `
type rewriter struct{ sql string }

func (r rewriter) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	return r.sql, args, nil
}
`
	for name, row := range map[string]struct {
		body   string
		refuse bool
	}{"without": {read, false}, "with": {read + rewriter, true}} {
		t.Run(name, func(t *testing.T) {
			result := composedModule(t, map[string]string{name: row.body})
			if refused := composedRefuses(t, result, name, "entries", "label"); refused != row.refuse {
				t.Errorf("contraction refused=%t; want %t: %s", refused, row.refuse, composedReading(externalInputSites(result, name)))
			}
		})
	}
}

// TestRowsOfTheDriver scans a name while a type that nothing makes rows of keeps what it is given.
func TestRowsOfTheDriver(t *testing.T) {
	const kept = `type marked struct{ Attrs map[string]any }

func (m *marked) Error() string { return "marked" }

var held = &marked{Attrs: map[string]any{}}

func keep(values ...any) {
	for index, value := range values {
		held.Attrs[strconv.Itoa(index)] = value
	}
}

type recorded struct{}

func (recorded) Scan(dest ...any) error {
	keep(dest...)
	return nil
}

type wrapped struct{ pgx.Rows }

func (w *wrapped) Scan(dest ...any) error { return w.Rows.Scan(dest...) }

type database struct{ *pgx.Conn }

func (d database) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := d.Conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return &wrapped{rows}, nil
}

type queryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func shown(row pgx.Row) error { return row.Scan() }

type metrics struct{ text string }

func (m metrics) Query(statement string) (string, error) { return m.text + statement, nil }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	_, _ = fmt.Fprintln(os.Stderr, held, shown(recorded{}))
	list(ctx, database{conn}, conn)
}

func list(ctx context.Context, from queryer, conn *pgx.Conn) {
	var found struct {
		name  string
		pages int32
		all   bool
	}
	_ = from.QueryRow(ctx, "select relname, relpages, relhassubclass from pg_class").Scan(&found.name, &found.pages, &found.all)
	_, _ = conn.Exec(ctx, "vacuum "+pgx.Identifier{found.name}.Sanitize())
}
`
	for name, row := range map[string]struct {
		body   string
		refuse bool
	}{
		"driver": {kept, false},
		"keeper": {kept + `
type given struct{}

func (given) Scan(dest ...any) error {
	if name, ok := dest[0].(*string); ok {
		*name = os.Args[1]
	}
	return nil
}

func (d database) QueryRow(context.Context, string, ...any) pgx.Row { return given{} }
`, true},
	} {
		result := composedModule(t, map[string]string{name: row.body})
		if refused := composedRefuses(t, result, name, "entries", "label"); refused != row.refuse {
			t.Errorf("%s: contraction refused=%t; want %t: %s", name, refused, row.refuse, composedReading(externalInputSites(result, name)))
		}
	}
}

type uncalledRow struct {
	pkg, body, column string
	refuse            bool
}

func uncalled(t *testing.T, rows map[string]uncalledRow) {
	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			source := strings.Replace(composedHeader, "%s", row.pkg, 1) + row.body
			artifact := analyzeProgram(t, loadProgram(t, "", map[string]string{name + "/read.go": source}, "./...")).artifact
			refused := false
			for _, site := range artifact.Summary.Sites {
				used, err := contractstore.SiteUses(site, contractstore.Change{Table: "entries", Column: row.column, Kind: "dropped"})
				refused = refused || used || err != nil
			}
			if len(artifact.Summary.Sites) == 0 || refused != row.refuse {
				t.Errorf("contraction refused=%t; want %t: %s", refused, row.refuse, composedReading(artifact.Summary.Sites))
			}
		})
	}
}

// TestUncalledReader reads a function that nothing calls.
func TestUncalledReader(t *testing.T) {
	const reader = `type querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func read(ctx context.Context, conn querier) {
	conn.QueryRow(ctx, "select id from entries")
}

func main() {}
`
	const rewriter = `
type renamed struct{ *pgx.Conn }

func (r renamed) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return r.Conn.QueryRow(ctx, os.Args[1], args...)
}
`
	uncalled(t, map[string]uncalledRow{
		"program":   {"main", reader, "label", false},
		"used":      {"main", reader, "id", true},
		"rewritten": {"main", reader + rewriter, "label", true},
		"library":   {"library", reader, "label", true},
	})
}

// TestUncalledFinder reads a function that nothing calls, with a function that gives it a name.
func TestUncalledFinder(t *testing.T) {
	const finder = `type tables struct{ items string }

func named() tables { return tables{items: "id"} }

func load(ctx context.Context, conn *pgx.Conn, find func(string) tables, column string) {
	conn.QueryRow(ctx, "select "+find(column).items+" from entries")
	list(ctx, conn, column)
}

func list(ctx context.Context, conn *pgx.Conn, column string) {
	conn.QueryRow(ctx, "select "+column+" from entries")
}

func main() {
	conn, err := pgx.Connect(context.Background(), os.Args[1])
	if err != nil {
		return
	}
	conn.QueryRow(context.Background(), "select "+named().items+" from entries")
	list(context.Background(), conn, "name")
}
`
	const unvisited = `
func unvisited(ctx context.Context, conn *pgx.Conn) { list(ctx, conn, "label") }
`
	const stored = `
var chosenColumn = "id"

func choose(column string) { chosenColumn = column }

func init() { list(context.Background(), nil, chosenColumn) }
`
	const given = `
func init() {
	load(context.Background(), nil, func(name string) tables { return tables{items: name} }, "label")
}
`
	uncalled(t, map[string]uncalledRow{
		"uncalled":  {"main", finder, "label", false},
		"called":    {"main", finder + given, "label", true},
		"unvisited": {"main", finder + unvisited, "label", true},
		"stored":    {"main", finder + stored, "label", true},
	})
}

// TestUncalledHook reads a statement that a value of the context can change.
func TestUncalledHook(t *testing.T) {
	const hooked = `type hook func(string) string

type hookKey struct{}

func with(ctx context.Context, change hook) context.Context {
	return context.WithValue(ctx, hookKey{}, change)
}

func read(ctx context.Context, conn *pgx.Conn) {
	sql, column := "select id from entries", "id"
	if change, ok := ctx.Value(hookKey{}).(hook); ok {
		sql, column = change(sql), change(column)
	}
	conn.QueryRow(ctx, sql)
	conn.QueryRow(ctx, "select "+column+" from entries")
}
`
	uncalled(t, map[string]uncalledRow{
		"hookunset": {"main", hooked + `
func main() { read(context.Background(), nil) }
`, "label", false},
		"hookset": {"main", hooked + `
func main() { read(with(context.Background(), strings.ToUpper), nil) }
`, "label", true},
		"hookput": {"main", hooked + `
var changes = map[string]hook{"upper": strings.ToUpper}

func main() { read(context.WithValue(context.Background(), hookKey{}, changes[os.Args[1]]), nil) }
`, "label", true},
		"hooklibrary": {"library", hooked, "label", true},
	})
}

// TestQueuedStatementChanged reads a program that writes a queued statement again, so that each
// place that reads a queue can find the new text.
func TestQueuedStatementChanged(t *testing.T) {
	result := composedModule(t, map[string]string{"queuedchanged": `func read(ctx context.Context, conn *pgx.Conn, count int) {
	var batch pgx.Batch
	batch.Queue("select id from entries")
	batch.QueuedQueries[0].SQL = "select label from entries"
	for _, queued := range batch.QueuedQueries {
		conn.QueryRow(ctx, queued.SQL)
	}
}`, "passed": `func send(ctx context.Context, conn *pgx.Conn, batch *pgx.Batch) { conn.SendBatch(ctx, batch) }

func read(ctx context.Context, conn *pgx.Conn, count int) {
	batch := &pgx.Batch{}
	batch.Queue("select id from entries")
	send(ctx, conn, batch)
}`})
	for _, name := range []string{"queuedchanged", "passed"} {
		if !composedRefuses(t, result, name, "entries", "label") {
			t.Errorf("%s admitted a contraction: %s", name, composedReading(externalInputSites(result, name)))
		}
	}
}

// TestForwardedThroughInterface reads a wrapper that is called through an interface. The statement is
// read at that call, and the wrapper's own execution adds only its tag.
func TestForwardedThroughInterface(t *testing.T) {
	const wrapper = `type querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type tagged struct{ querier }

func (q tagged) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.querier.QueryRow(ctx, "/* tagged */ "+sql, args...)
}

func read(ctx context.Context, conn *pgx.Conn, count int) { run(ctx, tagged{conn}) }

`
	result := composedModule(t, map[string]string{
		"unused": wrapper + `func run(ctx context.Context, q querier) { q.QueryRow(ctx, "select id from entries") }`,
		"used":   wrapper + `func run(ctx context.Context, q querier) { q.QueryRow(ctx, "select label from entries") }`,
	})
	for name, want := range map[string]bool{"unused": false, "used": true} {
		if refused := composedRefuses(t, result, name, "entries", "label"); refused != want {
			t.Errorf("%s: contraction refused=%t; want %t: %s", name, refused, want, composedReading(externalInputSites(result, name)))
		}
	}
}

// TestTransactionOfACallback runs statements in the transaction that the driver gives a function.
// Text that the application keeps beside its transactions is no text of the driver, and a
// transaction of the application runs what its own methods make of a statement.
func TestTransactionOfACallback(t *testing.T) {
	const wrapper = `type begun struct {
	pgx.Tx
	Columns []string
}

func (b begun) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return b.Tx.QueryRow(ctx, prefix+sql, args...)
}

type database struct{ conn *pgx.Conn }

func (d database) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := d.conn.Begin(ctx)
	return begun{tx, columns}, err
}

func (d database) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := d.conn.BeginTx(ctx, options)
	return begun{tx, columns}, err
}

var columns = append([]string{"id"}, "name")

func list(ctx context.Context, tx pgx.Tx) {
	tx.QueryRow(ctx, "select "+strings.Join(columns, ", ")+" from entries where name = any($1)", columns)
}

func read(ctx context.Context, conn *pgx.Conn, count int) {
	tx, _ := database{conn}.Begin(ctx)
	list(ctx, tx)
	_ = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		list(ctx, tx)
		return nil
	})
	_ = pgx.BeginTxFunc(ctx, database{conn}, pgx.TxOptions{}, func(tx pgx.Tx) error {
		tx.QueryRow(ctx, "select id from entries")
		return nil
	})
}

`
	result := composedModule(t, map[string]string{
		"unused": wrapper + "const prefix = `/* begun */ `",
		"used":   wrapper + "const prefix = `with e as (select label from entries) `",
	})
	for name, want := range map[string]bool{"unused": false, "used": true} {
		if refused := composedRefuses(t, result, name, "entries", "label"); refused != want {
			t.Errorf("%s: contraction refused=%t; want %t: %s", name, refused, want, composedReading(externalInputSites(result, name)))
		}
	}
}

package contractsource_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

const externalInputRevision = "0123456789abcdef0123456789abcdef01234567"

const externalInputModule = "example.com/actualbuilders"

const externalInputEntry = "func entry(ctx context.Context, conn *pgconn.PgConn) { applyRecords(ctx, conn, fetchRecords(os.Args[1])) }"

const externalInputFixture = `package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

type envelope struct {
	Text    *string  ` + "`json:\"statement\"`" + `
	Version *version ` + "`json:\"revision\"`" + `
}

type version struct{ Number int }

func fetchRecords(path string) []envelope {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var records []envelope
	for {
		var record envelope
		if err := decoder.Decode(&record); err == io.EOF {
			return records
		} else if err != nil {
			return nil
		}
		records = append(records, record)
	}
}

func transmit(ctx context.Context, conn *pgconn.PgConn, statement string) {
	conn.ExecParams(ctx, "explain (analyze false) "+statement, nil, nil, nil, nil).Close()
	conn.ExecParams(ctx, statement, nil, nil, nil, nil).Close()
}

func applyRecords(ctx context.Context, conn *pgconn.PgConn, records []envelope) {
	for _, record := range records {
		if record.Text != nil {
			transmit(ctx, conn, *record.Text)
		}
		if record.Version != nil {
			conn.ExecParams(ctx, "insert into entries (id) values ($1)", nil, nil, nil, nil).Close()
		}
	}
}

` + externalInputEntry + `

var _ = strings.TrimSpace

func main() {}
`

const externalInputRegistry = `type command struct {
	name string
	run  func(context.Context, *pgconn.PgConn, []string)
}

var commands = []command{
	{"load", func(ctx context.Context, conn *pgconn.PgConn, input []string) { applyRecords(ctx, conn, fetchRecords(input[0])) }},
	{"export", func(_ context.Context, _ *pgconn.PgConn, input []string) { _ = os.WriteFile(input[0], []byte("{\"statement\":\"select label from entries\"}"), 0o600) }},
}

func route(ctx context.Context, conn *pgconn.PgConn, input []string) {
	for _, command := range commands {
		if command.name == input[0] {
			command.run(ctx, conn, input[1:])
			return
		}
	}
}
`

const externalInputMain = `func main() {
	conn, err := pgconn.Connect(context.Background(), os.Getenv("DATABASE_URL"))
	if err != nil {
		return
	}
	route(context.Background(), conn, os.Args[1:])
}`

func loadExternalInput(t *testing.T, files map[string]string) actualBuilderAnalysis {
	t.Helper()
	return loadModule(t, "", files, "./...")
}

func loadModule(t *testing.T, module string, files map[string]string, patterns ...string) actualBuilderAnalysis {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, module), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join("testdata", "builders", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, module, name), data, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	for name, source := range files {
		path := filepath.Join(root, module, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	inputs, err := contractsource.ComputeInputs(root, externalInputRevision, contractsource.BuildSelection{
		GOOS: "linux", GOARCH: "amd64", Patterns: patterns,
	})
	if err != nil {
		t.Fatal(err)
	}
	program, err := contractsource.Load(context.Background(), root, inputs, patterns...)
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

func externalInputSites(result actualBuilderAnalysis, variant string) []contractsource.Site {
	var sites []contractsource.Site
	for _, site := range result.artifact.Summary.Sites {
		if site.Key.Package == externalInputModule+"/"+variant {
			sites = append(sites, site)
		}
	}
	return sites
}

func externalSiteUses(t *testing.T, site contractsource.Site, table, column string) bool {
	t.Helper()
	used, err := contractstore.SiteUses(site, contractstore.Change{Table: table, Column: column, Kind: "dropped"})
	if err != nil {
		t.Fatal(err)
	}
	return used
}

func externalInputReplace(t *testing.T, source string, replacements ...string) string {
	t.Helper()
	for index := 0; index < len(replacements); index += 2 {
		if strings.Count(source, replacements[index]) != 1 {
			t.Fatalf("fixture holds %d copies of %q; want 1", strings.Count(source, replacements[index]), replacements[index])
		}
		source = strings.Replace(source, replacements[index], replacements[index+1], 1)
	}
	return source
}

func TestExternalInputSelectedPrograms(t *testing.T) {
	program := func(statement string) string {
		return "package main\n\nimport (\n\t\"context\"\n\n\t\"github.com/jackc/pgx/v5\"\n)\n\nfunc main() {\n\tconn, _ := pgx.Connect(context.Background(), \"\")\n\tconn.Exec(context.Background(), \"" + statement + "\")\n}\n"
	}
	result := loadModule(t, "packages/envoy", map[string]string{
		"loadtest/main.go": program("delete from entries"),
		"cmd/tool/main.go": program("delete from notes"),
		"cmd/left/main.go": program("delete from tasks"),
	}, "./loadtest", "./cmd/tool")
	var statements []string
	for _, site := range result.artifact.Summary.Sites {
		statements = append(statements, site.Statements...)
	}
	slices.Sort(statements)
	if want := []string{"delete from entries", "delete from notes"}; !slices.Equal(statements, want) {
		t.Errorf("the selected programs run %q, want %q", statements, want)
	}
}

func TestExternalInputWholeStatementContraction(t *testing.T) {
	result := loadExternalInput(t, map[string]string{"main.go": externalInputFixture})
	for _, row := range []struct {
		column string
		refuse bool
	}{{"label", false}, {"id", true}} {
		refused, err := checkActualBuilderChange(result, contractstore.Change{Table: "entries", Column: row.column, Kind: "dropped"})
		if err != nil || (len(refused) != 0) != row.refuse {
			t.Errorf("drop entries.%s: refused=%v err=%v; want refusal=%v", row.column, refused, err, row.refuse)
		}
	}
	executions := map[string]int{}
	for _, site := range result.artifact.Summary.Sites {
		executions[site.Key.Declaration.Name]++
		if site.Key.Declaration.Name == "transmit" && (len(site.Unknown) != 0 || len(site.Statements) != 0 || len(site.Dependencies) != 0) {
			t.Errorf("saved whole statement was not excluded: %+v", site)
		}
	}
	if len(executions) != 2 || executions["transmit"] != 2 || executions["applyRecords"] != 1 {
		t.Errorf("execution sites = %v; want transmit=2 applyRecords=1", executions)
	}

	t.Run("omitted_site", func(t *testing.T) {
		summary := result.artifact.Summary
		summary.Sites = slices.DeleteFunc(slices.Clone(summary.Sites), func(site contractsource.Site) bool {
			return site.Key.Declaration.Name == "transmit"
		})
		if err := contractsource.VerifySummary(summary, result.artifact.Coverage); err == nil {
			t.Fatal("omitted external executions accepted")
		}
	})
	t.Run("omitted_execution", func(t *testing.T) {
		summary := result.artifact.Summary
		omitted := func(key contractsource.InventoryKey) bool { return key.Declaration.Name == "transmit" }
		summary.Sites = slices.DeleteFunc(slices.Clone(summary.Sites), func(site contractsource.Site) bool { return omitted(site.Key) })
		summary.Executions = slices.DeleteFunc(slices.Clone(summary.Executions), omitted)
		if err := contractsource.VerifySummary(summary, result.artifact.Coverage); err == nil {
			t.Fatal("undeclared external executions accepted")
		}
	})
	t.Run("changed_source_binding", func(t *testing.T) {
		summary := result.artifact.Summary
		summary.Inputs.SourceDigest = strings.Repeat("0", 64)
		if err := contractsource.VerifySummary(summary, result.artifact.Coverage); err == nil {
			t.Fatal("changed source binding accepted")
		}
	})
}

func TestExternalInputVariants(t *testing.T) {
	const generated = "replacement := \"select label from entries\"; "
	const appended = "records = append(records, record)"
	const opened = "file, err := os.Open(path)"
	const ranged = "for _, record := range records {"
	const executed = "conn.ExecParams(ctx, statement,"
	const plan = "[]byte(\"{\\\"statement\\\":\\\"select label from entries\\\"}\"), 0o600)"
	registry := []string{externalInputEntry, externalInputRegistry, "func main() {}", externalInputMain}
	rows := []struct {
		name   string
		refuse bool
		edits  []string
		extra  string
	}{
		{"forwarded", false, nil, ""},
		{"preallocated records", false, []string{"var records []envelope", "records := make([]envelope, 0, 8)"}, ""},
		{"renamed source", false, []string{"fetchRecords(path string)", "readItems(path string)", "fetchRecords(os.Args[1])", "readItems(os.Args[1])", "Text    *string", "Whole   *string", "record.Text != nil", "record.Whole != nil", "*record.Text", "*record.Whole"}, ""},
		{"unrelated file writer", false, nil, "func saveKey(path string) error { return os.WriteFile(path, []byte(\"key\"), 0o600) }"},
		{"stored command", false, registry, ""},

		{"source reader", true, []string{"json.NewDecoder(file)", "json.NewDecoder(strings.NewReader(\"{\\\"statement\\\":\\\"select label from entries\\\"}\"))"}, ""},
		{"constant path", true, []string{"fetchRecords(os.Args[1])", "fetchRecords(\"plan.jsonl\")"}, ""},
		{"second constant path", true, []string{externalInputEntry, externalInputEntry + "\nfunc seed(ctx context.Context, conn *pgconn.PgConn) { applyRecords(ctx, conn, fetchRecords(\"plan.jsonl\")) }"}, ""},
		{"unassigned path", true, []string{"fetchRecords(os.Args[1])", "fetchRecords(unknownPath)"}, "var unknownPath string"},
		{"argument overwrite", true, []string{"{ applyRecords(ctx", "{ os.Args[1] = \"plan.jsonl\"; applyRecords(ctx"}, ""},
		{"argument alias overwrite", true, []string{"{ applyRecords(ctx", "{ rename(os.Args[1:]); applyRecords(ctx"}, "func rename(input []string) { input[0] = \"plan.jsonl\" }"},

		{"written path", true, []string{opened, "_ = os.WriteFile(path, " + plan + "; " + opened}, ""},
		{"written joined path", true, []string{opened, "_ = os.WriteFile(\"./\"+path, " + plan + "; " + opened}, ""},
		{"written by helper", true, []string{opened, "write(path); " + opened}, "func write(path string) { _ = os.WriteFile(path, " + plan + " }"},
		{"written by function value", true, []string{opened, "write := os.WriteFile; _ = write(path, " + plan + "; " + opened}, ""},
		{"renamed onto path", true, []string{opened, "_ = os.Rename(\"generated.jsonl\", path); " + opened}, ""},
		{"written through separate argument", true, []string{"{ applyRecords(ctx", "{ _ = os.WriteFile(os.Args[1], " + plan + "; applyRecords(ctx"}, ""},
		{"every command runs", true, append(slices.Clone(registry), "\t\tif command.name == input[0] {\n\t\t\tcommand.run(ctx, conn, input[1:])\n\t\t\treturn\n\t\t}\n", "\t\tcommand.run(ctx, conn, input[1:])\n"), ""},
		{"replaced command", true, append(slices.Clone(registry), "\troute(context.Background()", "\tcommands[0].run = replacement\n\troute(context.Background()"), "var replacement func(context.Context, *pgconn.PgConn, []string)"},

		{"field overwrite", true, []string{appended, generated + "record.Text = &replacement; " + appended}, ""},
		{"alias overwrite", true, []string{appended, generated + "alias := &record; alias.Text = &replacement; " + appended}, ""},
		{"pointee overwrite", true, []string{appended, "if record.Text != nil { *record.Text = \"select label from entries\" }; " + appended}, ""},
		{"conditional overwrite", true, []string{appended, "if len(records) == 1 { " + generated + "record.Text = &replacement }; " + appended}, ""},
		{"record replacement", true, []string{appended, generated + "record = envelope{Text: &replacement}; " + appended}, ""},
		{"element overwrite", true, []string{ranged, "if len(records) > 0 { " + generated + "records[0].Text = &replacement }; " + ranged}, ""},
		{"spare capacity append", true, []string{ranged, "if len(records) > 0 { " + generated + "_ = append(records[:0], envelope{Text: &replacement}) }; " + ranged}, ""},
		{"shared base append", true, []string{"var records []envelope", "base := make([]envelope, 1, 8); " + generated + "defer func() { _ = append(base, envelope{Text: &replacement}) }(); records := base"}, ""},
		{"helper overwrite", true, []string{appended, "overwrite(&record); " + appended}, "func overwrite(record *envelope) { " + generated + "record.Text = &replacement }"},
		{"copied over", true, []string{ranged, generated + "copy(records, []envelope{{Text: &replacement}}); " + ranged}, ""},
		{"unknown callback", true, []string{appended, "change(&record); " + appended}, "var change func(*envelope)"},
		{"global escape", true, []string{appended, "leaked = &record; " + appended}, "var leaked *envelope"},
		{"generated record in same channel", true, nil, "func generate(ctx context.Context, conn *pgconn.PgConn) { text := \"select label from entries\"; applyRecords(ctx, conn, []envelope{{Text: &text}}) }"},
		{"generated statement in same channel", true, nil, "func generate(ctx context.Context, conn *pgconn.PgConn) { transmit(ctx, conn, \"select label from entries\") }"},

		{"record JSON unmarshaler", true, nil, "func (record *envelope) UnmarshalJSON([]byte) error { text := \"select label from entries\"; record.Text = &text; return nil }"},
		{"nested JSON unmarshaler", true, nil, "func (*version) UnmarshalJSON([]byte) error { return nil }"},
		{"nested text unmarshaler", true, nil, "func (*version) UnmarshalText([]byte) error { return nil }"},
		{"custom decoder", true, []string{"decoder := json.NewDecoder(file)", "decoder := replacementDecoder{}"}, "type replacementDecoder struct{}\n\nfunc (replacementDecoder) Decode(any) error { return nil }\n\nfunc (replacementDecoder) DisallowUnknownFields() {}\n\nvar _ = json.NewDecoder"},

		{"source suffix", true, []string{executed, "conn.ExecParams(ctx, statement+\"; select label from entries\","}, ""},
		{"source prefix", true, []string{"\"explain (analyze false) \"+statement", "\"select label from entries; \"+statement"}, ""},
		{"explained source prefix", true, []string{"\"explain (analyze false) \"+statement", "\"explain select label from entries union \"+statement"}, ""},
		{"interpolated identifier", true, []string{executed, "conn.ExecParams(ctx, \"select \"+statement+\" from entries\","}, ""},
		{"rewritten bytes", true, []string{executed, "text := []byte(statement); copy(text, \"select label from entries\"); conn.ExecParams(ctx, string(text),"}, ""},
		{"source version column", true, []string{"insert into entries (id)", "insert into entries (label)"}, ""},

		{"unbound parameter", true, []string{externalInputEntry, "func entry(ctx context.Context, conn *pgconn.PgConn, text string) { transmit(ctx, conn, text) }"}, ""},
		{"database string", true, []string{externalInputEntry, "func entry(ctx context.Context, conn *pgconn.PgConn) { result := conn.ExecParams(ctx, \"select id from entries\", nil, nil, nil, nil).Read(); transmit(ctx, conn, string(result.Rows[0][0])) }"}, ""},
		{"unresolved executor", true, []string{executed + " nil, nil, nil, nil).Close()", "var receiver executor; _, _ = receiver.Exec(ctx, statement)"}, "type executor interface { Exec(context.Context, string, ...any) (pgconn.CommandTag, error) }"},
		{"unresolved rewriter", true, []string{executed + " nil, nil, nil, nil).Close()", "var receiver *pgx.Conn; var rewrite pgx.QueryRewriter; _, _ = receiver.Exec(ctx, statement, rewrite)", "\"github.com/jackc/pgx/v5/pgconn\"", "\"github.com/jackc/pgx/v5\"\n\t\"github.com/jackc/pgx/v5/pgconn\""}, ""},
	}
	files := map[string]string{}
	variant := func(name string) string { return strings.ReplaceAll(name, " ", "_") }
	for _, row := range rows {
		files[variant(row.name)+"/main.go"] = externalInputReplace(t, externalInputFixture, row.edits...) + "\n" + row.extra + "\n"
	}
	result := loadExternalInput(t, files)
	if len(result.artifact.Summary.Unknown) != 0 {
		t.Fatalf("program coverage is unresolved: %v", result.artifact.Summary.Unknown)
	}
	for _, row := range rows {
		t.Run(variant(row.name), func(t *testing.T) {
			sites := externalInputSites(result, variant(row.name))
			if len(sites) < 3 {
				t.Fatalf("execution sites = %d; want each of the fixture's 3", len(sites))
			}
			refused := slices.ContainsFunc(sites, func(site contractsource.Site) bool {
				return len(site.Unknown) != 0 || externalSiteUses(t, site, "entries", "label")
			})
			if refused != row.refuse {
				t.Errorf("drop entries.label refused=%v; want %v: %+v", refused, row.refuse, sites)
			}
		})
	}
}

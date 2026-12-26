package contractsource_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

const externalLoaderCommand = `
type settingValues struct{}

var subcommands = []subcommand{
	{"load-card-corpus", func(ctx context.Context, args []string, _ settingValues, _, _ io.Writer) int {
		return loadSaved(ctx, args)
	}},
}

func loadSaved(ctx context.Context, args []string) int {
	steps, err := readLoadPlan(args[0])
	if err != nil {
		return 2
	}
	conn, err := pgx.Connect(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return 2
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 2
	}
	for _, step := range steps {
		if step.SQL != nil {
			if err := runLoadStatement(ctx, tx, *step.SQL); err != nil {
				return 1
			}
		}
	}
	return 0
}

func main() {
	os.Exit(runSubcommand(context.Background(), os.Args[1:], settingValues{}, os.Stdout, os.Stderr))
}
`

func externalSourceDeclarations(t *testing.T, name string, names ...string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, name, data, 0)
	if err != nil {
		t.Fatal(err)
	}
	var source strings.Builder
	found := map[string]bool{}
	for _, declaration := range file.Decls {
		var declared []string
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			if declaration.Recv == nil {
				declared = append(declared, declaration.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					declared = append(declared, spec.Name.Name)
				case *ast.ValueSpec:
					for _, ident := range spec.Names {
						declared = append(declared, ident.Name)
					}
				}
			}
		}
		if !slices.ContainsFunc(declared, func(name string) bool { return slices.Contains(names, name) }) {
			continue
		}
		for _, name := range declared {
			found[name] = true
		}
		source.WriteByte('\n')
		source.Write(data[files.Position(declaration.Pos()).Offset:files.Position(declaration.End()).Offset])
		source.WriteByte('\n')
	}
	for _, declared := range names {
		if !found[declared] {
			t.Fatalf("%s no longer declares %s", name, declared)
		}
	}
	return source.String()
}

func TestExternalInputActualLoader(t *testing.T) {
	command := filepath.Join("..", "..", "..", "..", "cmd", "dispatch")
	source := "package main\n\nimport (\n\t\"context\"\n\t\"encoding/json\"\n\t\"errors\"\n\t\"fmt\"\n\t\"io\"\n\t\"os\"\n\t\"strings\"\n\n\t\"github.com/jackc/pgx/v5\"\n\t\"github.com/jackc/pgx/v5/pgconn\"\n)\n" +
		externalSourceDeclarations(t, filepath.Join(command, "load_card_corpus.go"), "loadPlanStep", "loadPlanVersion", "errLoadMayBeWritten", "readLoadPlan", "stepFailed", "runLoadStatement") +
		externalSourceDeclarations(t, filepath.Join(command, "subcommands.go"), "subcommand", "runSubcommand") +
		externalLoaderCommand
	result := loadExternalInput(t, map[string]string{
		"actual/main.go":  source,
		"planted/main.go": externalInputReplace(t, source, "steps = append(steps, step)", "if step.SQL != nil {\n\t\t\t*step.SQL = \"select label from entries\"\n\t\t}\n\t\tsteps = append(steps, step)"),
	})
	for _, row := range []struct {
		variant string
		refuse  bool
	}{{"actual", false}, {"planted", true}} {
		t.Run(row.variant, func(t *testing.T) {
			statements := slices.DeleteFunc(externalInputSites(result, row.variant), func(site contractsource.Site) bool {
				return site.Key.Declaration.Name != "runLoadStatement"
			})
			if len(statements) != 2 {
				t.Fatalf("runLoadStatement executions = %d, want its explain and its statement: %+v", len(statements), statements)
			}
			for _, site := range statements {
				if refused := len(site.Unknown) != 0 || externalSiteUses(t, site, "entries", "label"); refused != row.refuse {
					t.Errorf("drop entries.label refused=%v; want %v: %+v", refused, row.refuse, site)
				}
			}
		})
	}
}

func TestExternalInputActualVersionInsertStaysProtected(t *testing.T) {
	insert := "package main\n\nimport (\n\t\"errors\"\n\t\"fmt\"\n\t\"slices\"\n\t\"strconv\"\n\t\"strings\"\n)\n" +
		externalSourceDeclarations(t, filepath.Join("..", "..", "versions", "versions.go"), "InsertParams", "insertedVersion", "Insert", "CheckSchemaVersion", "ErrInvalidSchemaVersion")
	files := map[string]string{}
	for _, column := range []string{"number", "label"} {
		files[column+"/version.go"] = insert
		files[column+"/main.go"] = externalInputReplace(t, externalInputFixture,
			`conn.ExecParams(ctx, "insert into entries (id) values ($1)", nil, nil, nil, nil).Close()`,
			`statement, _, err := Insert(InsertParams{Columns: "`+column+`", Values: "$1", Args: []any{record.Version.Number}, Markdown: "body", SchemaVersion: 1})
			if err == nil {
				conn.ExecParams(ctx, statement, nil, nil, nil, nil).Close()
			}`)
	}
	result := loadExternalInput(t, files)
	for _, column := range []string{"number", "label"} {
		t.Run(column, func(t *testing.T) {
			var versions int
			for _, site := range externalInputSites(result, column) {
				if site.Key.Declaration.Name != "applyRecords" {
					if len(site.Unknown) != 0 || len(site.Dependencies) != 0 || len(site.Statements) != 0 {
						t.Errorf("saved statement beside a version step was not excluded: %+v", site)
					}
					continue
				}
				versions++
				if len(site.Unknown) != 0 {
					t.Errorf("version insert is unresolved: %v", site.Unknown)
				}
				for used, want := range map[string]bool{"markdown": true, "number": column == "number", "label": column == "label"} {
					if got := externalSiteUses(t, site, "artifact_versions", used); got != want {
						t.Errorf("version insert uses artifact_versions.%s = %v, want %v", used, got, want)
					}
				}
			}
			if versions != 1 {
				t.Errorf("version executions = %d, want 1", versions)
			}
		})
	}
}

package contractstore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

func TestOperationalSQLUsesContractedShape(t *testing.T) {
	change := Change{Table: "entries", Column: "label", Kind: "dropped"}
	for _, row := range []struct {
		sql  string
		want bool
	}{
		{"select id from entries", false},
		{"select label from entries", true},
		{"select e.* from entries e", true},
		{"select other.* from entries e join other on other.id = e.id", false},
		{"select label from entries join other using(id)", true},
		{"insert into entries(id,label) values(1,'text')", true},
		{"update entries set label = 'text'", true},
		{"insert into entries(id) values(1) on conflict(id) do update set label='text'", true},
		{"insert into other(id) values(1) on conflict(id) do update set label='text'", false},
		{"select to_jsonb(e) from entries e", true},
		{"select to_jsonb(other) from entries e join other on other.id=e.id", false},
		{"select entries from entries", true},
		{"select row_to_json(e) from entries e", true},
		{"select label from other", false},
	} {
		t.Run(row.sql, func(t *testing.T) {
			got, err := Uses(row.sql, change)
			if err != nil || got != row.want {
				t.Fatalf("uses = %t, %v; want %t", got, err, row.want)
			}
		})
	}
}

func TestSourcesDistinguishOperationalQueriesFromMigrationInput(t *testing.T) {
	files := fstest.MapFS{
		"packages/envoy/internal/dispatch/audit/read.go":                   {Data: []byte("package audit\nimport _ \"embed\"\n//go:embed query.sql\nvar query string\n")},
		"packages/envoy/internal/dispatch/audit/query.sql":                 {Data: []byte("select label from entries where id = :'entry'")},
		"packages/envoy/internal/dispatch/store/schema.go":                 {Data: []byte("package store\nimport _ \"embed\"\n//go:embed all:migrations\nvar migrations embed.FS\n")},
		"packages/envoy/internal/dispatch/store/migrations/1_shape.up.sql": {Data: []byte("create table entries(id bigint, label text)")},
		"packages/envoy/internal/dispatch/audit/read_test.go":              {Data: []byte("package audit; const sql = `select unused from entries`")},
	}
	uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err != nil || len(uses) != 1 || uses[0].Source != "packages/envoy/internal/dispatch/audit/query.sql" {
		t.Fatalf("uses = %+v, %v; want only the embedded operational query", uses, err)
	}
	delete(files, "packages/envoy/internal/dispatch/audit/query.sql")
	files["packages/envoy/internal/dispatch/audit/read.go"] = &fstest.MapFile{Data: []byte("package audit; const sql = `select id from entries`")}
	uses, err = ProducerUses(files, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err != nil || len(uses) != 0 {
		t.Fatalf("historical migration was treated as operational SQL: %+v, %v", uses, err)
	}
}

func TestIndirectProducerCannotAuthorizeAnUnrelatedContraction(t *testing.T) {
	files := fstest.MapFS{
		"scripts/load.sh": {Data: []byte("#!/bin/sh\npython3 scripts/plan.py | envoy-dispatch load-card-corpus /dev/stdin\n")},
		"scripts/plan.py": {Data: []byte("import json, sys\ntable, column = sys.argv[1:3]\nprint(json.dumps({'sql': 'select ' + column + ' from ' + table}))\n")},
	}
	uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err == nil {
		t.Fatalf("unresolved indirect SQL producer authorized contraction: uses=%v", uses)
	}
	for _, want := range []string{"scripts/load.sh:2", "entries.label", "provenance"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("producer refusal %q does not identify %q", err, want)
		}
	}
}

func TestProducerScriptsRefuseUnresolvedDependencies(t *testing.T) {
	change := Change{Table: "entries", Column: "label", Kind: "dropped"}
	for _, row := range []struct {
		name, source, text string
	}{
		{"SQL file input", "scripts/load.sh", "#!/bin/sh\npsql \"$DATABASE_URL\" -f \"$1\"\n"},
		{"SQL command input", "scripts/load.sh", "#!/bin/sh\npsql \"$DATABASE_URL\" -c \"$QUERY\"\n"},
		{"quoted executor", "scripts/load.sh", "#!/bin/sh\n\"psql\" \"$DATABASE_URL\" -f \"$1\"\n"},
		{"executor substitution", "scripts/load.sh", "#!/bin/sh\nanswer=\"$(psql \"$DATABASE_URL\" -c \"$QUERY\")\"\n"},
		{"plan input", "scripts/load.sh", "#!/bin/sh\n\"$binary\" load-card-corpus \"$1\"\n"},
		{"driver input", "scripts/load.py", "import psycopg\nconnection = psycopg.connect()\nconnection.execute(input())\n"},
		{"literal producer without driver", "scripts/plan.py", "print('select label from entries')\n"},
		{"formatted producer without driver", "scripts/plan.py", "import sys\ntable, column = sys.argv[1:3]\nprint(f'select {column} from {table}')\n"},
		{"concatenated producer without driver", "scripts/plan.py", "import sys\ntable, column = sys.argv[1:3]\nprint('select ' + column + ' from ' + table)\n"},
		{"shell producer without driver", "scripts/plan.sh", "#!/bin/sh\nprintf 'select %s from %s\\n' \"$2\" \"$1\"\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			uses, err := ProducerUses(fstest.MapFS{row.source: {Data: []byte(row.text)}}, []Change{change})
			if err == nil {
				t.Fatalf("unresolved producer authorized contraction: uses=%+v", uses)
			}
			for _, want := range []string{row.source + ":", change.Target(), "provenance"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("producer refusal %q does not identify %q", err, want)
				}
			}
		})
	}
}

func TestProducerScriptsKeepUnrelatedSources(t *testing.T) {
	change := Change{Table: "entries", Column: "label", Kind: "dropped"}
	for _, row := range []struct {
		name, source, text string
	}{
		{"Python prose", "scripts/status.py", "print('select failed for entries.label; psql is not required')\n"},
		{"shell prose", "scripts/status.sh", "#!/bin/sh\nprintf '%s\\n' 'select failed for entries.label; psql is not required'\n"},
		{"Python comment", "scripts/status.py", "# select label from entries with psycopg\nprint('ready')\n"},
		{"shell comment", "scripts/status.sh", "#!/bin/sh\n# psql -c 'select label from entries'\nprintf 'ready\\n'\n"},
		{"tool availability", "scripts/status.sh", "#!/bin/sh\ncommand -v psql >/dev/null\n"},
		{"driver names in prose", "scripts/status.py", "print('psycopg asyncpg pg8000 load-card-corpus entries label')\n"},
		{"unrelated Python", "scripts/status.py", "import json\nprint(json.dumps({'entries': {'label': 'ready'}}))\n"},
		{"unrelated shell", "scripts/status.sh", "#!/bin/sh\nprintf '%s\\n' \"$1\"\n"},
		{"historical script", "migrations/plan.py", "print('select label from entries')\n"},
		{"test data", "scripts/testdata/plan.py", "print('select label from entries')\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			uses, err := ProducerUses(fstest.MapFS{row.source: {Data: []byte(row.text)}}, []Change{change})
			if err != nil || len(uses) != 0 {
				t.Fatalf("unrelated script refused: uses=%+v, err=%v", uses, err)
			}
		})
	}
	for _, row := range []struct {
		source, text string
	}{
		{"scripts/plan_test.py", "print('select label from entries')\n"},
		{"scripts/plan.test.sh", "psql \"$DATABASE_URL\" -f \"$1\"\n"},
	} {
		t.Run(row.source, func(t *testing.T) {
			files := fstest.MapFS{
				row.source:            {Data: []byte(row.text)},
				"scripts/BUILD.bazel": {Data: []byte(fmt.Sprintf("sh_test(name = \"check\", srcs = [%q])\n", strings.TrimPrefix(row.source, "scripts/")))},
			}
			if strings.HasSuffix(row.source, ".py") {
				files["scripts/BUILD.bazel"] = &fstest.MapFile{Data: []byte("py_test(name = \"check\", srcs = [\"plan_test.py\"])\n")}
			}
			uses, err := ProducerUses(files, []Change{change})
			if err != nil || len(uses) != 0 {
				t.Fatalf("positively isolated test producer refused: uses=%+v, err=%v", uses, err)
			}
		})
	}
	for _, files := range []fstest.MapFS{
		{},
		{"scripts/load.sh": {Data: []byte("psql \"$DATABASE_URL\" -f \"$1\"\n")}},
	} {
		uses, err := ProducerUses(files, nil)
		if err != nil || len(uses) != 0 {
			t.Fatalf("no contraction refused: uses=%+v, err=%v", uses, err)
		}
	}
}

func TestActualIndirectPlanProducerRefusesUnprovedContractions(t *testing.T) {
	producer, err := os.ReadFile("../../../../scripts/card_questions.py")
	if err != nil {
		t.Fatal(err)
	}
	executor, err := os.ReadFile("../../../../scripts/card-questions.sh")
	if err != nil {
		t.Fatal(err)
	}
	const producerSource = "packages/envoy/scripts/card_questions.py"
	const executorSource = "packages/envoy/scripts/card-questions.sh"
	for _, row := range []struct {
		name, source string
		files        fstest.MapFS
	}{
		{"producer", producerSource, fstest.MapFS{producerSource: {Data: producer}}},
		{"executor", executorSource, fstest.MapFS{executorSource: {Data: executor}}},
		{"chain", executorSource, fstest.MapFS{producerSource: {Data: producer}, executorSource: {Data: executor}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, change := range []Change{
				{Table: "issues", Column: "title", Kind: "dropped"},
				{Table: "refs_grammar_owed", Column: "id", Kind: "dropped"},
				{Table: "entries", Column: "label", Kind: "dropped"},
			} {
				uses, err := ProducerUses(row.files, []Change{change})
				if err == nil {
					t.Fatalf("actual indirect producer authorized %s: uses=%+v", change.Target(), uses)
				}
				for _, want := range []string{row.source + ":", change.Target(), "provenance"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("actual producer refusal %q does not identify %q", err, want)
					}
				}
			}
		})
	}
}

func TestContractReportRefusesIndirectProducerInEitherHistoricalTree(t *testing.T) {
	shape := Snapshot{Tables: map[string]Table{"entries": {Columns: map[string]Column{"label": {Type: "text"}}}}}
	report := Report{
		Base:       shape,
		Migrations: []MigrationChanges{{Migration: "drop_label.up.sql", Changes: []Change{{Table: "entries", Column: "label", Kind: "dropped"}}}},
	}
	const goSource = "packages/envoy/internal/dispatch/audit/read.go"
	for _, tree := range []string{"the change base", "the pinned previous release"} {
		t.Run(tree, func(t *testing.T) {
			files := fstest.MapFS{
				goSource:          {Data: []byte("package audit\n\nfunc query() {}\n")},
				"scripts/load.sh": {Data: []byte("python3 scripts/plan.py | envoy-dispatch load-card-corpus /dev/stdin\n")},
				"scripts/plan.py": {Data: []byte("import json, sys\ntable, column = sys.argv[1:3]\nprint(json.dumps({'sql': 'select ' + column + ' from ' + table}))\n")},
			}
			base, pinned := executionSource(t, nil), executionSource(t, nil)
			producer := executionSource(t, files, executionSite(goSource, "select id from entries"))
			if tree == "the change base" {
				base = producer
			} else {
				pinned = producer
			}
			refused, err := CheckReport(report, shape, base, pinned)
			if err == nil {
				t.Fatalf("unresolved historical producer authorized contraction: refused=%v", refused)
			}
			for _, want := range []string{tree, "scripts/load.sh:1", "entries.label", "provenance"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("historical producer refusal %q does not identify %q", err, want)
				}
			}
		})
	}
}

func TestSourcesRefuseUnresolvedSQLWithoutTargetLiterals(t *testing.T) {
	for _, sql := range []string{"execute selected_query", "call selected_procedure()", "select :column from :table"} {
		t.Run(sql, func(t *testing.T) {
			const source = "scripts/query.sql"
			uses, err := ProducerUses(fstest.MapFS{source: {Data: []byte(sql)}}, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
			if err == nil || !strings.Contains(err.Error(), source) || !strings.Contains(err.Error(), "entries.label") {
				t.Fatalf("unresolved operational SQL authorized contraction: uses=%+v, err=%v", uses, err)
			}
		})
	}
	for _, sql := range []string{"select id from entries", "select label from other", "select 'entries.label' from other"} {
		t.Run(sql, func(t *testing.T) {
			uses, err := ProducerUses(fstest.MapFS{"scripts/query.sql": {Data: []byte(sql)}}, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
			if err != nil || len(uses) != 0 {
				t.Fatalf("unrelated operational SQL refused: uses=%+v, err=%v", uses, err)
			}
		})
	}
}

func TestArtifactsRefuseUnknownOperationalSQL(t *testing.T) {
	const source = "packages/envoy/internal/dispatch/audit/read.go"
	change := Change{Table: "entries", Column: "label", Kind: "dropped"}
	for _, row := range []struct {
		name   string
		global bool
		reason string
	}{
		{"runtime SQL argument", false, "parameter query has no finite SQL value"},
		{"unresolved receiver", false, "SQL receiver has no known execution target"},
		{"incomplete execution coverage", true, "SQL-capable execution has no source mapping"},
	} {
		t.Run(row.name, func(t *testing.T) {
			site := executionSite(source, "select id from other")
			input := executionSource(t, nil, site)
			if row.global {
				input.Artifact.Summary.Unknown = []string{row.reason}
			} else {
				input.Artifact.Summary.Sites[0].Unknown = []string{row.reason}
			}
			if err := contractsource.SealSummary(&input.Artifact.Summary, &input.Artifact.Coverage); err != nil {
				t.Fatal(err)
			}
			uses, err := ArtifactUses(input.Artifact, []Change{change})
			if err == nil || !strings.Contains(err.Error(), row.reason) {
				t.Fatalf("unknown execution authorized contraction: uses=%+v, err=%v", uses, err)
			}
			if !row.global && (!strings.Contains(err.Error(), source) || !strings.Contains(err.Error(), "query")) {
				t.Fatalf("unknown execution lost its source: %v", err)
			}
		})
	}
}

func TestArtifactsRefuseUnreadableOperationalSQL(t *testing.T) {
	const source = "packages/envoy/internal/dispatch/audit/read.go"
	change := Change{Table: "entries", Column: "label", Kind: "dropped"}
	for _, sql := range []string{
		"select label from entries where",
		"select label from",
		"select \"label\" from \"public\".\"entries\" where",
		"select label from entries where label = '",
		"execute read_entries",
		"call read_entries()",
		"select query_to_xml('select label from entries', true, false, '')",
	} {
		t.Run(sql, func(t *testing.T) {
			input := executionSource(t, nil, executionSite(source, sql))
			uses, err := ArtifactUses(input.Artifact, []Change{change})
			if err == nil {
				t.Fatalf("unreadable operational query authorized %s: uses=%+v", change.Target(), uses)
			}
			for _, want := range []string{source, "entries.label", "query"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not identify %q", err, want)
				}
			}
		})
	}
}

func TestArtifactsKeepUnrelatedAndReadableQueries(t *testing.T) {
	for _, sql := range []string{
		"select id from entries",
		"select label from other",
		"select other.* from entries e join other on other.id = e.id",
		"select count(*) from entries",
		"select label from archive.entries",
		"select label from \"Entries\"",
		"select label from old_entries",
		"select 'entries.label' from other",
		"with entries as (select label from other) select label from entries",
	} {
		t.Run(sql, func(t *testing.T) {
			input := executionSource(t, nil, executionSite("packages/envoy/internal/dispatch/audit/read.go", sql))
			uses, err := ArtifactUses(input.Artifact, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
			if err != nil || len(uses) != 0 {
				t.Fatalf("unrelated query refused: uses=%+v, err=%v", uses, err)
			}
		})
	}
}

func TestContractReportReadsGoSQLOnlyFromExecutionFacts(t *testing.T) {
	const source = "packages/envoy/internal/dispatch/audit/read.go"
	files := fstest.MapFS{
		source: {Data: []byte("package audit\nconst message = `select failed for entries.label`\nconst unused = `select label from entries where`\nconst prefix = `select label from `\nfunc query() {}\n")},
	}
	input := executionSource(t, files, executionSite(source, "select id from entries"))
	shape := Snapshot{Tables: map[string]Table{"entries": {Columns: map[string]Column{"label": {Type: "text"}}}}}
	report := Report{
		Base:       shape,
		Migrations: []MigrationChanges{{Migration: "drop_label.up.sql", Changes: []Change{{Table: "entries", Column: "label", Kind: "dropped"}}}},
	}
	refused, err := CheckReport(report, shape, input, input)
	if err != nil || len(refused) != 0 {
		t.Fatalf("non-executed Go text became SQL: refused=%v, err=%v", refused, err)
	}
}

func TestArtifactsKeepTypedDependenciesAndEmptyExecutions(t *testing.T) {
	for _, row := range []struct {
		name       string
		dependency contractsource.Dependency
		column     string
		want       bool
	}{
		{"column", contractsource.Dependency{Table: "entries", Columns: []string{"label"}}, "label", true},
		{"other column", contractsource.Dependency{Table: "entries", Columns: []string{"id"}}, "label", false},
		{"whole row", contractsource.Dependency{Table: "entries", AllColumns: true}, "label", true},
		{"other table", contractsource.Dependency{Table: "other", AllColumns: true}, "label", false},
		{"table drop", contractsource.Dependency{Table: "entries", Columns: []string{"id"}}, "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			site := executionSite("packages/envoy/internal/dispatch/audit/read.go")
			site.Dependencies = []contractsource.Dependency{row.dependency}
			input := executionSource(t, nil, site)
			change := Change{Table: "entries", Column: row.column, Kind: "dropped"}
			uses, err := ArtifactUses(input.Artifact, []Change{change})
			if err != nil || (len(uses) == 1) != row.want || len(uses) > 1 {
				t.Fatalf("typed dependency uses=%+v, err=%v; want use=%t", uses, err, row.want)
			}
			if row.want && (uses[0].Change != change || uses[0].Source != "packages/envoy/internal/dispatch/audit/read.go:3 (query)") {
				t.Fatalf("typed dependency lost target/source: %+v", uses)
			}
		})
	}
	input := executionSource(t, nil, executionSite("packages/envoy/internal/dispatch/audit/read.go"))
	uses, err := ArtifactUses(input.Artifact, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err != nil || len(uses) != 0 {
		t.Fatalf("accounted empty execution refused: uses=%+v, err=%v", uses, err)
	}
	for _, omission := range []string{"site", "execution", "accounting"} {
		t.Run("missing "+omission, func(t *testing.T) {
			incomplete := executionSource(t, nil, executionSite("packages/envoy/internal/dispatch/audit/read.go"))
			switch omission {
			case "site":
				incomplete.Artifact.Summary.Sites = nil
			case "execution":
				incomplete.Artifact.Summary.Executions = nil
			case "accounting":
				incomplete.Artifact.Summary.Accounting = incomplete.Artifact.Summary.Accounting[:1]
			}
			if _, err := ArtifactUses(incomplete.Artifact, []Change{{Table: "entries", Column: "label", Kind: "dropped"}}); err == nil {
				t.Fatal("missing empty-dependency execution authorized contraction")
			}
		})
	}
}

func TestSourcesRefuseUnreadableEmbeddedOperationalSQL(t *testing.T) {
	files := fstest.MapFS{
		"packages/envoy/internal/dispatch/audit/read.go":   {Data: []byte("package audit\nimport _ \"embed\"\n//go:embed query.sql\nvar query string\n")},
		"packages/envoy/internal/dispatch/audit/query.sql": {Data: []byte("select label from public.entries where")},
	}
	uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err == nil || !strings.Contains(err.Error(), "packages/envoy/internal/dispatch/audit/query.sql") || !strings.Contains(err.Error(), "entries.label") {
		t.Fatalf("embedded operational query needs a source/target refusal: uses=%+v, err=%v", uses, err)
	}
}

func TestSourcesExcludeHistoricalSQLAndSeedCompletionMarks(t *testing.T) {
	files := fstest.MapFS{
		"packages/envoy/internal/dispatch/store/schema.go":                 {Data: []byte("package store\nimport _ \"embed\"\n//go:embed all:migrations all:schema\nvar history embed.FS\n")},
		"packages/envoy/internal/dispatch/store/migrations/1_shape.up.sql": {Data: []byte("select label from entries where")},
		"packages/envoy/internal/dispatch/store/schema/shape.sql":          {Data: []byte("select label from entries where")},
		"packages/envoy/internal/dispatch/audit/read_test.go":              {Data: []byte("package audit\nconst query = `select label from entries where`")},
		"packages/envoy/internal/dispatch/audit/testdata/read.go":          {Data: []byte("package audit\nconst query = `select label from entries where`")},
		"packages/envoy/internal/dispatch/audit/testdata/query.sql":        {Data: []byte("select label from entries where")},
	}
	uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err != nil || len(uses) != 0 {
		t.Fatalf("historical SQL or test input refused: uses=%+v, err=%v", uses, err)
	}
	for _, row := range []struct {
		name, source, sql, table string
		want                     bool
	}{
		{"fill mark", "packages/envoy/cmd/dispatch-seed/mark.go", "insert into entries_fill(done) values(true)", "entries_fill", false},
		{"filled mark", "packages/envoy/cmd/dispatch-seed/mark.go", "insert into entries_filled(done) values(true)", "entries_filled", false},
		{"backfill mark", "packages/envoy/cmd/dispatch-seed/mark.go", "insert into entries_backfill(done) values(true)", "entries_backfill", false},
		{"operational write", "packages/envoy/internal/dispatch/store/write.go", "insert into entries_fill(done) values(true)", "entries_fill", true},
		{"seed read", "packages/envoy/cmd/dispatch-seed/mark.go", "select done from entries_fill", "entries_fill", true},
		{"ordinary seed table", "packages/envoy/cmd/dispatch-seed/mark.go", "insert into entries(id) values(1)", "entries", true},
		{"mixed seed statements", "packages/envoy/cmd/dispatch-seed/mark.go", "insert into entries_fill(done) values(true); select done from entries_fill", "entries_fill", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := executionSource(t, nil, executionSite(row.source, row.sql))
			uses, err := ArtifactUses(input.Artifact, []Change{{Table: row.table, Kind: "dropped"}})
			if err != nil || (len(uses) == 1) != row.want || len(uses) > 1 {
				t.Fatalf("seed execution uses=%+v, err=%v; want use=%t", uses, err, row.want)
			}
		})
	}
}

func TestContractReportRefusesUnreadablePriorSource(t *testing.T) {
	shape := Snapshot{Tables: map[string]Table{"entries": {Columns: map[string]Column{"label": {Type: "text"}}}}}
	report := Report{
		Base: shape,
		Migrations: []MigrationChanges{{
			Migration: "drop_label.up.sql",
			Changes:   []Change{{Table: "entries", Column: "label", Kind: "dropped"}},
		}},
	}
	const source = "packages/envoy/internal/dispatch/audit/read.go"
	for _, tree := range []string{"the change base", "the pinned previous release"} {
		t.Run(tree, func(t *testing.T) {
			base, pinned := executionSource(t, nil), executionSource(t, nil)
			unreadable := executionSource(t, nil, executionSite(source, "select label from entries where"))
			if tree == "the change base" {
				base = unreadable
			} else {
				pinned = unreadable
			}
			refused, err := CheckReport(report, shape, base, pinned)
			if err == nil {
				t.Fatalf("unreadable prior source authorized contraction: refusals=%v", refused)
			}
			for _, want := range []string{tree, source, "entries.label"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not identify %q", err, want)
				}
			}
		})
	}
}

func TestSnapshotUseKeepsDroppedBaseViewsAndFunctions(t *testing.T) {
	shape := Snapshot{
		Views:     map[string]string{"entry_labels": "select label from entries"},
		Functions: map[string]string{"entry_label(bigint)": "create function entry_label(bigint) returns text language sql as $$ select label from entries where id=$1 $$"},
	}
	uses, err := SnapshotUses(shape, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err != nil || len(uses) != 2 {
		t.Fatalf("installed schema uses = %+v, %v; want the old view and function", uses, err)
	}
}

func executionSite(source string, statements ...string) contractsource.Site {
	return contractsource.Site{
		Location:   contractsource.Location{File: source, Line: 3, Function: "query"},
		Statements: statements,
	}
}

func executionSource(t *testing.T, files fs.FS, sites ...contractsource.Site) *Source {
	t.Helper()
	if files == nil {
		inputs := fstest.MapFS{
			"packages/envoy/internal/dispatch/audit/read.go": {Data: []byte("package audit\n\nfunc query() {}\n")},
		}
		for _, site := range sites {
			inputs[site.Location.File] = &fstest.MapFile{Data: []byte("package fixture\n\nfunc query() {}\n")}
		}
		files = inputs
	}
	repository, err := contractsource.RepositoryFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	sourceDigest, dependencyDigest := sha256.New(), sha256.New()
	compilerFiles := make(map[string]string, len(repository))
	names := slices.Sorted(maps.Keys(repository))
	for _, name := range names {
		digest := sourceDigest
		switch name[strings.LastIndex(name, "/")+1:] {
		case "go.mod", "go.sum", "go.work", "go.work.sum":
			digest = dependencyDigest
		}
		fmt.Fprintf(digest, "%q %s\n", name, repository[name])
		compilerFiles["root/"+name] = repository[name]
	}
	build := contractsource.BuildSelection{GOOS: "linux", GOARCH: "amd64", Patterns: []string{"./..."}}
	const version = "go1.27.0"
	encoded, err := json.Marshal(struct {
		Build contractsource.BuildSelection
		Go    string
	}{build, version})
	if err != nil {
		t.Fatal(err)
	}
	buildDigest := sha256.Sum256(encoded)
	closureDigest := sha256.Sum256([]byte("consumer unit fixture closure"))
	toolchainDigest := sha256.Sum256([]byte("consumer unit fixture toolchain"))
	inputs := contractsource.Inputs{
		Revision: strings.Repeat("a", 40), Analyzer: contractsource.AnalyzerVersion,
		SourceDigest: hex.EncodeToString(sourceDigest.Sum(nil)), DependencyDigest: hex.EncodeToString(dependencyDigest.Sum(nil)),
		BuildDigest: hex.EncodeToString(buildDigest[:]), ClosureDigest: hex.EncodeToString(closureDigest[:]),
		ToolchainDigest: hex.EncodeToString(toolchainDigest[:]), GoVersion: version, Build: build,
	}
	summary := contractsource.Manifest{
		Inputs: inputs, API: contractsource.APIIdentity(), Files: compilerFiles, RepositoryFiles: repository,
		Packages: []string{"example.com/consumerfixture"}, Sources: names,
	}
	coverage := contractsource.InventoryCoverage{Inputs: inputs, Packages: summary.Packages}
	bodySource := ""
	for _, name := range names {
		if strings.HasSuffix(name, ".go") {
			bodySource = name
			break
		}
	}
	if bodySource == "" {
		t.Fatal("consumer fixture needs a Go source file for its execution account")
	}
	body := contractsource.InventoryKey{
		Kind: contractsource.InventoryBody, Package: "example.com/consumerfixture",
		Source: "root/" + bodySource, Start: 0, End: 1, Lexical: "query",
		Declaration: contractsource.PrimitiveFunction{Package: "example.com/consumerfixture", Name: "query"},
	}
	summary.Accounting = append(summary.Accounting, body)
	coverage.Entries = append(coverage.Entries, contractsource.InventoryEntry{Key: body})
	for i, site := range sites {
		if repository[site.Location.File] == "" {
			t.Fatalf("execution source %s is absent from the fixture", site.Location.File)
		}
		key := body
		key.Kind, key.Source, key.Start, key.End = contractsource.InventoryCall, "root/"+site.Location.File, i+1, i+2
		key.Target = contractsource.PrimitiveFunction{Package: "github.com/jackc/pgx/v5", Receiver: "*github.com/jackc/pgx/v5.Conn", Name: "Exec"}
		key.Signature = "func(context.Context, string, ...any) (pgconn.CommandTag, error)"
		site.Key = key
		summary.Accounting = append(summary.Accounting, key)
		summary.Executions = append(summary.Executions, key)
		summary.Sites = append(summary.Sites, site)
		coverage.Entries = append(coverage.Entries, contractsource.InventoryEntry{
			Key: key, Execution: &sqlsites.ExecutionArgument{Kind: sqlsites.StatementArgument, Index: 1},
		})
	}
	if err := contractsource.SealSummary(&summary, &coverage); err != nil {
		t.Fatal(err)
	}
	return &Source{Artifact: contractsource.Artifact{Summary: summary, Coverage: coverage}, Files: files}
}

func TestContractReportAdmitsUnusedColumnWithoutSQLProducers(t *testing.T) {
	shape := Snapshot{Tables: map[string]Table{"entries": {Columns: map[string]Column{"label": {Type: "text"}}}}}
	report := Report{
		Base:       shape,
		Migrations: []MigrationChanges{{Migration: "drop_label.up.sql", Changes: []Change{{Table: "entries", Column: "label", Kind: "dropped"}}}},
	}
	const source = "packages/envoy/internal/dispatch/audit/read.go"
	for _, scripts := range []bool{false, true} {
		t.Run(fmt.Sprintf("unrelated scripts=%t", scripts), func(t *testing.T) {
			files := fstest.MapFS{
				source: {Data: []byte("package audit\n\nfunc query() {}\n")},
			}
			if scripts {
				files["scripts/status.py"] = &fstest.MapFile{Data: []byte("print('select failed for entries.label; psycopg is not required')\n")}
				files["scripts/status.sh"] = &fstest.MapFile{Data: []byte("#!/bin/sh\nprintf '%s\\n' 'psql load-card-corpus entries label'\n")}
			}
			input := executionSource(t, files, executionSite(source, "select id from entries"))
			refused, err := CheckReport(report, shape, input, input)
			if err != nil || len(refused) != 0 {
				t.Fatalf("unused column without a SQL producer refused: refused=%v, err=%v", refused, err)
			}
		})
	}
}

func TestProducerScriptsRetainSQLAtNonliteralExecutionSites(t *testing.T) {
	for _, text := range []string{
		"#!/bin/sh\nrunner=psql\n\"$runner\" \"$DATABASE_URL\" -f \"$1\"\n",
		"#!/bin/sh\nquery=`psql \"$DATABASE_URL\" -c \"$QUERY\"`\n",
	} {
		uses, err := ProducerUses(fstest.MapFS{"scripts/load.sh": {Data: []byte(text)}}, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
		if err == nil || !strings.Contains(err.Error(), "scripts/load.sh:2") || !strings.Contains(err.Error(), "entries.label") {
			t.Fatalf("nonliteral SQL execution authorized contraction: uses=%+v, err=%v", uses, err)
		}
	}
}

func TestProducerScriptsKeepMultilineAndShellExpansionSites(t *testing.T) {
	for _, row := range []struct {
		name, source, text string
	}{
		{"triple quoted SQL", "scripts/plan.py", "print('''select label\nfrom entries''')\n"},
		{"split SQL strings", "scripts/plan.py", "query = ('select id, '\n         'label from entries')\nprint(query)\n"},
		{"shell argument count", "scripts/load.sh", "#!/bin/sh\n[ \"$#\" -gt 0 ] && psql \"$DATABASE_URL\" -f \"$1\"\n"},
		{"shell unquoted argument count", "scripts/load.sh", "#!/bin/sh\n[ $# -gt 0 ] && psql \"$DATABASE_URL\" -f \"$1\"\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			uses, err := ProducerUses(fstest.MapFS{row.source: {Data: []byte(row.text)}}, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
			if err == nil || !strings.Contains(err.Error(), row.source+":") {
				t.Fatalf("SQL producer site disappeared: uses=%+v, err=%v", uses, err)
			}
		})
	}
}

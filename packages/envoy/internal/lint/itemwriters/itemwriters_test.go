package itemwriters

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

func TestItemWritesRecognizePublicSchemaAndQuotedIdentifiers(t *testing.T) {
	for _, table := range []string{
		"comments", "messages", "asks",
		"comment_block_state", "message_block_state", "ask_block_state",
	} {
		for _, spelling := range []string{
			table,
			`"` + table + `"`,
			"public." + table,
			`public."` + table + `"`,
			`"public".` + table,
			`"public"."` + table + `"`,
		} {
			for _, statement := range []string{
				"insert into " + spelling + " (id) values ($1)",
				"update " + spelling + " set body = $1 where id = $2",
				"delete from " + spelling + " where id = $1",
			} {
				t.Run(statement, func(t *testing.T) {
					if !writesAnItemRow(statement) {
						t.Errorf("did not recognize item write %q", statement)
					}
				})
			}
		}
	}
}

func TestItemWritesRecognizeFoldedSchemaSpelling(t *testing.T) {
	statement := sqltext.Collapse("UPDATE\n\"public\".\"messages\"\tSET body = $1")
	if !writesAnItemRow(statement) {
		t.Errorf("did not recognize folded item write %q", statement)
	}
}

func TestItemWritesDoNotMistakeOtherRelationsOrReadsForWrites(t *testing.T) {
	for _, statement := range []string{
		"select * from public.comments",
		`select * from "public"."messages"`,
		"update private.comments set body = $1",
		`update "private"."comments" set body = $1`,
		"update public.comments_archive set body = $1",
		`update "public"."comments_archive" set body = $1`,
		"insert into comment_deliveries (id) values ($1)",
		"delete from public.message_block_state_owed where id = $1",
		`delete from "public"."message_block_state_owed" where id = $1`,
		"update asker set body = $1",
	} {
		t.Run(statement, func(t *testing.T) {
			if writesAnItemRow(statement) {
				t.Errorf("recognized a non-item write in %q", statement)
			}
		})
	}
}

func TestItemWritesKeepUnknownFormattedTablesVisible(t *testing.T) {
	for _, statement := range []string{
		"insert into %s (id) values ($1)",
		"insert into %q (id) values ($1)",
		"update %s set body = $1 where id = $2",
		"update %q set body = $1 where id = $2",
		"delete from %s where id = $1",
		"delete from %q where id = $1",
	} {
		t.Run(statement, func(t *testing.T) {
			if !writesAnItemRow(statement) {
				t.Errorf("lost unknown-table write %q", statement)
			}
		})
	}
}

func TestItemWritesKeepUnknownConcatenatedTablesVisible(t *testing.T) {
	for _, source := range []string{
		"package fixture\nfunc write(table string) { _ = `update ` + table + ` set body = $1` }",
		"package fixture\nfunc write(table string) { _ = `insert into ` + table + ` (id) values ($1)` }",
		"package fixture\nfunc write(table string) { _ = `delete from ` + table + ` where id = $1` }",
	} {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "fixture.go", source, 0)
		if err != nil {
			t.Fatal(err)
		}
		pass := &analysis.Pass{
			Pkg:       types.NewPackage("fixture", "fixture"),
			TypesInfo: &types.Info{},
			Analyzer:  sqltext.Analyzer,
			Fset:      fset,
			Files:     []*ast.File{file},
		}
		folded, err := sqltext.Analyzer.Run(pass)
		if err != nil {
			t.Fatal(err)
		}
		writes := unspelledTableWrites(folded.(*sqltext.Result), file)
		if len(writes) != 1 || writes[0].function != "write" {
			t.Errorf("unknown concatenated table produced %v, want one write in function write", writes)
		}
	}
}

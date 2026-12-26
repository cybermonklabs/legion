package store

import (
	"flag"
	"os"
	"strings"
	"testing"
)

var updateContentRowSecurity = flag.Bool("update-content-row-security", false, "Write fixed content row-security migration SQL")

func TestContentRowSecurityMigrationMatchesRegistry(t *testing.T) {
	const path = "migrations/20261225193612_content_row_security.up.sql"
	rendered, err := RowSecurityContentSQL()
	if err != nil {
		t.Fatal(err)
	}
	var held []byte
	if *updateContentRowSecurity {
		if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
		held, err = os.ReadFile(path)
	} else {
		held, err = migrationFiles.ReadFile(path)
	}
	if err != nil {
		t.Fatal(err)
	}
	if string(held) != rendered {
		t.Fatal("fixed content row-security migration differs from RowSecurityClasses; render it with -update-content-row-security")
	}
	searchPolicies, err := RowSecuritySearchPoliciesSQL()
	if err != nil {
		t.Fatal(err)
	}
	const searchPath = "migrations/20261225192310_search_records_row_security.up.sql"
	var search []byte
	if *updateContentRowSecurity {
		search, err = os.ReadFile(searchPath)
	} else {
		search, err = migrationFiles.ReadFile(searchPath)
	}
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(search), "alter table public.search_records enable row level security;")
	if start == -1 {
		start = strings.Index(string(search), `alter table "public"."search_records" enable row level security;`)
	}
	if start == -1 {
		t.Fatal("specialized search migration has no policy boundary")
	}
	wanted := string(search[:start]) + searchPolicies
	if *updateContentRowSecurity {
		if err := os.WriteFile(searchPath, []byte(wanted), 0o644); err != nil {
			t.Fatal(err)
		}
	} else if string(search) != wanted {
		t.Fatal("fixed search-record policies differ from the canonical renderer; render them with -update-content-row-security")
	}
}

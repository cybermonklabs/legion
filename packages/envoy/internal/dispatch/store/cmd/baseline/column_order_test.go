package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestTheSchemaComparisonStillRefusesAReorderedColumn(t *testing.T) {
	t.Parallel()
	for _, program := range []string{"pg_dump", "psql"} {
		if _, err := exec.LookPath(program); err != nil {
			testdb.SkipOutsideCI(t, "%s is not on PATH: install PostgreSQL 18's client (postgresql-client-18)", program)
		}
	}
	input := func(name string) string {
		t.Helper()
		text, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages/envoy/internal/dispatch/store/testdata/pgdump/column-order-"+name+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	common, a, z := input("common"), input("a"), input("z")
	server := testServer(t)
	deployed, fresh, same := testDatabase(t, server), testDatabase(t, server), testDatabase(t, server)
	for _, database := range []struct {
		url, sql string
		columns  []string
	}{
		{deployed.url, common + z + a, []string{"id", "z_text", "a_text"}},
		{fresh.url, common + a + z, []string{"id", "a_text", "z_text"}},
		{same.url, common + z + a, []string{"id", "z_text", "a_text"}},
	} {
		execOn(t, database.url, database.sql)
		execOn(t, database.url, "insert into t (id) values (1)")
		conn, err := connect(t.Context(), database.url)
		if err != nil {
			t.Fatal(err)
		}
		var columns []string
		err = conn.QueryRow(t.Context(), `select array_agg(attname::text order by attnum)
			from pg_attribute where attrelid = 't'::regclass and attnum > 0 and not attisdropped`).Scan(&columns)
		if err != nil {
			_ = conn.Close(t.Context())
			t.Fatal(err)
		}
		if !slices.Equal(columns, database.columns) {
			t.Errorf("physical columns %q, want %q", columns, database.columns)
		}
		var value string
		if err := conn.QueryRow(t.Context(), "select row(id,a_text,z_text)::text from t").Scan(&value); err != nil {
			t.Error(err)
		} else if value != "(1,alpha,zulu)" {
			t.Errorf("named row %s, want (1,alpha,zulu)", value)
		}
		var definitions string
		err = conn.QueryRow(t.Context(), `select string_agg(a.attname || ':' || format_type(a.atttypid,a.atttypmod) || ':' || a.attnotnull::text || ':' || coalesce(pg_get_expr(d.adbin,d.adrelid),''), ',' order by a.attname)
			from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where a.attrelid = 't'::regclass and a.attnum > 0 and not a.attisdropped`).Scan(&definitions)
		if err != nil {
			t.Error(err)
		} else if want := "a_text:text:true:'alpha'::text,id:integer:true:,z_text:text:true:'zulu'::text"; definitions != want {
			t.Errorf("named definitions %q, want %q", definitions, want)
		}
		if err := conn.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var log bytes.Buffer
	if findings := compareSchemas(t.Context(), &log, "deployed", deployed.url, "same layout", same.url); len(findings) != 0 {
		t.Fatalf("equal layouts differ: %s\n%s", findingsOf(findings), log.String())
	}
	findings := compareSchemas(t.Context(), &log, "deployed", deployed.url, "fresh", fresh.url)
	if len(findings) != 1 || findings[0].check != "schema" {
		t.Fatalf("column placement produces findings %s, want one schema finding\n%s", findingsOf(findings), log.String())
	}
	for _, column := range []string{"a_text text DEFAULT 'alpha'::text NOT NULL", "z_text text DEFAULT 'zulu'::text NOT NULL"} {
		if !strings.Contains(findings[0].text, column) {
			t.Errorf("schema finding lacks reordered definition %q: %s\n%s", column, findings[0].text, log.String())
		}
	}
}

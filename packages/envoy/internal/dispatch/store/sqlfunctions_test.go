package store

import (
	"bytes"
	"maps"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/functionlist"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

func TestTheMigrationsFunctionListIsTheMigrations(t *testing.T) {
	classes, err := functionlist.Read(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	want, err := functionlist.Source(classes)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("sqlfunctions_generated.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("sqlfunctions_generated.go does not match the shipped migrations; run go generate ./internal/dispatch/store from packages/envoy")
	}
}

func TestTheFunctionListReadsEveryDefinitionForm(t *testing.T) {
	got, err := functionlist.Read(os.DirFS("testdata"), "sqlfunctions")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Class{
		"tagged_writer":     Write,
		"atomic_writer":     Write,
		"overloaded":        Write,
		"perform_writer":    Write,
		"calling_writer":    Write,
		"direct_locker":     Lock,
		"perform_locker":    Lock,
		"transitive_locker": Lock,
		"write_over_lock":   Write,
	}
	if !maps.Equal(got, want) {
		t.Errorf("fixture functions: got %v, want %v (including the $body$ writer tagged_writer)", got, want)
	}
	for _, sql := range []string{"select overloaded(1)", "select public.overloaded('one'::text)"} {
		if class := sqlclass.Inspect(sql, func(name string) Class { return got[name] }, nil).Class; class != Write {
			t.Errorf("%q: got %v, want Write because another overload writes", sql, class)
		}
	}
	for name, body := range map[string]string{
		"escape string":  `E'update tasks set done = true'`,
		"Unicode string": `U&'update tasks set done = true'`,
	} {
		t.Run(name, func(t *testing.T) {
			fixture := fstest.MapFS{"sql/0001_string_body.up.sql": {
				Data: []byte("create function string_body() returns void language sql as " + body + ";"),
			}}
			_, err := functionlist.Read(fixture, "sql")
			if err == nil || !strings.Contains(err.Error(), "read body of string_body: use a dollar quote or BEGIN ATOMIC") {
				t.Fatalf("reading function with body %s returned %v, want a refusal of that body form", body, err)
			}
		})
	}
}

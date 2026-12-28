//go:build testhooks

package pmdoctest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// UseBlockSchema makes schema the block schema for the rest of t, as if the server had been built
// with it (pmdoc.SetBlockSchemaForTest). It fails t when schema is not a valid schema. The schema
// in use before is restored by a t.Cleanup, so a test calls this before it builds any server or
// service: cleanups run last in first out, so the restore runs after the server's own cleanup has
// stopped its room and settlement goroutines, which read the schema (a defer would restore it
// first and race them). A test that calls it does not call t.Parallel, and the testing package
// holds it to that: t.Setenv fails a test that has called t.Parallel, or whose parent has, and
// t.Parallel fails one that has called t.Setenv. Nothing reads the variable.
func UseBlockSchema(t testing.TB, schema pmdoc.BlockSchema) {
	t.Helper()
	t.Setenv("PMDOC_TEST_SWAPS_THE_BLOCK_SCHEMA", "1")
	restore, err := pmdoc.SetBlockSchemaForTest(schema)
	if err != nil {
		t.Fatalf("use test block schema: %v", err)
	}
	t.Cleanup(restore)
}

// WaitingCopySchema is pmdoc.WaitingCopySchemaForTest(name), panicking on its error.
func WaitingCopySchema(name string) pmdoc.BlockSchema {
	schema, err := pmdoc.WaitingCopySchemaForTest(name)
	if err != nil {
		panic("pmdoctest: " + err.Error())
	}
	return schema
}

// BothWaitingSchema is pmdoc.BothWaitingSchemaForTest(name), panicking on its error.
func BothWaitingSchema(name string) pmdoc.BlockSchema {
	schema, err := pmdoc.BothWaitingSchemaForTest(name)
	if err != nil {
		panic("pmdoctest: " + err.Error())
	}
	return schema
}

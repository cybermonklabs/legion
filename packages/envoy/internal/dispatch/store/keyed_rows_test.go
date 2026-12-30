package store

// WithoutInsertStepForTest is the statement that makes the inserts of a table pass no keys on, as a control.
func WithoutInsertStepForTest(table string) string {
	return `create or replace trigger zz_row_security_propagate after update on public.` + table + ` for each row
		execute function public.` + table + `_row_security_propagate()`
}

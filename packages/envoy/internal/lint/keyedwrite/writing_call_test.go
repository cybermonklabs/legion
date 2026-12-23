package keyedwrite

import "testing"

// A writing SQL function's name is matched as written: a dot in it matches a dot alone, so a
// statement that calls another function whose name differs there is no call of it, and the
// name's own call is.
func TestAWritingFunctionsNameIsMatchedAsWritten(t *testing.T) {
	t.Parallel()
	call := writingCallOf([]string{"audit.log_row"})
	if statement := "select audit.log_row($1)"; !call.MatchString(statement) {
		t.Errorf("the rule does not read %q as a call of audit.log_row", statement)
	}
	if statement := "select audit_log_row($1)"; call.MatchString(statement) {
		t.Errorf("the rule reads %q as a call of audit.log_row, its dot read as any character", statement)
	}
}

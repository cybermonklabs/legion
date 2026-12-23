package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCIRequestedPostgresIsTheInstallationStackJSONRecords: with no -pg-bin, the harness runs the
// PostgreSQL installation stack.sh setup selected and recorded in stack.json (pg_bindir), and
// refuses a stack root whose stack.json records none, naming the key, rather than run another
// server.
func TestCIRequestedPostgresIsTheInstallationStackJSONRecords(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stack, want, refusal string
	}{
		{"recorded", `{"ports":{"postgres":15432},"pg_bindir":"/usr/lib/postgresql/18/bin","postgres_version":"postgres (PostgreSQL) 18.1"}`, "/usr/lib/postgresql/18/bin", ""},
		{"none recorded", `{"ports":{"postgres":15432}}`, "", "pg_bindir"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "stack.json"), []byte(row.stack), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := crRecordedPGBin(root)
			if row.refusal == "" {
				if err != nil || got != row.want {
					t.Errorf("crRecordedPGBin = %q, %v; want %q", got, err, row.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("crRecordedPGBin = %q, %v; want a refusal naming %s", got, err, row.refusal)
			}
		})
	}
}

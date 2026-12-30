package eventidtest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestFix15304Record (PROBE, do not merge) walks every migration file that store embeds and
// records one line per visit and per dynamic event, sorted within each file, so that two walks
// can be compared byte for byte whatever order they visit in. It logs the counts and the record's
// sha256, and writes the record to the test's undeclared outputs when Bazel gives a directory.
func TestFix15304Record(t *testing.T) {
	migrations := store.Migrations()
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatalf("read the migrations: %v", err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
	}
	if len(names) == 0 {
		t.Fatal("no migration files: the record says nothing")
	}
	slices.Sort(names)
	digest := func(b []byte) string { sum := sha256.Sum256(b); return fmt.Sprintf("%x", sum[:8]) }
	var record strings.Builder
	visits, events, failures := 0, 0, 0
	for _, name := range names {
		sql, err := fs.ReadFile(migrations, path.Join("migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		err = Walk(string(sql), Visitor{
			SQLNode: func(kind string, body json.RawMessage, statement string, location int) error {
				visits++
				lines = append(lines, fmt.Sprintf("node\t%s\t%d\t%s\t%s\t%d", kind, len(body), digest(body), digest([]byte(statement)), location))
				return nil
			},
			DynamicSQL: func(event DynamicEvent) error {
				events++
				lines = append(lines, fmt.Sprintf("dynamic\t%s\t%s\t%s\t%v\t%s\t%s\t%d", event.Reason, digest([]byte(event.Query)),
					digest(event.Expr), event.Execute, digest(event.PLpgSQLTree), digest([]byte(event.Statement)), event.Location))
				return nil
			},
		})
		if err != nil {
			failures++
			lines = append(lines, "error\t"+err.Error())
		}
		slices.Sort(lines)
		for _, line := range lines {
			record.WriteString(name + "\t" + line + "\n")
		}
	}
	sum := sha256.Sum256([]byte(record.String()))
	if dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "fix15304-walk-record.tsv"), []byte(record.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("FIX15304-PROBE %d files, %d visits, %d dynamic events, %d walk errors, %d record lines, record sha256 %x",
		len(names), visits, events, failures, strings.Count(record.String(), "\n"), sum)
	if visits == 0 {
		t.Fatal("no visit recorded: the record says nothing")
	}
}

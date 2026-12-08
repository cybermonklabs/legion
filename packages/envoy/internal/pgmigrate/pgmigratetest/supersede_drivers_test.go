package pgmigratetest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/testexec"
)

// recordingDriver is a migration-only program that appends its name, its working directory, its
// arguments, DATABASE_URL and a variable of the test's process (unset where it did not reach the
// program) to a record file, then prints one line.
const recordingDriver = `#!/bin/sh
printf '%%s|%%s|%%s|%%s|%%s\n' %s "$(pwd)" "$*" "$DATABASE_URL" "${SUPERSEDE_DRIVER_TEST_INHERITED-unset}" >> %q
printf '%s ran\n'
`

// statementRecorder is a Database whose Exec records each statement and which answers no read.
type statementRecorder struct{ statements []string }

func (r *statementRecorder) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	r.statements = append(r.statements, sql)
	return pgconn.CommandTag{}, nil
}

func (r *statementRecorder) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("the driver steps read nothing")
}

func (r *statementRecorder) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

// DriverSteps runs each migration-only program in its own directory with DATABASE_URL alone, and
// migrates the prefix with the base's program unless candidatePrefix asks for the candidate's, as
// the two-build suite's previous-release row does and no fixture history does.
func TestDriverStepsRunEachProgramAsTheFixtureNamesIt(t *testing.T) {
	// Not parallel: a variable of the test's process must not reach a program.
	t.Setenv("SUPERSEDE_DRIVER_TEST_INHERITED", "leaked")
	dir := t.TempDir()
	record := filepath.Join(dir, "record")
	program := func(variant, text string) string {
		t.Helper()
		binary := filepath.Join(dir, variant, SupersedeDriverBinary)
		if err := os.Mkdir(filepath.Dir(binary), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := testexec.WriteFile(binary, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
		return binary
	}
	recording := func(variant string) string {
		return program(variant, fmt.Sprintf(recordingDriver, variant, record, variant))
	}
	old, head := recording(SupersedeOldDriver), recording(SupersedeHeadDriver)
	physical := func(binary string) string {
		t.Helper()
		resolved, err := filepath.EvalSymlinks(filepath.Dir(binary))
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	f := SupersedeFixture{Base: SupersedeSource{Commit: "base-commit"}, Candidate: SupersedeSource{Commit: "candidate-commit"}}
	const url = "postgres://driver-test/d"
	ctx := context.Background()
	for _, row := range []struct {
		name            string
		candidatePrefix bool
		prefix          string
		prefixSide      string
	}{
		{"the base's program migrates the prefix", false, old, "the base base-commit"},
		{"candidatePrefix has the candidate's program migrate the prefix", true, head, "the candidate candidate-commit"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := os.Remove(record); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			var logged []string
			db := &statementRecorder{}
			steps := f.DriverSteps(old, head, row.candidatePrefix, url, db, func(line string) { logged = append(logged, line) })
			if err := steps.Through(ctx, 7); err != nil {
				t.Fatal(err)
			}
			if err := steps.Head(ctx); err != nil {
				t.Fatal(err)
			}
			if err := steps.Exec(ctx, "select 1"); err != nil {
				t.Fatal(err)
			}
			text, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			prefixVariant := filepath.Base(filepath.Dir(row.prefix))
			want := []string{
				prefixVariant + "|" + physical(row.prefix) + "|7|" + url + "|unset",
				SupersedeHeadDriver + "|" + physical(head) + "||" + url + "|unset",
			}
			if got := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n"); !slices.Equal(got, want) {
				t.Errorf("the programs ran as %q, want %q: each in its own directory, with DATABASE_URL alone", got, want)
			}
			wantLogs := []string{
				row.prefixSide + "'s migration-only program [7]: " + prefixVariant + " ran (",
				"the candidate candidate-commit's migration-only program []: " + SupersedeHeadDriver + " ran (",
			}
			if len(logged) != len(wantLogs) {
				t.Fatalf("logged %q, want one line for each run, beginning %q", logged, wantLogs)
			}
			for i, line := range logged {
				if !strings.HasPrefix(line, wantLogs[i]) {
					t.Errorf("logged %q, want it to begin %q", line, wantLogs[i])
				}
			}
			if !slices.Equal(db.statements, []string{"select 1"}) {
				t.Errorf("Exec ran %q on the database, want the one statement it was given", db.statements)
			}
		})
	}
	t.Run("a program that fails answers what it printed and logs nothing", func(t *testing.T) {
		failing := program("failing", "#!/bin/sh\nprintf 'refused the database\\n' >&2\nexit 3\n")
		var logged []string
		steps := f.DriverSteps(failing, head, false, url, &statementRecorder{}, func(line string) { logged = append(logged, line) })
		const want = "the base base-commit's migration-only program [7]: exit status 3: refused the database"
		if err := steps.Through(ctx, 7); err == nil || err.Error() != want {
			t.Errorf("Through of a failing program = %v, want %q", err, want)
		}
		if len(logged) != 0 {
			t.Errorf("a failed run logged %q", logged)
		}
	})
	t.Run("a program named by a relative path is refused", func(t *testing.T) {
		steps := f.DriverSteps(SupersedeDriverBinary, head, false, url, &statementRecorder{}, func(string) {})
		if err := steps.Through(ctx, 7); err == nil || !strings.Contains(err.Error(), "is no absolute path") {
			t.Errorf("Through of a relative program = %v, want a refusal naming it no absolute path", err)
		}
	})
}

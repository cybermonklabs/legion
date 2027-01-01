package graphcensus

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const seedScale = "0.0002"

func TestSeedChildSelectsApplicationNameAfterConnectionExpansion(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Dir: "../../../cmd/dispatch-seed"})
	for _, row := range []struct {
		name        string
		query       string
		application string
	}{
		{"mixed-case timeout key", "Statement_Timeout=7&application_name=dsn-name", "seed-child-identity"},
		{"explicit empty identity", "application_name=dsn-name", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			dsn := database.Pool.Config().ConnString()
			separator := "?"
			if strings.Contains(dsn, "?") {
				separator = "&"
			}
			dsn += separator + row.query
			timeouts := storetest.RecordStatementTimeouts(t, database, "projects", "insert")
			writes, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer writes.Rollback(context.Background())
			if _, err := writes.Exec(t.Context(), `lock table issues in share mode`); err != nil {
				t.Fatal(err)
			}
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(t.Context(), `lock table projects in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			process := cmdtest.Start(t, "dispatch-seed", exec.Command(binary,
				"--database-url", dsn, "--scale", seedScale, "--no-migrate", "--application-name", row.application))
			testwait.Until(t, "the named seed child to queue behind the held projects table", func() (int, bool) {
				select {
				case <-process.Exited:
					t.Fatalf("the seed exited before reaching the projects read:\n%s", process.Output)
				default:
				}
				count, err := storetest.LockWaitersFrom(t.Context(), holder, row.application)
				if err != nil {
					t.Fatal(err)
				}
				return count, count > 0
			})
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			seen := testwait.Until(t, "the seed's project write to record its statement_timeout", func() ([]time.Duration, bool) {
				select {
				case <-process.Exited:
					t.Fatalf("the seed exited before its project write committed:\n%s", process.Output)
				default:
				}
				seen := timeouts(database.Pool)
				return seen, len(seen) > 0
			})
			for _, timeout := range seen {
				if timeout != 0 {
					t.Errorf("the seed's project write ran with statement_timeout %s, want 0", timeout)
				}
			}
			if err := process.Cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			process.WaitExit(t, "the identity and timeout proof killed its held seed")
		})
	}
}

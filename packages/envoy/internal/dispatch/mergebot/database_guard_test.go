package mergebot_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const databaseGuardChild = "MERGEBOT_TEST_DATABASE_GUARD_CHILD"
const databaseGuardReached = "database guard reached Postgres"

func TestDatabaseGuardHonorsStoretestConfiguration(t *testing.T) {
	if os.Getenv(databaseGuardChild) == "1" {
		requireDatabaseInCI(t)
		database := storetest.Open(t)
		var one int
		if err := database.Pool.QueryRow(t.Context(), "select 1").Scan(&one); err != nil || one != 1 {
			t.Fatalf("database-backed child did not read its database: one=%d error=%v", one, err)
		}
		t.Log(databaseGuardReached)
		return
	}
	t.Parallel()
	requireDatabaseInCI(t)
	raw := os.Getenv(storetest.DatabaseURLEnv)
	for _, tc := range []struct {
		name                      string
		direct                    bool
		ci, wantFailure, wantSkip bool
	}{
		{name: "direct database control", direct: true, ci: true},
		{name: "no database fails in CI", ci: true, wantFailure: true},
		{name: "no database skips locally", wantSkip: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{
				storetest.DatabaseURLEnv: "", "GITHUB_ACTIONS": "false", databaseGuardChild: "1",
			}
			if tc.direct {
				values[storetest.DatabaseURLEnv] = raw
			}
			if tc.ci {
				values["GITHUB_ACTIONS"] = "true"
			}
			text, err := runDatabaseTestProcess(t, "TestDatabaseGuardHonorsStoretestConfiguration", values)
			reached := strings.Contains(text, databaseGuardReached)
			skipped := strings.Contains(text, "--- SKIP:")
			switch {
			case tc.wantFailure:
				if err == nil || skipped || reached || !strings.Contains(text, "set "+storetest.DatabaseURLEnv) {
					t.Fatalf("missing database did not fail at the guard: error=%v\n%s", err, text)
				}
			case tc.wantSkip:
				if err != nil || !skipped || reached {
					t.Fatalf("local missing database did not skip: error=%v\n%s", err, text)
				}
			default:
				if err != nil || skipped || !reached {
					t.Fatalf("configured database did not reach the real query: error=%v\n%s", err, text)
				}
			}
		})
	}
}

// runDatabaseTestProcess changes only the child's environment, never the parallel
// parent tests' environment. Its output cannot expose the supplied database URL.
func runDatabaseTestProcess(t *testing.T, name string, values map[string]string) (string, error) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), executable, "-test.run=^"+name+"$", "-test.v", "-test.timeout=90s")
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		// The child runs the named witness even if it belongs to another shard.
		switch key {
		case "TEST_SHARD_INDEX", "TEST_TOTAL_SHARDS", "TEST_SHARD_STATUS_FILE":
			continue
		}
		if _, changed := values[key]; !changed {
			command.Env = append(command.Env, entry)
		}
	}
	for key, value := range values {
		command.Env = append(command.Env, key+"="+value)
	}
	output, err := command.CombinedOutput()
	text := string(output)
	for _, value := range values {
		if strings.Contains(value, "://") {
			text = strings.ReplaceAll(text, value, "<database URL>")
		}
	}
	return text, err
}

func TestStandaloneDatabaseWitnessesRequireServerInCI(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"TestMergeBotRetractedResultsChangeTheNextGroup",
		"TestTruncatedChangesPublishUnknownWithoutRetry",
		"TestCauseReadsRetryUntilOutcomeReachEnds",
		"TestUnreadableArtifactCanRecoverBeforeReachEnds",
	} {
		t.Run(name, func(t *testing.T) {
			for _, ci := range []string{"true", "false"} {
				t.Run("GITHUB_ACTIONS="+ci, func(t *testing.T) {
					text, err := runDatabaseTestProcess(t, name, map[string]string{
						storetest.DatabaseURLEnv: "", databaseGuardChild: "", "GITHUB_ACTIONS": ci,
					})
					skipped := strings.Contains(text, "--- SKIP:")
					if ci == "true" {
						if err == nil || skipped || !strings.Contains(text, "set "+storetest.DatabaseURLEnv) {
							t.Fatalf("standalone CI witness did not refuse its missing database: error=%v\n%s", err, text)
						}
					} else if err != nil || !skipped {
						t.Fatalf("standalone local witness did not skip its missing database: error=%v\n%s", err, text)
					}
				})
			}
		})
	}
}

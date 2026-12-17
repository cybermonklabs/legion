package mergebot_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const databaseGuardChild = "MERGEBOT_TEST_DATABASE_GUARD_CHILD"
const databaseGuardURL = "MERGEBOT_TEST_DATABASE_GUARD_URL"
const databaseGuardReached = "database guard reached Postgres"

// databaseTestProcess marks a process runDatabaseTestProcess started: TestMain builds no origin
// for it, since the one test it runs makes none.
const databaseTestProcess = "MERGEBOT_TEST_DATABASE_PROCESS"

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
	if from := os.Getenv(storetest.DatabaseURLFromEnv); from != "" && os.Getenv(from) != "" {
		raw = os.Getenv(from)
	}
	for _, tc := range []struct {
		name, from                string
		direct, indirect          bool
		ci, wantFailure, wantSkip bool
	}{
		{name: "direct database control", direct: true, ci: true},
		{name: "only indirect database", from: databaseGuardURL, indirect: true, ci: true},
		{name: "missing indirect target falls back", from: "MERGEBOT_TEST_MISSING_DATABASE", direct: true, ci: true},
		{name: "empty indirect target falls back", from: databaseGuardURL, direct: true, ci: true},
		{name: "no database fails in CI", from: databaseGuardURL, ci: true, wantFailure: true},
		{name: "no database skips locally", from: databaseGuardURL, wantSkip: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{
				storetest.DatabaseURLEnv: "", storetest.DatabaseURLFromEnv: tc.from,
				databaseGuardURL: "", "MERGEBOT_TEST_MISSING_DATABASE": "",
				"GITHUB_ACTIONS": "false", databaseGuardChild: "1",
			}
			if tc.direct {
				values[storetest.DatabaseURLEnv] = raw
			}
			if tc.indirect {
				values[databaseGuardURL] = raw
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
		if _, changed := values[key]; !changed {
			command.Env = append(command.Env, entry)
		}
	}
	for key, value := range values {
		command.Env = append(command.Env, key+"="+value)
	}
	command.Env = append(command.Env, databaseTestProcess+"=1")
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
						storetest.DatabaseURLEnv: "", storetest.DatabaseURLFromEnv: "",
						databaseGuardURL: "", databaseGuardChild: "", "GITHUB_ACTIONS": ci,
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

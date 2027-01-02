package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func frameToLines(t *testing.T, step, run string, names ...string) []string {
	t.Helper()
	var buf bytes.Buffer
	for _, name := range names {
		if err := frameStepFile(&buf, step, run, name); err != nil {
			t.Fatalf("frame %s: %v", name, err)
		}
	}
	return strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
}

func jobFilesFetchLines(t *testing.T, lines []string, maxPage int) (string, error) {
	t.Helper()
	at := winStart.Add(30 * time.Minute)
	srv := httptest.NewServer(&fakeJobLogging{lines: lines, maxPage: maxPage, at: at})
	defer srv.Close()
	out := t.TempDir()
	args := []string{
		"-project", "example-project", "-view", mixTestView, "-namespace", "dispatch-scratch", "-job", "tenfold", "-run", "run-7",
		"-from", winStart.Format(time.RFC3339), "-to", winStart.Add(time.Hour).Format(time.RFC3339),
		"-out", out, "-logging-api", srv.URL,
	}
	return out, jobFilesFetchCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{})
}

func TestJobFilesOfAPodsLogAreAllWholeOrNoneIsWritten(t *testing.T) {
	t.Parallel()
	step, want := jobFilesStep(t)
	var log bytes.Buffer
	log.WriteString("2026-12-31T10:00:00Z prepare: writing its files\n")
	if err := frameStepFiles(&log, step, "run-7", sortedKeys(want)); err != nil {
		t.Fatal(err)
	}
	log.WriteString("2026-12-31T10:00:01Z prepare: done\n")
	lines := strings.SplitAfter(log.String(), "\n")
	cuts := map[string]string{"an empty log": "", "a log of another run": strings.ReplaceAll(log.String(), " run-7 ", " run-8 "),
		"a line cut in its middle": log.String()[len(lines[0])+len(lines[1])/2:], "its last lines lost": strings.Join(lines[:len(lines)-3], "")}
	for n := 2; n < len(lines); n++ {
		cuts["its first "+strconv.Itoa(n)+" lines lost"] = strings.Join(lines[n:], "")
	}
	for name, cut := range cuts {
		out := filepath.Join(t.TempDir(), "out")
		if err := jobFilesOfLog(cut, "run-7", out); err == nil {
			t.Errorf("%s is taken as whole", name)
		}
		if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s leaves files in %s: %v", name, out, err)
		}
	}
	for name, whole := range map[string]string{"the whole log": log.String(), "the log less a line before the files": strings.Join(lines[1:], "")} {
		out := t.TempDir()
		if err := jobFilesOfLog(whole, "run-7", out); err != nil {
			t.Errorf("%s is refused: %v", name, err)
		}
		for file, b := range want {
			if got, err := os.ReadFile(filepath.Join(out, file)); err != nil || !bytes.Equal(got, b) {
				t.Errorf("%s gives %s as %d bytes, want %d: %v", name, file, len(got), len(b), err)
			}
		}
	}
}

func jobFilesStep(t *testing.T) (dir string, want map[string][]byte) {
	t.Helper()
	dir = t.TempDir()
	want = map[string][]byte{}
	big := make([]byte, 3*jobFileChunkBytes+17)
	for i := range big {
		big[i] = byte(i*31 + 7)
	}
	want["judge-input.json"] = big
	want["final-metrics-10.0.0.1.log"] = []byte("envoy_dispatch_http_request_duration_seconds_count 123\n")
	for name, b := range want {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, want
}

// TestJobFilesRoundTripsThroughCloudLogging: job-files frames the step's files, a fake Cloud
// Logging holds the lines out of order and across two pages, and job-files-fetch gives back the
// same bytes. Each of cluster.sh's three framing calls, run as shell, frames under the name of
// a run-job --own-names Job, which the campaign fetches by, and under the generated run id
// without one.
//
//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles in job_files.go), whose idle connections another test's httptest.Server.Close closes.
func TestJobFilesRoundTripsThroughCloudLogging(t *testing.T) {
	if os.Getenv("LOADTEST_JOB_FILES_PROCESS") == "1" {
		at := slices.Index(os.Args, "--")
		if at < 0 {
			t.Fatal("the shell producer supplied no loadgen command")
		}
		code, _ := runLoadgen(os.Args[at+1:], os.Stdout, os.Stderr)
		os.Exit(code)
	}

	step, want := jobFilesStep(t)
	lines := frameToLines(t, step, "run-7", "judge-input.json", "final-metrics-10.0.0.1.log")
	slices.Reverse(lines)

	out, err := jobFilesFetchLines(t, lines, 3)
	if err != nil {
		t.Fatalf("job-files-fetch: %v", err)
	}
	for name, b := range want {
		got, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatalf("job-files-fetch wrote no %s: %v", name, err)
		}
		if !bytes.Equal(got, b) {
			t.Errorf("%s came back as %d bytes, want the %d it was framed from", name, len(got), len(b))
		}
	}

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const produce = `if [ -n "$2" ]; then
  export LOADTEST_RUN_NAME=$2
else
  unset LOADTEST_RUN_NAME
fi
source cluster/cluster.sh
[ -n "$2" ] || unset RUN_NAME
CLUSTER_ROOT=$1/runs
set_run "lt-$(date -u +%Y%m%dt%H%M%S)-$(random_hex 2)"
mkdir -p "$RUN_DIR"
printf '%s\n' "$RUN" >"$1/generated-run"
export JOB_FILES_WORK=$1/work
runner_exec() {
  [ "$1" != -t ] || shift 2
  local arg args=()
  for arg in "$@"; do args+=("${arg//\/work/$JOB_FILES_WORK}"); done
  "${args[@]}"
}
runner_put() { cp -- "$1" "${2//\/work/$JOB_FILES_WORK}"; }
CMD=shape
case $3 in
  step_job_files)
    step_job_files shape judge-input.json final-metrics-10.0.0.1.log
    ;;
  replay_judge)
    printf '{}\n' >"$STATE"
    replay_judge shape /work/steps/shape/mix-2026-11-30.json
    ;;
  prepare_ship)
    CMD=prepare COPY_DIR=/work/steps/shape
    cp -- "$JOB_FILES_WORK/steps/shape/instance.json" "$RUN_DIR/instance.json"
    printf '%s\n' '{"restore":{"snapshot":"2026-11-30T11:00:00Z","build_started_at":"2026-11-30T11:30:00Z"},"dispatch_env":{}}' >"$STATE"
    OPT[guard-sql]=$1/guard.sql
    SCRATCH_STEPS='[]' SCRATCH_SIZE=123 PREPARE_GRAPH_DROP='[]' PREPARE_SEED_FIXTURE=null
    PREPARE_DISK='{}' PREPARE_BEFORE_WRITES='[]'
    SCRATCH_SETTINGS='{}' SCRATCH_TRACK_IO='{}'
    PREPARE_LARGEST_GRAPH=null PREPARE_LARGEST_GRAPH_NOTE=""
    PREPARE_DATABASES='["dispatch"]' SCRATCH_FROZEN_AT=2026-11-30T12:00:00Z
    PREPARE_SEARCH_ITEMS='{"rows":{},"eligible":{},"queued":{}}'
    PREPARE_SEARCH_INDEX='CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)'
    PREPARE_SEARCH_NEXT=f PREPARE_SEARCH_OLD=f PREPARE_SEARCH_BUILD='{"outcome":"none","line":null,"failures":[]}'
    PREPARE_MARK='{}' PREPARE_GUARD_BEFORE=passed PREPARE_GUARD_AFTER=passed
    PREPARE_GRAPH_BUILD_TIMEOUT=20h PREPARE_FIRST_COUNT=null
    prepare_ship
    ;;
esac`
	for _, producer := range []struct {
		name  string
		files []string
	}{
		{"step_job_files", []string{"judge-input.json", "final-metrics-10.0.0.1.log"}},
		{"replay_judge", []string{"judge-input.json", "meta.json", "summary.json", "census-copy.md"}},
		{"prepare_ship", []string{"instance.json", "copy.json", "hnsw-m1.json", "hnsw-m10.json", "prepare.json", "census-copy.md"}},
	} {
		t.Run(producer.name, func(t *testing.T) {
			for _, naming := range []struct {
				name string
				job  string
			}{
				{"named", "campaign-shape"},
				{"unnamed", ""},
			} {
				t.Run(naming.name, func(t *testing.T) {
					root := t.TempDir()
					step := filepath.Join(root, "work", "steps", "shape")
					if err := os.MkdirAll(step, 0o700); err != nil {
						t.Fatal(err)
					}
					if producer.name == "replay_judge" {
						if err := os.CopyFS(step, os.DirFS(judgeInputFixture(t))); err != nil {
							t.Fatal(err)
						}
					}
					for name, b := range map[string][]byte{
						"judge-input.json":           want["judge-input.json"],
						"final-metrics-10.0.0.1.log": want["final-metrics-10.0.0.1.log"],
						"instance.json":              []byte(`{"name":"example-copy"}`),
						"copy.json":                  []byte("{}\n"),
						"hnsw-m1.json":               []byte("{}\n"),
						"hnsw-m10.json":              []byte("{}\n"),
						"census-copy.md":             want["judge-input.json"],
					} {
						if err := os.WriteFile(filepath.Join(step, name), b, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.WriteFile(filepath.Join(root, "guard.sql"), []byte("select true;\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					loadgen := "#!/usr/bin/env bash\nexec \"$JOB_FILES_TEST_BINARY\" -test.run '^TestJobFilesRoundTripsThroughCloudLogging$' -- \"$@\"\n"
					if err := os.WriteFile(filepath.Join(root, "work", "loadgen"), []byte(loadgen), 0o700); err != nil {
						t.Fatal(err)
					}
					cmd := exec.Command("bash", "-c", produce, "job-files", root, naming.job, producer.name)
					cmd.Env = append(os.Environ(), "LOADTEST_JOB_FILES_PROCESS=1", "JOB_FILES_TEST_BINARY="+binary,
						"DISPATCH_TEST_DATABASE_URL=", "DISPATCH_TEST_DATABASE_URL_FROM=")
					var stdout, stderr bytes.Buffer
					cmd.Stdout, cmd.Stderr = &stdout, &stderr
					if err := cmd.Run(); err != nil {
						t.Fatalf("%s: %v\n%s", producer.name, err, &stderr)
					}
					generated, err := os.ReadFile(filepath.Join(root, "generated-run"))
					if err != nil {
						t.Fatal(err)
					}
					run := strings.TrimSpace(string(generated))
					if !strings.HasPrefix(run, "lt-") || run == naming.job {
						t.Fatalf("the generated run %q is not distinct from Job %q", run, naming.job)
					}
					if naming.job != "" {
						run = naming.job
					}
					lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
					slices.Reverse(lines)
					srv := httptest.NewServer(&fakeJobLogging{lines: lines, maxPage: 3, at: winStart.Add(30 * time.Minute)})
					defer srv.Close()
					out := t.TempDir()
					args := []string{
						"-project", "example-project", "-view", mixTestView, "-namespace", "dispatch-scratch", "-job", "campaign-shape", "-run", run,
						"-from", winStart.Format(time.RFC3339), "-to", winStart.Add(time.Hour).Format(time.RFC3339),
						"-out", out, "-logging-api", srv.URL,
					}
					if err := jobFilesFetchCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{}); err != nil {
						t.Fatalf("job-files-fetch: %v", err)
					}
					for _, name := range producer.files {
						want, err := os.ReadFile(filepath.Join(step, name))
						if err != nil {
							t.Fatal(err)
						}
						got, err := os.ReadFile(filepath.Join(out, name))
						if err != nil {
							t.Errorf("job-files-fetch -run %s wrote no %s: %v", run, name, err)
						} else if !bytes.Equal(got, want) {
							t.Errorf("%s came back as %d bytes, want the %d shipped bytes", name, len(got), len(want))
						}
					}
				})
			}
		})
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles in job_files.go), whose idle connections another test's httptest.Server.Close closes.
func TestJobFilesFetchRefusesADroppedChunkByName(t *testing.T) {
	step, _ := jobFilesStep(t)
	lines := frameToLines(t, step, "run-7", "judge-input.json", "final-metrics-10.0.0.1.log")
	var kept []string
	dropped := false
	for _, line := range lines {
		if !dropped && strings.HasPrefix(line, "loadtest-file run-7 judge-input.json 2/") {
			dropped = true
			continue
		}
		kept = append(kept, line)
	}
	if !dropped {
		t.Fatal("found no chunk 2 of judge-input.json to drop")
	}
	out, err := jobFilesFetchLines(t, kept, 0)
	if err == nil || !strings.Contains(err.Error(), "judge-input.json") || !strings.Contains(err.Error(), "chunk 2") {
		t.Fatalf("a dropped chunk was refused with %v, want it named with judge-input.json and chunk 2", err)
	}
	if _, statErr := os.Stat(filepath.Join(out, "judge-input.json")); statErr == nil {
		t.Error("the file with a dropped chunk was written anyway")
	}
	if _, statErr := os.Stat(filepath.Join(out, "final-metrics-10.0.0.1.log")); statErr != nil {
		t.Error("the whole file was not written beside the refused one")
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles in job_files.go), whose idle connections another test's httptest.Server.Close closes.
func TestJobFilesFetchRefusesAWrongSha256ByName(t *testing.T) {
	step, _ := jobFilesStep(t)
	lines := frameToLines(t, step, "run-7", "final-metrics-10.0.0.1.log")
	for i, line := range lines {
		if fields := strings.Fields(line); len(fields) == 7 && fields[3] == "begin" {
			fields[5] = strings.Repeat("0", len(fields[5]))
			lines[i] = strings.Join(fields, " ")
		}
	}
	out, err := jobFilesFetchLines(t, lines, 0)
	if err == nil || !strings.Contains(err.Error(), "final-metrics-10.0.0.1.log") || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("a wrong sha256 was refused with %v, want it named with the file and sha256", err)
	}
	if _, statErr := os.Stat(filepath.Join(out, "final-metrics-10.0.0.1.log")); statErr == nil {
		t.Error("the file with a wrong sha256 was written anyway")
	}
}

func TestJobFilesRefusesANameOutsideTheStep(t *testing.T) {
	t.Parallel()
	step := t.TempDir()
	for _, name := range []string{"../secret", "/etc/passwd", "sub/../../escape"} {
		if err := frameStepFile(&bytes.Buffer{}, step, "run-7", name); err == nil {
			t.Errorf("job-files framed %q, a name outside the step directory", name)
		}
	}
}

func loadgenProcess(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, args...)
	cmd.Env = append(os.Environ(), testLoadgenEnv+"=1")
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &said
	err = cmd.Run()
	return out.String(), said.String(), err
}

func savedTree(t *testing.T) (dir, held string, files map[string][]byte) {
	t.Helper()
	dir, held = t.TempDir(), filepath.Join(t.TempDir(), "held")
	record := make([]byte, 3*jobFileChunkBytes+17)
	for i := range record {
		record[i] = byte(i*31 + 7)
	}
	files = map[string][]byte{
		"shape/judge-input.json":              []byte("the input\n"),
		"prewarm-stop/prewarm-rate-stop.json": record,
		"prewarm-stop/search-records.csv":     bytes.Repeat([]byte("a line\n"), 30000),
		"prewarm-stop/judge-input.json":       []byte("cut in the log\n"),
		"prewarm-stop/pool-words.json":        []byte("the words of a search\n"),
		"prewarm-stop/two words.txt":          []byte("no one token\n"),
		"prewarm-stop/final-metrics-a.log":    bytes.Repeat([]byte("a request of someone\n"), 90000),
		"prewarm-stop/phase/summary.json":     []byte("a listed name in a directory of its own\n"),
	}
	for name, b := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lines := frameToLines(t, filepath.Join(dir, "shape"), "run-7", "judge-input.json")
	cut := frameToLines(t, dir, "run-7", "prewarm-stop/judge-input.json")
	if err := os.WriteFile(held, []byte(strings.Join(append(lines, cut[:1]...), "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, held, files
}

// TestJobFilesOfATreeWritesListedFilesWithinItsBounds: job-files -tree frames the files below a directory
// whose names may go to the log and that the log does not hold, the smallest first, within its bounds in
// bytes and in time. files.json names every file with its bytes and its sha256, and why one was left out;
// nothing of a file whose name is not on the list is written. job-files-fetch gives the framed ones back
// below -out, byte for byte.
//
//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles in job_files.go), whose idle connections another test's httptest.Server.Close closes.
func TestJobFilesOfATreeWritesListedFilesWithinItsBounds(t *testing.T) {
	const late, unhashed = "left out: -max-time 1ns had passed", "; its sha256 is not known: -max-time 1ns had passed"
	unlisted := map[string]string{
		"steps/prewarm-stop/pool-words.json":     "left out: " + stepFileNotListed,
		"steps/prewarm-stop/two words.txt":       "left out: " + stepFileNotListed,
		"steps/prewarm-stop/final-metrics-a.log": "left out: " + stepFileNotListed + ": it holds a Dispatch pod's whole log",
		"steps/prewarm-stop/phase/summary.json":  "left out: " + stepFileNotListed + ": it holds the files of the pre-window phase's replay",
	}
	within, outside := maps.Clone(unlisted), map[string]string{}
	for name, why := range unlisted {
		outside[name] = why + unhashed
	}
	maps.Copy(within, map[string]string{
		"steps/shape/judge-input.json":              "held as judge-input.json",
		"steps/prewarm-stop/judge-input.json":       "framed",
		"steps/prewarm-stop/prewarm-rate-stop.json": "framed",
		"steps/prewarm-stop/search-records.csv":     "left out: its 210000 bytes are over the 12512 left of -max-bytes 160000",
	})
	maps.Copy(outside, map[string]string{
		"steps/shape/judge-input.json":              late,
		"steps/prewarm-stop/judge-input.json":       late,
		"steps/prewarm-stop/prewarm-rate-stop.json": late,
		"steps/prewarm-stop/search-records.csv":     late,
	})
	for _, tc := range []struct {
		name, bound string
		want        map[string]string
	}{{"bytes", "1m", within}, {"time", "1ns", outside}} {
		t.Run(tc.name, func(t *testing.T) {
			dir, held, files := savedTree(t)
			framed, said, err := loadgenProcess(t, "job-files", "-tree", dir, "-prefix", "steps", "-held", held, "-max-bytes", "160000", "-max-time", tc.bound, "-run", "run-7")
			if err != nil {
				t.Fatalf("job-files -tree ended with %v: %s", err, said)
			}
			out, err := jobFilesFetchLines(t, strings.Split(strings.TrimRight(framed, "\n"), "\n"), 3)
			if err != nil {
				t.Fatalf("job-files-fetch: %v", err)
			}
			rec, _, err := readStepFile[struct {
				Files []struct {
					Name    string `json:"name"`
					Bytes   int64  `json:"bytes"`
					SHA256  string `json:"sha256"`
					HeldAs  string `json:"held_as"`
					LeftOut string `json:"left_out"`
				} `json:"files"`
			}](filepath.Join(out, "steps", "files.json"), "list", "job-files' list", false)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, f := range rec.Files {
				want := files[strings.TrimPrefix(f.Name, "steps/")]
				if f.Bytes != int64(len(want)) {
					t.Errorf("files.json gives %s %d bytes, want %d", f.Name, f.Bytes, len(want))
				}
				if f.SHA256 != sha256Hex(want) && (f.SHA256 != "" || !strings.Contains(f.LeftOut, "had passed") && !strings.Contains(f.LeftOut, "-max-bytes")) {
					t.Errorf("files.json gives %s the sha256 %q, want its own", f.Name, f.SHA256)
				}
				b, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(f.Name)))
				switch {
				case err == nil && f.HeldAs == "" && f.LeftOut == "":
					got[f.Name] = "framed"
					if !bytes.Equal(b, want) {
						t.Errorf("%s came back as %d bytes, want the %d of the tree", f.Name, len(b), len(want))
					}
				case err == nil:
					t.Errorf("%s was framed, and files.json holds %+v of it", f.Name, f)
				case f.HeldAs != "":
					got[f.Name] = "held as " + f.HeldAs
				default:
					got[f.Name] = "left out: " + f.LeftOut
					if chunk := base64.StdEncoding.EncodeToString(want[:min(len(want), 12)]); strings.Contains(framed, chunk) {
						t.Errorf("%s was left out, and the log carries its first bytes", f.Name)
					}
					if listed := !strings.HasPrefix(f.LeftOut, stepFileNotListed); listed != strings.Contains(said, f.Name+": "+f.LeftOut) {
						t.Errorf("job-files says of %s, left out since %q: %s; want a listed file named and an unlisted one counted", f.Name, f.LeftOut, said)
					}
				}
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("files.json holds\n%v\nwant\n%v", got, tc.want)
			}
			if want := "4 files are not on the list"; !strings.Contains(said, want) {
				t.Errorf("job-files does not say %q: %s", want, said)
			}
		})
	}
}

func TestJobFilesOfATreeRefusesWhatItCannotBound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	whole := []string{"-tree", dir, "-prefix", "steps", "-max-bytes", "10", "-max-time", "1s", "-run", "run-7"}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no bound in bytes":     {dropFlags(whole, "-max-bytes"), "-max-bytes"},
		"no bound in time":      {dropFlags(whole, "-max-time"), "-max-time"},
		"no prefix":             {dropFlags(whole, "-prefix"), "-prefix"},
		"a prefix that escapes": {append(dropFlags(whole, "-prefix"), "-prefix", "../steps"), "-prefix"},
		"a file beside a tree":  {append(slices.Clone(whole), "judge-input.json"), "judge-input.json"},
		"a step beside a tree":  {append([]string{"-step", dir}, whole...), "-step"},
		"a bound with no tree":  {[]string{"-step", dir, "-run", "run-7", "-max-bytes", "10", "judge-input.json"}, "-tree"},
		"a tree that is absent": {append(dropFlags(whole, "-tree"), "-tree", filepath.Join(dir, "absent")), "absent"},
	} {
		if framed, said, err := loadgenProcess(t, append([]string{"job-files"}, tc.args...)...); err == nil || framed != "" || !strings.Contains(said, tc.want) {
			t.Errorf("%s: job-files ended with %v, framed %q and said %q, want it refused naming %s", name, err, framed, said, tc.want)
		}
	}
}

const pgPrivateLogFixture = `2026-12-01 11:59:59.999 UTC [1] LOG:  duration: 9000.000 ms  statement: COMMIT /* PRIVATE_BEFORE_MARKER */
2026-12-01 12:00:00.000 UTC [1] PRIVATE_APPLICATION_MARKER LOG:  duration: 1000.000 ms  statement: COMMIT /* PRIVATE_COMMIT_MARKER */
2026-12-01 12:00:30.000 UTC [1] LOG:  duration: 999.999 ms  statement: COMMIT /* PRIVATE_THRESHOLD_MARKER */
2026-12-01 12:00:59.999 UTC [2] LOG:  duration: 2000.500 ms  execute PRIVATE_PREPARED_MARKER: 
	INSERT INTO private_rows (body)
	VALUES ('PRIVATE_LITERAL_MARKER')
2026-12-01 12:00:59.999 UTC [2] DETAIL:  Parameters: $1 = 'PRIVATE_BIND_MARKER'
2026-12-01 12:01:00.000 UTC [3] LOG:  duration: 3000.000 ms  statement: UPDATE private_rows SET body = 'PRIVATE_UPDATE_MARKER'
2026-12-01 12:01:10.000 UTC [4] LOG:  duration: 1100.000 ms  statement: SELECT 'PRIVATE_SELECT_MARKER'
2026-12-01 12:01:20.000 UTC [4] LOG:  duration: 1200.000 ms  statement: SELECT 'PRIVATE_SELECT_MARKER'
2026-12-01 12:01:30.000 UTC [5] LOG:  duration: 4000.000 ms  statement: END /* PRIVATE_END_MARKER */
2026-12-01 12:01:50.000 UTC [6] LOG:  duration: 1800.000 ms  statement: VACUUM private_rows /* PRIVATE_OTHER_MARKER */
2026-12-01 12:02:00.000 UTC [7] LOG:  duration: 5000.000 ms  statement: DELETE FROM private_rows WHERE body = 'PRIVATE_DELETE_MARKER'
2026-12-01 12:02:10.000 UTC [8] LOG:  duration: 1600.000 ms  execute <unnamed>: -- PRIVATE_COMMENT_MARKER
	SELECT 'PRIVATE_CONTINUATION_MARKER'
2026-12-01 12:02:20.000 UTC [9] ERROR:  PRIVATE_ERROR_MARKER
2026-12-01 12:02:21.000 UTC [9] DETAIL:  PRIVATE_DETAIL_MARKER
2026-12-01 12:02:22.000 UTC [9] CONTEXT:  PRIVATE_CONTEXT_MARKER
2026-12-01 12:03:00.000 UTC [1] LOG:  duration: 8000.000 ms  statement: COMMIT /* PRIVATE_AFTER_MARKER */
`

func pgExportContainsPrivateText(b []byte) bool {
	return bytes.Contains(b, []byte("PRIVATE_")) || bytes.Contains(b, []byte("private_rows"))
}

func framePGJudgeInput(t *testing.T, step string) judgeInput {
	t.Helper()
	if err := runJudgeInput([]string{"-step", step}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	summary, err := os.ReadFile(filepath.Join(step, judgeInputFile))
	if err != nil {
		t.Fatal(err)
	}
	if pgExportContainsPrivateText(summary) {
		t.Error("judge-input exported private PostgreSQL text")
	}
	var framed bytes.Buffer
	if err := frameStepFile(&framed, step, "pg-proof", judgeInputFile); err != nil {
		t.Fatal(err)
	}
	if pgExportContainsPrivateText(framed.Bytes()) {
		t.Error("job-files framing exported private PostgreSQL text")
	}
	assembler := newFileAssembler()
	for _, line := range strings.Split(framed.String(), "\n") {
		assembler.line("pg-proof", line)
	}
	files, refused := assembler.assemble()
	if len(refused) != 0 || len(files) != 1 || !bytes.Equal(files[judgeInputFile], summary) {
		t.Fatalf("framed judge input did not round trip: %v", refused)
	}
	if pgExportContainsPrivateText(files[judgeInputFile]) {
		t.Error("decoded job-files chunks exported private PostgreSQL text")
	}
	exported := t.TempDir()
	if err := os.WriteFile(filepath.Join(exported, judgeInputFile), files[judgeInputFile], 0o600); err != nil {
		t.Fatal(err)
	}
	in, _, err := readJudgeInput(exported)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestPGSummaryFramingPreservesMeasuresWithoutLogText(t *testing.T) {
	t.Parallel()
	ws := winStart
	minute := func(m int) time.Time { return ws.Add(time.Duration(m) * time.Minute) }
	wantWindow := map[string]pgSlowCount{
		"commit": {Count: 2, MaxMs: 4000, Minutes: []time.Time{minute(0), minute(1)}},
		"insert": {Count: 1, MaxMs: 2000.5, Minutes: []time.Time{minute(0)}},
		"update": {Count: 1, MaxMs: 3000, Minutes: []time.Time{minute(1)}},
		"delete": {Count: 1, MaxMs: 5000, Minutes: []time.Time{minute(2)}},
		"select": {Count: 3, MaxMs: 1600, Minutes: []time.Time{minute(1), minute(2)}},
		"other":  {Count: 1, MaxMs: 1800, Minutes: []time.Time{minute(1)}},
	}
	wantSeed := map[string]pgSlowCount{
		"commit": {Count: 1, MaxMs: 1000, Minutes: []time.Time{minute(0)}},
		"insert": {Count: 1, MaxMs: 2000.5, Minutes: []time.Time{minute(0)}},
		"update": {Minutes: []time.Time{}}, "delete": {Minutes: []time.Time{}},
		"select": {Minutes: []time.Time{}}, "other": {Minutes: []time.Time{}},
	}
	wantCopy := map[string]pgSlowCount{
		"commit": {Count: 1, MaxMs: 4000, Minutes: []time.Time{minute(1)}},
		"insert": {Minutes: []time.Time{}},
		"update": {Count: 1, MaxMs: 3000, Minutes: []time.Time{minute(1)}},
		"delete": {Minutes: []time.Time{}},
		"select": {Count: 2, MaxMs: 1200, Minutes: []time.Time{minute(1)}},
		"other":  {Count: 1, MaxMs: 1800, Minutes: []time.Time{minute(1)}},
	}
	for _, compressed := range []bool{false, true} {
		name := "plain"
		if compressed {
			name = "gzip-with-log-suffix"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := judgeInputFixture(t)
			meta, err := readStepMeta(dir)
			if err != nil {
				t.Fatal(err)
			}
			meta.WindowEnd = minute(3)
			writeJudgeStepJSON(t, dir, "meta.json", meta)
			for _, span := range []pgStageSpan{
				{Stage: "window", From: ws, To: minute(3), Log: pgLogFileName},
				{Stage: "seed", From: ws, To: minute(1), Log: "postgres-seed.log"},
				{Stage: "copy", From: minute(1), To: minute(2), Log: "postgres-copy.log"},
			} {
				writeJudgeStepJSON(t, dir, pgStageSpanFile(span.Stage), span)
				writePGTestLog(t, dir, span.Log, []byte(pgPrivateLogFixture), compressed)
			}
			raw := readStepDiskStalls(dir, meta, ws, minute(3))
			in := framePGJudgeInput(t, dir)
			if in.DiskStalls == nil || !reflect.DeepEqual(in.DiskStalls, raw) {
				t.Fatal("framing changed the reduced PostgreSQL readings")
			}
			assertPGSlowCounts(t, in.DiskStalls.SlowStatements, wantWindow)
			if len(in.DiskStalls.Stages) != 2 {
				t.Fatalf("got %d stage summaries, want seed and copy", len(in.DiskStalls.Stages))
			}
			for _, stage := range in.DiskStalls.Stages {
				switch stage.Stage {
				case "seed":
					if !stage.From.Equal(ws) || !stage.To.Equal(minute(1)) {
						t.Error("seed summary changed its span")
					}
					assertPGSlowCounts(t, stage.Slow, wantSeed)
				case "copy":
					if !stage.From.Equal(minute(1)) || !stage.To.Equal(minute(2)) {
						t.Error("copy summary changed its span")
					}
					assertPGSlowCounts(t, stage.Slow, wantCopy)
				default:
					t.Fatalf("unexpected stage %q", stage.Stage)
				}
			}
			window := reportWindow{From: ws, To: minute(3)}
			rawMeasures := diskStallMeasures(raw, nil, "", window)
			exportedMeasures := diskStallMeasures(in.DiskStalls, nil, "", in.Measured)
			if !reflect.DeepEqual(exportedMeasures, rawMeasures) {
				t.Error("the exported summary changed PostgreSQL measures")
			}
			var passthrough bytes.Buffer
			if err := frameStepFile(&passthrough, dir, "raw-control", pgLogFileName); err != nil {
				t.Fatal(err)
			}
			assembler := newFileAssembler()
			for _, line := range strings.Split(passthrough.String(), "\n") {
				assembler.line("raw-control", line)
			}
			files, refused := assembler.assemble()
			if len(refused) != 0 {
				t.Fatal(refused)
			}
			decoded := files[pgLogFileName]
			if compressed {
				z, err := gzip.NewReader(bytes.NewReader(decoded))
				if err != nil {
					t.Fatal(err)
				}
				var b bytes.Buffer
				if _, err := b.ReadFrom(z); err != nil {
					t.Fatal(err)
				}
				if err := z.Close(); err != nil {
					t.Fatal(err)
				}
				decoded = b.Bytes()
			}
			if !pgExportContainsPrivateText(decoded) {
				t.Error("the leakage control did not detect framed raw PostgreSQL text")
			}
		})
	}
}

func TestPGSummaryFramingKeepsFailedCoverageUnmeasured(t *testing.T) {
	t.Parallel()
	valid := "2026-12-01 12:00:00.000 UTC [1] LOG:  duration: 1500.000 ms  statement: COMMIT\n"
	malformed := "2026-12-01 12:00:01.000 UTC [2] LOG:  duration: PRIVATE_DURATION_MARKER ms  statement: SELECT 'PRIVATE_SQL_MARKER'\n"
	badZone := "2026-12-01 12:00:01.000 PRIVATE_ZONE_MARKER [2] LOG:  duration: 1500.000 ms  statement: SELECT 'PRIVATE_SQL_MARKER'\n"
	for _, c := range []struct {
		name, log, reason string
		missingLog        bool
		missingSpan       bool
		truncate          bool
		oversize          bool
	}{
		{name: "malformed-duration", log: valid + malformed},
		{name: "private-zone", log: valid + badZone},
		{name: "negative-duration", log: valid + strings.ReplaceAll(malformed, "PRIVATE_DURATION_MARKER", "-1")},
		{name: "nan-duration", log: valid + strings.ReplaceAll(malformed, "PRIVATE_DURATION_MARKER", "NaN")},
		{name: "infinite-duration", log: valid + strings.ReplaceAll(malformed, "PRIVATE_DURATION_MARKER", "+Inf")},
		{name: "truncated-gzip", log: valid + pgPrivateLogFixture, truncate: true},
		{name: "oversize-line", log: valid + "PRIVATE_OVERSIZE_MARKER", oversize: true},
		{name: "missing-log", missingLog: true},
		{name: "missing-span", missingLog: true, missingSpan: true},
		{name: "failed-follow", reason: "the follower ended before the stage's end", missingLog: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := judgeInputFixture(t)
			if !c.missingSpan {
				writeJudgeStepJSON(t, dir, pgStageSpanFile("window"), pgStageSpan{Stage: "window", From: winStart, To: winStart.Add(30 * time.Minute), Log: pgLogFileName, Reason: c.reason})
				writeJudgeStepJSON(t, dir, pgStageSpanFile("copy"), pgStageSpan{Stage: "copy", From: winStart, To: winStart.Add(30 * time.Minute), Log: "postgres-copy.log", Reason: c.reason})
			}
			if !c.missingLog {
				for _, name := range []string{pgLogFileName, "postgres-copy.log"} {
					writePGTestLog(t, dir, name, []byte(c.log), c.truncate)
					if c.truncate {
						b, err := os.ReadFile(filepath.Join(dir, name))
						if err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(dir, name), b[:len(b)-4], 0o600); err != nil {
							t.Fatal(err)
						}
					}
					if c.oversize {
						if err := os.Truncate(filepath.Join(dir, name), int64(len(c.log)+pgLogLineMax)); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			in := framePGJudgeInput(t, dir)
			if in.DiskStalls == nil {
				t.Fatal("the judge input lost coverage reasons")
			}
			if s := in.DiskStalls.SlowStatements; s.Reason == "" || s.Commits.Count != 0 || s.Verbs != nil {
				t.Error("a failed read kept partial window counts")
			}
			ms := diskStallMeasures(in.DiskStalls, nil, "", in.Measured)
			for _, prefix := range []string{"", "seed.", "copy."} {
				for _, suffix := range []string{"db.slow_commits", "db.slow_writes.insert", "db.slow_writes.update", "db.slow_writes.delete", "db.slow_writes.select", "db.slow_writes.other"} {
					m := measureByID(t, ms, prefix+suffix)
					if m.Value != nil || m.State != measureUnmeasured || m.Gated || m.Reason == "" {
						t.Errorf("%s fabricated measured evidence from failed coverage", m.ID)
					}
					if c.reason != "" && prefix != "seed." && m.Reason != c.reason {
						t.Errorf("%s lost its known coverage reason", m.ID)
					}
				}
			}
		})
	}
}

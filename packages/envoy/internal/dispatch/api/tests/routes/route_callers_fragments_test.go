//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

func callerFragmentOf(mounts ...callerMountAnswers) callerAnswers {
	return callerAnswers{BaseCommit: strings.Repeat("a1", 20), Command: callerCaptureCommand(""), Callers: callerEntries()[:1], Mounts: mounts}
}

func callerRefusedMount(pattern string) callerMountAnswers {
	return callerMountAnswers{Method: http.MethodGet, Pattern: pattern, Hooks: callerfixture.CallerSetting(false), Answers: map[string]string{callerfixture.CapturedCallers()[0].Id: "401"}}
}

func callerFragmentFolder(t *testing.T, files map[string]callerAnswers) string {
	t.Helper()
	folder := t.TempDir()
	for name, table := range files {
		if err := os.WriteFile(filepath.Join(folder, name), table.encoded(t), 0o644); err != nil {
			t.Fatalf("write the fragment %s: %v", name, err)
		}
	}
	return folder
}

func mustReadCallerFragments(t *testing.T, folder string) callerRecording {
	t.Helper()
	fragments, err := callerFragments(folder)
	if err != nil {
		t.Fatal(err)
	}
	return fragments
}

func TestANewModulesCallerFragmentIsReadByItsFolder(t *testing.T) {
	t.Parallel()
	asks, checks, posts := callerRefusedMount("/api/v2/asks"), callerRefusedMount("/api/v2/checks"), callerRefusedMount("/api/v2/comments")
	folder := callerFragmentFolder(t, map[string]callerAnswers{"posts.json": callerFragmentOf(posts), "asks.json": callerFragmentOf(asks)})
	holds := func(want callerRecording) {
		t.Helper()
		if recording := mustReadCallerFragments(t, folder); !reflect.DeepEqual(recording, want) {
			t.Errorf("the folder holds %+v, want %+v", recording, want)
		}
	}
	held := callerRecording{
		{filepath.Join(folder, "asks.json"), callerFragmentOf(asks)},
		{filepath.Join(folder, "posts.json"), callerFragmentOf(posts)},
	}
	holds(held)
	added := callerFragment{filepath.Join(folder, "checks.json"), callerFragmentOf(checks)}
	if err := os.WriteFile(added.path, added.encoded(t), 0o644); err != nil {
		t.Fatal(err)
	}
	holds(slices.Insert(held, 1, added))
}

// A file that the encoder would write with other bytes changes lines that no capture changed.
func TestEachCommittedCallerFragmentHoldsTheBytesOfTheEncoder(t *testing.T) {
	t.Parallel()
	for _, fragment := range readCallerAnswers(t) {
		held, err := os.ReadFile(fragment.path)
		if err != nil {
			t.Fatal(err)
		}
		if written := fragment.encoded(t); !bytes.Equal(written, held) {
			t.Errorf("%s is written with other bytes than it holds", fragment.path)
		}
	}
}

func TestTwoCallerFragmentsMayNotHoldOneMount(t *testing.T) {
	t.Parallel()
	held := callerRefusedMount("/api/v2/asks")
	for _, row := range []struct {
		name  string
		other func(mount *callerMountAnswers)
		twice bool
	}{
		{"the same mount", func(*callerMountAnswers) {}, true},
		{"the same mount with another caller's answer", func(mount *callerMountAnswers) { mount.Answers = map[string]string{"cookie": "200"} }, true},
		{"another version", func(mount *callerMountAnswers) { mount.Pattern = "/api/v1/asks" }, false},
		{"another method", func(mount *callerMountAnswers) { mount.Method = http.MethodPost }, false},
		{"test hooks on", func(mount *callerMountAnswers) { mount.Hooks = callerfixture.CallerSetting(true) }, false},
		{"projects public", func(mount *callerMountAnswers) {
			mount.Projects = callerServerProjectsSetting(callerfixture.CallerServer{Public: true})
		}, false},
		{"issue-create scope on", func(mount *callerMountAnswers) {
			mount.IssueCreateScope = callerServerIssueCreateScopeSetting(callerfixture.CallerServer{IssueCreateScope: true})
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			other := held
			row.other(&other)
			folder := callerFragmentFolder(t, map[string]callerAnswers{"asks.json": callerFragmentOf(held), "posts.json": callerFragmentOf(other)})
			_, err := callerFragments(folder)
			if !row.twice {
				if err != nil {
					t.Errorf("two different mounts are refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("a mount in two files is read")
			}
			for _, name := range []string{filepath.Join(folder, "asks.json"), filepath.Join(folder, "posts.json"), held.mounted().String()} {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("the refusal says %q, want it to name %s", err, name)
				}
			}
		})
	}
}

func TestCallerFragmentsNeedNotComeFromOneCapture(t *testing.T) {
	t.Parallel()
	asks, checks, posts := callerRefusedMount("/api/v2/asks"), callerRefusedMount("/api/v2/checks"), callerRefusedMount("/api/v2/comments")
	checks.Answers, posts.Answers = map[string]string{callerfixture.CapturedCallers()[0].Id: "403"}, map[string]string{callerfixture.CapturedCallers()[0].Id: "404"}
	module, moved := callerFragmentOf(checks), callerFragmentOf(posts)
	module.BaseCommit, module.Command = strings.Repeat("b2", 20), callerCaptureCommand("checks")
	moved.BaseCommit = strings.Repeat("c3", 20)
	moved.Command = strings.Replace(callerCaptureCommand("posts"), callerCapturePackage, "./internal/dispatch/api/another/", 1)
	moved.Callers = append(moved.Callers, callerEntry{ID: "retired", What: "a caller the test no longer sends"})
	recording, err := callerRecordingOf(callerFragmentFolder(t, map[string]callerAnswers{
		"asks.json": callerFragmentOf(asks), "checks.json": module, "posts.json": moved,
	}))
	if err != nil {
		t.Fatalf("the files of three captures are refused: %v", err)
	}
	got := map[string]int{}
	for row, answer := range recording.byRow(t) {
		got[row.pattern] = answer.Status
	}
	want := map[string]int{asks.Pattern: http.StatusUnauthorized, checks.Pattern: http.StatusForbidden, posts.Pattern: http.StatusNotFound}
	if !maps.Equal(got, want) {
		t.Errorf("the files of three captures answer %v, want %v", got, want)
	}
}

func TestACallerFragmentThatNamesNoCaptureIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		spoil func(fragment *callerAnswers)
	}{
		{"no base commit", func(fragment *callerAnswers) { fragment.BaseCommit = "" }},
		{"a short hash", func(fragment *callerAnswers) { fragment.BaseCommit = fragment.BaseCommit[:12] }},
		{"a hash in capitals", func(fragment *callerAnswers) { fragment.BaseCommit = strings.ToUpper(fragment.BaseCommit) }},
		{"a branch", func(fragment *callerAnswers) { fragment.BaseCommit = "main" }},
		{"the hash of no commit", func(fragment *callerAnswers) { fragment.BaseCommit = strings.Repeat("0", 40) }},
		{"no command", func(fragment *callerAnswers) { fragment.Command = "" }},
		{"the command of another test", func(fragment *callerAnswers) {
			fragment.Command = strings.Replace(fragment.Command, "TestTheRouter", "TestAnotherRouter", 1)
		}},
		{"a command in another package", func(fragment *callerAnswers) {
			fragment.Command = strings.Replace(fragment.Command, callerCapturePackage, "./internal/broker/", 1)
		}},
		{"a command that captures nothing", func(fragment *callerAnswers) {
			fragment.Command = strings.TrimSuffix(fragment.Command, callerCaptureFlag)
		}},
		{"the capture of another module", func(fragment *callerAnswers) { fragment.Command = callerCaptureCommand("asks") }},
		{"an answered caller it does not describe", func(fragment *callerAnswers) { fragment.Callers = nil }},
		{"an answered caller described another way", func(fragment *callerAnswers) { fragment.Callers[0].What = "another credential" }},
		{"a caller described twice", func(fragment *callerAnswers) { fragment.Callers = slices.Repeat(fragment.Callers, 2) }},
		{"an answer to a caller the test does not send", func(fragment *callerAnswers) {
			fragment.Callers = append(fragment.Callers, callerEntry{ID: "retired", What: "a caller the test no longer sends"})
			fragment.Mounts[0].Answers["retired"] = "401"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			posts := callerFragmentOf(callerRefusedMount("/api/v2/comments"))
			row.spoil(&posts)
			folder := callerFragmentFolder(t, map[string]callerAnswers{"asks.json": callerFragmentOf(callerRefusedMount("/api/v2/asks")), "posts.json": posts})
			_, err := callerRecordingOf(folder)
			if err == nil {
				t.Fatal("the file's answers are read")
			}
			if said := err.Error(); !strings.Contains(said, filepath.Join(folder, "posts.json")) || strings.Contains(said, filepath.Join(folder, "asks.json")) {
				t.Errorf("the refusal says %q, want it to name posts.json alone", said)
			}
		})
	}
}

func TestACaptureOfOneModuleWritesItsFileAlone(t *testing.T) {
	t.Parallel()
	asks, posts := callerRefusedMount("/api/v2/asks"), callerRefusedMount("/api/v2/comments")
	before := callerFragmentOf(posts)
	folder := callerFragmentFolder(t, map[string]callerAnswers{"asks.json": callerFragmentOf(asks)})
	kept, err := json.MarshalIndent(before, "", "\t")
	if err != nil {
		t.Fatal(err)
	}
	asksPath, postsPath := filepath.Join(folder, "asks.json"), filepath.Join(folder, "posts.json")
	if err := os.WriteFile(postsPath, kept, 0o644); err != nil {
		t.Fatal(err)
	}
	asks.Answers, posts.Answers = map[string]string{callerfixture.CapturedCallers()[0].Id: "404"}, map[string]string{callerfixture.CapturedCallers()[0].Id: "403"}
	captured := func(mounts ...callerMountAnswers) callerAnswers {
		table := callerFragmentOf(mounts...)
		table.BaseCommit, table.Command = strings.Repeat("b2", 20), callerCaptureCommand("asks")
		return table
	}
	captured(asks, posts).Write(t, mustReadCallerFragments(t, folder), "asks")
	if raw, err := os.ReadFile(postsPath); err != nil || !bytes.Equal(raw, kept) {
		t.Errorf("a capture of asks leaves posts.json as %q (%v), want its bytes %q", raw, err, kept)
	}
	recording, err := callerRecordingOf(folder)
	if err != nil {
		t.Fatalf("the answers are refused after a capture of asks: %v", err)
	}
	if want := (callerRecording{{asksPath, captured(asks)}, {postsPath, before}}); !reflect.DeepEqual(recording, want) {
		t.Errorf("after a capture of asks the folder holds %+v, want %+v", recording, want)
	}
}

func TestACaptureOfNamedMountsWritesTheirRowsAlone(t *testing.T) {
	t.Parallel()
	asks, gone, posts, checks := callerRefusedMount("/api/v2/asks"), callerRefusedMount("/api/v1/asks"), callerRefusedMount("/api/v2/comments"), callerRefusedMount("/api/v2/checks")
	unsent := asks
	unsent.Projects = "public"
	gone.Answers = map[string]string{callerfixture.CapturedCallers()[0].Id: "401", callerfixture.CapturedCallers()[1].Id: "401"}
	before := callerFragmentOf(posts)
	folder := callerFragmentFolder(t, map[string]callerAnswers{"asks.json": callerFragmentOf(gone, asks, unsent)})
	kept, err := json.MarshalIndent(before, "", "\t")
	if err != nil {
		t.Fatal(err)
	}
	asksPath, checksPath, postsPath := filepath.Join(folder, "asks.json"), filepath.Join(folder, "checks.json"), filepath.Join(folder, "posts.json")
	unwritten := checks
	unwritten.Answers = map[string]string{}
	started, err := json.Marshal(map[string]any{"mounts": []callerMountAnswers{unwritten}})
	if err != nil {
		t.Fatal(err)
	}
	for path, raw := range map[string][]byte{postsPath: kept, checksPath: started} {
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	asks.Answers = map[string]string{callerfixture.CapturedCallers()[0].Id: "404", callerfixture.CapturedCallers()[1].Id: "403"}
	table := callerFragmentOf(asks, checks)
	table.Callers = callerEntries()[:2]
	table.BaseCommit, table.Command = strings.Repeat("b2", 20), callerMountsCommand([]string{"GET /api/v2/asks", "GET /api/v2/checks"})
	held, owed := mustReadCallerFragments(t, folder), callerFragmentOf(asks, checks, posts)
	if rows, routes := held.gone(owed, ""); rows != 2 || !slices.Equal(routes, []string{"GET /api/v1/asks"}) {
		t.Errorf("a capture counts %d rows of the routes %q that are gone, want 2 of GET /api/v1/asks", rows, routes)
	}
	if rows, routes := held.gone(owed, "posts"); rows != 0 || len(routes) > 0 {
		t.Errorf("a capture of posts counts %d rows of the routes %q that are gone, want none", rows, routes)
	}
	table.recorded(held, owed).Write(t)
	if raw, err := os.ReadFile(postsPath); err != nil || !bytes.Equal(raw, kept) {
		t.Errorf("a capture of two other mounts leaves posts.json as %q (%v), want its bytes %q", raw, err, kept)
	}
	recording, err := callerRecordingOf(folder)
	if err != nil {
		t.Fatalf("the answers are refused after a capture of two mounts: %v", err)
	}
	changed, added := callerFragmentOf(asks, unsent), callerFragmentOf(checks)
	changed.Callers, added.Callers = table.Callers, table.Callers
	added.BaseCommit, added.Command = table.BaseCommit, table.Command
	if want := (callerRecording{{asksPath, changed}, {checksPath, added}, {postsPath, before}}); !reflect.DeepEqual(recording, want) {
		t.Errorf("after a capture of two mounts the folder holds %+v, want %+v", recording, want)
	}
}

func TestACaptureRefusesAMountThatNoDeployedRouteHas(t *testing.T) {
	t.Parallel()
	asks, posts := callerfixture.CallerMount{Method: http.MethodGet, Pattern: "/api/v2/asks"}, callerfixture.CallerMount{Method: http.MethodPost, Pattern: "/api/v2/comments"}
	mounts := []callerfixture.CallerMount{asks, posts}
	for names, want := range map[string][]string{
		"":                                    {asks.Name(), posts.Name()},
		posts.Name():                          {posts.Name()},
		posts.Name() + "," + asks.Name():      {posts.Name(), asks.Name()},
		asks.Name() + ",GET /api/v2/comments": nil,
	} {
		sent, err := namedCallerMounts(mounts, names)
		var got []string
		for _, mount := range sent {
			got = append(got, mount.Name())
		}
		if !slices.Equal(got, want) || (err != nil) != (want == nil) {
			t.Errorf("a capture of %q sends %q (%v), want %q", names, got, err, want)
		}
	}
}

func TestACaptureKeepsEachMountInItsFileAndRefusesOneNoFileHolds(t *testing.T) {
	t.Parallel()
	asks, checks, posts := callerRefusedMount("/api/v2/asks"), callerRefusedMount("/api/v2/checks"), callerRefusedMount("/api/v2/comments")
	folder := callerFragmentFolder(t, map[string]callerAnswers{"posts.json": callerFragmentOf(posts), "asks.json": callerFragmentOf(asks)})
	asks.Answers, posts.Answers = map[string]string{callerfixture.CapturedCallers()[0].Id: "404"}, map[string]string{callerfixture.CapturedCallers()[0].Id: "403"}
	captured := func(mounts ...callerMountAnswers) callerAnswers {
		table := callerFragmentOf(mounts...)
		table.BaseCommit = strings.Repeat("b2", 20)
		return table
	}
	table := captured(asks, checks, posts)
	for _, module := range []string{"", "asks", "checks"} {
		divided, err := table.divided(mustReadCallerFragments(t, folder), module)
		if err == nil {
			t.Fatalf("a capture of %q divides a mount no file holds to %+v", module, divided)
		}
		refusal, line, _ := strings.Cut(err.Error(), "\n\t")
		if !strings.Contains(refusal, callerAnswersPath) {
			t.Errorf("the refusal says %q, want it to name the folder %s", refusal, callerAnswersPath)
		}
		var named callerMountAnswers
		if err := json.Unmarshal([]byte(line), &named); err != nil {
			t.Fatalf("the refusal names the mounts %q, want the entry of one: %v", line, err)
		}
		if named.mounted() != checks.mounted() || len(named.Answers) > 0 {
			t.Errorf("the refusal names the entry %+v, want %s with no answers", named, checks.mounted())
		}
		if module != "checks" {
			continue
		}
		if err := os.WriteFile(filepath.Join(folder, "checks.json"), []byte(`{"mounts": [`+line+`]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	recording := mustReadCallerFragments(t, folder)
	whole := callerRecording{
		{filepath.Join(folder, "asks.json"), captured(asks)},
		{filepath.Join(folder, "checks.json"), captured(checks)},
		{filepath.Join(folder, "posts.json"), captured(posts)},
	}
	for _, row := range []struct {
		module string
		want   callerRecording
	}{{"", whole}, {"checks", whole[1:2]}} {
		divided, err := table.divided(recording, row.module)
		if err != nil {
			t.Fatalf("a capture of %q is refused once a file holds each mount: %v", row.module, err)
		}
		if !reflect.DeepEqual(divided, row.want) {
			t.Errorf("a capture of %q is divided to %+v, want %+v", row.module, divided, row.want)
		}
	}
	if divided, err := table.divided(recording, "graph"); err == nil || !strings.Contains(err.Error(), "graph.json") {
		t.Errorf("a capture of a module with no file is divided to %+v (%v), want a refusal that names graph.json", divided, err)
	}
}

func TestACaptureNamesTheCommitOfItsOwnCheckout(t *testing.T) {
	other, otherGit := apitest.ResultGitFixture(t)
	otherGit("commit", "-q", "--allow-empty", "-m", "another repository")
	checkout, git := apitest.ResultGitFixture(t)
	write := func(path, content string) {
		t.Helper()
		path = filepath.Join(checkout, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("product/api/route.go", "captured")
	write("product/other/testdata/embedded.json", "captured")
	git("add", ".")
	git("commit", "-q", "-m", "the product code")
	git("config", "status.showUntrackedFiles", "no")
	want := git("rev-parse", "HEAD")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_CONFIG_COUNT", "no count")
	for _, path := range []string{"product/api/route_test.go", filepath.Join("product/api", callerAnswersPath, "asks.json"), "product/other/other_test.go"} {
		write(path, "changed")
	}
	dir := filepath.Join(checkout, "product", "api")
	if got, err := callerSourceCommit(t.Context(), dir); err != nil || got != want {
		t.Fatalf("a capture in %s names the commit %q (%v), want %s", dir, got, err, want)
	}
	for _, path := range []string{"product/other/testdata/embedded.json", "product/api/added.go", "product/api/route.go"} {
		write(path, "changed")
		if got, err := callerSourceCommit(t.Context(), dir); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("a capture over the uncommitted %s names the commit %q (%v), want a refusal that names the file", path, got, err)
		}
	}
}

package mergebotgithub_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// The job group-entries runs after ci-ok and decides nothing, so whatever it concludes, the bot
// reads the same failures and gives the same cause verdict: here a leg whose verdict step failed
// and uploaded a file naming //a:a_test, and the failed ci-ok. With a member reaching the target it
// leaves; with none the group lands. The control is a job of another name that ends the same way:
// it changes the verdict, so the test can fail.
func TestTheEntriesJobChangesNoCauseVerdict(t *testing.T) {
	t.Parallel()
	completed := func(name string, id int64, conclusion string, steps ...delivery.FetchedStep) delivery.FetchedJob {
		return delivery.FetchedJob{CheckRunID: id, Name: name, Status: "completed", Conclusion: &conclusion, Steps: steps}
	}
	step := func(name, conclusion string) delivery.FetchedStep {
		return delivery.FetchedStep{Name: name, Status: "completed", Conclusion: &conclusion}
	}
	leg := completed("test-arm64 (1)", 11, "failure", step("Set up job", "success"), step(mergebot.FailedTargetsStep, "failure"))
	ciOK := completed(mergebot.CIOKCheck, 12, "failure", step("Set up job", "success"), step("Judge every job of this run", "failure"))
	file := []byte(`{"version":1,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[],"packages":["","a"],"targets":[{"label":"//a:a_test","status":"FAILED","inputs":["a/BUILD.bazel","a/a.go"]}]}`)
	uploaded := func() (map[string]bool, error) {
		return map[string]bool{mergebot.FailedTargetsArtifactPrefix + "11": true}, nil
	}
	read := func(name string) ([]byte, error) {
		if name != mergebot.FailedTargetsArtifactPrefix+"11" {
			t.Errorf("read %s, the artifact of no explained job", name)
		}
		return file, nil
	}
	verdicts := func(jobs ...delivery.FetchedJob) [2]string {
		t.Helper()
		failures, err := mergebotgithub.RunFailuresOf(jobs, false, uploaded, read)
		if err != nil {
			t.Fatal(err)
		}
		var out [2]string
		for i, changed := range []string{"b/b.go", "a/a.go"} {
			cause := mergebot.FindCause(failures.Jobs, []mergebot.MemberChange{{Number: 7, Files: []string{changed}}})
			cause.Cancelled = failures.Cancelled
			verdict, named := cause.Verdict()
			out[i] = string(verdict)
			if len(named) > 0 {
				out[i] += " #7"
			}
		}
		return out
	}
	want := verdicts(leg, ciOK)
	if want != [2]string{string(mergebot.CauseLands), string(mergebot.CauseLeaves) + " #7"} {
		t.Fatalf("the run without the job reads %v; want it to land with no member reaching //a:a_test, and #7 to leave when it reaches it", want)
	}
	for _, conclusion := range []string{"success", "failure", "timed_out", "cancelled"} {
		entries := completed(mergebot.EntriesJobName, 13, conclusion, step("Set up job", "success"), step("Name the entries behind each failed target", conclusion))
		if got := verdicts(leg, ciOK, entries); got != want {
			t.Errorf("the job group-entries ended %s: the verdicts are %v; want %v, as without it", conclusion, got, want)
		}
		other := entries
		other.Name = "lint"
		if got := verdicts(leg, ciOK, other); conclusion != "success" && got == want {
			t.Errorf("control: a job lint that ended %s left the verdicts %v unchanged, so this test cannot see the job counted", conclusion, got)
		}
	}
	running := delivery.FetchedJob{CheckRunID: 13, Name: mergebot.EntriesJobName, Status: "in_progress"}
	if got := verdicts(leg, ciOK, running); got != want {
		t.Errorf("the job group-entries still running: the verdicts are %v; want %v", got, want)
	}
}

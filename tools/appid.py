"""appid.py <repository> <commit> <folder>: the first write at a copied run stores its App, also where GitHub refuses it."""
import os
import subprocess
import sys

repo, commit, out = sys.argv[1:4]
E = "packages/envoy/"
W = E + "internal/dispatch/mergewindow/"


def put(path, changes):
    text = subprocess.run(["git", "-C", repo, "show", f"{commit}:{path}"], check=True, capture_output=True, text=True).stdout
    for old, new in changes:
        if text.count(old) != 1:
            sys.exit(f"{path}: {text.count(old)} times {old[:70]!r}")
        text = text.replace(old, new)
    os.makedirs(os.path.dirname(f"{out}/{path}"), exist_ok=True)
    open(f"{out}/{path}", "w", encoding="utf-8").write(text)


put(W + "evaluator_state.go", [
    ("attempt int64, repo, head string, create, invalidate bool, hold time.Time) error {",
     "attempt int64, repo, head string, appID int64, create, invalidate bool, hold time.Time) error {"),
    ("`update check_run_verdicts set confirmed=false where repo=$1 and head_sha=$2 and check_name=$3`, repo, head, j.checkName)",
     "`update check_run_verdicts set confirmed=false, app_id=case when app_id=0 then $4 else app_id end\n"
     "\t\t\twhere repo=$1 and head_sha=$2 and check_name=$3`, repo, head, j.checkName, appID)"),
])
put(W + "post_verdicts.go", [
    ("reservation, repo, c.verdict.Head, c.create, invalidate, hold)", "reservation, repo, c.verdict.Head, p.appID, c.create, invalidate, hold)"),
])
put(W + "journal_tables_test.go", [
    ("type stallAfter struct {", '''func TestARefusedChangeOfARunOfTheReleaseBeforeStoresItsApp(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h := x.h
	h.Approve(2, x.q)
	h.Pass()
	first := x.w.require(t, "P held by Q", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))[0]
	h.Exec(`update check_run_verdicts set app_id = 0 where head_sha = $1`, x.p)
	h.GitHub.RefuseWrites(http.MethodPost, http.StatusUnprocessableEntity, 1)
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	requireWindowRunOfApp(t, x, "after GitHub refused P's success", first.ID, 1)
}

type stallAfter struct {'''),
])
put(E + "ARCHITECTURE.md", [
    ("which stands for the App that the server signs as, until GitHub shows its run.\n",
     "which stands for the App that the server signs as, until this release changes the run or GitHub shows it.\n"),
])
put(E + ".changes/unreleased/INFRA-10507-check-journal-Changed-20270101-050000.yaml", [
    ("a run that an earlier release stored gets it once GitHub shows that run.",
     "a run that an earlier release stored gets it once this release changes that run or GitHub shows it."),
])

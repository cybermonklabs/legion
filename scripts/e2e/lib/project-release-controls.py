import json
import sys
from pathlib import Path


source_dir, work = map(Path, sys.argv[1:3])
control = sys.argv[3]
rewrites = {}


def rewrite(name, changes, append=""):
    source = source_dir / name
    body = source.read_text()
    for old, new in changes:
        if body.count(old) != 1:
            raise SystemExit(f"expected one insertion point in {name}: {old.strip()}")
        body = body.replace(old, new)
    target = work / name
    target.write_text(body + append)
    rewrites[str(source)] = str(target)


if control in ("old-reads", "direct-reader", "fallback-reader"):
    direct = r'''
	if reader, ok := r.pods.(interface {
		ReadUnpushed(context.Context, runtime.UnpushedRead, claim.Token) (runtime.UnpushedWork, error)
	}); ok {
		for _, view := range r.issueViews(issue) {
			if view.Role == claim.RoleImplementer && view.Locator != nil && !view.Gone() {
				_, _ = reader.ReadUnpushed(ctx, runtime.UnpushedRead{Issue: issue}, view.Token)
				break
			}
		}
	}
'''
    fallback = r'''
	if reader, ok := r.pods.(runtime.PodWorkspaceReader); ok {
		_, _ = reader.PodWorkspaceWork(ctx, issue, nil)
	}
'''
    reads = (direct if control != "fallback-reader" else "") + (fallback if control != "direct-reader" else "")
    rewrite("projectrelease_dryrun.go", [
        ("\t\trun.result.Sandboxes[pod.line].Outcome = api.ReleaseDeleted\n",
         "\t\tr.controlWorkspaceReads(ctx, pod.sandbox.Issue)\n\t\trun.result.Sandboxes[pod.line].Outcome = api.ReleaseDeleted\n"),
    ], "\nfunc (r *projectReleaser) controlWorkspaceReads(ctx context.Context, issue string) {\n" + reads + "}\n")
    rewrite("projectrelease_pod.go", [
        ("\tr.wait(ctx, run, pod)\n", "\tr.controlWorkspaceReads(ctx, pod.sandbox.Issue)\n\tr.wait(ctx, run, pod)\n"),
    ])
elif control in ("drop-waiting-hold", "drop-between-turn-hold"):
    rewrite("projectrelease_pod.go", [
        ('\t"context"\n', '\t"context"\n\t"os"\n'),
        ("\t\tif unfinishedTask(view.Claim, r.agentRuns, r.taskEnds) {\n",
         '\t\tif issue != os.Getenv("LEGION_E2E_RELEASE_FAULT_ISSUE") && unfinishedTask(view.Claim, r.agentRuns, r.taskEnds) {\n'),
    ])
elif control == "suppress-deletion":
    rewrite("projectrelease_pod.go", [
        ('\t"context"\n', '\t"context"\n\t"os"\n'),
        ("\terr = r.pods.SuspendIssue(ctx, pod.sandbox.Issue, pod.sandbox.Tree, func(context.Context) (bool, error) {\n",
         '\tif pod.sandbox.Issue == os.Getenv("LEGION_E2E_RELEASE_FAULT_ISSUE") {\n\t\tauthorized = ctx.Err() == nil && !r.mark.finished()\n\t} else {\n\terr = r.pods.SuspendIssue(ctx, pod.sandbox.Issue, pod.sandbox.Tree, func(context.Context) (bool, error) {\n'),
        ("\t\treturn nil\n\t})\n\tswitch {\n\tcase unsettled != \"\":\n",
         "\t\treturn nil\n\t})\n\t}\n\tswitch {\n\tcase unsettled != \"\":\n"),
    ])
else:
    raise SystemExit(f"unknown project release control {control!r}")

(work / "project-release-overlay.json").write_text(json.dumps({"Replace": rewrites}))

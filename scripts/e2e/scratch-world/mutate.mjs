// mutate.mjs ROOT CONTROL applies one negative control's mutation to the scratch copy of the
// checkout at ROOT, which a script makes for that control alone and builds the control's driver
// from (or a build Job builds driver-<control> from). It never touches the checkout the script
// runs from. Each mutation replaces exact lines of the daemon's source, each of which must occur
// exactly once, so a head that moved a line fails the control here rather than running it
// unmutated.
//
//   tell-once         packages/daemon/internal/workflow/review.go, recordRound: the pr-blocked
//                     notice goes only at the round that tells the cap, once for each value it
//                     holds, so counted round 4 gets none
//                     (stalled-work.sh part one).
//   cap-multiples     recordRound: the notice goes only at counted rounds that are multiples of
//                     review_round_cap, so round 4 at the default cap 3 gets none.
//   notice-at-two     recordRound: the notice goes from one counted round before the cap, so
//                     counted round 2 gets one.
//   conflict-counts   recordRound: a conflict round is counted as any other round, so the round
//                     after it is counted one higher.
//   approval-exact-head
//                     packages/daemon/internal/classify/decisions.go, ApprovalStands: an approval
//                     stands at its own head alone, so no forward merge of main keeps it
//                     (conflict-accepting.sh, conflict-retro.sh, conflict-reviewing.sh).
//   linked-approval-exact-head
//                     packages/daemon/internal/workflow/standing.go, linkedNames: a linked
//                     approval stands at its own head alone (conflict-accepting.sh, conflict-retro.sh).
//   carry-ignores-checks
//                     RoundWaitsOnMergeState: an approval kept across a forward merge of main waits on
//                     no answer of GitHub's for its head, so its round ends before the head's checks
//                     conclude (conflict-reviewing.sh).
//   post-review-asks-implementer
//                     merge_forward.go: remove the post-review guard, so a confirmed conflict
//                     can ask the implementer in acceptance (conflict-accepting.sh).
//   blocker-done-only packages/daemon/internal/blockers/blockers.go, finished: a blocker finishes
//                     at done alone, so its merge ends no wait (blocker-merge.sh).
//   blocker-any-branch
//                     workMerged: a merge into any branch ends the wait, the branch of another
//                     issue among them (blocker-merge.sh).
//   blocker-reopen-takes-slot
//                     packages/daemon/internal/blockers/merged_while_stood.go, MergedWhileStood:
//                     no blocker merged while a dependent stood past it, so each reopen of a
//                     done blocker takes the slot (blocker-merge.sh).
//   blocker-reopen-keeps-slot
//                     MergedWhileStood: every blocker merged while a dependent stood past it, so
//                     no reopen of a done blocker takes the slot (blocker-merge.sh).
//   blocker-read-ends-wait
//                     packages/daemon/internal/blockers/blockers.go, finished: a blocker finishes
//                     once a controller turn has read its pull requests, open ones among them, so
//                     that read ends its dependent's wait (blocker-merge.sh, the read after two
//                     turns).
//   told-each-tick    packages/daemon/internal/workflow/engine.go, the controller tick: each turn
//                     sends every merger in merging a message, and every reviewer in reviewing
//                     whose pull request holds a judged move of its head while its head's check
//                     runs, so the reads of those role topics after two turns see one
//                     (conflict-accepting.sh, conflict-retro.sh, conflict-reviewing.sh).
//   two-parents-forward
//                     packages/daemon/internal/classify/decisions.go, ForwardMerge: every move whose
//                     head is a merge of two parents is a forward merge of main, so a merge of
//                     another task's head keeps the approval and every pass
//                     (TestAMergeOfTheBaseKeepsTheApprovalWhateverElseItChangesLive, whose
//                     task-b-head then fails; no script runs it).
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const [root, control] = process.argv.slice(2);
const review = "packages/daemon/internal/workflow/review.go";
const decisions = "packages/daemon/internal/classify/decisions.go";
const mergeForward = "packages/daemon/internal/workflow/merge_forward.go";
const standing = "packages/daemon/internal/workflow/standing.go";
const blockers = "packages/daemon/internal/blockers/blockers.go";
const engine = "packages/daemon/internal/workflow/engine.go";
const mergedWhileStood = "packages/daemon/internal/blockers/merged_while_stood.go";
const mergedWhileStoodLine =
  "func MergedWhileStood(read record.BlockerWindowRead, cut record.BlockerCut) (merged, decided bool) {\n";
const mutations = {
  "tell-once": {
    file: review,
    edits: [
      {
        find: "\tif !capped {\n\t\treturn nil\n\t}\n",
        with: "\tif !capped || !tell { // scratch-world tell-once: the notice goes at the round that tells alone.\n\t\treturn nil\n\t}\n",
      },
    ],
  },
  "cap-multiples": {
    file: review,
    edits: [
      {
        find: "\tif !capped {\n\t\treturn nil\n\t}\n",
        with:
          "\tif !capped || counted%e.cfg.ReviewRoundCap != 0 { // scratch-world cap-multiples: the notice goes at multiples of the cap alone.\n" +
          "\t\treturn nil\n\t}\n",
      },
    ],
  },
  "notice-at-two": {
    file: review,
    edits: [
      {
        find: "\tcapped := counted >= e.cfg.ReviewRoundCap\n",
        with: "\tcapped := counted >= e.cfg.ReviewRoundCap-1 // scratch-world notice-at-two: the notice goes one round early.\n",
      },
    ],
  },
  "conflict-counts": {
    file: review,
    edits: [
      {
        find: "\tif openMergeForHead(pr) {\n\t\t// A conflict round ends here: it tells nobody, so the write of the two counts is all it\n",
        with: "\tif false && openMergeForHead(pr) { // scratch-world conflict-counts: a conflict round counts as any other.\n\t\t// A conflict round ends here: it tells nobody, so the write of the two counts is all it\n",
      },
    ],
  },
  "approval-exact-head": {
    file: decisions,
    edits: [
      {
        find: "\t_, forward := ForwardMergesFrom(pr, pr.ReviewDecision.Head)\n\treturn forward\n",
        with: "\treturn pr.ReviewDecision.Head == pr.HeadSHA // scratch-world approval-exact-head: no forward merge of main keeps an approval.\n",
      },
    ],
  },
  "linked-approval-exact-head": {
    file: standing,
    edits: [
      {
        find: "\t\t\tcase approvalStands(linked):\n",
        with: "\t\t\tcase approvalStands(linked) && linked.ReviewDecision.Head == linked.HeadSHA:\n",
      },
    ],
  },
  "carry-ignores-checks": {
    file: decisions,
    edits: [
      {
        find: "\t\tMergeOutcomeOf(judged, judged.StateReadAt) != MergeEndsRound && !ConflictRound(judged)\n",
        with:
          "\t\tMergeOutcomeOf(judged, judged.StateReadAt) != MergeEndsRound && !ConflictRound(judged) &&\n" +
          "\t\tjudged.ReviewDecision.Head == judged.HeadSHA // scratch-world carry-ignores-checks: a kept approval waits on no check of its head.\n",
      },
    ],
  },
  "post-review-asks-implementer": {
    file: mergeForward,
    edits: [
      {
        find:
          "\tif at != phase.Merging && w.pastReview(place) {\n" +
          '\t\te.logOnCommit(ctx, "workflow: a confirmed conflict after the review waits for the merger",\n' +
          '\t\t\t"issue", issue.Key, "phase", at, "pullRequest", pr.Number, "head", pr.HeadSHA, "base", pr.Base, "why", why)\n' +
          "\t\treturn nil\n\t}\n",
        with: "",
      },
    ],
  },
  "blocker-done-only": {
    file: blockers,
    edits: [
      {
        find: "\treturn ok && (row.Status == doneStatus || workMerged(row.Merge))\n",
        with: "\treturn ok && row.Status == doneStatus // scratch-world blocker-done-only: a blocker's merge ends no wait.\n",
      },
    ],
  },
  "blocker-any-branch": {
    file: blockers,
    edits: [
      {
        find: "\t\t\tif pull.Base == pull.DefaultBranch && !pull.MergedAt.Before(merge.ReopenedAt) {\n",
        with: "\t\t\tif !pull.MergedAt.Before(merge.ReopenedAt) { // scratch-world blocker-any-branch: a merge into any branch ends the wait.\n",
      },
    ],
  },
  "blocker-reopen-takes-slot": {
    file: mergedWhileStood,
    edits: [
      {
        find: mergedWhileStoodLine,
        with:
          mergedWhileStoodLine +
          "\treturn false, true // scratch-world blocker-reopen-takes-slot: no blocker merged while a dependent stood past it.\n",
      },
    ],
  },
  "blocker-reopen-keeps-slot": {
    file: mergedWhileStood,
    edits: [
      {
        find: mergedWhileStoodLine,
        with:
          mergedWhileStoodLine +
          "\treturn true, true // scratch-world blocker-reopen-keeps-slot: every blocker merged while a dependent stood past it.\n",
      },
    ],
  },
  "blocker-read-ends-wait": {
    file: blockers,
    edits: [
      {
        find: "\treturn ok && (row.Status == doneStatus || workMerged(row.Merge))\n",
        with: "\treturn ok && (row.Status == doneStatus || row.Merge != nil && row.Merge.Known) // scratch-world blocker-read-ends-wait: a read of its pull requests finishes a blocker.\n",
      },
    ],
  },
  "told-each-tick": {
    file: engine,
    edits: [
      {
        find: "\t\treturn e.statusRepairTick(ctx, tx)\n",
        with:
          "\t\tif err := e.tellEachTick(ctx, tx); err != nil {\n\t\t\treturn intake.Result{}, err\n\t\t}\n" +
          "\t\treturn e.statusRepairTick(ctx, tx)\n",
      },
      {
        find: 'var binaryUnits = []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}\n',
        with:
          'var binaryUnits = []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}\n\n' +
          "// tellEachTick: scratch-world told-each-tick sends, at every turn, each merger in merging a message,\n" +
          "// and each reviewer in reviewing whose pull request holds a judged move of its head while a check of its head runs.\n" +
          "func (e *Engine) tellEachTick(ctx context.Context, tx pgx.Tx) error {\n" +
          "\tissues, err := e.store.Issues(ctx, tx)\n\tif err != nil {\n\t\treturn err\n\t}\n" +
          "\tfor _, issue := range issues {\n\t\trole := claim.RoleMerger\n" +
          '\t\tswitch issue.Phase {\n\t\tcase "merging":\n\t\tcase "reviewing":\n' +
          "\t\t\tpr, err := e.store.MergePullRequestRow(ctx, tx, issue.Key)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n" +
          "\t\t\tif pr == nil || pr.HeadChecks != record.HeadChecksRunning {\n\t\t\t\tcontinue\n\t\t\t}\n" +
          "\t\t\tjudged := false\n\t\t\tfor _, move := range pr.MoveReads {\n\t\t\t\tjudged = judged || move.Forward != nil\n\t\t\t}\n" +
          "\t\t\tif !judged {\n\t\t\t\tcontinue\n\t\t\t}\n" +
          "\t\t\trole = claim.RoleReviewer\n\t\tdefault:\n\t\t\tcontinue\n\t\t}\n" +
          "\t\ttoken, err := stepClaim(issue, issue.Key, role)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n" +
          '\t\tif err := e.enqueue(ctx, tx, issue.Key, record.RoleMessage{Role: string(token), Body: "scratch-world told-each-tick"}); err != nil {\n' +
          "\t\t\treturn err\n\t\t}\n\t}\n\treturn nil\n}\n",
      },
    ],
  },
  "two-parents-forward": {
    file: decisions,
    edits: [
      {
        find: "func ForwardMerge(judgement record.MoveJudgement) bool {\n",
        with:
          "func ForwardMerge(judgement record.MoveJudgement) bool {\n" +
          "\tif len(judgement.Steps) > 0 && len(judgement.Steps[0].Parents) == 2 { // scratch-world two-parents-forward: every merge of two parents is a forward merge of main.\n" +
          "\t\treturn true\n\t}\n",
      },
    ],
  },
};
const mutation = mutations[control];
if (!root || !mutation) {
  console.error(`usage: mutate.mjs ROOT ${Object.keys(mutations).join("|")}`);
  process.exit(2);
}
const path = join(root, mutation.file);
let source = readFileSync(path, "utf8");
for (const edit of mutation.edits) {
  const found = source.split(edit.find).length - 1;
  if (found !== 1) {
    console.error(
      `mutate: ${mutation.file} holds the line to mutate ${found} times, not once: ${JSON.stringify(edit.find)}`
    );
    process.exit(1);
  }
  source = source.replace(edit.find, edit.with);
}
writeFileSync(path, source);
console.log(`mutate: ${control}: ${mutation.file}`);

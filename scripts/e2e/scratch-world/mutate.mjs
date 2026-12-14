// mutate.mjs ROOT CONTROL applies one negative control's mutation to the scratch copy of the
// checkout at ROOT, which a script makes for that control alone and builds the control's driver
// from (or a build Job builds driver-<control> from). It never touches the checkout the script
// runs from. Each mutation replaces exact lines of the daemon's source, each of which must occur
// exactly once, so a head that moved a line fails the control here rather than running it
// unmutated.
//
//   tell-once         packages/daemon/internal/workflow/review.go, recordRound: the pr-blocked
//                     notice goes only at the round that tells the cap, once for each value it
//                     holds, so round 4 gets none
//                     (stalled-work.sh part one).
//   cap-multiples     recordRound: the notice goes only at rounds that are multiples of
//                     review_round_cap, so round 4 at the default cap 3 gets none.
//   notice-at-two     recordRound: the notice goes from one round before the cap, so round 2
//                     gets one.
//   tester-fail-counts-none
//                     packages/daemon/internal/workflow/engine.go, the transition: a tester's
//                     fail opens no round, so round 2 is never counted.
//   conflict-excused  the transition: a round under an open merge request of the head opens no
//                     round, so the conflict round is never counted.
//   approval-exact-head
//                     packages/daemon/internal/classify/decisions.go, ApprovalStands: an approval
//                     stands at its own head alone, so no merge of the base carries it
//                     (conflict-accepting.sh, conflict-retro.sh, conflict-reviewing.sh).
//   carry-ignores-checks
//                     RoundWaitsOnMergeState: a carried approval waits on no answer of GitHub's
//                     for its head, so its round ends before the head's checks conclude
//                     (conflict-reviewing.sh).
//   blocker-done-only packages/daemon/internal/blockers/blockers.go, finished: a blocker finishes
//                     at done alone, so its merge ends no wait (blocker-merge.sh).
//   blocker-any-branch
//                     workMerged: a merge into any branch ends the wait, the branch of another
//                     issue among them (blocker-merge.sh).
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const [root, control] = process.argv.slice(2);
const review = "packages/daemon/internal/workflow/review.go";
const engine = "packages/daemon/internal/workflow/engine.go";
const decisions = "packages/daemon/internal/classify/decisions.go";
const blockers = "packages/daemon/internal/blockers/blockers.go";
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
          "\tif !capped || counts.Rounds%e.cfg.ReviewRoundCap != 0 { // scratch-world cap-multiples: the notice goes at multiples of the cap alone.\n" +
          "\t\treturn nil\n\t}\n",
      },
    ],
  },
  "notice-at-two": {
    file: review,
    edits: [
      {
        find: "\tcapped := counts.Rounds >= e.cfg.ReviewRoundCap\n",
        with: "\tcapped := counts.Rounds >= e.cfg.ReviewRoundCap-1 // scratch-world notice-at-two: the notice goes one round early.\n",
      },
    ],
  },
  "tester-fail-counts-none": {
    file: engine,
    edits: [
      {
        find: "\troundFailed := trigger == TriggerReviewRejected || trigger == TriggerTesterFailed\n",
        with: "\troundFailed := trigger == TriggerReviewRejected // scratch-world tester-fail-counts-none: a tester's fail opens no round.\n",
      },
    ],
  },
  "conflict-excused": {
    file: engine,
    edits: [
      {
        find: "\tif roundFailed {\n\t\tif err := e.recordRound(ctx, tx, issue, w, open); err != nil {\n",
        with:
          "\tif roundFailed && !openMergeForHead(pr) { // scratch-world conflict-excused: a round under an open merge request is no round.\n" +
          "\t\tif err := e.recordRound(ctx, tx, issue, w, open); err != nil {\n",
      },
    ],
  },
  "approval-exact-head": {
    file: decisions,
    edits: [
      {
        find: "\treturn reviewed != \"\" && !CodeOnItsWay(pr) && (reviewed == pr.HeadSHA || carried(pr, reviewed))\n",
        with: "\treturn reviewed != \"\" && !CodeOnItsWay(pr) && reviewed == pr.HeadSHA // scratch-world approval-exact-head: no merge of the base carries an approval.\n",
      },
    ],
  },
  "carry-ignores-checks": {
    file: decisions,
    edits: [
      {
        find: "\t\tApprovalStands(*pr, reviewer.Decision.Head) && MergeOutcomeOf(*pr, pr.StateReadAt) != MergeEndsRound && !ConflictRound(*pr)\n",
        with:
          "\t\tApprovalStands(*pr, reviewer.Decision.Head) && MergeOutcomeOf(*pr, pr.StateReadAt) != MergeEndsRound && !ConflictRound(*pr) &&\n" +
          "\t\t!carried(*pr, reviewer.Decision.Head) // scratch-world carry-ignores-checks: a carried approval waits on no check of its head.\n",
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

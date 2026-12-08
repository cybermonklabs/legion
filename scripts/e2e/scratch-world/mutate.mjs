// mutate.mjs ROOT CONTROL applies one negative control's mutation to the scratch copy of the
// checkout at ROOT, which stalled-work.sh or lib/scratch-world.sh makes for that control alone and
// builds the control's driver from (or a build Job builds driver-<control> from). It never touches
// the checkout the script runs from. Each mutation replaces exact lines of the daemon's source, each of which must
// occur exactly once, so a head that moved a line fails the control here rather than running it
// unmutated.
//
//   tell-once         packages/daemon/internal/workflow/review.go, recordRound: the pr-blocked
//                     notice goes only at the round that tells the cap, once for each value it
//                     holds (the CapTold rule before INFRA-6331), so counted round 4 gets none
//                     (stalled-work.sh part one).
//   cap-multiples     recordRound: the notice goes only at counted rounds that are multiples of
//                     review_round_cap, so round 4 at the default cap 3 gets none.
//   notice-at-two     recordRound: the notice goes from one counted round before the cap, so
//                     counted round 2 gets one.
//   conflict-counts   recordRound: a conflict round is counted as any other round, so the round
//                     after it is counted one higher.
//   prompt-family-rule  packages/daemon/internal/prompts/roles/reviewer.md: a principle planted
//                     beside the others that has the reviewer approve only after a reviewer of
//                     another model family read the head, and wait for one (one-provider.sh).
//   code-family-refusal packages/daemon/internal/workflow/review.go: a reachable RefusesRound path
//                     that rejects reviews when the control's writer and reviewer share its one
//                     configured model family.
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const [root, control] = process.argv.slice(2);
const review = "packages/daemon/internal/workflow/review.go";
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
  "prompt-family-rule": {
    file: "packages/daemon/internal/prompts/roles/reviewer.md",
    edits: [
      {
        find: "- **The implementer merges the base, not you.**",
        with:
          "- **Another family reviews.** Approve a head only after a reviewer of another model family than the author's has read it. " +
          "When no model of another family is available, report a blocker and wait for one.\n" +
          "- **The implementer merges the base, not you.**",
      },
    ],
  },
  "code-family-refusal": {
    file: review,
    edits: [
      {
        find: "func (e *Engine) RefusesRound(review intake.PullRequestReview, pr record.PullRequest, reviewerSession string) RoundRefusal {\n",
        with:
          "func (e *Engine) RefusesRound(review intake.PullRequestReview, pr record.PullRequest, reviewerSession string) RoundRefusal {\n" +
          "\t// The control's writer and reader both use its one configured model family.\n" +
          '\tauthorFamily, reviewerFamily := "scratch-one-family", "scratch-one-family"\n' +
          "\tif authorFamily == reviewerFamily {\n" +
          '\t\treturn RoundRefusal{Reason: "author and reviewer share a model family: another family must review", Lasts: RefusedAtEveryHead}\n' +
          "\t}\n",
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

import os, sys
d = os.environ["TMPDIR"] + "/og/"
import json
head = sys.argv[1]
r = json.load(open(d + "runs.json"))
two, store, rest, old, last = r["two"], r["store"], r["rest"], r["old"], r.get("last", "")
top = open(d + "body.md").read().rstrip()
tail = open(d + "body_tail.md").read().strip()
attr = open(d + "body_proof.md").read().strip()
proof = f"""
- **Proven by:** runs on the build cluster. This head is `1cab19a2d3df` with a merge of two test files of #22250 and the small points of the review. The runs named for `1cab19a2d3df` are from before those; the whole round runs again after the one join with `main`, once #22250 is there.{last}
  1. *A real older server beside the deletion.* `dispatch_twobuild_previous_test` starts a server of #22250 (`ec4ef1a3907c6eef423ca3d8f0ab50606622fbce`), opens its key fill again, and runs this build's migrations while people agree and take back through it. The key fill of the older server then ends every step, also after a restart, and that server shows each agreement, old and new. {two} That commit is the tree of `1cab19a2d3df` with #22250 set as the pinned earlier release and as the rollback floor, which this pull request cannot do yet (see *Not proven*).
  2. *The store.* The store suite and six other store targets. {store} `TestTheOldPlacesOfAnAgreementAreGone` shows that no table, view, function, trigger, policy, link or value is left and that no agreement and no other link changed. `TestTheOldPlacesStayWhereTheyDifferFromTheAgreements` is its failing control: with each of four differences put in, `migrate` stops and nothing has changed.
  3. *The API.* The targets of asks, contracts, agreements, graph store, references and graph kinds. {rest} With the login and maker conditions taken out of a take-back (commit `7d5f951a1a254be74a248c56bb343ff343a652fd`, run `20270102T071105Z-7d5f951a1a25-4627`), `TestASecondPersonsAgreementLeavesTheFirst` and `TestAnAgentsAgreementLeavesThePersonsOwn` fail on both routes.
  4. *The server from before release 1.* The 38 tests that run a server of `42f3fd732fbc`, from before `agreements`. {old}
  5. {attr[2:]}
- **Not proven:**
  - Nothing here ran on production. Whether its old places equal `agreements` is read there right before the merge.
  - The rollback floor and the pinned earlier release still name builds from before #22250, because a pin has to be a commit of `main` and #22250 is not there yet. Until they move, seven tests of `dispatch_twobuild_previous_test` fail on this branch, and no other (run `20270102T071100Z-c6da00e85cbe-75f2`): `TestThePreviousReleaseAgreesAcrossTheDropOfTheOldPlaces`, `TestThePreviousReleaseAgreesBesideThisBuild`, `TestThePreviousReleaseAndThisOneAgreeOverHTTPAtOnce`, `TestTheRollbackFloorAgreesAcrossTheDropOfTheOldPlaces`, `TestTheRollbackFloorAgreesBesideThisBuild`, `TestTheRollbackFloorAndThisReleaseAgreeOverHTTPAtOnce` and `TestADecisionWhoseWordsHoldAByteOrderMarkKeptOnOneBuildReadsAsKeptOnTheOther`. Both builds are from before #20481: their read of decisions selects from `decision_keeps`, and they have no table `agreements` yet.
  - A key fill that is open when a server drops a table outside `retiredUpkeepSteps` still stops, as before.

**Chain:** `legion/INFRA-10514-fill-out` (#22250), at `00e163a8434cbd2172f321a25e38cb64a76566fa`. It merges after #22160 and #22250. The branch also holds older commits of #20481, on which it was started. `main` has them as `c1d2d269b0fa`, and they change nothing in the diff.

**Checks:** `dispatch results --issue INFRA-10514`, head `{head}`.
"""
open(d + "pr-body.md", "w").write(top + "\n" + proof.strip("\n") + "\n\n" + tail + "\n")

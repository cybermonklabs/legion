# make-body.py <head> <round's directory> <main that the head holds>: writes pr-body.md. Run ids and counts come from the round's own logs; it stops where a group is red or missing. red.json may name a red target of a group, with the sentence that the body says about it.
import json, os, re, sys
d = os.environ["TMPDIR"] + "/og/"; head, rnd, main = sys.argv[1:4]
def text(p): return re.sub(r"\x1b\[[0-9;]*m", "", open(p, errors="replace").read())
RED = json.load(open(d + "red.json")) if os.path.exists(d + "red.json") else {}
def run(name):
    out, log = text(f"{d}{rnd}/{name}.out"), text(f"{d}{rnd}/{name}.log")
    rid = re.search(r"2027\d{4}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4}", out).group(0)
    assert rid.split("-")[1] == head[:12], (name, rid)
    res = re.findall(r"^(//\S+)\s+(?:\(cached\) )?(PASSED|FAILED|TIMEOUT|NO STATUS)", log, re.M)
    bad = sorted({l for l, w in res if w != "PASSED"}); known = RED.get(name, {})
    assert res and bad == sorted(known.get("targets", [])), (name, bad)
    return rid, len({l for l, _ in res}), known.get("say", "")
R = {n: run(n) for n in ("vet", "gen", "store", "near", "two", "docs")}
say = lambda n: f"Run `{R[n][0]}`: {R[n][2]}" if R[n][2] else f"Run `{R[n][0]}`: all {R[n][1]} targets passed." if R[n][1] > 1 else f"Run `{R[n][0]}`: passed."
top = open(d + "body.md").read().rstrip(); tail = open(d + "body_tail.md").read().strip(); attr = open(d + "body_proof.md").read().strip()
proof = f"""
- **Proven by:** runs on the build cluster at this head.
  1. *A real older server beside the deletion.* `dispatch_twobuild_previous_test` starts a server of `legion-envoy-v107.3.0` (`92a549c0021ce526f36df2d8d13949eaa24618f4`), opens its key fill again, and runs this build's migrations while people agree and take back through it. The key fill of the older server then ends every step, also after a restart, and that server shows each agreement, old and new. Both rows of the old places in `key_fills` are there and ended. The same round starts a server from before `agreements` (`dispatch_twobuild_release_one_test`). {say("two")} The two targets of documents: {say("docs")[0].lower() + say("docs")[1:]}
  2. *The store.* {say("store")} `store_generated_sql_test` ran alone: {say("gen")[0].lower() + say("gen")[1:]} `TestTheOldPlacesOfAnAgreementAreGone` shows that no table, view, function, trigger, policy, link or value is left and that no agreement and no other link changed. `TestTheOldPlacesStayWhereTheyDifferFromTheAgreements` is its failing control: with each of six differences put in, `migrate` stops and nothing has changed.
  3. *The API.* The targets of asks, contracts, agreements, graph store, graph census, references and graph kinds. {say("near")} With the login and maker conditions taken out of a take-back (commit `7d5f951a1a254be74a248c56bb343ff343a652fd`, run `20270102T071105Z-7d5f951a1a25-4627`), `TestASecondPersonsAgreementLeavesTheFirst` and `TestAnAgentsAgreementLeavesThePersonsOwn` fail on both routes.
  4. *Both vets, Gazelle and the lint of the migrations.* {say("vet")} `squawk` ran over the three files with CI's own options: 0 issues. Without the line `squawk-ignore ban-drop-view` it refuses the first.
  5. {attr[2:]}
- **Not proven:**
  - Nothing here ran on production. Whether its old places equal `agreements` is read there right before the merge.
  - A key fill that is open when a server drops a table outside `retiredUpkeepSteps` still stops, as before.
  - The operator's guide does not name the new rollback floor yet. Its sentences come with the floor `legion-envoy-v107.3.1`, which #22534 sets, in the last push before this lands.

**Chain:** base `main`, joined at `{main}`. #22160 and #22250 are on it. This lands after #22534.

**Checks:** `dispatch results --issue INFRA-10514`, head `{head}`.
"""
open(d + "pr-body.md", "w").write(top + "\n" + proof.strip("\n") + "\n\n" + tail + "\n"); print("written", {k: v for k, v in R.items()})

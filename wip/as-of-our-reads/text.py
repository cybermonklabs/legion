"""Writes the second half of the text from the results in runs.json: {"head": sha, "rows": [[check, run, result]...]}."""
import json
W = "/legion/scratch/tmp/i10462/"
t = open(W + "f/asof/text.src.md").read()
d = json.load(open(W + "f/asof/runs.json"))
first = t.split("**Proven by:**")[0]
census = t.split("## Contract change census")[1].split("## Verification")[0]
old = "- The first commit is for every team that moves such a read:"
new = ("- `asof.InSnapshot` opens the transaction of the three event reads at a past time. The context of each statement chooses its time, as it does on the pool, so these reads and their `/api/v1` forms agree.\n")
if "asof.InSnapshot" not in first:
    assert first.count(old) == 1
    first = first.replace(old, new + old)
proven = f"""**Proven by:**

- `TestTheV2LogsAndSearchAtAPastTimeAnswerWhatV1Answers` reads each of the four at one time at both addresses, and wants the same rows.
- `TestTheV2LogsAndSearchAtAPastTimeStayTheSameAfterALaterEvent` writes after that time and wants the same answer again.
- `TestTheV2LogsAtATimeBeforeTheirOwner`, `TestTheV2LogsStopAtTheCut` and `TestTheV2SearchAtAPastTimeRefusesTheFormsItDoesNotAnswerThen` hold the differences in the table above.
- `TestEventListsNameNothingOfAHiddenProject` now asks every list of events at a past time too, at both addresses, and wants of each what it wants at the present.
- `TestAnEventReadAtAPastTimeIsOneAnswer` changes the records beside a read that runs, and wants one answer.
- Without the change the tests of each of the four reads are red: `400 QUERY_KEY_UNKNOWN` (run `20270102T084142Z-d69e1da613cc-fa55`).

"""
notproven = "**Not proven:**" + t.split("**Not proven:**")[1].split("## Contract change census")[0]
changed = """One test changed what it wants: `TestV2EventPagesAnswerACutAsTheIssueRoute` is now `TestV2EventPagesRefuseACutThatTheIssueRouteAnswers`. Before, `GET /api/v2/events/pages` and an issue's events both refused a past time; now the second answers it, and the first still refuses.

"""
runs = "|Check|Run|Result|\n|---|---|---|\n" + "".join(f"|{a}|{b}|{c}|\n" for a, b, c in d["rows"])
out = first + proven + notproven + "## Contract change census" + census + "## Verification\n\n" + changed + runs + f"\n**Checks:** `dispatch results --issue INFRA-10462`, at head `{d['head']}`.\n"
assert "@" not in out.replace("@example", "")
open(W + "f/asof/as-of-our-reads.out.md", "w").write(out)
print(len(out))

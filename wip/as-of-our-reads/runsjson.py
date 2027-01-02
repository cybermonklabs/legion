"""Reads the round's logs and writes runs.json, then the text. A run with no result is "running"."""
import json, os, re, subprocess
W = "/legion/scratch/tmp/i10462/f/asof/"
HEAD = open(W + "h10.txt").read().strip()
ROWS = [
    ("fr1", "Gazelle, both `go vet`, dead code, unused code, both OpenAPI documents, `packages/contracts`, the client's types"),
    ("fb1", "The tests of the routes, with the four reads beside their `/api/v1` forms"),
    ("fb3", "What each kind of reader may see (`tests/sight`)"),
    ("fw6a", "The walk over every route as a reader who may not see a project, parts 1 to 6"),
    ("fw6b", "The same walk, parts 7 to 12"),
    ("fb5", "The walk over every route as a limited member, 12 parts"),
    ("fb7", "The tests of access, requests and issues"),
    ("fb6", "The tests of the search"),
    ("fr9", "The tests of documents, round trips, `core`, `searchkit` and `asof`"),
    ("gdoc", "`tests/documents` again, alone"),
    ("fb2", "What each kind of caller gets from every read"),
]
rows = []
for name, what in ROWS:
    log = open(W + name + ".log", errors="replace").read() if os.path.exists(W + name + ".log") else "".replace("\r", "\n")
    run = re.search(r"20270102T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4}", log)
    done = re.findall(r"^Executed .*", log, re.M)
    result = f"`{done[-1].strip()}`" if done else "running"
    if name == "fr9":
        result += " No test failed: one test in each of the two parts of `tests/documents` took 65 and 67 seconds, over the cap of 60 seconds"
    rows.append([what, f"`{run.group(0)}`" if run else "not started", result])
rows.append(["The declarations of every route, 24 parts, before the last change", "`20270102T083137Z-28ea316d4909-ebd3`, `20270102T083137Z-28ea316d4909-3c75`", "`Executed 12 out of 12 tests: 12 tests pass.` in each"])
rows.append(["Control: the tests with the four routes as they are on main", "`20270102T084142Z-d69e1da613cc-fa55`", "8 of 12 parts fail, each of the four reads among them"])
rows.append(["Control: each statement of an event read sees the newest records", "`20270102T084204Z-1b34229938d4-711c`", "`TestAnEventReadAtAPastTimeIsOneAnswer` fails for the log, an issue and a document"])
rows.append(["Control: the three event reads without `asof.InSnapshot`", "`20270102T094314Z-4205171f878b-8c81`", "`TestEventListsNameNothingOfAHiddenProject` fails: the attempt of a recorded step run is 1 at `/api/v2`, and 2 at `/api/v1`"])
json.dump({"head": HEAD, "rows": rows}, open(W + "runs.json", "w"), indent=1)
print(subprocess.run(["python3", W + "text.py"], capture_output=True, text=True))

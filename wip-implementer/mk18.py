s=open('pr-push17.md').read()
def r(a,b,n=1):
    global s
    assert s.count(a)==n,(s.count(a),a[:90]); s=s.replace(a,b)
r("**This branch also holds #22605, #22631, #22016 and #22438,** which land before this pull request. Their changes are not part of this one and leave this diff once they are on `main`: the answer of an issue's create, its near-copy check, the turn in which the remaining writers wait for an issue or a document, and the package `plans` for the work on an issue's plan.",
"**This branch also holds #22605, #22631, #22016, #22438, #23152 and #22574,** which land before this pull request. Their changes are not part of this one and leave this diff once they are on `main`: the answer of an issue's create, its near-copy check, the turn in which the remaining writers wait for an issue or a document, the package `plans` for the work on an issue's plan, the fill of an owner at a server's start, and the verified close by an issue's own architect.")
r("- While a server of the version before this one still runs, it can take a project's rows and send nothing,",
"- While a server of the version before this one still runs and has the publisher hold, the rows that a switch of a project's visibility leaves can wait until it stops, because that version may not know them. The next holder does them. The orders that a save asks for do not wait: that version publishes them.\n- While a server of the version before this one still runs, it can take a project's rows and send nothing,")
r("Ten merges needed files by hand:\n","Eleven merges needed files by hand:\n- #22574 had rewritten the description of `POST /issues/{key}/close`, below the line where this branch declares `OwnerFindsMovedRankOrders`. The route has that description and both owner's rules. An architect's close goes through the same save as every other close.\n")
r("Which version of a document is its newest is stated once too, in `versions.NewestDocument`.","Its two queries for a document's newest version share `versions.NewestDocument`. The join in `refs/blocks.go` writes its own, as on `main`, because #22757 splits that file.")
r("- `TestACloseReadsNoOrder` stands in the package `closes`,","""- `TestAnArchitectsCloseStagesTheOrdersThatItMoves` is new: no test closed an issue through `POST /issues/{key}/close` and looked at the orders that it stages. A refused close stages none, the close stages those of the issue's project and of the project whose issue waits for it, in the transaction of its comment, and the repeated close stages none.
- **Five tests wait for the order that now comes after the save.** None of them found a fault in the program:
  - `TestTheServedFenceRefusesADeposedDaemonsWrites` takes its picture of all rows only once every order is published. It was red about once in two runs: 156 changed rows in eight repeats, and all of them were the publisher's event of the write before, or that project's row. It also compares the three tables of the orders now, so a refused write that stages an order makes it red. It does so on a build whose fence does that.
  - `waitForEveryEventPublished`, which the tests of the outbox use, first waits for the orders still to come.
  - The boot test of the parent status repair does the same before it compares two starts.
  - `TestIssuePolicyKeepsOwnerConnectedPreviousBuildWorking` runs a server of the version before this one, which starts first and has the publisher hold. It stops that server after the switch of visibility, waits until the other one has done the rows, and starts it again.
  - `TestACloseThatWaitsForTheCheckOfItsDocumentHoldsUpNoMessage` compared the end of a pause with a clock read before its wait, so it could hang on a slow machine. It reads the clock in the wait.
- `TestACloseReadsNoOrder` stands in the package `closes`,""")
open('pr-v18.tmpl.md','w').write(s)
i=s.index('## Verification'); print(s[i:i+5200])

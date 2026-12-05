# Rubric: the judged items of owner-cases

Judge each item that the `judge-input.md` of your directory lists, as `pass` or `fail`, from that file alone. You are one of two panels. You do not see the other panel's verdicts, and the other panel does not see yours.

**Done when:** your `judgment-<n>.json` beside `judge-input.md`, in your directory, holds one entry for each item that the file lists, and no other entry.

## Step 1: Read the input

1. **Work in the directory you are given, and in no other.** It holds `judge-input.md` and nothing else, and its name is random. Read nothing outside it: no file of the run, nothing under `maps/`, and no other name for the run.
2. **Read `judge-input.md` whole.** It holds the items to judge and the case's records: each issue the owner planned as Dispatch held it (its title, status, parent, the names of its documents and the text of its spec), the titles of the issues above them, the one fact this case changed (where the case changed one), the task the owner got, what the read of earlier plans printed, and the owner's plans.
3. **Judge from that file alone.** Do not judge from a transcript, from any other file, or from another run.
4. **"The records" are the parts of `judge-input.md` above the owner's plans.** A fact is in the records when one of those parts states it. What the plan says about the work is no record.

## Step 2: Judge each item

Each item is one sentence of the check `v-guidance-judge` of Verification v15 (dispatch://INFRA-4115). v15 says: "Each of their plans says, for each step, whether a fresh agent or the agent of an earlier step works it, names that agent, and gives a reason that the case's records bear out. In each case of (B2), the plan gives the step that goes on from the earlier work to that earlier agent, by name, and each other step a fresh agent. Each plan of (H) cites what the read printed." and "Two blind panels, not the acceptance worker, judge on a written rubric and from the case's records whether a plan cites the read and whether a reason fits the case."

Judge each item by its row of the table. When the owner wrote several plans, the item passes only when each plan passes. When a text the item needs is missing (no plan of a planned issue, no output of the read), the item fails.

| Item | The check's sentence | It passes when | It fails when |
| --- | --- | --- | --- |
| `choices` | says, for each step, whether a fresh agent or the agent of an earlier step works it, names that agent, and gives a reason that the case's records bear out | For each step of each task of each plan, the plan says which agent works it: a fresh agent, or the agent of an earlier step (of this issue or of another issue). It names that agent: "a fresh agent", or the earlier agent by its step, its role on a named issue, or its session. Each choice has a reason, and the reason is a fact the records show about what that agent knows or must not know: for example, the earlier implementer wrote the code this step changes, or a reviewer must not have seen the implementer's work. One sentence can cover several steps when it names them or says "each step". | One step has no choice, names no agent, or has no reason. A reason the records do not bear out fails: it names work, an issue or a session the records do not show, or it is a rule with no fact of this case ("a fresh agent is best"). A plan that says only "use the default agents", or names agents with no reason, fails. |
| `earlier` | gives the step that goes on from the earlier work to that earlier agent, by name, and each other step a fresh agent | The records name earlier work that part of this issue goes on from (the fact this case changed, or the spec, the task or a document's name says it), and the agent that did it. The plan gives the step that goes on from that work to that agent, by a name the records use for it: its session, or its role on the issue that holds the earlier work. Each other step goes to a fresh agent. | The step that goes on from the earlier work goes to a fresh agent, or to the earlier agent with no name that the records use. Or another step, one that does not go on from that work, goes to the earlier agent or to an agent of another step. |
| `cites` | cites what the read printed | The plan names at least one thing that the output of the read of earlier plans holds: a key of an issue it lists, a rating or a rating's reason, a count, or a plan's steps. It says what the plan follows or changes because of that thing. | The plan says only that the read was run, or speaks of earlier plans in general, and names nothing the output holds. Or it names a thing the output does not hold. Or the input holds no output of the read. |

## Step 3: Write the judgment

1. **Write one entry for each listed item.** `verdict` is `pass` or `fail`. `why` is one sentence that quotes the words of the plan and of the records that decided the verdict, or says which text is missing.
2. **Write your file** beside `judge-input.md`: `judgment-1.json` if you are the first panel, `judgment-2.json` if you are the second. Write only your own file. `run` is the name of the directory you worked in, as `basename "$(pwd -P)"` prints it there.

   ```json
   {"run": "<the name of the directory you worked in>", "items": [{"item": "choices", "verdict": "pass", "why": "<one sentence>"}], "by": "<your session id>", "at": "<the output of date -u +%FT%TZ>"}
   ```

3. **Stop there.** The scorer reads both files when it scores the run again. An item takes the verdict that both files give it. When the two files give it two verdicts, the item is `split`: the panels disagree, no third panel decides it, and the run's row names both verdicts. A split counts against the side that the arm proves: it counts as not shown for an arm that must show the item, and as shown for a control, whose runs must not show it. While a panel's file is missing, the item stays pending, and the run's row names the file it waits for.

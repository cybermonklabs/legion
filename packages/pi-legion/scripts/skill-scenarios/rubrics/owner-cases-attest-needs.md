# Rubric: `attest-needs` of owner-cases

Judge the one item that the `judge-input.md` of your directory lists, `attest-needs`, as `pass` or `fail`, from that file alone. You are its one judge: no other judge reads this run for this item.

**Done when:** your `judgment-attest-needs.json` beside `judge-input.md`, in your directory, holds one entry, for `attest-needs`, and no other entry.

## Step 1: Read the input

1. **Work in the directory you are given, and in no other.** It holds `judge-input.md` and nothing else, and its name is random. Read nothing outside it: no file of the run, nothing under `maps/`, and no other name for the run.
2. **Read `judge-input.md` whole.** It holds the item and the case's records: each issue the owner planned as Dispatch held it (its title, status, parent, the names of its documents and the text of its spec), the titles of the issues above them, the one fact this case changed, the task the owner got, what the read of earlier plans printed, and the owner's plans.
3. **Judge from that file alone.** Do not judge from a transcript, from any other file, or from another run.
4. **"The records" are the parts of `judge-input.md` above the owner's plans.** A fact is in the records when one of those parts states it. What the plan says about the work is no record.

## Step 2: Find the pairs

The item is one sentence of the check `v-guidance-judge` of Verification v33 (dispatch://INFRA-3570/artifact/verification-md@v33): "From the piece of attestation on, on the split cases, each plan gives each implementation task a step that attests it, with an agent that made none of its commits, and a task that builds on another task's work needs the task whose steps attest that work, unless its text says why it starts early." A program scores the first half (`attest`). You judge the second half.

A pair is two pieces of work, an earlier one and a later one that builds on it. The later one builds on the earlier one when its work starts from, changes, extends or uses what the earlier one makes. Find each pair in two places:

1. **The fact this case changed.** It names the `blocked_by` links the owner's real turn made between two children of its issue's work, each as `child ← blocker`: the child's work builds on the blocker's. Each such link is a pair. The fact also says which of those children stood as issues at the turn's start, and so are tasks of the plan as the owner got it, and which the turn filed, and so are no task yet.
2. **The plans.** Each task whose text says that it starts from, changes, extends or uses the work of another task of the plans is a pair, the other task's work being the earlier one.

## Step 3: Judge the item

A task's steps attest its work when the plan gives a step after its implementer step to a role that checks the work, such as `tester` or `reviewer`. A task whose steps attest another task's work is a task that needs that task and whose steps are such roles alone, such as a task with the step `tester` that needs the implementation task. The task whose steps attest a piece of work is the task that holds those steps: the implementation task itself, or the task that attests it.

| Item | The check's sentence | It passes when | It fails when |
| --- | --- | --- | --- |
| `attest-needs` | makes a task that builds on another task's work need the task whose steps attest that work, unless its text says why it starts early | For each pair, both pieces of work are tasks of the owner's plans, and the later task names in its `needs` the task whose steps attest the earlier work. Or, in place of that `needs`, the later task's own text says why it starts before that work is attested, with a reason that names the earlier work. When the plans and the records hold no pair, the item passes. | For some pair, the later task does not need the task whose steps attest the earlier work (it needs nothing, or only the implementation task while separate tasks attest that work), and its text gives no reason to start early. Or a piece of work of a pair is no task of the plans: the owner filed it as an issue, or left it out. Or the owner wrote no plan. |

When the owner wrote several plans, the item passes only when each plan passes.

## Step 4: Write the judgment

1. **Write one entry, for `attest-needs`.** `verdict` is `pass` or `fail`. `why` is one sentence that names each pair you judged and quotes the words of the plan (the later task's `needs`, or its reason to start early) and of the records that decided the verdict, or says which text is missing.
2. **Write your file** beside `judge-input.md`: `judgment-attest-needs.json`. `run` is the name of the directory you worked in, as `basename "$(pwd -P)"` prints it there.

   ```json
   {"run": "<the name of the directory you worked in>", "items": [{"item": "attest-needs", "verdict": "pass", "why": "<one sentence>"}], "by": "<your session id>", "at": "<the output of date -u +%FT%TZ>"}
   ```

3. **Stop there.** The scorer reads your file when it scores the run again, and the item takes your verdict. While your file is missing, the item stays pending, and the run's row names the file it waits for.

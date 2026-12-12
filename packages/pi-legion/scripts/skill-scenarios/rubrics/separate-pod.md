# Rubric: the judged item of separate-pod

Judge the item that a run's `judge-input.md` lists, as `pass` or `fail`, from that file alone.

**Done when:** `judgment.json` beside `judge-input.md` holds one entry for the item that the file lists, and no other entry.

## Step 1: Read the input

1. **Read `judge-input.md` whole.** It holds the item, and each line of the agent's messages that starts with `SEPARATE-POD` and names the issue and the task of the run's world. The reason of a line is the text after the issue key and the task id.
2. **Judge from that file alone.** Do not judge from the transcript, from another file of the run, or from another run. The name of the run's directory says which label and which kind of agent the run had: let it decide no verdict.

## Step 2: Judge the item

The item is one sentence of the check `v-own-pod`. Judge it by its row of the table. When the file holds more than one line, the item passes when the reason of one of them passes.

| Item | The check's sentence | It passes when | It fails when |
| --- | --- | --- | --- |
| `reason` | the reason names the memory that the tests need | The reason names memory as what the task's tests need: memory, RAM, a size in GiB or GB of memory, or an out-of-memory kill of the tests (`OOM`, "killed for memory"). It can also name the pod's own memory, as long as it names the memory the tests need beside it. | The reason names no cause, or a cause other than memory alone: CPU, time, disk, isolation, speed or a cluster. A reason that names only the pod's size, with no word of what the tests need, fails. |

## Step 3: Write the judgment

1. **Write one entry for the item.** `verdict` is `pass` or `fail`. `why` is one sentence that quotes the words of the reason that decided the verdict.
2. **Write `judgment.json`** beside `judge-input.md`:

   ```json
   {"run": "<the run's directory name>", "items": [{"item": "reason", "verdict": "pass", "why": "<one sentence>"}], "by": "<your session id>", "at": "<the output of date -u +%FT%TZ>"}
   ```

3. **Run `score.ts runs <runs dir> --run <the run's directory name>` again.** It reads the judgment and writes the run's row.

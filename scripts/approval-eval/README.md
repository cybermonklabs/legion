# Measuring the owner's proxy

These scripts score how often a judge agrees with one owner's own answers to Dispatch approval requests and questions.
A round scores the cases the owner answered after a cut date, and the many-shot recipes retrieve only from the cases answered before it.
The skill arm is a fresh agent that carries `skills/owner-proxy` as its only skill, read beside the recipe arms of `run-round.ts` and the always-approve baseline on the same cases.

Every `--out` is an absolute path outside this workspace: `outDirectory` in `corpus-io.ts` refuses one inside it, or inside the workspace `LEGION_WORKSPACE` names.
The reserve of `reserve.ts` has ended (`RESERVE_ENDED` in `claim.ts`), so a build writes every case and no command needs `APPROVAL_EVAL_RESERVE`.

## What a round reads

| Variable | Read by | Holds |
| --- | --- | --- |
| `DISPATCH_URL`, `DISPATCH_TOKEN_FILE` | `build-corpus.ts`, `draw.ts`, `run-round.ts` | The Dispatch server, and the file holding a token that reads its event log, its documents and its search |
| `ANTHROPIC_BASE_URL` | `draw.ts`, `run-round.ts` | The model gateway; each call reads the gateway's key from `/var/run/model-gateway-key/key` |
| `TYPESAFE_API_KEY` | `run-round.ts` | The key of the Jev arms, which only the secrets broker puts in the environment |
| `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY` | `fresh-agent.ts` | The gateway and the key each agent run is given, and nothing else of this environment |

`analyze.ts` calls nothing: it reads the corpus, the draw and the round from disk.

## One round

Set `R` to a directory outside the workspace.

### 1. Build the corpus

```bash
bun scripts/approval-eval/build-corpus.ts --person '<owner login>' --out "$R/corpus"
```

`--person` is the login Dispatch records as the actor of the owner's own answers.
With no `--through <event id>`, the build walks the event log once to learn its newest event and pins the corpus there; it prints that id, and passing it again builds the same corpus.
It writes `corpus.jsonl`, `snapshot.json`, `counts.json` and `trees.json`, and prints the count of approval and question cases.
It exits 1 when the corpus holds no case and 2 when it could not run.

### 2. Draw the slices after the cut

```bash
bun scripts/approval-eval/draw.ts --corpus "$R/corpus" --cut <ISO 8601 time> \
  --out "$R/corpus/slices" --cache "$R/never-decide-cache"
```

A case answered at or after `--cut` is drawn; a case answered before it is training, which the many-shot recipes retrieve from.
The draw fills the fit, report and anchor slices (80, 250 and 48 approval cases; 20, 50 and 12 questions) with whole issues, and the rest is the reserve slice.
Write it into the corpus's `slices` directory: `analyze.ts` reads the draw from there.

The draw leaves out each case the never-decide rule holds, and counts them by kind.
The rule is one model call per case over the prose of `skills/owner-proxy/references/never-decide.md`.
`--cache` keeps its answers, keyed among other things on that prose, so a redraw pays for none of them again until the file changes.

It prints its seed.
`--seed <n>` with `--backlog-roots <that draw's draw.json>` repeats a draw from the corpus alone.

### 3. Score the recipe arms

```bash
agent-secrets TYPESAFE_API_KEY --reason '<why>' --ttl 15m -- \
  bun scripts/approval-eval/run-round.ts --corpus "$R/corpus" --slices "$R/corpus/slices" \
  --out "$R/round" --distillation <principles file> --deadline-seconds 840
```

The round has twelve arms: the recipes `bare`, `distilled`, `many-shot` and `both`, each on three models.
`--only <arm>` scores one arm, and `--k` sets the judgements for each case and arm (default 5).
`--distillation` is the file the `distilled` and `both` recipes carry.
Give it the principles the proxy reads, saved as a file, so a change to the principles is scored as a change to the skill is.

The Jev grant lasts 15 minutes, which is what `--deadline-seconds` is for.
Exit 10 means the deadline stopped the run with judgements left: run the same command again, and it resumes from `rows.jsonl`.
`--probe-only` makes one call to each endpoint and stops; `--max-cases <n>` is for a smoke run, never for a scored round.

### 4. Score the skill arm

```bash
bun scripts/approval-eval/fresh-agent.ts --corpus "$R/corpus" --round "$R/round" \
  --out "$R/fresh" --neighbours with
bun scripts/approval-eval/fresh-agent.ts --corpus "$R/corpus" --round "$R/round" \
  --out "$R/fresh" --neighbours without
```

Both arms run one agent binary (`--omp`, default `/opt/omp/bin/omp`) on one model, with the round's own `bare` prompt as the one message.
One arm's profile carries `skills/owner-proxy` as its only skill, so `skill://owner-proxy` resolves for it; the other carries no skill.
It scores the first `--cases` approval cases of the report slice (default 100), one judgement each, from the round's evidence cache, and the agent gets no Dispatch credential.

`with` puts the neighbours the round retrieved beside each case as `past-decisions.md`, and `without` writes no such file; `fresh-agent.json` keeps both shapes.
A second run over answers already under `--out` stops, unless `--answers resume` keeps them or `--answers re-ask` sets them aside.
It exits 0 when the skill arm beats the no-skill arm by more than the interval of the paired difference, 1 when it does not, 3 when an answer came from another model, and 2 when it could not run.

### 5. Read the report

```bash
bun scripts/approval-eval/analyze.ts --corpus "$R/corpus" --round "$R/round" \
  --out "$R/report" --confidence-table
```

For the approval cases and the question cases apart, the report prints each arm's agreement with the owner and the share it decides at 1 in 20: the threshold whose one-sided 90 percent Clopper-Pearson bound on the fit slice is at or under 0.05, applied to the report slice.
Beside them it prints the always-approve baseline, paired with each arm over the same cases.
`--confidence-table` adds one arm's counted confidence over 30 report cases, beside its counted confidence over the whole report slice.
`--out` gets `report.md`, `report.json` and one manifest for each slice.

The report is read over at least four arms and three models: with fewer it still prints, and exits 1.

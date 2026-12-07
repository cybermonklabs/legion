# The corpus of real plans

These are the plans that architect subagents wrote for twelve INFRA issues that closed in November
2026, for dispatch://INFRA-6542/spec#b-r-corpus (R7). The root's architect attached them to
dispatch://INFRA-6542 as dispatch://INFRA-6542/artifact/plan-corpus-md; this directory holds version 1
of that document: 14 plans, 8 normal and 6 optimized for speed.

- `<issue>-<variant>.md`: the plan's task blocks, in the order of its section of the document: each
  block's `:::plan_task{...}` line as its architect wrote it, with every attribute, and its closing
  `:::` line, with one blank line between blocks. A plan file holds no text of a block and no other
  line of the section, because this repository is public and that text names private
  infrastructure. The full text of each plan is the section of
  dispatch://INFRA-6542/artifact/plan-corpus-md at version 1 that its row below cites.
- `<issue>-<variant>.qnt`: the module `corpus_<issue>_<variant>` with `pure val PLAN`, the plan as a
  value of the type `Plan` of `../plan_form.qnt`, and the `quint test` `shapeTest`: the plan's shape
  by `shape(p)` of `../plan_form.qnt` is the number in the Model column below. The file names the
  role `Test` by `Tester`, because `quint test` runs each definition whose name ends in `Test`.
- `all.qnt`: the module `corpus` with `pure val CORPUS`, every plan in file order.

## Where each plan came from

| Plan file | Issue | Source | Variant |
| --- | --- | --- | --- |
| [INFRA-1042-normal.md](INFRA-1042-normal.md) | dispatch://INFRA-1042 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-1042, normal` | normal |
| [INFRA-1042-speed.md](INFRA-1042-speed.md) | dispatch://INFRA-1042 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-1042, speed` | speed |
| [INFRA-1232-normal.md](INFRA-1232-normal.md) | dispatch://INFRA-1232 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-1232, normal` | normal |
| [INFRA-1702-speed.md](INFRA-1702-speed.md) | dispatch://INFRA-1702 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-1702, speed` | speed |
| [INFRA-1742-normal.md](INFRA-1742-normal.md) | dispatch://INFRA-1742 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-1742, normal` | normal |
| [INFRA-2043-speed.md](INFRA-2043-speed.md) | dispatch://INFRA-2043 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-2043, speed` | speed |
| [INFRA-3193-normal.md](INFRA-3193-normal.md) | dispatch://INFRA-3193 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-3193, normal` | normal |
| [INFRA-3348-speed.md](INFRA-3348-speed.md) | dispatch://INFRA-3348 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-3348, speed` | speed |
| [INFRA-3585-normal.md](INFRA-3585-normal.md) | dispatch://INFRA-3585 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-3585, normal` | normal |
| [INFRA-4681-normal.md](INFRA-4681-normal.md) | dispatch://INFRA-4681 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-4681, normal` | normal |
| [INFRA-4681-speed.md](INFRA-4681-speed.md) | dispatch://INFRA-4681 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-4681, speed` | speed |
| [INFRA-479-normal.md](INFRA-479-normal.md) | dispatch://INFRA-479 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-479, normal` | normal |
| [INFRA-57-normal.md](INFRA-57-normal.md) | dispatch://INFRA-57 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-57, normal` | normal |
| [INFRA-988-speed.md](INFRA-988-speed.md) | dispatch://INFRA-988 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-988, speed` | speed |

## The modules that check each plan, and its last measured run

The Modules column names the main modules whose plans hold each plan, and the job of
`.github/workflows/ci-job-models.yaml` and its parts (its legs) that run them. INFRA-1232 normal is a plan of the fast
check's modules (`plan_workflow.qnt` and `fast_<text>.qnt`, the job `model-plan-workflow`, whose `checks` leg also runs
its `quint test`) and of the deep run's setups part (`deep.qnt`, `deep_<text>.qnt`, and alone at the family's bounds
`family_1232_<text>.qnt`: the legs `plan-workflow-setups-<text>` of the job `formal-models-deep`). INFRA-4681 normal,
INFRA-3193 normal and INFRA-3585 normal each have a corpus part of the deep run, the plan alone at the family's bounds
(`corpus_INFRA_<n>_normal_<text>.qnt`: the legs `plan-workflow-corpus-INFRA-<n>-normal-<text>` of
`formal-models-deep`). Every plan is in the deep run's simulator (`sim_deep.qnt` and `sim_deep_<text>.qnt`, through
`all.qnt`: the legs `plan-workflow-simulator-<text>` of `formal-models-deep`). Each step of those legs is one call of
`.github/scripts/quint-check.sh`. The model's README (`../README.md`), "The deep run's parts", gives each leg, and its
"Corpus plans that the deeper run's TLC stage does not hold" says why for each other plan. The time of each plan's last
measured run is here. The run, at
the head the row names, was one build Job for each plan, with one failed report for each step and every other bound 0:
TLC's run of the hold invariants for each text, within 1,800 s, and where it did not end, Quint's simulator (500
samples of 200 steps, seed 0x6542) on each invariant. dispatch://INFRA-6542/artifact/report-md gives every row and
trace. The build Job of each row at `be044c86` is `rp2-<plan>`, with the plan's name as in the first column; the two
rows at `997cc243` ran in the Jobs `infra6542-quint-mwqwf` and `infra6542-quint-gthcz`, one Job for each of the two
plans (dispatch://INFRA-6542/artifact/report-md@v3, "The runs of this document"). INFRA-3585 normal's later run, of the
16 hold properties alone with no time limit in build Jobs from `89909839`, ended in each text, which makes it a corpus
part; the model's README, "The deep run's parts", gives its states and times. The runs of the column
"Bounded at 27,000 s (approved, variant, variant2)" are TLC's runs of the 16 `hold` properties with the text's kept
`violate` properties, bounded at 27,000 s, in build Jobs from the throwaway commit `229aeac5`, and
dispatch://INFRA-6542/artifact/plan-workflow-corpus-27000s-2026-12-07-tar-gz at version 2 holds their logs.

| Plan | Modules: job, parts | Approved text | Variant | Bounded at 27,000 s (approved, variant, variant2) | Head |
| --- | --- | --- | --- | --- | --- |
| [INFRA-1042-normal](INFRA-1042-normal.md) | `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: no end in 1800 s (410,842 states); simulator: no violation | TLC: no end in 1800 s (387,353 states); simulator: no violation | no end: 4,818,391 distinct states, 1,055,980 in the queue at 26948 s; no end: 3,910,167 distinct states, 937,446 in the queue at 26956 s; no end: 3,930,332 distinct states, 942,249 in the queue at 26956 s | `be044c86` |
| [INFRA-1042-speed](INFRA-1042-speed.md) | `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: no end in 1800 s (330,107 states); simulator: no violation | TLC: no end in 1800 s (251,077 states); simulator: no violation | no end: 3,942,278 distinct states, 1,640,795 in the queue at 26949 s; no end: 2,988,225 distinct states, 1,266,761 in the queue at 26916 s; no end: 2,994,035 distinct states, 1,260,118 in the queue at 26914 s | `be044c86` |
| [INFRA-1232-normal](INFRA-1232-normal.md) | `plan_workflow.qnt`, `fast_<text>.qnt`: `model-plan-workflow`; `deep.qnt`, `deep_<text>.qnt`, `family_1232_<text>.qnt`: `formal-models-deep`, `plan-workflow-setups-<text>`; `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: holds, 13,082 states, 27 s; `completion` broken | TLC: holds, 18,478 states, 35 s | not run: a part | `997cc243` |
| [INFRA-1702-speed](INFRA-1702-speed.md) | `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: no end in 1800 s (645,355 states); simulator: no violation | TLC: no end in 1800 s (441,366 states); simulator: no violation | no end: 3,566,806 distinct states, 1,488,489 in the queue at 26949 s; no end: 3,000,250 distinct states, 1,242,855 in the queue at 26971 s; no end: 2,830,863 distinct states, 1,162,431 in the queue at 26921 s | `be044c86` |
| [INFRA-1742-normal](INFRA-1742-normal.md) | `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: no end in 1800 s (2,261,856 states); simulator: `completion` broken | TLC: no end in 1800 s (1,857,955 states); simulator: no violation | no end: 24,824,647 distinct states, 4,037,423 in the queue at 26946 s; no end: 19,929,835 distinct states, 4,018,177 in the queue at 26946 s; no end: 19,458,593 distinct states, 3,896,521 in the queue at 26946 s | `be044c86` |
| [INFRA-2043-speed](INFRA-2043-speed.md) | `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: no end in 1800 s (1,676,139 states); simulator: `completion` broken | TLC: no end in 1800 s (1,360,268 states); simulator: no violation | no end: 22,018,340 distinct states, 1,780,433 in the queue at 26947 s; no end: 16,973,519 distinct states, 3,150,323 in the queue at 26947 s; no end: 16,436,398 distinct states, 2,997,793 in the queue at 26946 s | `be044c86` |
| [INFRA-3193-normal](INFRA-3193-normal.md) | `corpus_INFRA_3193_normal_<text>.qnt`: `formal-models-deep`, `plan-workflow-corpus-INFRA-3193-normal-<text>`; `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: holds, 244,416 states, 464 s | TLC: holds, 418,120 states, 1237 s | not run: a part | `be044c86` |
| [INFRA-3348-speed](INFRA-3348-speed.md) | `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: no end in 1800 s (460,346 states); simulator: no violation | TLC: no end in 1800 s (250,316 states); simulator: no violation | no end: 7,682,465 distinct states, 3,028,333 in the queue at 26947 s; no end: 5,861,793 distinct states, 2,357,599 in the queue at 26951 s; no end: 5,831,930 distinct states, 2,343,724 in the queue at 26951 s | `be044c86` |
| [INFRA-3585-normal](INFRA-3585-normal.md) | `corpus_INFRA_3585_normal_<text>.qnt`: `formal-models-deep`, `plan-workflow-corpus-INFRA-3585-normal-<text>`; `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: holds, 724,732 states, 839 s; `completion` broken | TLC: no end in 1800 s (1,338,920 states); simulator: no violation | not run: a part | `be044c86` |
| [INFRA-4681-normal](INFRA-4681-normal.md) | `corpus_INFRA_4681_normal_<text>.qnt`: `formal-models-deep`, `plan-workflow-corpus-INFRA-4681-normal-<text>`; `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: holds, 137,504 states, 95 s | TLC: holds, 175,960 states, 143 s | not run: a part | `997cc243` |
| [INFRA-4681-speed](INFRA-4681-speed.md) | `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: no end in 1800 s (1,744,756 states); simulator: no violation | TLC: no end in 1800 s (1,380,254 states); simulator: no violation | no end: 12,048,027 distinct states, 3,126,599 in the queue at 26946 s; no end: 9,400,645 distinct states, 2,507,199 in the queue at 26947 s; no end: 8,799,015 distinct states, 2,320,016 in the queue at 26947 s | `be044c86` |
| [INFRA-479-normal](INFRA-479-normal.md) | `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: no end in 1800 s (395,785 states); simulator: no violation | TLC: no end in 1800 s (368,997 states); simulator: no violation | no end: 2,913,460 distinct states, 1,022,487 in the queue at 26949 s; no end: 2,448,641 distinct states, 884,355 in the queue at 26939 s; no end: 2,409,966 distinct states, 872,669 in the queue at 26941 s | `be044c86` |
| [INFRA-57-normal](INFRA-57-normal.md) | `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: no end in 1800 s (461,857 states); simulator: no violation | TLC: no end in 1800 s (558,450 states); simulator: no violation | no end: 3,228,312 distinct states, 1,160,917 in the queue at 26950 s; no end: 3,872,695 distinct states, 1,739,649 in the queue at 26953 s; no end: 4,131,878 distinct states, 1,847,507 in the queue at 26951 s | `be044c86` |
| [INFRA-988-speed](INFRA-988-speed.md) | `sim_deep.qnt`, `sim_deep_<text>.qnt`: `formal-models-deep`, `plan-workflow-simulator-<text>` | TLC: no end in 1800 s (264,359 states); simulator: no violation | TLC: no end in 1800 s (168,869 states); simulator: no violation | no end: 2,907,668 distinct states, 1,865,104 in the queue at 26953 s; no end: 2,306,281 distinct states, 1,473,332 in the queue at 26917 s; no end: 2,291,158 distinct states, 1,465,110 in the queue at 26962 s | `be044c86` |

## How the files are made

Run these from the repository's root. The document holds the private text, so it goes in a
temporary directory and never in the repository. `dispatch api` answers JSON, and `jq` takes the
document's Markdown out of it.

```sh
doc="$(mktemp -d)/plan-corpus.md"
dispatch api --path /api/v1/issues/INFRA-6542/artifacts/plan-corpus-md/versions/1 | jq -r .markdown > "$doc"
bun tests/models/plan-workflow/gen/plans.ts extract --check "$doc"  # writes nothing; exits 1 and names each plan file that differs
bun tests/models/plan-workflow/gen/plans.ts extract "$doc"          # writes corpus/*.md
bun tests/models/plan-workflow/gen/plans.ts write                   # writes corpus/*.qnt
bun test tests/models/plan-workflow/gen                             # fails when a committed .qnt or this README differs
for f in tests/models/plan-workflow/corpus/INFRA-*.qnt; do .github/scripts/quint-check.sh test "$f" --samples 1; done  # fails when shape(p) differs from the Model column
```

`extract --check` prints, for each plan file that differs, its name and its first differing line,
and exits 0 only when each of the 14 plan files is what `extract` writes from the document.

Nobody edits a `.qnt` file of this directory by hand. `gen/plans.test.ts` writes every `.qnt` file
again into a temporary directory and fails at the first line that differs from the committed file.

## How the script reads a plan

The script reads the `:::plan_task{...}` lines of a plan file and their attributes `#id`, `parent`,
`needs`, `steps`, `attests`, `merges` and `owner`, and no other attribute (the corpus has one more,
`serves`). It reads no text of a block, which the plan files do not hold.

- Each task block is a task. Tasks are numbered 0, 1, 2, … in the order of the blocks, and steps
  in the order of the blocks and then of the steps in `steps`.
- A block with `owner` is a task with a sub-owner (`sub: true`). A block whose `parent` names it is
  a part of that task. A block whose `parent` names a block with no `owner` is an element, which the
  plan form has none of: the script refuses the plan. It also refuses a `parent`, `needs` or
  `attests` that names no block of the plan.
- `needs`, `attests` and `parent` hold references `dispatch://.../artifact/<doc>#b-<id>`; the
  script takes the block id after `#b-`. `attests` present sets `hasAttests`. `merges="true"` sets
  `merges`.
- `steps` holds positions, separated by spaces; `+` joins steps into one position, which they share
  (`pos`). A step is `role` or `role:key`. `implementer` is `Impl`, `tester` is `Test`, `reviewer`
  is `Review`, and each other role (`planner`, `acceptance`, `architect`, …) is `Other`. A block with
  neither `steps` nor `owner` gets R5's default steps, `planner implementer tester+reviewer
  acceptance:owner` (no corpus plan has one).
- Agents: the issue's owner is agent 0. Each task with a sub-owner gets its own agent (1, 2, … in
  block order). A step with the key `owner` takes the owner of its task: 0 for a task at the top,
  its parent's sub-owner for a part. Each other key gets one agent, shared by every step with that
  key in the plan. A step with no key gets an agent of its own.
- The added part of R24 (`added` in `../plan_form.qnt`): for each task with a sub-owner that a step
  outside it attests, or that merges by itself, the script adds one part for each failure that the
  model allows (one): `added: true`, steps `implementer tester` with fresh agents, and needs every
  part of that task that is not added. The model brings it in when the sub-owner gets a return
  (`resetTarget` in `../workflow.qnt`). A comment in each value names its added parts. The plans
  with added parts: INFRA-1042 speed (`search`, `bar`, `model-table`, `answer`), INFRA-1702 speed
  (`render`), INFRA-3348 speed (`clock`), INFRA-479 normal (`l-cutover`, `a-cutover`) and INFRA-57
  normal (`r-server`, `s-twobuilds`).

## The model's counting rule

`shape(p)` in `../plan_form.qnt` counts each field as follows. The counted tasks `ts` are every
task whose lineage (the task, its parent, its parent's parent, …) holds no added part, so the added
parts never count. The counted steps `ss` are the steps of the counted tasks.

- **Tasks:** the counted tasks, `ts.size()`. A task with a sub-owner counts, and so does each part.
- **Parts:** the counted tasks that have a parent, `ts.filter(t => p.tasks.get(t).parent != -1).size()`.
- **Depth:** the largest lineage of a counted task, `lineage(p, t).size()`: 1 for a plan with tasks
  at the top only, 2 when a task at the top has parts, and one more for each level of parts below.
- **Steps:** the counted steps, `ss.size()`. Each step of a `+` group counts as one step. A
  sub-owner is not a step.
- **Shared keys:** the agents that do steps in more than one counted task,
  `agents.filter(a => ss.filter(s => p.steps.get(s).agent == a).map(s => p.steps.get(s).task).size() > 1).size()`.
  An agent is that of a key, or the issue's owner (`role:owner` at the top), or a sub-owner
  (`role:owner` in its parts), or the agent of one step with no key, which is in one task only. So
  `acceptance:owner` in two tasks at the top is one shared key, and a key that only one task uses is
  none.
- **Separate merges:** the counted tasks that merge by themselves, `mergesBy(p, t)`: a task with
  `merges="true"`, or a task at the top that no task needs.
- **Longest chain:** the most counted tasks on one path of needs, where a need counts only between
  two tasks with the same parent: two tasks at the top, or two parts of one task
  (`needsOf(p, t).intersect(ts).filter(j => p.tasks.get(j).parent == p.tasks.get(t).parent)`). A
  task with no need counts 1. A need on a task with a sub-owner is one link to that task, and the
  chain does not go on through its parts. In a plan with a cycle of needs, which the model refuses,
  it is the most tasks on a path that visits no task twice.

## Shapes

For each plan: each field by the rule above (Model), the count in the section's `### Shape` of the
document (Writer), and for each difference its cause. `rule`: the writer counted another way.
`plan`: the plan as written differs from the writer's count. No difference in the corpus has the
cause `plan`.

The table of the comment dispatch://INFRA-6542/comment/f0d54734-4d92-4735-be87-79cc5cde75c5, which
lists the writers' counts, differs from the sections in four cells: INFRA-1042 speed has 3 levels
there and 2 in its section, INFRA-988 speed 4 there and 3 in its section, and INFRA-1232 normal and
INFRA-3585 normal 0 separate merges there and 1 in their sections. For both INFRA-1042 plans,
INFRA-479 normal and INFRA-57 normal, its longest chain is the writer's count through the parts.
The Writer column below gives the sections.

### INFRA-1042-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 15 | 15 | |
| Parts | 10 | 10 | |
| Depth | 2 | 2 (two task levels) | |
| Steps | 35 | 35 | |
| Shared keys | 4 | 4 (`db`, `retriever`, `sql-review`, `palette`) | |
| Separate merges | 1 | 1 (`release`) | |
| Longest chain | 3 | 3 (`retrieval` → `bar` → `release`); 7 through the parts | rule: the 7 goes on through the parts of `retrieval` and `bar` (`index` → `ranking` → `queries` → `rows` → `send` → `prove-offers` → `release`); the model's chain stays among tasks with one parent |

### INFRA-1042-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 30 | 30 | |
| Parts | 22 | 22 | |
| Depth | 2 | 2 (the tasks at the top, and the parts) | |
| Steps | 39 | 39 | |
| Shared keys | 9 | 8 (`gw`, `srch`, `bar`, `score`, `ans`, `wr`, `sr`, `ux`) | rule: the model also counts agent 0, the issue's owner, which does `acceptance:owner` in `bar-search` and in `threshold`; the writer counted named keys only |
| Separate merges | 9 | 9 | |
| Longest chain | 3 | 7; 3 at the top (`bar` → `answer` → `threshold`) | rule: the 7 goes through the parts of `bar` and `answer` (`bar-open` → `bar-page-actions` → `bar-proof` → `answer-stream` → `answer-ops` → `answer-proof-ui` → `threshold`); the model's chain stays among tasks with one parent |

### INFRA-1232-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 3 | 3 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 (one task level) | |
| Steps | 5 | 5 | |
| Shared keys | 0 | 0 | |
| Separate merges | 1 | 1 (`root-verdict`) | |
| Longest chain | 2 | 2 | |

### INFRA-1702-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 21 | 21 | |
| Parts | 6 | 6 | |
| Depth | 2 | 2 (the top level, and the parts of `render`) | |
| Steps | 55 | 55 | |
| Shared keys | 5 | 3 (`sr`, `wt`, `rt`) | rule: the model also counts agent 0, the issue's owner (`acceptance:owner` on 5 tasks at the top), and the sub-owner of `render` (`acceptance:owner` on 4 of its parts); the writer names both "in addition" and leaves them out of its 3 |
| Separate merges | 16 | 15 (the tasks with `merges`) | rule: the model also counts `render`, a task at the top that no task needs; the writer leaves it out because each of its parts merges by itself first, so its merge holds nothing |
| Longest chain | 3 | 3 | |

### INFRA-1742-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 4 | 4 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 | |
| Steps | 9 | 9 | |
| Shared keys | 2 | 2 (`d`, `r`) | |
| Separate merges | 1 | 0 | rule: the model counts `accept`, a task at the top that no task needs; the writer counted tasks with `merges` only, and says the issue merges once, when `accept` is done |
| Longest chain | 3 | 3 | |

### INFRA-2043-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 6 | 6 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 (one task level) | |
| Steps | 9 | 9 | |
| Shared keys | 0 | 0 | |
| Separate merges | 2 | 2 (`controls`, `prove`) | |
| Longest chain | 3 | 3 | |

### INFRA-3193-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 5 | 5 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 | |
| Steps | 15 | 15 | |
| Shared keys | 5 | 5 (`core`, `lr`, `ops`, `or`, `owner`) | |
| Separate merges | 3 | 3 (`gate` and the two roll-out tasks) | |
| Longest chain | 4 | 4 | |

### INFRA-3348-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 16 | 16 | |
| Parts | 4 | 4 | |
| Depth | 2 | 2 (two task levels) | |
| Steps | 20 | 20 | |
| Shared keys | 3 | 3 (`tr`, `clk`, `lab`) | |
| Separate merges | 3 | 3 (`follow-check`, `texts-check`, `clock`) | |
| Longest chain | 4 | 4 (inside `clock`) | |

### INFRA-3585-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 4 | 4 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 (one task level) | |
| Steps | 6 | 6 | |
| Shared keys | 1 | 1 (`pg`) | |
| Separate merges | 1 | 1 (`prove-access`) | |
| Longest chain | 3 | 3 | |

### INFRA-4681-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 2 | 2 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 | |
| Steps | 8 | 8 | |
| Shared keys | 1 | 1 (`owner`) | |
| Separate merges | 2 | 2 | |
| Longest chain | 1 | 1 | |

### INFRA-4681-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 8 | 8 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 (one task level) | |
| Steps | 14 | 14 | |
| Shared keys | 0 | 0 | |
| Separate merges | 3 | 3 (`references`, `bot-row` and the release task) | |
| Longest chain | 3 | 3 | |

### INFRA-479-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 23 | 23 | |
| Parts | 8 | 8 | |
| Depth | 2 | 1 level of nesting | rule: the writer counts the levels below the top; with the top, 2 |
| Steps | 42 | 42 | |
| Shared keys | 7 | 6 (`lnames`, `rw`, `ld`, `env`, `ai`, `rai`), "plus `owner`" | rule: the model counts agent 0, the issue's owner, in the 7: it does the `architect:owner` steps of four tasks and the `acceptance:owner` steps of two; the writer lists it apart |
| Separate merges | 11 | 11 | |
| Longest chain | 7 | 7 at the top; 9 with the parts on that path | rule: the 9 goes on through the parts of `l-cutover` and `a-cutover`; the model's chain stays among tasks with one parent |

### INFRA-57-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 25 | 25 | |
| Parts | 20 | 20 | |
| Depth | 4 | 3 levels below the top | rule: the writer counts the levels below the top; with the top, 4 (`release` → `r-server` → `s-twobuilds` → `tb-*`) |
| Steps | 54 | 54 | |
| Shared keys | 5 | 5 (4 named keys and `owner`) | |
| Separate merges | 13 | 13 (12 with `merges`, and `e2e`) | |
| Longest chain | 4 | 9 | rule: the 9 goes through the parts of `s-twobuilds`, `r-server` and `release` (`s-rig` → `tb-server` → `tb-test` → `s-test` → `r-rollout` → `r-replicas` → `r-measured` → `arm` → `e2e`); the model's longest is inside `release`, `r-server` → `r-rollout` → `r-replicas` → `r-measured` |

### INFRA-988-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 45 | 45 | |
| Parts | 30 | 30 | |
| Depth | 3 | 3 (three task levels) | |
| Steps | 86 | 86 | |
| Shared keys | 1 | 1 (`rig`) | |
| Separate merges | 21 | 21 | |
| Longest chain | 9 | 9 | |

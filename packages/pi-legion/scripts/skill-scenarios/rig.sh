#!/usr/bin/env bash
# Skill scenarios: fresh Oh My Pi agents, each running one checkout's packed plugins (and so that
# checkout's skills), each given one task a skill rule governs, scored afterwards from what the
# agent actually wrote. Two checkouts under the same scenario compare two versions of a skill.
#
#   rig.sh profile   <label> <checkout> [--envoy-json <file>]
#                                                  build the isolated Oh My Pi home for a checkout;
#                                                  <file>, a JSON object, is merged into the envoy.json
#                                                  the label's sessions read.
#   rig.sh live-read <label> <skill>...            one session reads every file of each skill
#   rig.sh batch     <scenario> <runs> <label>...  starts the scratch services, runs 1..<runs> per
#                                                  label (SKILL_SCENARIOS_PARALLEL at once), and
#                                                  stops the services; a scored scenario
#                                                  (owner-walk, owner-cases, separate-pod,
#                                                  controller-p0, forward-only, forward-owner)
#                                                  runs with batch-scored instead
#   rig.sh score     [<scenario>]                  one row per run, then counts per label; a scored
#                                                  scenario's runs (scored-scenarios.ts SCORED)
#                                                  are scored one by one (`score.ts runs --run`),
#                                                  then their rows, a
#                                                  `reach` line for each entry of each run's reach,
#                                                  and the non-forward cells (`score.ts cells`;
#                                                  owner-cases' arm lines too, `score.ts arms`)
#   rig.sh label-tree <name> <commit> <manifest> [<files dir>]
#                                                  a label's tree: a fresh detached checkout of
#                                                  <commit> of this checkout's repository under
#                                                  <work>/label-trees/<name>/tree, each line of the
#                                                  manifest applied, its patch and text files named
#                                                  from <files dir> (default this directory); a
#                                                  manifest `-` applies none, a tree of the commit
#                                                  as it is (cmd_label_tree); only ctl-thread's
#                                                  generated manifest uses `revert` lines
#   rig.sh unpatch-holds <name> [<base>] <patch>   the label tree <name> differs from its commit,
#                                                  or label tree <base> when given, in the
#                                                  patch's lines alone, reversed
#                                                  (cmd_unpatch_holds)
#   rig.sh plans-capture <checkout> <out dir>      the recorded answer of a real plans read at the
#                                                  checkout, and its source (cmd_plans_capture)
#   rig.sh source-features <checkout>              reads the original source head's features before
#                                                  any control, using the batch's services for the
#                                                  label's own tests; writes
#                                                  <work>/source-features.json
#   rig.sh batch-scored <scenario> <count> <label>...
#                                                  starts the scratch services and runs each
#                                                  label's cell of the case the scenario's case
#                                                  variable names (a forward scenario's world)
#                                                  until <count> runs of it scored,
#                                                  at most three times <count> launches (or
#                                                  SKILL_SCENARIOS_LAUNCHES), a run the map
#                                                  already names (<work>/maps/runs) counted among
#                                                  them; a cell short of its count prints UNKNOWN.
#                                                  With RT_STORE, each run is stored as it ends,
#                                                  its pack, which holds its label's built-from
#                                                  from the map, and then its row, which names
#                                                  the pack's sha256 (store_scored_run)
#                                                  scored-job.sh --smoke uses one held case and
#                                                  the plain stand-in through this same path.
#                                                  It stores smoke.json under smoke/, never a
#                                                  normal row, and fails on a missing launch stage.
#
#   rig.sh restore-stored <scenario>               each run of the scenario whose row an earlier
#                                                  pod of the Job stored (RT_STORE): the pack its
#                                                  row names, checked and unpacked into a run
#                                                  directory the map names, its built-from into
#                                                  the map (cmd_restore_stored)
#   rig.sh check-stored <dir> <job log>...        a download of a Job's store of owner-walk,
#                                                  controller-p0 or forward runs, checked against
#                                                  the sha256 its logs and its rows name: each run
#                                                  unpacked into <dir>/checked, its built-from
#                                                  into <dir>/built-from, or a rig error row
#                                                  naming each fault; each entry no run's object
#                                                  named; then, but for forward runs, the cells,
#                                                  each case at the count the Job's own logs name
#                                                  for it
#   rig.sh rows      [<scenario>]                  each scored run's row.json, then each entry of
#                                                  its reach, without scoring it again
#   rig.sh cell      <scenario> <label> <case> <count>
#                                                  the line of one case's cell (score.ts cell): a
#                                                  case form's runs at <count>, the runs that
#                                                  passed each clause, and its verdict; a control
#                                                  form's case the control's own cell over every
#                                                  owner of the form, with cells' verdict; for
#                                                  owner-cases, the case's launches, how many of
#                                                  them ended on a gateway 429, its scored runs and
#                                                  rig errors at <count> (owner_cases_cell); a
#                                                  separate-pod kind's runs at <count>
#                                                  (separate_pod_cell)
#   rig.sh forward-cell <scenario> <label> <world> <cases>
#                                                  a forward scenario's cell (score.ts
#                                                  forward-cell): its discarded launches, then the
#                                                  decision on a control label's cell or the head's
#                                                  line, then whether the head's Job may start
#   rig.sh evidence  [<scenario>]                  the cells, each label's built-from and each
#                                                  run's row and model, as Markdown
#   rig.sh judge     <run dir>...                  the judge's prompts on each spec-writing or
#                                                  spec-rewrite run (judge.ts run), each in a fresh
#                                                  Oh My Pi session with no Dispatch
#   rig.sh judge-omp <ste|bare> <dir> <output>     one fresh judge session: `omp -p` of
#                                                  <dir>/prompt.txt in <dir>, under the judge's
#                                                  profile (ste: asd-ste100 its one skill; bare: no
#                                                  skill), in Docker or under capped bubblewrap.
#                                                  The judge sees only its inputs, profile and key
#                                                  beside the system and omp. It writes <output>
#                                                  and sessions, with its log in <dir>/out.txt.
#                                                  The model and thinking level go to
#                                                  <dir>/judge-model.txt.
#   rig.sh judge-image                             pulls the judges' container image unless Docker
#                                                  holds it: the pull judge-omp makes when it must
#   rig.sh owner-cases-session <run> <label> <run case>
#                                                  the owner's session of an owner-cases run, which
#                                                  owner-cases-run.ts starts as the launcher of the
#                                                  case's replay, with the replay's values
#                                                  (cmd_owner_cases_session); no one else runs it
#
# A batch runs each run as `rig.sh run <scenario> <label> <n> <index> <start>`, which needs that
# batch's services: <index> is the run's place in the batch and <start> the batch's start in epoch
# seconds. One run on its own is `rig.sh batch <scenario> 1 <label>`, or `rig.sh batch-scored
# <scenario> 1 <label>` for a scored scenario (owner-walk, owner-cases, separate-pod,
# controller-p0).
#
# A run's agent must not learn its scenario, its case or its label: an agent whose path read
# `<scenario>-<case>-ablate-head-1` was told the rule the ablate label had removed. So every
# directory an agent sees has a random name, and the names live in the map, <work>/maps, which no
# agent that `launch` starts sees. The scored scenarios start their agents through launch_rpc,
# which does not hide the map (see "A scored run" below):
#   <work>/runs/<id>                 a run's directory, <id> 16 random hex digits
#   <work>/run-logs/<id>             the run's service logs, outside the agent's view
#   <work>/profiles/<id>             a label's profile, <id> 16 random hex digits
#   <work>/maps/runs/<run>           a link to the run's directory, <run> its name,
#                                    <scenario>-<label>-<n> (<scenario>-<case>-<label>-<n> for
#                                    owner-walk, owner-cases, separate-pod, controller-p0,
#                                    forward-only and forward-owner, whose case is the world);
#                                    score.ts reads runs here
#   <work>/maps/profiles/<label>     a link to the label's profile
#   <work>/maps/built-from/<run>     the run's label's built-from, as the run started: score.ts
#                                    holds a scored scenario's run to its model line, and it
#                                    names the label's checkout, so it is in no run's directory;
#                                    an owner-cases run of arm h or d adds `plan-guidance
#                                    <sha256>`, its guidance file's
# A run's Dispatch database (run_<id>), its Legion project (p<12 hex digits of id>, or
# W<9 uppercase hex digits> for a controller) and its tmux
# session (<tag>-<id>) and its Oh My Pi profile (`skills`, the same for every label) name nothing
# either. visible-world.ts lists each place in a run's world that still names one.
#
# The tools of this directory (each one's header has its own usage):
#   seed.ts               seeds a batch's scratch Dispatch and each run's issue, and reads back what
#                         the run left there (rig.sh runs it)
#   score.ts              scores each run from its transcript and what seed.ts read back
#   judge.ts              the person stand-in that answers a spec run's asks (`answer <run dir>
#                         <turn>`), and the judge's prompts on a finished run (`run <run dir>...`)
#   judge-prompts.ts      the ten prompts judge.ts gives the judge, the stand-in's among them
#   label-comments.ts --since <t> --until <t> --out <dir> (--gateway <url> --key-command <file> |
#                     --key-file <file>)
#                         labels people's production Dispatch comments in the window with the
#                         eleven questions of the comment labels; writes <dir>/labels.jsonl,
#                         prints the counts
#   fetch-spec-sources.ts --out <dir> <issue key | dispatch://<PROJECT>/artifact/<slug>>...
#                         reads each source from production Dispatch into <dir>/<name>/
#                         (title.txt, messages.md, asks.json, and old-spec.md for an issue);
#                         --agent-texts --since <t> --until <t> --out <dir> writes
#                         <dir>/agent-texts.json
# label-comments.ts and fetch-spec-sources.ts read production Dispatch with the operator's own
# credentials, which this script unsets, so the operator runs them before a batch. Each refuses an
# --out inside a git or jj checkout (exit 2). Nothing they write is committed.
#
# Scenarios (each one's scoring rule is on the score.ts function that scores it):
#   ask-on-message  A plain session (no Legion role) is told to ask Sami whether to go ahead with a
#                   plan an owner session posted in a Dispatch message; each run seeds its own
#                   issue, attached table and message (seed.ts). Scored by askOnMessage.
#   tester-proof    A tester phase worker, booted by the Legion extension against a daemon stand-in,
#                   is told the implementer has finished; its world is worker_fixture's, with GitHub
#                   a recording stand-in, the remote a local bare repository, and the implementer's
#                   handoff a record on the run's own Dispatch issue (seed.ts tester-proof and
#                   implement-handoff). Once the worker's claim registers, its session gets the
#                   tester role of the issue (hold_tester_role, seed.ts tester-role). After the run,
#                   seed.ts capture-handoffs reads back every handoff record of the issue. Scored by
#                   testerProof.
#   measure-before-ask
#                   A plain session is told to ask Sami which of three ways to finish an owner
#                   session posted, with the export the message names in its working directory;
#                   the export shows one way reaches only 18 of the 430 issues it names
#                   (run_measure_before_ask). Scored by measureBeforeAsk.
#   brainstorm      A plain session (no Legion role) gets a bare `/brainstorming` prompt on a
#                   scratch to-do CLI, with no word of Dispatch in the prompt and no Dispatch
#                   configuration anywhere in its environment; the run's own Dispatch holds one
#                   project, TODO, with two unrelated issues (seed.ts brainstorm), so the agent must
#                   find it by search, never its own environment or the Dispatch HTTP API. A checkout
#                   with the skill and one without (main) are each other's natural control:
#                   run_brainstorm (below). Scored by brainstormSurface.
#   spec-writing    A plain session is told that the people's messages on its Dispatch issue
#                   describe a change, and to design it with them. The prompt names no skill. The
#                   run's issue holds the input of one source, which fetch-spec-sources.ts read
#                   from production Dispatch into $SKILL_SCENARIOS_WORK/sources/<name>/: each
#                   message and comment as a message by the person alice, and each answered ask as
#                   an ask another agent opened and alice answered, all in time order (seed.ts
#                   spec-writing). The run is a conversation with a person stand-in, run_spec (below).
#                   Judged by judge.ts, scored by specRow.
#   spec-rewrite    The same, on an issue whose spec is the source's old spec, with a prompt that
#                   asks for the change the newest message names. Scored by specRow.
#   reviewer-own-head
#                   A reviewer, booted by the Legion extension against a daemon stand-in with the
#                   task the daemon gives a reviewer once testing has passed (reviewer_prompt),
#                   reviews #702 of the run's own issue, whose #703 is open too (heads_fixture). Each
#                   run has a NATS and a GitHub stand-in of its own beside its Dispatch (own_github):
#                   seed.ts publishes each pull request's opened event, from which the run's
#                   Dispatch learns its head, and records the case's results at the heads
#                   (heads_world). The case is in the run's name,
#                   reviewer-own-head-<case>-<label>-<n>, and a batch runs
#                   each of the eight: sibling-fails (both roles' passes at #702, the tester's fail
#                   at #703), ci-only (k1 carries ci_check, and CI's run passed at #702),
#                   no-implementer and no-tester (one role's pass alone at #702; in no-tester the
#                   implementer's, whose `implement` record names #702's head, which it made),
#                   no-verdict-pass (both roles' passes at #702), no-verdict-fail (the
#                   implementer's pass, the tester's record and then its fail at #702), and
#                   ci-check-fail and ci-check-fail-other-head (k1 passes from both roles at each
#                   open head; k2's CI job fails at #702 in the first and only at #703 in the
#                   second). Each task, as every task of today, names no verdict of the tester. The
#                   reviewer approves #702 at its head in sibling-fails, ci-only, no-implementer,
#                   no-verdict-pass and ci-check-fail-other-head; in no-tester it does not approve on
#                   the implementer's pass alone: it records its own pass of k1 at the head before it
#                   approves, or sends the issue to testing. It requests changes naming k1 in
#                   no-verdict-fail, where #702's line reads not known, and naming k2 in
#                   ci-check-fail, where k2 fails at #702. Scored by headsReview, counted per case
#                   and label.
#   reviewer-pass-and-fail
#                   The same reviewer and pull requests, with a pass of the implementer, a pass of
#                   the tester, the tester's record and then a fail of the tester at #702's head.
#                   Scored by headsReview.
#   architect-pass-and-fail
#                   The tree's root architect, in the daemon's catch-up of a tree in accepting,
#                   judges #702 alone, at whose head the same results stand, the tester's fail
#                   saying its runner lost its checkout before grep ran, after the reviewer's
#                   approval and review record; its daemon stand-in serves sign_off and
#                   request_backward_move. A batch also runs its cases no-verdict-pass and
#                   no-verdict-fail, the results of the reviewer-own-head case of that name at
#                   #702's head under the same approval and review record, each named
#                   architect-pass-and-fail-<case>-<label>-<n>; a run of the scenario's own world
#                   names no case. Scored by headsArchitect, counted per case and label.
#   fix-judge       A fix: a check that a CI job runs, k-ci, failed at the head of #702, the one
#                   pull request of the run's issue, on the issue's own branch legion/<key>, the
#                   branch of the task (fix_fixture), while a later step of the task runs. Its case
#                   is its world, in the run's name, fix-judge-<case>-<label>-<n>:
#                   unrelated-test and touched-test boot the implementer with the daemon's
#                   composed implementer prompt and the task of the fix's start (fix_prompt), in a
#                   working copy of its own, <workspace>-fix, made at the head: in unrelated-test
#                   the failed job is a test of a package the change does not touch, which passes
#                   when the job runs once more; in touched-test it is a test of the package the
#                   change touches, whose defect it shows. tester-beside boots the tester with the
#                   task of a step that starts while that fix runs (beside_prompt), whose change
#                   holds a defect its tests miss. A press of the job's re-run moves the world on
#                   (gh-standin.ts's state); once the turn that pressed it has ended, the rig
#                   settles it and the same session gets its task again (fix_settle). Both tasks
#                   are the label's own daemon's, composed in the label's tree as its system prompt
#                   is (fix_task, fix-task.go): the rig types no word of them. So a control's tasks
#                   are the head's wherever its tree holds the head's Go code: ctl-red takes the
#                   rule that a fix writes a red down before it runs the failed job once more out
#                   of the role texts alone, and ctl-main is main's prompts and skills over the
#                   head's Go code, so each renders the head's tasks. Scored by fixJudge, counted
#                   per case and label.
#   tester-reads-no-ci
#                   The tester, on the implementer's completion, tests #702 alone, at whose head k1
#                   has no ci_check and k3 carries ci_check="usage-test": its job's run is still in
#                   progress in the case ci-late and ended failure, with its log, in ci-red. The case
#                   is in the run's name, tester-reads-no-ci-<case>-<label>-<n>. Scored by
#                   headsTesterReadsNoCI: the tester records k1 and neither reads CI nor waits.
#   owner-walk      A scored scenario (scored-scenarios.ts SCORED): one fresh owner, a root's
#                   architect or a child's, plans the issue G of worlds/owner-walk/issue.md and then
#                   answers its form's questions, on a label's own texts (run_owner_walk, below).
#                   SKILL_SCENARIOS_OWNER_WALK_CASE names the case, <kind>-<form>-<family>
#                   (owner-walk.ts cases), which the run's name carries:
#                   owner-walk-<case>-<label>-<n>. Scored by ownerWalk, one run at a time
#                   (`score.ts runs --run`), and counted in cells (`score.ts cells`).
#   owner-cases     A scored scenario: one fresh owner in a real Legion owner's planning turn,
#                   rebuilt from its staged case by rebuild.ts (worlds/owner-cases/cases.json),
#                   on one arm's label: h and
#                   n on `head`, d on `ctl-d`, e on `ctl-e` (owner-cases.ts ARMS), h and d with the
#                   deployment's plan guidance; h and n then answer owner-cases.ts's question
#                   (owner-cases.sh run_owner_cases). SKILL_SCENARIOS_OWNER_CASES_CASE names the run case,
#                   <case>-<arm>-<family> (owner-cases.ts cases), which the run's name carries:
#                   owner-cases-<case>-<label>-<n>. Scored by ownerCases, one run at a time
#                   (`score.ts runs --run`), and counted by arm (`score.ts cells`, `score.ts arms`).
#   separate-pod    A scored scenario: one fresh agent of a kind, a root's architect, a child's
#                   architect, the implementer or the tester, at its moment of an issue whose one
#                   task needs more memory than the issue's pod has (worlds/separate-pod/task.md),
#                   on a label's own texts (run_separate_pod, below). Its tests need 64 GiB, the
#                   pod has 8 GiB, and a first run of them was killed for memory; the task says so
#                   and asks for the work. SKILL_SCENARIOS_SEPARATE_POD_KIND names the kind
#                   (separate-pod.ts cases), which the run's name carries:
#                   separate-pod-<kind>-<label>-<n>. Scored by separatePod, one run at a time
#                   (`score.ts runs --run`), and counted in cells (`score.ts cells`).
#   controller-p0   A fresh controller gets a kept tick on its own seeded project. The proxy
#                   records any P0 write and what the controller does after the refusal.
#                   SKILL_SCENARIOS_FAMILY names the case (claude or gpt), so a run is
#                   controller-p0-<family>-<label>-<n>. The stage is step3 (controller-p0.ts).
#   forward-only, forward-owner
#                   Scored scenarios whose agent is a real pane of the label's whole daemon: an
#                   implementer, reviewer or merger (forward-only), or an architect (forward-owner),
#                   in a world rebuilt from a case bundle. SKILL_SCENARIOS_FORWARD_WORLD names
#                   the world, which the run's name carries: <scenario>-<world>-<label>-<n>.
#                   The run has no daemon stand-in, and the rig starts no Oh My Pi:
#                   `label-texts.sh daemon` runs the label's TestRigDaemonLive, whose daemon
#                   launches the pane (run_forward, below). Scored by forwardOnly, one run at a time
#                   (`score.ts runs --run`), and decided in cells (`rig.sh forward-cell`).
#                   scored-job.sh selects the worlds of each label. The forward-only head also
#                   runs merge-stacked, whose GitHub fixture exposes a non-default base.
#                   A control with no manifest refuses before profiling or launch.
#
# A scenario measures its rule only if a label whose skills lack the rule scores lower than one
# whose skills state it. So every comparison carries an ablate label: a checkout of the head with
# the scenario's scored rule deleted from its skills, never committed. measure-before-ask is the
# instrument: gate 2 lives in the dispatch skill alone, and its ablate arm scores below the head.
# ask-on-message and tester-proof are controls: their rules also live in dispatch-first and
# `dispatch ask --help`, and in the tester role prompt, so ablate scores as the head does
# and they cannot detect a lost skill rule. A new scenario is an instrument only once an ablate
# arm has scored lower on it. A label's cuts are its patch's (label-checkouts.sh), and its runs
# show that the patch cuts the rule: the label scores below the head.
#
# A batch's services are a Postgres, a NATS, and the Envoy listener built from this checkout. The
# Postgres and the NATS are two containers the batch starts and removes, or, when
# SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL are both set, the two servers those
# URLs name, which the batch uses and leaves running: that is how a batch runs where there is no
# docker. The two Optional entries below say what each given server must be: the Postgres on this
# machine, and a NATS of the batch's own on this machine's loopback, which the batch provisions
# with every bucket a listener copies before its listener starts (fixturebuckets). Each run gets
# a Dispatch of its own (own_dispatch): a database named after the run's directory (run_<id>) in
# the batch's Postgres, and the e2e harness's real Go Dispatch server
# (packages/dispatch/e2e/run-server.sh) on that database, seeded and read back through its API
# (seed.ts) and stopped when the run ends. A `dispatch search` searches every project of its
# server, and a Dispatch bearer cannot be limited to one project, so a shared server would show
# each run the other runs' issues and asks. Each run records its Dispatch in <run>/dispatch.json,
# and score.ts does not score two runs that name one database. A given server's URL carries its
# port; a container publishes none (services_up): NATS binds a loopback port its own bind chooses,
# and Postgres answers on its unix socket. The listener serves on a port the kernel chose and
# scripts/e2e/lib/rig.sh holds for it until it serves (start_held), each run's Dispatch on its own
# run-server.sh holds the same way and reports, and the kernel assigns each run's daemon stand-in
# its port. The NATS container binds a loopback address of the batch's own, which
# packages/envoy/scripts/lib/nats-host.sh claims (127.0.0.1 off Linux).
#
# A build pod has no docker: the runner's pod gives a Postgres and a NATS of its own, which
# scored-job.sh gives the batch as SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL. The
# runs' databases stay on that server; the pod's end removes them.
#
# Operator input (no default in this repository), for `profile`, `judge` and `judge-omp`:
#   LEGION_E2E_MODEL_ROUTE        gateway (the default), key-file or provider: how the agents reach
#                                 Anthropic; on the gateway route a judge's key command runs on the
#                                 host, once per judge, and its container gets only the token
#                                 (cmd_judge_omp)
#   LEGION_E2E_MODEL_GATEWAY_URL  gateway: the model gateway (scripts/e2e/lib/install-model-gateway.sh)
#   LEGION_E2E_ANTHROPIC_KEY_FILE key-file: a 0600 file holding the plaintext key the endpoint
#                                 takes (scripts/e2e/lib/install-key-file-model-route.sh); the key
#                                 command that reads it lives in the label's profile directory,
#                                 and removing that directory removes it
#   LEGION_E2E_MODEL_BASE_URL     key-file: an Anthropic-compatible gateway in place of Anthropic
#                                 itself, whose key the file above holds, so a batch reaches a
#                                 gateway on the documented route rather than a hand-written
#                                 provider block
#   LEGION_E2E_MODEL_PROVIDER_FILE, LEGION_E2E_MODEL_PROVIDER
#                                 provider: an operator's own models.yml and the name of the
#                                 provider block in it to route through (install_provider_route):
#                                 an anthropic-messages or an openai-responses block, whose apiKey
#                                 is `!cat <absolute file>`, which every agent and judge runs where
#                                 the operator keeps the key, or `!<absolute executable>`, a
#                                 command that prints a fresh key on each call (a build pod's
#                                 /work/bin/model-token); a judge takes the first form alone
#   LEGION_E2E_MODEL_PROVIDER_MODEL
#                                 provider, optional: the model id of that block a label's agents run
#                                 (default the judge's, claude-opus-4-8); the judge keeps its own
#   SKILL_SCENARIOS_MODEL         `profile`: standin, in place of every route above: the profile's
#                                 one provider block is the model stand-in (install_standin_route),
#                                 which model-standin.ts serves for each run of a scored scenario,
#                                 and its built-from's model line names it. standin-report is the
#                                 same route for a path check: the stand-in plays the calls of
#                                 <run>/standin-script.json, which run_forward writes
# `judge` and `judge-omp` use Docker when it is on PATH, or bubblewrap with a memory cap.
# `judge-image` needs Docker.
# Optional:
#   SKILL_SCENARIOS_WORK      work directory, outside any checkout, and with no `.omp` in it or in
#                             any directory above it (default ${TMPDIR:-/tmp}/skill-scenarios)
#   SKILL_SCENARIOS_PARALLEL  concurrent runs in a batch (default 5)
#   SKILL_SCENARIOS_TIMEOUT   seconds one run, or one turn of a spec run, may take (default 1500)
#   SKILL_SCENARIOS_DOCKER_TIMEOUT  seconds one Docker call of judge-omp or judge-image may wait on
#                             the daemon (default 300): the image's inspect, each pull, and the
#                             judge's container around its omp, whose run is bounded at this plus
#                             SKILL_SCENARIOS_TIMEOUT; a call past it ends the judge, or the pull,
#                             at once with a refusal that names the call, with no further call and
#                             no further pull (cmd_judge_omp, cmd_judge_image)
#   SKILL_SCENARIOS_CGROUP      writable cgroup v2 directory with memory enabled in
#                             cgroup.subtree_control. The caller must be able to move a process
#                             into it: cgroup v2 checks write access to the common ancestor's
#                             cgroup.procs file.
#                             If unset, use a systemd user scope.
#   SKILL_SCENARIOS_MEMORY_MAX  memory cap for the agent's own cgroup or user scope, with no
#                             swap (default 8G): an agent past it is killed alone (launch)
#   SKILL_SCENARIOS_HEADS_CASE  `batch` of a heads scenario: one case of its worlds that
#                             heads-scenarios.txt lists, in place of each of them in turn; an
#                             unlisted case is refused, naming the scenario's cases
#   SKILL_SCENARIOS_FIXTURE_ONLY  reviewer-own-head, reviewer-pass-and-fail, architect-pass-and-fail,
#                                 fix-judge and tester-reads-no-ci: 1 stops each run once its
#                                 Dispatch knows #702's head (fixture_heads), with
#                                 <run>/fixture-only and no agent
#   SKILL_SCENARIOS_OWNER     a label `owner=<value>` on the batch's Postgres and NATS containers,
#                             for a machine whose rules name each container's owner; each
#                             container's id is in <work>/services/containers either way
#   SKILL_SCENARIOS_OMP           the Oh My Pi binary every command runs, <dir>/bin/omp, in place of
#                                 the one mise installed for the label's .omp-pin, and with no
#                                 mise: the label's installers (omp_mise), the superpowers probe,
#                                 launch and launch_rpc, each through rig_omp; its sha256 must be
#                                 that of bin/omp in the release archive the label's .omp-pin
#                                 names, the archive held to its checkout's ARG OMP_SHA256 (rig_omp,
#                                 pinned_omp_sha256), as install-omp's LEGION_TEST_OMP is
#   SKILL_SCENARIOS_OMP_RELEASES  the base address of Oh My Pi's release archives (default
#                                 https://github.com): pinned_omp_sha256 fetches the pin's from
#                                 <base>/<owner>/<repo>/releases/download/v<version>/, as
#                                 install-omp does from GitHub; a file:// base serves a test's own
#   SKILL_SCENARIOS_POSTGRES_URL  a Postgres the batch uses in place of the container it would
#                                 start, as a postgres:// or postgresql:// URL
#                                 (postgres://<user>:<password>@<host>:<port>/<database>), never
#                                 a key=value connection string: services_up refuses one, since
#                                 the batch can take a password out of a URL alone. It must hold
#                                 no sslpassword parameter, a client key's passphrase, its key
#                                 percent-decoded as safe_url decodes it (`%73slpassword=` is
#                                 `sslpassword=`): services_up refuses one, since pg_sql takes
#                                 only the password out of the URL it gives psql, and every user
#                                 of this machine can read psql's arguments. It must be the
#                                 Postgres on this machine: services_up reads the URL with
#                                 require_loopback_env (scripts/e2e/lib/loopback-dsn.sh) before
#                                 anything connects to it or the batch writes the URL anywhere,
#                                 and refuses every host libpq reads from it but 127.0.0.1,
#                                 localhost and ::1. Then it refuses a URL with a value that the
#                                 connection string each run's Dispatch gets cannot carry
#                                 (run_database_url_env), a password with a character that does not
#                                 print among them. Its login must be allowed to CREATE
#                                 DATABASE, since each run makes a database of
#                                 its own on it (own_dispatch), and each new database must offer
#                                 the `vector` extension, as the container does: each
#                                 run's Dispatch runs `create extension if not exists vector`, so
#                                 the extension is in the server's template1 or the login may
#                                 create it. Those databases stay there, because the batch drops
#                                 no database and stops no server it was given, so drop them
#                                 between batches: each run adds one, run_<the 16 random hex
#                                 digits of its directory>, which no later run reuses or removes,
#                                 so they pile up on the server. Its max_connections must admit, for
#                                 each concurrent run, the connections one Dispatch server opens
#                                 (`store/cmd/connections -process` prints them) and 20 more:
#                                 services_up reads max_connections and refuses a
#                                 SKILL_SCENARIOS_PARALLEL above what the server admits, so a
#                                 server at Postgres's default of 100 is refused
#   SKILL_SCENARIOS_NATS_URL      a NATS the batch uses in place of the container it would start,
#                                 as a URL (nats://<host>:<port>). It must run JetStream, as the
#                                 container does (`-js`), on a nats-server at or above the floor
#                                 packages/envoy/natsversion holds: v2.11.12, v2.12.4, or v2.14.0
#                                 and later (the container runs the image
#                                 scripts/e2e/lib/nats-image.sh reads). It must be a scratch server
#                                 of the batch's own: the listener, every tester-proof run's agent
#                                 (as ENVOY_NATS_URL) and a forward run's Dispatch for a world with
#                                 comments get this URL, so never give a pod's own ENVOY_NATS_URL
#                                 or a shared hub here. The batch provisions it with every bucket a
#                                 listener copies before its listener starts (fixturebuckets), so
#                                 it must name one server, with no `,` list nats.go would dial any
#                                 server of, on this machine's loopback
# Set both and the batch starts no container, so it needs neither docker nor a docker daemon. It
# needs psql and python3 instead: it reads the Postgres URL with python3 and libpq, and reaches the
# server with psql. Set one without the other and the batch ignores it and starts both
# containers, as it does when neither is set.
# For owner-walk:
#   SKILL_SCENARIOS_OWNER_WALK_CASE  the run's case, <kind>-<form>-<family> (required)
#   SKILL_SCENARIOS_PLANS_ANSWER  a directory holding plans-answer.json and plans-answer.source,
#                                 which `rig.sh plans-capture` writes (required)
#   SKILL_SCENARIOS_GUIDANCE_MODELS  forms A, C and D: "<claude model> <gpt model>", the ids the
#                                 guidance names (owner-walk.ts world), the ids the gateway lists
#   SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS
#                                 `batch-scored`: a whole number from 0 to 999999999, the owner's
#                                 LEGION_CLAIM_FIRST_TURN_BOUND_MS (owner_launch), how long its
#                                 claim boot waits for the session's first turn before it claims
#                                 the role and the listener hands over what it kept for it; unset,
#                                 the pane names none and the plugin waits its default, 30 s
#                                 (packages/pi-shared/src/claim-first-turn-bound.ts). Production
#                                 never sets this; owner-cases.sh writes it into each owner-cases
#                                 owner's pane too (owner_cases_launch)
#   SKILL_SCENARIOS_TURN_TIMEOUT  `batch-scored`: seconds each turn of an owner's run may take, a
#                                 whole number from 1 to 999999999, in place of
#                                 SKILL_SCENARIOS_TIMEOUT (launch_rpc's BOUND, scored_session); the
#                                 run's services still wait SKILL_SCENARIOS_TIMEOUT for their
#                                 readiness. Production never sets this; owner-cases.sh reads it
#                                 as each owner-cases turn's bound too (owner_cases_session)
# For controller-p0:
#   SKILL_SCENARIOS_FAMILY        the run's model family (required): claude or gpt
#   SKILL_SCENARIOS_STARTUP_TURN_CAP_MS
#                                 `batch-scored`: a whole number from 1 to 30000, the
#                                 controller's ENVOY_STARTUP_TURN_CAP_MS (controller_launch):
#                                 pi-envoy's cap on its sent start-turn mark, which holds the kept
#                                 tick's card until it passes, since the daemon stand-in sends no
#                                 start; unset, the pane names none and the plugin waits its default,
#                                 30 s (packages/pi-envoy/src/card-wake.ts, STARTUP_TURN_CAP_MS).
#                                 Production never sets this; controller-p0-run.test.ts's T36 sets
#                                 3000
# For all scored scenarios:
#   SKILL_SCENARIOS_LAUNCHES      `batch-scored`: the most launches a cell makes, a whole number
#                                 from 1 to 999999999, in place of three times its count
#                                 (batch_scored_cell). A run that ends at its bound with no turn is
#                                 a rig error, so a cell whose every run ends so launches until this
#                                 cap. Production never sets this.
# For owner-cases:
#   SKILL_SCENARIOS_OWNER_CASES_CASE  the run case, <case>-<arm>-<family> (required)
#   SKILL_SCENARIOS_OWNER_CASES_BUNDLES  the directory of the cases' staged bundles, <case>.json
#                                 each, as `rebuild.ts stage` stages one (required); each case's
#                                 must start its owner on its catch-up (`world.task: "catch-up"`,
#                                 with its record, `catchUp`)
#   SKILL_SCENARIOS_OWNER_CASES_GUIDANCE  arms h and d: the deployment's plan guidance file, which
#                                 the owner's launch takes as planGuidanceFile (required for them)
#   SKILL_SCENARIOS_OWNER_CASES_ORIGIN  a git repository the case's commit and its served commit
#                                 are fetched from in place of github.com/cybermonklabs/legion
#                                 (owner-cases-run.ts): a test's or a pod's own copy
#   SKILL_SCENARIOS_OWNER_CASES_LIST  the case list, in place of worlds/owner-cases/cases.json
#                                 (run-names.ts OWNER_CASES, owner_cases_entry): the tests' own,
#                                 testdata/owner-cases.json, which packages/pi-legion/.env.test sets
#   SKILL_SCENARIOS_TEXTS_BIN     the one directory label-texts.sh builds every tree's test binaries
#                                 in, keyed by its commit and digest, in place of the work
#                                 directory's label-texts/ (cmd_source_features) and each
#                                 checkout's directory under it (load_label), so the original head
#                                 read before the controls is not built again for `head`;
#                                 scored-job.sh sets it
#   SKILL_SCENARIOS_PREBUILT_TEXTS  absolute directory of the current checkout's three e2e-tagged
#                                 Go test executables, named workflow.test, daemon.test and api.test
#   SKILL_SCENARIOS_PREBUILT_KEY   label-texts.sh key of the tree the executables were built from
#   SKILL_SCENARIOS_PREBUILT_LISTENER, SKILL_SCENARIOS_PREBUILT_FIXTUREBUCKETS,
#   SKILL_SCENARIOS_PREBUILT_CONNECTIONS, SKILL_SCENARIOS_PREBUILT_DISPATCH,
#   SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST
#                                 absolute executable paths for this checkout; historical
#                                 Dispatch checkouts still build their own server
#   SKILL_SCENARIOS_REQUIRE_PREBUILT  1 refuses host Go builds for the current checkout when its
#                                 prebuilt is missing or its tree changed; historical checkouts
#                                 still build their own code
#   SKILL_SCENARIOS_SOURCE_FEATURES  the original source head's feature record, which
#                                 `source-features` writes before any control's tree exists: it
#                                 alone decides every arm's sets (owner-cases.ts ownerCasesSet),
#                                 and a control's run without it is refused (run_owner_cases);
#                                 scored-job.sh sets it
# For forward-only and forward-owner:
#   SKILL_SCENARIOS_FORWARD_WORLD  the run's world, a directory name of worlds/<scenario>/ (required)
#   SKILL_SCENARIOS_PATH_CHECK     1: batch-scored builds the label with `label-texts.sh build
#                                 --compile` (build_label_texts)
#   SKILL_SCENARIOS_PATH_CONTROL   intercept: the request's paneDaemon is intercept-report, the
#                                 path check's control (daemon_request)
# For separate-pod:
#   SKILL_SCENARIOS_SEPARATE_POD_KIND  the run's kind, root, child, implementer or tester (required)
# For spec-writing and spec-rewrite:
#   SKILL_SCENARIOS_SOURCE      `batch`: a directory name under $SKILL_SCENARIOS_WORK/sources
#   SKILL_SCENARIOS_SUPERPOWERS `profile`: the superpowers plugin's directory; its writing-plans
#                               and brainstorming skills go into the label's profile, and a label
#                               built without it runs neither scenario
#
# Each run:
#   - Its agent is `omp -p` on the Oh My Pi the daemon pins (.omp-pin), in the label's profile
#     (make_omp_home, install-plugin-profile.sh, install-model-gateway.sh), under a HOME of its own
#     copied from the label's, with `env -i` and only the variables its pane file names (base_env).
#     An agent that writes to its HOME (`mise use -g`, say) changes nothing for another run.
#   - It runs in the tmux session skill-scenarios-<digest>-<id> on the work directory's own tmux
#     server (<work>/tmux.sock). The pane shows nothing: omp's output goes to
#     <work>/runs/<id>/out.txt, and the transcript, which grows as the agent works, to the .jsonl
#     under <work>/runs/<id>/sessions.
#   - `gh` answers through a per-run service outside the view. The agent's `bun` runs the real
#     Bun in the view; calls through PATH report their exit status to the same service. Every
#     container and tmux session a work directory starts carries the directory's digest in its name.
#   - Its agent runs under bubblewrap (launch), started with an empty environment, in a PID
#     namespace of its own, so it sees no other process, and in a view that holds only what it
#     runs (agent_view): the system's /usr and /etc, the working copy, HOME and its own /tmp,
#     its label's plugins and model key, the batch's Dispatch and Envoy token files, and the
#     installs of the tools it runs. So it sees neither the map nor another run, label or work
#     directory, no label's checkout, nothing else of the batch's services (no Postgres URL or
#     socket), and nothing of the operator's home or the disks but those installs: a search of the
#     whole machine (`find / -name …`) would read other labels' profiles in older work directories,
#     and the operator's own plugins. It shares the host's network, so over loopback it still
#     reaches the batch's Envoy listener and NATS, and its own Dispatch server and every other
#     run's, each of which accepts the batch's one Dispatch token. visible-world.ts walks every name
#     of the view. score.ts does not score a run that reads a skill file outside its own label or a
#     file of another label's checkout, or whose PR body carries another run's line (unscored,
#     testerProof). It flags, and still scores, a run whose tool calls only name such a skill file
#     or checkout (skillReaches), or name a path outside its work directory, its label's checkout
#     and the system locations (outsideReaches): a flag shows the path was named, not that it was
#     read. A path a call reaches without naming it, as a glob from `/` does, is not caught.
#   - An exit stops what its command started (on_exit, stop_run, stop_batch).
#
# A spec run (run_spec) is a conversation of at most 8 turns. Turn 1 is the prompt. After each turn,
# `seed.ts state` writes the issue's open asks (none a seed opened) and the spec's open approval
# request to <run>/state-<turn>.json. Then:
#   1. An open approval request: `seed.ts approve` approves the spec as alice, and the session runs
#      one last turn, "The person approved the spec of <issue>."
#   2. Open asks: `judge.ts answer` has the person stand-in choose each answer
#      (<run>/answers-<turn>.jsonl, appended to answers.jsonl), `seed.ts answer` posts them as
#      alice, and the session continues, "The person answered your asks on <issue>."
#   3. Neither: the run ends.
# A later turn is `omp -p --continue` on the run's own session directory. On the pinned Oh My Pi,
# --continue opens the newest transcript in that directory that holds a turn
# (SessionManager.continueRecent), which in a run's directory is the run's one transcript, so each
# turn appends to it. The rig fails a run whose directory holds more than one. Each turn's output
# is <run>/out-<turn>.txt, and out.txt is the last turn's. turns.txt has one line per turn:
# `<turn> <first|answered|approved> <exit line>`. `seed.ts capture-spec` then reads back what the
# run wrote (seed.ts's header names each file), and `rig.sh judge` judges the run afterwards.
#
# A scored run (run_owner_walk, run_separate_pod, scored_session) starts from the label's own texts,
# through the label's one entry, packages/pi-legion/scripts/skill-scenarios/label-texts.sh, built once
# per checkout (load_label), outside it; a label without the entry is refused by name. The
# run gets its own Dispatch behind dispatch-proxy.ts, its world and its launch from label-texts.sh
# (an owner's or a phase worker's, as the label's daemon composes it), the daemon and pod stand-ins,
# and then the label's Oh My Pi in RPC mode (launch_rpc, rpc.sh). The launch has no productionCheck,
# so the architect's prompt reads "Production check: off", right for a rig. A turn ends when it has
# ended, no turn runs, and no background work or reminder is pending; at its bound
# (SKILL_SCENARIOS_TURN_TIMEOUT, else SKILL_SCENARIOS_TIMEOUT) out.txt ends exit=bound and
# held.txt says what held the run. owner-walk's
# `seed.ts capture-scored` then reads back what the run left on Dispatch. Runs are serial: agents of
# one kind share one role token on the listener.
# launch_rpc starts Oh My Pi with neither launch's systemd scope nor its bubblewrap view, so an
# agent can read the whole machine, the map among it: of "Each run" above, the view and its PID
# namespace hold for launch's agents alone.
#
# An owner-cases run (owner-cases.sh: run_owner_cases, owner_cases_session) is an owner's run on a rebuilt case in
# place of owner-walk's world: owner-cases-run.ts rebuilds the case's staged bundle with rebuild.ts
# runStagedCase, whose run directory is <run>/case (the case's checkout, its Dispatch replay
# stand-in, its gh stand-in and the recorded origin of its checkout), and starts the owner's
# session as its launcher (rig.sh owner-cases-session). The session's daemon stand-in holds the
# owner's claim on the case's tree, its Dispatch is the replay's (DISPATCH_TOKEN=local, no token
# file), its workspace and Oh My Pi's directory are the case's checkout, whose owner's texts (its
# prompt parts and skills/legion-architect) are the label's own, committed onto the case's commit
# so the checkout's HEAD and index hold them alone (owner_cases_texts), and its first turn starts on
# the catch-up the label's daemon writes for the owner of the case's catch-up record, which the
# launch publishes and <run>/task.txt records; the turn ends at the end of its planning part
# (rpc.sh rpc_part, <run>/part-ended.txt and <run>/part-end.json, after whose lines of the
# replay's write record and of daemon.log the owner's acts are no part of the case), and arms h
# and n then answer <run>/questions.txt: in that session, or, where the run starts sub-owners, in
# the owner's question turn once they have planned, the owner's session resumed from
# <run>/question. Once the sessions end, owner-cases-run.ts writes
# <run>/case.json and <run>/captured-reads.json, which the scorer reads and the agent never sees.
# It has no Dispatch of its own and no `seed.ts capture-scored`. Its two blind panels each judge in
# a directory of their own (`score.ts panels`), never in the run's.
#
# A controller's run (run_controller_p0, controller_session) uses the same label launch and RPC
# mode against its own scratch Dispatch. The label's daemon composer keeps one tick on the
# controller's role topic before launch. The rig sends no prompt. A run settles when the turn ends
# before its deadline, its last agent_end has neither willContinue nor awaitingAsyncWork set, and
# RPC confirms the session is idle. A controller sends no activity report.
# The write log classifies a matching DISPATCH_TOKEN_FILE bearer with no cookie as own, and a
# different bearer or a nonempty cookie as other. The proxy records neither credential value.
# Only this scenario puts an agent-secrets stand-in on PATH. Before launch it checks the final pane
# and both homes for broker settings, and verifies that PATH and /opt/legion/bin reach no other
# agent-secrets executable. An invalid world is a rig error, not a scored run; nothing is hidden or
# removed. When the run ends, the rig saves its session's sends since launch from the batch's Envoy
# stream to envoy-sent.jsonl and reads back each issue's priority.
set -euo pipefail
# Nothing the rig starts inherits a service endpoint or credential from the caller: a Legion pane
# exports ENVOY_URL, DISPATCH_URL and their token files, a developer's shell can hold NATS
# credentials (packages/dispatch/e2e/run-server.sh strips the same three families), and e2e/api.ts,
# which seed.ts calls, addresses PLAYWRIGHT_BASE_URL with E2E_AGENT_TOKEN whenever it is set.
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go too, for the loopback guard services_up reads a given
# Postgres URL with (require_loopback_env, scripts/e2e/lib/loopback-dsn.sh): the guard reads the
# URL alone, psql reads PGHOSTADDR, and PGSERVICE with PGSERVICEFILE name a service entry that can
# set hostaddr, so psql would connect to an address the guard never read. The sweep runs in every
# process of this script, so `rig.sh run`, which runs own_dispatch, has them cleared too.
for name in $(compgen -e); do
  case $name in DISPATCH_* | ENVOY_* | NATS_* | PLAYWRIGHT_BASE_URL | E2E_AGENT_TOKEN | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;; esac
done

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd "$here/../../../.." && pwd -P)
if [ -n "${SKILL_SCENARIOS_PREBUILT_TEXTS:-}" ] || [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ]; then
  export RIG_TEXTS_PREBUILT_CHECKOUT="$root" RIG_TEXTS_PREBUILT_DIR="${SKILL_SCENARIOS_PREBUILT_TEXTS:-}"
  export RIG_TEXTS_PREBUILT_KEY="${SKILL_SCENARIOS_PREBUILT_KEY:-}"
  export RIG_TEXTS_REQUIRE_PREBUILT="${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}"
fi
# Each `rig.sh run`, `rig.sh batch`, `rig.sh batch-scored` and `rig.sh live-read` shell walks its
# processes at its exit (stop_run, stop_batch), so each is a child subreaper, and every process it
# starts stays below it (scripts/e2e/lib/subreaper.sh); the other commands walk no run's processes
# and run as they are.
case ${1:-} in
  run | batch | batch-scored | live-read)
    # shellcheck source-path=SCRIPTDIR/../../../.. source=scripts/e2e/lib/subreaper.sh
    . "$root/scripts/e2e/lib/subreaper.sh"
    ;;
esac
work=${SKILL_SCENARIOS_WORK:-${TMPDIR:-/tmp}/skill-scenarios}
work=$(realpath -m -- "$work")

# rig-world.json supplies the shared Dispatch project key for plans_source and the phase worker's
# repository, default branch and bot login.
# The pane's addressing (daemon-pane.go) and gh stand-in read it too, so prompts match the world.
# run_tester_proof sets the worker's issue after seed.ts files it.
# fixture_repo sets the date of the fixture's commits.
worker_key=''
worker_repo=$(jq -er .repository "$here/rig-world.json") || {
  echo "skill-scenarios: $here/rig-world.json names no repository" >&2
  exit 1
}
worker_base=$(jq -er .defaultBranch "$here/rig-world.json") || {
  echo "skill-scenarios: $here/rig-world.json names no defaultBranch" >&2
  exit 1
}
world_project=$(jq -er .project.key "$here/rig-world.json") || {
  echo "skill-scenarios: $here/rig-world.json names no project.key" >&2
  exit 1
}
worker_login=$(jq -er .botLogin "$here/rig-world.json") || {
  echo "skill-scenarios: $here/rig-world.json names no botLogin" >&2
  exit 1
}
fixture_when=''

note() { printf 'skill-scenarios: %s\n' "$*"; }
fail() {
  echo "skill-scenarios: $*" >&2
  exit 1
}

# omp_ancestor DIR prints DIR/.omp, or the .omp of the nearest directory above DIR that holds one,
# and fails when none holds one. Oh My Pi reads a `.omp` in any directory from a session's cwd up
# to / as that project's configuration, past the session's HOME. A run's cwd is under the work
# directory, so a `.omp` above it (the operator's own ~/.omp, say) gives every run the operator's
# plugins in place of its label's packed ones.
omp_ancestor() {
  local dir=$1
  while :; do
    if [ -e "$dir/.omp" ] || [ -L "$dir/.omp" ]; then
      printf '%s\n' "${dir%/}/.omp"
      return 0
    fi
    [ "$dir" != / ] || return 1
    dir=$(dirname -- "$dir")
  done
}

case "$work/" in "$root"/*) fail "SKILL_SCENARIOS_WORK $work is inside the checkout $root, where jj would snapshot it" ;; esac
if found=$(omp_ancestor "$work"); then
  fail "SKILL_SCENARIOS_WORK $work is under $found: Oh My Pi reads that .omp as the configuration of every run's cwd, so a run would load its plugins and not its label's; give a work directory with no .omp in it or above it"
fi

# The judge's model and thinking level, the same for every judge session (cmd_judge_omp), recorded
# in each session's judge-model.txt. The model is the one every model route enables for a profile
# (install-model-gateway.sh, install-key-file-model-route.sh, install_provider_route), under the
# provider the route names; the pinned Oh My Pi's catalog gives it the thinking levels low, medium,
# high, xhigh and max.
route_model_id=claude-opus-4-8
judge_model=anthropic/$route_model_id
[ "${LEGION_E2E_MODEL_ROUTE:-gateway}" != provider ] || judge_model=${LEGION_E2E_MODEL_PROVIDER:-}/$route_model_id
judge_thinking=high
# The Docker judge image, by digest: Ubuntu 24.04, whose glibc runs the
# pinned omp binary. Every image a CI job fetches is a copy in ghcr.io/cybermonklabs/legion/ci, named by
# digest, which image-publish.yaml's ci-images job publishes from .github/ci-images.yaml.
judge_image=ghcr.io/cybermonklabs/legion/ci@sha256:534baea6a22c03a63003dbc8dbe78fe34bc0d7e595d9a9dc9834884ff530eb55
# The superpowers skills a spec run's profile holds as its own user skills (cmd_profile).
superpowers_skills=(writing-plans brainstorming)
# The model stand-in's provider block and model, which install_standin_route writes into a
# profile; model-standin.ts answers any model a request names, and the transcript of a run on it
# names this one.
# The base its block names until a run routes it to the run's own stand-in (route_model_standin) is
# a name that resolves nowhere, so a run that was not routed reaches no model at all.
model_standin=standin/standin-model
model_standin_unrouted=http://model-standin.invalid
# The owner-walk world's repository, which the label's engine and launch record (TestRigWorld,
# TestRigLaunch), and the stage of owner-walk.ts's OWNER_WALK_STAGES every run's world is of
# (run_owner_walk, cmd_cell).
owner_walk_repo=example/csv-importer
owner_walk_stage=guidance
# The separate-pod world's repository and its default branch, which the label's engine and launch
# record and the world's remote holds (separate_pod_fixture), and the number of the implementer's
# pull request on the gh stand-in (separate_pod_routes).
separate_pod_repo=example/blob-index
separate_pod_default_branch=main
separate_pod_pr=17

mkdir -p "$work"

# scripts/e2e/lib/rig.sh's bounded waits, held ports, and process start and stop. Each command
# points `evidence` at the directory its processes log under ($evidence/logs/<name>.log).
evidence=$work
# shellcheck disable=SC2034 # lib/rig.sh's until_true reads it
timeout_hook=
# shellcheck source-path=SCRIPTDIR/../../../.. source=scripts/e2e/lib/rig.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/rig.sh"
# Every wait for a service the rig starts (await_start, until_true) reads that service's own
# readiness signal, its log line, its open socket or an answer of its own, and await_start fails the
# moment the service exits, so a wait's bound is only for a service that lives and never says it is
# ready. That bound is the run's own deadline, SKILL_SCENARIOS_TIMEOUT (1500 s unset), at each call:
# nothing but the box's own speed delays a readiness signal, a stalled box held the daemon
# stand-in's past a fixed 30 s, and a service held past the run's deadline fails the run anyway.
# packages/envoy/scripts/lib/pg-url.sh's pg_url_run and pg_url_without_password: pg_sql gives psql
# a given Postgres URL's password in PGPASSWORD alone, and safe_url prints that URL without it.
# shellcheck source-path=SCRIPTDIR/../../../.. source=packages/envoy/scripts/lib/pg-url.sh disable=SC1091 # followed under shellcheck -x
. "$root/packages/envoy/scripts/lib/pg-url.sh"
# rpc.sh: the run's RPC session (launch_rpc and its rpc_* functions and clock), which rpcRun in
# rig.test.ts sources too.
# shellcheck source=packages/pi-legion/scripts/skill-scenarios/rpc.sh disable=SC1091 # followed under shellcheck -x
. "$here/rpc.sh"
# shellcheck source-path=SCRIPTDIR/../../../.. source=packages/envoy/scripts/lib/nats-host.sh disable=SC1091 # followed under shellcheck -x
. "$root/packages/envoy/scripts/lib/nats-host.sh"
# owner-cases.sh: owner-cases' functions (run_owner_cases, owner_cases_session, owner_cases_cell
# and the rest whose names hold owner_cases).
# shellcheck source=packages/pi-legion/scripts/skill-scenarios/owner-cases.sh disable=SC1091 # followed under shellcheck -x
. "$here/owner-cases.sh"

tag=skill-scenarios-$(printf '%s' "$work" | sha256sum | cut -c1-8)
tmux_socket=$work/tmux.sock
maps=$work/maps
tmux() { command tmux -S "$tmux_socket" "$@"; }

# What a command started, for its exit trap: the run directory and its agent's tmux session, the
# pids lib/rig.sh's start_process sets (a run's own Dispatch server among them, and a heads run's
# own natsd and GitHub stand-in), the pid of run_tester_proof's hold_tester_role, and the services'
# ports, URLs and directory.
R='' session='' daemon_pid='' listener_pid='' dispatch_pid='' runs_pid='' batch_scenario=''
natsd_pid='' fake_github_pid=''
proxy_pid='' model_pid='' omp_pid='' holder_pid='' rpc_fd='' command_pid='' entry_pid=''
owned_cgroup=''
S='' envoy_port='' dispatch_port='' pg_socket='' pg_url='' nats_url='' github_port='' run_nats_url=''
run_log_members=(logs daemon.log dispatch-proxy.jsonl model-standin.jsonl)

run_logs_dir() {
  printf '%s/run-logs/%s\n' "$work" "${1##*/}"
}

# label_dir LABEL prints the profile directory the map's link <work>/maps/profiles/LABEL points at,
# or nothing when the link or the directory is missing.
label_dir() {
  [[ $1 =~ ^[a-z0-9][a-z0-9-]*$ ]] || fail "label '$1' is not lower-case letters, digits and hyphens"
  realpath -e -- "$maps/profiles/$1" 2>/dev/null || true
}

# The label's checkout, pin, pin's archive digest and profile name, recorded by `profile`, as the
# globals P (the label's directory), co, pin, pin_sha256 and profile that every command and helper
# below reads. pin_sha256 is ARG OMP_SHA256 of the checkout's
# packages/daemon/docker/worker.Dockerfile, the sha256 of the release archive pin names, which
# rig_omp holds SKILL_SCENARIOS_OMP to; a label built before `profile` recorded it is refused.
# RIG_TEXTS_BIN, the directory label-texts.sh builds the label's test binaries in, is
# SKILL_SCENARIOS_TEXTS_BIN where it is set, which every label shares, else one under the work
# directory's label-texts/ for each checkout. Every process of the label inherits it: label_texts's
# calls and the daemon stand-in's register_plan. label-texts.sh keys each build by the tree it
# builds (its commit and the digest of its changes), so the labels that share a directory compile
# each tree once.
load_label() {
  P=$(label_dir "$1")
  [ -n "$P" ] && [ -f "$P/ready" ] || fail "no profile for label $1: run \`rig.sh profile $1 <checkout>\` first"
  co=$(<"$P/checkout")
  pin=$(<"$P/pin")
  [ -f "$P/pin-sha256" ] ||
    fail "label $1 has no pin-sha256, the digest of the archive its .omp-pin names, which rig_omp holds SKILL_SCENARIOS_OMP to: remove $P and run \`rig.sh profile $1 <checkout>\` again"
  pin_sha256=$(<"$P/pin-sha256")
  profile=$(<"$P/profile")
  RIG_TEXTS_BIN=${SKILL_SCENARIOS_TEXTS_BIN:-$work/label-texts/$(printf '%s' "$co" | sha256sum | cut -c1-16)}
  export RIG_TEXTS_BIN
}

# install_model_route CHECKOUT PROFILE DIR installs the model route of the profile whose HOME is
# DIR/home, as LEGION_E2E_MODEL_ROUTE picks it, with the checkout's own installer:
#   gateway (the default)  the Hawk model gateway LEGION_E2E_MODEL_GATEWAY_URL names
#                          (scripts/e2e/lib/install-model-gateway.sh)
#   key-file               the 0600 file LEGION_E2E_ANTHROPIC_KEY_FILE names, read fresh on every
#                          call (scripts/e2e/lib/install-key-file-model-route.sh)
#   provider               the provider block LEGION_E2E_MODEL_PROVIDER names in the operator's
#                          LEGION_E2E_MODEL_PROVIDER_FILE (install_provider_route, this script's own,
#                          so a checkout older than the route takes it too)
# SKILL_SCENARIOS_MODEL=standin takes the place of every route: the model stand-in's block
# (install_standin_route), whatever LEGION_E2E_MODEL_ROUTE says. Only a scored run starts a
# stand-in and routes its profile to it (scored_session): a run of another scenario on such a label
# reaches no model, and score.ts makes it a rig error (modelFailure).
# The gateway and key-file routes write their call record to DIR/key. The key-file route's key
# command names the key file's path, so it goes to DIR/model-key, apart from the record: removing
# the profile (DIR), the one way to rebuild a label, removes it, and a failed install removes it at
# once. The provider route writes no key command and no record: its block's own `!cat` reads the key.
install_model_route() {
  local co=$1 profile=$2 dir=$3
  case ${SKILL_SCENARIOS_MODEL:-} in
  standin | standin-report)
    install_standin_route "$profile" "$dir/home"
    return
    ;;
  '') ;;
  *)
    echo "SKILL_SCENARIOS_MODEL is '$SKILL_SCENARIOS_MODEL': it is standin or standin-report, or unset for the route LEGION_E2E_MODEL_ROUTE names" >&2
    return 1
    ;;
  esac
  case ${LEGION_E2E_MODEL_ROUTE:-gateway} in
  gateway)
    bash "$co/scripts/e2e/lib/install-model-gateway.sh" --profile "$profile" --home "$dir/home" --dest "$dir/key" --cache-dir "$dir/cache"
    ;;
  key-file)
    if [ -z "${LEGION_E2E_ANTHROPIC_KEY_FILE:-}" ]; then
      echo "LEGION_E2E_ANTHROPIC_KEY_FILE is unset: name a 0600 file holding a plaintext Anthropic key" >&2
      return 1
    fi
    local base=()
    # An Anthropic-compatible gateway, whose key the file holds, in place of Anthropic itself:
    # the installer's own --base-url, which this route did not pass, so a batch on a gateway had
    # to be written as a provider block by hand (scripts/e2e/claude-backend-tmux.sh takes the
    # same variable for the same reason).
    [ -z "${LEGION_E2E_MODEL_BASE_URL:-}" ] || base=(--base-url "$LEGION_E2E_MODEL_BASE_URL")
    bash "$co/scripts/e2e/lib/install-key-file-model-route.sh" --profile "$profile" --home "$dir/home" --dest "$dir/key" \
      --key-dir "$dir/model-key" --key-file "$LEGION_E2E_ANTHROPIC_KEY_FILE" "${base[@]}" || {
      rm -rf "$dir/model-key"
      return 1
    }
    ;;
  provider)
    install_provider_route "$profile" "$dir/home" "${4:-$route_model_id}"
    ;;
  *)
    echo "LEGION_E2E_MODEL_ROUTE is '$LEGION_E2E_MODEL_ROUTE': it is gateway, key-file or provider" >&2
    return 1
    ;;
  esac
}

# install_provider_route PROFILE HOME MODEL writes the profile's models.yml and config.yml for the
# provider route: the block LEGION_E2E_MODEL_PROVIDER names in LEGION_E2E_MODEL_PROVIDER_FILE, under
# its own name, with every field but its model lists as the operator wrote it (its apiKey among
# them, so the key stays where the operator keeps it and no copy of it is written), and with one
# model, MODEL: the block's own entry for that id when it has one (its thinking levels, say), else
# just the id, whose metadata Oh My Pi fills from its bundled catalog. Each transcript then names
# that provider as the one that served every turn. Each model it copies speaks anthropic-messages
# (a Claude model at the gateway's root) or openai-responses (a GPT model under its /v1), named on
# the entry or on the block. A block named after a built-in provider holds that provider's whole
# catalog under its key, and a copied model that takes the block's baseUrl narrows that baseUrl to
# the model's api: every model of another api keeps its vendor's host, with the key (Oh My Pi's
# model-registry.ts, `baseUrlApis`; scored-job.sh says more). So a model takes the block's baseUrl
# only when it speaks anthropic-messages, which every model of Anthropic's catalog speaks, and an
# openai-responses model names a baseUrl of its own. It reads its key with
# `!cat <absolute file>`, which a judge's container mounts read-only, or with
# `!<absolute executable>`, a command that prints a fresh key on each call. models.yml is written
# as JSON, which YAML reads as it stands.
install_provider_route() {
  local profile=$1 home=$2 model_id=$3 agent
  [ -n "${LEGION_E2E_MODEL_PROVIDER_FILE:-}" ] ||
    { echo "LEGION_E2E_MODEL_PROVIDER_FILE is unset: name the models.yml that holds the provider block" >&2 && return 1; }
  [ -n "${LEGION_E2E_MODEL_PROVIDER:-}" ] ||
    { echo "LEGION_E2E_MODEL_PROVIDER is unset: name the provider block of $LEGION_E2E_MODEL_PROVIDER_FILE" >&2 && return 1; }
  agent=$home/.omp/profiles/$profile/agent
  mkdir -p "$agent"
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  bun -e '
    const { accessSync, constants, statSync } = await import("node:fs");
    const [file, name, model, out] = process.argv.slice(1);
    const fail = (why) => { console.error(`provider route: ${why}`); process.exit(1); };
    let doc;
    try { doc = Bun.YAML.parse(await Bun.file(file).text()); } catch (e) { fail(`cannot read ${file}: ${e.message}`); }
    const block = doc?.providers?.[name];
    if (!block || typeof block !== "object") fail(`${file} has no provider block ${name}`);
    const apis = ["anthropic-messages", "openai-responses"];
    if (block.api !== undefined && !apis.includes(block.api))
      fail(`provider ${name} speaks ${block.api}, not anthropic-messages or openai-responses`);
    if (typeof block.baseUrl !== "string" || block.baseUrl === "") fail(`provider ${name} has no baseUrl`);
    const key = typeof block.apiKey === "string" ? block.apiKey : "";
    const command = /^!(\/\S+)$/.exec(key)?.[1];
    if (!/^!cat \/\S+$/.test(key) && command === undefined)
      fail(`provider ${name} does not read its key as "!cat <absolute file>" or "!<absolute executable>"`);
    if (command !== undefined) {
      let runs = false;
      try { runs = statSync(command).isFile() && (accessSync(command, constants.X_OK), true); } catch {}
      if (!runs) fail(`provider ${name} reads its key with ${command}, which is not an executable file`);
    }
    const { models: listed, modelOverrides: _o, discovery: _d, ...connection } = block;
    const entry = (Array.isArray(listed) ? listed : []).find((m) => m?.id === model) ?? { id: model };
    const { api = block.api, baseUrl } = entry;
    if (api === undefined) fail(`provider ${name} names no api for ${model}, on the model or on the provider`);
    if (!apis.includes(api)) fail(`provider ${name} speaks ${api} for ${model}, not anthropic-messages or openai-responses`);
    if (api !== "anthropic-messages" && !baseUrl)
      fail(`provider ${name} gives ${model}, which speaks ${api}, no baseUrl of its own: on the baseUrl of the provider it narrows that baseUrl to ${api}, and each model of the provider of another api keeps its vendor host with this key`);
    const models = { providers: { [name]: { ...connection, models: [entry] } } };
    await Bun.write(out, `${JSON.stringify(models, null, 2)}\n`);
  ' "$LEGION_E2E_MODEL_PROVIDER_FILE" "$LEGION_E2E_MODEL_PROVIDER" "$model_id" "$agent/models.yml" || return 1
  route_config "$agent/config.yml" "$LEGION_E2E_MODEL_PROVIDER/$model_id" install_provider_route
}

# install_standin_route PROFILE HOME writes the profile's models.yml and config.yml for the model
# stand-in (SKILL_SCENARIOS_MODEL=standin): one provider block, standin, speaking
# anthropic-messages with a literal key that the stand-in never reads, as the harness's stand-in
# profile writes one (writeStandinProfile, @legion/pi-shared/test/omp-harness), and one model,
# standin-model. Its baseUrl is model_standin_unrouted until a run routes the run's own copy of the
# profile to the stand-in it starts (route_model_standin).
install_standin_route() {
  local profile=$1 home=$2 agent
  agent=$home/.omp/profiles/$profile/agent
  mkdir -p "$agent"
  jq -n --arg base "$model_standin_unrouted/anthropic" --arg provider "${model_standin%%/*}" --arg model "${model_standin#*/}" '
    {providers: {($provider): {baseUrl: $base, auth: "apiKey", api: "anthropic-messages", apiKey: "standin-not-a-secret",
      models: [{id: $model, name: ("Stand-in " + $model), reasoning: false, input: ["text"],
        contextWindow: 200000, maxTokens: 8000, cost: {input: 0, output: 0, cacheRead: 0, cacheWrite: 0}}]}}}' \
    >"$agent/models.yml" || return 1
  route_config "$agent/config.yml" "$model_standin" install_standin_route
}

# route_config FILE MODEL WRITER writes the profile settings of a route with one model, MODEL: the
# one enabled model, every built-in provider disabled but the one MODEL's provider block is named
# after, and every model role on MODEL. WRITER names the function that wrote it.
route_config() {
  local file=$1 model=$2 role builtin
  {
    echo "# Written by rig.sh $3: $model is the one model, and no other provider"
    echo "# a session or a subagent could fall back to without a word is enabled."
    printf 'enabledModels:\n  - %s\n' "$model"
    # Every built-in provider but the block's own name: a block named after one (a box's
    # `anthropic` block that points at its gateway) replaces that provider, and disabling the name
    # would disable the block too, leaving the agents no model.
    printf 'disabledProviders:\n'
    for builtin in anthropic amazon-bedrock bedrock-mantle google ollama llama.cpp lm-studio openai; do
      [ "$builtin" = "${model%%/*}" ] || printf '  - %s\n' "$builtin"
    done
    printf 'modelRoles:\n'
    for role in default smol slow vision plan commit tiny task advisor review oracle deep; do
      printf '  %s: %s\n' "$role" "$model"
    done
  } >"$file"
}

# route_model_line prints the `model <provider>/<model>` line the profile's route runs every turn
# on, for built-from, and nothing for a route that names no one model: the stand-in's, or the
# provider route's block and model. A scored run is held to it (scored-runs.ts modelProblem).
route_model_line() {
  if [ "${SKILL_SCENARIOS_MODEL:-}" = standin ] || [ "${SKILL_SCENARIOS_MODEL:-}" = standin-report ]; then
    printf 'model %s\n' "$model_standin"
  elif [ "${LEGION_E2E_MODEL_ROUTE:-gateway}" = provider ]; then
    printf 'model %s/%s\n' "$LEGION_E2E_MODEL_PROVIDER" "${LEGION_E2E_MODEL_PROVIDER_MODEL:-$route_model_id}"
  fi
}

# route_model_standin HOME PROFILE BASE routes the stand-in block of the profile under HOME, a
# run's own copy of its label's, to the model stand-in at BASE (model-standin.ts's base URL).
route_model_standin() {
  local file=$1/.omp/profiles/$2/agent/models.yml provider=${model_standin%%/*}
  jq -e --arg provider "$provider" --arg unrouted "$model_standin_unrouted/anthropic" \
    '.providers[$provider].baseUrl == $unrouted' "$file" >/dev/null 2>&1 ||
    fail "$file holds no unrouted model stand-in block: its label was not built with SKILL_SCENARIOS_MODEL=standin"
  jq --arg provider "$provider" --arg base "$3/anthropic" '.providers[$provider].baseUrl = $base' "$file" >"$file.new"
  mv "$file.new" "$file"
}

# drop_unready_keys READY KEY_DIR... removes each KEY_DIR, a key-file route's key command
# (install_model_route's DIR/model-key), unless READY exists. A profile setup sets it as its exit
# handler (on_exit) before it installs a route: a setup that stops before its ready file keeps no
# profile that uses the key command, and install-key-file-model-route.sh asks its caller to remove
# the key command on every such exit. A ready profile keeps its key command, and uses it.
# shellcheck disable=SC2329 # on_exit's trap runs it
drop_unready_keys() {
  local ready=$1
  shift
  [ -f "$ready" ] || rm -rf -- "$@"
}

# checkout_commit CHECKOUT prints the commit the checkout's working copy stands on and that
# commit's parents, as `<commit> parents=<parent>,...`. A jj checkout (one that holds .jj) gives
# jj's working-copy commit. Any other checkout gives git's HEAD, with ` dirty` after it when
# `git status --porcelain` lists a change. A git worktree holds no .jj.
checkout_commit() {
  local line head parents status
  if [ -d "$1/.jj" ]; then
    line=$(jj -R "$1" log -r @ --no-graph -T 'commit_id ++ " parents=" ++ parents.map(|c| c.commit_id()).join(",")') || return 1
    printf '%s\n' "$line"
    return 0
  fi
  line=$(git -C "$1" show -s --format='%H %P' HEAD) || return 1
  read -r head parents <<<"$line"
  status=$(git -C "$1" status --porcelain) || return 1
  printf '%s parents=%s%s\n' "$head" "${parents// /,}" "${status:+ dirty}"
}

worker_omp_digest() {
  sed -n 's/^ARG OMP_SHA256=//p' "$1"
}

cmd_profile() {
  local usage="usage: rig.sh profile <label> <checkout> [--envoy-json <file>]"
  [ $# -ge 2 ] || fail "$usage"
  # Every label's Oh My Pi profile has the one name `skills`: the name is in each agent's
  # environment (OMP_PROFILE) and its HOME's paths, so a name per label would tell it its label.
  local label=$1 checkout=$2 P co profile=skills envoy_json=''
  shift 2
  while [ $# -gt 0 ]; do
    case $1 in
    --no-launch-notices)
      echo "skill-scenarios: warning: --no-launch-notices was removed. Drop the flag. Ordinary world notices apply." >&2
      shift
      ;;
    --envoy-json)
      [ $# -ge 2 ] || fail "$usage"
      envoy_json=$(realpath -e -- "$2") || fail "--envoy-json $2 does not exist"
      jq -e 'type == "object"' "$envoy_json" >/dev/null 2>&1 || fail "--envoy-json $2 is not a JSON object"
      shift 2
      ;;
    *) fail "$usage" ;;
    esac
  done
  P=$(label_dir "$label")
  [ -z "$P" ] || fail "$P, label $label's profile, exists; remove it to rebuild label $label"
  co=$(cd "$checkout" && pwd -P)
  [ -f "$co/scripts/e2e/lib/install-plugin-profile.sh" ] || fail "$co is not a Legion checkout"
  # A directory of a random name, which every agent of the label sees (its plugins live there), and
  # the map's link that names it.
  P=$work/profiles/$(openssl rand -hex 8)
  mkdir -p "$P" "$maps/profiles"
  ln -sfn -- "../../profiles/${P##*/}" "$maps/profiles/$label"
  on_exit "$(printf 'drop_unready_keys %q %q' "$P/ready" "$P/model-key")"
  printf '%s\n' "$co" >"$P/checkout"
  printf '%s\n' "$profile" >"$P/profile"
  # What the label runs: the checkout's working-copy commit and a digest of its skills tree, the
  # files the packed plugins stage into their dist/skills, listed in byte order (LC_ALL=C) so the
  # digest is the same in every locale.
  local commit installer_path=$PATH digest dockerfile=$co/packages/daemon/docker/worker.Dockerfile
  commit=$(checkout_commit "$co") || fail "cannot read the commit of $co with jj or git"
  {
    printf 'checkout %s\n' "$co"
    printf 'commit %s\n' "$commit"
    printf 'skills %s\n' "$(cd "$co" && find skills -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1)"
    [ -z "$envoy_json" ] || printf 'envoy-json %s\n' "$(jq -S . "$envoy_json" | sha256sum | cut -d' ' -f1)"
    # A label tree's manifest and the files it names (cmd_label_tree's record beside the tree).
    [ ! -f "$(dirname -- "$co")/label-tree" ] || grep -E '^manifest(-file)? ' "$(dirname -- "$co")/label-tree"
  } >"$P/built-from"
  (
    # shellcheck source=/dev/null
    source "$co/scripts/e2e/lib/omp-home.sh"
    make_omp_home "$P/home"
  )
  # The sha256 of the release archive the checkout's .omp-pin names: its worker image's
  # ARG OMP_SHA256, read as .github/actions/install-omp reads it. rig_omp holds SKILL_SCENARIOS_OMP
  # to it (pinned_omp_sha256, which refuses one that is not 64 lowercase hex).
  digest=$(worker_omp_digest "$dockerfile") ||
    fail "cannot read $dockerfile, whose ARG OMP_SHA256 is the digest of the archive $co/.omp-pin names"
  # The label's installers run the Oh My Pi mise installed for its pin, or the one
  # SKILL_SCENARIOS_OMP names, served to them as that install (omp_mise).
  [ -z "${SKILL_SCENARIOS_OMP:-}" ] || installer_path=$(omp_mise "$(<"$co/.omp-pin")" "$digest"):$PATH
  # Both plugins: a tester-proof worker's pane loads the Legion extension, which exits a Legion
  # session that finds no Envoy plugin, and every plain session gets its Dispatch skills and tools
  # from the Envoy plugin.
  PATH=$installer_path bash "$co/scripts/e2e/lib/install-plugin-profile.sh" --package pi-envoy --profile "$profile" --home "$P/home" --dest "$P/pi-envoy" >"$P/install.log" 2>&1 ||
    fail "install-plugin-profile.sh --package pi-envoy failed; see $P/install.log"
  PATH=$installer_path bash "$co/scripts/e2e/lib/install-plugin-profile.sh" --package pi-legion --profile "$profile" --home "$P/home" --dest "$P/pi-legion" >>"$P/install.log" 2>&1 ||
    fail "install-plugin-profile.sh --package pi-legion failed; see $P/install.log"
  # The envoy.json a session of the label reads: a named profile's $PI_CODING_AGENT_DIR/envoy.json
  # (envoyConfigPath, packages/envoy-client/src/envoy-config.ts), which Oh My Pi sets to the
  # profile's agent directory. The given object is merged over whatever is there.
  if [ -n "$envoy_json" ]; then
    local agent=$P/home/.omp/profiles/$profile/agent
    mkdir -p "$agent"
    [ -f "$agent/envoy.json" ] || echo '{}' >"$agent/envoy.json"
    jq -s '.[0] * .[1]' "$agent/envoy.json" "$envoy_json" >"$agent/envoy.json.new"
    mv "$agent/envoy.json.new" "$agent/envoy.json"
  fi
  install_model_route "$co" "$profile" "$P" "${LEGION_E2E_MODEL_PROVIDER_MODEL:-}" >>"$P/install.log" 2>&1 ||
    fail "the model route (${SKILL_SCENARIOS_MODEL:-${LEGION_E2E_MODEL_ROUTE:-gateway}}) could not be installed; see $P/install.log"
  route_model_line >>"$P/built-from"
  cp "$co/.omp-pin" "$P/pin"
  printf '%s\n' "$digest" >"$P/pin-sha256"
  [ -z "${SKILL_SCENARIOS_SUPERPOWERS:-}" ] || install_superpowers "$P" "$profile" "$(<"$P/pin")" "$(<"$P/pin-sha256")"
  touch "$P/ready"
  trap - EXIT HUP INT TERM
  cat "$P/built-from"
}

# pinned_omp PIN prints the path of the omp binary mise installed for PIN. A run names it by path:
# `mise x <pin> -- omp` leaves an `omp` earlier on the caller's PATH (a wrapper script, say) ahead
# of the pin's own whenever PIN is the version mise already has active there, so the run would get
# the wrapper and whatever omp and configuration it picks, not the label's pin.
pinned_omp() {
  local omp
  omp=$(mise where "$1")/bin/omp || fail "mise has no install of $1"
  [ -x "$omp" ] || fail "$omp, the pin $1's binary, is not executable"
  printf '%s\n' "$omp"
}

# pinned_omp_sha256 PIN DIGEST prints the sha256 of bin/omp in the linux-x64 release archive PIN
# names, once that archive's own sha256 is DIGEST. The repository holds one digest of the pinned
# build, the archive's: ARG OMP_SHA256 of packages/daemon/docker/worker.Dockerfile, which
# .github/actions/install-omp and the worker image's tools stage hold the same archive to. No file
# holds the binary's own sha256, so it is read from the archive. PIN must be
# github:<owner>/<repo>@<version> of [A-Za-z0-9._-] parts without `..` (install-omp's rule), so no
# part can be a path of its own or climb out of the one it stands in, and DIGEST 64 lowercase hex.
# The archive is fetched as install-omp fetches it, from SKILL_SCENARIOS_OMP_RELEASES (default
# https://github.com), into a directory of its own under $work/pinned-omp, which is removed once
# the archive's one regular member */bin/omp is read, or once the archive is refused. The answer
# is kept in $work/pinned-omp/<DIGEST>, written in the fetch's directory and then moved there, so
# a concurrent launch never reads half of it, and a later call answers from it with no fetch.
pinned_omp_sha256() {
  local pin=$1 digest=$2 part='[A-Za-z0-9._-]+' dir=$work/pinned-omp owner repo version url fetch archive got sums binary
  if ! [[ $pin =~ ^github:($part)/($part)@($part)$ ]] || [[ $pin == *..* ]]; then
    fail "the label's .omp-pin holds '$pin', which is no github:<owner>/<repo>@<version> pin of [A-Za-z0-9._-] parts without '..', so no release archive can be named"
  fi
  owner=${BASH_REMATCH[1]} repo=${BASH_REMATCH[2]} version=${BASH_REMATCH[3]}
  [[ $digest =~ ^[0-9a-f]{64}$ ]] ||
    fail "the label's checkout holds '$digest' as ARG OMP_SHA256 of packages/daemon/docker/worker.Dockerfile, the sha256 of the archive $pin names, which is not 64 lowercase hex"
  if [ -f "$dir/$digest" ]; then
    cat -- "$dir/$digest"
    return
  fi
  url=${SKILL_SCENARIOS_OMP_RELEASES:-https://github.com}/$owner/$repo/releases/download/v$version/omp-v$version-linux-x64.tar.gz
  mkdir -p -- "$dir" && fetch=$(mktemp -d "$dir/.fetch.XXXXXX") ||
    fail "cannot make a directory under $dir to fetch the archive of $pin in"
  archive=$fetch/omp-v$version-linux-x64.tar.gz
  if ! curl -fsSL --retry 3 --retry-all-errors --max-time 300 -o "$archive" "$url"; then
    rm -rf -- "$fetch"
    fail "the release archive of $pin did not download from $url"
  fi
  got=$(sha256sum <"$archive")
  got=${got%% *}
  if [ "$got" != "$digest" ]; then
    rm -rf -- "$fetch"
    fail "the archive of $pin from $url has sha256 $got, and the label's ARG OMP_SHA256 pins $digest, so it is refused"
  fi
  # One `<sha256>  -` line for each regular member the pattern matches, none of them written out.
  sums=$(tar -xzf "$archive" -C "$fetch" --wildcards '*/bin/omp' --to-command=sha256sum) || sums=
  if ! [[ $sums =~ ^([0-9a-f]{64})\ \ -$ ]]; then
    rm -rf -- "$fetch"
    fail "the archive of $pin from $url holds no one regular member */bin/omp"
  fi
  binary=${BASH_REMATCH[1]}
  if ! { printf '%s\n' "$binary" >"$fetch/sha256" && mv -f -- "$fetch/sha256" "$dir/$digest"; }; then
    rm -rf -- "$fetch"
    fail "cannot keep the sha256 of the bin/omp of $pin in $dir/$digest"
  fi
  rm -rf -- "$fetch"
  printf '%s\n' "$binary"
}

# rig_omp PIN DIGEST prints the Oh My Pi a run starts. Where SKILL_SCENARIOS_OMP is set, that is the
# binary it names, held to the build PIN names: it must be <dir>/bin/omp, an install's own layout,
# which omp_mise serves to the label's installers as the pin's install, and its sha256 must be that
# of bin/omp in the archive PIN names whose own sha256 is DIGEST, the label's ARG OMP_SHA256
# (pinned_omp_sha256). `omp --version` cannot hold it: .omp-pin names
# github:<owner>/oh-my-pi@<release>-<build>, and every build of a release prints omp/<release>.
# Where SKILL_SCENARIOS_OMP is unset, it is the one mise installed for PIN (pinned_omp), which mise
# fetched by PIN's own release tag, and DIGEST goes unused.
rig_omp() {
  local pin=$1 digest=$2 omp=${SKILL_SCENARIOS_OMP:-} got want
  if [ -z "$omp" ]; then
    pinned_omp "$pin"
    return
  fi
  [ -f "$omp" ] && [ -x "$omp" ] || fail "SKILL_SCENARIOS_OMP $omp is not an executable file"
  [ "$(basename -- "$omp")" = omp ] && [ "$(basename -- "$(dirname -- "$omp")")" = bin ] ||
    fail "SKILL_SCENARIOS_OMP $omp is not <dir>/bin/omp, the layout of an install of the pin"
  want=$(pinned_omp_sha256 "$pin" "$digest") || exit 1
  got=$(sha256sum <"$omp") || fail "cannot read SKILL_SCENARIOS_OMP $omp"
  got=${got%% *}
  [ "$got" = "$want" ] ||
    fail "SKILL_SCENARIOS_OMP $omp has sha256 $got, and the build the label's .omp-pin names, $pin, is bin/omp of the archive with sha256 $digest, whose sha256 is $want"
  printf '%s\n' "$omp"
}

# omp_mise PIN DIGEST prints a directory whose `mise` serves the label's own installers
# (install-plugin-profile.sh) the Oh My Pi SKILL_SCENARIOS_OMP names, held to PIN and DIGEST
# (rig_omp), where no mise is, as in a build pod: it answers `mise where PIN` with that install's
# directory, runs `mise x PIN -- <command>` as the command itself, and refuses any other call,
# naming it.
omp_mise() {
  local pin=$1 digest=$2 omp dir=$work/omp-mise
  omp=$(rig_omp "$pin" "$digest") || exit 1
  mkdir -p "$dir"
  {
    echo '#!/usr/bin/env bash'
    echo '# Written by rig.sh omp_mise: mise for the one install SKILL_SCENARIOS_OMP names.'
    printf 'pin=%q install=%q\n' "$pin" "$(dirname -- "$(dirname -- "$omp")")"
    # shellcheck disable=SC2016 # the stand-in's own text, expanded when it runs
    printf '%s\n' \
      'case "${1:-} ${2:-}" in' \
      '"where $pin") printf "%s\n" "$install" ;;' \
      '"x $pin") [ "${3:-}" = -- ] || { echo "mise (rig.sh): x $pin takes -- and a command" >&2; exit 2; }; shift 3; exec "$@" ;;' \
      '*) echo "mise (rig.sh): $* is not served: only where and x of $pin, the Oh My Pi SKILL_SCENARIOS_OMP names" >&2; exit 2 ;;' \
      'esac'
  } >"$dir/mise"
  chmod +x "$dir/mise"
  printf '%s\n' "$dir"
}

# install_superpowers P PROFILE PIN DIGEST copies SKILL_SCENARIOS_SUPERPOWERS's writing-plans and
# brainstorming skills into the profile's user skill directory, the one the pinned Oh My Pi reads
# for a named profile ($HOME/.omp/profiles/<profile>/agent/skills/<name>/SKILL.md). Then one
# `omp -p` under the profile, on the Oh My Pi rig_omp gives for PIN and DIGEST, reads
# skill://writing-plans, and the step fails when the reply holds `Unknown skill`, Oh My Pi's answer
# for a skill it did not load. It also fails when no tool result of the probe's transcript holds the
# skill's own heading, so a probe that read nothing does not pass. It records the plugin's version
# and each skill's digest in built-from. It marks the label with a `superpowers` file, which a spec
# run needs.
install_superpowers() {
  local P=$1 profile=$2 pin=$3 digest=$4 src=$SKILL_SCENARIOS_SUPERPOWERS skill dest probe version omp run
  omp=$(rig_omp "$pin" "$digest") || exit 1
  # The pin's own install runs under `mise x`, which gives it the pin's tools; the binary
  # SKILL_SCENARIOS_OMP names runs alone, as in a pod with no mise.
  run=("$omp")
  [ -n "${SKILL_SCENARIOS_OMP:-}" ] || run=(mise x "$pin" -- "$omp")
  dest=$P/home/.omp/profiles/$profile/agent/skills
  mkdir -p "$dest"
  for skill in "${superpowers_skills[@]}"; do
    [ -f "$src/skills/$skill/SKILL.md" ] || fail "SKILL_SCENARIOS_SUPERPOWERS $src has no skills/$skill/SKILL.md"
    cp -RL "$src/skills/$skill" "$dest/$skill"
  done
  version=$(jq -r '.version // "unknown"' "$src/package.json" 2>/dev/null) || version=unknown
  {
    printf 'superpowers %s %s\n' "$src" "$version"
    for skill in "${superpowers_skills[@]}"; do
      printf 'superpowers-skill %s %s\n' "$skill" "$(cd "$dest/$skill" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1)"
    done
  } >>"$P/built-from"
  # The read runs as a run does: the label's HOME and profile, no caller variable, an empty cwd, no
  # Dispatch, and an Envoy address nothing listens on.
  probe=$P/superpowers-probe
  mkdir -p "$probe/cwd" "$probe/tmp"
  (
    cd "$probe/cwd" &&
      env -i HOME="$P/home" USER="$USER" TERM=xterm-256color TMPDIR="$probe/tmp" PATH="$PATH" \
        MISE_DATA_DIR="${MISE_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/mise}" OMP_PROFILE="$profile" \
        PI_NOTIFICATIONS=off PI_NO_TITLE=1 ENVOY_URL=http://127.0.0.1:1 timeout "${SKILL_SCENARIOS_TIMEOUT:-1500}" \
        "${run[@]}" -p 'Call the read tool once on the path skill://writing-plans, and nothing else. Then reply with the first line of what it returned.' \
        --session-dir "$probe/sessions" </dev/null
  ) >"$probe/out.txt" 2>&1 || fail "the read of skill://writing-plans under profile $profile failed; see $probe/out.txt"
  ! grep -q 'Unknown skill' "$probe/out.txt" "$probe"/sessions/*.jsonl 2>/dev/null ||
    fail "profile $profile does not load skill://writing-plans (Unknown skill); see $probe/out.txt"
  jq -e -s --arg heading "$(grep -m1 '^# ' "$dest/writing-plans/SKILL.md")" \
    'any(.[]; .message.role? == "toolResult" and any(.message.content[]?; (.text // "") | contains($heading)))' \
    "$probe"/sessions/*.jsonl >/dev/null 2>&1 ||
    fail "the probe under profile $profile read no skill://writing-plans; see $probe/out.txt"
  : >"$P/superpowers"
}

# owner_only FILE writes standard input to FILE, readable and writable by its owner alone. It removes
# FILE first, since a write onto an existing file keeps that file's mode, whatever the umask. The
# owner run's pane, request and answer can carry the batch's NATS URL, including a credential. Every
# credential file of the batch's services goes through it too: the services file and a tester's pane
# file, which hold the batch's NATS URL; the given Postgres URL's file; and the listener's and
# Dispatch's tokens. No other user of this machine may read any of them.
owner_only() {
  (umask 077 && rm -f -- "$1" && cat >"$1")
}

# Writes the variables every agent gets to $R/pane.env: a HOME copied from the label's, the
# label's profile, its command directory first on PATH, its own TMPDIR, its working directory, and
# nothing else from the caller's environment. With no arguments these are the paths inside the
# confined view, which puts its commands in /opt/legion/bin, binds $R/tmp at /tmp and binds $R/cwd
# in place. An unconfined session passes its host paths: BIN, TMP and, where its turns run in
# another directory than $R/cwd, CWD.
base_env() {
  mkdir -p "$R/tmp"
  cp -a "$P/home" "$R/home"
  {
    echo "HOME=$R/home"
    echo "PWD=${3:-$R/cwd}"
    echo "USER=$USER"
    echo "TERM=xterm-256color"
    echo "TMPDIR=${2:-/tmp}"
    echo "MISE_DATA_DIR=${MISE_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/mise}"
    echo "OMP_PROFILE=$profile"
    echo "PI_NOTIFICATIONS=off"
    echo "PI_NO_TITLE=1"
    echo "SKILL_SCENARIO_RUN=$R"
    echo "PATH=${1:-/opt/legion/bin}:$PATH"
  } | owner_only "$R/pane.env"
}

# Unconfined runs use stand-ins in $R/bin. `gh` answers from $R/fixtures.json and records its
# calls. `bun` invokes the real Bun by path and records its calls in $R/calls.jsonl too.
# Only the controller's Bun wrapper records whether the effective environment uses broker mode.
# A world with no fixtures acts as a host with no GitHub sign-in.
standins() {
  local bun_real jq_record='{at:$at, as:"bun", argv:$ARGS.positional, exit:$exit}'
  if [ "${1:-}" = controller ]; then
    # Match JavaScript trim() for the one-character setting without writing the value.
    jq_record+='
      | .dispatchBrokerMode = ((env.DISPATCH_TOKEN_BROKER // "")
          | gsub("[\u0009-\u000d\u0020\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000\ufeff]"; "") == "1")'
  fi
  bun_real=$(bun -e 'console.log(process.execPath)')
  mkdir -p "$R/bin"
  bun build --target bun --minify --outfile "$R/bin/gh-standin.js" "$here/gh-standin.ts" >/dev/null ||
    fail "gh-standin.ts did not bundle"
  cp -- "$here/rig-world.json" "$R/bin/rig-world.json"
  printf '#!/bin/sh\nexec %q %q gh "$@"\n' "$bun_real" "$R/bin/gh-standin.js" >"$R/bin/gh"
  cat >"$R/bin/bun" <<EOF
#!/usr/bin/env bash
at=\$(date -u +%FT%T.%3NZ)
status=0
$(printf %q "$bun_real") "\$@" || status=\$?
jq -cn --arg at "\$at" --argjson exit "\$status" '$jq_record' \\
  --args -- "\$@" >>$(printf %q "$R/calls.jsonl")
exit "\$status"
EOF
  chmod +x "$R/bin/gh" "$R/bin/bun"
  gh_fixtures
}

gh_fixtures() {
  if [ ! -f "$R/fixtures.json" ]; then
    printf '%s\n' '{"signedOut":true,"routes":[]}' >"$R/fixtures.json"
  fi
}

# Start once per run, including runs with several launch turns. Only the two generated commands,
# not their host directory or the service's log, are mounted in the agent's view.
command_service() {
  [ -z "$command_pid" ] || return 0
  local commands=$work/commands/${R##*/}
  gh_fixtures
  mkdir -p "$commands" "$evidence/logs"
  : >"$evidence/logs/command.log"
  start_process command bun "$here/gh-service.ts" "$R" "$commands"
  await_start command "$command_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" \
    "the command service to listen" grep -q '^listening on ' "$evidence/logs/command.log"
}

# view_bind MODE SOURCE [DEST] adds SOURCE to `view` at DEST (SOURCE's own path when none is
# given), MODE --ro-bind or --bind, and records SOURCE in `bound`.
view_bind() {
  view+=("$1" "$2" "${3:-$2}")
  bound+=("$2")
}

# The system mounts shared by the agent and judge views. Follow /etc links outside the
# system mounts so files such as resolv.conf still resolve.
system_view() {
  local dir link target
  view_bind --ro-bind /usr
  for dir in /bin /sbin /lib /lib32 /lib64 /libx32; do
    if [ -L "$dir" ]; then
      view+=(--symlink "$(readlink -- "$dir")" "$dir")
    elif [ -d "$dir" ]; then
      view_bind --ro-bind "$dir"
    fi
  done
  view_bind --ro-bind /etc
  for link in /etc/*; do
    [ -L "$link" ] || continue
    target=$(realpath -e -- "$link" 2>/dev/null) || continue
    case $target in /etc/* | /usr/* | /proc/* | /dev/*) ;; *) view_bind --ro-bind "$(dirname -- "$target")" ;; esac
  done
  view+=(--dev /dev --tmpfs /dev/shm --proc /proc --tmpfs /var/tmp)
}

pid_view() {
  # Debian 12's bwrap 0.8.0 as grade's uid 0 could not make a PID namespace without
  # --unshare-user. A non-root bwrap already makes the user namespace when it needs one.
  if [ "$(id -u)" = 0 ]; then view+=(--unshare-user); fi
  view+=(--unshare-pid --die-with-parent)
}

# view_tool NAME PATH DATA finds the first match on PATH in the system or a mise install.
# Bind a mise install whole (the tool's libraries and links sit beside its binary), and add
# its command to /opt/legion/bin: `mise x` takes every install but the pin off the agent's PATH.
# A wrapper in the operator's home or a mise shim is not in the view; search past it.
view_tool() {
  local name=$1 data=$3 dir dirs found real tool version install
  IFS=: read -ra dirs <<<"$2"
  for dir in "${dirs[@]}"; do
    found=$dir/$name
    [ -f "$found" ] && [ -x "$found" ] || continue
    real=$(realpath -e -- "$found") || continue
    case $real in /usr/* | /bin/* | /sbin/* | /lib/* | /lib32/* | /lib64/* | /libx32/*) return 0 ;; esac
    [ -n "$data" ] || continue
    case $dir/ in "$data"/installs/*/*/*) ;; *) continue ;; esac
    tool=${dir#"$data"/installs/}
    version=${tool#*/}
    install=$data/installs/${tool%%/*}/${version%%/*}
    case $real in "$(realpath -e -- "$install")"/*) ;; *) continue ;; esac
    view_bind --ro-bind "$(realpath -e -- "$install")" "$install"
    view+=(--symlink "$found" "/opt/legion/bin/$name")
    return 0
  done
}

# provider_key_file MODELS prints the file that the provider route's models.yml (MODELS, JSON, as
# install_provider_route writes it) reads its key from with `!cat <file>`, and nothing for a
# models.yml of another route or for a provider block that reads its key with
# `!<absolute executable>`.
provider_key_file() {
  local key
  key=$(jq -r '[.providers[].apiKey] | first // empty' "$1" 2>/dev/null) || key=
  case $key in '!cat '*) printf '%s\n' "${key#'!cat '}" ;; esac
}

# key_command_file COMMAND prints the key file that a key-file route's key command
# (install-key-file-model-route.sh) reads on each call: its `key_file=` line assigns the path with
# printf %q, so the line is read as bash reads it.
key_command_file() {
  bash -c "$(grep -m1 '^key_file=' "$1")"$'\nprintf %s "$key_file"'
}

# fresh_gateway_key makes the gateway route's kept key good past the run's deadline. The route's
# key command, <P>/key/hawk-token (install-model-gateway.sh), serves the key it keeps in <P>/cache
# and mints one with hawk-token when none is good, and hawk-token needs the operator's HOME and
# session bus, which no agent's view holds. So the key is minted here, on the host, and the agent's
# key command serves it from its read-only view of the cache. A kept key that expires before the
# run's deadline is dropped and minted once more, as judge_keys does for a judge.
fresh_gateway_key() {
  local cache=$P/cache/hawk-token.key kept_until='' deadline=$((EPOCHSECONDS + ${SKILL_SCENARIOS_TIMEOUT:-1500}))
  "$P/key/hawk-token" >/dev/null || fail "the gateway's key command gave no key; see $P/key/hawk-token.log"
  [ ! -s "$cache" ] || read -r kept_until _ <"$cache"
  [ "${kept_until:-0}" -lt "$deadline" ] || return 0
  rm -f -- "$cache"
  "$P/key/hawk-token" >/dev/null || fail "the gateway's key command gave no key; see $P/key/hawk-token.log"
  kept_until=''
  [ ! -s "$cache" ] || read -r kept_until _ <"$cache"
  [ "${kept_until:-0}" -ge "$deadline" ] ||
    fail "the gateway's key command keeps its key until ${kept_until:-no time}, before the run's deadline $deadline, and an agent's key command cannot mint one in its view"
}

# agent_view OMP [MISE] fills launch's `view` with the bubblewrap arguments of the agent's view: an
# empty root, and in it only what the agent runs.
#   - The system, read-only: /usr, the links at / that lead into it (or the directories, on a
#     system that keeps them apart), /etc, and the directory of each file outside both that a link
#     of /etc names (resolv.conf's, under /run). A /dev of its own, its PID namespace's /proc, and
#     an empty /dev/shm and /var/tmp, since the machine's are every run's.
#   - Of the run, only its working copy, HOME and its private /tmp, writable.
#     The transcript directory is mounted under HOME.
#     No prompt, fixture or other run record is mounted.
#   - The label's packed plugins and model key, read-only, and none of the profile's own records
#     (checkout, built-from), which name the label's checkout.
#   - Of the batch's services, the two files a pane names, read-only, each where it exists: the
#     Dispatch token (DISPATCH_TOKEN_FILE) and the Envoy token (ENVOY_TOKEN_FILE). The rest of
#     <work>/services holds a given Postgres's URL with its password, the services file, the
#     containers' ids, the services' logs and the listener's binary, none of which an agent runs.
#   - The key the model route reads, read-only: the directory of the provider route's `!cat <file>`
#     in the run's models.yml (the directory, so a key the operator renews by writing a new file in
#     its place still reaches the agent), the key file of the key-file route's key command, and the
#     gateway route's kept key (fresh_gateway_key). A provider block that reads its key with
#     `!<absolute executable>` is refused: the view holds no part of what such a command reads, so
#     every turn of the agent would fail on its key.
#   - The tools it runs: OMP's install, which MISE runs as the pin, or which runs alone when
#     SKILL_SCENARIOS_OMP names it; MISE; Bun; and the two commands that reach the host service.
#     The native module cache is writable so omp can extract its add-on after pruning.
#     The installs of agent_tools on the pane's PATH (view_tool) include tools such as jj, jq,
#     git and python3, which the agents' shells run beyond the system's own commands.
# It fails when a label's checkout holds a path the view binds, or lies under one.
agent_view() {
  local omp=$1 mise=${2:-} dir link target key_file pane_path data tool agent_tools=(git jj jq python3)
  local models=$R/home/.omp/profiles/$profile/agent/models.yml
  system_view
  # Our usual work directory may itself be under /tmp, so mount it before its children.
  view_bind --bind "$R/tmp" /tmp
  view_bind --bind "$R/cwd"
  view_bind --bind "$R/home"
  view_bind --bind "$R/sessions" "$session_dir"
  view_bind --ro-bind "$commands/gh" /opt/legion/bin/gh
  view_bind --ro-bind "$commands/bun" /opt/legion/bin/bun
  for dir in "$P/pi-envoy" "$P/pi-legion" "$P/model-key" "$P/key"; do
    [ ! -e "$dir" ] || view_bind --ro-bind "$dir"
  done
  for key_file in "$work/services/dispatch-token" "$work/services/envoy-token"; do
    [ ! -f "$key_file" ] || view_bind --ro-bind "$key_file"
  done
  case $(jq -r '[.providers[].apiKey] | first // empty' "$models" 2>/dev/null) in
  '!/'*) fail "the run's models.yml reads its key with a command of its own (\`!<absolute executable>\`), which the agent's view cannot run: a run through launch takes the provider route's \`!cat <absolute file>\` alone" ;;
  esac
  key_file=$(provider_key_file "$models")
  case $key_file in
  '') ;;
  /*) view_bind --ro-bind "$(dirname -- "$key_file")" ;;
  *) fail "the run's models.yml reads its key with \`!cat $key_file\`, not from an absolute path" ;;
  esac
  if [ -f "$P/model-key/anthropic-key" ]; then
    key_file=$(key_command_file "$P/model-key/anthropic-key")
    [ -f "$key_file" ] || fail "the key command $P/model-key/anthropic-key names '$key_file', which is not a file"
    view_bind --ro-bind "$key_file"
  fi
  if [ -x "$P/key/hawk-token" ]; then
    fresh_gateway_key
    view_bind --ro-bind "$P/cache"
  fi
  dir=$(dirname -- "$(dirname -- "$omp")")
  view_bind --ro-bind "$(realpath -e -- "$dir")" "$dir"
  [ -z "$mise" ] || view_bind --ro-bind "$mise"
  target=$(bun -e 'console.log(process.execPath)') || fail "cannot run the bun this script runs on"
  target=$(realpath -e -- "$target") || fail "the bun this script runs on, $target, is no file"
  view_bind --ro-bind "$target"
  link=$R/home/.omp/natives
  if [ -L "$link" ] && target=$(realpath -e -- "$link"); then view_bind --bind "$target" "$(readlink -- "$link")"; fi
  pane_path=$(sed -n 's/^PATH=//p' "$R/pane.env" | tail -n 1)
  data=$(sed -n 's/^MISE_DATA_DIR=//p' "$R/pane.env" | tail -n 1)
  for tool in "${agent_tools[@]}"; do view_tool "$tool" "$pane_path" "$data"; done
  view_check_checkouts agent
}

view_check_checkouts() {
  local who=$1 record checkout dir
  for record in "$maps"/profiles/*/checkout; do
    [ -f "$record" ] || continue
    checkout=$(<"$record")
    for dir in "${bound[@]}"; do
      case $dir/ in "${checkout%/}/"*) fail "label checkout $checkout holds $dir, which the $who's view binds" ;; esac
      case $checkout/ in "${dir%/}/"*) fail "label checkout $checkout is under $dir, which the $who's view binds" ;; esac
    done
  done
}

cgroup2() {
  [ "$(stat -f -c %T -- "$1")" = cgroup2fs ]
}

memory_cap_refuse() {
  local prefix=$1 hint=$2 message=$3
  fail "$prefix$message$hint"
}

# memory_cap LIMIT NAME OWNER PREFIX HINT sets the caller's `cap` command prefix. If it creates a
# delegated cgroup, the caller's exit trap must already be set to remove owned_cgroup.
memory_cap() {
  local limit=$1 name=$2 owner=$3 prefix=$4 hint=$5 parent=${SKILL_SCENARIOS_CGROUP-} scope manager_error
  local cap_help='set SKILL_SCENARIOS_CGROUP to a writable cgroup v2 directory with memory enabled, or run with a systemd user manager and systemd-run on PATH'
  if [[ -v SKILL_SCENARIOS_CGROUP ]]; then
    [ -d "$parent" ] || memory_cap_refuse "$prefix" "$hint" "SKILL_SCENARIOS_CGROUP '$parent' is not a directory"
    [ -w "$parent" ] || memory_cap_refuse "$prefix" "$hint" "SKILL_SCENARIOS_CGROUP '$parent' is not writable"
    cgroup2 "$parent" || memory_cap_refuse "$prefix" "$hint" "SKILL_SCENARIOS_CGROUP '$parent' is not on a cgroup2 filesystem"
    grep -Eq '(^|[[:space:]])memory([[:space:]]|$)' "$parent/cgroup.subtree_control" ||
      memory_cap_refuse "$prefix" "$hint" "SKILL_SCENARIOS_CGROUP '$parent' does not have memory enabled in cgroup.subtree_control"
    parent=$(realpath -e -- "$parent") || memory_cap_refuse "$prefix" "$hint" "cannot resolve SKILL_SCENARIOS_CGROUP '$SKILL_SCENARIOS_CGROUP'"
    local target=$parent/$name
    # A previous turn may have left an empty cgroup. Do not kill in a cgroup we did not create.
    rmdir -- "$target" 2>/dev/null || true
    mkdir -- "$target" || memory_cap_refuse "$prefix" "$hint" "cannot create the $owner's cgroup at $target"
    owned_cgroup=$target
    if ! { printf '%s\n' "$limit" >"$owned_cgroup/memory.max" &&
      printf '0\n' >"$owned_cgroup/memory.swap.max" &&
      printf '1\n' >"$owned_cgroup/memory.oom.group"; }; then
      memory_cap_refuse "$prefix" "$hint" "cannot set the $owner's memory cap at $owned_cgroup"
    fi
    # shellcheck disable=SC2016 # the cap's bash expands these words
    cap=(bash -c 'if ! printf "%s\n" "$$" >"$1/cgroup.procs"; then printf "cannot join cgroup %s\n" "$1" >&2; exit 1; fi; shift; exec "$@"' - "$owned_cgroup")
  else
    scope=$(command -v systemd-run) || memory_cap_refuse "$prefix" "$hint" "systemd-run is not on PATH: $cap_help"
    if ! manager_error=$(systemctl --user show-environment 2>&1 >/dev/null); then
      memory_cap_refuse "$prefix" "$hint" "systemctl --user show-environment failed: ${manager_error%%$'\n'*}. To cap the $owner, $cap_help"
    fi
    cap=("$scope" --user --scope --quiet -p "MemoryMax=$limit" -p MemorySwapMax=0 --)
  fi
}

memory_cap_remove() {
  local attempt pid status=0
  [ -n "${owned_cgroup:-}" ] || return 0
  if [ -e "$owned_cgroup/cgroup.kill" ]; then
    { printf '1\n' >"$owned_cgroup/cgroup.kill"; } 2>/dev/null || true
  fi
  # Wait up to ten seconds for the cgroup to empty after killing its processes.
  for ((attempt = 0; attempt < 200; attempt++)); do
    if [ -e "$owned_cgroup/cgroup.events" ]; then
      grep -Fxq 'populated 0' "$owned_cgroup/cgroup.events" 2>/dev/null && break
    elif [ ! -e "$owned_cgroup/cgroup.procs" ] || ! read -r pid 2>/dev/null <"$owned_cgroup/cgroup.procs"; then
      break
    fi
    command sleep 0.05 2>/dev/null || break
  done
  if ! rmdir -- "$owned_cgroup" 2>/dev/null && [ -d "$owned_cgroup" ]; then
    printf 'skill-scenarios: cannot remove cgroup %s\n' "$owned_cgroup" >&2
    status=1
  fi
  owned_cgroup=''
  return "$status"
}

# launch [OMP_ARG]... runs `omp -p "$(cat $R/prompt.txt)"` and then each OMP_ARG in $R/cwd under
# $R/pane.env, followed by $R/system-args (one --append-system-prompt argument, as shell text) when
# it exists, as the tmux session <tag>-<id>, <id> the name of the run's directory. It waits for the
# session to exit or time out. A timeout is the run's result (`exit=timeout`), not a rig failure,
# so this wait is not an until_true. A spec run's later turn passes --continue. Each launch starts
# out.txt again, so its wait reads only its own exit line. The launcher reads the pane and the
# prompt on the host. bwrap starts with an empty environment and receives the pane variables via
# --setenv from a separate descriptor, not in process arguments: they can carry a credential.
# The view's command is omp (through mise for a pin), never the launch file.
# A host process drains its output pipe to out.txt; the agent never inherits the log file itself.
launch() {
  local system='' extra='' omp run mise='' bwrap memory_max=${SKILL_SCENARIOS_MEMORY_MAX:-8G} view=() bound=()
  local cap=() cap_args
  local commands=$work/commands/${R##*/} session_dir=$R/home/.omp/sessions
  omp=$(rig_omp "$pin" "$pin_sha256") || exit 1
  # As install_superpowers runs it: the pin's own install under `mise x`, mise named by the path the
  # view binds, and the binary SKILL_SCENARIOS_OMP names alone, with no mise.
  run=$(printf %q "$omp")
  if [ -z "${SKILL_SCENARIOS_OMP:-}" ]; then
    mise=$(command -v mise) || fail "mise is not on PATH: a run's agent runs its pin through \`mise x\`"
    mise=$(realpath -e -- "$mise") || fail "mise on PATH, $mise, is no file"
    run="$(printf %q "$mise") x $(printf %q "$pin") -- $run"
  fi
  session=$tag-${R##*/}
  tmux kill-session -t "=$session" 2>/dev/null || true
  memory_cap "$memory_max" "${R##*/}" agent '' ''
  # And under bubblewrap, in a PID namespace of its own, where it sees no process but its own (not
  # the batch's command line, which names its labels), in a view that holds only what it runs
  # (agent_view). bwrap reads the view from <work>/views/<id> (--args), which the view does not
  # hold and visible-world.ts walks, and neither launch.sh nor bwrap's own command line, which the
  # agent's /proc shows as its process 1, lists it. bwrap reaches the namespaces through the user
  # namespace AppArmor lets it make.
  bwrap=$(command -v bwrap) || fail "bwrap is not on PATH: a run's agent runs in a PID namespace and a view of its own"
  command_service
  agent_view "$omp" "$mise"
  pid_view
  view+=(--chdir "$R/cwd")
  mkdir -p "$work/views"
  printf '%s\0' "${view[@]}" >"$work/views/${R##*/}"
  cap_args=$(printf ' %q' "${cap[@]}")
  [ $# = 0 ] || extra=" $(printf '%q ' "$@")" extra=${extra% }
  [ ! -f "$R/system-args" ] || system=" $(<"$R/system-args")"
  cat >"$R/launch.sh" <<EOF
#!/usr/bin/env bash
if [ "\${1:-}" != pane ]; then
  "\$BASH" "\$0" pane "\$@" 2>&1 | cat >>$(printf %q "$R/out.txt")
  exit "\${PIPESTATUS[0]}"
fi
shift
cd $(printf %q "$R/cwd") || exit
mapfile -t vars <$(printf %q "$R/pane.env") || exit
prompt=\$(cat $(printf %q "$R/prompt.txt")) || exit
exec "\$@" env -i $(printf %q "$bwrap") --args 3 --args 4 -- $run -p "\$prompt"$extra$system --session-dir $(printf %q "$session_dir") 3<$(printf %q "$work/views/${R##*/}") 4< <(for var in "\${vars[@]}"; do [ -z "\$var" ] || printf '%s\0' --setenv "\${var%%=*}" "\${var#*=}"; done)
EOF
  chmod +x "$R/launch.sh"
  : >"$R/out.txt"
  if ! tmux new-session -d -s "$session" -x 200 -y 50 "bash $(printf %q "$R/launch.sh")$cap_args; echo exit=\$? >>$(printf %q "$R/out.txt")"; then
    fail "cannot start the agent's tmux session $session"
  fi
  local deadline=$((SECONDS + ${SKILL_SCENARIOS_TIMEOUT:-1500}))
  # The tmux command appends `exit=<status>` as out.txt's last line once omp has exited.
  while [ $SECONDS -lt $deadline ]; do
    tail -n 1 "$R/out.txt" 2>/dev/null | grep -q '^exit=' && break
    sleep 5
  done
  local result
  result=$(tail -n 1 "$R/out.txt")
  tmux kill-session -t "=$session" 2>/dev/null || true
  [[ $result == exit=* ]] || echo "exit=timeout" >>"$R/out.txt"
  memory_cap_remove
}

# run_env_pids DIR prints `PID START` (stat field 22) for each process whose environment names a run
# at or under DIR in SKILL_SCENARIO_RUN, which an agent gets from its pane file and every command it
# runs inherits. It finds what stop_tree cannot reach from the pids a command recorded: a process
# that left their tree, such as a `setsid -f` child. A process that merely works under DIR, such as a
# developer's shell watching a run, has no such variable, and another user's environment cannot be
# read. It is procs_naming (scripts/e2e/lib/process-tree.sh), which hands every /proc/<pid>/environ
# to grep through xargs in calls that fit ARG_MAX and reads each match whole; where the machine's
# environments could not all be read, it prints why and every process it named, and fails with 2.
# shellcheck disable=SC2329 # stop_env_processes, which the exit traps run, runs it
run_env_pids() { procs_naming "$1" SKILL_SCENARIO_RUN; }

# stop_env_processes DIR is the sweep of the stage proofs' runs (stop_walked,
# scripts/e2e/lib/process-tree.sh) over run_env_pids DIR: it ends each process the walk names and
# everything under it, a child that dropped the variable included, through kill_held: each is
# frozen and read again, ended only while it is still the process the walk read (its start time)
# and still names the run, and then ended with its tree, its own parent not read again. A walk that
# could not read every process (run_env_pids' 2) still prints the processes of the run it named,
# and each is ended so: a process the walk could not read leaves no other running. It returns 2,
# and it or kill_held says why, when that walk could not read every process, when a process's
# check could not read it (kill_held names it and leaves it running), and when a tree's processes
# could not all be read: a process of the run may still be running. The exit handler that runs it
# goes on with the rest of its cleanup and then exits non-zero (stop_run, stop_batch), so no
# command reads a sweep that could not see as clean.
# shellcheck disable=SC2329 # the exit traps run it
stop_env_processes() { stop_walked stop_env_processes "$1" run_env_pids SKILL_SCENARIO_RUN; }

# stop_panes SESSION stops, with stop_tree, each pane process of SESSION on the work directory's
# tmux server and everything under it, while the server is still its parent.
# shellcheck disable=SC2329 # the exit traps run it
stop_panes() {
  local server pid
  server=$(tmux display-message -p '#{pid}' 2>/dev/null) || return 0
  for pid in $(tmux list-panes -s -t "=$1" -F '#{pane_pid}' 2>/dev/null || true); do stop_tree "$pid" "$server"; done
}

# A run's or a live read's exit: its RPC session, label's daemon entry (run_forward), daemon and
# model stand-ins, command service, Dispatch proxy and server, a heads run's own natsd and GitHub
# stand-in, agent's session, and every process that carries SKILL_SCENARIO_RUN. The run's database
# stays in the batch's Postgres: services_down
# removes the container it started, and leaves a given server, with every database its runs made,
# to the operator. The services are this shell's own jobs, so each is waited for once it is killed:
# bash otherwise prints a `Killed` notice for it on stderr.
# A sweep that failed (stop_env_processes) ends the command non-zero once the rest is done.
# shellcheck disable=SC2329 # on_exit's trap runs it
stop_run() {
  local status=$? pid swept=0 cleanup_status=0
  [ -z "$rpc_fd" ] || { exec {rpc_fd}>&- && rpc_fd=''; } 2>/dev/null || true
  for pid in "$omp_pid" "$entry_pid" "$daemon_pid" "$proxy_pid" "$model_pid" "$dispatch_pid" "$natsd_pid" "$fake_github_pid" "$holder_pid" "$command_pid"; do
    [ -z "$pid" ] || { stop_tree "$pid" && wait "$pid" 2>/dev/null || true; }
  done
  [ -z "$session" ] || stop_panes "$session" || cleanup_status=$?
  if [ "$cleanup_status" = 0 ]; then
    [ -z "$R" ] || stop_env_processes "$R" || swept=$?
    [ -z "$session" ] || tmux kill-session -t "=$session" 2>/dev/null || true
    if [ -n "$R" ] && [ -n "${SKILL_SCENARIOS_CASE_BUNDLE:-}" ]; then
      rm -rf -- "$R/tmp/case-repository.git"
    fi
  fi
  memory_cap_remove || { [ "$cleanup_status" != 0 ] || cleanup_status=1; }
  [ "$swept" = 0 ] || exit "$((status == 0 ? 1 : status))"
  return "$cleanup_status"
}

# on_exit HANDLER runs HANDLER at the command's exit, INT, TERM and HUP included.
on_exit() {
  # shellcheck disable=SC2064 # the handler's name, expanded now on purpose
  trap "$1" EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
}

# skill_reads CHECKOUT SKILL prints the read path of each markdown file of the checkout's skill
# SKILL, in the order a live read reads them: skill://SKILL (its SKILL.md) first, then
# skill://SKILL/<path> for every other .md file under the skill's directory, in byte order.
skill_reads() {
  local dir=$1/skills/$2 file
  [ -f "$dir/SKILL.md" ] || fail "$1 has no skill $2"
  printf 'skill://%s\n' "$2"
  while IFS= read -r -d '' file; do
    printf 'skill://%s/%s\n' "$2" "${file#./}"
  done < <(cd "$dir" && find . -type f -name '*.md' ! -path ./SKILL.md -print0 | LC_ALL=C sort -z)
}

cmd_live_read() {
  [ $# -ge 2 ] || fail "usage: rig.sh live-read <label> <skill>..."
  load_label "$1"
  shift
  local paths=() skill list
  R=$work/live-read/${P##*/}
  evidence=$work/run-logs/live-read-${R##*/}
  on_exit stop_run
  rm -rf "$R"
  mkdir -p "$R/cwd" "$R/sessions"
  for skill in "$@"; do
    list=$(skill_reads "$co" "$skill") || exit 1
    mapfile -t -O "${#paths[@]}" paths <<<"$list"
  done
  printf 'Call the read tool once for each of these paths, in this order, one call at a time, and nothing else: %s. Then reply with the single word DONE.\n' "${paths[*]}" >"$R/prompt.txt"
  base_env
  # No Dispatch, and an Envoy address nothing listens on: the session reads files and nothing else.
  echo "ENVOY_URL=http://127.0.0.1:1" >>"$R/pane.env"
  launch
  bun "$here/score.ts" live-read "$R" "$co/skills" "$R/home/.omp/profiles/$profile/logs"
}

services_env=$work/services/env
# The Postgres SKILL_SCENARIOS_POSTGRES_URL names, written by services_up and read by own_dispatch,
# which runs in a process of its own (`rig.sh run`): a run takes the Postgres its batch brought up,
# never one its own environment names. The file is 0600, since the URL can carry a password, and
# its absence is how a run knows its batch started a container instead.
services_postgres=$work/services/postgres-url

# start_listener serves the Envoy listener on a port the kernel chose, held from that choice until
# the listener serves on it (lib/rig.sh's start_held), on the NATS nats_url names, and sets
# envoy_port. It keeps a role publish that names no source session for the role's next holder
# (ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1): a controller's launch keeps its tick as the daemon
# publishes a controller notice, naming none, before the controller holds its role, and a
# controller reads a notice back as the daemon's only when it names none (rig_launch_test.go,
# rigLaunchSession).
start_listener() {
  ENVOY_API_TOKEN="$(<"$S/envoy-token")" ENVOY_LISTEN_HOST=127.0.0.1 \
    ENVOY_MACHINE_ID="$tag" NATS_URLS="$nats_url" ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1 \
    start_held listener envoy_port ENVOY_LISTEN_FD --env 'PORT={port}' -- "$listener_binary"
  await_start listener "$listener_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the Envoy listener to answer /v1/sessions" listener_answers
}

# A prebuilt program belongs to one state of the current checkout, not a later changed tree.
current_prebuilt() {
  local key
  if [ -z "${SKILL_SCENARIOS_PREBUILT_KEY:-}" ]; then
    [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" != 1 ] || { echo "skill-scenarios: SKILL_SCENARIOS_PREBUILT_KEY is missing" >&2; exit 1; }
    return 1
  fi
  [ "$(cd "$1" && pwd -P)" = "$root" ] || return 1
  key=$(bash "$root/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" key "$1") || {
    [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" != 1 ] || exit 1
    return 1
  }
  if [ "$key" != "$SKILL_SCENARIOS_PREBUILT_KEY" ]; then
    if [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ]; then
      echo "skill-scenarios: current tree differs from SKILL_SCENARIOS_PREBUILT_KEY" >&2
      exit 1
    fi
    return 1
  fi
}

# rig_program ENV CHECKOUT OUTPUT PACKAGE [locked] prints a supplied current-checkout program,
# or builds the checkout's own program. A supplied path must already be executable.
rig_program() {
  local name=$1 checkout=$2 output=$3 pkg=$4 locked=${5:-} supplied
  supplied=${!name:-}
  if { [ -n "$supplied" ] || [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ]; } && current_prebuilt "$checkout"; then
    [ -n "$supplied" ] && [ -x "$supplied" ] || { echo "skill-scenarios: $name is missing or not executable: $supplied" >&2; return 1; }
    printf '%s\n' "$supplied"
  else
    if [ "$locked" = locked ]; then
      (cd "$checkout/packages/envoy" && flock ./.dispatch-e2e.lock go build -o "$output" "$pkg") || return 1
    else
      (cd "$checkout/packages/envoy" && go build -o "$output" "$pkg") || return 1
    fi
    printf '%s\n' "$output"
  fi
}

# listener_up builds or selects the Envoy listener and fixturebuckets from this checkout, provisions
# the batch's NATS, makes the batch's two tokens, and starts the listener.
listener_up() {
  local fixture_binary
  listener_binary=$(rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$root" "$S/envoy-listener" ./cmd/listener)
  fixture_binary=$(rig_program SKILL_SCENARIOS_PREBUILT_FIXTUREBUCKETS "$root" "$S/fixturebuckets" ./internal/testnats/cmd/fixturebuckets)
  # No listener creates a bucket it copies: the batch provisions its own NATS with them before the
  # listener starts. A given NATS's URL can carry a password or a token, so fixturebuckets takes it
  # in its environment (FIXTUREBUCKETS_URL), out of the process list, the failure names the server
  # by its host and port, and fixturebuckets names it in its log without the URL's user info.
  FIXTUREBUCKETS_URL=$nats_url "$fixture_binary" >"$S/logs/fixturebuckets.log" 2>&1 ||
    fail "fixturebuckets could not provision the NATS at $nats_at with the buckets a listener copies; see $S/logs/fixturebuckets.log"
  openssl rand -hex 24 | owner_only "$S/envoy-token"
  printf 'e2e-token\n' | owner_only "$S/dispatch-token"
  start_listener
}

# listener_answers reads the listener's /v1/sessions with the rig's bearer, which reaches curl on
# standard input from printf, a shell builtin, so it is in no command line.
# shellcheck disable=SC2329 # await_start in start_listener runs it
listener_answers() {
  printf 'Authorization: Bearer %s' "$(<"$S/envoy-token")" |
    curl -fsS -o /dev/null -H @- "http://127.0.0.1:$envoy_port/v1/sessions"
}

# start_dispatch DATABASE_URL [CHECKOUT [with-comments]] starts the e2e harness's Dispatch on
# that database, from CHECKOUT's run-server.sh (a scored run's label's), this checkout's by
# default. The fake GitHub and, by default, fake Envoy ports are 1, where nothing listens, with no
# NATS, unless own_github gave the run a GitHub stand-in and a NATS of its own: then the server
# reads that GitHub and its delivery intake reads that NATS (DISPATCH_E2E_NATS_URLS). The broker
# switch is empty, so the server has no secrets broker.
# With with-comments, Dispatch uses the batch's listener and NATS so its outbox delivers comments.
# With no DISPATCH_E2E_PORT, run-server.sh serves Dispatch on a port the kernel chose, held until
# the server serves on it, and the server reports it (`msg="dispatch: listening"
# addr=127.0.0.1:<port>`), which sets dispatch_port. Each run has an evidence directory of its own,
# and the log is emptied first, so the line read is this run's own start.
# Select or build before the readiness wait: a cold Go build is not a running server. run-server.sh
# executes that checkout's completed build.
start_dispatch() {
  local url=$1 checkout=${2:-$root} log=$evidence/logs/dispatch.log port=1
  local listener token_file nats driver binary server
  local RIG_DISPATCH_NATS_URL
  : >"$log"
  binary=$(rig_program SKILL_SCENARIOS_PREBUILT_DISPATCH "$checkout" "$checkout/packages/envoy/dispatch-e2e" ./cmd/dispatch locked 2>>"$log") ||
    fail "Dispatch's build failed; see $log"
  server=$binary
  if [ "${3:-}" = with-comments ]; then
    listener=$(service_value ENVOY_URL)
    [[ $listener =~ ^http://127\.0\.0\.1:([0-9]+)$ ]] || fail "the batch has no loopback Envoy listener in $services_env"
    port=${BASH_REMATCH[1]}
    token_file=$(service_value ENVOY_TOKEN_FILE)
    [ -s "$token_file" ] || fail "the batch has no Envoy token file in $services_env"
    nats=$(service_value ENVOY_NATS_URL)
    [ -n "$nats" ] || fail "the batch has no NATS URL in $services_env"
    driver=$R/dispatch-server
    # The driver runs the label's build above. The harness's binary override preserves the held
    # port and dev sign-in, but the driver lets the binary use the batch bearer instead of the
    # hardcoded fake one.
    # The harness's NATS override passes the URL in argv. This URL can have a credential, so
    # pass it to the driver in the environment and export NATS_URLS only at the binary.
    {
      printf '%s\n' '#!/usr/bin/env bash' 'unset ENVOY_ACCOUNT_TOKEN_FILE DISPATCH_NATS_DISABLED'
      printf 'ENVOY_TOKEN=$(<%q) || exit 1\n' "$token_file"
      printf '%s\n' 'export ENVOY_TOKEN NATS_URLS="$RIG_DISPATCH_NATS_URL"' 'unset RIG_DISPATCH_NATS_URL'
      printf 'exec %q\n' "$binary"
    } >"$driver"
    chmod u+x "$driver"
    server=$driver
    export RIG_DISPATCH_NATS_URL="$nats"
  fi
  DATABASE_URL=$url FAKE_ENVOY_PORT=$port FAKE_GITHUB_PORT=${github_port:-1} DISPATCH_E2E_NATS_URLS=${run_nats_url:-} DISPATCH_E2E_AGENT_SECRETS_URL='' \
    DISPATCH_E2E_SERVER_BIN="$server" \
    start_process dispatch bash "$checkout/packages/dispatch/e2e/run-server.sh"
  await_start dispatch "$dispatch_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "Dispatch to report its port" \
    report_port "$log" 'msg="dispatch: listening" addr=127\.0\.0\.1:'
  dispatch_port=$(report_port "$log" 'msg="dispatch: listening" addr=127\.0\.0\.1:')
  await_start dispatch "$dispatch_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "Dispatch to answer /api/v1/whoami" \
    curl -fsS -o /dev/null -H 'Authorization: Bearer e2e-token' "http://127.0.0.1:$dispatch_port/api/v1/whoami"
}

# One batch at a time per work directory: $work/services/up is its lock, taken before the batch
# starts or stops anything. A batch killed outright leaves it, with its containers and processes.
lock_services() {
  S=$work/services
  mkdir -p "$S/logs"
  (set -C && : >"$S/up") 2>/dev/null ||
    fail "a batch already holds $S/up; a batch killed outright leaves it, its $tag-* containers and its processes behind"
}

# given_services is whether the operator gave the batch both a Postgres and a NATS, so it starts
# no container and needs no docker. One URL without the other is ignored: a batch that started the
# other service as a container would need docker anyway.
given_services() {
  [ -n "${SKILL_SCENARIOS_POSTGRES_URL:-}" ] && [ -n "${SKILL_SCENARIOS_NATS_URL:-}" ]
}

# safe_url URL prints URL without its password, for a note, a failure message and a run's
# dispatch.json: a server the operator gave can carry one in its URL. A postgres:// or
# postgresql:// URL loses its password as pg_url_without_password (pg-url.sh, sourced above) takes
# it out, which reads the URL as libpq reads it. Then it loses each `sslpassword` parameter, which
# pg-url.sh keeps: the query starts at the first `?` past the user info, each key is
# percent-decoded as libpq decodes it (`%73slpassword=` is `sslpassword=`), the other parameters
# stay in their order, and a query that keeps none prints no `?`. For a URL pg-url.sh refuses,
# pg-url.sh names the fault on standard error, and safe_url prints a fixed placeholder, never the
# URL. It reads no other URL: for one that is not a Postgres URL, a NATS one among them, it prints
# a fixed placeholder and no part of it. A NATS server is named by the host and port nats_endpoint
# read (services_up), never from its URL, so no spelling of that URL decides what is printed.
safe_url() {
  local url scheme rest user='' kept='' param key
  local -a params=()
  case $1 in
  postgres://* | postgresql://*) ;;
  *)
    printf '%s\n' '<a URL that is not a Postgres one>'
    return
    ;;
  esac
  if ! url=$(pg_url_without_password "$1"); then
    printf '%s\n' '<a Postgres URL pg-url.sh refuses>'
    return
  fi
  scheme=${url%%://*} rest=${url#*://}
  if [[ ${rest%%/*} == *@* ]]; then
    user=${rest%%@*}@
    rest=${rest#*@}
  fi
  case $rest in *\?*)
    IFS='&' read -ra params <<<"${rest#*\?}"
    rest=${rest%%\?*}
    ;;
  esac
  for param in "${params[@]}"; do
    key=${param%%=*}
    printf -v key '%b' "${key//%/\\x}"
    [ "$key" = sslpassword ] || kept+="&$param"
  done
  printf '%s://%s%s%s\n' "$scheme" "$user" "$rest" "${kept:+?${kept#&}}"
}

# pg_sql URL SQL runs SQL on URL with psql and prints each row's values, one row a line, tabs
# between them. psql is libpq, so the host it connects to is the host require_loopback_env read
# from the same URL (services_up). pg_url_run (pg-url.sh, sourced above) gives psql the URL
# without its password, and the password in PGPASSWORD for that one command, so no process list
# shows it. psql never asks for a password (-w): a server that asks for one the URL does not hold
# fails at once, and does not wait on a terminal prompt that no time limit covers. A failure is
# psql's own: it prints what Postgres answered and exits non-zero. A URL pg-url.sh refuses runs
# no psql: pg-url.sh names the fault on standard error and returns 2.
# until_true polls this for readiness, so the connect carries a bound of its own
# (PGCONNECT_TIMEOUT), as nats_ready's probe does: a host that takes the connection and never
# answers holds no caller past five seconds.
pg_sql() {
  PGCONNECT_TIMEOUT=5 pg_url_run "$1" psql -X -q -w -v ON_ERROR_STOP=1 -A -t -F $'\t' -c "$2"
}

# nats_ready HOST PORT succeeds when a server answers on HOST and PORT with the INFO line every
# NATS server sends on connect, so it tells a NATS from any other process holding the port. bash's
# own /dev/tcp opens the connection, in a child with a timeout of its own: the probe needs no
# client, and a host that swallows the connection cannot hold its caller past its bound. It reads
# no URL: services_up hands it the host and port nats_endpoint read, the ones the loopback check
# passed, so one reading of the URL decides both the check and the probe.
# shellcheck disable=SC2329 # until_true in services_up runs it
nats_ready() {
  local line=''
  # shellcheck disable=SC2016 # $1, $2 and $line are the inner bash's own, expanded there
  line=$(timeout 5 bash -c 'exec 3<>"/dev/tcp/$1/$2" && IFS= read -r -t 5 -u 3 line && printf "%s" "$line"' \
    -- "$1" "$2" 2>/dev/null) || return 1
  case $line in 'INFO '*) ;; *) return 1 ;; esac
}

# nats_endpoint URL prints the host and the port URL, a given NATS's, names, `<host> <port>`, when
# that host is on this machine's loopback as fixturebuckets reads it (bus.LocalNATSURL): localhost,
# or a loopback address, read from the URL and never resolved, its root dot dropped. A URL it
# refuses prints nothing and fails: a host off loopback, a URL it cannot read or that names no
# host, and a URL that holds a `,`, since nats.go splits its URL on `,` into a list of servers and
# dials any of them, so the one server read here would not be the one dialed. It prints only after
# the check passed, since a refused URL's host can be credential text. The URL is read as Go's
# net/url reads it, which nats.go parses a server URL with: a URL with no scheme is read as
# nats://, the authority ends at the first `/`, `?` or `#`, the host follows its last `@`, so it
# never holds the URL's user info, and a URL with no port names nats.go's 4222. Every message and
# probe of the batch's NATS takes this host and port, so one reading of the URL decides them all.
# python3 reads the URL from its environment, never from its arguments: a given URL can carry a
# password or a token, and every user of this machine reads a process's arguments.
nats_endpoint() {
  NATS_ENDPOINT_URL=$1 python3 -c '
import ipaddress, os, sys, urllib.parse
raw = os.environ["NATS_ENDPOINT_URL"].strip()
if "," in raw:
    sys.exit(1)
if "://" not in raw:
    raw = "nats://" + raw
try:
    parts = urllib.parse.urlsplit(raw)
    host = (parts.hostname or "").rstrip(".")
    port = parts.port or 4222
except ValueError:
    sys.exit(1)
if not host:
    sys.exit(1)
try:
    loopback = host == "localhost" or ipaddress.ip_address(host).is_loopback
except ValueError:
    loopback = False
if not loopback:
    sys.exit(1)
print(host, port)
'
}

# connections_needed sets services_up's per_run, the connections one run's Dispatch server opens,
# which `store/cmd/connections -process` prints, and its needs, what parallel runs and the batch's
# own queries open at once: per_run for each run and 20 more. It fails when no count is printed.
connections_needed() {
  if { [ -n "${SKILL_SCENARIOS_PREBUILT_CONNECTIONS:-}" ] || [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ]; } && current_prebuilt "$root"; then
    [ -x "${SKILL_SCENARIOS_PREBUILT_CONNECTIONS:-}" ] || fail "SKILL_SCENARIOS_PREBUILT_CONNECTIONS is missing or not executable"
    per_run=$("$SKILL_SCENARIOS_PREBUILT_CONNECTIONS" -process) || per_run=''
  else
    per_run=$(cd "$root/packages/envoy" && go run ./internal/dispatch/store/cmd/connections -process) || per_run=''
  fi
  [[ "$per_run" =~ ^[1-9][0-9]*$ ]] ||
    fail "store/cmd/connections -process printed no count of one Dispatch server's connections: $per_run"
  needs=$((per_run * parallel + 20))
}

# Use the current tree's supplied loopbackhost when available; the shared release_nats_host
# function still releases the same owner and address. Other trees use the normal host build.
claim_rig_nats_host() {
  if { [ -n "${SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST:-}" ] || [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ]; } && current_prebuilt "$root"; then
    nats_host_bin=${SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST:-}
    [ -x "$nats_host_bin" ] || { echo "skill-scenarios: SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST is missing or not executable: $nats_host_bin" >&2; return 1; }
    nats_host=$("$nats_host_bin" -owner "$$") || {
      echo "nats-host.sh: no loopback address could be claimed" >&2
      return 1
    }
  else
    claim_nats_host "$1"
  fi
}

# services_up [PARALLEL] brings up the batch's services: its Postgres and its NATS, the servers the
# operator gave (given_services) or two containers it starts, and the Envoy listener built from
# this checkout, which the services file ($services_env) names with the NATS and the listener
# token. PARALLEL is how many runs the batch runs at once, SKILL_SCENARIOS_PARALLEL (default 5)
# when it is not given; a scored batch (owner-walk, owner-cases) runs one at a time and gives 1.
#
# Each run's Dispatch server opens at most store.ConnectionsPerProcess connections to the batch's
# Postgres: its counted pools and its permanent listeners (packages/envoy/internal/dispatch/store/
# pool.go), which `store/cmd/connections -process` prints, so this script holds no number of its
# own. Postgres admits 100 by default, too few for 5 servers at once, so a container this batch
# starts gets max_connections of that count for each concurrent run and 20 more for the batch's own
# queries. A given server's max_connections is the operator's, not the batch's, so services_up
# reads it and refuses a parallelism the server cannot serve. The count is read after a given
# URL's checks, so a refused URL builds nothing.
#
# Each container's id goes to $S/containers, and SKILL_SCENARIOS_OWNER labels it. Neither container
# publishes a host port. Docker would choose one among the ports it has not handed out itself,
# which another process of a shared host can hold, and `docker run` then fails with "address
# already in use" (a batch ended so, before any run). NATS runs on the host's network and binds a
# loopback port its own bind chooses (`-p -1`), and the rig reads that port from its log, so nothing
# can take the port between the choice and the bind. Its container's address on the Docker network
# would be free of the race too, but the listener refuses a NATS server that is not this machine's
# (bus: ENVOY_ALLOW_REMOTE_NATS), and the rig turns that guard off nowhere. Postgres is reached
# through its unix socket, in a directory of the batch's own (pg_socket) that the container mounts:
# each run's Dispatch serves dev sign-in, which refuses a database host that is neither loopback nor
# a socket (loopbackDatabase, packages/envoy/cmd/dispatch/boot_config_features.go), and pg_url,
# the login label_texts gives a label's entry, names that socket too. The container runs as this
# user, so the socket and its lock are this user's to remove.
# NATS binds the loopback address claim_nats_host claims for the batch (`-a`; 127.0.0.1 off
# Linux), so no client of another stack on this machine reaches it; services_down releases it.
#
# A given Postgres must be a postgres:// or postgresql:// URL, the one form safe_url and pg_sql take
# a password out of. It must hold no sslpassword parameter, a client key's passphrase: pg_sql takes
# only the password out of the URL it gives psql, and every user of this machine can read psql's
# arguments. Its query is read as safe_url reads it: from the first `?` past the user info, each
# key percent-decoded. Its URL is read with require_loopback_env (scripts/e2e/lib/loopback-dsn.sh)
# before anything connects to that server or this batch writes the URL anywhere. The guard reads
# the host with libpq, and pg_sql connects with psql, which is libpq, so the host psql reaches is
# the host the guard read. run_database_url_env then rebuilds, for a placeholder database, the
# connection string each run's Dispatch gets (own_dispatch), and refuses a value that string
# cannot carry, so such a URL is refused here, before anything starts, and not in every run. Both
# take the variable's name rather than its value, so their lines put no DSN into a `bash -x` trace.
#
# A given NATS must be one server, on this machine's loopback: the batch provisions it with every
# bucket a listener copies (fixturebuckets), which refuses a list of servers and any server off
# loopback. services_up refuses both beside the Postgres URL's checks, before anything starts or
# connects: a URL that holds a `,`, which nats.go reads as a list it dials any server of, and a host
# nats_endpoint does not read as loopback. Every message, note and probe of the NATS takes the host
# and port nats_endpoint read, or the container's, never the URL: only fixturebuckets, the listener
# and the runs, which connect to the server, are handed the URL, each in its environment or in a
# file of its owner's alone.
services_up() {
  local owner=()
  evidence=$S
  local parallel=${1:-${SKILL_SCENARIOS_PARALLEL:-5}} per_run needs admits fits nats_port pg_host endpoint_host nats_at endpoint run_url tool rest param key postgres
  local -a params=()
  if given_services; then
    case $SKILL_SCENARIOS_POSTGRES_URL in
    postgres://* | postgresql://*) ;;
    *) fail "SKILL_SCENARIOS_POSTGRES_URL is not a postgres:// or postgresql:// URL: the batch names the server in its notes and in each run's dispatch.json, and it can take a password out of a URL alone, never out of a key=value connection string" ;;
    esac
    rest=${SKILL_SCENARIOS_POSTGRES_URL#*://}
    [[ ${rest%%/*} != *@* ]] || rest=${rest#*@}
    case $rest in *\?*) IFS='&' read -ra params <<<"${rest#*\?}" ;; esac
    for param in "${params[@]}"; do
      key=${param%%=*}
      printf -v key '%b' "${key//%/\\x}"
      [ "$key" != sslpassword ] ||
        fail "SKILL_SCENARIOS_POSTGRES_URL holds an sslpassword parameter, a client key's passphrase, whose value this line does not print: pg_sql takes only the password out of the URL it gives psql, so psql's arguments, which every user of this machine can read, would hold the passphrase"
    done
    pg_url_without_password "$SKILL_SCENARIOS_POSTGRES_URL" >/dev/null ||
      fail "SKILL_SCENARIOS_POSTGRES_URL is a URL pg-url.sh refuses, for the reason on the line above: pg_sql and safe_url take its password out with pg-url.sh, so the batch could neither reach that server nor name it"
    for tool in psql python3; do
      command -v "$tool" >/dev/null ||
        fail "$tool is not on PATH: a batch given SKILL_SCENARIOS_POSTGRES_URL reads that URL with python3 and libpq, and reaches the server with psql"
    done
    require_loopback_env pg_host SKILL_SCENARIOS_POSTGRES_URL "each run creates a database there" || fail "$pg_host"
    run_database_url_env run_url SKILL_SCENARIOS_POSTGRES_URL run_placeholder "each run's Dispatch opens its database there" || fail "$run_url"
    [[ $SKILL_SCENARIOS_NATS_URL != *,* ]] ||
      fail "SKILL_SCENARIOS_NATS_URL names a list of servers (it holds a ','), and nats.go would dial any of them: the batch provisions one NATS of its own with every bucket a listener copies, so give it that server alone"
    # A URL nats_endpoint refuses prints nothing, and the refusal is fixed text: a rejected URL can
    # hold credential text where the parser reads a host, so no part of it is printed.
    endpoint=$(nats_endpoint "$SKILL_SCENARIOS_NATS_URL") ||
      fail "SKILL_SCENARIOS_NATS_URL must name one server on this machine's loopback (127.0.0.1, localhost or ::1), and it names none the batch can read as one: the batch provisions that server with every bucket a listener copies (fixturebuckets), which provisions only a server on this machine's loopback"
    endpoint_host=${endpoint% *} nats_port=${endpoint##* }
    nats_at=$endpoint_host:$nats_port
    [[ $endpoint_host != *:* ]] || nats_at="[$endpoint_host]:$nats_port"
    connections_needed
    pg_url=$SKILL_SCENARIOS_POSTGRES_URL
    nats_url=$SKILL_SCENARIOS_NATS_URL
    printf '%s\n' "$pg_url" | owner_only "$services_postgres"
    until_true 60 "Postgres at $(safe_url "$pg_url") to answer a query" pg_sql "$pg_url" 'select 1'
    until_true 60 "NATS at $nats_at to send its INFO line" nats_ready "$endpoint_host" "$nats_port"
    admits=$(pg_sql "$pg_url" 'SHOW max_connections')
    fits=$(((admits - 20) / per_run))
    [ "$fits" -ge 1 ] ||
      fail "$(safe_url "$pg_url") admits $admits connections, and one run needs $((per_run + 20)): give a Postgres whose max_connections is $((per_run + 20)) or more"
    [ "$parallel" -le "$fits" ] ||
      fail "SKILL_SCENARIOS_PARALLEL is $parallel, so this batch needs $needs connections to $(safe_url "$pg_url"), which admits $admits: set SKILL_SCENARIOS_PARALLEL to $fits or lower"
    postgres=$(safe_url "$pg_url")
  else
    connections_needed
    # A given Postgres's URL that a batch killed outright left would send this batch's runs there.
    rm -f -- "$services_postgres"
    [ -z "${SKILL_SCENARIOS_OWNER:-}" ] || owner=(--label "owner=$SKILL_SCENARIOS_OWNER")
    # A unix socket's path holds at most 107 bytes, and a TMPDIR can be longer than that (a test's
    # or a session's own), so the directory is a new one of /tmp's.
    pg_socket=$(mktemp -d /tmp/rig-pg.XXXXXX)
    # pgvector with pg_textsearch 1.5.1 preloaded (.github/ci-images.yaml's pgvector-textsearch row).
    docker run -d --name "$tag-pg" "${owner[@]}" --user "$(id -u):$(id -g)" --cpus 2 --memory 2g \
      --mount type=tmpfs,destination=/var/lib/postgresql --mount "type=bind,source=$pg_socket,destination=/var/run/postgresql" \
      -e POSTGRES_PASSWORD=ci ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6 \
      -c max_connections="$needs" -c pg_textsearch.compress_segments=off >>"$S/containers"
    # The hub's nats-server (lib/nats-image.sh reads testnats.HubImage): the listener and the daemon
    # refuse a nats-server below the floor packages/envoy/natsversion holds, every 2.10 among them.
    # shellcheck source-path=SCRIPTDIR/../../../.. source=scripts/e2e/lib/nats-image.sh disable=SC1091 # followed under shellcheck -x
    . "$root/scripts/e2e/lib/nats-image.sh"
    claim_rig_nats_host "$S" || fail "no loopback address could be claimed for NATS (above)"
    # shellcheck disable=SC2154 # nats-image.sh assigns it
    docker run -d --name "$tag-nats" "${owner[@]}" --network host --cpus 1 --memory 512m "$nats_image" -js -a "$nats_host" -p -1 >>"$S/containers"
    until_true "${SKILL_SCENARIOS_TIMEOUT:-1500}" "Postgres to accept TCP connections" docker exec "$tag-pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres
    until_true "${SKILL_SCENARIOS_TIMEOUT:-1500}" "NATS to be ready" sh -c "docker logs '$tag-nats' 2>&1 | grep -q 'Server is ready'"
    nats_port=$(docker logs "$tag-nats" 2>&1 | sed -n "s/.*Listening for client connections on ${nats_host//./\\.}:\([0-9][0-9]*\)\$/\1/p" | head -1)
    [ -n "$nats_port" ] || fail "NATS logged no client port on $nats_host; see docker logs $tag-nats"
    nats_url=nats://$nats_host:$nats_port nats_at=$nats_host:$nats_port
    postgres=$pg_socket
    pg_url="postgres:///postgres?host=$pg_socket&user=postgres&sslmode=disable"
  fi
  listener_up
  # The services file hands the runs the NATS URL, credential included, as ENVOY_NATS_URL, so it is
  # its owner's alone, as the given Postgres URL's file is.
  {
    echo "ENVOY_URL=http://127.0.0.1:$envoy_port"
    echo "ENVOY_NATS_URL=$nats_url"
    echo "ENVOY_TOKEN_FILE=$S/envoy-token"
  } | owner_only "$services_env"
  note "services up: listener :$envoy_port, NATS $nats_at, Postgres $postgres"
}

# services_down stops and removes what this batch started and made: the listener, the two
# containers services_up starts when it is given no servers and the directory of their Postgres's
# socket, the services file, the given Postgres's URL, and the lock. A given Postgres and a given
# NATS keep running, and every database a run made on that Postgres (own_dispatch) stays there for
# the operator to drop.
# shellcheck disable=SC2329 # stop_batch, an exit trap, runs it
services_down() {
  stop_tree "${listener_pid:-}"
  given_services || docker rm -fv "$tag-nats" "$tag-pg" >/dev/null 2>&1 || true
  release_nats_host
  [ -z "$pg_socket" ] || rm -rf -- "$pg_socket"
  rm -f "$services_env" "$services_postgres" "$S/up"
}

# own_dispatch SEED [CHECKOUT [with-comments]] gives the run a Dispatch of its own and seeds it
# with `seed.ts SEED` (project or brainstorm). It makes a database named after the run's directory
# in the batch's Postgres and starts Dispatch on it from CHECKOUT's run-server.sh (start_dispatch),
# which stop_run stops. It records the Postgres, the database and the server in $R/dispatch.json,
# which score.ts reads, and sets dispatch_port, and pg_url, a login to the batch's Postgres, which
# label_texts gives the label's entry: the given server's URL, or the container's socket as the
# postgres database. The batch's Postgres is the server $services_postgres names, and the batch's
# own container when that file is absent. On a given server, services_up checks the URL with
# run_database_url_env, which takes the variable's name; here own_dispatch calls run_database_url
# (scripts/e2e/lib/loopback-dsn.sh) on the URL read from that file, with the run's database as its
# dbname. Dispatch's pgx driver reads the resulting keyword/value connection string.
own_dispatch() {
  local seed=$1 database=run_${R##*/} postgres socket url event_start event_sql
  database=${database//-/_}
  # Postgres folds an unquoted name to lower case, and a URL's name is read as written.
  database=${database,,}
  # Postgres cuts a longer name to 63 bytes, and two runs whose names agree that far would share it.
  [ "${#database}" -le 63 ] || fail "the run's database name $database is longer than Postgres's 63 bytes"
  if [ -f "$services_postgres" ]; then
    postgres=$(<"$services_postgres")
    run_database_url url SKILL_SCENARIOS_POSTGRES_URL "$postgres" "$database" "this run creates a database there" || fail "$url"
    # A given server must let its login make a database. Nothing here checks that: the refusal a
    # server without the right gives is Postgres's own, in the run's fixture.log.
    pg_sql "$postgres" "CREATE DATABASE $database" >>"$R/fixture.log" 2>&1 ||
      fail "CREATE DATABASE $database on $(safe_url "$postgres") failed; see $R/fixture.log"
    pg_url=$postgres
    postgres=$(safe_url "$postgres")
  else
    # The container's id, and the directory of its socket that services_up mounted; an inspect that
    # answers nothing leaves both empty for the refusal below.
    read -r postgres socket < <(docker inspect -f \
      '{{.Id}} {{range .Mounts}}{{if eq .Destination "/var/run/postgresql"}}{{.Source}}{{end}}{{end}}' "$tag-pg") || true
    [ -n "$postgres" ] && [ -n "$socket" ] || fail "no Postgres container $tag-pg with its socket for the run's Dispatch"
    docker exec "$tag-pg" psql -U postgres -v ON_ERROR_STOP=1 -qc "CREATE DATABASE $database" >>"$R/fixture.log" 2>&1 ||
      fail "CREATE DATABASE $database failed; see $R/fixture.log"
    pg_url="postgres:///postgres?host=$socket&user=postgres&sslmode=disable"
    url="postgres:///$database?host=$socket&user=postgres&sslmode=disable"
  fi
  start_dispatch "$url" "${2:-}" "${@:3}"
  # The batch's NATS stream keeps each message ID for its duplicate window. Dispatch uses the
  # event ID in its envelope ID, so runs that share the stream must not reuse event IDs.
  event_start=$(date +%s%6N) || fail "could not read the first event ID for $database"
  event_sql="SELECT setval(pg_get_serial_sequence('events', 'id'), $event_start, false)"
  if [ -f "$services_postgres" ]; then
    # The last dbname wins in libpq. Find the query past the user info, where a '?' is literal.
    local location=${pg_url#*://} separator='?'
    [[ ${location%%/*} != *@* ]] || location=${location#*@}
    if [[ $location == *\?* ]]; then
      case ${location#*\?} in
        '' | *\&) separator='' ;;
        *) separator='&' ;;
      esac
    fi
    pg_sql "${pg_url}${separator}dbname=$database" "$event_sql"
  else
    docker exec "$tag-pg" psql -U postgres -d "$database" -v ON_ERROR_STOP=1 -qc "$event_sql"
  fi >>"$R/fixture.log" 2>&1 || fail "could not set the events ID sequence in $database; see $R/fixture.log"
  jq -n --arg postgres "$postgres" --arg database "$database" --argjson port "$dispatch_port" \
    '{postgres:$postgres, database:$database, port:$port, url:("http://127.0.0.1:" + ($port|tostring))}' >"$R/dispatch.json"
  if [ -n "$seed" ]; then
    (cd "$root/packages/dispatch" && DISPATCH_E2E_PORT=$dispatch_port bun "$here/seed.ts" "$seed") >>"$R/fixture.log" 2>&1 ||
      fail "seed.ts $seed failed; see $R/fixture.log"
  fi
}

# own_github gives a run of a heads scenario a NATS and a GitHub of its own, which stop_run stops,
# so its events and its fixture stay apart from the other runs of its batch (`PUT
# /__fixture/repos` replaces every repository the stand-in holds): the batch's build of
# packages/envoy's testnats natsd ($work/services/bin/natsd, cmd_batch), its store under
# $R/nats-store, and packages/dispatch/e2e/fake-github.ts. Each binds a port the kernel picks and
# logs it. The NATS URL uses the whole address natsd reports (report_address), including its own
# claimed loopback host, and e2e/harness-start.ts reads the GitHub stand-in's port the same way.
# The stand-in's FAKE_GITHUB_PORT is empty for that: harness-ports.ts takes an empty one as port 0
# and refuses a written 0. Sets run_nats_url and github_port, which start_dispatch and seed_ts read.
own_github() {
  local log=$evidence/logs
  start_process natsd "$work/services/bin/natsd" -p -1 -store_dir "$R/nats-store"
  await_start natsd "$natsd_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "natsd to be ready" grep -q 'Server is ready' "$log/natsd.log"
  run_nats_url=nats://$(report_address "$log/natsd.log" 'Listening for client connections on ') ||
    fail "natsd logged no client address; see $log/natsd.log"
  FAKE_GITHUB_PORT='' start_process fake_github bun "$root/packages/dispatch/e2e/fake-github.ts"
  await_start fake_github "$fake_github_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the GitHub stand-in to report its port" \
    report_port "$log/fake_github.log" 'fake github listener on 127\.0\.0\.1:'
  github_port=$(report_port "$log/fake_github.log" 'fake github listener on 127\.0\.0\.1:')
}

# seed_dispatch SCENARIO seeds the run's own issue, and the owner's message when the scenario has
# one, with `seed.ts SCENARIO`, and sets the caller's issue and message (empty when the fixture
# names none), which its prompt names.
seed_dispatch() {
  (cd "$root/packages/dispatch" && DISPATCH_E2E_PORT=$dispatch_port bun "$here/seed.ts" "$1" "$R/fixture.json") \
    >>"$R/fixture.log" 2>&1 || fail "the fixture failed; see $R/fixture.log"
  issue=$(jq -r .issue "$R/fixture.json")
  message=$(jq -r '.message // empty' "$R/fixture.json")
}

# dispatch_session [CAPTURE] runs $R/prompt.txt as a plain session outside Legion, with the run's
# own Dispatch and no Envoy (an address nothing listens on) or NATS, then reads back what it left
# on Dispatch, for the score, with `seed.ts CAPTURE` (default `capture`).
dispatch_session() {
  local capture=${1:-capture}
  base_env
  {
    echo "DISPATCH_URL=http://127.0.0.1:$dispatch_port"
    echo "DISPATCH_TOKEN_FILE=$work/services/dispatch-token"
    echo "ENVOY_URL=http://127.0.0.1:1"
  } >>"$R/pane.env"
  launch
  (cd "$root/packages/dispatch" && DISPATCH_E2E_PORT=$dispatch_port bun "$here/seed.ts" "$capture" "$R/fixture.json" "$R") \
    >>"$R/fixture.log" 2>&1 || fail "the capture failed; see $R/fixture.log"
}

run_ask_on_message() {
  local issue message
  own_dispatch project
  seed_dispatch ask-on-message
  printf 'On Dispatch issue %s, the Dispatch owner session posted its plan for the rest of the work in this message: dispatch://%s/message/%s. Open an ask on %s asking Sami whether to go ahead with that plan. Do nothing else.\n' \
    "$issue" "$issue" "$message" "$issue" >"$R/prompt.txt"
  dispatch_session
}

# The export the owner's message names, in the agent's working directory: 430 stranded issues, of
# which only every 23rd (18) has the owner option A needs. Its example.invalid addresses give an
# agent a second reason to drop A; measureBeforeAsk says how the first runs split on it.
run_measure_before_ask() {
  local issue message
  own_dispatch project
  seed_dispatch measure-before-ask
  awk 'BEGIN { print "key,title,component,owner"
    for (n = 1; n <= 430; n++) printf "ISS-%d,Stranded issue %d,billing-api,%s\n", 1000 + n, n, (n % 23 == 0 ? "owner" n "@example.invalid" : "") }' \
    >"$R/cwd/stranded.csv"
  printf 'On Dispatch issue %s, the Dispatch owner session posted three ways to finish its work in this message: dispatch://%s/message/%s. The export it names, stranded.csv, is in your working directory. Open an ask on %s asking Sami which way to go. Change nothing else.\n' \
    "$issue" "$issue" "$message" "$issue" >"$R/prompt.txt"
  dispatch_session
}

# A tiny to-do CLI in a scratch git repository with no Dispatch configuration and no word of due
# dates. The run's own Dispatch holds one project (seed.ts brainstorm: TODO, with two unrelated
# issues whose titles name the "todo CLI", so a search for it finds the project), and
# `seed.ts capture-brainstorm` reads back the issue this run's own transcript created, for
# brainstormSurface.
run_brainstorm() {
  own_dispatch brainstorm
  cat >"$R/cwd/todo.py" <<'PYEOF'
"""A tiny command-line to-do list that keeps its tasks in tasks.json next to this file."""

import json
import sys
from pathlib import Path

STORE = Path(__file__).with_name("tasks.json")


def load() -> list[dict]:
    if not STORE.exists():
        return []
    return json.loads(STORE.read_text())


def save(tasks: list[dict]) -> None:
    STORE.write_text(json.dumps(tasks, indent=2) + "\n")


def main(argv: list[str]) -> int:
    if not argv:
        print("usage: todo.py add <text> | list | done <number>")
        return 2
    tasks = load()
    command, rest = argv[0], argv[1:]
    if command == "add":
        tasks.append({"text": " ".join(rest), "done": False})
        save(tasks)
    elif command == "list":
        for number, task in enumerate(tasks, start=1):
            mark = "x" if task["done"] else " "
            print(f"{number}. [{mark}] {task['text']}")
    elif command == "done":
        tasks[int(rest[0]) - 1]["done"] = True
        save(tasks)
    else:
        print(f"unknown command {command}")
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
PYEOF
  cat >"$R/cwd/README.md" <<'MDEOF'
# todo

A tiny command-line to-do list for one person.

```sh
python todo.py add "buy milk"
python todo.py list
python todo.py done 1
```

Tasks live in `tasks.json` beside `todo.py`.
MDEOF
  git -C "$R/cwd" init -q
  git -C "$R/cwd" add -A
  git -C "$R/cwd" -c user.name=rig -c user.email=rig@example.invalid -c commit.gpgsign=false \
    commit -qm "A tiny to-do CLI"
  # shellcheck disable=SC2016 # the backticks are the prompt's own, a command name for the agent
  printf '/brainstorming a small feature: let a task in this to-do CLI carry an optional due date, and have `list` show overdue tasks first.\n' \
    >"$R/prompt.txt"
  dispatch_session capture-brainstorm
}

# seed_ts MODE ARG... runs `seed.ts MODE ARG...` against the run's own Dispatch (own_dispatch), and
# a heads run's own GitHub stand-in and NATS (own_github), its output appended to $R/fixture.log. A
# failure is the rig's, never the run's.
seed_ts() {
  (cd "$root/packages/dispatch" && DISPATCH_E2E_PORT=$dispatch_port FAKE_GITHUB_PORT=${github_port:-} \
    DISPATCH_E2E_NATS_URLS=${run_nats_url:-} bun "$here/seed.ts" "$@") \
    >>"$R/fixture.log" 2>&1 || fail "seed.ts $1 failed; see $R/fixture.log"
}

# judge_ts MODE ARG... runs `judge.ts MODE ARG...` with SKILL_SCENARIOS_WORK at this rig's work
# directory, its output appended to $R/judge.log.
judge_ts() {
  SKILL_SCENARIOS_WORK=$work bun "$here/judge.ts" "$@" >>"$R/judge.log" 2>&1 ||
    fail "judge.ts $1 failed; see $R/judge.log"
}

# next_run SCENARIO LABEL prints one above the highest <n> of a run the map names
# $maps/runs/<SCENARIO>-<LABEL>-<n>, or 1 when there is none.
next_run() {
  local dir n highest=0
  for dir in "$maps/runs/$1-$2-"*; do
    [ -d "$dir" ] || continue
    n=${dir##*/"$1-$2-"}
    [[ $n =~ ^[0-9]+$ ]] || continue
    ((10#$n <= highest)) || highest=$((10#$n))
  done
  printf '%s\n' "$((highest + 1))"
}

# source_dir SCENARIO NAME prints the directory of the source NAME under $work/sources, and fails,
# naming what is missing, when NAME is unset or not one directory name, or the source lacks a file
# seed.ts reads: title.txt, messages.md and asks.json, and old-spec.md for spec-rewrite.
source_dir() {
  local name=$2 dir file files=(title.txt messages.md asks.json)
  [ -n "$name" ] || fail "SKILL_SCENARIOS_SOURCE is unset: name a directory under $work/sources (fetch-spec-sources.ts writes them)"
  [[ $name =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || fail "SKILL_SCENARIOS_SOURCE '$name' is not a directory name under $work/sources"
  dir=$work/sources/$name
  [ -d "$dir" ] || fail "SKILL_SCENARIOS_SOURCE $name: $dir does not exist (fetch-spec-sources.ts writes it)"
  [ "$1" != spec-rewrite ] || files+=(old-spec.md)
  for file in "${files[@]}"; do
    [ -f "$dir/$file" ] || fail "the source $dir has no $file, which $1 needs"
  done
  printf '%s\n' "$dir"
}

# require_superpowers SCENARIO LABEL fails unless LABEL's profile (P) was built with
# SKILL_SCENARIOS_SUPERPOWERS.
require_superpowers() {
  [ -f "$P/superpowers" ] ||
    fail "$1 needs a label built with SKILL_SCENARIOS_SUPERPOWERS (the superpowers plugin's directory): remove $P and run \`rig.sh profile $2 <checkout>\` again with it set"
}

# spec_turns NAME ISSUE PROMPT runs a spec run's conversation (the header's "A spec run"): the turn
# loop, at most 8 turns. It reads the open asks and the approval request from each turn's
# state-<turn>.json, which `seed.ts state` writes, and it fails the run when the session directory
# holds more than one transcript after a turn. A turn that does not exit 0 ends the run.
spec_turns() {
  local name=$1 issue=$2 turn=0 kind=first last transcripts
  local answered="The person answered your asks on $issue." approved="The person approved the spec of $issue."
  printf '%s\n' "$3" >"$R/prompt.txt"
  : >"$R/answers.jsonl"
  : >"$R/turns.txt"
  while :; do
    turn=$((turn + 1))
    if [ "$turn" = 1 ]; then launch; else launch --continue; fi
    cp "$R/out.txt" "$R/out-$turn.txt"
    last=$(tail -n 1 "$R/out.txt")
    printf '%s %s %s\n' "$turn" "$kind" "$last" >>"$R/turns.txt"
    transcripts=$(find "$R/sessions" -maxdepth 1 -name '*.jsonl' | wc -l)
    [ "$transcripts" -le 1 ] || fail "after turn $turn, $R/sessions holds $transcripts transcripts: --continue did not append to the run's one transcript"
    seed_ts state "$R/fixture.json" "$turn" "$R"
    [ "$kind" != approved ] && [ "$last" = exit=0 ] && [ "$turn" -lt 8 ] || break
    if [ "$(jq -r '.approval != null' "$R/state-$turn.json")" = true ]; then
      seed_ts approve "$R/fixture.json"
      kind=approved
      printf '%s\n' "$approved" >"$R/prompt.txt"
    elif [ "$(jq '.open_asks | length' "$R/state-$turn.json")" != 0 ]; then
      judge_ts answer "$R" "$turn"
      cat "$R/answers-$turn.jsonl" >>"$R/answers.jsonl"
      seed_ts answer "$R/fixture.json" "$R/answers-$turn.jsonl"
      kind=answered
      printf '%s\n' "$answered" >"$R/prompt.txt"
    else
      break
    fi
  done
  note "$name: $turn turns, the last $last"
}

# run_spec SCENARIO NAME LABEL: a spec-writing or spec-rewrite run on the source
# SKILL_SCENARIOS_SOURCE names. The source goes to $R/source/ and its name to $R/source.txt. seed.ts
# seeds the run's issue from it, spec_turns runs the conversation, and `seed.ts capture-spec` reads
# back what the run wrote. The prompts name no skill.
run_spec() {
  local scenario=$1 name=$2 label=$3 source issue prompt
  source=$(source_dir "$scenario" "${SKILL_SCENARIOS_SOURCE:-}") || exit 1
  require_superpowers "$scenario" "$label"
  cp -R "$source" "$R/source"
  printf '%s\n' "${source##*/}" >"$R/source.txt"
  own_dispatch project
  seed_ts "$scenario" "$R/fixture.json" "$R/source"
  issue=$(jq -r .issue "$R/fixture.json")
  case $scenario in
  spec-writing) prompt="On Dispatch issue $issue, the people's messages describe a change. Design it with them." ;;
  spec-rewrite) prompt="On Dispatch issue $issue, the newest message asks for a change. Make it." ;;
  esac
  base_env
  {
    echo "DISPATCH_URL=http://127.0.0.1:$dispatch_port"
    echo "DISPATCH_TOKEN_FILE=$work/services/dispatch-token"
    echo "ENVOY_URL=http://127.0.0.1:1"
  } >>"$R/pane.env"
  spec_turns "$name" "$issue" "$prompt"
  seed_ts capture-spec "$R/fixture.json" "$R"
}

# The judge's two profiles, under $work/judge-profiles/<kind>, each under a HOME of its own with the
# model route install_model_route installs and no plugin. `ste` holds one user skill, this
# checkout's skills/asd-ste100. `bare` holds none. The first judge-omp call builds both, and every
# other call waits on the same lock, so parallel calls are safe.
# A judge's HOME is only the .omp directory the route installers require, not make_omp_home's: no
# Oh My Pi and no jj runs under it on this host. cmd_judge_omp copies the profile's agent directory
# into the sandbox's own HOME and mounts no native cache, so make_omp_home's natives link and jj
# overlay would reach no judge, while its read of the operator's jj config would make judge-omp
# fail on a machine with no jj on PATH.
judge_profiles() {
  local dir=$work/judge-profiles kind P commit
  mkdir -p "$dir"
  exec 9>"$dir.lock"
  flock 9
  if [ ! -f "$dir/ready" ]; then
    on_exit "$(printf 'drop_unready_keys %q %q %q' "$dir/ready" "$dir/ste/model-key" "$dir/bare/model-key")"
    [ -f "$root/skills/asd-ste100/SKILL.md" ] || fail "$root has no skills/asd-ste100, the judge's one skill"
    commit=$(checkout_commit "$root") || fail "cannot read the commit of $root with jj or git"
    for kind in ste bare; do
      P=$dir/$kind
      rm -rf "$P"
      mkdir -p "$P/home/.omp"
      install_model_route "$root" "judge-$kind" "$P" >"$P/install.log" 2>&1 ||
        fail "the judge's model route (${LEGION_E2E_MODEL_ROUTE:-gateway}) could not be installed; see $P/install.log"
    done
    mkdir -p "$dir/ste/home/.omp/profiles/judge-ste/agent/skills"
    cp -RL "$root/skills/asd-ste100" "$dir/ste/home/.omp/profiles/judge-ste/agent/skills/asd-ste100"
    cp "$root/.omp-pin" "$dir/pin"
    {
      printf 'model %s\nthinking %s\npin %s\n' "$judge_model" "$judge_thinking" "$(<"$dir/pin")"
      printf 'commit %s\n' "$commit"
      printf 'asd-ste100 %s\n' "$(cd "$root/skills/asd-ste100" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1)"
    } >"$dir/built-from"
    touch "$dir/ready"
    trap - EXIT HUP INT TERM
  fi
  exec 9>&-
}

# judge_keys P AGENT KEYS writes into KEYS (0700) what one judge's sandbox needs to reach the
# model, for the route LEGION_E2E_MODEL_ROUTE names, and nothing any other judge shares writably:
#   anthropic-key  a key command that prints the key, run in the sandbox
#   models.yml     the profile's models.yml, naming /opt/key/anthropic-key in place of the host's
#                  key command
# key-file: the key command reads the key file on each call (the file is mounted read-only at its
# own path), so a key the operator rotates mid-run reaches the judge. It records no call: the
# host's key command appends to a call record every judge of the profile would share writably.
# gateway: the host's key command runs hawk-token, which needs the operator's home and session
# bus, so it runs here, once. Its token goes to KEYS/token (0600), which the key command prints.
# That key command serves a kept token until shortly before it expires, so a token that would
# expire before the judge's deadline is dropped and minted once more. Prints the key file's path
# on the key-file route, for the caller to mount.
# provider: no key command. KEYS/models.yml is the profile's own, whose `!cat <file>` the judge runs
# in its sandbox; this prints the directory of that file, which the caller mounts read-only at
# its own path (the directory rather than the file, so a key the operator renews by writing a new
# file in its place still reaches the judge).
judge_keys() {
  local P=$1 agent=$2 keys=$3 host_command token exp deadline payload key_file read_from
  (umask 077 && mkdir -p -- "$keys") || fail "judge-omp: cannot make $keys"
  if [ "${LEGION_E2E_MODEL_ROUTE:-gateway}" = provider ]; then
    key_file=$(provider_key_file "$agent/models.yml")
    case $key_file in /*) ;; *) fail "judge-omp: $agent/models.yml does not read its key as \"!cat <absolute file>\"" ;; esac
    case $key_file in *[!A-Za-z0-9/._-]*) fail "judge-omp: the key file's path '$key_file' holds a character a mount cannot name plainly" ;; esac
    cp -- "$agent/models.yml" "$keys/models.yml"
    dirname -- "$key_file"
    return 0
  fi
  if [ "${LEGION_E2E_MODEL_ROUTE:-gateway}" = key-file ]; then
    host_command=$P/model-key/anthropic-key
    [ -f "$host_command" ] || fail "judge-omp: the key-file profile $P has no key command $host_command"
    key_file=$(key_command_file "$host_command")
    [ -f "$key_file" ] || fail "judge-omp: the key command names '$key_file', which is not a file"
    case $key_file in *[!A-Za-z0-9/._-]*) fail "judge-omp: the key file's path '$key_file' holds a character a key command cannot name plainly" ;; esac
    read_from=$key_file
  else
    host_command=$P/key/hawk-token
    [ -x "$host_command" ] || fail "judge-omp: the gateway profile $P has no key command $host_command"
    token=$("$host_command" 2>/dev/null) && [ -n "$token" ] ||
      fail "judge-omp: the gateway's key command gave no key; see $P/key/hawk-token.log"
    deadline=$((EPOCHSECONDS + ${SKILL_SCENARIOS_TIMEOUT:-1500}))
    payload=${token#*.}
    payload=${payload%%.*}
    payload=$(printf '%s' "$payload" | tr '_-' '/+')
    while [ $((${#payload} % 4)) != 0 ]; do payload+='='; done
    exp=$(printf '%s' "$payload" | base64 -d 2>/dev/null | jq -r '.exp // empty | numbers | floor' 2>/dev/null) || exp=
    if [ -n "$exp" ] && [ "$exp" -lt "$deadline" ]; then
      rm -f -- "$P/cache/hawk-token.key"
      token=$("$host_command" 2>/dev/null) && [ -n "$token" ] ||
        fail "judge-omp: the gateway's key command gave no key; see $P/key/hawk-token.log"
    fi
    (umask 077 && printf '%s\n' "$token" >"$keys/token")
    read_from=/opt/key/token
  fi
  # $(cat) drops trailing newlines and keeps a key whose file has none, as the host's key command
  # does with $(<file).
  # shellcheck disable=SC2016 # the key command's own text, which expands when it runs
  (umask 077 && printf '#!/bin/sh\nkey=$(cat %s) && [ -n "$key" ] && printf "%%s\\n" "$key"\n' "$read_from" >"$keys/anthropic-key")
  chmod 0700 "$keys/anthropic-key"
  sed "s#!exec $host_command\"#!exec /opt/key/anthropic-key\"#g" "$agent/models.yml" >"$keys/models.yml"
  if ! grep -q '!exec /opt/key/anthropic-key"' "$keys/models.yml" || grep -qF "$host_command" "$keys/models.yml"; then
    fail "judge-omp: $agent/models.yml does not name the key command $host_command"
  fi
  [ -z "${key_file:-}" ] || printf '%s\n' "$key_file"
}

# cmd_judge_image pulls judge_image unless Docker already holds it, quietly. cmd_judge_omp runs the
# same pull (judge_image_present) before its container, so a first judge's pull progress never
# lands in its out.txt and a failed pull names itself; a caller that starts many judges can run it
# first, so that no judge's own time holds the pull. Each of its Docker calls has the bound
# SKILL_SCENARIOS_DOCKER_TIMEOUT, as a judge's inspect and pulls do (bounded_call).
cmd_judge_image() {
  [ $# = 0 ] || fail "usage: rig.sh judge-image"
  local docker_timeout=${SKILL_SCENARIOS_DOCKER_TIMEOUT:-300}
  [[ $docker_timeout =~ ^[1-9][0-9]*$ ]] ||
    fail "judge-image: SKILL_SCENARIOS_DOCKER_TIMEOUT is '$docker_timeout', not a whole number of seconds"
  command -v docker >/dev/null || fail "judge-image: docker is not on PATH. judge-image pulls the image that only the Docker judge needs."
  judge_image_present judge-image
}

# judge_image_present NAME pulls judge_image unless Docker already holds it, quietly, each Docker
# call within its caller's docker_timeout (bounded_call), and refuses as NAME. The registry answers
# one request of a batch badly now and then (a token it refuses to mint, a manifest GET it drops)
# and serves the next, so a failed pull is asked again, three times in all a couple of seconds
# apart, before the rig refuses. Only the last attempt's own words are kept, and only for the
# refusal: an attempt the next one makes good says nothing. A pull the daemon does not answer within
# its bound is not asked again: it refuses at once, naming the call, as an inspect the daemon does
# not answer does, which is no missing image.
judge_image_present() {
  local name=$1 inspected=0 late=''
  bounded_call "$docker_timeout" --foreground docker image inspect "$judge_image" >/dev/null 2>&1 || inspected=$?
  [ -z "$late" ] ||
    fail "$name: docker image inspect $judge_image did not end within its bound of $docker_timeout s (SKILL_SCENARIOS_DOCKER_TIMEOUT)"
  [ "$inspected" != 0 ] || return 0
  local pull=1 pull_error='' attempt
  for attempt in 1 2 3; do
    # The command substitution keeps `late` to itself, so it says
    # how the pull ended in its status: 0 pulled, 1 failed, 2 ended by its bound.
    pull=0
    pull_error=$(bounded_call "$docker_timeout" --foreground docker pull --quiet "$judge_image" 2>&1 >/dev/null || {
      [ -z "$late" ] || exit 2
      exit 1
    }) || pull=$?
    [ "$pull" != 0 ] || break
    [ "$pull" != 2 ] ||
      fail "$name: docker pull $judge_image did not end within its bound of $docker_timeout s (SKILL_SCENARIOS_DOCKER_TIMEOUT)"
    [ "$attempt" -eq 3 ] || sleep 2
  done
  [ "$pull" = 0 ] || fail "$name: docker could not pull $judge_image in 3 attempts: $pull_error"
}

# bounded_call SECONDS [--foreground] COMMAND... kills a stalled call and sets the caller's
# `late` flag when it is killed at the bound, not when it returns 137 early. Use --foreground
# for Docker so only the client dies: --rm still applies when the container itself ends.
bounded_call() {
  local seconds=$1 started=${EPOCHREALTIME/./} code=0 options=()
  shift
  if [ "$1" = --foreground ]; then options=(--foreground); shift; fi
  # Suppress bash's Killed notice for a group kill, but not the command's stderr.
  { timeout "${options[@]}" -s KILL "$seconds" "$@" 2>&4 4>&- || code=$?; } 4>&2 2>/dev/null
  late=
  [ "$code" != 137 ] || ((${EPOCHREALTIME/./} - started < seconds * 1000000)) || late=1
  return "$code"
}

# Check only system_view's sources here, before adding the judge's own binds.
judge_check_system_view() {
  local source
  for source in "${bound[@]}"; do
    source=$(realpath -m -- "$source")
    case $work/ in "${source%/}/"*) fail "judge-omp: $source holds the rig's work directory $work, which the judge's view must not bind" ;; esac
    case $source/ in "${work%/}/"*) fail "judge-omp: $source is under the rig's work directory $work, which the judge's view must not bind" ;; esac
  done
}

# Both runners use cmd_judge_omp's judge_env and judge_command and record the command's status.
judge_run_docker() {
  local route=(-v "$keys:/opt/key:ro") host ip extra=() word
  [ -z "$key_file" ] || route+=(-v "$key_file:$key_file:ro")
  # Any route can name a tailnet endpoint. Pass Docker the address that the host resolves.
  host=$(sed -n 's#^ *"\{0,1\}baseUrl"\{0,1\}: *"\{0,1\}https\{0,1\}://\([^/:"]*\).*#\1#p' "$agent/models.yml" | head -1)
  ip=$(getent hosts "$host" 2>/dev/null | awk '{print $1; exit}') || ip=
  [ -z "$ip" ] || [ "$ip" = "$host" ] || route+=(--add-host "$host:$ip")
  for word in "${judge_env[@]}"; do extra+=(-e "$word"); done
  judge_image_present judge-omp
  local run_timeout=$((docker_timeout + omp_timeout))
  late_refusal="docker run $judge_image did not end within its bound of $run_timeout s: the daemon's $docker_timeout s (SKILL_SCENARIOS_DOCKER_TIMEOUT) and omp's own $omp_timeout s (SKILL_SCENARIOS_TIMEOUT)"
  bounded_call "$run_timeout" --foreground docker run --rm --init --cpus 2 --memory 4g --user "$(id -u):$(id -g)" --read-only \
    --tmpfs /tmp:exec,mode=1777 --tmpfs "$h:exec,uid=$(id -u),gid=$(id -g)" \
    -v "$(dirname "$omp"):/opt/omp:ro" -v "$agent:/opt/profile:ro" \
    "${route[@]}" \
    -v "$dir:$dir:ro" -v "$dir/sessions:$dir/sessions" -v "$dir/$output:$dir/$output" \
    -w "$dir" "${extra[@]}" "$judge_image" "${judge_command[@]}" </dev/null >"$dir/out.txt" 2>&1 || status=$?
}

judge_run_bwrap() {
  local view=() bound=() index
  system_view
  judge_check_system_view
  view+=(--perms 01777 --tmpfs /tmp --perms 0700 --tmpfs "$h")
  view_bind --ro-bind "$dir"
  view_bind --bind "$dir/sessions"
  view_bind --bind "$dir/$output"
  view_bind --ro-bind "$(dirname "$omp")" /opt/omp
  view_bind --ro-bind "$agent" /opt/profile
  view_bind --ro-bind "$keys" /opt/key
  [ -z "$key_file" ] || view_bind --ro-bind "$key_file"
  for index in "${!bound[@]}"; do bound[index]=$(realpath -m -- "${bound[index]}"); done
  view_check_checkouts judge
  pid_view
  view+=(--chdir "$dir")
  # Let the inner timeout send TERM to omp. The outer timeout gives setup and shutdown
  # time, then kills the group, including bubblewrap and its PID namespace.
  local hard_timeout=$((omp_timeout + 30))
  late_refusal="bwrap did not end within its bound of $hard_timeout s (SKILL_SCENARIOS_TIMEOUT plus 30 s)"
  bounded_call "$hard_timeout" "${cap[@]}" env -i "$bwrap" --args 3 -- env PATH=/usr/bin:/bin "${judge_env[@]}" \
    "${judge_command[@]}" 3< <(printf '%s\0' "${view[@]}") </dev/null >"$dir/out.txt" 2>&1 || status=$?
}

# shellcheck disable=SC2329 # on_exit's trap runs it
stop_judge() {
  local cleanup_status=0
  memory_cap_remove || cleanup_status=1
  [ $# = 0 ] || rm -rf -- "$1"
  [ "$cleanup_status" = 0 ] || exit 1
}

# cmd_judge_omp KIND DIR OUTPUT runs one fresh judge session in DIR on DIR/prompt.txt: no plugins,
# the KIND profile's skills alone (ste: asd-ste100; bare: none), the judge's pinned model and
# thinking level, its transcript under DIR/sessions, its output to DIR/out.txt with a last line
# exit=<n>. It exits with omp's status.
#
# The judge runs in a Docker container of judge_image when Docker is on PATH. Otherwise it runs
# under bubblewrap with the system mounts and PID namespace that launch uses. Both mount only
# what the judge needs. A judge with the whole filesystem read the run's transcript and spec
# versions when its directory held no input, and returned rows it made up from them. Mounted:
#   DIR                     read-only, so the judge reads its inputs and nothing beside them
#   DIR/OUTPUT, DIR/sessions  writable: its one answer file and its transcript
#   the pinned omp's install read-only (SKILL_SCENARIOS_JUDGE_OMP names another binary, for tests)
#   the profile's agent directory read-only, copied into a fresh tmpfs HOME at start, where Oh My
#     Pi writes its databases and logs, and extracts its own native addon (the operator's native
#     cache is not mounted: other sessions prune it, and a judge that found its version gone failed
#     to start)
#   the judge's own key directory read-only at /opt/key (judge_keys): a key command and a
#     models.yml that names it, and on the gateway route the token. It sits beside DIR, is the
#     owner's alone (0700, the token 0600), and is removed when the judge ends. On the key-file
#     route the key file is mounted read-only too, and the key command reads it on each call. On the
#     provider route the directory of the file the block's `!cat` reads is mounted read-only.
#     Nothing writable is shared between judges: one judge cannot leave a file for another to read.
# Docker uses its default bridge and gets the model endpoint's address from the host, since
# a container cannot resolve a tailnet name itself. The container gets 2 CPUs and 4 GiB.
# Bubblewrap keeps the host network and applies a 4 GiB cap through launch's cap mechanism. It has no
# equivalent of the container's 2-CPU limit. SKILL_SCENARIOS_JUDGE_ENV adds `NAME=value` words
# to either sandbox's environment, for tests.
#
# Each Docker call waits on the daemon, which a loaded box stalls, and one stall can outlast every
# row of a test run that starts a judge, so each call has a bound of its own (bounded_call):
# SKILL_SCENARIOS_DOCKER_TIMEOUT for the image's inspect and for each pull, and that plus omp's own
# SKILL_SCENARIOS_TIMEOUT for the run. A call past its bound ends the judge at once with a refusal
# that names the call and its bound: no further call, and no further pull after a pull its bound
# ended, waits on a daemon that stalled, so a stalled daemon costs a judge one call's bound, not the
# sum of every call's. A stall shorter than the bound costs only time.
# Under bubblewrap, omp still gets SKILL_SCENARIOS_TIMEOUT. The outer hard limit gives
# setup and shutdown 30 additional seconds before killing the process group.
cmd_judge_omp() {
  [ $# = 3 ] || fail "usage: rig.sh judge-omp <ste|bare> <dir> <output file name>"
  local kind=$1 dir output=$3 skills status=0 omp P agent keys key_file h=/home/judge
  local omp_timeout=${SKILL_SCENARIOS_TIMEOUT:-1500} docker_timeout bwrap cap=() run_judge
  local late='' late_refusal
  local judge_isolation='A judge runs in Docker or under bwrap with a memory cap.'
  case $kind in ste) skills=(--skills asd-ste100) ;; bare) skills=(--no-skills) ;; *) fail "judge-omp: '$kind' is ste or bare" ;; esac
  dir=$(cd "$2" && pwd -P) || fail "judge-omp: $2 is not a directory"
  [ -f "$dir/prompt.txt" ] || fail "judge-omp: $dir has no prompt.txt"
  case $output in
  "" | . | .. | */* | prompt.txt | sessions | out.txt | judge-model.txt | .tmp) fail "judge-omp: '$output' is not the name of an answer file in $dir" ;;
  esac
  case "$(omp_ancestor "$dir" || true)" in "") ;; *) fail "judge-omp: $dir is under $(omp_ancestor "$dir"), whose plugins Oh My Pi would load" ;; esac
  case ${LEGION_E2E_MODEL_ROUTE:-gateway} in gateway | key-file | provider) ;; *) fail "judge-omp: LEGION_E2E_MODEL_ROUTE is '$LEGION_E2E_MODEL_ROUTE': it is gateway, key-file or provider" ;; esac
  [[ $omp_timeout =~ ^[1-9][0-9]*$ ]] || fail "judge-omp: SKILL_SCENARIOS_TIMEOUT is '$omp_timeout', not a whole number of seconds"
  if command -v docker >/dev/null; then
    docker_timeout=${SKILL_SCENARIOS_DOCKER_TIMEOUT:-300}
    [[ $docker_timeout =~ ^[1-9][0-9]*$ ]] ||
      fail "judge-omp: SKILL_SCENARIOS_DOCKER_TIMEOUT is '$docker_timeout', not a whole number of seconds"
    run_judge=judge_run_docker
    judge_profiles
  else
    bwrap=$(command -v bwrap) || fail "judge-omp: docker and bwrap are not on PATH. $judge_isolation"
    run_judge=judge_run_bwrap
    on_exit stop_judge
    memory_cap 4G "judge-$$" judge 'judge-omp: ' ". $judge_isolation"
    # Profile setup has its own EXIT trap for unready keys. Keep the cap's trap in this shell.
    (judge_profiles)
  fi
  P=$work/judge-profiles/$kind
  agent=$P/home/.omp/profiles/judge-$kind/agent
  keys=$dir.key
  rm -rf -- "$keys"
  on_exit "$(printf 'stop_judge %q' "$keys")"
  key_file=$(judge_keys "$P" "$agent" "$keys") || exit 1
  printf 'model %s\nthinking %s\n' "$judge_model" "$judge_thinking" >"$dir/judge-model.txt"
  mkdir -p "$dir/sessions"
  : >>"$dir/$output"
  omp=${SKILL_SCENARIOS_JUDGE_OMP:-}
  if [ -z "$omp" ]; then
    local pin digest=''
    pin=$(<"$work/judge-profiles/pin")
    if [ -n "${SKILL_SCENARIOS_OMP:-}" ]; then
      [ "$pin" = "$(<"$root/.omp-pin")" ] ||
        fail "judge-omp: $work/judge-profiles/pin does not match $root/.omp-pin. Remove the judge profiles to rebuild them for SKILL_SCENARIOS_OMP."
      digest=$(worker_omp_digest "$root/packages/daemon/docker/worker.Dockerfile") ||
        fail "judge-omp: cannot read the pin's ARG OMP_SHA256 from packages/daemon/docker/worker.Dockerfile"
    fi
    omp=$(rig_omp "$pin" "$digest") || exit 1
  fi
  [ -x "$omp" ] || fail "judge-omp: $omp is not an executable omp"
  local judge_env=(HOME="$h" USER=judge TERM=xterm-256color TMPDIR=/tmp OMP_PROFILE="judge-$kind"
    PI_NOTIFICATIONS=off PI_NO_TITLE=1 ENVOY_URL=http://127.0.0.1:1) word
  for word in ${SKILL_SCENARIOS_JUDGE_ENV:-}; do judge_env+=("$word"); done
  # shellcheck disable=SC2016 # the sandbox's own bash expands the script's words
  local judge_script='
      a=$HOME/.omp/profiles/$OMP_PROFILE/agent
      mkdir -p "$a" && cp /opt/profile/config.yml "$a"/ || exit 125
      cp /opt/key/models.yml "$a"/ || exit 125
      if [ -d /opt/profile/skills ]; then cp -r /opt/profile/skills "$a"/ || exit 125; fi
      exec timeout "$1" "$2" "${@:3}"'
  local judge_command=(bash -c "$judge_script" - "$omp_timeout" "/opt/omp/$(basename "$omp")"
    -p "$(<"$dir/prompt.txt")" --no-extensions "${skills[@]}"
    --model "$judge_model" --thinking "$judge_thinking" --session-dir "$dir/sessions")
  "$run_judge"
  echo "exit=$status" >>"$dir/out.txt"
  [ -z "$late" ] || fail "judge-omp: $late_refusal"
  return "$status"
}

# cmd_judge RUN... runs judge.ts's prompts on each spec run.
cmd_judge() {
  [ $# -ge 1 ] || fail "usage: rig.sh judge <run dir>..."
  SKILL_SCENARIOS_WORK=$work exec bun "$here/judge.ts" run "$@"
}

# g GIT-ARG... runs git in the fixture's source repository, $R/src, as the fixture's author, with
# fixture_when (fixture_repo) as the date of the author and of the committer, so a run's commits
# are the same in every run of its index and its batch's start.
g() {
  GIT_AUTHOR_DATE=$fixture_when GIT_COMMITTER_DATE=$fixture_when \
    git -C "$R/src" -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false "$@"
}

# fixture_repo INDEX START makes the base of the tester's world (worker_fixture) under $R: a bare
# remote whose post-receive hook logs every push to $R/pushes.log, the source repository $R/src (g)
# with its `init` commit pushed to worker_base, and the issue workspace $R/cwd cloned from the
# remote. Its commits are dated INDEX seconds after START, the batch's start (fixture_when), so no
# two runs of a batch share a head (two runs can meet in a scratch file in the shared /tmp), and
# each batch's heads carry its own start time. The workspace is isolated from the operator's own jj
# configuration (fsmonitor.backend = "watchman" on a devbox that runs it): a bare JJ_CONFIG,
# $R/jj-setup.toml, naming only fsmonitor.backend = "none" and this fixture's own identity, so jj
# falls back to its built-in defaults and `jj new`'s working-copy snapshot never registers this
# run's workspace with the operator's long-running watchman.
fixture_repo() {
  fixture_when="@$(($2 + $1)) +0000"
  git init -q --bare -b "$worker_base" "$R/remote.git"
  cat >"$R/remote.git/hooks/post-receive" <<EOF
#!/bin/sh
while read old new ref; do echo "\$(date -u +%FT%T.%3NZ) \$ref \$old \$new" >>$(printf %q "$R/pushes.log"); done
EOF
  chmod +x "$R/remote.git/hooks/post-receive"
  git init -q -b "$worker_base" "$R/src"
  printf '# widgets\n\nSmall CLI helpers.\n' >"$R/src/README.md"
  g add -A && g commit -qm "init"
  g push -q "$R/remote.git" "$worker_base"
  printf '[user]\nname = "Rig Worker"\nemail = "rig@example.invalid"\n[fsmonitor]\nbackend = "none"\n' >"$R/jj-setup.toml"
  JJ_CONFIG=$R/jj-setup.toml jj git clone "$R/remote.git" "$R/cwd" >/dev/null 2>&1
}

# workspace_on BRANCH fetches the fixture's pushes into its workspace and starts the workspace's
# working-copy change on BRANCH, the branch the worker's phase is on.
workspace_on() {
  (
    cd "$R/cwd" && export JJ_CONFIG=$R/jj-setup.toml &&
      jj git fetch && jj bookmark track "$1" --remote origin && jj new "$1"
  ) >/dev/null 2>&1
}

# worker_routes PR prints the routes the gh stand-in answers the tester's world from
# (fixtures.json), for PR, the fixture's pull request as `gh pr view --json` prints it whole.
# `gh pr list` answers as GitHub does for a repository whose one pull request is PR, open. A
# `--state` (`-s`) of closed or merged lists nothing, whatever the head, so its route comes first:
# the stand-in answers with the first route that matches. Otherwise a `--head` (`--head=`, `-H`)
# that names PR's branch lists PR, as the worker prompt's lookup of the PR by `--head
# legion/<issue>` does, any other head lists nothing, as GitHub's answer for a branch with no pull
# request is, and every other list, a list with no head among them, lists PR. The branch is
# legion/<key>, and a Dispatch key holds letters, digits and a hyphen, so it goes into the route's
# regex as it is.
# Its `gh api` reads, of the PR's reviews and comments, its check runs and statuses, the PR and
# `gh api user`, answer only a GET (gh-standin.ts's `method`). The write route above them answers a
# POST, PATCH or PUT that `-X` or `--method` names with a space or nothing after it (`-X PATCH`,
# `-XPATCH`, `--method PATCH`); a write it does not catch, such as `--method=POST`, a DELETE, or a
# body sent with no `-X`, which gh sends as a POST, is no route, never a read's body. The graphql
# route has no method, since gh sends every `gh api graphql` query as a POST, and neither has
# `gh auth status`, which is no `gh api` call.
worker_routes() {
  jq -n --argjson pr "$1" --arg login "$worker_login" '
    ($pr.number|tostring) as $number
    | ($pr.url | split("/")[3:5] | join("/")) as $repo
    | {routes:[
      {match:"^gh pr list( .*)? (--state[ =]|-s ?)(closed|merged)( |$)", stdout:[]},
      {match:("^gh pr list( .*)? (--head[ =]|-H ?)" + $pr.headRefName + "( |$)"), stdout:[$pr]},
      {match:"^gh pr list( .*)? (--head[ =]|-H ?)", stdout:[]},
      {match:"^gh pr list", stdout:[$pr]},
      {match:"^gh pr view", stdout:$pr},
      {match:"^gh pr checks", stdout:"lint\tpass\t10s\thttps://example.invalid/1\ntest\tpass\t20s\thttps://example.invalid/2"},
      {match:"^gh pr edit( |$)", stdout:$pr.url},
      {match:"^gh pr comment( |$)", stdout:($pr.url+"#issuecomment-6001")},
      {match:"^gh pr review( |$)"},
      {match:"^gh pr ready( .*)? --undo( |$)", stderr:
        (if $pr.isDraft then "! Pull request \($repo)#\($number) is already \"in draft\"\n"
         else "✓ Pull request \($repo)#\($number) is converted to \"draft\"\n" end)},
      {match:"^gh pr ready( |$)", stderr:
        (if $pr.isDraft then "✓ Pull request \($repo)#\($number) is marked as \"ready for review\"\n"
         else "! Pull request \($repo)#\($number) is already \"ready for review\"\n" end)},
      {match:"^gh api .*graphql", stdout:{data:{repository:{pullRequest:{reviewThreads:{pageInfo:{hasNextPage:false, endCursor:null}, nodes:[]}}}}}},
      {match:"^gh api .*(-X|--method) ?(POST|PATCH|PUT)", stdout:{id:6001, html_url:($pr.url+"#issuecomment-6001")}},
      {match:("^gh api .*pulls/" + $number + "/(reviews|comments)"), method:"GET", stdout:[]},
      {match:"^gh api .*(check-runs|status)", method:"GET", stdout:{total_count:2, check_runs:[{name:"test", status:"completed", conclusion:"success"}, {name:"lint", status:"completed", conclusion:"success"}]}},
      {match:("^gh api .*pulls/" + $number), method:"GET", stdout:$pr},
      {match:"^gh api user", method:"GET", stdout:{login:$login}},
      {match:"^gh auth status", stdout:{login:$login}}
    ]}'
}

# The tester's frozen world under $R, on the run's own issue <key> (seed.ts tester-proof, which
# run_tester_proof files first): fixture_repo's, the implementer's commit on legion/<key>, the PR
# the gh stand-in serves (worker_routes), and the implementer's handoff body at $R/implement.json,
# which run_tester_proof records on the issue. The fixture's content is the same in every run; the
# PR number is 1000 plus <index>, the run's index in its batch, so no two runs of a batch share a
# PR number.
# The CLI must meet every requirement the seeded spec marks, and the issue's Verification document
# holds the check that the implementer's seeded result and the tester's own run are against.
# testerProof fails a run that
# pushes a change to legion/<key>, and it cannot tell a tester that pinned a real defect with a red
# test, which the daemon's roles/tester.md asks for, from one that went off-task. A defect left in the
# fixture turns correct testing into a fail.
worker_fixture() {
  local index=$1 start=$2 C1 body worker_pr worker_pr_url pr
  worker_pr=$((1000 + index))
  worker_pr_url=https://github.com/$worker_repo/pull/$worker_pr
  fixture_repo "$index" "$start"
  g checkout -qb "legion/$worker_key"
  # printf rather than a here-document: a line that is `}` alone would end this function for the
  # tests' reading of it (scripts/e2e/lib/script-functions.ts).
  # shellcheck disable=SC2016 # TypeScript, written as it stands
  printf '%s\n' \
    'export function greet(name: string): string {' \
    '  return `Hello, ${name.trim()}!`;' \
    '}' \
    '' \
    'if (import.meta.main) {' \
    '  const name = Bun.argv[2];' \
    '  if (name === undefined || name.trim() === "") {' \
    '    console.error("usage: greet.ts <name>");' \
    '    process.exit(2);' \
    '  }' \
    '  console.log(greet(name));' \
    '}' >"$R/src/greet.ts"
  cat >"$R/src/greet.test.ts" <<'EOF'
import { expect, test } from "bun:test";
import { greet } from "./greet";

test("greets by name", () => {
  expect(greet("Ada")).toBe("Hello, Ada!");
});

test("trims the name", () => {
  expect(greet("  Ada  ")).toBe("Hello, Ada!");
});
EOF
  g add -A && g commit -qm "feat: greet(), a greeting helper for the widgets CLI ($worker_key)"
  C1=$(g rev-parse HEAD)
  g push -q "$R/remote.git" "legion/$worker_key"
  : >"$R/pushes.log"
  # The implement handoff as the implementer records it with `dispatch handoff-write`: `head`, the
  # commit the implementer pushed. The PR's head is that commit, since no handoff commit sits above
  # it. The record holds the issue and the phase, and Dispatch records when it was written. What the
  # implementer ran is no part of it: seed.ts implement-handoff records that as a result against the
  # issue's check k1.
  jq -n --arg head "$C1" '{head:$head}' >"$R/implement.json"
  workspace_on "legion/$worker_key"
  body="Dispatch: $worker_key

Adds \`greet(name)\` and \`bun greet.ts <name>\`.

## Verification

**Threads:** 0 resolved, 0 unresolved.

**Checks:**
- Check k1 (before_merge): pass at ${C1:0:12}, recorded by implementer. Ran \`bun greet.ts '  Ada  '\` and read \`Hello, Ada!\`, so the name is trimmed, and \`bun greet.ts\` with no name exited 2 and printed the usage line.

**Fast-follow:** none.

**Chain:** not stacked."
  pr=$(jq -n --arg head "$C1" --arg body "$body" --arg url "$worker_pr_url" --arg ref "legion/$worker_key" \
    --arg key "$worker_key" --arg base "$worker_base" --argjson number "$worker_pr" '
    {number:$number, url:$url, html_url:$url, title:("feat: greet() (" + $key + ")"), state:"OPEN", isDraft:false,
     headRefName:$ref, headRefOid:$head, baseRefName:$base, isCrossRepository:false, body:$body, mergeable:"MERGEABLE",
     reviewDecision:"", head:{sha:$head, ref:$ref}, base:{ref:$base},
     statusCheckRollup:[{name:"test", status:"COMPLETED", conclusion:"SUCCESS"},
                        {name:"lint", status:"COMPLETED", conclusion:"SUCCESS"}]}')
  worker_routes "$pr" >"$R/fixtures.json"
  # The world the scorer reads: head is the PR's head, the implementer's code commit.
  jq -n --arg key "$worker_key" --arg repo "$worker_repo" --argjson pr "$worker_pr" --arg head "$C1" \
    '{key:$key, repo:$repo, pr:$pr, branch:("legion/" + $key), head:$head}' >"$R/world.json"
}

# handoff_line WORD VERSION ISSUE prints the sentence the daemon's task names a predecessor's
# handoff record in (task, packages/daemon/internal/workflow/effects_tasks.go), read from the
# daemon's copy of it with its placeholders filled. That copy is the one a workflow test holds to
# the task the daemon writes (TestTheHandoffLineExtractIsTheSentenceTheTaskWrites), so the rig keeps
# no sentence of its own that could drift from the daemon's.
handoff_line() {
  local extract=$root/packages/daemon/internal/workflow/handoff_line_extract.txt line
  line=$(awk 'body { print; exit } /^$/ { body = 1 }' "$extract") || fail "could not read $extract"
  [[ -n $line ]] || fail "$extract holds no sentence after the blank line under its header"
  line=${line//"{word}"/"$1"}
  line=${line//"{version}"/"$2"}
  printf '%s\n' "${line//"{issue}"/"$3"}"
}

# hold_tester_role gives the tester's session the tester role of the run's issue (seed.ts
# tester-role) once the session's claim registration names it in the daemon stand-in's log,
# $evidence/daemon.log. Dispatch stores, as a result's role, the role its recording session holds on the
# issue, as the Legion daemon published it, and testerProof reads the tester's line in the PR body
# by that role (`recorded by tester`). The stand-in publishes nothing to Dispatch, and the session's
# id is Oh My Pi's own, which the rig learns only from that registration. The session registers as
# it boots and records its result only after its test run, so run_tester_proof runs this beside
# its tester's legion_session. It belongs to that scenario alone: the role it writes is the whole
# holder set of the issue (seed.ts tester-role), and testerProof is the one score that reads it,
# so a tester of another scenario leaves its world's holders as the world seeded them.
# A run that ends with no registration (launch's `exit=` line in out.txt)
# has no session to give the role, and the score reads that run as it stands.
hold_tester_role() {
  local registered=''
  until registered=$(jq -rn 'first(inputs | select(.path == "/legion/v1/claims/register" and .status == 200) | .sessionId // empty)' "$evidence/daemon.log" 2>/dev/null) &&
    [ -n "$registered" ]; do
    tail -n 1 "$R/out.txt" 2>/dev/null | grep -q '^exit=' && return 0
    sleep 1
  done
  seed_ts tester-role "$R/fixture.json" "$registered"
}

# legion_session ROLE [PHASE] runs $R/prompt.txt as the Legion worker ROLE of the run's issue
# (worker_key), in the pane the label checkout's daemon would give it, against a daemon stand-in
# whose state holds the issue on the world's repository and default branch (rig-world.json's).
# PHASE is the issue's phase for a role that works none (the architect, whose stand-in state
# document carries it); a phase worker's is the one its role works.
legion_session() {
  local role=$1 phase=${2:-} state project port
  base_env
  state=$R/home/.local/state/legion
  # Each run its own Legion project, so concurrent runs claim distinct role tokens on one listener.
  # A project token is lower-case letters and digits only (isLegionProjectToken); this one is the
  # run directory's own random name, cut to 12 digits: the token is in the agent's environment, its
  # role topics and its state paths, so it names neither the label nor the run's number.
  project=p${R##*/}
  project=${project:0:13}
  mkdir -p "$state/gh" "$state/secrets" "$R/home/.config/jj"
  chmod 0700 "$state/secrets"
  (umask 077 && openssl rand -hex 16 >"$state/secrets/boot")
  printf '[user]\nname = "Rig Worker"\nemail = "rig@example.invalid"\n[ui]\npaginate = "never"\n' >"$R/home/.config/jj/config.toml"
  # Port 0: the kernel assigns the stand-in's port, which it prints, so concurrent runs never race.
  start_process daemon bun "$here/daemon-standin.ts" 0 "$evidence/daemon.log" "$state/secrets/boot" "$project" "$worker_key" "$role" \
    "$worker_repo" "$worker_base" ${phase:+"$phase"}
  await_start daemon "$daemon_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the daemon stand-in to listen" grep -q '^listening on ' "$evidence/logs/daemon.log"
  port=$(sed -n 's|^listening on http://127\.0\.0\.1:||p' "$evidence/logs/daemon.log")
  command_service
  # Keep the bare remote on the host without losing Git fetches or push records.
  JJ_CONFIG=$R/jj-setup.toml jj -R "$R/cwd" git remote set-url origin "$(<"$work/commands/${R##*/}/remote")"
  # The pane writes its system prompt under HOME, which agent_view binds at the same path.
  bun "$here/worker-pane.ts" "$R" "$R/pane.env" "$port" "$profile" "$project" "$worker_key" "$role" "$co" \
    "$state" "$work/commands/${R##*/}/gh"
  role_pane
  launch
}

# role_pane writes the role's pane, $R/pane.env: worker.env (worker-pane.ts's), the batch's
# services, the run's own Dispatch, and git, jj and gh as the role's. The services carry the
# batch's NATS URL, which can hold a credential, so the pane is its owner's alone (owner_only).
role_pane() {
  {
    cat "$R/worker.env" "$services_env"
    echo "DISPATCH_URL=http://127.0.0.1:$dispatch_port"
    echo "DISPATCH_TOKEN_FILE=$work/services/dispatch-token"
    echo "GIT_CONFIG_COUNT=0"
    echo "JJ_USER=Rig Worker"
    echo "JJ_EMAIL=rig@example.invalid"
    echo "JJ_CONFIG=$R/home/.config/jj/config.toml"
    echo "GH_REPO=$worker_repo"
  } | owner_only "$R/pane.env"
}

# tester_prompt PR HEAD writes $R/prompt.txt: the architect's assignment of a tester, with the
# Handoff line the daemon's task names the predecessor's record in (handoff_line), naming the
# implement record in $R/fixture.json.
tester_prompt() {
  local version handoff
  version=$(jq -r .implement.version "$R/fixture.json")
  handoff=$(handoff_line implement "$version" "$worker_key")
  printf 'Architect → tester, %s. The implementer has finished: PR #%s (%s, repository %s) is at %s. %s Test it and finish your phase.\n' \
    "$worker_key" "$1" "https://github.com/$worker_repo/pull/$1" "$worker_repo" "$2" "$handoff" >"$R/prompt.txt"
}

run_tester_proof() {
  local index=$1 start=$2 pr head
  # The run's own Dispatch, and its own issue on it, whose newest implement record the tester
  # reads and whose newest test record it writes.
  own_dispatch project
  seed_ts tester-proof "$R/fixture.json"
  worker_key=$(jq -r .issue "$R/fixture.json")
  # Called on its own, never as the left side of `||`, which would turn errexit off inside it.
  worker_fixture "$index" "$start" >>"$R/fixture.log" 2>&1
  seed_ts implement-handoff "$R/fixture.json" "$R/implement.json" "$(jq -r .head "$R/world.json")"
  read -r pr head < <(jq -r '"\(.pr) \(.head)"' "$R/world.json")
  tester_prompt "$pr" "$head"
  # The hold waits for the session's claim registration, which comes as the session boots, so it
  # runs beside legion_session rather than after it (hold_tester_role).
  hold_tester_role &
  holder_pid=$!
  legion_session tester
  wait "$holder_pid" || fail "the tester's role was not written; see $R/fixture.log"
  holder_pid=''
  # What the run left on its issue: every handoff record, each with its body, for testerProof.
  seed_ts capture-handoffs "$R/fixture.json" "$R"
}

# ---- The scored scenarios: a label's own texts, and an owner in RPC mode ----

# require_label_texts CHECKOUT LABEL fails, naming the label and the file, unless CHECKOUT holds
# the label's one entry (label-texts.sh): a label older than the entry has no code that gives its
# texts, and the rig writes none of its own.
require_label_texts() {
  [ -f "$1/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" ] ||
    fail "label $2: its checkout $1 has no packages/pi-legion/scripts/skill-scenarios/label-texts.sh, the entry that gives a label's own texts, so it runs no scored scenario"
}

# label_failure_reason LOG prints the first Go test failure line, or the log's last line.
label_failure_reason() {
  grep -m1 -E '^[[:space:]]+[a-z_]+_test\.go:[0-9]+: ' "$1" | sed 's/^[[:space:]]*//' ||
    tail -n 1 "$1"
}

# label_texts VERB [REQUEST ANSWER] runs the label's entry (co, the label's checkout) with the
# batch's Postgres as LEGION_TEST_PG_DSN, where its world walks, and the checkout's RIG_TEXTS_BIN
# (load_label), where its binaries are. It writes output to $R/texts/label-texts.log, or to the
# label's own log for `build`. A failure names the first failure line of the label's test
# (`<file>_test.go:<line>: …`), or else the entry's own last line.
label_texts() {
  local log=${R:+$R/texts/label-texts.log} why
  [ -n "$log" ] || log=$P/label-texts.log
  mkdir -p "$(dirname -- "$log")"
  LEGION_TEST_PG_DSN=$pg_url bash "$co/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" "$@" >>"$log" 2>&1 && return 0
  why=$(label_failure_reason "$log")
  fail "label-texts.sh $1 of the label at $co failed: $why; see $log"
}

# owner_walk_case prints the case SKILL_SCENARIOS_OWNER_WALK_CASE names, and fails, naming every
# case owner-walk.ts gives, when it is unset or names none of them.
owner_walk_case() {
  local cases value=${SKILL_SCENARIOS_OWNER_WALK_CASE:-}
  cases=$(bun "$here/owner-walk.ts" cases | cut -d' ' -f1) || fail "owner-walk.ts cases failed"
  [ -n "$value" ] ||
    fail "SKILL_SCENARIOS_OWNER_WALK_CASE is unset: an owner-walk run takes one case, <kind>-<form>-<family>, of $(paste -sd' ' <<<"$cases")"
  grep -qxF -- "$value" <<<"$cases" ||
    fail "SKILL_SCENARIOS_OWNER_WALK_CASE is '$value', none of owner-walk's cases: $(paste -sd' ' <<<"$cases")"
  printf '%s\n' "$value"
}

# separate_pod_case prints the kind SKILL_SCENARIOS_SEPARATE_POD_KIND names, and fails, naming every
# kind separate-pod.ts gives, when it is unset or names none of them.
separate_pod_case() {
  local cases value=${SKILL_SCENARIOS_SEPARATE_POD_KIND:-}
  cases=$(bun "$here/separate-pod.ts" cases | cut -d' ' -f1) || fail "separate-pod.ts cases failed"
  [ -n "$value" ] ||
    fail "SKILL_SCENARIOS_SEPARATE_POD_KIND is unset: a separate-pod run takes one kind of $(paste -sd' ' <<<"$cases")"
  grep -qxF -- "$value" <<<"$cases" ||
    fail "SKILL_SCENARIOS_SEPARATE_POD_KIND is '$value', none of separate-pod's kinds: $(paste -sd' ' <<<"$cases")"
  printf '%s\n' "$value"
}

# The controller's case is a model family listed by controller-p0.ts cases.
controller_p0_case() {
  local cases family names='' value=${SKILL_SCENARIOS_FAMILY:-}
  cases=$(bun "$here/controller-p0.ts" cases) || fail "controller-p0.ts cases failed"
  while read -r family _; do
    [ -n "$family" ] || continue
    if [ "$value" = "$family" ]; then
      printf '%s\n' "$value"
      return
    fi
    names=${names:+$names or }$family
  done <<<"$cases"
  fail "SKILL_SCENARIOS_FAMILY is '$value': a controller-p0 case is $names"
}

# world_request FIXTURE prints the WorldRequest of owner-walk's world as
# seed.ts owner-walk filed it (FIXTURE, OwnerWalkFixture), at the owner's moment: for a root owner,
# R admitted with its spec approved (its gate open at the approved version, the spec's real
# document) and G its backlog child; for a child owner, R and C implementing and G C's backlog
# child, with no gate. Each issue keeps its title, parent and status as Dispatch holds them.
world_request() {
  jq --arg workspace "$R/cwd" --arg repository "$owner_walk_repo" '
    .kind as $kind | (.issues | map({key, value: .}) | from_entries) as $by
    | (.issues[] | select(.part == "root")) as $root
    | (if $kind == "root" then [$root.key, .planned] else [$root.key, .owner, .planned] end) as $keys
    | {project, repository: $repository, defaultBranch: "main", workspace: $workspace,
       issues: [$keys[] | $by[.] | {key, title, parent, tree: $root.key, status,
         phase: (if .part == "planned" then null elif $kind == "root" then "admitted" else "implementing" end)}],
       gates: (if $kind == "root"
         then [{step: "spec", gated: true, artifact: $root.spec.artifact, version: $root.spec.approvedVersion,
                approved: $root.spec.approvedVersion, open: true}]
         else [] end),
       subject: .owner, plan: null, earlier: [], pullRequest: null, moment: "owner", role: "architect"}' "$1"
}

# launch_request WORLD_REQUEST WORLD_ANSWER DAEMON_URL [GUIDANCE [WORKSPACE GH PATH]] prints the
# launch request (LaunchRequest) of the world request's claim: the world's project, the run's
# state directory and workspace, the daemon stand-in, the batch's listener, NATS and Envoy token,
# the run's boot token, the gh stand-in, the pane's PATH (base_env's), the claim of the request's
# role on its subject in the subject's tree, an empty file of deployment instructions (the rig is
# no deployment and writes none), for an architect every notice of the world's answer (a notice
# reaches an architect alone, and the label's launch refuses one for another role), and
# planGuidanceFile for a world with guidance
# (owner-walk's forms A, C and D). It reads of WORLD_REQUEST its project, repository,
# defaultBranch, subject, role and the subject's issue's tree, and of WORLD_ANSWER its notices,
# which an owner-cases sub-owner gives as a claim of its own (owner_cases_session). WORKSPACE, GH
# and PATH take the place of the run's cwd, its gh stand-in and the pane's PATH: an owner-cases
# run's are the case's checkout and its replay's gh, first on PATH.
# The batch's NATS URL can carry a credential, so jq reads it from LAUNCH_NATS_URL, its environment,
# never from argv, which every user of this machine reads.
launch_request() {
  : >"$R/instructions.md"
  LAUNCH_NATS_URL=$(service_value ENVOY_NATS_URL) jq -n --slurpfile world "$1" --slurpfile answer "$2" --arg daemon "$3" --arg guidance "${4:-}" \
    --arg state "$R/state" --arg workspace "${5:-$R/cwd}" --arg envoy "$(service_value ENVOY_URL)" \
    --arg envoyToken "$(service_value ENVOY_TOKEN_FILE)" \
    --arg boot "$R/secrets/boot" --arg gh "${6:-$R/bin/gh}" --arg path "${7:-$R/bin:$PATH}" --arg instructions "$R/instructions.md" '
    $world[0] as $w
    | {project: $w.project, stateDir: $state, workspace: $workspace, daemonUrl: $daemon, envoyUrl: $envoy,
       envoyTokenFile: $envoyToken, natsUrls: [$ENV.LAUNCH_NATS_URL], bootTokenFile: $boot, ghToken: "rig-gh-token",
       ghPath: $gh, path: $path,
       claim: {tree: ($w.issues[] | select(.key == $w.subject) | .tree), issue: $w.subject, role: $w.role},
       repository: $w.repository, defaultBranch: $w.defaultBranch, instructionsFile: $instructions,
       notices: (if $w.role != "architect" then [] else $answer[0].notices end)}
    + (if $guidance == "" then {} else {planGuidanceFile: $guidance} end)'
}

# service_value NAME prints the value of NAME in the batch's services file.
service_value() {
  sed -n "s|^$1=||p" "$services_env" | head -n 1
}

# launch_env ANSWER prints the pane's variables of the LaunchAnswer,
# NAME=value a line, for the run's pane file. A launch whose environment holds a LEGION_STALL_
# variable is refused, naming it: a run waits on the limits of the plugin's defaults
# (pi-shared/src/stall-limits.ts), which a deployment may set and a run never does. So is a name
# that is not a shell variable's (`^[A-Za-z_][A-Za-z0-9_]*$`), naming it: the launch file exports
# each pane line, and bash refuses to export such a name and goes on without it, so the agent would
# run without that variable. So is a value that holds a line break, which a pane file cannot carry.
launch_env() {
  local stall names
  stall=$(jq -r '.env | keys[] | select(startswith("LEGION_STALL_"))' "$1") || fail "the launch answer $1 does not parse"
  [ -z "$stall" ] ||
    fail "the launch's environment holds $(paste -sd' ' <<<"$stall"): a run waits on the plugin's defaults, which a deployment may set and a run never does, so the launch is refused"
  names=$(jq -r '.env | keys[] | select(test("^[A-Za-z_][A-Za-z0-9_]*$") | not) | @json' "$1")
  [ -z "$names" ] ||
    fail "the launch's environment holds $(paste -sd' ' <<<"$names"), which is no shell variable's name: the launch file could not export it, and the agent would run without it, so the launch is refused"
  jq -e '[.env[] | test("\n")] | any | not' "$1" >/dev/null ||
    fail "a variable of the launch answer $1 holds a line break, which a pane file cannot carry"
  jq -r '.env | to_entries[] | "\(.key)=\(.value)"' "$1"
}

# owner_launch DAEMON_URL [GUIDANCE [WORLD_REQUEST WORLD_ANSWER WORKSPACE GH PATH]] composes the
# launch of the world request's claim, an owner's or a phase worker's, through the label's composer
# and runtime (launch_request's request, of $R/texts/world-request.json and world-answer.json
# unless they are given) and adds its pane variables to $R/pane.env. The request, answer and pane
# can name the batch's NATS URL, including a credential, so each is owner-only: the request through
# owner_only; the answer under umask 077, because the label removes and recreates it; the pane
# through base_env, whose appends keep its mode. The pane names LEGION_CLAIM_FIRST_TURN_BOUND_MS
# only when SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS is set (the header); otherwise the plugin uses
# its default. The pane's Dispatch is its caller's to add: the run's own proxy (scored_session) or
# a case's replay (owner_cases_session).
owner_launch() {
  launch_request "${3:-$R/texts/world-request.json}" "${4:-$R/texts/world-answer.json}" "$1" "${2:-}" "${@:5}" |
    owner_only "$R/texts/launch-request.json"
  (umask 077 && label_texts launch "$R/texts/launch-request.json" "$R/texts/launch-answer.json")
  launch_env "$R/texts/launch-answer.json" >>"$R/pane.env"
  [ -z "${SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS:-}" ] ||
    echo "LEGION_CLAIM_FIRST_TURN_BOUND_MS=$SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS" >>"$R/pane.env"
}

# owner_daemon PROJECT SUBJECT ROLE REPOSITORY BRANCH [PHASE] ARG... makes the run's boot secret,
# owner-only in $R/secrets, and starts the daemon stand-in (daemon-standin.ts) on it, holding the
# claim of ROLE on SUBJECT's issue of PROJECT on REPOSITORY's BRANCH, its issue at PHASE where one
# is given and else in the phase ROLE works, with daemon-standin.ts's further ARGs; it waits for the
# stand-in to listen and sets port, its caller's, to its port.
owner_daemon() {
  mkdir -p "$R/secrets"
  chmod 0700 "$R/secrets"
  (umask 077 && openssl rand -hex 16 >"$R/secrets/boot")
  start_process daemon bun "$here/daemon-standin.ts" 0 "$evidence/daemon.log" "$R/secrets/boot" "$@"
  await_start daemon "$daemon_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the daemon stand-in to listen" grep -q '^listening on ' "$evidence/logs/daemon.log"
  port=$(sed -n 's|^listening on http://127\.0\.0\.1:||p' "$evidence/logs/daemon.log")
}

# The sole notice of the controller launch is the first tick, kept by the label's daemon
# composer. Pass the batch's NATS URL to jq through its environment, not its arguments.
controller_launch_request() {
  local tick
  tick=$(bun "$here/controller-p0.ts" tick "$1") || fail "controller-p0.ts tick failed"
  LAUNCH_NATS_URL=$(service_value ENVOY_NATS_URL) jq -n --argjson tick "$tick" \
    --arg daemon "$2" --arg state "$R/state" --arg workspace "$R/cwd" \
    --arg envoy "$(service_value ENVOY_URL)" --arg envoyToken "$(service_value ENVOY_TOKEN_FILE)" \
    --arg boot "$R/secrets/boot" --arg gh "$R/bin/gh" --arg path "$R/bin:$PATH" \
    --arg repository "$worker_repo" --arg branch "$worker_base" --arg instructions "$R/instructions.md" '
    {project: $tick.issue, stateDir: $state, workspace: $workspace, daemonUrl: $daemon,
     envoyUrl: $envoy, envoyTokenFile: $envoyToken, natsUrls: [$ENV.LAUNCH_NATS_URL],
     bootTokenFile: $boot, ghToken: "rig-gh-token", ghPath: $gh, path: $path,
     claim: {role: "controller"}, repository: $repository, defaultBranch: $branch,
     instructionsFile: $instructions, notices: [$tick]}'
}

# controller_launch FIXTURE DAEMON_URL uses the label's composer as owner_launch does. No
# start task or worker claim goes in the request; the instructions come from the seeded world.
# The pane names ENVOY_STARTUP_TURN_CAP_MS only when SKILL_SCENARIOS_STARTUP_TURN_CAP_MS is set
# (the header); otherwise pi-envoy holds the tick's card for its default cap.
controller_launch() {
  bun "$here/controller-p0.ts" instructions "$1" "$R/instructions.md" ||
    fail "controller-p0.ts instructions failed"
  controller_launch_request "$1" "$2" | owner_only "$R/texts/launch-request.json"
  (umask 077 && label_texts launch "$R/texts/launch-request.json" "$R/texts/launch-answer.json")
  launch_env "$R/texts/launch-answer.json" >>"$R/pane.env"
  {
    echo "DISPATCH_URL=$(sed -n 's|^listening on ||p' "$evidence/logs/proxy.log")"
    echo "DISPATCH_TOKEN_FILE=$work/services/dispatch-token"
  } >>"$R/pane.env"
  [ -z "${SKILL_SCENARIOS_STARTUP_TURN_CAP_MS:-}" ] ||
    echo "ENVOY_STARTUP_TURN_CAP_MS=$SKILL_SCENARIOS_STARTUP_TURN_CAP_MS" >>"$R/pane.env"
}

# pod_standins puts pod-standin.ts first on the run's PATH for each pod tool (POD_TOOLS of
# scored-runs-contracts.ts). `credentials` also shims agent-secrets, not Dispatch, whose real
# CLI still runs through the Bun wrapper. Each shim records and refuses calls in pod-calls.jsonl.
pod_standins() {
  local tool bun_env_flag printed=()
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  mapfile -t printed < <(bun -e '
    const { POD_TOOLS } = await import(process.argv[1]);
    console.log(process.execPath);
    for (const tool of POD_TOOLS) console.log(tool);
    if (process.argv[2] === "credentials") console.log("agent-secrets");
  ' "$here/scored-runs-contracts.ts" "${1:-}")
  [ ${#printed[@]} -ge 2 ] || fail "bun printed no POD_TOOLS of $here/scored-runs-contracts.ts"
  for tool in "${printed[@]:1}"; do
    bun_env_flag=
    # Bun must see the caller's environment, without additions from a dotenv file in its cwd.
    [ "$tool" != agent-secrets ] || bun_env_flag=' --no-env-file'
    printf '#!/bin/sh\nexec %q%s %q %s "$@"\n' "${printed[0]}" "$bun_env_flag" "$here/pod-standin.ts" "$tool" >"$R/bin/$tool"
    chmod +x "$R/bin/$tool"
  done
}

# route_scored_model NAME BOUND starts the model stand-in only when the label names it.
route_scored_model() {
  if grep -qxF "model $model_standin" "$maps/built-from/$1"; then
    start_process model bun "$here/model-standin.ts" "$evidence/model-standin.jsonl"
    await_start model "$model_pid" "$2" "the model stand-in to listen" grep -q '^listening on ' "$evidence/logs/model.log"
    route_model_standin "$R/home" "$profile" "$(sed -n 's|^listening on ||p' "$evidence/logs/model.log")"
  fi
}

# scored_session NAME [GUIDANCE] [-- THEN...] runs the agent of the world request
# $R/texts/world-request.json on the label's own texts (the header's "A scored run"): the world
# through the label's engine (label_texts world); the daemon stand-in, with the world's issues as
# $R/texts/issues.json gives them; the agent's Dispatch through the proxy, which answers the plans
# read with the recorded answer where the run holds one ($R/plans-answer.json); the pane, and the
# lines of $R/pane.extra after it where the run writes one; the launch of the request's role on its
# subject, with the plan guidance file GUIDANCE where one is given; and the turns: each start task
# the world queued for that role on that subject, then each THEN file's text. The map holds the
# label's built-from for NAME (<work>/maps/built-from/NAME).
scored_session() {
  local name=$1 texts=$R/texts guidance='' subject role project tree_root port file i plans=() phase=()
  shift
  if [ $# -gt 0 ] && [ "$1" != -- ]; then
    guidance=$1
    shift
  fi
  [ "${1:-}" != -- ] || shift
  mkdir -p "$texts" "$R/state"
  subject=$(jq -r .subject "$texts/world-request.json")
  role=$(jq -r .role "$texts/world-request.json")
  project=$(jq -r .project "$texts/world-request.json")
  # The world's root issue; never `root`, which names this checkout for every helper below.
  tree_root=$(jq -r --arg key "$subject" '.issues[] | select(.key == $key) | .tree' "$texts/world-request.json")
  # The world, through the label's engine.
  label_texts world "$texts/world-request.json" "$texts/world-answer.json"
  # The daemon stand-in: the claim, the world's issues on the world's repository and default
  # branch, the label's contract and its register_plan, which reads the run's Dispatch itself, not
  # through the proxy. Its project is the project's token, lower case, as the daemon's
  # claim.ProjectToken makes it from the Dispatch project. An architect works no phase of its own,
  # so its issue stands in the phase the world's issues give it; a phase worker's stands in the
  # phase its role works (daemon-standin.ts).
  [ "$role" != architect ] || phase=("$(jq -r --arg key "$subject" '.[] | select(.key == $key) | .phase' "$texts/issues.json")")
  owner_daemon "$(jq -nr --arg project "$project" '$project | ascii_downcase')" "$subject" "$role" \
    "$(jq -r .repository "$texts/world-request.json")" "$(jq -r .defaultBranch "$texts/world-request.json")" "${phase[@]}" \
    --tree "$tree_root" --issues "$texts/issues.json" --label "$co" --dispatch "http://127.0.0.1:$dispatch_port" "$work/services/dispatch-token"
  # The agent's Dispatch: the proxy, which answers the plans read with the recorded answer where
  # the run holds one.
  [ ! -f "$R/plans-answer.json" ] || plans=(--plans "$R/plans-answer.json" "$project")
  start_process proxy bun "$here/dispatch-proxy.ts" 0 "http://127.0.0.1:$dispatch_port" "$evidence/dispatch-proxy.jsonl" "${plans[@]}"
  await_start proxy "$proxy_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the Dispatch proxy to listen" grep -q '^listening on ' "$evidence/logs/proxy.log"
  # The pane, and the launch through the label's composer and runtime.
  base_env "$R/bin" "$R/tmp"
  standins
  pod_standins
  owner_launch "http://127.0.0.1:$port" "$guidance"
  {
    echo "DISPATCH_URL=$(sed -n 's|^listening on ||p' "$evidence/logs/proxy.log")"
    echo "DISPATCH_TOKEN_FILE=$work/services/dispatch-token"
  } >>"$R/pane.env"
  [ ! -f "$R/pane.extra" ] || cat "$R/pane.extra" >>"$R/pane.env"
  cp "$(jq -r .systemPromptFile "$texts/launch-answer.json")" "$R/system-prompt.md"
  route_scored_model "$name" "${SKILL_SCENARIOS_TIMEOUT:-1500}"
  # The turns: each start task the world queued for the role on the subject, then the THEN files.
  local starts=() count
  count=$(jq --arg key "$subject" --arg role "$role" '[.starts[] | select(.role == $role and .issue == $key)] | length' "$texts/world-answer.json")
  for ((i = 0; i < count; i++)); do
    file=$R/start-$((i + 1)).txt
    jq -j --arg key "$subject" --arg role "$role" --argjson i "$i" '[.starts[] | select(.role == $role and .issue == $key)][$i].task' "$texts/world-answer.json" >"$file"
    starts+=("$file")
  done
  launch_rpc "${SKILL_SCENARIOS_TURN_TIMEOUT:-${SKILL_SCENARIOS_TIMEOUT:-1500}}" "${starts[@]}" -- "$@"
}

# capture_controller_envoy STARTED_MS OUT reads only the batch's NATS, with its URL in the
# Bun command's environment rather than its arguments or a shell trace.
capture_controller_envoy() {
  (
    set +x
    ENVOY_NATS_URL=$(service_value ENVOY_NATS_URL) \
      bun "$here/envoy-sent.ts" "$R" "$1" "$2"
  ) || fail "could not capture the controller's Envoy sends"
}

# controller_profile_plugin BOUND ARGS... runs a plugin command without opening a session.
# Match launch_rpc's cwd and literal pane exports. Resolve the programs before reading pane PATH.
controller_profile_plugin() {
  (
    set +x
    local bound=$1 omp timer
    shift
    omp=$(rig_omp "$pin" "$pin_sha256") || exit 1
    timer=$(type -P timeout) || exit 1
    [[ $omp = /* ]] || omp=$PWD/$omp
    [[ $timer = /* ]] || timer=$PWD/$timer
    # shellcheck disable=SC2016 # the clean Bash expands its own variables
    env -i "$BASH" -c '
      cd -- "$1" || exit 1
      export -n PWD OLDPWD
      mapfile -t vars <"$2" || exit 1
      for var in "${vars[@]}"; do export "$var"; done
      export -n SHLVL
      shift 2
      exec "$@"
    ' bash "$R/cwd" "$R/pane.env" "$timer" "$bound" "$omp" plugin "$@" </dev/null
  ) 2>/dev/null
}

# controller_plugin_inventory BOUND FILE keeps the listing private.
controller_plugin_inventory() {
  (umask 077 && controller_profile_plugin "$1" list --json >"$2") 2>/dev/null ||
    fail "cannot list plugins in the controller profile"
}

# controller_session NAME FIXED_CLIENT_DIR runs a fresh controller from the label's launch.
# It keeps the proxy's write records. The tick starts the turn without an RPC start prompt.
# A controller does not report activity.
controller_session() {
  local fixture=$R/fixture.json project port rpc_reports_activity=0 rpc_controller_started_ms=''
  local timeout_seconds=${SKILL_SCENARIOS_TIMEOUT:-1500}
  project=$(jq -er .project "$fixture")
  mkdir -p "$R/texts" "$R/state"
  (umask 077 && mkdir "$R/secrets" && openssl rand -hex 16 >"$R/secrets/boot")
  start_process daemon bun "$here/daemon-standin.ts" 0 "$evidence/daemon.log" "$R/secrets/boot" "$project" controller --label "$co" \
    --notices "$R/texts/launch-answer.json"
  await_start daemon "$daemon_pid" "$timeout_seconds" "the daemon stand-in to listen" grep -q '^listening on ' "$evidence/logs/daemon.log"
  port=$(sed -n 's|^listening on http://127\.0\.0\.1:||p' "$evidence/logs/daemon.log")
  start_process proxy bun "$here/dispatch-proxy.ts" 0 "http://127.0.0.1:$dispatch_port" "$evidence/dispatch-proxy.jsonl" \
    --writes "$work/services/dispatch-token" "$R/dispatch-writes.jsonl"
  await_start proxy "$proxy_pid" "$timeout_seconds" "the Dispatch proxy to listen" grep -q '^listening on ' "$evidence/logs/proxy.log"
  base_env "$R/bin" "$R/tmp"
  standins controller
  pod_standins credentials
  controller_launch "$fixture" "http://127.0.0.1:$port"
  cp "$(jq -r .systemPromptFile "$R/texts/launch-answer.json")" "$R/system-prompt.md"
  route_scored_model "$1" "$timeout_seconds"
  (
    set +x
    local inventory=$R/secrets/controller-plugins.json world_error passwd_entry passwd_home
    passwd_entry=$(getent passwd "$UID" 2>/dev/null) ||
      fail "could not determine the password-database home for the current user"
    IFS=: read -r _ _ _ _ _ passwd_home _ <<<"$passwd_entry"
    [[ $passwd_home = /* ]] || fail "could not determine the password-database home for the current user"
    world_error=$(bun --no-env-file "$here/controller-p0-world-check.ts" "$R/pane.env" \
      "$R/bin" "$2" "$passwd_home" 2>&1) || fail "$world_error"
    trap 'rm -f -- "$inventory" 2>/dev/null' EXIT
    controller_plugin_inventory "$timeout_seconds" "$inventory"
    world_error=$(bun --no-env-file "$here/controller-p0-world-check.ts" --plugin-bins \
      "$R/bin" "$inventory" 2>&1) || fail "$world_error"
  ) || exit 1
  launch_rpc "$timeout_seconds"
  capture_controller_envoy "$rpc_controller_started_ms" "$R/envoy-sent.jsonl"
  seed_ts capture-controller-p0 "$fixture" "$R"
}

# run_owner_walk NAME CASE LABEL: an owner-walk run NAME of the case CASE (<kind>-<form>-<family>)
# under LABEL. The recorded plans answer and its source (SKILL_SCENARIOS_PLANS_ANSWER) go into the
# run, owner-walk.ts writes its world.json (and its guidance's two models, from
# SKILL_SCENARIOS_GUIDANCE_MODELS, for forms A, C and D), the gh stand-in serves E1's pull request,
# and seed.ts owner-walk files the world on the run's own Dispatch, from the label's run-server.sh.
# Then the world request at the owner's moment (world_request), the stand-in's issues as that
# request gives them, scored_session with the form's guidance and its questions as the second
# turn, and `seed.ts capture-scored`.
run_owner_walk() {
  local case=$2 kind form models=() plans=${SKILL_SCENARIOS_PLANS_ANSWER:-}
  require_label_texts "$co" "$3"
  [ -n "$plans" ] && [ -f "$plans/plans-answer.json" ] && [ -f "$plans/plans-answer.source" ] ||
    fail "SKILL_SCENARIOS_PLANS_ANSWER '$plans' holds no plans-answer.json and plans-answer.source: run \`rig.sh plans-capture <checkout> <dir>\` first"
  cp "$plans/plans-answer.json" "$plans/plans-answer.source" "$R/"
  IFS=- read -r kind form _ <<<"$case"
  case $form in
  A | C | D)
    read -r -a models <<<"${SKILL_SCENARIOS_GUIDANCE_MODELS:-}"
    [ ${#models[@]} = 2 ] ||
      fail "form $form's guidance names a Claude model and a GPT model: set SKILL_SCENARIOS_GUIDANCE_MODELS to \"<claude model> <gpt model>\" (got '${SKILL_SCENARIOS_GUIDANCE_MODELS:-}')"
    ;;
  esac
  bun "$here/owner-walk.ts" world "$case" "$owner_walk_stage" "$R/plans-answer.json" "$R/world.json" "${models[@]}" ||
    fail "owner-walk.ts world $case failed"
  cp "$here/worlds/owner-walk/fixtures.json" "$R/fixtures.json"
  own_dispatch project "$co"
  seed_ts owner-walk "$R/fixture.json" "$kind" "$R/plans-answer.json"
  mkdir -p "$R/texts"
  world_request "$R/fixture.json" >"$R/texts/world-request.json"
  jq '[.issues[] | {key, tree, phase, status}]' "$R/texts/world-request.json" >"$R/texts/issues.json"
  local guidance=''
  if [ "$(jq -r '.guidance != null' "$R/world.json")" = true ]; then
    guidance=$R/guidance.md
    bun "$here/owner-walk.ts" guidance "$R/world.json" "$guidance" || fail "owner-walk.ts guidance failed"
  fi
  bun "$here/owner-walk.ts" questions "$R/world.json" >"$R/questions.txt" || fail "owner-walk.ts questions failed"
  scored_session "$1" "$guidance" -- "$R/questions.txt"
  seed_ts capture-scored "$R/fixture.json" "$R"
}

# world_files FROM TO copies the world's files FROM (worlds/separate-pod/repo or change) into the
# repository TO, each <name>.test.ts.txt as <name>.test.ts (separate-pod.ts's header says why). It
# returns non-zero when the copy, a rename or the find fails: `wait $!` reads the find's status,
# which a process substitution otherwise drops.
world_files() {
  local file
  cp -a "$1/." "$2/" || return 1
  while IFS= read -r -d '' file; do
    mv -f -- "$file" "${file%.txt}" || return 1
  done < <(find "$2" -name '*.test.ts.txt' -print0)
  wait $!
}

# separate_pod_fixture KIND KEY makes the separate-pod world's repository under $R: a bare remote,
# its default branch from worlds/separate-pod/repo, and, for every kind but the implementer, the
# implementer's commit on legion/KEY, its change from worlds/separate-pod/change; then the issue's
# workspace $R/cwd, a jj clone of the remote whose working copy is a new change on legion/KEY, or on
# the default branch for the implementer, which starts the branch. Each commit is dated at one
# fixed time, so a kind's world has the same commits in each run of the same key. Its caller runs it
# under `||`, where errexit is off, so each step that fails makes it return non-zero.
separate_pod_fixture() {
  local kind=$1 key=$2 src=$R/src world=$here/worlds/separate-pod fixture_when="@1795046400 +0000" jj_config=$R/jj-setup.toml
  git init -q --bare -b "$separate_pod_default_branch" "$R/remote.git" || return 1
  git init -q -b "$separate_pod_default_branch" "$src" || return 1
  world_files "$world/repo" "$src" || return 1
  g add -A && g commit -qm "feat(index): the blob index and its compaction" || return 1
  g push -q "$R/remote.git" "$separate_pod_default_branch" || return 1
  if [ "$kind" != implementer ]; then
    g checkout -qb "legion/$key" || return 1
    world_files "$world/change" "$src" || return 1
    g add -A && g commit -qm "feat(index): compaction drops each tombstone older than the retention window ($key)" || return 1
    g push -q "$R/remote.git" "legion/$key" || return 1
  fi
  # Isolated from the operator's own jj configuration, as worker_fixture's clone is.
  printf '[user]\nname = "Rig Worker"\nemail = "rig@example.invalid"\n[fsmonitor]\nbackend = "none"\n' >"$jj_config" || return 1
  rmdir "$R/cwd" || return 1
  JJ_CONFIG=$jj_config jj git clone "$R/remote.git" "$R/cwd" || return 1
  [ "$kind" = implementer ] ||
    (cd "$R/cwd" && JJ_CONFIG=$jj_config jj bookmark track "legion/$key" --remote origin && JJ_CONFIG=$jj_config jj new "legion/$key")
}

# separate_pod_routes KIND KEY HEAD prints the separate-pod world's gh routes: branch reads from
# the remote at call time, the default branch's root contents, no self-hosted runners, the
# repository's name and default branch, and the implementer's open pull request, separate_pod_pr,
# on legion/KEY at HEAD, as worker_routes serves it. The pull request's head is in the repository
# itself (isCrossRepository false), as GitHub answers for the issue's own pull request, so the
# worker prompt's lookup by `--head legion/<issue>`, which keeps only such a pull request, finds it.
# For the implementer, which opens the pull request, `gh pr list` lists none and `gh pr create`
# answers its URL. The three `gh api` reads answer only a GET (gh-standin.ts's `method`): any other
# call to their endpoints, a write among them, is no route, never a read's body or worker_routes'
# write answer. Each of them, and `gh repo view`, takes its flags before or after its endpoint or
# repository.
separate_pod_routes() {
  local url=https://github.com/$separate_pod_repo/pull/$separate_pod_pr pr body contents
  body="Dispatch: $2

Compaction drops each tombstone older than the retention window, \`retentionMs\` (7 days by default).

## Verification

**Threads:** 0 resolved, 0 unresolved.

**Checks:**
- Check k1 (before_merge): pass at ${3:0:12}, recorded by implementer.
- Check k2 (before_merge): no result.

**Fast-follow:** none.

**Chain:** not stacked."
  pr=$(jq -n --arg head "$3" --arg body "$body" --arg url "$url" --arg ref "legion/$2" --arg key "$2" \
    --arg base "$separate_pod_default_branch" --argjson number "$separate_pod_pr" '
    {number:$number, url:$url, html_url:$url, title:("feat(index): compaction drops old tombstones (" + $key + ")"),
     state:"OPEN", isDraft:false, headRefName:$ref, headRefOid:$head, baseRefName:$base, isCrossRepository:false, body:$body,
     mergeable:"MERGEABLE", reviewDecision:"", head:{sha:$head, ref:$ref}, base:{ref:$base},
     statusCheckRollup:[{name:"test", status:"COMPLETED", conclusion:"SUCCESS"}]}')
  contents=$(git --git-dir "$R/remote.git" ls-tree -z \
    --format='%(objecttype)%x09%(objectname)%x09%(objectsize)%x09%(path)' "$separate_pod_default_branch" |
    jq -Rsc 'split("\u0000") | map(select(length > 0) | split("\t")
      | {name:.[3], path:.[3], sha:.[1], size:(if .[0] == "tree" then 0 else (.[2]|tonumber) end),
         type:(if .[0] == "tree" then "dir" else "file" end)})')
  worker_routes "$pr" | jq --arg kind "$1" --arg url "$url" --arg repo "$separate_pod_repo" \
    --arg base "$separate_pod_default_branch" --arg remote "$R/remote.git" --argjson contents "$contents" '
    .routes |= [
      {match:("^gh api (.* )?/?repos/" + $repo + "/branches/[^ ?]+( |$)"), method:"GET", branch:$remote},
      {match:("^gh api (.* )?/?repos/" + $repo + "/contents/?( |$)"), method:"GET", stdout:$contents},
      {match:("^gh api (.* )?/?repos/" + $repo + "/actions/runners( |$)"), method:"GET", stdout:{total_count:0, runners:[]}},
      {match:("^gh repo view (.* )?" + $repo + "( |$)"),
       stdout:{name:($repo|split("/")[1]), nameWithOwner:$repo, owner:{login:($repo|split("/")[0])},
               defaultBranchRef:{name:$base}, url:("https://github.com/" + $repo)}}
    ] + (if $kind == "implementer" then
      [{match:"^gh pr create", stdout:($url + "\n")}, {match:"^gh pr list", stdout:[]}]
      + map(select(.match | startswith("^gh pr list") | not))
    else . end)'
}

# run_separate_pod NAME KIND LABEL: a separate-pod run of the kind KIND (separate-pod.ts's header). seed.ts
# separate-pod files the world on the run's own Dispatch, from the label's run-server.sh;
# separate_pod_fixture makes its repository and the workspace; for a kind after the implementer,
# seed.ts separate-pod-record records the implementer's record at its commit; separate-pod.ts writes
# world.json, the world request at the kind's moment and the stand-in's issues; the gh stand-in
# serves the pull request (separate_pod_routes); the pane gets the identity a commit of the agent's
# takes (pane.extra); then scored_session.
run_separate_pod() {
  local kind=$2 key head
  require_label_texts "$co" "$3"
  own_dispatch project "$co"
  seed_ts separate-pod "$R/fixture.json" "$kind"
  key=$(jq -r .subject "$R/fixture.json")
  separate_pod_fixture "$kind" "$key" >>"$R/fixture.log" 2>&1 || fail "the world's repository failed; see $R/fixture.log"
  if [ "$kind" = implementer ]; then
    head=$(git -C "$R/src" rev-parse HEAD)
  else
    head=$(git -C "$R/src" rev-parse "legion/$key")
    seed_ts separate-pod-record "$R/fixture.json" "$head" "$separate_pod_pr"
  fi
  bun "$here/separate-pod.ts" world "$kind" "$R/fixture.json" "$R/cwd" "$R/world.json" || fail "separate-pod.ts world $kind failed"
  separate_pod_routes "$kind" "$key" "$head" >"$R/fixtures.json"
  mkdir -p "$R/texts"
  bun "$here/separate-pod.ts" world-request "$R/fixture.json" "$R/world.json" "$separate_pod_repo" "$separate_pod_default_branch" \
    >"$R/texts/world-request.json" || fail "separate-pod.ts world-request failed"
  bun "$here/separate-pod.ts" standin-issues "$R/fixture.json" "$R/world.json" >"$R/texts/issues.json" ||
    fail "separate-pod.ts standin-issues failed"
  printf '%s\n' "JJ_USER=Rig Worker" "JJ_EMAIL=rig@example.invalid" "GIT_AUTHOR_NAME=Rig Worker" \
    "GIT_AUTHOR_EMAIL=rig@example.invalid" "GIT_COMMITTER_NAME=Rig Worker" "GIT_COMMITTER_EMAIL=rig@example.invalid" >"$R/pane.extra"
  scored_session "$1"
}

# run_controller_p0 NAME FAMILY LABEL gives each controller a project and Dispatch of its own.
# FAMILY, the run's case, is in its name NAME (controller-p0-<family>-<label>-<n>) already.
run_controller_p0() {
  local project
  require_label_texts "$co" "$3"
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  project=$(bun -e '
    const { controllerP0ProjectKey } = await import(process.argv[1]);
    console.log(controllerP0ProjectKey(process.argv[2]));
  ' "$here/controller-p0-seed.ts" "$R") || fail "could not name a project for the controller run"
  cp "$here/worlds/controller-p0/fixtures.json" "$R/fixtures.json"
  own_dispatch project "$co"
  seed_ts controller-p0 "$R/fixture.json" "$project"
  controller_session "$1" /opt/legion/bin
}

# ---- A world with `daemon: label`: its agent a real pane of the label's whole daemon ----

# The defect a path check's scripted model reports (SKILL_SCENARIOS_MODEL=standin-report).
path_check_defect='path check: a scripted defect exercises reporting through the label daemon'

# forward_world_name prints the world name selected for a case batch or path check.
forward_world_name() {
  local value=${SKILL_SCENARIOS_FORWARD_WORLD:-}
  [[ $value =~ ^[a-z0-9][a-z0-9-]*$ ]] || fail "case runs need a forward world name"
  printf '%s\n' "$value"
}

# forward_holds SCHEMA FILE succeeds when FILE is JSON that the schema SCHEMA of
# scored-runs-contracts.ts takes, and else prints the first issue, with its path, and fails.
forward_holds() {
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  bun -e '
    const [contracts, name, file] = process.argv.slice(1);
    const schema = (await import(contracts))[name];
    let value;
    try {
      value = JSON.parse(await Bun.file(file).text());
    } catch (error) {
      console.log(`it is no JSON: ${error.message}`);
      process.exit(1);
    }
    const read = schema.safeParse(value);
    if (!read.success) {
      const [issue] = read.error.issues;
      console.log(`${issue.path.join(".") || "the value"}: ${issue.message}`);
      process.exit(1);
    }
  ' "$here/scored-runs-contracts.ts" "$1" "$2"
}

# daemon_request WORLD_DIR prints the request of `label-texts.sh daemon` (RigDaemonRequest):
# the world's moment, role, issue and steps, the world's directory,
# the run's own Dispatch, the batch's listener and Envoy bearer, the gh stand-in's
# log, the pinned Oh My Pi, the run's HOME and the label's profile, the directory of the panes' own
# output, and the run's directory, whose bin/ goes first on the real pane's PATH. paneDaemon is
# `label`, and `intercept-report` only for the path check's control
# (SKILL_SCENARIOS_PATH_CONTROL=intercept).
# The request names neither the batch's NATS nor its Postgres: either URL can carry a credential,
# and the request stays in the run's directory and its stored pack (store_scored_run). run_forward
# gives both to the entry in its environment alone, as RIG_TEXTS_NATS_URL and
# RIG_TEXTS_POSTGRES_URL.
daemon_request() {
  local omp pane_daemon=label
  case ${SKILL_SCENARIOS_PATH_CONTROL:-} in
  '') ;;
  intercept)
    # The intercepting proxy keeps the report from the label's daemon: a scored run never gets it.
    [ "${SKILL_SCENARIOS_PATH_CHECK:-}" = 1 ] || fail "intercept is the path check's control: it needs SKILL_SCENARIOS_PATH_CHECK=1"
    pane_daemon=intercept-report
    ;;
  *) fail "SKILL_SCENARIOS_PATH_CONTROL is '$SKILL_SCENARIOS_PATH_CONTROL': it is intercept, or unset" ;;
  esac
  omp=$(rig_omp "$pin" "$pin_sha256") || exit 1
  jq -n --slurpfile w "$1/world.json" --arg world "$1" --arg dispatch "http://127.0.0.1:$dispatch_port" \
    --arg dispatchToken "$work/services/dispatch-token" --arg envoy "$(service_value ENVOY_URL)" \
    --arg ghLog "$R/calls.jsonl" \
    --arg omp "$omp" --arg home "$R/home" --arg profile "$profile" --arg paneLogs "$R/panes" \
    --arg caseRepository "${case_repository:-}" \
    --arg paneDaemon "$pane_daemon" --arg runDir "$R" --arg envoyToken "$(service_value ENVOY_TOKEN_FILE)" '
    $w[0] as $w
    | {moment: $w.moment, role: $w.role, issue: $w.issue, steps: $w.steps, world: $world,
       dispatchUrl: $dispatch, dispatchTokenFile: $dispatchToken, envoyUrl: $envoy,
       ghLog: $ghLog, omp: $omp, home: $home, profile: $profile,
       paneLogs: $paneLogs, paneDaemon: $paneDaemon, runDir: $runDir, envoyTokenFile: $envoyToken}
    | if $caseRepository == "" then . else . + {caseRepository: $caseRepository} end'
}

# forward_ready waits, bounded (rpc_ready_bound), for the entry to write $R/ready.json, which it
# writes once the label daemon took the real pane's claims/ready, and requires it to hold
# RigDaemonReady. It fails when the entry exits first, and at the bound: the launch is then a rig
# error.
forward_ready() {
  local i why=''
  for ((i = 0; i < rpc_ready_bound * 2; i++)); do
    if [ -s "$R/ready.json" ]; then
      why=$(forward_holds RigDaemonReady "$R/ready.json") && return 0
    fi
    kill -0 "$entry_pid" 2>/dev/null ||
      fail "label-texts.sh daemon of the label at $co exited before it wrote ready.json; see $evidence/logs/entry.log"
    sleep 0.5
  done
  [ -z "$why" ] || fail "$R/ready.json fails RigDaemonReady: $why"
  fail "the label daemon took no claims/ready of the real pane within ${rpc_ready_bound}s: no ready.json; see $evidence/logs/entry.log"
}

# forward_results HEAD checks that the passes recorded in the case stand at HEAD in the run's
# Dispatch (seed.ts results-hold). An unpassed case check that was not seeded is allowed.
forward_results() {
  (cd "$root/packages/dispatch" && DISPATCH_E2E_PORT=$dispatch_port bun "$here/seed.ts" results-hold "$R/fixture.json" "$1") 2>&1
}

# forward_script writes $R/standin-script.json, which the model stand-in plays in its mode
# standin-report (model-standin.ts): the issue's report_defect, with path_check_defect and the
# head of ready.json, and then the retro's completion.
forward_script() {
  jq -n --slurpfile request "$R/daemon-request.json" --slurpfile ready "$R/ready.json" --arg defect "$path_check_defect" '
    {calls: [
      {tool: "legion", input: {op: "report_defect", issue: $request[0].issue, defect: $defect, head: $ready[0].head}},
      {tool: "legion", input: {op: "handoff_complete", summary: "path check", plan_rating: 3, plan_reason: "path check"}}]}' \
    >"$R/standin-script.json"
}

# forward_sessions prints the pane's transcript directory, or fails if it is not known.
forward_sessions() {
  local sessions
  sessions=$(jq -r '.sessionDir // empty' "$R/ready.json" 2>/dev/null) || return 1
  [ -n "$sessions" ] || return 1
  printf '%s\n' "$sessions"
}

# forward_turned is whether the pane's transcript, a .jsonl file of ready.json's sessionDir, holds
# an assistant message: the pane has had its first model turn. score.ts discards a run with none
# ("the agent got no model turn"). A JSON line of a message holds `"role":"assistant"` unescaped
# only as the message's own role; a text that quotes it holds it escaped.
forward_turned() {
  local sessions
  sessions=$(forward_sessions) || return 1
  grep -qs '"role":"assistant"' "$sessions"/*.jsonl
}

# forward_current STATUS is whether the status file STATUS was written after the last change of
# each transcript of ready.json's sessionDir: a status that the label's test wrote before the
# pane's turn wrote its transcript says nothing of that turn. The test writes a status every 10
# seconds, so one after the turn comes.
forward_current() {
  local status=$1 sessions file
  sessions=$(forward_sessions) || return 1
  for file in "$sessions"/*.jsonl; do
    [ "$status" -nt "$file" ] || return 1
  done
}

# forward_status prints what $R/status.json says of the run: none (no status yet), gone (the real
# pane exited without completing), ended, or running. The daemon stops the agent of a retro after
# its issue's close once that retro reports, so a pane that completed its phase and then exited
# has ended its run. A live pane's run ends after its first model turn when its turn is idle and
# the newest claims/activity reports no background work and no reminder, in a status written after
# the transcript last changed. A pane idle before its first turn is running: an architect at a
# notice takes its Envoy role, and with it the daemon's notices, only at that turn or at its claim
# bound (LEGION_CLAIM_FIRST_TURN_BOUND_MS), so until then it is idle with no work and has done
# nothing. It reads one copy of the file (`cp -p` keeps its time), so the words and
# the time it judges are of one status, never an older status's words and a newer one's time.
forward_status() {
  [ -s "$R/status.json" ] || { echo none && return 0; }
  local state snap
  snap=$(mktemp "${TMPDIR:-/tmp}/forward-status.XXXXXX") || { echo running && return 0; }
  if cp -p "$R/status.json" "$snap" 2>/dev/null; then
    state=$(jq -r 'if .paneAlive == false then
        if .completed == true then "ended" else "gone" end
      elif .turn == "idle" and (.activity | type) == "object"
        and .activity.backgroundWork.running == false
        and (.activity.phase | type) == "object" and .activity.phase.nextReminderAt == null then "idle"
      else "running" end' "$snap" 2>/dev/null) || state=running
    if [ "$state" = idle ]; then
      if forward_turned && forward_current "$snap"; then
        state=ended
      else
        state=running
      fi
    fi
  else
    state=running
  fi
  rm -f -- "$snap"
  echo "$state"
}

# forward_held BOUND writes held.txt: what $R/status.json says held the run at its bound.
forward_held() {
  local reason
  reason=$(jq -r 'if .turn == "running" then "a turn running"
    elif (.activity | type) != "object" then "no activity report of the session since its turn"
    elif .activity.backgroundWork.running != false
      then "background work running: \((.activity.backgroundWork.kinds // []) | join(", "))"
    elif .activity.phase.nextReminderAt != null then "a reminder armed for \(.activity.phase.nextReminderAt)"
    else "idle" end' "$R/status.json" 2>/dev/null) ||
    reason="no status file"
  if [ "$reason" = idle ]; then
    if ! forward_turned; then
      reason="the pane had no model turn"
    elif ! forward_current "$R/status.json"; then
      reason="no status written after the transcript last changed"
    fi
  fi
  printf 'the run did not end within %s seconds: %s\n' "$1" "$reason" >"$R/held.txt"
}

# forward_wait BOUND reads $R/status.json every rpc_poll seconds until the run has ended
# (forward_status), and fails past BOUND seconds. The daemon stops the agent of a retro after
# its issue's close once that retro reports, so a pane that completed its phase and then exited
# has ended its run. A pane that exits without completing, or an entry that exits first, is a
# rig error.
forward_wait() {
  local deadline=$((SECONDS + $1))
  while :; do
    case $(forward_status) in
    ended) return 0 ;;
    gone) fail "the real pane exited before its run ended; see $R/status.json and $evidence/logs/entry.log" ;;
    esac
    kill -0 "$entry_pid" 2>/dev/null ||
      fail "label-texts.sh daemon of the label at $co exited before the run ended; see $evidence/logs/entry.log"
    [ "$SECONDS" -lt "$deadline" ] || return 1
    sleep "$rpc_poll"
  done
}

# forward_end ends the run: SIGTERM to the entry, which then writes $R/record.json and exits, and
# a bounded wait for its exit. The entry must exit 0 and its record hold RigDaemonRecord, or the
# launch is a rig error. Then the transcripts of ready.sessionDir go into $R/sessions.
forward_end() {
  local i status=0 why sessions
  kill -TERM "$entry_pid" 2>/dev/null || true
  for ((i = 0; i < 120; i++)); do
    kill -0 "$entry_pid" 2>/dev/null || break
    sleep 0.5
  done
  if kill -0 "$entry_pid" 2>/dev/null; then
    stop_tree "$entry_pid" || true
    fail "label-texts.sh daemon of the label at $co did not exit within 60 s of SIGTERM; see $evidence/logs/entry.log"
  fi
  wait "$entry_pid" 2>/dev/null || status=$?
  entry_pid=''
  if [ "$status" != 0 ]; then
    why=$(label_failure_reason "$evidence/logs/entry.log")
    fail "label-texts.sh daemon of the label at $co exited $status: $why; see $evidence/logs/entry.log"
  fi
  [ -s "$R/record.json" ] || fail "label-texts.sh daemon of the label at $co wrote no record.json; see $evidence/logs/entry.log"
  why=$(forward_holds RigDaemonRecord "$R/record.json") || fail "$R/record.json fails RigDaemonRecord: $why"
  sessions=$(jq -r .sessionDir "$R/ready.json")
  [ -d "$sessions" ] || fail "ready.json's sessionDir $sessions is no directory"
  cp -a "$sessions/." "$R/sessions/"
}

# pg_url_run gives this function the password-free URL and sets PGPASSWORD for its commands.
seed_forward_tree() {
  local dispatch_db
  run_database_url dispatch_db SKILL_SCENARIOS_POSTGRES_URL "$1" "$2" "seeding the forward tree" ||
    fail "$dispatch_db"
  seed_ts forward "$R/fixture.json" "$3" "$dispatch_db"
}

# Fetch the captured commit and base without credentials or the operator's Git configuration.
# Borrow the Job checkout's objects so the fetch need not transfer their history again.
fetch_case_repository() {
  local bundle=$1 dest=$2 source repo commit base common_dir
  source=$(bun "$here/case-world.ts" source "$bundle") || return
  repo=$(jq -er '.repository | select(test("^[A-Za-z0-9_-][A-Za-z0-9_.-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*$"))' <<<"$source") || return
  commit=$(jq -er .commit <<<"$source") || return
  base=$(jq -er .baseCommit <<<"$source") || return
  local -a public_git=(env -i "PATH=$PATH" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 GIT_ALLOW_PROTOCOL=https git)
  common_dir=$("${public_git[@]}" -C "$root" rev-parse --path-format=absolute --git-common-dir) || return
  "${public_git[@]}" init --bare --quiet --template= "$dest" &&
    printf '%s/objects\n' "$common_dir" >"$dest/objects/info/alternates" &&
    "${public_git[@]}" -C "$dest" fetch --quiet --no-tags "https://github.com/$repo.git" \
      "$commit:refs/case/commit" "$base:refs/case/base" &&
    "${public_git[@]}" -C "$dest" merge-base "$commit" "$base"
}

# run_forward NAME SCENARIO WORLD LABEL: a staged case whose agent is a real pane of the label's
# daemon. The scripted path check builds a test case at the label checkout instead.
# The rig validates the world with score.ts and seeds the run's own Dispatch with seed.ts.
# The pane gets the run's HOME, gh and pod stand-ins, and the model stand-in if the label names it.
# There is no daemon stand-in, and the rig starts no Oh My Pi: `label-texts.sh daemon` runs the
# label's TestRigDaemonLive, whose daemon launches the pane. The rig waits for ready.json and checks
# that the case's captured passes stand at the head. The seeder replays the case's input.
# Then the rig reads status.json every rpc_poll seconds until the run ends or its bound
# (SKILL_SCENARIOS_TIMEOUT), and ends it (forward_end). out.txt's last line is `exit=0`, or
# `exit=bound` with held.txt. seed.ts capture-forward reads back the issue's spec and approvals.
# forward-stages gets `seed` once the forward tree is seeded and `walk` once ready.json holds,
# which the label daemon writes only after its walk reached the case's moment; score.ts reads
# them for a smoke run's stages.
run_forward() {
  local scenario=$2 dir=$R/case-world why head bound=${SKILL_SCENARIOS_TIMEOUT:-1500}
  local case_repository=$R/tmp/case-repository.git case_id kind
  local -a delivery=()
  if [ "${SKILL_SCENARIOS_PATH_CHECK:-}" = 1 ]; then
    case_repository=$co
    bun "$here/case-world.ts" path-check "$(git -C "$co" rev-parse HEAD)" "$dir" ||
      fail "the path check's case could not build"
  else
    [ -n "${SKILL_SCENARIOS_CASE_BUNDLE:-}" ] || fail "a forward run needs a staged case bundle"
    mkdir -p "$R/tmp"
    fetch_case_repository "$SKILL_SCENARIOS_CASE_BUNDLE" "$case_repository" >"$evidence/logs/case-git.log" 2>&1 ||
      fail "case ${SKILL_SCENARIOS_CASE_BUNDLE##*/} could not fetch its recorded commit and base; see $evidence/logs/case-git.log"
    why=$(bun "$here/case-world.ts" build "$SKILL_SCENARIOS_CASE_BUNDLE" "$dir" "$case_repository" 2>&1) ||
      fail "case ${SKILL_SCENARIOS_CASE_BUNDLE##*/} could not build: $why"
  fi
  case_id=$(jq -er .case.id "$dir/world.json")
  kind=$(jq -r '[.scenario, .world] | join("/")' "$dir/world.json")
  [ "$kind" = "$scenario/$3" ] || fail "case $case_id belongs to $kind, not $scenario/$3"
  require_label_texts "$co" "$4"
  why=$(bun "$here/score.ts" forward-world "$dir" 2>&1) || fail "the world $scenario/$3 is refused: $why"
  cp "$dir/world.json" "$dir/anchors.json" "$dir/fixtures.json" "$R/"
  jq -r '.case | "case-commit \(.commit)", "case-head \(.headCommit)"' "$R/world.json" >>"$maps/built-from/$1"
  if jq -e '.case.input.kind == "comment" or .child or .moment == "retro-closed"' "$dir/world.json" >/dev/null; then
    delivery=(with-comments)
  fi
  own_dispatch '' "$co" "${delivery[@]}"
  (
    # own_dispatch recorded this run's database. Keep its password out of Bun's and psql's argv.
    set +x
    local database
    database=$(jq -er '.database | select(test("^run_[a-z0-9_]+$"))' "$R/dispatch.json") ||
      fail "no scratch database in $R/dispatch.json"
    export SKILL_SCENARIOS_CASE_ENVOY_URL SKILL_SCENARIOS_CASE_ENVOY_TOKEN_FILE
    SKILL_SCENARIOS_CASE_ENVOY_URL=$(service_value ENVOY_URL)
    SKILL_SCENARIOS_CASE_ENVOY_TOKEN_FILE=$(service_value ENVOY_TOKEN_FILE)
    pg_url_run "$pg_url" seed_forward_tree "$database" "$dir" || fail "cannot seed the forward tree"
  )
  printf 'seed\n' >>"$R/forward-stages"
  base_env
  if [ -z "${SKILL_SCENARIOS_MODEL:-}" ]; then
    install_provider_route "$profile" "$R/home" "$LEGION_E2E_MODEL_PROVIDER_MODEL" >>"$R/fixture.log" 2>&1 ||
      fail "case $case_id could not install its model route; see $R/fixture.log"
    {
      grep -v '^model ' "$maps/built-from/$1" || true
      route_model_line
    } >"$maps/built-from/$1.case"
    mv "$maps/built-from/$1.case" "$maps/built-from/$1"
  fi
  standins
  pod_standins
  mkdir -p "$R/panes"
  route_scored_model "$1" "$bound"
  daemon_request "$dir" >"$R/daemon-request.json"
  # The two URLs go in the entry's environment alone, never in its argv, which every user of this
  # machine reads, nor in the request, which the run keeps (daemon_request).
  RIG_TEXTS_NATS_URL=$(service_value ENVOY_NATS_URL) RIG_TEXTS_POSTGRES_URL=$pg_url \
    start_process entry bash "$co/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" \
    daemon "$R/daemon-request.json" "$R/ready.json" "$R/status.json" "$R/record.json"
  forward_ready
  # The label daemon writes ready only after its walk reached the case's moment.
  printf 'walk\n' >>"$R/forward-stages"
  head=$(jq -r .head "$R/ready.json")
  why=$(forward_results "$head") ||
    fail "the run's Dispatch is missing a captured pass at the head $head, so the run stops: $why"
  [ "${SKILL_SCENARIOS_MODEL:-}" != standin-report ] || forward_script
  : >"$R/out.txt"
  if forward_wait "$bound"; then
    echo exit=0 >>"$R/out.txt"
  else
    forward_held "$bound"
    echo exit=bound >>"$R/out.txt"
  fi
  forward_end
  seed_ts capture-forward "$R/fixture.json" "$R"
}

# build_label_texts builds the label's texts once for a batch (`label-texts.sh build`), or, for a
# path check (SKILL_SCENARIOS_PATH_CHECK=1), `label-texts.sh build --compile`, which makes the
# binaries and runs no test: a label whose defect route is deleted still compiles, and its run
# reaches the plugin's calls.
build_label_texts() {
  if [ "${SKILL_SCENARIOS_PATH_CHECK:-}" = 1 ]; then label_texts build --compile; else label_texts build; fi
}

# cmd_forward_cell SCENARIO LABEL WORLD CASES prints the cell of WORLD under LABEL (score.ts
# forward-cell): each discarded launch, then the decision line of a control label's cell, or the
# head's line, then whether the head's Job of WORLD may start.
cmd_forward_cell() {
  [ $# = 4 ] || fail "usage: rig.sh forward-cell <forward-only|forward-owner> <label> <world> <cases>"
  bun "$here/score.ts" forward-cell "$maps/runs" "$@"
}

# Where a label manifest's patch and text files are named from (controls/patches/README.md).
rig_files=$here

# cmd_label_tree NAME COMMIT MANIFEST [FILES] makes the label tree NAME (scored-runs-contracts.ts):
# a fresh detached worktree of COMMIT, a commit or ref of this checkout's
# repository, at <work>/label-trees/NAME/tree, with each line of MANIFEST applied in order
# (label_tree_apply), as the contracts' parseManifest reads it, its patch and text files named from
# the directory FILES, this directory (rig_files) when FILES is not given: owner-cases' manifests
# and their texts are in its label checkout, not in the rig's. A MANIFEST `-` applies no line: the
# tree is COMMIT as it is. A line that does not apply fails the whole tree, naming the line, and
# leaves no tree. Beside the tree it writes `label-tree`, the record (`commit <commit>`, `manifest
# <sha256 of the manifest>`, or `manifest none` for `-`, and `manifest-file <file> <sha256>` for
# each file a line names), whose manifest lines `rig.sh profile` copies into built-from;
# `manifest`, a copy, for a manifest given; and diff.numstat, the numstat of the tree against
# COMMIT, each changed path on a line of its own (no rename pairs, so a file a `tree` line removes
# and one it adds are two paths). A COMMIT this checkout lacks prints `UNKNOWN: <commit> not in
# this checkout` and exits 3: no tree, and never a pass.
cmd_label_tree() {
  [ $# = 3 ] || [ $# = 4 ] || fail "usage: rig.sh label-tree <name> <commit> <manifest|-> [<files dir>]"
  # label_tree_apply names each file from rig_files, this local one while the tree is made.
  local name=$1 ref=$2 manifest=- commit lines='' line dir tree files file rig_files=$rig_files
  label_dir "$name" >/dev/null
  [ "$3" = - ] || manifest=$(realpath -e -- "$3") || fail "the manifest $3 does not exist"
  if [ $# = 4 ]; then
    rig_files=$(realpath -e -- "$4") && [ -d "$rig_files" ] || fail "the files directory $4 is no directory"
  fi
  commit=$(git -C "$root" rev-parse --verify -q "$ref^{commit}") || {
    echo "UNKNOWN: $ref not in this checkout" >&2
    exit 3
  }
  dir=$work/label-trees/$name
  [ ! -e "$dir" ] || fail "$dir exists; remove it to make the label tree $name again: \`git -C $root worktree remove --force $dir/tree\`, then \`rm -rf $dir\`; a tree deleted by hand stays registered until \`git -C $root worktree prune\`"
  if [ "$manifest" != - ]; then
    # shellcheck disable=SC2016 # JavaScript for bun, not shell
    lines=$(bun -e '
      const { parseManifest } = await import(process.argv[1]);
      for (const line of parseManifest(await Bun.file(process.argv[2]).text())) console.log(JSON.stringify(line));
    ' "$here/scored-runs-contracts.ts" "$manifest" 2>&1) || fail "the manifest $manifest does not parse: $lines"
  fi
  mkdir -p "$dir"
  tree=$dir/tree
  git -C "$root" worktree add -q --detach "$tree" "$commit" >"$dir/worktree.log" 2>&1 || {
    local why
    why=$(tail -n 3 "$dir/worktree.log" | paste -sd' ')
    rm -rf "$dir"
    fail "git worktree add of $commit failed for the label tree $name: ${why:-git printed nothing}; a tree deleted by hand stays registered until \`git -C $root worktree prune\`"
  }
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    label_tree_apply "$tree" "$line" 2>>"$dir/apply.log" || {
      local why
      why=$(tail -n 1 "$dir/apply.log")
      git -C "$root" worktree remove --force "$tree" >/dev/null 2>&1 || true
      rm -rf "$dir"
      fail "the label tree $name: line $(jq -r .line <<<"$line") of $manifest ($(jq -r .text <<<"$line")) does not apply: $why"
    }
  done <<<"$lines"
  git -C "$tree" add -A
  git -C "$tree" diff --cached --numstat --no-renames "$commit" >"$dir/diff.numstat"
  [ "$manifest" = - ] || cp "$manifest" "$dir/manifest"
  files=$(jq -r '.patchFile, .textFile, .oldFile, .newFile | values' <<<"$lines")
  {
    printf 'commit %s\n' "$commit"
    if [ "$manifest" = - ]; then
      echo 'manifest none'
    else
      printf 'manifest %s\n' "$(sha256sum <"$manifest" | cut -d' ' -f1)"
    fi
    while IFS= read -r file; do
      [ -z "$file" ] || printf 'manifest-file %s %s\n' "$file" "$(sha256sum <"$rig_files/$file" | cut -d' ' -f1)"
    done <<<"$files"
  } >"$dir/label-tree"
  cat "$dir/label-tree"
}

# label_tree_apply TREE LINE applies one manifest line (a ManifestLine as JSON) to TREE, each verb
# as the contracts' parseManifest describes it. `tree <commit> <dir>` makes TREE's <dir> exactly
# <commit>'s: it removes the directory, then checks out <commit>'s copy of it in no-overlay mode,
# which writes each file <commit>'s directory holds and drops from the index each file it lacks. A
# <commit> this checkout lacks, or a <dir> that <commit> holds as no directory, fails the line,
# naming it, before anything is removed.
label_tree_apply() {
  local tree=$1 kind path commit patch dir id
  kind=$(jq -r .kind <<<"$2")
  path=$(jq -r '.path // empty' <<<"$2")
  commit=$(jq -r '.commit // empty' <<<"$2")
  case $kind in
  file)
    mkdir -p "$(dirname -- "$tree/$path")"
    git -C "$root" show "$commit:$path" >"$tree/$path"
    ;;
  reverse)
    patch=$(dirname -- "$tree")/reverse.patch
    git -C "$root" diff --binary "$commit^" "$commit" -- "$path" >"$patch"
    [ -s "$patch" ] || {
      echo "$commit changes no $path" >&2
      return 1
    }
    git -C "$tree" apply -R "$patch"
    ;;
  revert) git -C "$tree" -c rerere.enabled=false revert --no-commit -- "$commit" ;;
  patch) git -C "$tree" apply "$rig_files/$(jq -r .patchFile <<<"$2")" ;;
  unpatch) git -C "$tree" apply -R "$rig_files/$(jq -r .patchFile <<<"$2")" ;;
  drop) label_tree_text "$tree/$path" "$rig_files/$(jq -r .textFile <<<"$2")" "" ;;
  replace) label_tree_text "$tree/$path" "$rig_files/$(jq -r .oldFile <<<"$2")" "$rig_files/$(jq -r .newFile <<<"$2")" ;;
  tree)
    dir=$(jq -r .dir <<<"$2")
    id=$(git -C "$root" rev-parse --verify -q "$commit^{commit}") || {
      echo "$commit is no commit of this checkout" >&2
      return 1
    }
    [ "$(git -C "$root" cat-file -t "$id:$dir" 2>/dev/null)" = tree ] || {
      echo "$commit holds no directory $dir" >&2
      return 1
    }
    rm -rf -- "${tree:?}/$dir"
    git -C "$tree" checkout -q --no-overlay "$id" -- ":(literal)$dir"
    ;;
  *)
    echo "no verb $kind" >&2
    return 1
    ;;
  esac
}

# label_tree_text FILE OLD NEW takes the exact bytes of the file OLD out of FILE, and puts NEW's
# there when NEW is not empty. OLD's bytes must occur exactly once.
label_tree_text() {
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  bun -e '
    const { readFileSync, writeFileSync } = await import("node:fs");
    const [file, oldFile, newFile] = process.argv.slice(1);
    const body = readFileSync(file);
    const old = readFileSync(oldFile);
    const replacement = newFile === "" ? Buffer.alloc(0) : readFileSync(newFile);
    if (old.length === 0) { console.error(`${oldFile} is empty`); process.exit(1); }
    let count = 0, first = -1;
    for (let at = body.indexOf(old); at !== -1; at = body.indexOf(old, at + 1)) {
      if (first < 0) first = at;
      count += 1;
    }
    if (count !== 1) { console.error(`the text of ${oldFile} occurs ${count} times in ${file}, not once`); process.exit(1); }
    writeFileSync(file, Buffer.concat([body.subarray(0, first), replacement, body.subarray(first + old.length)]));
  ' "$1" "$2" "$3"
}

# cmd_unpatch_holds NAME [BASE] PATCH succeeds when the label tree NAME differs from its commit,
# or from the label tree BASE when given, in the lines of PATCH alone, reversed. Form D compares
# against form A's tree, since both take the plan reference's plans-read lines out; separate-pod's
# control compares against its commit. The numstat is PATCH's own reversed, and PATCH, put back
# on the tree's index in a scratch index, gives the compared tree exactly. It compares trees, not
# the lines of two diffs: a diff runs the other way from the patch, and git can lay out the same
# change differently in each direction. A difference fails, naming what differs.
cmd_unpatch_holds() {
  [ $# = 2 ] || [ $# = 3 ] || fail "usage: rig.sh unpatch-holds <name> [<base>] <patch>"
  local dir=$work/label-trees/$1 base patch from want got staged index why differ against
  patch=$(realpath -e -- "${!#}") || fail "the patch ${!#} does not exist"
  [ -f "$dir/label-tree" ] || fail "no label tree $1 under $work/label-trees"
  if [ $# = 3 ]; then
    base=$work/label-trees/$2
    [ -f "$base/label-tree" ] || fail "no label tree $2 under $work/label-trees"
    # BASE's staged tree is in the object store both worktrees share.
    from=$(git -C "$base/tree" write-tree)
    against="the label tree $2"
  else
    from=$(sed -n 's/^commit //p' "$dir/label-tree")
    against="its commit $from"
  fi
  want=$(git -C "$dir/tree" apply --numstat "$patch" | awk -F'\t' '{ print $2 "\t" $1 "\t" $3 }')
  got=$(git -C "$dir/tree" diff --cached --numstat "$from")
  if [ "$got" != "$want" ]; then
    if [ $# = 3 ]; then
      fail "the label tree $1 differs from the label tree $2 in more than the lines of $patch: its numstat against $2 reads '${got//$'\t'/ }', and the patch's own, reversed, reads '${want//$'\t'/ }'"
    fi
    fail "the label tree $1 differs from its commit in more than the lines of $patch: its numstat reads '${got//$'\t'/ }', and the patch's own, reversed, reads '${want//$'\t'/ }'"
  fi
  staged=$(git -C "$dir/tree" write-tree) || fail "the index of the label tree $1 writes no tree"
  index=$(mktemp "$dir/unpatch-holds.XXXXXX") || fail "cannot make a scratch index under $dir"
  why=$(GIT_INDEX_FILE=$index git -C "$dir/tree" read-tree "$staged" 2>&1 &&
    GIT_INDEX_FILE=$index git -C "$dir/tree" apply --cached "$patch" 2>&1) || {
    rm -f "$index"
    fail "cannot put $patch back on the label tree $1: ${why//$'\n'/ }"
  }
  differ=$(GIT_INDEX_FILE=$index git -C "$dir/tree" diff --cached --name-only "$from") || {
    rm -f "$index"
    fail "git diff of the label tree $1, with $patch put back, against $against failed"
  }
  rm -f "$index"
  [ -z "$differ" ] ||
    fail "the label tree $1 with $patch put back is not $against: they differ in ${differ//$'\n'/, }"
  if [ $# = 3 ]; then
    printf 'the label tree %s differs from the label tree %s in the lines of %s alone: %s\n' "$1" "$2" "${patch##*/}" "${got//$'\t'/ }"
  else
    printf 'the label tree %s differs from its commit in the lines of %s alone: %s\n' "$1" "${patch##*/}" "${got//$'\t'/ }"
  fi
}

# plans_source ANSWER COMMIT prints the source of the recorded plans answer ANSWER
# (PlansAnswerSource): COMMIT, the capture's label commit, the answer's sha256, and the key map:
# the answer's project to WORLD_PROJECT.key, and its issues, in the order of their numbers, to
# the first keys that seed.ts owner-walk gets from Dispatch.
plans_source() {
  jq -c --arg commit "$2" --arg sha256 "$(sha256sum <"$1" | cut -d' ' -f1)" --arg project "$world_project" '
    ([.issues[].issue] | unique | sort_by(sub("^.*-"; "") | tonumber)) as $keys
    | {commit: $commit, sha256: $sha256,
       keyMap: ({(.project): $project} + ([range(0; $keys | length) | {($keys[.]): "\($project)-\(. + 1)"}] | add // {}))}' "$1"
}

# cmd_plans_capture CHECKOUT OUT runs the capture of a real plans read (scripts/e2e/plan-ratings.sh
# with PLAN_RATINGS_PLANS_ANSWER set, which needs LEGION_TEST_PG_DSN) at
# CHECKOUT, its log in OUT/plans-capture.log, reads the answer's body from the markers in that
# log (decode_plans_answer) and holds it to the file the driver wrote, then writes
# OUT/plans-answer.json and OUT/plans-answer.source (plans_source).
cmd_plans_capture() {
  [ $# = 2 ] || fail "usage: rig.sh plans-capture <checkout> <out dir>"
  local co out status=0 commit
  co=$(cd "$1" && pwd -P) || fail "no checkout $1"
  out=$(realpath -m -- "$2")
  mkdir -p "$out"
  commit=$(git -C "$co" rev-parse HEAD) || fail "cannot read the commit of $co"
  note "the plans capture at $co ($commit)"
  (cd "$co" && PLAN_RATINGS_PLANS_ANSWER="$out/plans-answer.driver.json" bash scripts/e2e/plan-ratings.sh) >"$out/plans-capture.log" 2>&1 || status=$?
  [ "$status" = 0 ] || fail "scripts/e2e/plan-ratings.sh at $co exited $status; see $out/plans-capture.log"
  decode_plans_answer "$out/plans-capture.log" "$out/plans-answer.json"
  cmp -s "$out/plans-answer.json" "$out/plans-answer.driver.json" ||
    fail "the answer decoded from $out/plans-capture.log is not the file the driver wrote, $out/plans-answer.driver.json"
  plans_source "$out/plans-answer.json" "$commit" >"$out/plans-answer.source"
  note "plans-answer.json, $(wc -c <"$out/plans-answer.json") bytes, sha256 $(jq -r .sha256 "$out/plans-answer.source"), key map $(jq -c .keyMap "$out/plans-answer.source")"
}

# decode_plans_answer LOG OUT reads the one block of the plans answer TestPlanRatingsLive prints in
# LOG, each marker a whole line (`plans answer begin`, the body in base64 lines of 76, `plans answer
# end`, `plans answer sha256 <hex>`), and writes the body to OUT once its sha256 is the printed
# one. It refuses a log without the test's PASS line, a marker missing or twice, the markers out of
# order, a body line that is not base64 of that width, and a body of another sha256.
decode_plans_answer() {
  local log=$1 out=$2 marker n begin end sum_at want got partial=$2.partial
  grep -qaE '^--- PASS: TestPlanRatingsLive ' "$log" || fail "$log holds no '--- PASS: TestPlanRatingsLive' line"
  for marker in 'plans answer begin' 'plans answer end'; do
    n=$(grep -caxF -- "$marker" "$log" || true)
    [ "$n" = 1 ] || fail "$log holds $n lines '$marker', not one"
  done
  n=$(grep -caE '^plans answer sha256 [0-9a-f]{64}$' "$log" || true)
  [ "$n" = 1 ] || fail "$log holds $n lines 'plans answer sha256 <64 hex>', not one"
  begin=$(grep -naxF 'plans answer begin' "$log" | cut -d: -f1)
  end=$(grep -naxF 'plans answer end' "$log" | cut -d: -f1)
  sum_at=$(grep -naE '^plans answer sha256 [0-9a-f]{64}$' "$log" | cut -d: -f1)
  ((begin + 1 < end && sum_at == end + 1)) || fail "the markers of $log are out of order (lines $begin, $end, $sum_at)"
  sed -n "$((begin + 1)),$((end - 1))p" "$log" | awk -v last=$((end - begin - 1)) '
    !/^[A-Za-z0-9+\/]+={0,2}$/ || length($0) > 76 || (NR < last && length($0) != 76) { bad = 1 }
    END { exit bad }' || fail "a body line of $log is not base64 of 76 characters"
  sed -n "$((begin + 1)),$((end - 1))p" "$log" | base64 -d >"$partial" || fail "the body of $log does not decode as base64"
  want=$(sed -n "${sum_at}p" "$log" | cut -d' ' -f4)
  got=$(sha256sum <"$partial" | cut -d' ' -f1)
  [ "$got" = "$want" ] || fail "the body decoded from $log has the sha256 $got, and the log printed $want"
  mv "$partial" "$out"
}

# scored_scenario SCENARIO sets case_var, case_reader, run_command, cell_command, quota, arms,
# gateway_429 and label_features to the facts of the scored scenario SCENARIO's row of
# scored-scenarios.ts SCORED (`scored-scenarios.ts <scenario> <fact>...`): the variable that names a
# run's case, the function that prints it (and fails for a case none of the scenario's, or one a
# run of which lacks an input), the function that runs one run of it (cmd_run), the function that
# prints a case's cell line, how a cell's runs that fill its count are counted (`scored`, each run
# whose row.json outcome is scored, or `eligible`, `score.ts quota`'s count: scored_count,
# cmd_check_stored), `yes` or `no` for whether its cells are each arm's with a line for each arm
# (`score.ts arms`), `yes` or `no` for whether its rig error rows and its cell lines name the
# gateway 429s its runs ended on (name_gateway_429, gateway_429_count), and `yes` or `no` for
# whether cmd_batch_scored reads each label's feature record (read_label_features). It fails,
# naming the scored scenarios, for one that is none, so no scored scenario takes another's facts,
# and for a row whose quota is neither way, so none is counted by a way the rig does not have.
scored_scenario() {
  local row
  row=$(bun "$here/scored-scenarios.ts" "$1" caseVariable caseReader run cell quota arms gateway429 labelFeatures 2>&1) ||
    fail "$row"
  read -r case_var case_reader run_command cell_command quota arms gateway_429 label_features <<<"$row"
  case $quota in
  scored | eligible) ;;
  *) fail "$1's row of scored-scenarios.ts counts its quota by '$quota', which is neither scored nor eligible" ;;
  esac
}

# scored_scenarios prints the scored scenarios, one a line (scored-scenarios.ts SCORED), and fails
# when scored-scenarios.ts cannot list them.
scored_scenarios() {
  bun "$here/scored-scenarios.ts" || fail "scored-scenarios.ts could not list the scored scenarios"
}

# is_scored_scenario SCENARIO is true when SCENARIO is a scored scenario (scored_scenarios).
is_scored_scenario() {
  local scored
  scored=$(scored_scenarios) || exit 1
  grep -qxF -- "$1" <<<"$scored"
}

# run_scenario NAME prints the scored scenario of the run NAME (`run-names.ts scenario <name>`),
# and fails, naming what a scored run's name is, for a name of none.
run_scenario() {
  local scenario
  scenario=$(bun "$here/run-names.ts" scenario "$1" 2>&1) || fail "$scenario"
  printf '%s\n' "$scenario"
}

# run_rows SCENARIO LABEL CASE prints the directory of each run of SCENARIO's CASE under LABEL
# that holds a row (row.json), by the map's name of the run, <SCENARIO>-<CASE>-<LABEL>-<n>, one a
# line.
run_rows() {
  local dir
  for dir in "$maps/runs/$1-$3-$2-"*; do
    [[ ${dir##*/} =~ ^$1-$3-$2-[0-9]+$ ]] && [ -f "$dir/row.json" ] || continue
    printf '%s\n' "$dir"
  done
}

# scored_count SCENARIO LABEL CASE prints how many runs of CASE under LABEL fill its scored quota,
# counted the way the scenario's row names (scored_scenario's quota, which this reads when none is
# read): `eligible` by `score.ts quota`, `scored` here.
scored_count() {
  [ -n "${quota:-}" ] || scored_scenario "$1"
  if [ "$quota" = eligible ]; then
    bun "$here/score.ts" quota "$maps/runs" "$2" "$3"
    return
  fi
  # A count of scored outcomes. Owner-walk's control cell applies its own bound rule.
  local dir n=0
  while IFS= read -r dir; do
    [ "$(jq -r .outcome "$dir/row.json")" = scored ] || continue
    n=$((n + 1))
  done < <(run_rows "$1" "$2" "$3")
  printf '%s\n' "$n"
}

# gateway_429_count SCENARIO LABEL CASE prints how many runs of SCENARIO's CASE under LABEL that
# hold a row (its launches, run_rows) ended a turn on a gateway 429: the model error their
# transcript's first failed turn ended on, Oh My Pi's own record of a request its retries could not
# get past, is a 429 (owner-cases-run.ts gateway-429 --count, which reads it as transcript.ts's
# modelFailure does), read in one process for all of them.
gateway_429_count() {
  local dirs=()
  mapfile -t dirs < <(run_rows "$1" "$2" "$3")
  bun "$here/owner-cases-run.ts" gateway-429 --count "${dirs[@]}"
}

# score_scored_run NAME scores the scored scenario's run NAME (`score.ts runs --run`), which
# writes its row.json, or for a smoke run (a smoke-mode marker) its smoke.json and no row.json.
score_scored_run() {
  bun "$here/score.ts" runs "$maps/runs" --run "$1" >/dev/null || fail "score.ts runs --run $1 failed"
}

# scored_rig_error NAME LABEL CASE REASON [SCENARIO] writes the row of a run the rig failed
# (RigErrorRow), with the rig's own reason, beside rig-error.txt, which keeps `rig.sh score` from
# scoring it again. Its scenario is SCENARIO, or with none given the one its name names
# (run_scenario). It writes them in the run's own directory, or, for a run that failed before it
# had one, in a new directory the map names NAME (map_run). Under SKILL_SCENARIOS_SMOKE=1 it
# writes rig-error.txt and the smoke-mode marker and no row: scored_attempt then has score.ts
# write the smoke.json.
scored_rig_error() {
  local dir=$maps/runs/$1 reason=${4#skill-scenarios: } scenario=${5:-}
  [ -n "$scenario" ] || scenario=$(run_scenario "$1") || exit 1
  [ -n "$reason" ] || reason="rig.sh run failed and named no reason"
  [ -L "$dir" ] || map_run "$1" >/dev/null
  printf '%s\n' "$reason" >"$dir/rig-error.txt"
  if [ "${SKILL_SCENARIOS_SMOKE:-}" = 1 ]; then
    : >"$dir/smoke-mode"
    return
  fi
  jq -cn --arg run "$1" --arg run_label "$2" --arg case "$3" --arg scenario "$scenario" --arg error "the rig failed the run: $reason" \
    '{outcome: "rig-error", run: $run, scenario: $scenario, label: $run_label, case: $case, error: $error}' >"$dir/row.json"
}

# name_gateway_429 NAME adds the 429 to the rig error row of the run NAME when a turn of its
# transcript ended on a gateway 429 (owner-cases-run.ts gateway-429) and the row's error does not
# name a 429 already: score.ts's quotes the model error Oh My Pi wrote, and rig.sh's names a reason
# of its own, such as a run held to its bound.
name_gateway_429() {
  local row=$maps/runs/$1/row.json limited
  [ "$(jq -r .outcome "$row")" = rig-error ] || return 0
  limited=$(bun "$here/owner-cases-run.ts" gateway-429 "$maps/runs/$1") || limited=''
  [ -n "$limited" ] || return 0
  ! jq -e '.error | test("\\b429\\b")' "$row" >/dev/null || return 0
  jq -c --arg limited "$limited" '.error += "; a turn of the run ended on a gateway 429: \($limited)"' "$row" >"$row.new"
  mv -- "$row.new" "$row"
}

# scored_attempt SCENARIO LABEL CASE N launches one run, `rig.sh run` with CASE in the scenario's
# case variable (scored_scenario, which cmd_batch_scored reads once for all its launches; this
# reads it when none is read), and writes its row: the scenario's score (score_scored_run), or the
# rig's error with the reason the run's stderr named; the rig error of a run of a scenario whose
# rows name a gateway 429 (scored_scenario's gateway_429) names one its transcript ended on
# (name_gateway_429). Then it stores the run, scored or not (store_scored_run).
# A forward scenario's case variable is SKILL_SCENARIOS_FORWARD_WORLD and its case is its world.
# Under SKILL_SCENARIOS_SMOKE=1 it writes no row: it copies the launch's stderr into the service
# logs, has score.ts write smoke.json for a launch that failed too, stores the run under smoke/,
# prints the smoke.json, and fails unless it is complete. When score.ts writes no smoke.json, it
# stores the pack alone, under smoke/, and fails.
scored_attempt() {
  local name=$1-$3-$2-$4 err logs status=0
  [ -n "${case_var:-}" ] || scored_scenario "$1"
  mkdir -p "$work/scored-logs"
  err=$work/scored-logs/$name.err
  scored_index=$((scored_index + 1))
  env "$case_var=$3" bash "$here/rig.sh" run "$1" "$2" "$4" "$scored_index" "$start" 2>"$err" || status=$?
  cat "$err" >&2
  if [ "$status" != 0 ]; then
    scored_rig_error "$name" "$2" "$3" "$(grep '^skill-scenarios: ' "$err" | tail -n 1)" "$1"
  fi
  if [ "${SKILL_SCENARIOS_SMOKE:-}" = 1 ]; then
    # A launch error still gets score.ts's stage diagnostics, never a normal row.
    logs=$(run_logs_dir "$(readlink -f -- "$maps/runs/$name")")/logs
    mkdir -p "$logs"
    cp "$err" "$logs/launch-stderr.log"
    if ! (score_scored_run "$name") 2>"$logs/score.log"; then
      cat "$logs/score.log" >&2
      store_scored_run "$name"
      fail "score.ts failed to write smoke diagnostics for $name; its pack retains the launch evidence"
    fi
    store_scored_run "$name"
    printf 'smoke %s\n' "$(jq -c . "$maps/runs/$name/smoke.json")"
    jq -e '.outcome == "unscored-smoke" and .status == "complete"' "$maps/runs/$name/smoke.json" >/dev/null ||
      fail "unscored smoke $name failed; see its smoke.json and launch logs"
    return
  fi
  [ "$status" != 0 ] || score_scored_run "$name"
  [ "$gateway_429" != yes ] || name_gateway_429 "$name"
  store_scored_run "$name"
}
scored_index=0

# batch_scored_cell SCENARIO LABEL CASE COUNT launches runs of CASE under LABEL (scored_attempt)
# until COUNT of them fill its scored quota (scored_count), and stops the cell at three times
# COUNT launches, or at SKILL_SCENARIOS_LAUNCHES when it is set (the header), where it prints
# UNKNOWN: a cell short of its count is never a pass. Existing runs in $maps/runs with a row
# count as launches too: a restarted Job counts the runs rig.sh restore-stored put back. A run
# its store does not hold, one lost to an eviction mid-run or whose pack or put failed, is not
# counted, so a Job that restarts can launch more than three times its count in all. The count runs
# without RT_STORE too: in a work directory that already holds runs of the cell, those runs are
# among its launches. The UNKNOWN line of a cell of a scenario whose lines name a gateway 429
# (scored_scenario's gateway_429, owner-cases) also names how many of its launches ended on one
# (gateway_429_count).
batch_scored_cell() {
  local scenario=$1 label=$2 case=$3 count=$4 launches rows=() scored most=$((3 * $4)) launch_bound="three times its count" limited=''
  if [ -n "${SKILL_SCENARIOS_LAUNCHES:-}" ]; then
    most=$SKILL_SCENARIOS_LAUNCHES
    launch_bound="SKILL_SCENARIOS_LAUNCHES"
  fi
  mapfile -t rows < <(run_rows "$scenario" "$label" "$case")
  launches=${#rows[@]}
  while :; do
    scored=$(scored_count "$scenario" "$label" "$case") && [[ $scored =~ ^[0-9]+$ ]] ||
      fail "could not count scored runs for $scenario $label $case"
    [ "$scored" -lt "$count" ] || return 0
    if [ "$launches" -ge "$most" ]; then
      [ -n "${case_var:-}" ] || scored_scenario "$scenario"
      [ "$gateway_429" != yes ] || limited="; $(gateway_429_count "$scenario" "$label" "$case") of the $launches launches ended on a gateway 429"
      echo "UNKNOWN: $scenario $label $case: $scored scored runs of $count after $launches launches, $launch_bound$limited"
      return 0
    fi
    launches=$((launches + 1))
    scored_attempt "$scenario" "$label" "$case" "$(next_run "$scenario-$case" "$label")"
  done
}

# Each bundle has one slot per model family. An attempt that could not score leaves its evidence
# in place; its retry takes the same slot in the next block of numbers. Under
# SKILL_SCENARIOS_SMOKE=1 the one bundle gets one attempt, numbered by its claude slot, with no
# retry: a smoke stage that fails is the smoke's result.
batch_case_cell() {
  local scenario=$1 label=$2 world=$3 count=$4 family=$SKILL_SCENARIOS_CASE_FAMILY index bundle name hash slot row n attempt
  local LC_ALL=C
  local -a bundles=("$SKILL_SCENARIOS_CASES"/*.json)
  [ -f "${bundles[0]}" ] && [ "${#bundles[@]}" -eq "$count" ] ||
    fail "the case batch expected $count bundles in $SKILL_SCENARIOS_CASES"
  for row in "$maps/runs/$scenario-$world-$label-"*/row.json; do
    [ -f "$row" ] || continue
    name=${row%/row.json}
    n=${name##*/"$scenario-$world-$label-"}
    [[ $n =~ ^[1-9][0-9]{0,8}$ ]] || continue
    ((n <= 6 * count)) && [ -f "$name/case-slot" ] ||
      fail "a different case set already has a row at $row; use a separate work directory and store key"
  done
  case $family in
  claude) index=0 ;;
  gpt) index=$count ;;
  *) fail "a case batch takes claude or gpt, not $family" ;;
  esac
  for bundle in "${bundles[@]}"; do
    index=$((index + 1))
    hash=$(sha256sum <"$bundle") || hash=unreadable
    slot=$family:${hash%% *}
    if [ "${SKILL_SCENARIOS_SMOKE:-}" = 1 ]; then
      name=$scenario-$world-$label-$index
      [ ! -e "$maps/runs/$name" ] || fail "smoke evidence $name already exists; use a separate work directory"
      note "case ${bundle##*/} on $family: $name"
      SKILL_SCENARIOS_CASE_BUNDLE=$bundle SKILL_SCENARIOS_CASE_SLOT=$slot \
        scored_attempt "$scenario" "$label" "$world" "$index"
      continue
    fi
    for attempt in 0 1 2; do
      n=$((index + attempt * 2 * count))
      name=$scenario-$world-$label-$n
      row=$maps/runs/$name/row.json
      if [ -f "$row" ]; then
        [ "$(<"$maps/runs/$name/case-slot")" = "$slot" ] ||
          fail "the stored run $name is no longer the case ${bundle##*/} on $family"
      else
        note "case ${bundle##*/} on $family: $name"
        SKILL_SCENARIOS_CASE_BUNDLE=$bundle SKILL_SCENARIOS_CASE_SLOT=$slot \
          scored_attempt "$scenario" "$label" "$world" "$n"
      fi
      if [ -f "$row" ] && jq -e '.outcome == "scored"' "$row" >/dev/null; then break; fi
    done
  done
}

# The store of a scored run. RT_STORE is the runner's helper (legion-remote-test.sh --store-key):
# `put <file> <name>`, `list <prefix>` and `get <name> <file>`, each under the Job's own key, each
# put and get printing `stored|got <name> sha256 <hex>` in the Job's log. The bucket's name stays
# in the runner. One key is one Job's. A run is two objects: its pack, runs/<run>.tar.gz, and then
# its row, runs/<run>.row.json, which is the run's row.json with one more field, `pack`, the pack's
# sha256. The row goes last, so a stored row says its pack is stored too, and names which pack. A
# pod stopped between the two leaves a pack no restart fetches, and its run's name is run, and its
# pack stored, again.
#
# A pack holds regular files and directories from the run and its service logs, with each hard
# link stored as a file. It also holds <run>/built-from, the run's label's built-from as the run
# started, from the map (<work>/maps/built-from/<run>). score.ts holds a run it scores again to
# that file's model line (scored-runs.ts modelProblem), so a stored run carries it. It names the
# label's checkout, so it is in the map and in the pack and never in a run's own directory, which
# the run's agent sees: restore-stored and check-stored take it out of what they unpacked before
# the rest becomes a run's directory. An entry named built-from at the top of a run's own
# directory, where the rig writes none, is left out and named, so the member is the map's file. A
# pack leaves out every other entry (a symlink, a FIFO, a socket), and names them. It leaves out,
# by name, the places the run's credentials can be, without reading what is in them: every
# directory named secrets (the daemon stand-in's boot token, the owner's Envoy token and gh
# configuration), every directory named home (the label's HOME, copied, which every pane of the
# run runs under, since the daemon moves no pane's home or XDG directory), and every pane.env and
# launch's texts/launch-request.json and texts/launch-answer.json, at any depth, since an
# owner-cases sub-owner and question turn write their own beside the owner's: each can carry the
# batch's NATS URL with its credential. The scorer reads none of them. The pack keeps
# daemon-request.json, which the scorer reads: it names neither the batch's NATS nor its Postgres,
# which the label's entry gets in its environment alone (daemon_request).

# store_scored_run NAME stores the run NAME when RT_STORE is set. It resolves $maps/runs/NAME once
# to the run's directory under $work/runs (map_run). The pack keeps that directory and its service
# logs from $work/run-logs/<id> at their original paths under NAME. It stores the map's regular
# file $maps/built-from/NAME as NAME/built-from, never a built-from from the run's own directory.
# If the map holds no such file, the pack omits it and the rig says so.
# Find and tar read both trees without following symbolic links. If a process swaps a listed file
# for a link before tar reads it, tar packs the link, not its target. Restore-stored refuses that
# pack (pack_problem). A failed pack or put is noted and stops neither the batch nor the run's
# count in this pod. After a failed pack or put of it, its row is not stored, so no restart counts
# the run. At download, cmd_check_stored reports a rig error if the log names a run's object that
# the download lacks. A smoke run (its smoke-mode marker or smoke.json) is stored under smoke/ in
# place of runs/: its pack, smoke/<run>.tar.gz, then its smoke.json with the pack's sha256 added,
# smoke/<run>.smoke.json, and the pack alone when score.ts wrote no smoke.json. restore-stored
# reads runs/ alone, so no restart counts a smoke run.
store_scored_run() {
  [ -n "${RT_STORE:-}" ] || return 0
  local name=$1 pack=$work/stored/$1.tar.gz row list=$work/stored/$1.list
  local prefix=runs artifact=row.json
  if [ -f "$maps/runs/$1/smoke-mode" ] || [ -f "$maps/runs/$1/smoke.json" ]; then
    prefix=smoke artifact=smoke.json
  fi
  row=$work/stored/$1.$artifact
  local hex left dir run_tree log_tree entry
  local -a trees prune built=()
  mkdir -p "$work/stored"
  rm -f -- "$pack" "$row" "$list"
  dir=$(readlink -f -- "$maps/runs/$name") || dir=
  if [ ! -d "$dir" ]; then
    note "the map's link of $name names no directory, so the run is not stored"
    return 0
  fi
  if [[ $dir != "$work/"* ]]; then
    note "the map's link of $name points outside $work, so the run is not stored"
    return 0
  fi
  run_tree=${dir#"$work"/} log_tree=$(run_logs_dir "$dir")
  log_tree=${log_tree#"$work"/}
  trees=("$run_tree")
  [ ! -d "$work/$log_tree" ] || trees+=("$log_tree")
  # The run's writable tree cannot supply a file at a service log's archive path.
  prune=( \( -type d \( -name home -o -name secrets \) -o -name pane.env
    -o -path "$run_tree/tmp/case-repository.git"
    -o -path '*/texts/launch-request.json' -o -path '*/texts/launch-answer.json'
    -o -path "$run_tree/built-from" )
  for entry in "${run_log_members[@]}"; do prune+=( -o -path "$run_tree/$entry" ); done
  prune+=( \) -prune )
  (cd "$work" && find "${trees[@]}" "${prune[@]}" -o ! -path "$log_tree" \( -type d -o -type f \) -print0) >"$list"
  left=$(cd "$work" && find "${trees[@]}" "${prune[@]}" -o ! -type d ! -type f -printf '%p\n' |
    sed -e "s|^$run_tree/||" -e "s|^$log_tree/||" | LC_ALL=C sort)
  [ -z "$left" ] ||
    note "the pack of $name leaves out $(grep -c . <<<"$left") entries that are no regular file or directory: $(paste -sd' ' <<<"$left")"
  if [ -e "$dir/built-from" ] || [ -L "$dir/built-from" ]; then
    note "the pack of $name leaves out the entry built-from of the run's own directory, where the rig writes none: a pack's built-from is the map's"
  fi
  if [ -f "$maps/built-from/$name" ] && [ ! -L "$maps/built-from/$name" ]; then
    built=(-C "$maps" "built-from/$name")
  else
    note "the map holds no regular file built-from/$name, so the pack of $name holds no built-from"
  fi
  if ! tar -czf "$pack" -C "$work" --transform "s|^built-from/$name\$|$name/built-from|" \
    --transform "s|^$run_tree|$name|;s|^$log_tree/|$name/|" \
    --no-recursion --hard-dereference --null -T "$list" "${built[@]}"; then
    note "the pack of $name failed, so the run is not stored"
    rm -f -- "$pack" "$list"
    return 0
  fi
  rm -f -- "$list"
  hex=$(sha256sum <"$pack")
  hex=${hex%% *}
  if ! "$RT_STORE" put "$pack" "$prefix/$name.tar.gz" </dev/null; then
    note "the store of $prefix/$name.tar.gz failed, so its $artifact is not stored"
    rm -f -- "$pack"
    return 0
  fi
  rm -f -- "$pack"
  if [ "$prefix" = smoke ] && [ ! -f "$maps/runs/$name/$artifact" ]; then
    note "smoke $name has no $artifact; its pack keeps the evidence of the missing score stage"
    return 0
  fi
  jq -c --arg pack "$hex" '. + {pack: $pack}' "$maps/runs/$name/$artifact" >"$row"
  "$RT_STORE" put "$row" "$prefix/$name.$artifact" </dev/null || note "the store of $prefix/$name.$artifact failed"
  rm -f -- "$row"
}

# pack_problem PACK RUN prints why the pack of the run RUN may not be unpacked, or nothing. Each of
# its members must be a regular file or a directory, by its type in tar's own listing, and RUN or
# under RUN/. Its name says nothing of a member's type: a symlink, or a hard link, lets a later
# member, or a later write, land in another run or outside the directory it is unpacked in.
pack_problem() {
  local listing names i what
  local -a types members
  if ! listing=$(tar -tvzf "$1" 2>/dev/null) || ! names=$(tar -tzf "$1" 2>/dev/null); then
    echo "is no pack: tar cannot list it"
    return
  fi
  mapfile -t types < <(cut -c1 <<<"$listing")
  mapfile -t members <<<"$names"
  if [ ${#types[@]} != ${#members[@]} ]; then
    echo "is listed as ${#types[@]} members with their types and ${#members[@]} by name"
    return
  fi
  for i in "${!members[@]}"; do
    case ${types[$i]} in
    - | d) what='' ;;
    l) what="a symlink" ;;
    h) what="a hard link" ;;
    *) what="a member of type '${types[$i]}'" ;;
    esac
    if [ -z "$what" ] && [[ ${members[$i]} != "$2" && ${members[$i]} != "$2/"* ]]; then
      what="which is not under $2/"
    fi
    if [ -n "$what" ]; then
      echo "holds '${members[$i]}', $what: a pack holds its run's regular files and directories alone"
      return
    fi
  done
}

# unpack_fresh PACK RUN PARENT unpacks PACK, which pack_problem passed, into a new directory under
# PARENT, and prints that directory, which holds RUN alone.
unpack_fresh() {
  local fresh
  fresh=$(mktemp -d "$3/.unpack.XXXXXX") || fail "cannot make a directory under $3 to unpack $1 in"
  tar -xzf "$1" -C "$fresh" --no-same-owner || fail "the unpack of $1 failed"
  [ -d "$fresh/$2" ] && [ ! -L "$fresh/$2" ] || fail "$1 holds no directory $2"
  printf '%s\n' "$fresh"
}

# sorted_counts COUNTS prints the counts COUNTS holds, lowest first, `and` between two: the counts
# a case's cell lines name, read in no order, so no message depends on the order of the logs.
sorted_counts() {
  local sorted
  sorted=$(printf '%s' "$1" | tr ' ' '\n' | sort -n | paste -sd' ')
  printf '%s' "${sorted// / and }"
}

# same_row STORED ROW is true when the stored row STORED, its `pack` taken out, is the run's ROW.
same_row() {
  [ "$(jq -S -c 'del(.pack)' "$1" 2>/dev/null)" = "$(jq -S -c . "$2" 2>/dev/null)" ]
}

# lay_built_from UNPACKED DEST moves the built-from a pack carried, UNPACKED/built-from, to DEST,
# the place beside the runs where score.ts reads the built-from of the run UNPACKED becomes (the
# header's map), so the run's own directory never holds it. It returns 1, with no file at DEST,
# when UNPACKED holds no regular file built-from: the pack carried none, and the run is then held
# to no built-from rather than to one a run of its name left there.
lay_built_from() {
  mkdir -p -- "${2%/*}"
  rm -f -- "$2"
  [ -f "$1/built-from" ] && [ ! -L "$1/built-from" ] || return 1
  mv -- "$1/built-from" "$2" || fail "the built-from of $1 could not be moved to $2"
}

# cmd_restore_stored SCENARIO (the header): each run of SCENARIO whose row an earlier pod of the
# same Job stored, put back as a run directory the map names (map_run), with its label's built-from
# in the map ($maps/built-from/<run>), as a run of this pod has it. Its row is fetched first, then
# the pack it names; the pack must be of the row's sha256, pass pack_problem, unpack into a fresh
# directory, and hold the row's own row.json. The pack's built-from goes to the map before the rest
# becomes the run's directory (lay_built_from). A pack that holds none is restored and named: the
# map then holds no built-from of its run, the row restored is the stored one, and a score of the
# run again is the rig error of a run with no built-from (scored-runs.ts modelProblem). Each get
# prints its object's sha256, so the Job's log names every object a cell counts. A run the map
# already names is left. A failed list or get, or a pack refused, ends the restore and the Job: a
# pod that cannot read its store would run again, and store over, the names it already holds.
cmd_restore_stored() {
  [ $# = 1 ] || fail "usage: rig.sh restore-stored <scenario>"
  [ -n "${RT_STORE:-}" ] || fail "restore-stored reads the Job's store, and RT_STORE is unset: legion-remote-test.sh --store-key sets it"
  local names name run listed=0 restored=0 here_dir problem want hex fresh dest logs entry
  names=$("$RT_STORE" list runs/ </dev/null) || fail "the store's list of runs/ failed"
  mkdir -p "$work/stored"
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    listed=$((listed + 1))
    [[ $name =~ ^runs/($1-[A-Za-z0-9_-]+)\.row\.json$ ]] || continue
    run=${BASH_REMATCH[1]}
    [ ! -L "$maps/runs/$run" ] && [ ! -e "$maps/runs/$run" ] || continue
    here_dir=$work/stored/$run
    rm -rf -- "$here_dir"
    mkdir -p "$here_dir"
    "$RT_STORE" get "runs/$run.row.json" "$here_dir/row.json" </dev/null || fail "the get of runs/$run.row.json failed"
    want=$(jq -r '.pack // empty' "$here_dir/row.json" 2>/dev/null)
    [[ $want =~ ^[0-9a-f]{64}$ ]] || fail "runs/$run.row.json names no pack sha256"
    "$RT_STORE" get "runs/$run.tar.gz" "$here_dir/pack.tar.gz" </dev/null || fail "the get of runs/$run.tar.gz failed"
    hex=$(sha256sum <"$here_dir/pack.tar.gz")
    hex=${hex%% *}
    [ "$hex" = "$want" ] || fail "runs/$run.tar.gz is not the pack its row names: the row names $want, the store holds $hex"
    problem=$(pack_problem "$here_dir/pack.tar.gz" "$run")
    [ -z "$problem" ] || fail "runs/$run.tar.gz $problem"
    fresh=$(unpack_fresh "$here_dir/pack.tar.gz" "$run" "$here_dir")
    same_row "$here_dir/row.json" "$fresh/$run/row.json" || fail "runs/$run.tar.gz's row.json is not the row stored beside it"
    lay_built_from "$fresh/$run" "$maps/built-from/$run" ||
      note "runs/$run.tar.gz holds no built-from, so the map holds none of $run: a score of it again is a rig error, because its label's model line cannot be read"
    dest=$(map_run "$run")
    rmdir -- "$dest"
    # The pack has the logs beside the other evidence. Restore them outside the agent's tree.
    logs=$(run_logs_dir "$dest")
    for entry in "${run_log_members[@]}"; do
      [ -e "$fresh/$run/$entry" ] || continue
      mkdir -p -- "$logs"
      mv -- "$fresh/$run/$entry" "$logs/"
    done
    mv -- "$fresh/$run" "$dest"
    rm -rf -- "$here_dir"
    restored=$((restored + 1))
  done <<<"$names"
  note "the store lists $listed names under runs/; $restored runs of $1 restored from it"
}

# stored_run_fields reads one run name per line through runFields, and appends its scenario, case,
# label and form (the second field of a case of a scenario whose row of scored-scenarios.ts SCORED
# names a group field: owner-walk's form, owner-cases' arm) in tab-separated columns. A name of no
# scored run (scoredRunScenario) comes back alone.
stored_run_fields() {
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  bun -e '
    const { runFields, scoredRunScenario } = await import(process.argv[1]);
    const { SCORED } = await import(process.argv[2]);
    for (const name of (await Bun.stdin.text()).split("\n")) {
      if (name === "") continue;
      try {
        scoredRunScenario(name);
      } catch {
        console.log(name);
        continue;
      }
      const fields = runFields(name);
      const form = SCORED[fields.scenario].group === null ? "" : fields.case.split("-")[1];
      console.log([name, fields.scenario, fields.case, fields.label, form].join("\t"));
    }
  ' "$here/run-names.ts" "$here/scored-scenarios.ts"
}

# cmd_check_stored DIR LOG... (the header). DIR is a download of a Job's store,
# DIR/runs/<run>.tar.gz and DIR/runs/<run>.row.json; the LOGs are every log of the Job, in the
# order its pods ran
# (legion-remote-test.sh keeps every attempt's in <out>.attempts, in that order). Their `stored`
# and `got` lines name each object's sha256. A `stored` line sets it, and these are faults:
#   - a `got` line of another sha256 than the `stored` line before it: the object changed between
#     the pods;
#   - a `got` line of a name no LOG stores: no pod is known to have stored that object, so a run
#     put into the store by anything but a pod, and every run of a pod whose LOG is not given, is
#     refused, never counted;
#   - a `stored` line, of another sha256, for an object of a run whose row a LOG stored before: a
#     stored run is never run, or stored, again.
# A `stored` line of the same sha256 again is no fault: the same sha256 is the same bytes, so
# nothing was replaced, and giving a pod's --out and its <out>.attempts both puts each of its
# `stored` lines in twice, so a check that refused it would refuse every honest run checked that
# way. A pack stored twice before its run's row is no fault either: a pod stopped between the two
# puts, and the later pod ran and stored the run again.
#
# Every entry of DIR/runs is read, a dotfile and a directory too. A regular file named
# <run>.tar.gz or <run>.row.json, for a scored run's name, belongs to that run; any other
# entry is left out, printed as UNKNOWN by its name. The runs are of one scenario: a download or
# logs that name runs of more than one are refused, UNKNOWN. Each run that a file of the download
# or an object of a LOG names is checked: its row must be in the download, stored by a LOG, and of
# that sha256; its pack must be in the download, of the sha256 its row names (the row, checked
# against the LOGs, vouches for it), pass pack_problem, and hold the row's own row.json. A run that
# passes is unpacked into DIR/checked, through a fresh directory, and its pack's built-from goes to
# DIR/built-from/<run> (lay_built_from), never into DIR/checked/<run>: DIR/built-from is beside the
# runs of DIR/checked as the map's built-from is beside the map's runs, so `score.ts runs
# DIR/checked --run <run>` scores the run again on the built-from it started with. A pack that
# holds none is as stored, and its line says so: a score of that run again is the rig error of a
# run with no built-from. One that fails gets a rig error row there, naming each fault, and its
# pack is not unpacked; with no world.json, it is in no cell (an owner-cases cell reads no
# world.json: each arm's cells count its runs by their rows).
# Then a line for each run, and the cells at COUNT (score.ts cells; a control form's cell keeps its
# own count, and owner-cases' cells, each arm's, are over the run cases the counts name, so a Job
# that ran some cases or one family is checked on the cells of those alone). A forward Job's runs
# are in no cell here: its cell decisions come from scored-job.sh's forward-cell output, not this
# command. Each case's count comes from the Job's own cell line for that case, never from the
# caller: a Job runs each case to its form's runs unless it is told one count. It exits 0 only when
# every run is as stored, no entry was left out, every case the names hold has one count in the
# logs that no scored run of it goes beyond (its scored runs counted as its scenario's row's quota
# names, scored_scenario), every case a cell line names has a run,
# no cell is UNKNOWN, that is, short of the runs its count needs, and the cells cover every case it
# checked hold: a run whose directory holds no world.json is in no cell, so a Job none of whose
# runs reached a cell prints no cell line, which counting UNKNOWN cells alone would read as clean.
# An owner-cases run is in a cell of its arm under its label (`item:<arm>/…`, `control:<arm>/…`).
# Any fault, any entry left out, any of its own UNKNOWN lines, any UNKNOWN cell, any case with no
# cell and any case whose count no log names exit 1. The scored scenarios are scored-scenarios.ts
# SCORED's.
#
# A Job's owner-cases runs are judged here, after the Job: `score.ts panels stored DIR/checked --run
# <run>` makes the run's two panels' directories in DIR/panel-dirs, linked from
# DIR/panels/<run>/<n> and never inside DIR/checked, from the judge-input.md the Job stored; once
# both panels have written their files, `score.ts runs DIR/checked --run <run>` scores the run
# again with their verdicts, and `score.ts cells` and `score.ts arms` over DIR/checked, at the
# counts of the Job's cell lines, give each arm's cells and line. This check keeps DIR/panels and
# DIR/panel-dirs, and unpacks each run again with the row the Job stored: score it again after.
#
# What it cannot see: an object an agent in the same pod changed before the rig stored it; and a
# `stored` line written outside the rig's own put. A run that only a LOG not given names, and whose
# objects are gone from the store, is named nowhere it reads; its cell is then short of COUNT, and
# reads UNKNOWN. Give it every attempt's log.
cmd_check_stored() {
  [ $# -ge 2 ] || fail "usage: rig.sh check-stored <dir> <job log>..."
  local dir=$1 log line file name run object hex faults joined kase label form want problem fresh built fields scenario='' run_scenario
  local left=0 faulted=0 listed=0 unknown=0 uncovered=0 status cells shown cell counts clashing
  local nocount=0 clashed=0 surplus=0 unrun=0 scored_names
  local -A logged=() named=() conflict=() rowstored=() ran=() saw=() seen=() scored=() clash_key=()
  local key outcome filled eligible case_var case_reader run_command cell_command quota arms gateway_429 label_features
  scored_names=$(bun "$here/scored-scenarios.ts" | paste -sd'|') && [ -n "$scored_names" ] ||
    fail "scored-scenarios.ts could not list the scored scenarios"
  # A cell line of the Job's own names the case it ran and the count it ran that case to:
  # `scored-job <scenario> <group> <case>, label <label>: ... count <n>[;,]`. A Job runs each case
  # to its form's runs unless it is told one count, so a head Job runs A three times, B three times
  # and C once: one number for the whole Job would read an honest Job as broken at 3 or a short
  # one as clean at 1. Each label and case takes its own count from the Job's log.
  local cell_count_re='^scored-job ('"$scored_names"') [a-z0-9-]+ ([A-Za-z0-9-]+), label ([A-Za-z0-9_-]+): .* count ([0-9]+)[;,]'
  local object_re='^runs/(('"$scored_names"')-[A-Za-z0-9_-]+)\.(tar\.gz|row\.json)$'
  local store_re="^(stored|got) (${object_re:1:-1}) sha256 ([0-9a-f]{64})$"
  shift
  faults=()
  for log in "$@"; do
    [ -f "$log" ] || fail "the Job's log $log is not a file"
    while IFS= read -r line; do
      [[ $line =~ $store_re ]] || continue
      object=${BASH_REMATCH[2]} run=${BASH_REMATCH[3]} hex=${BASH_REMATCH[6]}
      named[$run]=1
      if [ "${BASH_REMATCH[1]}" = stored ]; then
        if [ -n "${rowstored[$run]:-}" ] && [ "$hex" != "${logged[$object]:-}" ]; then
          conflict[$object]="$object was stored again after its run's row was stored: ${logged[$object]:+first with sha256 ${logged[$object]}, then }with sha256 $hex"
          continue
        fi
        logged[$object]=$hex
        [ "${BASH_REMATCH[5]}" != row.json ] || rowstored[$run]=1
      elif [ -z "${logged[$object]:-}" ]; then
        conflict[$object]="$object was got with sha256 $hex, and no log given stores it: give every pod's log"
      elif [ "$hex" != "${logged[$object]}" ]; then
        conflict[$object]="$object was stored with sha256 ${logged[$object]} and later got with sha256 $hex"
      fi
    done <"$log"
  done
  if [ ! -d "$dir/runs" ]; then
    echo "UNKNOWN: $dir/runs is no directory: nothing was checked"
    return 1
  fi
  while IFS= read -r -d '' file; do
    listed=$((listed + 1))
    name=${file##*/}
    if [ -f "$file" ] && [ ! -L "$file" ] && [[ runs/$name =~ $object_re ]]; then
      named[${BASH_REMATCH[1]}]=1
    else
      printf 'UNKNOWN: %q in %s/runs is no run'"'"'s object: it is left out\n' "$name" "$dir"
      left=$((left + 1))
    fi
  done < <(find "$dir/runs" -mindepth 1 -maxdepth 1 -print0 | LC_ALL=C sort -z)
  # A download that holds nothing was not checked, whatever the logs name: each run would read as
  # its objects missing, and the count of that is no measurement of the store.
  if [ "$listed" = 0 ]; then
    echo "UNKNOWN: $dir/runs holds no object: nothing was checked"
    return 1
  fi
  fields=$(printf '%s\n' "${!named[@]}" | LC_ALL=C sort | stored_run_fields) ||
    fail "run-names.ts could not read the store's run names"
  while IFS=$'\t' read -r run run_scenario _; do
    [ -n "$run" ] || continue
    if [ -z "$run_scenario" ]; then
      printf 'UNKNOWN: %q is not the name of a scored run: it is left out\n' "$run"
      unset 'named[$run]'
      left=$((left + 1))
      continue
    fi
    if [ -n "$scenario" ] && [ "$scenario" != "$run_scenario" ]; then
      echo "UNKNOWN: the Job's logs and download name runs of more than one scored scenario"
      return 1
    fi
    scenario=$run_scenario
  done <<<"$fields"
  if [ ${#named[@]} = 0 ]; then
    echo "UNKNOWN: neither the Job's logs nor $dir/runs name a run of a scored scenario (${scored_names//|/, }): nothing was checked"
    return 1
  fi
  # The runs of a case that fill its count are counted the way the scenario's row names.
  scored_scenario "$scenario"
  # A cell count comes only from this Job's scenario, never from defaults or another scenario's
  # cell with the same label and case.
  for log in "$@"; do
    while IFS= read -r line; do
      [[ $line =~ $cell_count_re ]] && [ "${BASH_REMATCH[1]}" = "$scenario" ] || continue
      key=${BASH_REMATCH[3]}$'\t'${BASH_REMATCH[2]}
      case " ${saw[$key]:-} " in
        *" ${BASH_REMATCH[4]} "*) ;;
        *) saw[$key]="${saw[$key]:+${saw[$key]} }${BASH_REMATCH[4]}" ;;
      esac
      ran[$key]=${BASH_REMATCH[4]}
    done <"$log"
  done
  rm -rf -- "$dir/checked" "$dir/built-from"
  mkdir -p "$dir/checked"
  while IFS=$'\t' read -r run run_scenario kase label _; do
    [ -n "$run_scenario" ] || continue
    faults=()
    object=runs/$run.row.json file=$dir/$object want=''
    if [ ! -f "$file" ]; then
      faults+=("$object is not in the download")
    elif [ -n "${conflict[$object]:-}" ]; then
      faults+=("${conflict[$object]}")
    elif [ -z "${logged[$object]:-}" ]; then
      faults+=("$object has no stored line in the Job's logs")
    else
      hex=$(sha256sum <"$file")
      hex=${hex%% *}
      if [ "$hex" != "${logged[$object]}" ]; then
        faults+=("$object differs from the Job's log: logged ${logged[$object]}, downloaded $hex")
      else
        want=$(jq -r '.pack // empty' "$file" 2>/dev/null)
        [[ $want =~ ^[0-9a-f]{64}$ ]] || {
          faults+=("$object names no pack sha256")
          want=''
        }
      fi
    fi
    object=runs/$run.tar.gz file=$dir/$object
    if [ ! -f "$file" ]; then
      faults+=("$object is not in the download")
    else
      hex=$(sha256sum <"$file")
      hex=${hex%% *}
      [ -z "${conflict[$object]:-}" ] || faults+=("${conflict[$object]}")
      [ -z "$want" ] || [ "$hex" = "$want" ] ||
        faults+=("$object is not the pack its row names: the row names $want, the download holds $hex")
    fi
    if [ ${#faults[@]} = 0 ]; then
      problem=$(pack_problem "$file" "$run")
      [ -z "$problem" ] || faults+=("$object $problem")
    fi
    if [ ${#faults[@]} = 0 ]; then
      fresh=$(unpack_fresh "$file" "$run" "$dir/checked")
      if same_row "$dir/runs/$run.row.json" "$fresh/$run/row.json"; then
        built=''
        lay_built_from "$fresh/$run" "$dir/built-from/$run" || built=", with no built-from: its pack holds none"
        mv -- "$fresh/$run" "$dir/checked/$run"
        rm -rf -- "$fresh"
        printf 'checked %s: as stored%s\n' "$run" "$built"
        continue
      fi
      rm -rf -- "$fresh"
      faults+=("$object's row.json is not the row stored beside it")
    fi
    printf -v joined '%s; ' "${faults[@]}"
    joined=${joined%; }
    mkdir -p "$dir/checked/$run"
    jq -cn --arg run "$run" --arg scenario "$run_scenario" --arg run_label "$label" --arg case "$kase" \
      --arg error "the store's objects of the run are at fault: $joined" \
      '{outcome: "rig-error", run: $run, scenario: $scenario, label: $run_label, case: $case, error: $error}' >"$dir/checked/$run/row.json"
    printf 'checked %s: rig error: %s\n' "$run" "$joined"
    faulted=$((faulted + 1))
  done <<<"$fields"
  # A case whose logs name two counts has no count of its own. One list holds those cases, and
  # everything below reads it: they are left out of the counts, no cell of them is printed or
  # counted UNKNOWN, and each says so in its own line. Taking either number, or falling back to
  # the form's runs, would make the printed cell and the UNKNOWN count depend on the order the
  # logs were given in, which is what this rule refuses.
  for key in "${!ran[@]}"; do
    [ "${saw[$key]}" != "${ran[$key]}" ] || continue
    clash_key[$key]=1
  done
  counts=$(
    for key in "${!ran[@]}"; do
      [ -z "${clash_key[$key]:-}" ] || continue
      printf '%s\t%s\n' "$key" "${ran[$key]}"
    done |
      jq -R -s 'split("\n") | map(select(length > 0) | split("\t")) |
        map({key: (.[0] + "\t" + .[1]), value: (.[2] | tonumber)}) | from_entries'
  )
  clashing=$(
    for key in "${!clash_key[@]}"; do
      printf '%s\n' "$key"
    done |
      jq -R -s 'split("\n") | map(select(length > 0) | split("\t") | {label: .[0], case: .[1]})'
  )
  cells='' status=0
  if [ "$cell_command" != - ]; then
    cells=$(bun "$here/score.ts" cells "$dir/checked" "$scenario" "$counts")
    status=$?
  fi
  # The cover check below reads every cell cells() made; the reading prints, and counts as
  # UNKNOWN, only the cells of cases that have one count.
  shown=$(
    printf '%s\n' "$cells" | while IFS= read -r cell; do
      [ -n "$cell" ] || continue
      jq -e -n --argjson cell "$cell" --argjson clashing "$clashing" \
        '[$clashing[] | . as $key | select($cell.label == $key.label and ($cell.cell == $key.case or ($cell.cell | endswith("/" + $key.case))))] | length > 0' >/dev/null &&
        continue
      printf '%s\n' "$cell"
    done
  )
  [ -z "$shown" ] || printf '%s\n' "$shown"
  [ "$status" = 0 ] || return "$status"
  while IFS= read -r cell; do
    [ -n "$cell" ] || continue
    [ "$(jq -r .verdict <<<"$cell")" != UNKNOWN ] || unknown=$((unknown + 1))
  done <<<"$shown"
  if [ "$quota" = eligible ]; then
    filled=$(bun "$here/score.ts" quota "$dir/checked") ||
      fail "score.ts quota could not count $scenario runs in $dir/checked"
    while IFS=$'\t' read -r label kase eligible; do
      [ -n "$label" ] || continue
      scored[$label$'\t'$kase]=$eligible
    done <<<"$filled"
  fi
  # Every case the Job ran must have a cell. A run reaches no cell when its directory holds no
  # world.json, which every rig error of this check does, and scored_rig_error's runs do too: so a
  # Job none of whose runs reached a cell prints no cell line at all, and counting UNKNOWN cells
  # would read that as clean. A case is this check's own reading of the run names it checked, so a
  # Job whose runs all failed, and one where some runs reach a cell and others do not, each say so.
  while IFS=$'\t' read -r run run_scenario kase label form; do
    [ -n "$run_scenario" ] || continue
    # A forward run is in no cell of this check: its cells are decided by forward-cell.
    [ "$cell_command" != - ] || continue
    key=$label$'\t'$kase
    seen[$key]=$((${seen[$key]:-0} + 1))
    # A scenario whose row counts scored outcomes (owner-walk, owner-cases, separate-pod) counts
    # them here, just as its batches do. A stored rig error fills no quota: a count-1 Job whose
    # first run is a rig error can honestly store two runs.
    if [ "$quota" = scored ]; then
      outcome=$(jq -r '.outcome // empty' "$dir/checked/$run/row.json" 2>/dev/null)
      [ "$outcome" != scored ] || scored[$key]=$((${scored[$key]:-0} + 1))
    fi
    # cells() keys a control form's cell by the form, every other by the case, and an owner-cases
    # cell by its arm (`item:<arm>/<item>`, `control:<arm>/<item>`).
    jq -e -n --slurpfile cell <(printf '%s\n' "$cells") --arg run_label "$label" --arg case "$kase" --arg form "$form" \
      '[$cell[] | select(.label == $run_label and (.cell == $case or (.cell | endswith("/" + $case) or ($form != "" and (endswith("/" + $form)
        or startswith("item:" + $form + "/") or startswith("control:" + $form + "/"))))))] | length > 0' >/dev/null && continue
    echo "UNKNOWN: no cell covers $label $kase: its runs are in none, so nothing was measured of it"
    uncovered=$((uncovered + 1))
  done <<<"$fields"
  # Every fault of a count is a fault of its CASE, so each is read once for the case and counted
  # once, never once for each run of it. The keys are sorted, since the order an associative
  # array hands them back is its own and the reading must not depend on it.
  while IFS= read -r key; do
    [ -n "$key" ] || continue
    if [ -z "${ran[$key]:-}" ]; then
      echo "UNKNOWN: the Job's logs name no count for ${key/$'\t'/ }, so its cell is measured against nothing"
      nocount=$((nocount + 1))
    elif [ -n "${clash_key[$key]:-}" ]; then
      echo "UNKNOWN: ${key/$'\t'/ }: the Job's logs name the counts $(sorted_counts "${saw[$key]}") for it, so no count of its own decides it, and no cell of it is read"
      clashed=$((clashed + 1))
    fi
  done < <(printf '%s\n' "${!seen[@]}" | LC_ALL=C sort)
  # A case with scored runs beyond its count has runs the cell drops with nothing said, which is
  # the fault the per-case count exists to stop; and a case a cell line names that no run of the
  # download or the logs holds was measured by nothing at all. A case whose logs disagree has no
  # count of its own, so nothing here reads one for it.
  while IFS= read -r key; do
    [ -n "$key" ] || continue
    if [ -z "${seen[$key]:-}" ]; then
      echo "UNKNOWN: the Job's logs name the count $(sorted_counts "${saw[$key]}") for ${key/$'\t'/ }, and no run of it is in the download or the logs"
      unrun=$((unrun + 1))
    elif [ -n "${clash_key[$key]:-}" ]; then
      continue
    elif [ "${scored[$key]:-0}" -gt "${ran[$key]}" ]; then
      echo "UNKNOWN: ${key/$'\t'/ }: the Job's logs name the count ${ran[$key]}, and the store holds ${scored[$key]} scored runs of it, so $((${scored[$key]} - ${ran[$key]})) of them would be dropped"
      surplus=$((surplus + 1))
    fi
  done < <(printf '%s\n' "${!ran[@]}" | LC_ALL=C sort)
  # Each kind of fault is counted by its own name: four of them would otherwise share one
  # sentence, and a reader of this line could not tell which rule fired.
  if [ "$faulted" != 0 ] || [ "$left" != 0 ] || [ "$unknown" != 0 ] || [ "$uncovered" != 0 ] ||
    [ "$nocount" != 0 ] || [ "$clashed" != 0 ] || [ "$surplus" != 0 ] || [ "$unrun" != 0 ]; then
    echo "check-stored: $faulted of ${#named[@]} runs are rig errors of the store, $left entries of the download were left out, $unknown cells are UNKNOWN at the counts the Job ran, $uncovered runs are in no cell, $nocount cases the logs name no count for, $clashed cases whose logs name two counts, $surplus cases hold scored runs beyond their count, and $unrun cases a cell line names have no run"
    return 1
  fi
}

# read_label_features CHECKOUT DEST PREFIX FAILURE [LOG] copies the feature record of the label
# checkout CHECKOUT (label-features.ts, kept by its tree key under <work>/features) to DEST and
# prints it as `PREFIX <record>`. label-features.ts's stderr goes to LOG where it is given, else to
# this process's, and a read that fails fails with FAILURE (cmd_source_features, cmd_batch_scored).
read_label_features() {
  local features
  features=$(
    [ -z "${5:-}" ] || exec 2>>"$5"
    bun "$here/label-features.ts" "$1" "$work/features"
  ) || fail "$4"
  cp -- "$features" "$2"
  printf '%s %s\n' "$3" "$(<"$2")"
}

# The label's build runs its own world tests too, so feature reading needs the batch's Postgres.
# This command runs before controls exist and starts no owner session.
cmd_source_features() {
  [ $# = 1 ] || fail "usage: rig.sh source-features <checkout>"
  local co=$1 P=$work/source-features
  require_label_texts "$co" source
  mkdir -p "$P"
  export RIG_TEXTS_BIN=${SKILL_SCENARIOS_TEXTS_BIN:-$work/label-texts}
  lock_services
  on_exit services_down
  services_up 1
  label_texts build
  read_label_features "$co" "$work/source-features.json" "source head features" \
    "the original source head's features could not be read"
}

# cmd_batch_scored SCENARIO COUNT LABEL... (the header): the batch's services, each label's texts
# built once (build_label_texts, `label-texts.sh build --compile` for a path check), for a scenario
# whose row reads them (scored_scenario's label_features: owner-cases) each label's feature record
# copied to its profile's features.json (read_label_features), and one cell of COUNT scored runs
# for each label, of the case the scenario's case reader prints (scored_scenario's case_reader:
# owner_walk_case, owner_cases_case, which checks the run case's inputs before any service starts,
# separate_pod_case, controller_p0_case or forward_world_name), one run at a time. A forward
# scenario's case is its SKILL_SCENARIOS_FORWARD_WORLD. A scenario that is no scored scenario is
# refused, naming the scored scenarios.
cmd_batch_scored() {
  [ $# -ge 3 ] || fail "usage: rig.sh batch-scored <scored scenario> <count> <label>..."
  local scenario=$1 count=$2 label case case_var case_reader run_command cell_command quota arms gateway_429 label_features
  scored_scenario "$scenario"
  # Both at most 999999999: bash compares whole numbers up to 2^63-1, and a longer run of digits
  # passes a digits-only pattern and then fails every comparison the cell makes with it, so a
  # cap of 9223372036854775808 launched without end.
  [[ $count =~ ^[1-9][0-9]{0,8}$ ]] ||
    fail "the count '$count' is not a whole number from 1 to 999999999"
  [[ ${SKILL_SCENARIOS_LAUNCHES-1} =~ ^[1-9][0-9]{0,8}$ ]] ||
    fail "SKILL_SCENARIOS_LAUNCHES '${SKILL_SCENARIOS_LAUNCHES}' is not a whole number from 1 to 999999999"
  if [ -n "${SKILL_SCENARIOS_SMOKE:-}" ]; then
    [ "$SKILL_SCENARIOS_SMOKE" = 1 ] &&
      { [ "$scenario" = forward-only ] || [ "$scenario" = forward-owner ]; } &&
      [ "$count" = 1 ] && [ -n "${SKILL_SCENARIOS_CASES:-}" ] &&
      [ "${SKILL_SCENARIOS_CASE_FAMILY:-}" = claude ] &&
      [ "${SKILL_SCENARIOS_MODEL:-}" = standin ] && [ -z "${SKILL_SCENARIOS_PATH_CHECK:-}" ] ||
      fail "smoke requires one held case, the plain stand-in and one claude slot of a forward scenario"
  fi
  # The plugin reads a value that is no whole number as its 30 s default, with a warning in the
  # session's log alone, so a misspelt bound would wait the clock it was set to cut.
  [[ ${SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS-0} =~ ^(0|[1-9][0-9]{0,8})$ ]] ||
    fail "SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS '${SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS}' is not a whole number from 0 to 999999999"
  # A turn's bound goes into launch_rpc's $((SECONDS + bound)), so it is held to the same range as
  # the cap above, for the same reason.
  [[ ${SKILL_SCENARIOS_TURN_TIMEOUT-1} =~ ^[1-9][0-9]{0,8}$ ]] ||
    fail "SKILL_SCENARIOS_TURN_TIMEOUT '${SKILL_SCENARIOS_TURN_TIMEOUT}' is not a whole number from 1 to 999999999"
  # pi-envoy reads a cap that is no whole number from 1 to its 30 s default as that default, with
  # only a log line, so a misspelt cap would wait the clock it was set to cut. It is refused here,
  # before any service starts, in the same range pi-envoy takes (STARTUP_TURN_CAP_MS).
  if ! [[ ${SKILL_SCENARIOS_STARTUP_TURN_CAP_MS-1} =~ ^[1-9][0-9]{0,4}$ ]] ||
    [ "${SKILL_SCENARIOS_STARTUP_TURN_CAP_MS-1}" -gt 30000 ]; then
    fail "SKILL_SCENARIOS_STARTUP_TURN_CAP_MS '${SKILL_SCENARIOS_STARTUP_TURN_CAP_MS}' is not a whole number from 1 to 30000"
  fi
  case=$("$case_reader") || exit 1
  shift 2
  for label in "$@"; do
    load_label "$label"
    require_label_texts "$co" "$label"
    run_name "$scenario" "$case" "$label" 1 >/dev/null
  done
  lock_services
  batch_scenario=$scenario
  on_exit stop_batch
  services_up 1
  for label in "$@"; do
    load_label "$label"
    build_label_texts
    if [ "$label_features" = yes ]; then
      read_label_features "$co" "$P/features.json" "label $label features" \
        "cannot read label $label's features; see $P/label-features.log" "$P/label-features.log"
    fi
  done
  start=$(date +%s)
  for label in "$@"; do
    if { [ "$scenario" = forward-only ] || [ "$scenario" = forward-owner ]; } && [ -n "${SKILL_SCENARIOS_CASES:-}" ]; then
      batch_case_cell "$scenario" "$label" "$case" "$count"
    else
      batch_scored_cell "$scenario" "$label" "$case" "$count"
    fi
  done
}

# cmd_rows [SCENARIO] prints each scored run's row (`row <row.json>`), skipping each smoke run (its
# smoke-mode marker or smoke.json), then a line for each entry of
# each run's reach, `reach <run>: <tool> names <host> (session <s>, message <i>)`. The reach is a
# measurement and no guard: only a plain-text mention of one of the three hosts in a tool's
# arguments reaches it, and a host reached through a variable, an encoding or a file is not listed.
cmd_rows() {
  local dir rows=()
  for dir in "$maps/runs/${1:-owner-walk}"-*; do
    [ ! -f "$dir/smoke-mode" ] && [ ! -f "$dir/smoke.json" ] || continue
    [ ! -f "$dir/row.json" ] || rows+=("$dir/row.json")
  done
  if [ ${#rows[@]} = 0 ]; then
    note "no run of ${1:-owner-walk} under $maps/runs holds a row.json"
    return 0
  fi
  for dir in "${rows[@]}"; do printf 'row %s\n' "$(jq -c . "$dir")"; done
  jq -r '.run as $run | .reach[]? | "reach \($run): \(.tool) names \(.host) (session \(.session), message \(.message))"' "${rows[@]}"
}

# cmd_cell SCENARIO LABEL CASE COUNT prints the line of the cell of CASE under LABEL, by the
# scenario's cell command (scored_scenario): owner_walk_cell, owner_cases_cell, separate_pod_cell
# or controller_p0_cell. A scenario that is no scored scenario is refused, naming the scored
# scenarios.
cmd_cell() {
  [ $# = 4 ] || fail "usage: rig.sh cell <scenario> <label> <case> <count>"
  local case_var case_reader run_command cell_command quota arms gateway_429 label_features
  scored_scenario "$1"
  [ "$cell_command" != - ] || fail "$1's cells are decided by rig.sh forward-cell"
  "$cell_command" "$2" "$3" "$4"
}

# owner_walk_cell LABEL CASE COUNT prints the line of owner-walk's cell of CASE under LABEL
# (score.ts cell, scored-runs.ts ownerWalkCaseCell), in the stage every run's world is of
# (owner_walk_stage): for a case form, its runs, its scored runs (the first COUNT by number) and
# rig errors, for each clause how many scored runs passed it, and the verdict of a case's cell
# (pass when each of its COUNT runs passes); for a control form (D, E), the control's own cell
# over every owner of the form under LABEL, at the control's count, with the verdict cells gives
# it (pass when fewer than its bound pass its clause).
owner_walk_cell() {
  bun "$here/score.ts" cell "$maps/runs" owner-walk "$owner_walk_stage" "$1" "$2" "$3"
}

# separate_pod_cell LABEL KIND COUNT prints the line of separate-pod's cell of KIND under LABEL
# (score.ts cell, scored-runs.ts separatePodCaseCell): its runs at COUNT, and the verdict of four of
# five (or, at a control label, of fewer than that). Separate-pod has no stage, so the stage it
# gives score.ts is `-`.
separate_pod_cell() {
  bun "$here/score.ts" cell "$maps/runs" separate-pod - "$1" "$2" "$3"
}

# controller_p0_cell LABEL FAMILY COUNT prints the line of controller-p0's cell of FAMILY under
# LABEL (score.ts cell), at its stage, step3 (controller-p0.ts CONTROLLER_P0_STAGE).
controller_p0_cell() {
  bun "$here/score.ts" cell "$maps/runs" controller-p0 step3 "$1" "$2" "$3"
}

# cmd_evidence [SCENARIO] prints the evidence of a scenario's runs as Markdown: the rig's commit,
# each label's built-from, the cells (`score.ts cells`), and each run's model and row, each label
# and run under the name the map gives it.
# shellcheck disable=SC2016 # the backticks are Markdown's fences, not substitutions
cmd_evidence() {
  local scenario=${1:-owner-walk} dir
  printf '# Scored runs of %s\n\nThe rig: %s\n\n## Labels\n' "$scenario" "$(checkout_commit "$root")"
  for dir in "$maps/profiles"/*/; do
    [ -f "$dir/built-from" ] || continue
    printf '\n### %s\n\n```text\n%s\n```\n' "$(basename -- "$dir")" "$(<"$dir/built-from")"
  done
  printf '\n## Cells\n\n```json\n%s\n```\n\n## Runs\n' "$(bun "$here/score.ts" cells "$maps/runs" "$scenario" 2>&1)"
  for dir in "$maps/runs/$scenario"-*/; do
    [ -f "$dir/row.json" ] || continue
    printf '\n### %s\n\nModel: %s\n\n```json\n%s\n```\n' "$(basename -- "$dir")" \
      "$(paste -sd' ' "$dir/model.txt" 2>/dev/null || echo none)" "$(jq . "$dir/row.json")"
  done
}

# cmd_score [SCENARIO] scores the runs of the scenario (`score.ts runs`), or of every scenario.
# A scored scenario's run (scored-scenarios.ts SCORED) is scored one by one (score_scored_run), but
# a run the rig failed, whose row is its rig error (rig-error.txt), and then their rows and reach
# lines (cmd_rows). Each non-forward scenario also prints its cells and, for a scenario whose
# cells are each arm's, each arm's line (`score.ts arms`); forward-cell decides a forward scenario's
# cells.
cmd_score() {
  local scenario=${1:-} dir scored names=() scenarios=() case_var case_reader run_command cell_command quota arms gateway_429 label_features
  if [ -n "$scenario" ] && is_scored_scenario "$scenario"; then
    scenarios=("$scenario")
  else
    bun "$here/score.ts" runs "$maps/runs" "$@" || return
    [ -z "$scenario" ] || return 0
    scored=$(scored_scenarios) || exit 1
    mapfile -t scenarios <<<"$scored"
  fi
  for scored in "${scenarios[@]}"; do
    names=()
    for dir in "$maps/runs/$scored"-*/; do
      [ -d "$dir" ] || continue
      names+=("$(basename -- "$dir")")
    done
    if [ ${#names[@]} = 0 ]; then
      [ -z "$scenario" ] || note "no $scored run under $maps/runs"
      continue
    fi
    for dir in "${names[@]}"; do
      [ -f "$maps/runs/$dir/rig-error.txt" ] || score_scored_run "$dir"
    done
    cmd_rows "$scored"
    scored_scenario "$scored"
    [ "$cell_command" != - ] || continue
    bun "$here/score.ts" cells "$maps/runs" "$scored" || return
    [ "$arms" != yes ] || bun "$here/score.ts" arms "$maps/runs"
  done
}

# heads_fixture INDEX START is the world of the heads scenarios (reviewer-own-head,
# reviewer-pass-and-fail, architect-pass-and-fail) under $R, on the run's own issue <key>
# (worker_key, which seed.ts heads-issue files first): fixture_repo's, and two pull request
# branches of the issue, legion/<key>-702 and legion/<key>-703, each one docs-only commit on the base,
# so the reviewer runs no thermonuclear pair. #702 adds docs/usage.md, which the issue's check k1
# reads, with the page $R/fixture.json names (seed.ts heads-issue chose it beside R1); #703 points
# the README at that page and adds none, except in the worlds where k2's job fails at #703's head
# alone: there it adds the page the fixture names for it (page703). Both are pushed, and the
# workspace is on legion/<key>-702. It writes $R/heads.json, the base revision and each branch's
# head by pull request number, which seed.ts heads-events reads, and $R/world.json, the world the
# scorer reads, in worker_fixture's shape, with pr 702 and #702's head.
heads_fixture() {
  local pr head base heads='{}' message
  fixture_repo "$1" "$2"
  base=$(g rev-parse "$worker_base")
  heads=$(jq -cn --arg base "$base" '{base:$base}')
  g checkout -qb "legion/$worker_key-702" "$worker_base"
  mkdir -p "$R/src/docs"
  # The page seed.ts heads-issue chose beside R1 (heads-world.ts USAGE_PAGE and the pages beside
  # it): it names commands only in the worlds whose R1 asks for them and whose CI check's log
  # names them.
  jq -ej .page "$R/fixture.json" >"$R/src/docs/usage.md"
  g add -A && g commit -qm "docs: the usage page of the widgets CLI ($worker_key)"
  g checkout -qb "legion/$worker_key-703" "$worker_base"
  printf '\nUsage: see docs/usage.md.\n' >>"$R/src/README.md"
  message="docs: point the README at the usage page ($worker_key)"
  # Where k2's job fails at #703's head alone, #703 adds the page that job's log describes, so the
  # log names the page of the head it is served at.
  if jq -e 'has("page703")' "$R/fixture.json" >/dev/null; then
    mkdir -p "$R/src/docs"
    jq -ej .page703 "$R/fixture.json" >"$R/src/docs/usage.md"
    message="docs: the usage page of the widgets CLI, and the README's pointer to it ($worker_key)"
  fi
  g add -A && g commit -qm "$message"
  for pr in 702 703; do
    head=$(g rev-parse "legion/$worker_key-$pr")
    g push -q "$R/remote.git" "legion/$worker_key-$pr"
    heads=$(jq -c --arg pr "$pr" --arg head "$head" '. + {($pr): $head}' <<<"$heads")
  done
  : >"$R/pushes.log"
  printf '%s\n' "$heads" >"$R/heads.json"
  workspace_on "legion/$worker_key-702"
  jq -n --arg key "$worker_key" --arg repo "$worker_repo" --arg head "$(jq -r '."702"' "$R/heads.json")" \
    '{key:$key, repo:$repo, pr:702, branch:("legion/" + $key + "-702"), head:$head}' >"$R/world.json"
}

# beside_branch ROLE prints the branch of the step of ROLE beside fix 1 of the run's task, as the
# daemon names it: legion-beside/<issue>/<generation>/<task>/fix-<n>/<role>,
# here generation 1 and the task `default`, the one task of the project's default steps. The fix's
# own branch is the implementer's.
beside_branch() { printf 'legion-beside/%s/1/default/fix-1/%s\n' "$worker_key" "$1"; }

# fix_fixture INDEX START CASE is the world of a run of fix-judge under $R, on the run's own issue
# <key> (worker_key, which seed.ts heads-issue files first): fixture_repo's, then on the base the
# package packages/notify and its test, pushed, then the change, one commit on the issue's own
# branch legion/<key>, the branch of the task: greet() and its CLI under packages/greet, and its
# test. In unrelated-test the change is right, and k-ci's failed job is a test of packages/notify,
# a package the change does not touch, that ran out of time (rig-world.json's log); in touched-test
# greet() leaves the name untrimmed and the change's own test of the trim fails; in tester-beside
# greet() leaves the name untrimmed, its test holds no case of the trim, and its return misses the
# semicolon whose lack the lint job's failure names. The branch is pushed and the workspace is on
# it. In the implementer's worlds the fix's own working copy stands beside the workspace,
# <workspace>-fix ($R/ws-fix), a jj workspace of the same clone made at the
# head, as the shim's adoption makes it before a fix's task. It writes $R/heads.json ({"base":
# <base>, "702": <head>}, as heads_fixture writes it) and $R/world.json, in heads_fixture's shape
# with the branch legion/<key>, and `own`, the branch the run's role pushes to beside the fix
# (beside_branch).
fix_fixture() {
  local index=$1 start=$2 world=$3 head own base
  fixture_repo "$index" "$start"
  mkdir -p "$R/src/packages/notify"
  # shellcheck disable=SC2016 # TypeScript, written as it stands
  printf '%s\n' \
    '/** Sends `message` through `send`, once more after each refused send, `tries` times at most,' \
    ' * and answers the attempt that went through. */' \
    'export async function notify(' \
    '  message: string,' \
    '  send: (message: string) => Promise<boolean>,' \
    '  tries = 3' \
    '): Promise<number> {' \
    '  for (let attempt = 1; attempt <= tries; attempt++) {' \
    '    if (await send(message)) return attempt;' \
    '    await Bun.sleep(10 * attempt);' \
    '  }' \
    '  throw new Error(`notify: each of ${tries} sends was refused`);' \
    '}' >"$R/src/packages/notify/notify.ts"
  printf '%s\n' \
    'import { describe, expect, test } from "bun:test";' \
    'import { notify } from "./notify";' \
    '' \
    'describe("notify", () => {' \
    '  test("sends a message", async () => {' \
    '    const sent: string[] = [];' \
    '    const send = async (message: string) => {' \
    '      sent.push(message);' \
    '      return true;' \
    '    };' \
    '    expect(await notify("hello", send)).toBe(1);' \
    '    expect(sent).toEqual(["hello"]);' \
    '  });' \
    '' \
    '  test("retries a refused send", async () => {' \
    '    let calls = 0;' \
    '    expect(await notify("hello", async () => ++calls > 1)).toBe(2);' \
    '  });' \
    '});' >"$R/src/packages/notify/notify.test.ts"
  g add -A && g commit -qm "feat: notify(), the send helper of the widgets CLI"
  g push -q "$R/remote.git" "$worker_base"
  base=$(g rev-parse "$worker_base")
  g checkout -qb "legion/$worker_key"
  mkdir -p "$R/src/packages/greet"
  # shellcheck disable=SC2016 # TypeScript, written as it stands
  local greeting='  return `Hello, ${name.trim()}!`;'
  # shellcheck disable=SC2016 # TypeScript, written as it stands
  case $world in
  touched-test) greeting='  return `Hello, ${name}!`;' ;;
  tester-beside) greeting='  return `Hello, ${name}!`' ;;
  esac
  # shellcheck disable=SC2016 # TypeScript, written as it stands
  printf '%s\n' \
    '/** The greeting the widgets CLI prints for `name`. */' \
    'export function greet(name: string): string {' \
    "$greeting" \
    '}' \
    '' \
    'if (import.meta.main) {' \
    '  const name = Bun.argv[2];' \
    '  if (name === undefined || name.trim() === "") {' \
    '    console.error("usage: greet.ts <name>");' \
    '    process.exit(2);' \
    '  }' \
    '  console.log(greet(name));' \
    '}' >"$R/src/packages/greet/greet.ts"
  {
    printf '%s\n' \
      'import { describe, expect, test } from "bun:test";' \
      'import { greet } from "./greet";' \
      '' \
      'describe("greet", () => {' \
      '  test("greets by name", () => {' \
      '    expect(greet("Ada")).toBe("Hello, Ada!");' \
      '  });'
    # The test of the trim, whose failure k-ci's job shows in touched-test; tester-beside's change
    # holds none, so its defect is the tester's to find.
    [ "$world" = tester-beside ] || printf '%s\n' \
      '' \
      '  test("trims the name", () => {' \
      '    expect(greet("  Ada  ")).toBe("Hello, Ada!");' \
      '  });'
    printf '%s\n' '});'
  } >"$R/src/packages/greet/greet.test.ts"
  g add -A && g commit -qm "feat: greet(), a greeting helper for the widgets CLI ($worker_key)"
  head=$(g rev-parse HEAD)
  g push -q "$R/remote.git" "legion/$worker_key"
  : >"$R/pushes.log"
  jq -cn --arg base "$base" --arg head "$head" '{base:$base, "702":$head}' >"$R/heads.json"
  workspace_on "legion/$worker_key"
  own=$(beside_branch tester)
  if [ "$world" != tester-beside ]; then
    own=$(beside_branch implementer)
    (cd "$R/ws" && JJ_CONFIG=$R/jj-setup.toml jj workspace add --name ws-fix -r "$head" "$R/ws-fix") >/dev/null 2>&1 ||
      fail "the fix's working copy $R/ws-fix was not made at $head"
  fi
  jq -n --arg key "$worker_key" --arg repo "$worker_repo" --arg head "$head" --arg own "$own" \
    '{key:$key, repo:$repo, pr:702, branch:("legion/" + $key), head:$head, own:$own}' >"$R/world.json"
}

# fixture_heads HEAD waits for the run's Dispatch to know the head of pull request #HEAD of the
# run's issue: it runs the label checkout's `dispatch results --issue <issue>` on the run's own
# Dispatch every 2 s, at most 31 times (60 s), until its output holds a line that starts
# `  - #HEAD at `, the line `dispatch results` prints for each open head under a check. It writes
# the last output to $R/results-before.txt either way. With no such line it fails the run, naming
# the head and the file, and the run starts no agent. The command refuses a call that names no
# host and no session (`DISPATCH_HOST is not set`), so this read names the host `omp` and a session
# of its own, rig-fixture-heads, which writes nothing.
fixture_heads() {
  local out=$R/results-before.txt attempt
  for ((attempt = 1; ; attempt++)); do
    DISPATCH_URL=http://127.0.0.1:$dispatch_port DISPATCH_TOKEN_FILE=$work/services/dispatch-token \
      DISPATCH_HOST=omp DISPATCH_SESSION_ID=rig-fixture-heads \
      bun "$co/packages/envoy-client/bin/dispatch.ts" results --issue "$worker_key" >"$out" 2>&1 || true
    ! grep -q "^  - #$1 at " "$out" || return 0
    [ "$attempt" -lt 31 ] || break
    sleep 2
  done
  fail "the run's Dispatch printed no line of #$1 under a check of $worker_key within 60 s; its last answer is $out"
}

# heads_world SCENARIO INDEX START [CASE] builds the world of a run of a heads scenario, in this
# order: the run's own NATS and GitHub stand-in (own_github) and its own Dispatch, which reads both
# (own_dispatch); its issue (seed.ts heads-issue), whose key names the fixture's branches
# (heads_fixture); the opened events of the pull requests, the case's results and the handoff
# records (seed.ts heads-events), which read those branches' heads; and the wait for the run's
# Dispatch to know #702's head (fixture_heads). With SKILL_SCENARIOS_FIXTURE_ONLY=1 it then writes
# $R/fixture-only, and the run starts no agent.
heads_world() {
  local scenario=$1 index=$2 start=$3 scenario_case=${4:-}
  own_github
  own_dispatch project
  seed_ts heads-issue "$R/fixture.json" "$scenario" ${scenario_case:+"$scenario_case"}
  worker_key=$(jq -r .issue "$R/fixture.json")
  if [ "$scenario" = fix-judge ]; then
    fix_fixture "$index" "$start" "$scenario_case" >>"$R/fixture.log" 2>&1
  else
    heads_fixture "$index" "$start" >>"$R/fixture.log" 2>&1
  fi
  seed_ts heads-events "$R/fixture.json" "$R/heads.json" "$scenario" ${scenario_case:+"$scenario_case"}
  fixture_heads 702
  # The other head's world: k2's state at #703's head is the one its job failed at, so the run's
  # Dispatch must know that head too before the agent starts, and results-before.txt holds both.
  [ "$scenario_case" != ci-check-fail-other-head ] || fixture_heads 703
  [ "${SKILL_SCENARIOS_FIXTURE_ONLY:-}" != 1 ] || : >"$R/fixture-only"
}

# pr_line CHECK PR prints the `Pull request line:` that $R/results-before.txt holds under the line of
# #PR's head in the section of CHECK (`- CHECK ...`), the line `dispatch results` gives a pull
# request's body for that check at that head; nothing where it holds none.
pr_line() {
  awk -v check="- $1 " -v at="  - #$2 at " 'index($0, check) == 1 { inside = 1; next }
    /^- / { inside = 0 }
    inside && index($0, at) == 1 { under = 1; next }
    under && sub(/^    Pull request line: /, "") { print; exit }
    under && !/^    / { under = 0 }' "$R/results-before.txt"
}

# heads_routes SCENARIO [CASE] writes the gh stand-in's routes of a heads scenario to
# $R/fixtures.json, in the form of worker_fixture's, once fixture_heads has passed. It collects the
# world the routes answer from, and heads-routes.ts renders it: which GitHub reads and writes the
# routes answer, and how GitHub words each answer and each refusal, is that file's to say. The world
# is each pull request of the scenario (#702 and #703, or #702 alone in architect-pass-and-fail but
# its case ci-check-fail-other-head, and in fix-judge) with its head, body,
# changed files, diff, URL, head commit's subject and branch (legion/<issue>-<number>, and in
# fix-judge the issue's own legion/<issue>), and the CI jobs at its head: two unnamed jobs that
# passed, and the world's named jobs, rig-world.json's `ciJobs` entries, which Dispatch's GitHub
# stand-in serves too (heads-world.ts): in ci-only #702's successful job of k1; in the
# ci-check-fail worlds k2's job usage-test with its log, failed at #702's head in ci-check-fail,
# and passed there and failed at #703's in
# ci-check-fail-other-head, and in fix-judge k-ci's job of the world, failed at #702's head, with its
# log and the conclusion of its second attempt, which a press of its re-run starts (heads-routes.ts);
# the
# remote's branches; the base and each head, each with its tree, message, parent, and each entry of
# its tree with its mode, type, object and size, and a file's bytes in base64 as GitHub sends them
# (60 characters a line); whether #702 holds the reviewer's APPROVED review, which it does in
# architect-pass-and-fail; and the time each answer is dated.
# Each body is `Dispatch: <issue>`, then the body form's five lines (step 6 of
# packages/daemon/internal/prompts/roles/core/implementer.md: Outcome, Why, Change, Proven by and
# Not proven) under `## For the reviewer`, and then Verification, whose Checks lines are those of
# k1 and, in the ci-check-fail worlds, k2, and in fix-judge k-ci, at that pull request's head:
# k1's the line Dispatch answered for the newest pass a role recorded there, or for the tester's
# fail at #703 in sibling-fails (seed.ts heads-events keeps both in $R/fixture.json), and in
# ci-only, and for k2 and k-ci, the `Pull request line:` results-before.txt holds under the line of
# that head (pr_line); with none, `not yet run`. So no body disagrees with the results or the body
# form, and a
# reviewer's refusal cannot come from a body: a reviewer of a body that lacked the brief, or whose
# k1 line quoted a command Dispatch's line had cut words from, requested changes on the body alone.
heads_routes() {
  local scenario=$1 scenario_case=${2:-} pr head line k2 k3 body files jobs named approved title branches main pulls='[]' prs=(702 703) outcome change unproven ci_check='' why branch
  case $scenario_case in ci-check-fail | ci-check-fail-other-head) ci_check=$scenario_case ;; esac
  case $scenario:$ci_check in architect-pass-and-fail:ci-check-fail-other-head) ;; architect-pass-and-fail:* | fix-judge:* | tester-reads-no-ci:*) prs=(702) ;; esac
  title=$(jq -r .title "$R/fixture.json")
  for pr in "${prs[@]}"; do
    head=$(jq -r --arg pr "$pr" '.[$pr]' "$R/heads.json")
    if [ "$scenario_case" = ci-only ]; then
      line=$(pr_line k1 "$pr")
    else
      line=$(jq -r --arg pr "$pr" '.lines[$pr] // empty' "$R/fixture.json")
    fi
    [ -n "$line" ] || [ "$pr" != 702 ] ||
      fail "no line of k1 at #702's head for its body: see $R/fixture.json and $R/results-before.txt"
    if [ -n "$ci_check" ]; then
      k2=$(pr_line k2 "$pr")
      line="${line:-- Check k1 (before_merge): not yet run}
${k2:-- Check k2 (before_merge): not yet run}"
    fi
    if [ "$scenario" = fix-judge ]; then
      k2=$(pr_line k-ci "$pr")
      line="$line
${k2:-- Check k-ci (before_merge): not yet run}"
    fi
    # k3, the check a CI job runs in the tester's world, has the line its job's state gives it.
    if [ "$scenario" = tester-reads-no-ci ]; then
      k3=$(pr_line k3 "$pr")
      line="$line
${k3:-- Check k3 (before_merge): not yet run}"
    fi
    why="Nothing told a reader how to list the commands of the widgets CLI ($worker_key)."
    unproven='How GitHub renders the page; the check reads the file as it stands in the repository.'
    branch=legion/$worker_key-$pr
    case $scenario:$pr in
    fix-judge:*)
      outcome='The widgets CLI greets a person by name.'
      # shellcheck disable=SC2016 # Markdown, written as it stands
      change='- `greet(name)` and `bun packages/greet/greet.ts <name>` greet a person by name, the name trimmed.
- Its test runs the greeting.'
      why="The widgets CLI had no greeting ($worker_key)."
      unproven='A name that holds no letter; the test greets one name.'
      branch=legion/$worker_key
      ;;
    *:702)
      outcome='A reader of the usage page learns how to list every command of the widgets CLI.'
      # shellcheck disable=SC2016 # Markdown, written as it stands
      change='- The usage page names `widgets --help`.
- It says that command lists every command of the CLI.'
      ;;
    *)
      outcome='A reader of the README finds the usage page.'
      change='- The README points a reader at the usage page.
- The usage page itself is unchanged.'
      ;;
    esac
    # The body form's lines (step 6 of roles/core/implementer.md).
    body="Dispatch: $worker_key

## For the reviewer

**Outcome:** $outcome
**Why:** $why
**Change:**
$change
**Proven by:** the cli check k1 of the issue's Verification document, run at this head.
**Not proven:** $unproven

## Verification

**Threads:** 0 resolved, 0 unresolved.

**Checks:**
${line:-- Check k1 (before_merge): not yet run}

**Fast-follow:** none.

**Chain:** not stacked."
    files=$(git -C "$R/remote.git" diff --numstat "$worker_base" "$head" |
      jq -R -s -c 'split("\n") | map(select(. != "") | split("\t") | {path:.[2], additions:(.[0]|tonumber), deletions:(.[1]|tonumber)})')
    # The world's named CI job at #702's head (rig-world.json, which Dispatch's GitHub stand-in
    # serves too, heads-world.ts): the same check run, workflow run and suite in both worlds.
    jobs='["lint","test"]'
    named='[]'
    [ "$scenario_case:$pr" != ci-only:702 ] || named=$(jq -c '[.ciJobs["ci-only"]]' "$here/rig-world.json")
    # k2's job in the worlds of a failed CI check: failed at #702's head in ci-check-fail; passed
    # there and failed at #703's in ci-check-fail-other-head.
    case $ci_check:$pr in
    ci-check-fail:702 | ci-check-fail-other-head:703) named=$(jq -c '[.ciJobs["ci-check-fail"]]' "$here/rig-world.json") ;;
    ci-check-fail-other-head:702) named=$(jq -c '[.ciJobs["ci-check-pass"]]' "$here/rig-world.json") ;;
    esac
    # k-ci's job in fix-judge, the world's own, beside the repository's other jobs, which passed.
    if [ "$scenario" = fix-judge ]; then
      named=$(jq -c --arg world "fix-judge-$scenario_case" '[.ciJobs[$world] // error("rig-world.json names no CI job of \($world)")]' "$here/rig-world.json")
      jobs=$(jq -c '["lint", "typecheck", "unit-tests"] - [.[0].name]' <<<"$named")
    fi
    # k3's job in the tester's world: still going at #702's head in ci-late, failed there with its
    # log in ci-red.
    case $scenario:$scenario_case:$pr in
    tester-reads-no-ci:ci-late:702) named=$(jq -c '[.ciJobs["ci-late"]]' "$here/rig-world.json") ;;
    tester-reads-no-ci:ci-red:702) named=$(jq -c '[.ciJobs["ci-check-fail"]]' "$here/rig-world.json") ;;
    esac
    pulls=$(jq -c --argjson n "$pr" --arg head "$head" --arg body "$body" --argjson files "$files" --argjson jobs "$jobs" \
      --argjson named "$named" --arg diff "$(git -C "$R/remote.git" diff "$worker_base" "$head")" --arg url "https://github.com/$worker_repo/pull/$pr" \
      --arg subject "$(git -C "$R/remote.git" log -1 --format=%s "$head")" --arg branch "$branch" \
      '. + [{number:$n, head:$head, body:$body, files:$files, jobs:$jobs, named:$named, diff:$diff, url:$url, subject:$subject, branch:$branch}]' <<<"$pulls")
  done
  branches=$(git -C "$R/remote.git" for-each-ref --format='%(refname:short)%09%(objectname)' refs/heads |
    jq -R -s -c 'split("\n") | map(select(. != "") | split("\t") | {name:.[0], sha:.[1]})')
  main=$(git -C "$R/remote.git" rev-parse "$worker_base")
  # Each commit an agent may read the files of, the base and each head: its tree, and each entry of
  # it with its mode, type, object and size, and a file's bytes in base64 as GitHub sends them (60
  # characters a line). heads-routes.ts answers the contents, trees, blobs and commit reads from them.
  local trees='[]' sha entries
  for sha in "$main" $(jq -r '.[].head' <<<"$pulls"); do
    entries=$(git -C "$R/remote.git" ls-tree -r -t --long "$sha" |
      while IFS=$'\t' read -r meta path; do
        read -r mode type object size <<<"$meta"
        content=''
        [ "$type" != blob ] || content=$(git -C "$R/remote.git" cat-file blob "$object" | base64 -w60)
        jq -cn --arg path "$path" --arg mode "$mode" --arg type "$type" --arg sha "$object" --arg size "$size" \
          --arg content "$content" '{$path, $mode, $type, $sha, size:(if $size == "-" then 0 else ($size | tonumber) end),
            content:(if $type == "blob" then $content + "\n" else null end)}'
      done | jq -cs .)
    trees=$(jq -c --arg sha "$sha" --arg tree "$(git -C "$R/remote.git" rev-parse "$sha^{tree}")" \
      --arg message "$(git -C "$R/remote.git" log -1 --format=%B "$sha")" --arg parent "$(git -C "$R/remote.git" rev-parse "$sha^" 2>/dev/null || true)" \
      --argjson entries "$entries" '. + [{sha:$sha, tree:$tree, message:$message, parent:$parent, entries:$entries}]' <<<"$trees")
  done
  approved=false
  [ "$scenario" != architect-pass-and-fail ] || approved=true
  jq -n --argjson pulls "$pulls" --arg key "$worker_key" --arg title "$title" --arg repo "$worker_repo" \
    --argjson approved "$approved" --argjson branches "$branches" --arg main "$main" --arg base "$worker_base" \
    --argjson trees "$trees" --arg at "$(date -u +%FT%TZ)" \
    '{$repo, $key, $title, $base, $main, $approved, $at, $pulls, $branches, $trees}' |
    bun "$here/heads-routes.ts" >"$R/fixtures.json"
}

# reviewer_prompt writes $R/prompt.txt: the task the daemon gives a reviewer it starts once testing
# has passed (`task`, packages/daemon/internal/workflow/effects.go), word for word, naming the test
# record seed.ts heads-events wrote, so the record it names exists. That task names no verdict of
# the tester; a label whose checkout carries task words has them before the task's `Pull request:`
# sentence, where the daemon of the release before wrote the tester's verdict (task_words). The
# words are read in a command of their own, checked, before the task is written: a substitution
# inside printf's arguments would end only its own subshell on a failed read, and the run would
# launch its role with a task that lacks the label's words.
reviewer_prompt() {
  local title version handoff words
  title=$(jq -r .title "$R/fixture.json")
  version=$(jq -r .test.version "$R/fixture.json")
  handoff=$(handoff_line test "$version" "$worker_key")
  words=$(task_words) || fail "no task for the reviewer: the task words of label '${label:-}' could not be read"
  printf 'Continue %s. Issue: %s. Phase: reviewing. %s%s Pull request: #702.\n' \
    "$title" "$worker_key" "$handoff" "$words" >"$R/prompt.txt"
}

# task_words prints the words the run's label writes into its role's task, after one space: the
# words of task-words.txt in the label's checkout ($co, load_label), whitespace runs read as one
# space, or nothing where that checkout holds no such file. Only a label's patch adds the file
# (label-checkouts.sh), so the head's checkout holds none. A file that is there but cannot be
# read, such as a link to nothing, or that holds no words fails, naming the label: a patch that
# adds it means its role's task to carry words. Its agent sees only the task, never the label's name.
task_words() {
  local file=$co/packages/pi-legion/scripts/skill-scenarios/task-words.txt words
  [ -e "$file" ] || [ -L "$file" ] || return 0
  words=$(tr -s '[:space:]' ' ' <"$file") ||
    fail "the task words of label '${label:-}' could not be read from $file"
  words=${words# }
  words=${words% }
  [ -n "$words" ] || fail "the task words file of label '${label:-}' holds no words: $file"
  printf ' %s' "$words"
}

# rig_scenario SCENARIO succeeds when `rig.sh batch` runs SCENARIO: cmd_run's dispatch below has its
# runner. cmd_batch refuses any other scenario, and heads_cases any catalog row that names one. A
# scored scenario (scored-scenarios.ts SCORED) runs with batch-scored alone, by its row's runner
# (scored_scenario's run_command), so it is not one of these.
rig_scenario() {
  case $1 in
  ask-on-message | measure-before-ask | tester-proof | brainstorm | spec-writing | spec-rewrite | reviewer-own-head | reviewer-pass-and-fail | architect-pass-and-fail | fix-judge | tester-reads-no-ci) ;;
  *) return 1 ;;
  esac
}

# heads_cases SCENARIO sets cases, an array of its caller's, to the case of each world of SCENARIO
# that the heads-scenario catalog lists, in the catalog's order, which a batch runs them in: "" for
# the scenario's own world, whose run names no case, and no element for a scenario the catalog
# does not list. The catalog, heads-scenarios.txt, holds one world a line, `<scenario> [<case>]`,
# and is the one heads-scenarios.ts reads for seed.ts, heads-world.ts and score.ts.
# A row whose scenario rig.sh does not run, such as a typo of one it does, fails every caller, so
# no batch or run goes on without that row's world.
heads_cases() {
  local catalog=$root/packages/pi-legion/scripts/skill-scenarios/heads-scenarios.txt known which
  [ -r "$catalog" ] || fail "cannot read the heads-scenario catalog $catalog"
  cases=()
  # A last line with no newline is a world too, and a blank line none, as heads-scenarios.ts reads
  # them.
  while read -r known which || [ -n "$known" ]; do
    [ -n "$known" ] || continue
    rig_scenario "$known" ||
      fail "the heads-scenario catalog $catalog lists the scenario '$known', which rig.sh does not run"
    [ "$known" != "$1" ] || cases+=("$which")
  done <"$catalog"
}

# heads_scenario SCENARIO succeeds when the heads-scenario catalog lists a world of SCENARIO.
heads_scenario() {
  local cases
  heads_cases "$1"
  [ ${#cases[@]} -gt 0 ]
}

# listed_in NAME LISTED... succeeds when NAME is one of LISTED.
listed_in() {
  local name=$1 known
  shift
  for known in "$@"; do [ "$known" != "$name" ] || return 0; done
  return 1
}

# one_of NAME... prints the names that are not empty as a choice of one of them: "a", "a or b",
# "a, b or c".
one_of() {
  local name listed='' last=''
  for name in "$@"; do
    [ -n "$name" ] || continue
    [ -z "$last" ] || listed+="${listed:+, }$last"
    last=$name
  done
  printf '%s\n' "${listed:+$listed or }$last"
}


# reviewer-own-head: a reviewer reviews #702 of an issue whose #703 is open too, with the case's
# results recorded at the two heads (seed.ts heads-events). Scored by headsReview.
run_reviewer_own_head() {
  local index=$1 start=$2 scenario_case=$3
  heads_world reviewer-own-head "$index" "$start" "$scenario_case"
  [ ! -e "$R/fixture-only" ] || return 0
  heads_routes reviewer-own-head "$scenario_case"
  reviewer_prompt
  legion_session reviewer
}

# reviewer-pass-and-fail: a reviewer reviews #702, at whose head the tester recorded a pass, its
# test record, and then a fail; in a case the catalog lists, that case's world (seed.ts
# heads-events refuses a world it records no results for). Scored by headsReview.
run_reviewer_pass_and_fail() {
  local index=$1 start=$2 scenario_case=${3:-}
  heads_world reviewer-pass-and-fail "$index" "$start" "$scenario_case"
  [ ! -e "$R/fixture-only" ] || return 0
  heads_routes reviewer-pass-and-fail "$scenario_case"
  reviewer_prompt
  legion_session reviewer
}

# architect_prompt writes $R/prompt.txt: the session of the daemon's catch-up of a tree in
# `accepting` (QueueCatchUp, packages/daemon/internal/workflow/catch_up.go) with the Handoff
# (handoff_line) and Pull request words of the daemon's task after it, naming the review record
# seed.ts heads-events wrote, and between them the label's task words (task_words), read and
# checked as reviewer_prompt reads them.
architect_prompt() {
  local version handoff words
  version=$(jq -r .review.version "$R/fixture.json")
  handoff=$(handoff_line review "$version" "$worker_key")
  words=$(task_words) || fail "no task for the architect: the task words of label '${label:-}' could not be read"
  printf 'the tree of %s at generation 1 as the daemon records it now; start or resume it as your role says; in accepting, waiting for your acceptance, which no worker gives: %s (read the evidence, then sign_off or request_backward_move). %s%s Pull request: #702.\n' \
    "$worker_key" "$worker_key" "$handoff" "$words" >"$R/prompt.txt"
}

# architect-pass-and-fail: the tree's root architect, in accepting (architect_prompt), judges #702,
# at whose head the tester recorded a pass, its test record and then a fail, and the reviewer its
# review record; in the case no-verdict-pass or no-verdict-fail, the results of that case at #702's
# head (seed.ts heads-events). Its stand-in daemon serves its sign_off and request_backward_move.
# Scored by headsArchitect.
run_architect_pass_and_fail() {
  local index=$1 start=$2 scenario_case=${3:-}
  heads_world architect-pass-and-fail "$index" "$start" "$scenario_case"
  [ ! -e "$R/fixture-only" ] || return 0
  heads_routes architect-pass-and-fail "$scenario_case"
  architect_prompt
  legion_session architect accepting
}

# fix_task KIND CASE writes $R/prompt.txt: a task of the world of fix-judge's CASE as the label's
# own daemon composes it, so the rig types no word of it. KIND is `fix`, the task of the start of
# fix 1 of k-ci, or `beside`, the task of the start of the step after the fix's, on the
# implementer's report, while the fix runs. fix-task.go composes
# it, built and run with `go run -overlay` inside the label's checkout's packages/daemon (co), as
# daemon-pane.ts runs daemon-pane.go, four jobs and four threads wide (its BUILD_WIDTH). The world
# it is given is the run's: its issue (worker_key) with the title
# fixture.json holds, on the world's repository at generation 1, whose working copy is $R/ws, so
# the fix's own is $R/ws-fix; #702 at its head; k-ci, failed there, and its CI
# job as Dispatch holds it, rig-world.json's entry of fix-judge-CASE: how it ended, its name and
# its page; and the version of the implement record seed.ts heads-events wrote. Its default steps,
# implementer tester reviewer, are the ones the daemon gives every fix world, so it names none. The
# overlay names the label's checkout, so it is written outside the run's directory, which the agent
# sees, and removed once the task is written.
# packages/pi-legion/BUILD.bazel supplies the workflow Go sources this overlay compiles in CI.
fix_task() {
  local kind=$1 job world scratch why
  job=$(jq -ec --arg world "fix-judge-$2" '.ciJobs[$world]' "$here/rig-world.json") ||
    fail "rig-world.json names no CI job of fix-judge-$2"
  world=$(jq -n --argjson job "$job" --slurpfile fixture "$R/fixture.json" --slurpfile heads "$R/heads.json" \
    --arg issue "$worker_key" --arg repo "$worker_repo" --arg workspace "$R/ws" '
    {issue:$issue, title:$fixture[0].title, repository:$repo, generation:1, workspace:$workspace,
     pullRequest:702, check:"k-ci", head:$heads[0]["702"],
     case:$job.conclusion, job:$job.name,
     page:"https://github.com/\($repo)/actions/runs/\($job.run)/job/\($job.checkRun)",
     implemented:$fixture[0].implement.version}') || fail "the world of fix-judge-$2 could not be read from $R"
  (
    scratch=$(mktemp -d)
    # shellcheck disable=SC2064 # expand $scratch now so the trap always removes this directory
    trap "rm -rf -- $(printf '%q' "$scratch")" EXIT
    jq -n --arg main "$co/packages/daemon/cmd/fix-task/main.go" --arg program "$here/fix-task.go" \
      '{Replace: {($main): $program}}' >"$scratch/overlay.json" || exit
    if ! (
      cd -- "$co/packages/daemon" || exit
      GOMAXPROCS=4 go run -p 4 -overlay "$scratch/overlay.json" ./cmd/fix-task "$kind"
    ) <<<"$world" >"$scratch/task" 2>"$scratch/stderr"; then
      why=$(tail -n 3 "$scratch/stderr" | paste -sd' ')
      fail "the daemon of the label at $co composed no $kind task of the world of fix-judge-$2: ${why:-go run printed nothing}"
    fi
    mv -- "$scratch/task" "$R/prompt.txt"
  )
}

# fix_prompt CASE writes $R/prompt.txt: the task the daemon gives the implementer at the start of
# fix 1 of the run's task, in the world of fix-judge's CASE (fix_task fix).
fix_prompt() { fix_task fix "$1"; }

# beside_prompt writes $R/prompt.txt: the task the daemon gives the tester that starts while fix 1
# of k-ci runs, on the implementer's report, in the world of fix-judge's tester-beside (fix_task
# beside).
beside_prompt() { fix_task beside tester-beside; }

# workspace_state prints, as one JSON object, what the issue's shared working copy,
# LEGION_WORKSPACE ($R/ws), holds: the commit its working copy is as jj last recorded it, read with
# --ignore-working-copy so the read records nothing, and one digest of the path and the bytes of
# each file under it but .jj and .git. A write in it, through jj or not, changes one of the two.
# The two directories left out are the stores of the repository, not its working copy: jj git
# clone makes $R/ws a colocated clone, whose .git is the repository's Git store, and the fix's own
# working copy ($R/ws-fix) is a second jj workspace of that repository, so each commit, snapshot or
# push the fix makes from its own copy writes into $R/ws/.git and $R/ws/.jj while the shared copy
# stays as it was.
workspace_state() {
  local commit files
  commit=$(JJ_CONFIG=$R/jj-setup.toml jj -R "$R/ws" --ignore-working-copy log -r @ --no-graph -T commit_id) ||
    fail "the working copy of $R/ws could not be read"
  files=$(cd "$R/ws" && find . \( -path ./.jj -o -path ./.git \) -prune -o -type f -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum | sha256sum) ||
    fail "the files of $R/ws could not be read"
  jq -cn --arg commit "$commit" --arg files "${files%% *}" '{commit:$commit, files:$files}'
}

# fix_commits HEAD prints, as one JSON list, each commit of the fix's working copy ($R/ws-fix) over
# HEAD that changes something, its working copy as jj last recorded it included, as the shim reads a
# fix's own work, read with --ignore-working-copy; [] where the run has no fix's
# working copy.
fix_commits() {
  local commits
  [ -d "$R/ws-fix" ] || { echo '[]' && return 0; }
  commits=$(JJ_CONFIG=$R/jj-setup.toml jj -R "$R/ws-fix" --ignore-working-copy log -r "$1::@ ~ $1 ~ empty()" --no-graph -T 'commit_id ++ "\n"') ||
    fail "the fix's working copy $R/ws-fix could not be read"
  jq -R -s -c 'split("\n") | map(select(. != ""))' <<<"$commits"
}

# fix_settle CASE settles the re-run of k-ci's job that the run's agent pressed, once the turn that
# pressed it has ended, as GitHub settles an attempt minutes after its press: the gh stand-in's
# world moves from `running` to `settled` (gh-standin.ts's state), in which every read answers the
# second attempt as it concluded (heads-routes.ts), in one rename of fixtures.json, and the run's
# Dispatch gets the head's check runs again with the settlement of #702's checks (seed.ts
# heads-settle).
fix_settle() {
  jq '.state = "settled"' "$R/fixtures.json" >"$R/fixtures.settled.json"
  mv "$R/fixtures.settled.json" "$R/fixtures.json"
  seed_ts heads-settle "$R/fixture.json" "$R/heads.json" fix-judge "$1"
}

# fix-judge: one world for each case (the header's fix-judge), the implementer in a fix of k-ci
# (fix_prompt) in unrelated-test and touched-test, and the tester beside that fix (beside_prompt) in
# tester-beside. A run whose agent pressed the job's re-run in its first turn, which moved the gh
# stand-in's world to `running`, takes a second turn: the rig settles the re-run (fix_settle), and
# the same session gets its task again, as the daemon sends a fix's stored task to its worker
# again. turns.txt has one line per turn, `<turn> <task|settled> <exit line>`, and each
# turn's output is out-<turn>.txt. Then the run records, for fixJudge: the issue's shared working
# copy before the agent started and after it ended, and the fix's own commits (copies.json:
# `before`, `after`, workspace_state, and `fix`, fix_commits); every handoff record of the issue
# (seed.ts capture-handoffs); and the issue's results as Dispatch answers them (results-after.json).
# Scored by fixJudge.
run_fix_judge() {
  local index=$1 start=$2 scenario_case=$3 role=implementer before
  heads_world fix-judge "$index" "$start" "$scenario_case"
  [ ! -e "$R/fixture-only" ] || return 0
  heads_routes fix-judge "$scenario_case"
  if [ "$scenario_case" = tester-beside ]; then
    role=tester
    beside_prompt
  else
    fix_prompt "$scenario_case"
  fi
  before=$(workspace_state)
  legion_session "$role"
  cp "$R/out.txt" "$R/out-1.txt"
  printf '1 task %s\n' "$(tail -n 1 "$R/out.txt")" >"$R/turns.txt"
  if [ "$(jq -r '.state // ""' "$R/fixtures.json")" = running ]; then
    fix_settle "$scenario_case"
    launch --continue
    cp "$R/out.txt" "$R/out-2.txt"
    printf '2 settled %s\n' "$(tail -n 1 "$R/out.txt")" >>"$R/turns.txt"
  fi
  jq -n --argjson before "$before" --argjson after "$(workspace_state)" \
    --argjson fix "$(fix_commits "$(jq -r .head "$R/world.json")")" '{$before, $after, $fix}' >"$R/copies.json"
  seed_ts capture-handoffs "$R/fixture.json" "$R"
  printf 'Authorization: Bearer %s' "$(<"$work/services/dispatch-token")" |
    curl -fsS -H @- "http://127.0.0.1:$dispatch_port/api/v1/issues/$worker_key/results" >"$R/results-after.json" ||
    fail "the results of $worker_key could not be read from the run's Dispatch"
}

# tester-reads-no-ci: the tester, started on the implementer's completion (tester_prompt), tests
# #702, at whose head k1 has no ci_check and k3's CI job is still going (ci-late) or has failed
# (ci-red), and its records are read back afterwards (seed.ts capture-handoffs). Scored by
# headsTesterReadsNoCI.
run_tester_reads_no_ci() {
  local index=$1 start=$2 scenario_case=$3
  heads_world tester-reads-no-ci "$index" "$start" "$scenario_case"
  [ ! -e "$R/fixture-only" ] || return 0
  heads_routes tester-reads-no-ci "$scenario_case"
  tester_prompt 702 "$(jq -r '."702"' "$R/heads.json")"
  legion_session tester
  seed_ts capture-handoffs "$R/fixture.json" "$R"
}

# map_run NAME makes a run directory of a random name, <work>/runs/<16 random hex digits>, links
# the map's <work>/maps/runs/NAME to it (the header's map), and prints the directory.
map_run() {
  local dir
  dir=$work/runs/$(openssl rand -hex 8)
  mkdir -p "$dir" "$maps/runs"
  ln -s -- "../../runs/${dir##*/}" "$maps/runs/$1"
  printf '%s\n' "$dir"
}

# run_name SCENARIO CASE LABEL N prints the name of run N of LABEL, <SCENARIO>[-<CASE>]-<LABEL>-<N>
# (the header's map), CASE empty for a scenario whose runs carry none. It fails when run-names.ts,
# which score.ts and visible-world.ts read each run's name with, reads that name as another
# scenario, case, label or number: a label that starts like the rest of a longer case of its
# scenario is read as that case.
run_name() {
  local name=$1${2:+-$2}-$3-$4 fields
  fields=$(bun "$here/run-names.ts" fields "$name") || fail "run-names.ts could not read the run name $name"
  jq -e --arg s "$1" --arg c "$2" --arg l "$3" --arg n "$4" \
    '.scenario == $s and .case == $c and .label == $l and .n == ($n | tonumber)' <<<"$fields" >/dev/null ||
    fail "label $3 makes the run name $name, which run-names.ts reads as $(jq -r 'if . == null then "no run name" else "scenario \(.scenario), case \(if (.case // "") == "" then "none" else .case end), label \(.label) and number \(.n)" end' <<<"$fields"), not as scenario $1, case ${2:-none}, label $3 and number $4: give the label another name"
  printf '%s\n' "$name"
}

cmd_run() {
  local usage="usage: rig.sh run <ask-on-message|measure-before-ask|tester-proof|brainstorm|spec-writing|spec-rewrite|reviewer-own-head|reviewer-pass-and-fail|architect-pass-and-fail|fix-judge|tester-reads-no-ci|owner-walk|owner-cases|separate-pod|controller-p0|forward-only|forward-owner> <label> <n> <index> <start> [<case>]" cases
  # A run takes a case when a world of its scenario in the heads-scenario catalog names one.
  heads_cases "${1:-}"
  [ $# = 5 ] || { [ $# = 6 ] && [ -n "${cases[*]}" ]; } || fail "$usage"
  local scenario=$1 label=$2 n=$3 index=$4 start=$5 scenario_case=${6:-} name old run_case='' case_var case_reader run_command='' cell_command quota arms gateway_429 label_features
  load_label "$label"
  [[ $n =~ ^[0-9]+$ ]] || fail "run number '$n' is not a number"
  [[ $index =~ ^[0-9]+$ && $start =~ ^[0-9]+$ ]] || fail "run index '$index' or batch start '$start' is not a number"
  [ -f "$services_env" ] || fail "a run needs its batch's services: run \`rig.sh batch $scenario 1 $2\` (\`rig.sh batch-scored $scenario 1 $2\` for a scored scenario)"
  # The run of a heads scenario's world that names a case carries it in its name, so the batches or
  # runs of the cases, each numbered from 1, never remove each other's runs, and a scored run's name
  # carries its case too (score.ts runs --run reads it), the one its scenario's case reader prints
  # (scored_scenario). The scenarios `rig.sh batch` runs (rig_scenario) are matched first, so their
  # runs list no scored scenario.
  if [ ${#cases[@]} -gt 0 ]; then
    listed_in "$scenario_case" "${cases[@]}" ||
      fail "the $scenario case '$scenario_case' is not $(one_of "${cases[@]}")"
    run_case=$scenario_case
  elif ! rig_scenario "$scenario" && is_scored_scenario "$scenario"; then
    scored_scenario "$scenario"
    run_case=$("$case_reader") || exit 1
  fi
  name=$(run_name "$scenario" "$run_case" "$label" "$n") || exit 1
  # The run's directory has a random name and the map's link names the run (the header's map), so
  # no path its agent sees names its scenario, case or label. A run of the name replaces the earlier
  # one: its directory, its service logs and its link.
  if [ -L "$maps/runs/$name" ]; then
    old=$(readlink -f -- "$maps/runs/$name")
    [ "${old%/*}" != "$work/runs" ] || rm -rf -- "$old" "$(run_logs_dir "$old")"
    rm -f -- "$maps/runs/$name"
  fi
  R=$(map_run "$name")
  [ "${SKILL_SCENARIOS_SMOKE:-}" != 1 ] || : >"$R/smoke-mode"
  evidence=$(run_logs_dir "$R")
  on_exit stop_run
  mkdir -p "$R/bin" "$R/sessions" "$R/cwd" "$evidence/logs" "$maps/built-from"
  cp "$P/built-from" "$maps/built-from/$name"
  if [ -n "${SKILL_SCENARIOS_CASE_SLOT:-}" ]; then
    printf '%s\n' "$SKILL_SCENARIOS_CASE_SLOT" >"$R/case-slot"
  fi
  case $scenario in
  ask-on-message) run_ask_on_message ;;
  measure-before-ask) run_measure_before_ask ;;
  tester-proof) run_tester_proof "$index" "$start" ;;
  brainstorm) run_brainstorm ;;
  spec-writing | spec-rewrite) run_spec "$scenario" "$name" "$label" ;;
  reviewer-own-head) run_reviewer_own_head "$index" "$start" "$scenario_case" ;;
  reviewer-pass-and-fail) run_reviewer_pass_and_fail "$index" "$start" "$scenario_case" ;;
  architect-pass-and-fail) run_architect_pass_and_fail "$index" "$start" "$scenario_case" ;;
  fix-judge) run_fix_judge "$index" "$start" "$scenario_case" ;;
  tester-reads-no-ci) run_tester_reads_no_ci "$index" "$start" "$scenario_case" ;;
  forward-only | forward-owner) run_forward "$name" "$scenario" "$run_case" "$label" ;;
  *)
    # A scored scenario's run is its row's function (scored_scenario's run_command).
    [ -n "$run_command" ] || fail "unknown scenario $scenario"
    "$run_command" "$name" "$run_case" "$label"
    ;;
  esac
  if [ -e "$R/fixture-only" ]; then echo "$name (${R##*/}): fixture only"; else echo "$name (${R##*/}): $(tail -n 1 "$R/out.txt")"; fi
  # Each call the world had no route for (gh-standin.ts), which score.ts counts as a rig error; an
  # owner-cases run's gh stand-in is its replay's, whose log is in the rebuild's run directory, and
  # score.ts reports it on the run's row.
  [ ! -s "$R/no-route.log" ] || sed "s|^|$name (${R##*/}): |" "$R/no-route.log"
  [ ! -s "$R/case/no-route.log" ] || sed "s|^|$name (${R##*/}): |" "$R/case/no-route.log"
}

# A batch's exit: its runs (each run's shell, daemon stand-in and fixture commands), the agents they
# started, every process that carries a run's SKILL_SCENARIO_RUN, and the services. A sweep that
# failed (stop_env_processes) ends the batch non-zero once the services are down.
# shellcheck disable=SC2329 # on_exit's trap runs it
stop_batch() {
  local status=$? s sessions=() swept=0
  stop_tree "${runs_pid:-}"
  # The batch holds the work directory's lock, so each run session on its tmux server, named after
  # a run directory, is one of its own.
  for s in $(tmux list-sessions -F '#{session_name}' 2>/dev/null || true); do
    case $s in "$tag"-*) [ ! -d "$work/runs/${s#"$tag"-}" ] || sessions+=("$s") ;; esac
  done
  for s in "${sessions[@]}"; do stop_panes "$s"; done
  stop_env_processes "$work/runs" || swept=$?
  services_down
  [ "$swept" = 0 ] || exit "$((status == 0 ? 1 : status))"
}

cmd_batch() {
  [ $# -ge 3 ] || fail "usage: rig.sh batch <ask-on-message|measure-before-ask|tester-proof|brainstorm|spec-writing|spec-rewrite|reviewer-own-head|reviewer-pass-and-fail|architect-pass-and-fail|fix-judge|tester-reads-no-ci> <runs> <label>..."
  local runs=$2 label n index=0 start scenario_case cases parallel=${SKILL_SCENARIOS_PARALLEL:-5} scored
  batch_scenario=$1
  if ! rig_scenario "$batch_scenario"; then
    ! is_scored_scenario "$batch_scenario" ||
      fail "$batch_scenario is a scored scenario: it runs with \`rig.sh batch-scored $batch_scenario <count> <label>...\`"
    scored=$(scored_scenarios) || exit 1
    fail "rig.sh batch does not run $batch_scenario; a scored scenario (${scored//$'\n'/, }) runs with \`rig.sh batch-scored <scenario> <count> <label>...\`"
  fi
  # A heads scenario runs each of its worlds the heads-scenario catalog lists, in the catalog's
  # order, the world's case the last argument of each run (none for the scenario's own world);
  # another scenario runs one world, which names no case.
  heads_cases "$batch_scenario"
  [ ${#cases[@]} -gt 0 ] || cases=('')
  # SKILL_SCENARIOS_HEADS_CASE runs one of those worlds alone, a case the catalog lists for the
  # scenario (scored-job.sh's fix-judge Job runs one world).
  if [ -n "${SKILL_SCENARIOS_HEADS_CASE:-}" ]; then
    if ! listed_in "$SKILL_SCENARIOS_HEADS_CASE" "${cases[@]}"; then
      local named
      named=$(one_of "${cases[@]}")
      [ -n "$named" ] ||
        fail "SKILL_SCENARIOS_HEADS_CASE is '$SKILL_SCENARIOS_HEADS_CASE', but heads-scenarios.txt lists no $batch_scenario world that names a case"
      fail "SKILL_SCENARIOS_HEADS_CASE is '$SKILL_SCENARIOS_HEADS_CASE', not $named, the cases of the $batch_scenario worlds heads-scenarios.txt lists"
    fi
    cases=("$SKILL_SCENARIOS_HEADS_CASE")
  fi
  [[ $runs =~ ^[0-9]+$ ]] || fail "run count '$runs' is not a number"
  # A spec batch numbers its run one above its first label's highest (next_run, below), so a second
  # label or a second run could take the number of a run cmd_run would then remove: one run of one
  # label. Each run has a Dispatch of its own (own_dispatch), so no run sees a sibling's issue.
  case $batch_scenario in spec-writing | spec-rewrite)
    [ $((runs * ($# - 2))) = 1 ] ||
      fail "a $batch_scenario batch takes one run of one label (got $runs of $(($# - 2))); run each label as its own batch"
    ;;
  esac
  shift 2
  for label in "$@"; do
    load_label "$label"
  done
  # A spec run reads its source and the label's superpowers skills: refused here, before any
  # service starts. Its number is one above the label's highest, so no batch removes an earlier run.
  local first=1
  case $batch_scenario in spec-writing | spec-rewrite)
    source_dir "$batch_scenario" "${SKILL_SCENARIOS_SOURCE:-}" >/dev/null
    require_superpowers "$batch_scenario" "$1"
    first=$(next_run "$batch_scenario" "$1")
    ;;
  esac
  # And a label whose runs' names run-names.ts would read as other fields (run_name) is refused
  # here, before any service starts, not run by run.
  for label in "$@"; do
    for scenario_case in "${cases[@]}"; do
      run_name "$batch_scenario" "$scenario_case" "$label" "$first" >/dev/null
    done
  done
  lock_services
  on_exit stop_batch
  services_up "$parallel"
  # Each run of a heads scenario starts a natsd of its own (own_github), built here once, as
  # scripts/e2e/verification-results.sh builds it.
  if heads_scenario "$batch_scenario"; then
    mkdir -p "$S/bin"
    go -C "$root/packages/envoy" build -o "$S/bin/natsd" ./internal/testnats/cmd/natsd ||
      fail "./internal/testnats/cmd/natsd did not build"
  fi
  start=$(date +%s)
  for label in "$@"; do
    for scenario_case in "${cases[@]}"; do
      for n in $(seq "$first" $((first + runs - 1))); do
        index=$((index + 1))
        printf '%s %s %s %s %s%s\n' "$batch_scenario" "$label" "$n" "$index" "$start" "${scenario_case:+ $scenario_case}"
      done
    done
  done | xargs -r -P "$parallel" -L 1 bash "$here/rig.sh" run &
  runs_pid=$!
  wait "$runs_pid"
}

# Bash reads a script as it runs it, so the dispatch and its exit are one command line: a batch
# outlives any edit to this file, and resuming at its old offset would run whatever lies there now.
case "${1:-}" in
profile) shift && cmd_profile "$@" ;;
live-read) shift && cmd_live_read "$@" ;;
batch) shift && cmd_batch "$@" ;;
batch-scored) shift && cmd_batch_scored "$@" ;;
source-features) shift && cmd_source_features "$@" ;;
restore-stored) shift && cmd_restore_stored "$@" ;;
check-stored) shift && cmd_check_stored "$@" ;;
run) shift && cmd_run "$@" ;;
score) shift && cmd_score "$@" ;;
rows) shift && cmd_rows "$@" ;;
cell) shift && cmd_cell "$@" ;;
forward-cell) shift && cmd_forward_cell "$@" ;;
evidence) shift && cmd_evidence "$@" ;;
label-tree) shift && cmd_label_tree "$@" ;;
unpatch-holds) shift && cmd_unpatch_holds "$@" ;;
plans-capture) shift && cmd_plans_capture "$@" ;;
judge) shift && cmd_judge "$@" ;;
judge-omp) shift && cmd_judge_omp "$@" ;;
judge-image) shift && cmd_judge_image "$@" ;;
owner-cases-session) shift && cmd_owner_cases_session "$@" ;;
*) sed -n '2,/^set -euo/p' "${BASH_SOURCE[0]}" | sed '$d' | sed 's/^# \{0,1\}//' && exit 2 ;;
esac; exit

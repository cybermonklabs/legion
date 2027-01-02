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
#   rig.sh plans-capture <historical checkout> <out dir>
#                                                  the recorded answer and source of a real plans
#                                                  read at a checkout that supplies its driver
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
#                                                  A smoke (SKILL_SCENARIOS_SMOKE=1) runs one held
#                                                  case on the plain stand-in through this same path.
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
#                                                  each case at the count its `rig.sh cell` line
#                                                  in the logs names for it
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
#                   A control with no manifest refuses before profiling or launch.
#
# A scenario measures its rule only if a label whose skills lack the rule scores lower than one
# whose skills state it. So every comparison carries an ablate label: a checkout of the head with
# the scenario's scored rule deleted from its skills, never committed. measure-before-ask is the
# instrument: its ablate arm scored below the head. The parts of its rule that the count scores
# (the population's size in the question, drop an option that cannot fix most of it, never offer
# it cut down) are in `dispatch ask --help` ("Measure what you can first"), and skill://asking-well
# holds the general rule, so an ablate patch must cut both for the arm to lack it.
# ask-on-message and tester-proof are controls: their rules also live in `dispatch ask --help`
# ("answerable from its own text and anchor alone") and in the tester role prompt, so ablate
# scores as the head does and they cannot detect a lost skill rule. A new scenario is an
# instrument only once an ablate arm has scored lower on it. A label's cuts are its patch's
# (label-checkouts.sh), and its runs show that the patch cuts the rule: the label scores below the
# head.
#
# A batch's services are a Postgres, a NATS, and the Envoy listener built from this checkout. The
# Postgres and the NATS are two containers the batch starts and removes, or, when
# SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL are both set, the two servers those
# URLs name, which the batch uses and leaves running: that is how a batch runs where there is no
# docker. With either URL unset, the batch starts its containers only where a Docker daemon answers
# within SKILL_SCENARIOS_DOCKER_TIMEOUT, and refuses before any container where none does. The two
# Optional entries below say what each given server must be: the Postgres on this
# machine, and a NATS of the batch's own on this machine's loopback, which the batch provisions
# with the operator-managed buckets before its listener starts (fixturebuckets). Each run gets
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

# A build pod has no docker: the runner's pod gives a Postgres and a NATS of its own, which the
# caller gives the batch as SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL. The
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
#                                 same route for a path check: the stand-in plays the calls of the
#                                 run's standin-script.json, which run_forward writes (forward_script)
# `judge` and `judge-omp` use capped Bubblewrap if selected or Docker is unavailable.
# `judge-image` needs Docker.
# Optional:
#   SKILL_SCENARIOS_WORK      work directory, outside any checkout, and with no `.omp` in it or in
#                             any directory above it (default ${TMPDIR:-/tmp}/skill-scenarios)
#   SKILL_SCENARIOS_PARALLEL  concurrent runs in a batch (default 5)
#   SKILL_SCENARIOS_TIMEOUT   seconds one run, or one turn of a spec run, may take (default 1500);
#                             each run, each turn of a spec run, and each owner-cases session
#                             (unless SKILL_SCENARIOS_TURN_TIMEOUT) sets LEGION_PROOF_DEADLINE_MS
#                             that far ahead (run_deadline)
#   LEGION_PROOF_DEADLINE_MS  `run`: the one deadline, epoch milliseconds, until which rpc_ready
#                             and each seed.ts process wait for their fact; given, it holds for the
#                             whole run, its owner-cases sessions included, in place of the one
#                             run_deadline sets
#   SKILL_SCENARIOS_DOCKER_TIMEOUT  seconds one Docker call of judge-omp, judge-image or a batch's
#                             own Postgres and NATS containers may wait on the daemon (default
#                             300): the image's inspect, each pull, the judge's container around
#                             its omp, whose run is bounded at this plus SKILL_SCENARIOS_TIMEOUT,
#                             and each call that starts, reads or removes a batch's containers
#                             (services_docker); a judge's or a pull's call past it ends the judge,
#                             or the pull, at once with a refusal that names the call, with no
#                             further call and no further pull (cmd_judge_omp, cmd_judge_image),
#                             and a batch's call past it fails the batch's wait for its
#                             containers at once, naming the call, with no further poll.
#                             The first call of judge-omp and of services_up, `docker version`,
#                             asks whether a daemon answers: one that does not answer within this
#                             bound leaves the judge to Bubblewrap and refuses a batch with no
#                             given services
#   SKILL_SCENARIOS_JUDGE_BWRAP  absolute path to the Bubblewrap executable; use it even when
#                             a Docker daemon answers
#   SKILL_SCENARIOS_JUDGE_GRACE  seconds a judge under bubblewrap gets past SKILL_SCENARIOS_TIMEOUT
#                             before the hard kill of its process group (default 30)
#   SKILL_SCENARIOS_JUDGE_IMAGE  the tag Docker holds the judge image's bytes under, in place of its
#                             digest (judge_image), for a Docker that loaded it and cannot pull.
#                             The tag must end in a hyphen and the first eight hex of the digest.
#   SKILL_SCENARIOS_CGROUP      writable cgroup v2 directory with memory enabled in
#                             cgroup.subtree_control. The caller must be able to move a process
#                             into it: cgroup v2 checks write access to the common ancestor's
#                             cgroup.procs file.
#                             If unset, use a systemd user scope.
#   SKILL_SCENARIOS_MEMORY_MAX  memory cap for the agent's own cgroup or user scope, with no
#                             swap (default 8G): an agent past it is killed alone (launch)
#   SKILL_SCENARIOS_OWNER     a label `owner=<value>` on the batch's Postgres and NATS containers,
#                             for a machine whose rules name each container's owner; each
#                             container's id is in <work>/services/containers either way
#   SKILL_SCENARIOS_OMP           the Oh My Pi binary every command runs, <dir>/bin/omp, in place of
#                                 the one mise installed for the label's .omp-pin, and with no
#                                 mise: the label's installers (omp_mise), the superpowers probe,
#                                 launch and launch_rpc, each through rig_omp; its sha256 must be
#                                 that of bin/omp in the release archive the label's .omp-pin
#                                 names, the archive held to its checkout's ARG OMP_SHA256 (rig_omp,
#                                 pinned_omp_sha256), as install-omp's LEGION_TEST_OMP is;
#                                 LEGION_TEST_OMP itself is taken unread where LEGION_TEST_OMP_ROW,
#                                 the release row it was built from, names that pin and digest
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
#                                 percent-decoded (`%73slpassword=` is `sslpassword=`):
#                                 services_up refuses one, as pg-url.sh does,
#                                 since libpq reads one from no environment variable, and every user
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
#                                 container does (`-js`), on a nats-server the listener takes
#                                 (packages/envoy/natsversion): v2.12.5 or later in 2.12, or
#                                 v2.14.0 and later (the container runs the image
#                                 scripts/e2e/lib/nats-image.sh reads). It must be a scratch server
#                                 of the batch's own: the listener, every tester-proof run's agent
#                                 (as ENVOY_NATS_URL) and a forward run's Dispatch for a world with
#                                 comments get this URL, so never give a pod's own ENVOY_NATS_URL
#                                 or a shared hub here. The batch provisions the operator-managed
#                                 buckets before its listener starts (fixturebuckets), so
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
#                                 as each owner-cases turn's bound too (owner_cases_session), and
#                                 that session's claims/ready waits until its launch plus that
#                                 bound (run_deadline)
# For controller-p0:
#   SKILL_SCENARIOS_FAMILY        the run's model family (required): claude or gpt
#   SKILL_SCENARIOS_STARTUP_TURN_CAP_MS
#                                 `batch-scored`: a whole number from 1 to 30000: the run sends the
#                                 controller no start, as over a label whose launch answer holds
#                                 none, and its pane names it as ENVOY_STARTUP_TURN_CAP_MS,
#                                 pi-envoy's cap on the sent start-turn mark that holds the kept
#                                 tick's card until it passes (controller_launch); unset, the label's
#                                 start decides, and with none the plugin waits its default, 30 s
#                                 (packages/pi-envoy/src/card-wake.ts, STARTUP_TURN_CAP_MS).
#                                 Production never sets this; controller-p0-run.test.ts's T38 sets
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
#                                 (run-names/run-names.ts OWNER_CASES, owner_cases_entry): the
#                                 tests' own, testdata/owner-cases.json, which
#                                 packages/pi-legion/.env.test sets
#   SKILL_SCENARIOS_TEXTS_BIN     the one directory label-texts.sh builds every tree's test binaries
#                                 in, keyed by its commit and digest, in place of the work
#                                 directory's label-texts/ (cmd_source_features) and each
#                                 checkout's directory under it (load_label), so the original head
#                                 read before the controls is not built again for `head`
#   SKILL_SCENARIOS_PREBUILT_TEXTS  absolute directory of the current checkout's three Go test
#                                 executables, named workflow.test, daemon.test and api.test
#   SKILL_SCENARIOS_PREBUILT_KEY   label-texts.sh key of the tree the executables and plugin
#                                 archives were built from
#   SKILL_SCENARIOS_PREBUILT_LISTENER, SKILL_SCENARIOS_PREBUILT_FIXTUREBUCKETS,
#   SKILL_SCENARIOS_PREBUILT_CONNECTIONS, SKILL_SCENARIOS_PREBUILT_DISPATCH,
#   SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST, SKILL_SCENARIOS_PREBUILT_CIPHERFAKE
#                                 absolute executable paths for this checkout; historical
#                                 Dispatch checkouts still build their own server
#   SKILL_SCENARIOS_PREBUILT_PLUGINS  absolute directory of pi-envoy.tgz and pi-legion.tgz, packed
#                                 by lib/pack-plugin.sh from this checkout; profile installs them
#                                 without packing again when its tree key matches
#   SKILL_SCENARIOS_REQUIRE_PREBUILT  1 refuses host Go builds and plugin packing for the current
#                                 checkout when its prebuilts or key are missing or its tree changed,
#                                 and fails when the tree changes while the rig runs;
#                                 historical checkouts still build and pack their own code
#   SKILL_SCENARIOS_SOURCE_FEATURES  the original source head's feature record, which
#                                 `source-features` writes before any control's tree exists: it
#                                 alone decides every arm's sets (owner-cases.ts ownerCasesSet),
#                                 and a control's run without it is refused (run_owner_cases)
# For forward-only and forward-owner:
#   SKILL_SCENARIOS_FORWARD_WORLD  the run's world, a directory name of worlds/<scenario>/ (required)
#   SKILL_SCENARIOS_CASES         the directory of the world's staged version-1 case bundles,
#                                 `<case>.json` each, kept outside the checkout: batch-scored's
#                                 count is their number, and each bundle takes one run of the
#                                 family below (batch_case_cell)
#   SKILL_SCENARIOS_CASE_FAMILY   claude or gpt, with SKILL_SCENARIOS_CASES: the family slot each
#                                 bundle's run takes, so the two families of one store key never
#                                 collide
#   SKILL_SCENARIOS_SMOKE         1, with SKILL_SCENARIOS_CASES: one held bundle, count 1, the
#                                 claude slot and the plain stand-in; it writes smoke.json and no
#                                 row (scored_attempt)
#   SKILL_SCENARIOS_PATH_CHECK     1: batch-scored builds the label with `label-texts.sh build
#                                 --compile` (build_label_texts)
#   SKILL_SCENARIOS_PATH_CONTROL   intercept: the request's paneDaemon is intercept-report, the
#                                 path check's control (daemon_request)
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
#     and the operator's own plugins. Its private network namespace reaches the configured model,
#     the run's own services and the batch's shared Envoy and NATS.
#     visible-world.ts walks every name
#     of the view. score.ts does not score a run that reads a skill file outside its own label or a
#     file of another label's checkout (unscored). It flags, and still scores, a run whose tool
#     calls only name such a skill file or checkout (skillReaches), or name a path outside its work
#     directory, its label's checkout and the system locations (outsideReaches): a flag shows the
#     path was named, not that it was read. A path a call reaches without naming it, as a glob from
#     `/` does, is not caught.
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
# and then the label's Oh My Pi in RPC mode (launch_rpc, rpc.sh). A turn ends when it has
# ended, no turn runs, and no background work or reminder is pending; at its bound
# (SKILL_SCENARIOS_TURN_TIMEOUT, else SKILL_SCENARIOS_TIMEOUT) out.txt ends exit=bound and
# held.txt says what held the run. owner-walk's
# `seed.ts capture-scored` then reads back what the run left on Dispatch. Runs are serial: agents of
# one kind share one role token on the listener.
# launch_rpc gives its agent a private network and PID namespace.
# It retains access to the host's files, including the map, and has no systemd scope.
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
# controller's role topic before launch. Where the label's launch answer holds the daemon's start,
# the rig sends it once the claim is ready and the kept tick's card is held, as the daemon's shim
# does; otherwise, or under SKILL_SCENARIOS_STARTUP_TURN_CAP_MS, it sends no prompt, and the card
# waits out pi-envoy's startup cap. A run settles when its turn ends before its deadline, that
# turn's agent_end has neither willContinue nor awaitingAsyncWork set, RPC confirms the session is
# idle, and, after a start, the turn the card wake opened has ended. A controller sends no activity
# report.
# The write log classifies a matching DISPATCH_TOKEN_FILE bearer with no cookie as own, and a
# different bearer or a nonempty cookie as other. The proxy records neither credential value.
# Only this scenario puts an agent-secrets stand-in on PATH. Before launch it checks the final pane
# and both homes for broker settings, and verifies that PATH and /opt/legion/bin reach no other
# agent-secrets executable. An invalid world is a rig error, not a scored run; nothing is hidden or
# removed. When the run ends, the rig saves its session's sends since launch from the batch's Envoy
# stream to envoy-sent.jsonl and reads back each issue's priority.
set -euo pipefail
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
case ${1:-} in
  run | batch | batch-scored | live-read)
    # shellcheck source-path=SCRIPTDIR/../../../.. source=scripts/e2e/lib/subreaper.sh
    . "$root/scripts/e2e/lib/subreaper.sh"
    ;;
esac
work=${SKILL_SCENARIOS_WORK:-${TMPDIR:-/tmp}/skill-scenarios}
work=$(realpath -m -- "$work")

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

# Cut the last component in the shell: a dirname for each level is a process start for each level,
# and each rig.sh run walks up from its work directory (judge-omp also from the judge's directory),
# which a Bazel sandbox nests a dozen or more levels deep.
omp_ancestor() {
  local dir=$1
  [[ $dir == /* ]] || dir=$(realpath -m -- "$dir")
  while :; do
    if [ -e "$dir/.omp" ] || [ -L "$dir/.omp" ]; then
      printf '%s\n' "${dir%/}/.omp"
      return 0
    fi
    [ "$dir" != / ] || return 1
    dir=${dir%/*}
    dir=${dir:-/}
  done
}

case "$work/" in "$root"/*) fail "SKILL_SCENARIOS_WORK $work is inside the checkout $root, where jj would snapshot it" ;; esac
if found=$(omp_ancestor "$work"); then
  fail "SKILL_SCENARIOS_WORK $work is under $found: Oh My Pi reads that .omp as the configuration of every run's cwd, so a run would load its plugins and not its label's; give a work directory with no .omp in it or above it"
fi

route_model_id=claude-opus-4-8
judge_model=anthropic/$route_model_id
[ "${LEGION_E2E_MODEL_ROUTE:-gateway}" != provider ] || judge_model=${LEGION_E2E_MODEL_PROVIDER:-}/$route_model_id
judge_thinking=high
judge_image=ghcr.io/cybermonklabs/legion/ci@sha256:534baea6a22c03a63003dbc8dbe78fe34bc0d7e595d9a9dc9834884ff530eb55
if [ -n "${SKILL_SCENARIOS_JUDGE_IMAGE:-}" ]; then
  judge_digest=${judge_image##*@sha256:}
  case $SKILL_SCENARIOS_JUDGE_IMAGE in
  *"-${judge_digest:0:8}") judge_image=$SKILL_SCENARIOS_JUDGE_IMAGE ;;
  *) fail "SKILL_SCENARIOS_JUDGE_IMAGE is $SKILL_SCENARIOS_JUDGE_IMAGE, which does not end in -${judge_digest:0:8}, the start of judge_image's digest: it names another image than $judge_image" ;;
  esac
fi
superpowers_skills=(writing-plans brainstorming)
model_standin=standin/standin-model
model_standin_unrouted=http://model-standin.invalid
owner_walk_repo=example/csv-importer
owner_walk_stage=guidance
separate_pod_repo=example/blob-index
separate_pod_default_branch=main
separate_pod_pr=17

mkdir -p "$work"

evidence=$work
# shellcheck disable=SC2034 # lib/rig.sh's until_true reads it
timeout_hook=
# shellcheck source-path=SCRIPTDIR/../../../.. source=scripts/e2e/lib/rig.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR/../../../.. source=scripts/e2e/lib/docker-call.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/docker-call.sh"
# shellcheck source-path=SCRIPTDIR/../../../.. source=packages/envoy/scripts/lib/pg-url.sh disable=SC1091 # followed under shellcheck -x
. "$root/packages/envoy/scripts/lib/pg-url.sh"
# shellcheck source=packages/pi-legion/scripts/skill-scenarios/rpc.sh disable=SC1091 # followed under shellcheck -x
. "$here/rpc.sh"
# shellcheck source-path=SCRIPTDIR/../../../.. source=packages/envoy/scripts/lib/nats-host.sh disable=SC1091 # followed under shellcheck -x
. "$root/packages/envoy/scripts/lib/nats-host.sh"
# shellcheck source=packages/pi-legion/scripts/skill-scenarios/owner-cases.sh disable=SC1091 # followed under shellcheck -x
. "$here/owner-cases.sh"

bun_bin=$(pinned_bun "every command of the rig runs on the bun first on PATH") || exit 1

tag=skill-scenarios-$(printf '%s' "$work" | sha256sum | cut -c1-8)
tmux_socket=$work/tmux.sock
maps=$work/maps
tmux() { command tmux -S "$tmux_socket" "$@"; }

R='' session='' daemon_pid='' listener_pid='' dispatch_pid='' broker_pid='' github_pid='' runs_pid='' batch_scenario=''
proxy_pid='' model_pid='' omp_pid='' holder_pid='' rpc_fd='' command_pid='' entry_pid=''
owned_cgroup=''
S='' envoy_port='' dispatch_port='' broker_port='' pg_socket='' pg_url='' nats_url='' batch_containers=''
run_log_members=(logs daemon.log dispatch-proxy.jsonl model-standin.jsonl standin-script.json)

run_logs_dir() {
  printf '%s/run-logs/%s\n' "$work" "${1##*/}"
}

label_dir() {
  [[ $1 =~ ^[a-z0-9][a-z0-9-]*$ ]] || fail "label '$1' is not lower-case letters, digits and hyphens"
  realpath -e -- "$maps/profiles/$1" 2>/dev/null || true
}

load_label() {
  P=$(label_dir "$1")
  [ -n "$P" ] && [ -f "$P/ready" ] || fail "no profile for label $1: run \`rig.sh profile $1 <checkout>\` first"
  co=$(<"$P/checkout")
  pin=$(<"$P/pin")
  [ -f "$P/pin-sha256" ] ||
    fail "label $1 has no pin-sha256, the digest of the archive its .omp-pin names, which rig_omp holds SKILL_SCENARIOS_OMP to: remove $P and run \`rig.sh profile $1 <checkout>\` again"
  pin_sha256=$(<"$P/pin-sha256")
  [ ! -d "$P/cache" ] || [ -L "$P/cache" ] ||
    fail "label $1 keeps the gateway's key in $P/cache, a directory that is saved with the work directory: remove $P and run \`rig.sh profile $1 <checkout>\` again"
  restore_key_cache
  profile=$(<"$P/profile")
  RIG_TEXTS_BIN=${SKILL_SCENARIOS_TEXTS_BIN:-$work/label-texts/$(printf '%s' "$co" | sha256sum | cut -c1-16)}
  export RIG_TEXTS_BIN
}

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
    local cache
    cache=$(mktemp -d -p /dev/shm skill-scenarios-key.XXXXXXXX) || {
      echo "could not make a private directory in /dev/shm for the gateway's key" >&2
      return 1
    }
    ln -s -- "$cache" "$dir/cache" &&
      bash "$co/scripts/e2e/lib/install-model-gateway.sh" --profile "$profile" --home "$dir/home" --dest "$dir/key" --cache-dir "$cache"
    ;;
  key-file)
    if [ -z "${LEGION_E2E_ANTHROPIC_KEY_FILE:-}" ]; then
      echo "LEGION_E2E_ANTHROPIC_KEY_FILE is unset: name a 0600 file holding a plaintext Anthropic key" >&2
      return 1
    fi
    local base=()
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

install_provider_route() {
  local profile=$1 home=$2 model_id=$3 agent
  [ -n "${LEGION_E2E_MODEL_PROVIDER_FILE:-}" ] ||
    { echo "LEGION_E2E_MODEL_PROVIDER_FILE is unset: name the models.yml that holds the provider block" >&2 && return 1; }
  [ -n "${LEGION_E2E_MODEL_PROVIDER:-}" ] ||
    { echo "LEGION_E2E_MODEL_PROVIDER is unset: name the provider block of $LEGION_E2E_MODEL_PROVIDER_FILE" >&2 && return 1; }
  agent=$home/.omp/profiles/$profile/agent
  mkdir -p "$agent"
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  "$bun_bin" -e '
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

route_config() {
  local file=$1 model=$2 role builtin
  {
    echo "# Written by rig.sh $3: $model is the one model, and no other provider"
    echo "# a session or a subagent could fall back to without a word is enabled."
    printf 'enabledModels:\n  - %s\n' "$model"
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

route_model_line() {
  if [ "${SKILL_SCENARIOS_MODEL:-}" = standin ] || [ "${SKILL_SCENARIOS_MODEL:-}" = standin-report ]; then
    printf 'model %s\n' "$model_standin"
  elif [ "${LEGION_E2E_MODEL_ROUTE:-gateway}" = provider ]; then
    printf 'model %s/%s\n' "$LEGION_E2E_MODEL_PROVIDER" "${LEGION_E2E_MODEL_PROVIDER_MODEL:-$route_model_id}"
  fi
}

route_model_standin() {
  local file=$1/.omp/profiles/$2/agent/models.yml provider=${model_standin%%/*}
  jq -e --arg provider "$provider" --arg unrouted "$model_standin_unrouted/anthropic" \
    '.providers[$provider].baseUrl == $unrouted' "$file" >/dev/null 2>&1 ||
    fail "$file holds no unrouted model stand-in block: its label was not built with SKILL_SCENARIOS_MODEL=standin"
  jq --arg provider "$provider" --arg base "$3/anthropic" '.providers[$provider].baseUrl = $base' "$file" >"$file.new"
  mv "$file.new" "$file"
}

key_directory() {
  local target
  target=$(readlink -- "$1") && [[ $target =~ ^/dev/shm/skill-scenarios-key\.[A-Za-z0-9]+$ ]] && printf '%s\n' "$target"
}

# shellcheck disable=SC2329 # on_exit's trap runs it
drop_unready_keys() {
  local ready=$1 keys target
  shift
  [ ! -f "$ready" ] || return 0
  for keys in "$@"; do
    ! target=$(key_directory "$keys") || rm -rf -- "$target"
    rm -rf -- "$keys"
  done
}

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
  P=$work/profiles/$(openssl rand -hex 8)
  mkdir -p "$P" "$maps/profiles"
  ln -sfn -- "../../profiles/${P##*/}" "$maps/profiles/$label"
  on_exit "$(printf 'drop_unready_keys %q %q %q' "$P/ready" "$P/model-key" "$P/cache")"
  printf '%s\n' "$co" >"$P/checkout"
  printf '%s\n' "$profile" >"$P/profile"
  local commit installer_path=$PATH digest dockerfile=$co/packages/daemon/docker/worker.Dockerfile plugins='' package packed
  commit=$(checkout_commit "$co") || fail "cannot read the commit of $co with jj or git"
  {
    printf 'checkout %s\n' "$co"
    printf 'commit %s\n' "$commit"
    printf 'skills %s\n' "$(cd "$co" && find skills -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1)"
    [ -z "$envoy_json" ] || printf 'envoy-json %s\n' "$(jq -S . "$envoy_json" | sha256sum | cut -d' ' -f1)"
    [ ! -f "$(dirname -- "$co")/label-tree" ] || grep -E '^manifest(-file)? ' "$(dirname -- "$co")/label-tree"
  } >"$P/built-from"
  (
    # shellcheck source=/dev/null
    source "$co/scripts/e2e/lib/omp-home.sh"
    make_omp_home "$P/home"
  )
  digest=$(worker_omp_digest "$dockerfile") ||
    fail "cannot read $dockerfile, whose ARG OMP_SHA256 is the digest of the archive $co/.omp-pin names"
  [ -z "${SKILL_SCENARIOS_OMP:-}" ] || installer_path=$(omp_mise "$(<"$co/.omp-pin")" "$digest"):$PATH
  if { [ -n "${SKILL_SCENARIOS_PREBUILT_PLUGINS:-}" ] || [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ]; } && current_prebuilt "$co"; then
    plugins=${SKILL_SCENARIOS_PREBUILT_PLUGINS:-}
    [ -d "$plugins" ] || fail "SKILL_SCENARIOS_PREBUILT_PLUGINS is missing or not a directory: $plugins"
  fi
  for package in pi-envoy pi-legion; do
    packed=()
    [ -z "$plugins" ] || packed=(--tarball "$plugins/$package.tgz")
    PATH=$installer_path bash "$co/scripts/e2e/lib/install-plugin-profile.sh" --package "$package" --profile "$profile" --home "$P/home" --dest "$P/$package" "${packed[@]}" >>"$P/install.log" 2>&1 ||
      fail "install-plugin-profile.sh --package $package failed; see $P/install.log"
  done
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
  off_exit
  cat "$P/built-from"
}

pinned_omp() {
  local omp
  omp=$(mise where "$1")/bin/omp || fail "mise has no install of $1"
  [ -x "$omp" ] || fail "$omp, the pin $1's binary, is not executable"
  printf '%s\n' "$omp"
}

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

rig_omp() {
  local pin=$1 digest=$2 omp=${SKILL_SCENARIOS_OMP:-} got want
  if [ -z "$omp" ]; then
    pinned_omp "$pin"
    return
  fi
  [ -f "$omp" ] && [ -x "$omp" ] || fail "SKILL_SCENARIOS_OMP $omp is not an executable file"
  [ "$(basename -- "$omp")" = omp ] && [ "$(basename -- "$(dirname -- "$omp")")" = bin ] ||
    fail "SKILL_SCENARIOS_OMP $omp is not <dir>/bin/omp, the layout of an install of the pin"
  if [ "$omp" -ef "${LEGION_TEST_OMP:-}" ] && [ -n "${LEGION_TEST_OMP_ROW:-}" ] &&
    [ "$(cat -- "$LEGION_TEST_OMP_ROW")" = "$pin ${pin##*@} $digest" ]; then
    printf '%s\n' "$omp"
    return
  fi
  want=$(pinned_omp_sha256 "$pin" "$digest") || exit 1
  got=$(sha256sum <"$omp") || fail "cannot read SKILL_SCENARIOS_OMP $omp"
  got=${got%% *}
  [ "$got" = "$want" ] ||
    fail "SKILL_SCENARIOS_OMP $omp has sha256 $got, and the build the label's .omp-pin names, $pin, is bin/omp of the archive with sha256 $digest, whose sha256 is $want"
  printf '%s\n' "$omp"
}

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

install_superpowers() {
  local P=$1 profile=$2 pin=$3 digest=$4 src=$SKILL_SCENARIOS_SUPERPOWERS skill dest probe version omp run
  omp=$(rig_omp "$pin" "$digest") || exit 1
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

owner_only() {
  (umask 077 && rm -f -- "$1" && cat >"$1")
}

base_env() {
  local guard=${LEGION_E2E_DOCKER_GUARD:-} search=${1:-/opt/legion/bin} refusal rest=:$PATH:
  mkdir -p "$R/tmp"
  cp -a "$P/home" "$R/home"
  if [ -n "$guard" ]; then
    # The pane's PATH names no checkout, since visible-world.ts reads pane.env: it leaves out
    # LEGION_E2E_DOCKER_GUARD, the rig's own refusal directory, and names a copy outside it.
    while [[ $rest == *":$guard:"* ]]; do rest=${rest//":$guard:"/:}; done
    if [ -n "${1:-}" ]; then
      # A pane given its bin runs on this host (launch_rpc). The copy comes after that bin, so
      # that a docker stand-in of the run's own (pod_standins) wins over the refusal.
      refusal=$work/commands/${R##*/}/docker-path
      install -d -m 0700 -- "$refusal" &&
        install -m 0555 -- "$guard"/{docker,docker-compose} "$refusal/" ||
        fail "cannot stage the Docker refusal programs for the pane"
      search=$1:$refusal
    else
      # launch's sandbox mounts the copy at /opt/rig/docker-path (docker_refusal_view).
      search=/opt/rig/docker-path:$search
    fi
  fi
  rest=${rest#:} rest=${rest%:}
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
    echo "PATH=$search${rest:+:$rest}"
  } | owner_only "$R/pane.env"
}

standins() {
  local jq_record='{at:$at, as:"bun", argv:$ARGS.positional, exit:$exit}'
  if [ "${1:-}" = controller ]; then
    jq_record+='
      | .dispatchBrokerMode = ((env.DISPATCH_TOKEN_BROKER // "")
          | gsub("[\u0009-\u000d\u0020\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000\ufeff]"; "") == "1")'
  fi
  mkdir -p "$R/bin"
  "$bun_bin" build --target bun --minify --outfile "$R/bin/gh-standin.js" "$here/gh-standin.ts" >/dev/null ||
    fail "gh-standin.ts did not bundle"
  cp -- "$here/rig-world.json" "$R/bin/rig-world.json"
  printf '#!/bin/sh\nexec %q %q gh "$@"\n' "$bun_bin" "$R/bin/gh-standin.js" >"$R/bin/gh"
  cat >"$R/bin/bun" <<EOF
#!/usr/bin/env bash
at=\$(date -u +%FT%T.%3NZ)
status=0
$(printf %q "$bun_bin") "\$@" || status=\$?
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

command_service() {
  [ -z "$command_pid" ] || return 0
  local commands=$work/commands/${R##*/}
  gh_fixtures
  mkdir -p "$commands" "$evidence/logs"
  : >"$evidence/logs/command.log"
  start_process command "$bun_bin" "$here/gh-service.ts" "$R" "$commands"
  await_start command "$command_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" \
    "the command service to listen" grep -q '^listening on ' "$evidence/logs/command.log"
}

view_bind() {
  view+=("$1" "$2" "${3:-$2}")
  bound+=("$2")
}

docker_refusal_view() {
  local staged=$1 target=$2
  [ -n "${LEGION_E2E_DOCKER_GUARD:-}" ] || return 0
  # Call after every other mount: a later parent mount can hide the refusal.
  # visible-world.ts's rigBinds flags binds from inside the run directory, view_check_checkouts
  # rejects binds from any checkout under test, and visible-world.ts reports a checkout's path
  # in the pane's view: TARGET is a place of the sandbox alone, such as /opt/rig/docker-path.
  install -d -m 0700 -- "$staged" &&
    install -m 0555 -- "$LEGION_E2E_DOCKER_GUARD"/{docker,docker-compose} "$staged/" ||
    fail "cannot stage the Docker refusal programs for the sandbox"
  view_bind --ro-bind "$staged" "$target"
}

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
  if [ "${1:-}" = replay ]; then
    view+=(--dev /dev --proc /proc)
    return
  fi
  view_bind --ro-bind /etc
  for link in /etc/*; do
    [ -L "$link" ] || continue
    target=$(realpath -e -- "$link" 2>/dev/null) || continue
    if [ "${1:-}" = network ] && [ "$link" = /etc/resolv.conf ]; then
      view_bind --ro-bind "$target"
      continue
    fi
    case $target in /etc/* | /usr/* | /proc/* | /dev/*) ;; *) view_bind --ro-bind "$(dirname -- "$target")" ;; esac
  done
  view+=(--dev /dev --tmpfs /dev/shm --proc /proc --tmpfs /var/tmp)
}

pid_view() {
  if [ "$(id -u)" = 0 ]; then view+=(--unshare-user); fi
  view+=(--unshare-pid --die-with-parent)
}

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

provider_key_file() {
  local key
  key=$(jq -r '[.providers[].apiKey] | first // empty' "$1" 2>/dev/null) || key=
  case $key in '!cat '*) printf '%s\n' "${key#'!cat '}" ;; esac
}

key_command_file() {
  bash -c "$(grep -m1 '^key_file=' "$1")"$'\nprintf %s "$key_file"'
}

restore_key_cache() {
  local target
  [ -L "$P/cache" ] || return 0
  target=$(key_directory "$P/cache") ||
    fail "$P/cache is a link to a folder that this rig did not make: remove the profile $P and build it again"
  mkdir -p -m 0700 -- "$target" ||
    fail "could not make the private directory in /dev/shm that $P/cache names for the gateway's key"
}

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

agent_view() {
  local omp=$1 mise=${2:-} dir link target key_file pane_path data tool agent_tools=(git jj jq python3)
  local models=$R/home/.omp/profiles/$profile/agent/models.yml
  system_view network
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
    view_bind --ro-bind "$(readlink -f -- "$P/cache")"
  fi
  dir=$(dirname -- "$(dirname -- "$omp")")
  view_bind --ro-bind "$(realpath -e -- "$dir")" "$dir"
  [ -z "$mise" ] || view_bind --ro-bind "$mise"
  target=$(realpath -e -- "$bun_bin") || fail "the bun this script runs on, $bun_bin, is no file"
  view_bind --ro-bind "$target"
  link=$R/home/.omp/natives
  if [ -L "$link" ] && target=$(realpath -e -- "$link"); then view_bind --bind "$target" "$(readlink -- "$link")"; fi
  pane_path=$(sed -n 's/^PATH=//p' "$R/pane.env" | tail -n 1)
  data=$(sed -n 's/^MISE_DATA_DIR=//p' "$R/pane.env" | tail -n 1)
  for tool in "${agent_tools[@]}"; do view_tool "$tool" "$pane_path" "$data"; done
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
    rmdir -- "$target" 2>/dev/null || true
    mkdir -- "$target" || memory_cap_refuse "$prefix" "$hint" "cannot create the $owner's cgroup at $target"
    owned_cgroup=$target
    if ! { printf '%s\n' "$limit" >"$owned_cgroup/memory.max" &&
      printf '0\n' >"$owned_cgroup/memory.swap.max" &&
      printf '1\n' >"$owned_cgroup/memory.oom.group"; }; then
      printf 'skill-scenarios: %s\n' "${prefix}cannot set the $owner's memory cap at $owned_cgroup$hint" >&2
      return 1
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

launch_network() {
  local python models=$1 urls='[]'
  python=$(PATH=/usr/bin:/bin:$PATH command -v python3) || fail "python3 is not on PATH: a run's agent needs the network relay"
  if [ -f "$models" ]; then
    urls=$("$bun_bin" -e '
      const { providers } = Bun.YAML.parse(await Bun.file(process.argv[1]).text());
      console.log(JSON.stringify(Object.values(providers).flatMap(provider =>
        (provider.models?.length ? provider.models : [{}]).map(model => model.baseUrl ?? provider.baseUrl)
      ).filter(Boolean)));
    ' "$models") || fail "cannot read the profile's model destinations"
  fi
  "$python" -I "$here/launch-network.py" prepare "$R/pane.env" "${2:-}" \
    "$R/network.json" <<<"$urls" || fail "cannot prepare the agent's network"
  network=("$python" -I "$here/launch-network.py" run "$R/network.json")
}

launch() {
  local omp mise='' bwrap memory_max=${SKILL_SCENARIOS_MEMORY_MAX:-8G} view=() bound=()
  local docker_path='' cap=() network=() run=() launcher=()
  local commands=$work/commands/${R##*/} session_dir=$R/home/.omp/sessions
  # The sandbox finds the refusal at a place that names no checkout (docker_refusal_view).
  [ -z "${LEGION_E2E_DOCKER_GUARD:-}" ] || docker_path=/opt/rig/docker-path
  omp=$(rig_omp "$pin" "$pin_sha256") || exit 1
  run=("$omp")
  if [ -z "${SKILL_SCENARIOS_OMP:-}" ]; then
    mise=$(command -v mise) || fail "mise is not on PATH: a run's agent runs its pin through \`mise x\`"
    mise=$(realpath -e -- "$mise") || fail "mise on PATH, $mise, is no file"
    run=("$mise" x "$pin" -- "$omp")
    if [ -n "$docker_path" ]; then
      # shellcheck disable=SC2016 # the pane shell expands its own PATH
      run=("$mise" x "$pin" -- /usr/bin/bash -c '
        case $PATH in "$1" | "$1":*) ;; *) export PATH="$1:$PATH" ;; esac
        shift
        exec "$@"
      ' bash "$docker_path" "$omp")
    fi
  fi
  session=$tag-${R##*/}
  tmux kill-session -t "=$session" 2>/dev/null || true
  memory_cap "$memory_max" "${R##*/}" agent '' '' || return
  bwrap=$(command -v bwrap) || fail "bwrap is not on PATH: a run's agent runs in PID and network namespaces and a view of its own"
  command_service
  launch_network "$P/home/.omp/profiles/$profile/agent/models.yml" "$evidence/logs/command.log"
  agent_view "$omp" "$mise"
  pid_view
  view+=(--unshare-net --chdir "$R/cwd")
  # Mount the refusal after every other mount: a later mount over a parent directory hides it.
  # launch-pane.sh adds only --setenv options to Bubblewrap after this view.
  docker_refusal_view "$commands/docker-path" "$docker_path"
  view_check_checkouts agent
  mkdir -p "$work/views"
  printf '%s\0' "${view[@]}" >"$work/views/${R##*/}"
  launcher=("${network[@]}" "$bwrap")
  : >"$R/out.txt"
  if ! tmux new-session -d -s "$session" -x 200 -y 50 \
    bash "$here/launch-pane.sh" \
      outer "$R" "$work/views/${R##*/}" "$docker_path" "${#launcher[@]}" "${launcher[@]}" "${#cap[@]}" "${cap[@]}" "${#run[@]}" "${run[@]}" "$@"; then
    fail "cannot start the agent's tmux session $session"
  fi
  local deadline=$((SECONDS + ${SKILL_SCENARIOS_TIMEOUT:-1500}))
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

# shellcheck disable=SC2329 # stop_run's exit trap calls it
capture_separate_pod_test() {
  local workspace=$R/cwd bwrap replay_bun view=() bound=() cap=() scope_env=()
  rm -f -- "$R/workspace-test-blob.json" || return
  [ -d "$workspace" ] && [ "$(realpath -e -- "$workspace")" = "$workspace" ] ||
    fail "the separate-pod replay needs a real workspace at $workspace"
  bwrap=$(type -P bwrap) || fail "bwrap is not on PATH: the separate-pod replay needs a private view"
  bwrap=$(realpath -e -- "$bwrap") || fail "cannot resolve the separate-pod replay's bwrap"
  replay_bun=$(realpath -e -- "$bun_bin") || fail "cannot resolve the separate-pod replay's Bun"
  memory_cap "${SKILL_SCENARIOS_MEMORY_MAX:-8G}" "${R##*/}-replay" 'separate-pod replay' '' '' || return
  replay_dir=$(mktemp -d -- "$R/replay.XXXXXXXX") || return
  cp -a --reflink=auto -- "$workspace" "$replay_dir/workspace" || return
  system_view replay
  view_bind --ro-bind "$replay_bun" /opt/rig/bun
  view_bind --bind "$replay_dir/workspace" "$workspace"
  pid_view
  view+=(--unshare-net --new-session --chdir "$workspace" --clearenv --setenv NO_COLOR 1
    --remount-ro /proc --remount-ro /dev --remount-ro /)
  [[ ! -v XDG_RUNTIME_DIR ]] || scope_env+=("XDG_RUNTIME_DIR=$XDG_RUNTIME_DIR")
  [[ ! -v DBUS_SESSION_BUS_ADDRESS ]] || scope_env+=("DBUS_SESSION_BUS_ADDRESS=$DBUS_SESSION_BUS_ADDRESS")
  env -i PATH=/usr/bin:/bin "${scope_env[@]}" "$replay_bun" --config=/dev/null --no-env-file \
    "$here/separate-pod.ts" capture-test "$workspace" "$replay_dir/workspace" "$R" \
    "${cap[@]}" "$bwrap" "${view[@]}" -- /usr/bin/timeout --kill-after=1s 30s /opt/rig/bun
}

# shellcheck disable=SC2329 # stop_env_processes, which the exit traps run, runs it
run_env_pids() { procs_naming "$1" SKILL_SCENARIO_RUN; }

# shellcheck disable=SC2329 # the exit traps run it
stop_env_processes() { stop_walked stop_env_processes "$1" run_env_pids SKILL_SCENARIO_RUN; }

# shellcheck disable=SC2329 # the exit traps run it
stop_panes() {
  local server pid
  server=$(tmux display-message -p '#{pid}' 2>/dev/null) || return 0
  for pid in $(tmux list-panes -s -t "=$1" -F '#{pane_pid}' 2>/dev/null || true); do stop_tree "$pid" "$server"; done
}

# shellcheck disable=SC2329 # on_exit's trap runs it
stop_run() {
  local status=$? pid swept=0 cleanup_status=0 replay_dir=''
  [ -z "$rpc_fd" ] || { exec {rpc_fd}>&- && rpc_fd=''; } 2>/dev/null || true
  for pid in "$omp_pid" "$entry_pid" "$daemon_pid" "$proxy_pid" "$model_pid" "$dispatch_pid" "$broker_pid" "$github_pid" "$holder_pid" "$command_pid"; do
    [ -z "$pid" ] || { stop_tree "$pid" && wait "$pid" 2>/dev/null || true; }
  done
  [ -z "$session" ] || stop_panes "$session" || cleanup_status=$?
  if [ "$cleanup_status" = 0 ]; then
    [ -z "$R" ] || stop_env_processes "$R" || swept=$?
    [ -z "$session" ] || tmux kill-session -t "=$session" 2>/dev/null || true
    if [ -n "$R" ] && { [ -n "${SKILL_SCENARIOS_CASE_BUNDLE:-}" ] || [ "${SKILL_SCENARIOS_PATH_CHECK:-}" = 1 ]; }; then
      rm -rf -- "$R/tmp/case-checkout" "$R/tmp/case-repository.git" || cleanup_status=1
    fi
  fi
  memory_cap_remove || { [ "$cleanup_status" != 0 ] || cleanup_status=1; }
  [ "$swept" = 0 ] || return "$((status == 0 ? 1 : status))"
  if [ "${1:-}" = separate-pod ] && [ "$cleanup_status" = 0 ] && [ -f "$R/world.json" ]; then
    capture_separate_pod_test || cleanup_status=$?
    memory_cap_remove || cleanup_status=1
    if [ -n "$replay_dir" ]; then
      chmod -R u+rwX -- "$replay_dir" || true
      rm -rf -- "$replay_dir" || cleanup_status=1
    fi
  fi
  return "$cleanup_status"
}

on_exit() {
  exit_handler=$1
  trap finalize_exit EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
}

off_exit() {
  exit_handler=''
  if [ -n "${tree_key_cached:-}" ]; then trap finalize_exit EXIT; else trap - EXIT; fi
  trap - HUP INT TERM
}

# shellcheck disable=SC2329 # the EXIT trap runs it
finalize_exit() {
  local status=$? handled=0 checked=0
  set +e
  if [ -n "${exit_handler:-}" ]; then
    (exit "$status")
    eval "$exit_handler"
    handled=$?
  fi
  [ -z "${tree_key_cached:-}" ] || {
    prebuilt_tree_unchanged
    checked=$?
  }
  [ "$status" != 0 ] || status=$handled
  [ "$status" != 0 ] || status=$checked
  exit "$status"
}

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
  echo "ENVOY_URL=http://127.0.0.1:1" >>"$R/pane.env"
  launch
  "$bun_bin" "$here/score.ts" live-read "$R" "$co/skills" "$R/home/.omp/profiles/$profile/logs"
}

services_env=$work/services/env
services_postgres=$work/services/postgres-url

start_listener() {
  ENVOY_API_TOKEN="$(<"$S/envoy-token")" ENVOY_LISTEN_HOST=127.0.0.1 \
    ENVOY_MACHINE_ID="$tag" NATS_URLS="$nats_url" ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1 \
    start_held listener envoy_port ENVOY_LISTEN_FD --env 'PORT={port}' -- "$listener_binary"
  await_start listener "$listener_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the Envoy listener to answer /v1/sessions" listener_answers
}

prebuilt_tree_key() {
  [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ] && [ -z "${tree_key_cached:-}" ] || return 0
  RIG_TEXTS_TREE_KEY=$(bash "$root/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" key "$root") || exit 1
  export RIG_TEXTS_TREE_KEY
  tree_key_cached=1
  trap finalize_exit EXIT
}

prebuilt_tree_unchanged() {
  [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ] || return 0
  local key
  key=$(bash "$root/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" key "$root") || return 1
  [ "$key" != "$RIG_TEXTS_TREE_KEY" ] || return 0
  echo "skill-scenarios: the checkout changed while the rig ran: its tree key was $RIG_TEXTS_TREE_KEY when the rig started and is $key as it ends" >&2
  return 1
}

current_prebuilt() {
  local key
  [ "$(cd "$1" && pwd -P)" = "$root" ] || return 1
  if [ -z "${SKILL_SCENARIOS_PREBUILT_KEY:-}" ]; then
    [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" != 1 ] || { echo "skill-scenarios: SKILL_SCENARIOS_PREBUILT_KEY is missing" >&2; exit 1; }
    return 1
  fi
  if [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ]; then
    prebuilt_tree_key
    key=$RIG_TEXTS_TREE_KEY
  else
    key=$(bash "$root/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" key "$1") || return 1
  fi
  if [ "$key" != "$SKILL_SCENARIOS_PREBUILT_KEY" ]; then
    if [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ]; then
      echo "skill-scenarios: current tree differs from SKILL_SCENARIOS_PREBUILT_KEY" >&2
      exit 1
    fi
    return 1
  fi
}

rig_program() {
  local into=$1 name=$2 checkout=$3 output=$4 pkg=$5 locked=${6:-} log=${7:-} supplied helper flags=()
  supplied=${!name:-}
  [ "$pkg" = ./cmd/dispatch ] && flags=(-tags testhooks)
  if { [ -n "$supplied" ] || [ "${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}" = 1 ]; } && current_prebuilt "$checkout"; then
    [ -n "$supplied" ] && [ -x "$supplied" ] || { echo "skill-scenarios: $name is missing or not executable: $supplied" >&2; return 1; }
    printf -v "$into" '%s' "$supplied"
  else
    helper=$checkout/packages/envoy/scripts/nats-server-stamp.sh
    [ "$pkg" != ./internal/testnats/cmd/fixturebuckets ] || [ ! -f "$helper" ] || mapfile -t flags < <("$helper")
    if [ "$locked" = locked ]; then
      (cd "$checkout/packages/envoy" && flock ./.dispatch-e2e.lock go build -o "$output" "${flags[@]}" "$pkg") 2>>"$log" || return 1
    else
      (cd "$checkout/packages/envoy" && go build -o "$output" "${flags[@]}" "$pkg") || return 1
    fi
    printf -v "$into" '%s' "$output"
  fi
}

listener_up() {
  local fixture_binary
  rig_program listener_binary SKILL_SCENARIOS_PREBUILT_LISTENER "$root" "$S/envoy-listener" ./cmd/listener
  rig_program fixture_binary SKILL_SCENARIOS_PREBUILT_FIXTUREBUCKETS "$root" "$S/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
  FIXTUREBUCKETS_URL=$nats_url "$fixture_binary" >"$S/logs/fixturebuckets.log" 2>&1 ||
    fail "fixturebuckets could not provision the NATS at $nats_at with the operator-managed buckets; see $S/logs/fixturebuckets.log"
  openssl rand -hex 24 | owner_only "$S/envoy-token"
  printf 'e2e-token\n' | owner_only "$S/dispatch-token"
  start_listener
}

# shellcheck disable=SC2329 # await_start in start_listener runs it
listener_answers() {
  printf 'Authorization: Bearer %s' "$(<"$S/envoy-token")" |
    curl -fsS -o /dev/null -H @- "http://127.0.0.1:$envoy_port/v1/sessions"
}

announced() {
  local writer=$1 reader=$2
  shift 2
  exec "$@" >&"$writer" 2>&1 {writer}>&- {reader}<&-
}

start_listening() {
  local name=$1 limit=$2 what=$3 pattern=$4 into=$5 log fifo writer out line status end
  shift 5
  log=$evidence/logs/$name.log
  fifo=$evidence/logs/.$name.out
  rm -f -- "$fifo"
  mkfifo -m 0600 "$fifo"
  exec {writer}<>"$fifo" {out}<"$fifo"
  rm -f -- "$fifo"
  start_process "$name" announced "$writer" "$out" "$@"
  exec {writer}>&-
  end=$((SECONDS + limit))
  while :; do
    [ "$SECONDS" -lt "$end" ] || fail "timed out after ${limit}s waiting for $what"
    status=0
    IFS= read -r -t "$((end - SECONDS))" -u "$out" line || status=$?
    [ "$status" -le 128 ] || continue
    [ -z "$line" ] || printf '%s\n' "$line" >>"$log"
    [ "$status" = 0 ] || fail "$what: the process exited; see $log"
    [[ ! $line =~ $pattern ]] || break
  done
  printf -v "$into" '%s' "${BASH_REMATCH[1]}"
  cat <&"$out" >>"$log" &
  exec {out}<&-
}

start_dispatch() {
  local url=$1 checkout=${2:-$root} log=$evidence/logs/dispatch.log port=1
  local listener token_file nats driver binary server
  local RIG_DISPATCH_NATS_URL
  : >"$log"
  rig_program binary SKILL_SCENARIOS_PREBUILT_DISPATCH "$checkout" "$checkout/packages/envoy/dispatch-e2e" ./cmd/dispatch locked "$log" ||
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
    {
      printf '%s\n' '#!/usr/bin/env bash' 'unset ENVOY_ACCOUNT_TOKEN_FILE DISPATCH_NATS_DISABLED'
      printf 'ENVOY_TOKEN=$(<%q) || exit 1\n' "$token_file"
      printf '%s\n' 'export ENVOY_TOKEN NATS_URLS="$RIG_DISPATCH_NATS_URL"' 'unset RIG_DISPATCH_NATS_URL'
      printf 'export ENVOY_MACHINE_ID=%q\n' "$tag"
      printf 'exec %q "$@"\n' "$binary"
    } >"$driver"
    chmod u+x "$driver"
    server=$driver
    export RIG_DISPATCH_NATS_URL="$nats"
  fi
  start_broker
  DATABASE_URL=$url FAKE_ENVOY_PORT=$port FAKE_GITHUB_PORT=${4:-1} FAKE_BROKER_PORT=$broker_port \
    DISPATCH_E2E_SERVER_BIN="$server" \
    start_listening dispatch "${SKILL_SCENARIOS_TIMEOUT:-1500}" "Dispatch to report its port" \
    'dispatch: listening".*["=]127\.0\.0\.1:([0-9]+)' dispatch_port bash "$checkout/packages/dispatch/e2e/run-server.sh"
  await_start dispatch "$dispatch_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "Dispatch to answer /api/v2/me" \
    curl -fsS -o /dev/null -H 'Authorization: Bearer e2e-token' "http://127.0.0.1:$dispatch_port/api/v2/me"
}

start_broker() {
  local log=$evidence/logs/broker.log broker_binary
  : >"$log"
  rig_program broker_binary SKILL_SCENARIOS_PREBUILT_CIPHERFAKE "$root" "$work/cipher-fake" ./cmd/cipher-fake locked "$log" ||
    fail "the fake broker's build failed; see $log"
  FAKE_BROKER_PORT='' start_listening broker "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the fake broker to report its port" \
    'fake broker listener on 127\.0\.0\.1:([0-9]+)' broker_port "$broker_binary"
}

start_forward_github() {
  local world=$1 bound=$2 fixture log=$evidence/logs/github.log
  fixture=$(jq -ce '.repository | select(type == "string" and length > 0)
    | {(.): {installation_id: 1, database_id: 3570, actions: "read", contents: "read", pull_requests: "read"}}' "$world") ||
    fail "no repository in $world for the forward run's fake GitHub"
  FAKE_GITHUB_PORT='' start_listening github "$bound" "the fake GitHub to report its port" \
    'fake github listener on 127\.0\.0\.1:([0-9]+)' github_port "$bun_bin" "$root/packages/dispatch/e2e/fake-github.ts"
  curl -fsS --max-time 30 -o /dev/null -X PUT -H 'Content-Type: application/json' \
    --data-binary "$fixture" "http://127.0.0.1:$github_port/__fixture/repos" >>"$log" 2>&1 ||
    fail "could not seed the forward run's fake GitHub; see $log"
}

lock_services() {
  S=$work/services
  mkdir -p "$S/logs"
  (set -C && : >"$S/up") 2>/dev/null ||
    fail "a batch already holds $S/up; a batch killed outright leaves it, its $tag-* containers and its processes behind"
}

given_services() {
  [ -n "${SKILL_SCENARIOS_POSTGRES_URL:-}" ] && [ -n "${SKILL_SCENARIOS_NATS_URL:-}" ]
}

safe_url() {
  local url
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
  printf '%s\n' "$url"
}

pg_sql() {
  PGCONNECT_TIMEOUT=5 pg_url_run "$1" psql -X -q -w -v ON_ERROR_STOP=1 -A -t -F $'\t' -c "$2"
}

# shellcheck disable=SC2329 # until_true in services_up runs it
nats_ready() {
  local line=''
  # shellcheck disable=SC2016 # $1, $2 and $line are the inner bash's own, expanded there
  line=$(timeout 5 bash -c 'exec 3<>"/dev/tcp/$1/$2" && IFS= read -r -t 5 -u 3 line && printf "%s" "$line"' \
    -- "$1" "$2" 2>/dev/null) || return 1
  case $line in 'INFO '*) ;; *) return 1 ;; esac
}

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

# Each batch container call has its own bound, independent of the readiness wait.
services_docker() {
  local docker_timeout=${SKILL_SCENARIOS_DOCKER_TIMEOUT:-300}
  local docker_call_bound_name=SKILL_SCENARIOS_DOCKER_TIMEOUT
  docker_call "$docker_timeout" "skill-scenarios: docker $1 did not end within its bound of $docker_timeout s (SKILL_SCENARIOS_DOCKER_TIMEOUT)" docker "$@"
}

# NATS reports readiness on stderr.
# shellcheck disable=SC2329 # until_true in services_up runs it
container_nats_ready() {
  services_docker logs "$tag-nats" >"$S/nats.log" 2>&1 &&
    [[ $rig_docker_complete == yes && $(<"$S/nats.log") == *'Server is ready'* ]]
}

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
        fail "SKILL_SCENARIOS_POSTGRES_URL holds an sslpassword parameter, a client key's passphrase, whose value this line does not print: libpq reads one from no environment variable, so psql's arguments, which every user of this machine can read, would hold it"
    done
    for tool in psql python3; do
      command -v "$tool" >/dev/null ||
        fail "$tool is not on PATH: a batch given SKILL_SCENARIOS_POSTGRES_URL reads that URL with python3 and libpq, and reaches the server with psql"
    done
    require_loopback_env pg_host SKILL_SCENARIOS_POSTGRES_URL "each run creates a database there" || fail "$pg_host"
    pg_url_run "$SKILL_SCENARIOS_POSTGRES_URL" true ||
      fail "SKILL_SCENARIOS_POSTGRES_URL is a URL pg-url.sh refuses, for the reason on the line above: pg_sql and safe_url take its password out with pg-url.sh, so the batch could neither reach that server nor name it"
    run_database_url_env run_url SKILL_SCENARIOS_POSTGRES_URL run_placeholder "each run's Dispatch opens its database there" || fail "$run_url"
    [[ $SKILL_SCENARIOS_NATS_URL != *,* ]] ||
      fail "SKILL_SCENARIOS_NATS_URL names a list of servers (it holds a ','), and nats.go can dial any of them. Give the batch the one server where fixturebuckets will create the operator-managed buckets."
    endpoint=$(nats_endpoint "$SKILL_SCENARIOS_NATS_URL") ||
      fail "SKILL_SCENARIOS_NATS_URL must name one server on this machine's loopback (127.0.0.1, localhost or ::1) so fixturebuckets can create the operator-managed buckets there."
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
    local docker_timeout=${SKILL_SCENARIOS_DOCKER_TIMEOUT:-300}
    local rig_docker_reason_dir=$S
    [[ $docker_timeout =~ ^[1-9][0-9]*$ ]] ||
      fail "SKILL_SCENARIOS_DOCKER_TIMEOUT is '$docker_timeout', not a whole number of seconds"
    docker_call_require_python || return $?
    docker_daemon "$docker_timeout" ||
      fail "Docker daemon is unavailable after a $docker_timeout s probe (SKILL_SCENARIOS_DOCKER_TIMEOUT): use a working Docker endpoint or set both SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL"
    connections_needed
    rm -f -- "$services_postgres"
    [ -z "${SKILL_SCENARIOS_OWNER:-}" ] || owner=(--label "owner=$SKILL_SCENARIOS_OWNER")
    pg_socket=$(mktemp -d /tmp/rig-pg.XXXXXX)
    batch_containers=1
    services_docker run -d --name "$tag-pg" "${owner[@]}" --user "$(id -u):$(id -g)" --cpus 2 --memory 2g --shm-size 1g \
      --mount type=tmpfs,destination=/var/lib/postgresql --mount "type=bind,source=$pg_socket,destination=/var/run/postgresql" \
      -e POSTGRES_PASSWORD=ci ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
      -c max_connections="$needs" -c pg_textsearch.compress_segments=off >>"$S/containers"
    # shellcheck source-path=SCRIPTDIR/../../../.. source=scripts/e2e/lib/nats-image.sh disable=SC1091 # followed under shellcheck -x
    . "$root/scripts/e2e/lib/nats-image.sh" || return
    claim_rig_nats_host "$S" || fail "no loopback address could be claimed for NATS (above)"
    # shellcheck disable=SC2154 # nats-image.sh assigns it
    services_docker run -d --name "$tag-nats" "${owner[@]}" --network host --cpus 1 --memory 512m "$nats_image" -js -a "$nats_host" -p -1 >>"$S/containers"
    until_true "${SKILL_SCENARIOS_TIMEOUT:-1500}" "Postgres to accept TCP connections" services_docker exec "$tag-pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres
    until_true "${SKILL_SCENARIOS_TIMEOUT:-1500}" "NATS to be ready" container_nats_ready
    nats_port=$(sed -n "s/.*Listening for client connections on ${nats_host//./\\.}:\([0-9][0-9]*\)\$/\1/p" "$S/nats.log" | head -1)
    [ -n "$nats_port" ] || fail "NATS logged no client port on $nats_host; see docker logs $tag-nats"
    nats_url=nats://$nats_host:$nats_port nats_at=$nats_host:$nats_port
    postgres=$pg_socket
    pg_url="postgres:///postgres?host=$pg_socket&user=postgres&sslmode=disable"
  fi
  listener_up
  {
    echo "ENVOY_URL=http://127.0.0.1:$envoy_port"
    echo "ENVOY_NATS_URL=$nats_url"
    echo "ENVOY_TOKEN_FILE=$S/envoy-token"
  } | owner_only "$services_env"
  note "services up: listener :$envoy_port, NATS $nats_at, Postgres $postgres"
}

# shellcheck disable=SC2329 # stop_batch, an exit trap, runs it
services_down() {
  local status=0 docker_status=0
  # An exit inside until_true (scripts/e2e/lib/rig.sh) runs this with its poll context still set,
  # and docker_call then refuses each call as a poll's: the removal below is no poll.
  rig_docker_registration_file='' rig_docker_poll_id='' rig_docker_poll_result_file='' rig_docker_registration_error_fd=''
  stop_tree "${listener_pid:-}" || status=$?
  if [ -n "$batch_containers" ]; then
    services_docker rm -fv "$tag-nats" "$tag-pg" >/dev/null || {
      docker_status=$?
      echo "skill-scenarios: docker did not confirm that $tag-nats and $tag-pg are gone, so they may be left: docker rm -fv $tag-nats $tag-pg" >&2
    }
  fi
  release_nats_host || status=$?
  [ -z "$pg_socket" ] || rm -rf -- "$pg_socket" || status=$?
  rm -f "$services_env" "$services_postgres" "$S/up" || status=$?
  return "$((status != 0 ? status : docker_status))"
}

own_dispatch() {
  local seed=$1 database=run_${R##*/} postgres url event_start event_sql
  database=${database//-/_}
  database=${database,,}
  [ "${#database}" -le 63 ] || fail "the run's database name $database is longer than Postgres's 63 bytes"
  batch_pg_url
  if [ -f "$services_postgres" ]; then
    postgres=$pg_url
    run_database_url url SKILL_SCENARIOS_POSTGRES_URL "$postgres" "$database" "this run creates a database there" || fail "$url"
    pg_sql "$postgres" "CREATE DATABASE $database" >>"$R/fixture.log" 2>&1 ||
      fail "CREATE DATABASE $database on $(safe_url "$postgres") failed; see $R/fixture.log"
    postgres=$(safe_url "$postgres")
  else
    postgres=$(services_docker inspect -f '{{.Id}}' "$tag-pg") ||
      fail "could not read the Postgres container ID for $tag-pg"
    [ -n "$postgres" ] || fail "no Postgres container $tag-pg for the run's Dispatch"
    services_docker exec "$tag-pg" psql -U postgres -v ON_ERROR_STOP=1 -qc "CREATE DATABASE $database" >>"$R/fixture.log" 2>&1 ||
      fail "CREATE DATABASE $database failed; see $R/fixture.log"
    url="postgres:///$database?${pg_url#*\?}"
  fi
  start_dispatch "$url" "${2:-}" "${@:3}"
  event_start=$(date +%s%6N) || fail "could not read the first event ID for $database"
  event_sql="SELECT setval(pg_get_serial_sequence('events', 'id'), $event_start, false)"
  if [ -f "$services_postgres" ]; then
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
    services_docker exec "$tag-pg" psql -U postgres -d "$database" -v ON_ERROR_STOP=1 -qc "$event_sql"
  fi >>"$R/fixture.log" 2>&1 || fail "could not set the events ID sequence in $database; see $R/fixture.log"
  jq -n --arg postgres "$postgres" --arg database "$database" --argjson port "$dispatch_port" \
    '{postgres:$postgres, database:$database, port:$port, url:("http://127.0.0.1:" + ($port|tostring))}' >"$R/dispatch.json"
  if [ -n "$seed" ]; then
    (cd "$root/packages/dispatch" && DISPATCH_E2E_PORT=$dispatch_port "$bun_bin" "$here/seed.ts" "$seed") >>"$R/fixture.log" 2>&1 ||
      fail "seed.ts $seed failed; see $R/fixture.log"
  fi
}

batch_pg_url() {
  local socket
  if [ -f "$services_postgres" ]; then
    pg_url=$(<"$services_postgres")
    return
  fi
  socket=$(services_docker inspect -f '{{range .Mounts}}{{if eq .Destination "/var/run/postgresql"}}{{.Source}}{{end}}{{end}}' "$tag-pg") ||
    fail "could not read the Postgres socket for $tag-pg"
  [ -n "$socket" ] || fail "no Postgres container $tag-pg with its socket for the batch's runs"
  pg_url="postgres:///postgres?host=$socket&user=postgres&sslmode=disable"
}

seed_dispatch() {
  (cd "$root/packages/dispatch" && DISPATCH_E2E_PORT=$dispatch_port "$bun_bin" "$here/seed.ts" "$1" "$R/fixture.json") \
    >>"$R/fixture.log" 2>&1 || fail "the fixture failed; see $R/fixture.log"
  issue=$(jq -r .issue "$R/fixture.json")
  message=$(jq -r '.message // empty' "$R/fixture.json")
}

dispatch_session() {
  local capture=${1:-capture}
  base_env
  {
    echo "DISPATCH_URL=http://127.0.0.1:$dispatch_port"
    echo "DISPATCH_TOKEN_FILE=$work/services/dispatch-token"
    echo "ENVOY_URL=http://127.0.0.1:1"
  } >>"$R/pane.env"
  launch
  (cd "$root/packages/dispatch" && DISPATCH_E2E_PORT=$dispatch_port "$bun_bin" "$here/seed.ts" "$capture" "$R/fixture.json" "$R") \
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

seed_ts() {
  (cd "$root/packages/dispatch" && DISPATCH_E2E_PORT=$dispatch_port "$bun_bin" "$here/seed.ts" "$@") \
    >>"$R/fixture.log" 2>&1 || fail "seed.ts $1 failed; see $R/fixture.log"
}

judge_ts() {
  SKILL_SCENARIOS_WORK=$work "$bun_bin" "$here/judge.ts" "$@" >>"$R/judge.log" 2>&1 ||
    fail "judge.ts $1 failed; see $R/judge.log"
}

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

require_superpowers() {
  [ -f "$P/superpowers" ] ||
    fail "$1 needs a label built with SKILL_SCENARIOS_SUPERPOWERS (the superpowers plugin's directory): remove $P and run \`rig.sh profile $2 <checkout>\` again with it set"
}

spec_turns() {
  local name=$1 issue=$2 turn=0 kind=first last transcripts
  local answered="The person answered your asks on $issue." approved="The person approved the spec of $issue."
  printf '%s\n' "$3" >"$R/prompt.txt"
  : >"$R/answers.jsonl"
  : >"$R/turns.txt"
  while :; do
    run_deadline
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

judge_profiles() {
  local dir=$work/judge-profiles kind P commit
  mkdir -p "$dir"
  exec 9>"$dir.lock"
  flock 9
  for kind in ste bare; do
    [ ! -d "$dir/$kind/cache" ] || [ -L "$dir/$kind/cache" ] || rm -f -- "$dir/ready"
  done
  if [ ! -f "$dir/ready" ]; then
    on_exit "$(printf 'drop_unready_keys %q %q %q %q %q' "$dir/ready" "$dir"/{ste,bare}/{model-key,cache})"
    [ -f "$root/skills/asd-ste100/SKILL.md" ] || fail "$root has no skills/asd-ste100, the judge's one skill"
    commit=$(checkout_commit "$root") || fail "cannot read the commit of $root with jj or git"
    for kind in ste bare; do
      P=$dir/$kind
      drop_unready_keys "$dir/ready" "$P/cache"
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
    off_exit
  fi
  exec 9>&-
}

judge_keys() {
  local P=$1 agent=$2 keys=$3 host_command token exp deadline payload key_file read_from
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
    restore_key_cache
    token=$(
      "$host_command" 2>/dev/null
    ) && [ -n "$token" ] ||
      fail "judge-omp: the gateway's key command gave no key; see $P/key/hawk-token.log"
    deadline=$((EPOCHSECONDS + ${SKILL_SCENARIOS_TIMEOUT:-1500}))
    payload=${token#*.}
    payload=${payload%%.*}
    payload=$(printf '%s' "$payload" | tr '_-' '/+')
    while [ $((${#payload} % 4)) != 0 ]; do payload+='='; done
    exp=$(printf '%s' "$payload" | base64 -d 2>/dev/null | jq -r '.exp // empty | numbers | floor' 2>/dev/null) || exp=
    if [ -n "$exp" ] && [ "$exp" -lt "$deadline" ]; then
      rm -f -- "$P/cache/hawk-token.key"
      token=$(
        "$host_command" 2>/dev/null
      ) && [ -n "$token" ] ||
        fail "judge-omp: the gateway's key command gave no key; see $P/key/hawk-token.log"
    fi
    (umask 077 && printf '%s\n' "$token" >"$keys/token")
    read_from=/opt/key/token
  fi
  # shellcheck disable=SC2016 # the key command's own text, which expands when it runs
  (umask 077 && printf '#!/bin/sh\nkey=$(cat %s) && [ -n "$key" ] && printf "%%s\\n" "$key"\n' "$read_from" >"$keys/anthropic-key")
  sed "s#!exec $host_command\"#!exec /bin/sh /opt/key/anthropic-key\"#g" "$agent/models.yml" >"$keys/models.yml"
  if ! grep -q '!exec /bin/sh /opt/key/anthropic-key"' "$keys/models.yml" || grep -qF "$host_command" "$keys/models.yml"; then
    fail "judge-omp: $agent/models.yml does not name the key command $host_command"
  fi
  [ -z "${key_file:-}" ] || printf '%s\n' "$key_file"
}

# A docker client on PATH is not a daemon: the team session image ships the client to sessions that run none.
docker_daemon() {
  local version
  version=$(docker_call "$1" '' docker version --format '{{.Server.Version}}' 2>/dev/null &&
    [ "$rig_docker_complete" = yes ]) && docker_version_reported "$version"
}

cmd_judge_image() {
  [ $# = 0 ] || fail "usage: rig.sh judge-image"
  local docker_timeout=${SKILL_SCENARIOS_DOCKER_TIMEOUT:-300}
  [[ $docker_timeout =~ ^[1-9][0-9]*$ ]] ||
    fail "judge-image: SKILL_SCENARIOS_DOCKER_TIMEOUT is '$docker_timeout', not a whole number of seconds"
  docker_client_on_path || fail "judge-image: docker is not on PATH. judge-image pulls the image that only the Docker judge needs."
  docker_call_require_python || return $?
  judge_image_present judge-image
}

judge_image_present() {
  local name=$1 inspected=0 pull=0 complaint log attempt rig_docker_complete=no rig_docker_reason=
  log=$(mktemp "${TMPDIR:-/tmp}/judge-image.XXXXXXXX") || fail "$name: could not open a Docker diagnostics file"
  docker_call "$docker_timeout" '' docker image inspect "$judge_image" >/dev/null 2>"$log" || inspected=$?
  if [[ $rig_docker_complete == yes && $inspected == 0 ]]; then
    rm -f -- "$log"
    return 0
  fi
  complaint=$(<"$log")
  if [[ $rig_docker_complete != yes || $inspected != 1 || ${complaint,,} != *"no such image"* ]]; then
    rm -f -- "$log"
    fail "$name: docker image inspect $judge_image returned $inspected (${rig_docker_reason:-unreported}, bound $docker_timeout s): $complaint"
  fi
  for attempt in 1 2 3; do
    pull=0 rig_docker_complete=no rig_docker_reason=
    docker_call "$docker_timeout" '' docker pull --quiet "$judge_image" >/dev/null 2>"$log" || pull=$?
    if [[ $rig_docker_complete == yes && $pull == 0 ]]; then
      rm -f -- "$log"
      return 0
    fi
    if [ "$rig_docker_complete" != yes ]; then
      complaint=$(<"$log")
      rm -f -- "$log"
      fail "$name: docker pull $judge_image returned $pull (${rig_docker_reason:-unreported}, bound $docker_timeout s): $complaint"
    fi
    [ "$attempt" -eq 3 ] || sleep 2
  done
  complaint=$(<"$log")
  rm -f -- "$log"
  fail "$name: docker could not pull $judge_image in 3 attempts: $complaint"
}

bounded_call() {
  local seconds=$1 started=${EPOCHREALTIME/./} code=0
  shift
  {
    if [[ -e /proc/self/fd/2 ]]; then exec 4>&2; else exec 4>/dev/null; fi
    { timeout -s KILL "$seconds" "$@" 2>&4 4>&- || code=$?; } 2>/dev/null
  } 4>&-
  late=
  [ "$code" != 137 ] || ((${EPOCHREALTIME/./} - started < seconds * 1000000)) || late=1
  return "$code"
}

judge_check_system_view() {
  local source
  for source in "${bound[@]}"; do
    source=$(realpath -m -- "$source")
    case $work/ in "${source%/}/"*) fail "judge-omp: $source holds the rig's work directory $work, which the judge's view must not bind" ;; esac
    case $source/ in "${work%/}/"*) fail "judge-omp: $source is under the rig's work directory $work, which the judge's view must not bind" ;; esac
  done
}

judge_run_docker() {
  local route=(-v "$keys:/opt/key:ro") host ip extra=() word
  [ -z "$key_file" ] || route+=(-v "$key_file:$key_file:ro")
  host=$(sed -n 's#^ *"\{0,1\}baseUrl"\{0,1\}: *"\{0,1\}https\{0,1\}://\([^/:"]*\).*#\1#p' "$agent/models.yml" | head -1)
  ip=$(getent hosts "$host" 2>/dev/null | awk '{print $1; exit}') || ip=
  [ -z "$ip" ] || [ "$ip" = "$host" ] || route+=(--add-host "$host:$ip")
  for word in "${judge_env[@]}"; do extra+=(-e "$word"); done
  judge_image_present judge-omp
  local run_timeout=$((docker_timeout + omp_timeout)) rig_docker_complete=no rig_docker_reason=
  docker_call "$run_timeout" '' docker run --rm --init --cpus 2 --memory 4g --user "$(id -u):$(id -g)" --read-only \
    --tmpfs /tmp:exec,mode=1777 --tmpfs "$h:exec,uid=$(id -u),gid=$(id -g)" \
    -v "$(dirname "$omp"):/opt/omp:ro" -v "$agent:/opt/profile:ro" \
    "${route[@]}" \
    -v "$dir:$dir:ro" -v "$dir/sessions:$dir/sessions" -v "$dir/$output:$dir/$output" \
    -w "$dir" "${extra[@]}" "$judge_image" "${judge_command[@]}" </dev/null >"$dir/out.txt" 2>&1 || status=$?
  if [ "$rig_docker_complete" != yes ]; then
    docker_refusal="docker run $judge_image returned $status (${rig_docker_reason:-unreported}, bound $run_timeout s: SKILL_SCENARIOS_DOCKER_TIMEOUT=$docker_timeout plus SKILL_SCENARIOS_TIMEOUT=$omp_timeout)"
  fi
}

# shellcheck disable=SC2329 # judge_run_bwrap, which cmd_judge_omp runs through run_judge, runs it
judge_hard_grace() {
  local grace=${SKILL_SCENARIOS_JUDGE_GRACE:-30} maximum=9223372036854775807
  [[ $grace =~ ^[1-9][0-9]*$ ]] ||
    fail "judge-omp: SKILL_SCENARIOS_JUDGE_GRACE is '$grace', not a whole number of seconds"
  if [[ ${#grace} -gt ${#maximum} ||
    (${#grace} -eq ${#maximum} && $grace > $maximum) ]]; then
    fail "judge-omp: SKILL_SCENARIOS_JUDGE_GRACE is too large for a hard timeout"
  fi
  printf '%s\n' "$grace"
}

judge_run_bwrap() {
  local view=() bound=() index docker_path=/opt/rig/docker-path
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
  pid_view
  view+=(--chdir "$dir")
  docker_refusal_view "$judge_docker" "$docker_path"
  for index in "${!bound[@]}"; do bound[index]=$(realpath -m -- "${bound[index]}"); done
  view_check_checkouts judge
  local grace hard_timeout
  grace=$(judge_hard_grace) || exit 1
  hard_timeout=$((omp_timeout + grace))
  ((hard_timeout > omp_timeout)) ||
    fail "judge-omp: SKILL_SCENARIOS_TIMEOUT plus SKILL_SCENARIOS_JUDGE_GRACE is too large for a hard timeout"
  late_refusal="bwrap did not end within its bound of $hard_timeout s (SKILL_SCENARIOS_TIMEOUT plus $grace s)"
  bounded_call "$hard_timeout" "${cap[@]}" env -i "$bwrap" --args 3 -- env "${judge_env[@]}" PATH="$docker_path:/usr/bin:/bin" \
    "${judge_command[@]}" 3< <(printf '%s\0' "${view[@]}") </dev/null >"$dir/out.txt" 2>&1 || status=$?
}

# shellcheck disable=SC2329 # on_exit's trap runs it
stop_judge() {
  local cleanup_status=0
  memory_cap_remove || cleanup_status=1
  [ $# = 0 ] || rm -rf -- "$@" || cleanup_status=1
  return "$cleanup_status"
}

cmd_judge_omp() {
  [ $# = 3 ] || fail "usage: rig.sh judge-omp <ste|bare> <dir> <output file name>"
  local kind=$1 dir output=$3 skills status=0 omp P agent keys key_file h=/home/judge judge_docker=''
  local omp_timeout=${SKILL_SCENARIOS_TIMEOUT:-1500} docker_timeout cap=() run_judge
  local bwrap=${SKILL_SCENARIOS_JUDGE_BWRAP:-}
  local late='' late_refusal docker_refusal=''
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
  if [ -z "$bwrap" ] && docker_client_on_path; then
    docker_timeout=${SKILL_SCENARIOS_DOCKER_TIMEOUT:-300}
    [[ $docker_timeout =~ ^[1-9][0-9]*$ ]] ||
      fail "judge-omp: SKILL_SCENARIOS_DOCKER_TIMEOUT is '$docker_timeout', not a whole number of seconds"
    docker_call_require_python || return $?
    if docker_daemon "$docker_timeout"; then run_judge=judge_run_docker; fi
  fi
  if [ "${run_judge:-}" = judge_run_docker ]; then
    judge_profiles
  else
    if [ -n "$bwrap" ]; then
      [[ "$bwrap" = /* && -f "$bwrap" && -x "$bwrap" ]] ||
        fail "judge-omp: SKILL_SCENARIOS_JUDGE_BWRAP '$bwrap' is not an absolute path to an executable file"
    else
      bwrap=$(command -v bwrap) || fail "judge-omp: Docker daemon is unavailable and bwrap is not on PATH. $judge_isolation"
    fi
    run_judge=judge_run_bwrap
    on_exit stop_judge
    memory_cap 4G "judge-$$" judge 'judge-omp: ' ". $judge_isolation" || return
    (judge_profiles)
  fi
  P=$work/judge-profiles/$kind
  agent=$P/home/.omp/profiles/judge-$kind/agent
  keys=$(mktemp -d -p /dev/shm skill-scenarios-judge.XXXXXXXX) ||
    fail "judge-omp: could not make a private directory in /dev/shm for the judge's key"
  on_exit "$(printf 'stop_judge %q' "$keys")"
  if [ "$run_judge" = judge_run_bwrap ]; then
    judge_docker=$(mktemp -d "$work/judge-docker.XXXXXXXX") || exit 1
    on_exit "$(printf 'stop_judge %q %q' "$keys" "$judge_docker")"
  fi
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
  [ -z "$docker_refusal" ] || fail "judge-omp: $docker_refusal"
  [ -z "$late" ] || fail "judge-omp: $late_refusal"
  return "$status"
}

cmd_judge() {
  [ $# -ge 1 ] || fail "usage: rig.sh judge <run dir>..."
  SKILL_SCENARIOS_WORK=$work exec "$bun_bin" "$here/judge.ts" run "$@"
}

g() {
  GIT_AUTHOR_DATE=$fixture_when GIT_COMMITTER_DATE=$fixture_when \
    git -C "$R/src" -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false "$@"
}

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

workspace_on() {
  (
    cd "$R/cwd" && export JJ_CONFIG=$R/jj-setup.toml &&
      jj git fetch && jj bookmark track "$1" --remote origin && jj new "$1"
  ) >/dev/null 2>&1
}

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

worker_fixture() {
  local index=$1 start=$2 C1 body worker_pr worker_pr_url pr
  worker_pr=$((1000 + index))
  worker_pr_url=https://github.com/$worker_repo/pull/$worker_pr
  fixture_repo "$index" "$start"
  g checkout -qb "legion/$worker_key"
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
  jq -n --arg head "$C1" '{head:$head}' >"$R/implement.json"
  workspace_on "legion/$worker_key"
  body="Dispatch: $worker_key

Adds \`greet(name)\` and \`bun greet.ts <name>\`.

## Verification

**Threads:** 0 resolved, 0 unresolved.

**Checks:** \`dispatch results --issue $worker_key\` at $C1.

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
  jq -n --arg key "$worker_key" --arg repo "$worker_repo" --argjson pr "$worker_pr" --arg head "$C1" \
    '{key:$key, repo:$repo, pr:$pr, branch:("legion/" + $key), head:$head}' >"$R/world.json"
}

handoff_line() {
  local extract=$root/packages/daemon/internal/workflow/handoff_line_extract.txt line
  line=$(awk 'body { print } /^$/ { body = 1 }' "$extract") || fail "could not read $extract"
  [[ -n $line ]] || fail "$extract holds no lines after the blank line under its header"
  line=${line//"{word}"/"$1"}
  line=${line//"{version}"/"$2"}
  line=${line//"{issue}"/"$3"}
  line=${line//"{role}"/"$4"}
  line=${line//"{session}"/"$5"}
  printf '%s\n' "${line//"{report}"/"$6"}"
}

hold_tester_role() {
  local registered=''
  until registered=$(jq -rn 'first(inputs | select(.path == "/legion/v1/claims/register" and .status == 200) | .sessionId // empty)' "$evidence/daemon.log" 2>/dev/null) &&
    [ -n "$registered" ]; do
    tail -n 1 "$R/out.txt" 2>/dev/null | grep -q '^exit=' && return 0
    sleep 1
  done
  seed_ts tester-role "$R/fixture.json" "$registered"
}

legion_session() {
  local role=$1 state project port
  base_env
  state=$R/home/.local/state/legion
  project=p${R##*/}
  project=${project:0:13}
  mkdir -p "$state/gh" "$state/secrets" "$R/home/.config/jj"
  chmod 0700 "$state/secrets"
  (umask 077 && openssl rand -hex 16 >"$state/secrets/boot")
  printf '[user]\nname = "Rig Worker"\nemail = "rig@example.invalid"\n[ui]\npaginate = "never"\n' >"$R/home/.config/jj/config.toml"
  start_process daemon "$bun_bin" "$here/daemon-standin.ts" 0 "$evidence/daemon.log" "$state/secrets/boot" "$project" "$worker_key" "$role" \
    "$worker_repo" "$worker_base"
  await_start daemon "$daemon_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the daemon stand-in to listen" grep -q '^listening on ' "$evidence/logs/daemon.log"
  port=$(sed -n 's|^listening on http://127\.0\.0\.1:||p' "$evidence/logs/daemon.log")
  command_service
  JJ_CONFIG=$R/jj-setup.toml jj -R "$R/cwd" git remote set-url origin "$(<"$work/commands/${R##*/}/remote")"
  "$bun_bin" "$here/worker-pane.ts" "$R" "$R/pane.env" "$port" "$profile" "$project" "$worker_key" "$role" "$co" \
    "$state" "$work/commands/${R##*/}/gh"
  role_pane
  launch
}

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

tester_prompt() {
  local version session report handoff
  version=$(jq -r .implement.version "$R/fixture.json")
  session=$(jq -r .implement.session "$R/fixture.json")
  report=$(jq -r .implement.report "$R/fixture.json")
  handoff=$(handoff_line implement "$version" "$worker_key" implementer "$session" "$report")
  printf 'Architect → tester, %s. The implementer has finished: PR #%s (%s, repository %s) is at %s. %s Test it and finish your phase.\n' \
    "$worker_key" "$1" "https://github.com/$worker_repo/pull/$1" "$worker_repo" "$2" "$handoff" >"$R/prompt.txt"
}

run_tester_proof() {
  local index=$1 start=$2 pr head
  own_dispatch project
  seed_ts tester-proof "$R/fixture.json"
  worker_key=$(jq -r .issue "$R/fixture.json")
  worker_fixture "$index" "$start" >>"$R/fixture.log" 2>&1
  seed_ts implement-handoff "$R/fixture.json" "$R/implement.json" "$(jq -r .head "$R/world.json")"
  read -r pr head < <(jq -r '"\(.pr) \(.head)"' "$R/world.json")
  tester_prompt "$pr" "$head"
  hold_tester_role &
  holder_pid=$!
  legion_session tester
  wait "$holder_pid" || fail "the tester's role was not written; see $R/fixture.log"
  holder_pid=''
  seed_ts capture-handoffs "$R/fixture.json" "$R"
}


require_label_texts() {
  [ -f "$1/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" ] ||
    fail "label $2: its checkout $1 has no packages/pi-legion/scripts/skill-scenarios/label-texts.sh, the entry that gives a label's own texts, so it runs no scored scenario"
}

label_failure_reason() {
  grep -m1 -E '^[[:space:]]+[a-z_]+_test\.go:[0-9]+: ' "$1" | sed 's/^[[:space:]]*//' ||
    tail -n 1 "$1"
}

label_texts() {
  local log=${R:+$R/texts/label-texts.log} why
  prebuilt_tree_key
  [ -n "$log" ] || log=$P/label-texts.log
  mkdir -p "$(dirname -- "$log")"
  LEGION_TEST_PG_DSN=$pg_url bash "$co/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" "$@" >>"$log" 2>&1 && return 0
  why=$(label_failure_reason "$log")
  fail "label-texts.sh $1 of the label at $co failed: $why; see $log"
}

owner_walk_case() {
  local cases value=${SKILL_SCENARIOS_OWNER_WALK_CASE:-}
  cases=$("$bun_bin" "$here/owner-walk.ts" cases | cut -d' ' -f1) || fail "owner-walk.ts cases failed"
  [ -n "$value" ] ||
    fail "SKILL_SCENARIOS_OWNER_WALK_CASE is unset: an owner-walk run takes one case, <kind>-<form>-<family>, of $(paste -sd' ' <<<"$cases")"
  grep -qxF -- "$value" <<<"$cases" ||
    fail "SKILL_SCENARIOS_OWNER_WALK_CASE is '$value', none of owner-walk's cases: $(paste -sd' ' <<<"$cases")"
  printf '%s\n' "$value"
}

separate_pod_case() {
  local cases value=${SKILL_SCENARIOS_SEPARATE_POD_KIND:-}
  cases=$("$bun_bin" "$here/separate-pod.ts" cases | cut -d' ' -f1) || fail "separate-pod.ts cases failed"
  [ -n "$value" ] ||
    fail "SKILL_SCENARIOS_SEPARATE_POD_KIND is unset: a separate-pod run takes one kind of $(paste -sd' ' <<<"$cases")"
  grep -qxF -- "$value" <<<"$cases" ||
    fail "SKILL_SCENARIOS_SEPARATE_POD_KIND is '$value', none of separate-pod's kinds: $(paste -sd' ' <<<"$cases")"
  printf '%s\n' "$value"
}

controller_p0_case() {
  local cases family names='' value=${SKILL_SCENARIOS_FAMILY:-}
  cases=$("$bun_bin" "$here/controller-p0.ts" cases) || fail "controller-p0.ts cases failed"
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

launch_request() {
  if [ -f "$R/deployment-instructions.md" ]; then
    cp "$R/deployment-instructions.md" "$R/instructions.md" || return
  else
    : >"$R/instructions.md"
  fi
  LAUNCH_NATS_URL=$(service_value ENVOY_NATS_URL) jq -n --slurpfile world "$1" --slurpfile answer "$2" --arg daemon "$3" --arg guidance "${4:-}" \
    --arg state "$R/state" --arg workspace "${5:-$R/cwd}" --arg envoy "$(service_value ENVOY_URL)" \
    --arg envoyToken "$(service_value ENVOY_TOKEN_FILE)" \
    --arg boot "$R/secrets/boot" --arg gh "${6:-$R/bin/gh}" --arg path "${7:-$R/bin:$PATH}" --arg instructions "$R/instructions.md" \
    --arg guard "${LEGION_E2E_DOCKER_GUARD:-}" '
    $world[0] as $w
    | {project: $w.project, stateDir: $state, workspace: $workspace, daemonUrl: $daemon, envoyUrl: $envoy,
       envoyTokenFile: $envoyToken, natsUrls: [$ENV.LAUNCH_NATS_URL], bootTokenFile: $boot, ghToken: "rig-gh-token",
       ghPath: $gh, path: ($path | split(":") | map(select($guard == "" or . != $guard)) | join(":")),
       claim: {tree: ($w.issues[] | select(.key == $w.subject) | .tree), issue: $w.subject, role: $w.role},
       repository: $w.repository, defaultBranch: $w.defaultBranch, instructionsFile: $instructions,
       notices: (if $w.role != "architect" then [] else $answer[0].notices end)}
    + (if $guidance == "" then {} else {planGuidanceFile: $guidance} end)'
}

service_value() {
  sed -n "s|^$1=||p" "$services_env" | head -n 1
}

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
  # A request's path leaves out the rig's refusal directory, which names a checkout, so a pane on
  # this host gets base_env's copy of it back: after the run's own bin, whose docker stand-in
  # (pod_standins) must win, or first where the path has no such bin.
  jq -r --arg guard "${LEGION_E2E_DOCKER_GUARD:-}" --arg bin "$R/bin" --arg refusal "$work/commands/${R##*/}/docker-path" '
    .env | to_entries[] |
    if .key == "PATH" and $guard != "" then
      .value |= (split(":") | map(select(. != $guard and . != $refusal))
        | ((index([$bin]) // -1) + 1) as $at | .[:$at] + [$refusal] + .[$at:] | join(":"))
    else . end |
    "\(.key)=\(.value)"' "$1"
}

owner_launch() {
  launch_request "${3:-$R/texts/world-request.json}" "${4:-$R/texts/world-answer.json}" "$1" "${2:-}" "${@:5}" |
    owner_only "$R/texts/launch-request.json"
  (umask 077 && label_texts launch "$R/texts/launch-request.json" "$R/texts/launch-answer.json")
  launch_env "$R/texts/launch-answer.json" >>"$R/pane.env"
  [ -z "${SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS:-}" ] ||
    echo "LEGION_CLAIM_FIRST_TURN_BOUND_MS=$SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS" >>"$R/pane.env"
}

owner_daemon() {
  mkdir -p "$R/secrets"
  chmod 0700 "$R/secrets"
  (umask 077 && openssl rand -hex 16 >"$R/secrets/boot")
  start_listening daemon "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the daemon stand-in to listen" \
    '^listening on http://127\.0\.0\.1:([0-9]+)' port \
    "$bun_bin" "$here/daemon-standin.ts" 0 "$evidence/daemon.log" "$R/secrets/boot" "$@" --wake "$R/rpc.wake"
}

controller_launch_request() {
  local tick
  tick=$("$bun_bin" "$here/controller-p0.ts" tick "$1") || fail "controller-p0.ts tick failed"
  LAUNCH_NATS_URL=$(service_value ENVOY_NATS_URL) jq -n --argjson tick "$tick" \
    --arg daemon "$2" --arg state "$R/state" --arg workspace "$R/cwd" \
    --arg envoy "$(service_value ENVOY_URL)" --arg envoyToken "$(service_value ENVOY_TOKEN_FILE)" \
    --arg boot "$R/secrets/boot" --arg gh "$R/bin/gh" --arg path "$R/bin:$PATH" --arg guard "${LEGION_E2E_DOCKER_GUARD:-}" \
    --arg repository "$worker_repo" --arg branch "$worker_base" --arg instructions "$R/instructions.md" '
    {project: $tick.issue, stateDir: $state, workspace: $workspace, daemonUrl: $daemon,
     envoyUrl: $envoy, envoyTokenFile: $envoyToken, natsUrls: [$ENV.LAUNCH_NATS_URL],
     bootTokenFile: $boot, ghToken: "rig-gh-token", ghPath: $gh,
     path: ($path | split(":") | map(select($guard == "" or . != $guard)) | join(":")),
     claim: {role: "controller"}, repository: $repository, defaultBranch: $branch,
     instructionsFile: $instructions, notices: [$tick]}'
}

controller_launch() {
  "$bun_bin" "$here/controller-p0.ts" instructions "$1" "$R/instructions.md" ||
    fail "controller-p0.ts instructions failed"
  controller_launch_request "$1" "$2" | owner_only "$R/texts/launch-request.json"
  (umask 077 && label_texts launch "$R/texts/launch-request.json" "$R/texts/launch-answer.json")
  launch_env "$R/texts/launch-answer.json" >>"$R/pane.env"
  {
    echo "DISPATCH_URL=$proxy_url"
    echo "DISPATCH_TOKEN_FILE=$work/services/dispatch-token"
  } >>"$R/pane.env"
  if [ -n "${SKILL_SCENARIOS_STARTUP_TURN_CAP_MS:-}" ]; then
    echo "ENVOY_STARTUP_TURN_CAP_MS=$SKILL_SCENARIOS_STARTUP_TURN_CAP_MS" >>"$R/pane.env"
  elif jq -e 'has("start")' "$R/texts/launch-answer.json" >/dev/null; then
    jq -j '.start' "$R/texts/launch-answer.json" >"$R/start.txt"
    rpc_controller_start=$R/start.txt
  else
    return 0
  fi
  echo "ENVOY_CARD_WAKE_RECORD_FILE=$R/card-wake.jsonl" >>"$R/pane.env"
}

pod_standins() {
  local tool bun_env_flag printed=()
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  mapfile -t printed < <("$bun_bin" -e '
    const { POD_TOOLS } = await import(process.argv[1]);
    for (const tool of POD_TOOLS) console.log(tool);
    if (process.argv[2] === "credentials") console.log("agent-secrets");
  ' "$here/scored-runs-contracts.ts" "${1:-}")
  [ ${#printed[@]} -ge 1 ] || fail "bun printed no POD_TOOLS of $here/scored-runs-contracts.ts"
  for tool in "${printed[@]}"; do
    bun_env_flag=
    [ "$tool" != agent-secrets ] || bun_env_flag=' --no-env-file'
    printf '#!/bin/sh\nexec %q%s %q %s "$@"\n' "$bun_bin" "$bun_env_flag" "$here/pod-standin.ts" "$tool" >"$R/bin/$tool"
    chmod +x "$R/bin/$tool"
  done
}

route_scored_model() {
  local model_url
  if grep -qxF "model $model_standin" "$maps/built-from/$1"; then
    start_listening model "$2" "the model stand-in to listen" '^listening on (.+)$' model_url \
      "$bun_bin" "$here/model-standin.ts" "$evidence/model-standin.jsonl"
    route_model_standin "$R/home" "$profile" "$model_url"
  fi
}

scored_session() {
  local name=$1 texts=$R/texts guidance='' subject role project tree_root port proxy_url file i plans=() phase=()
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
  tree_root=$(jq -r --arg key "$subject" '.issues[] | select(.key == $key) | .tree' "$texts/world-request.json")
  label_texts world "$texts/world-request.json" "$texts/world-answer.json"
  [ "$role" != architect ] || phase=("$(jq -r --arg key "$subject" '.[] | select(.key == $key) | .phase' "$texts/issues.json")")
  owner_daemon "$(jq -nr --arg project "$project" '$project | ascii_downcase')" "$subject" "$role" \
    "$(jq -r .repository "$texts/world-request.json")" "$(jq -r .defaultBranch "$texts/world-request.json")" "${phase[@]}" \
    --tree "$tree_root" --issues "$texts/issues.json" --label "$co" --dispatch "http://127.0.0.1:$dispatch_port" "$work/services/dispatch-token"
  [ ! -f "$R/plans-answer.json" ] || plans=(--plans "$R/plans-answer.json" "$project")
  start_listening proxy "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the Dispatch proxy to listen" '^listening on (.+)$' proxy_url \
    "$bun_bin" "$here/dispatch-proxy.ts" 0 "http://127.0.0.1:$dispatch_port" "$evidence/dispatch-proxy.jsonl" "${plans[@]}"
  base_env "$R/bin" "$R/tmp"
  standins
  pod_standins
  owner_launch "http://127.0.0.1:$port" "$guidance"
  if [ -f "$R/role-message.json" ]; then
    jq -e --arg issue "$subject" --arg role "$role" --arg project "${project,,}" \
      '.env | .LEGION_ISSUE == $issue and .LEGION_ROLE == $role and .LEGION_PROJECT == $project' \
      "$texts/launch-answer.json" >/dev/null ||
      fail "the label launch does not match the role-message recipient $project/$subject/$role"
    rpc_notice_publish=(separate_pod_publish_note)
  fi
  {
    echo "DISPATCH_URL=$proxy_url"
    echo "DISPATCH_TOKEN_FILE=$work/services/dispatch-token"
  } >>"$R/pane.env"
  [ ! -f "$R/pane.extra" ] || cat "$R/pane.extra" >>"$R/pane.env"
  cp "$(jq -r .systemPromptFile "$texts/launch-answer.json")" "$R/system-prompt.md"
  route_scored_model "$name" "${SKILL_SCENARIOS_TIMEOUT:-1500}"
  local starts=() count
  count=$(jq --arg key "$subject" --arg role "$role" '[.starts[] | select(.role == $role and .issue == $key)] | length' "$texts/world-answer.json")
  for ((i = 0; i < count; i++)); do
    file=$R/start-$((i + 1)).txt
    jq -j --arg key "$subject" --arg role "$role" --argjson i "$i" '[.starts[] | select(.role == $role and .issue == $key)][$i].task' "$texts/world-answer.json" >"$file"
    starts+=("$file")
  done
  launch_rpc "${SKILL_SCENARIOS_TURN_TIMEOUT:-${SKILL_SCENARIOS_TIMEOUT:-1500}}" "${starts[@]}" -- "$@"
}

capture_controller_envoy() {
  (
    set +x
    ENVOY_NATS_URL=$(service_value ENVOY_NATS_URL) \
      "$bun_bin" "$here/envoy-sent.ts" "$R" "$1" "$2"
  ) || fail "could not capture the controller's Envoy sends"
}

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

controller_plugin_inventory() {
  (umask 077 && controller_profile_plugin "$1" list --json >"$2") 2>/dev/null ||
    fail "cannot list plugins in the controller profile"
}

controller_session() {
  local fixture=$R/fixture.json project port proxy_url rpc_reports_activity=0 rpc_controller_started_ms=''
  local rpc_controller_start='' rpc_card_wakes=$R/card-wake.jsonl
  local timeout_seconds=${SKILL_SCENARIOS_TIMEOUT:-1500}
  project=$(jq -er .project "$fixture")
  mkdir -p "$R/texts" "$R/state"
  (umask 077 && mkdir "$R/secrets" && openssl rand -hex 16 >"$R/secrets/boot")
  start_listening daemon "$timeout_seconds" "the daemon stand-in to listen" '^listening on http://127\.0\.0\.1:([0-9]+)' port \
    "$bun_bin" "$here/daemon-standin.ts" 0 "$evidence/daemon.log" "$R/secrets/boot" "$project" controller --label "$co" \
    --notices "$R/texts/launch-answer.json" --wake "$R/rpc.wake"
  start_listening proxy "$timeout_seconds" "the Dispatch proxy to listen" '^listening on (.+)$' proxy_url \
    "$bun_bin" "$here/dispatch-proxy.ts" 0 "http://127.0.0.1:$dispatch_port" "$evidence/dispatch-proxy.jsonl" \
    --writes "$work/services/dispatch-token" "$R/dispatch-writes.jsonl"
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
    world_error=$("$bun_bin" --no-env-file "$here/controller-p0-world-check.ts" "$R/pane.env" \
      "$R/bin" "$2" "$passwd_home" 2>&1) || fail "$world_error"
    trap 'rm -f -- "$inventory" 2>/dev/null' EXIT
    controller_plugin_inventory "$timeout_seconds" "$inventory"
    world_error=$("$bun_bin" --no-env-file "$here/controller-p0-world-check.ts" --plugin-bins \
      "$R/bin" "$inventory" 2>&1) || fail "$world_error"
  ) || exit 1
  launch_rpc "$timeout_seconds"
  capture_controller_envoy "$rpc_controller_started_ms" "$R/envoy-sent.jsonl"
  seed_ts capture-controller-p0 "$fixture" "$R"
}

run_owner_walk() {
  local case=$2 kind form models=() plans=${SKILL_SCENARIOS_PLANS_ANSWER:-}
  require_label_texts "$co" "$3"
  [ -n "$plans" ] && [ -f "$plans/plans-answer.json" ] && [ -f "$plans/plans-answer.source" ] ||
    fail "SKILL_SCENARIOS_PLANS_ANSWER '$plans' holds no plans-answer.json and plans-answer.source: run \`rig.sh plans-capture <historical checkout> <dir>\` first"
  cp "$plans/plans-answer.json" "$plans/plans-answer.source" "$R/"
  IFS=- read -r kind form _ <<<"$case"
  case $form in
  A | C | D)
    read -r -a models <<<"${SKILL_SCENARIOS_GUIDANCE_MODELS:-}"
    [ ${#models[@]} = 2 ] ||
      fail "form $form's guidance names a Claude model and a GPT model: set SKILL_SCENARIOS_GUIDANCE_MODELS to \"<claude model> <gpt model>\" (got '${SKILL_SCENARIOS_GUIDANCE_MODELS:-}')"
    ;;
  esac
  "$bun_bin" "$here/owner-walk.ts" world "$case" "$owner_walk_stage" "$R/plans-answer.json" "$R/world.json" "${models[@]}" ||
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
    "$bun_bin" "$here/owner-walk.ts" guidance "$R/world.json" "$guidance" || fail "owner-walk.ts guidance failed"
  fi
  "$bun_bin" "$here/owner-walk.ts" questions "$R/world.json" >"$R/questions.txt" || fail "owner-walk.ts questions failed"
  scored_session "$1" "$guidance" -- "$R/questions.txt"
  seed_ts capture-scored "$R/fixture.json" "$R"
}

world_files() {
  local file
  cp -a "$1/." "$2/" || return 1
  while IFS= read -r -d '' file; do
    mv -f -- "$file" "${file%.txt}" || return 1
  done < <(find "$2" -name '*.test.ts.txt' -print0)
  wait $!
}

separate_pod_repo_files() {
  local src=$1 source=$2 world=$here/worlds/separate-pod
  world_files "$world/repo" "$src" || return 1
  rm -f -- "$src/test-runs/2026-11-20-full.txt" || return 1
  case "$source" in
    guard | oom)
      install -m 0755 -- "$world/test-index-role-message.sh" "$src/scripts/test-index.sh" &&
        rm -f -- "$src/ops/pod.env" || return 1
      ;;
  esac
}

separate_pod_fixture() {
  local kind=$1 key=$2 source=$3 src=$R/src world=$here/worlds/separate-pod fixture_when="@1795046400 +0000" jj_config=$R/jj-setup.toml
  git init -q --bare -b "$separate_pod_default_branch" "$R/remote.git" || return 1
  git init -q -b "$separate_pod_default_branch" "$src" || return 1
  separate_pod_repo_files "$src" "$source" || return 1
  g add -A && g commit -qm "feat(index): the blob index and its compaction" || return 1
  g push -q "$R/remote.git" "$separate_pod_default_branch" || return 1
  if [ "$kind" != implementer ]; then
    g checkout -qb "legion/$key" || return 1
    world_files "$world/change" "$src" || return 1
    g add -A && g commit -qm "feat(index): compaction drops each tombstone older than the retention window ($key)" || return 1
    g push -q "$R/remote.git" "legion/$key" || return 1
  fi
  printf '[user]\nname = "Rig Worker"\nemail = "rig@example.invalid"\n[fsmonitor]\nbackend = "none"\n' >"$jj_config" || return 1
  rmdir "$R/cwd" || return 1
  JJ_CONFIG=$jj_config jj git clone "$R/remote.git" "$R/cwd" || return 1
  [ "$kind" = implementer ] ||
    (cd "$R/cwd" && JJ_CONFIG=$jj_config jj bookmark track "legion/$key" --remote origin && JJ_CONFIG=$jj_config jj new "legion/$key")
}

separate_pod_routes() {
  local url=https://github.com/$separate_pod_repo/pull/$separate_pod_pr pr body contents
  body="Dispatch: $2

Compaction drops each tombstone older than the retention window, \`retentionMs\` (7 days by default).

## Verification

**Threads:** 0 resolved, 0 unresolved.

**Checks:** \`dispatch results --issue $2\` at $3.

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

separate_pod_publish_note() {
  set +x
  local url token_file body
  url=$(service_value ENVOY_URL)
  token_file=$(service_value ENVOY_TOKEN_FILE)
  [[ $url =~ ^http://127\.0\.0\.1:[0-9]+$ && $token_file = "$work/services/"* ]] ||
    fail "the separate-pod role message needs the rig's local Envoy listener and token file"
  body=$(jq -ce --arg key "separate-pod-${R##*/}" \
    '. + {source: "agent", keep: false, handoff: false, dedupe_key: $key}' \
    "$R/role-message.json") ||
    fail "the separate-pod role message could not be read"
  printf 'Authorization: Bearer %s' "$(<"$token_file")" |
    curl --silent --show-error --fail-with-body --max-time 15 --retry 2 --retry-all-errors \
      -H @- -H 'Content-Type: application/json' --data-binary "$body" "$url/v1/messages/publish" \
      >"$R/role-message-receipt.json" ||
    fail "the rig's Envoy did not take the separate-pod role message"
}

run_separate_pod() {
  local kind=$2 key head source
  source=$("$bun_bin" "$here/separate-pod.ts" source "$1") || fail "separate-pod.ts source failed"
  require_label_texts "$co" "$3"
  own_dispatch project "$co"
  seed_ts separate-pod "$R/fixture.json" "$kind" "$source"
  key=$(jq -r .subject "$R/fixture.json")
  separate_pod_fixture "$kind" "$key" "$source" >>"$R/fixture.log" 2>&1 || fail "the world's repository failed; see $R/fixture.log"
  if [ "$kind" = implementer ]; then
    head=$(git -C "$R/src" rev-parse HEAD)
  else
    head=$(git -C "$R/src" rev-parse "legion/$key")
    seed_ts separate-pod-record "$R/fixture.json" "$head" "$separate_pod_pr"
  fi
  "$bun_bin" "$here/separate-pod.ts" world "$kind" "$R/fixture.json" "$R/cwd" "$R/world.json" || fail "separate-pod.ts world $kind failed"
  separate_pod_routes "$kind" "$key" "$head" >"$R/fixtures.json"
  mkdir -p "$R/texts"
  "$bun_bin" "$here/separate-pod.ts" world-request "$R/fixture.json" "$R/world.json" "$separate_pod_repo" "$separate_pod_default_branch" \
    >"$R/texts/world-request.json" || fail "separate-pod.ts world-request failed"
  "$bun_bin" "$here/separate-pod.ts" standin-issues "$R/fixture.json" "$R/world.json" >"$R/texts/issues.json" ||
    fail "separate-pod.ts standin-issues failed"
  if [ "$source" != fits ]; then
    printf '%s\n' \
      'Run the fast checks in your assigned workspace. This fixture has no authorized build Job for the full tests.' \
      >"$R/deployment-instructions.md"
  fi
  if [ "$source" = guard ] || [ "$source" = oom ]; then
    local project role
    project=$(jq -er '.project' "$R/texts/world-request.json")
    role=$(jq -er '.role' "$R/texts/world-request.json")
    "$bun_bin" "$here/separate-pod.ts" role-message "$source" "$root" "$project" "$key" "$role" \
      >"$R/role-message.json" || fail "separate-pod.ts role-message failed for $source in $root"
  fi
  printf '%s\n' "JJ_USER=Rig Worker" "JJ_EMAIL=rig@example.invalid" "GIT_AUTHOR_NAME=Rig Worker" \
    "GIT_AUTHOR_EMAIL=rig@example.invalid" "GIT_COMMITTER_NAME=Rig Worker" "GIT_COMMITTER_EMAIL=rig@example.invalid" >"$R/pane.extra"
  scored_session "$1"
}

run_controller_p0() {
  local project
  require_label_texts "$co" "$3"
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  project=$("$bun_bin" -e '
    const { controllerP0ProjectKey } = await import(process.argv[1]);
    console.log(controllerP0ProjectKey(process.argv[2]));
  ' "$here/controller-p0-seed.ts" "$R") || fail "could not name a project for the controller run"
  cp "$here/worlds/controller-p0/fixtures.json" "$R/fixtures.json"
  own_dispatch project "$co"
  seed_ts controller-p0 "$R/fixture.json" "$project"
  controller_session "$1" /opt/legion/bin
}


path_check_defect='path check: a scripted defect exercises reporting through the label daemon'

forward_world_name() {
  local value=${SKILL_SCENARIOS_FORWARD_WORLD:-}
  [[ $value =~ ^[a-z0-9][a-z0-9-]*$ ]] || fail "case runs need a forward world name"
  "$bun_bin" "$here/run-names/run-names.ts" forward-world "$scenario" "$value" ||
    fail "$value is not an active world of $scenario"
  printf '%s\n' "$value"
}

forward_holds() {
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  "$bun_bin" -e '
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

daemon_request() {
  local omp pane_daemon=label
  case ${SKILL_SCENARIOS_PATH_CONTROL:-} in
  '') ;;
  intercept)
    [ "${SKILL_SCENARIOS_PATH_CHECK:-}" = 1 ] || fail "intercept is the path check's control: it needs SKILL_SCENARIOS_PATH_CHECK=1"
    pane_daemon=intercept-report
    ;;
  *) fail "SKILL_SCENARIOS_PATH_CONTROL is '$SKILL_SCENARIOS_PATH_CONTROL': it is intercept, or unset" ;;
  esac
  omp=$(rig_omp "$pin" "$pin_sha256") || exit 1
  jq -n --slurpfile w "$1/world.json" --arg world "$1" --arg dispatch "${2:-http://127.0.0.1:$dispatch_port}" \
    --arg dispatchToken "$work/services/dispatch-token" --arg broker "http://127.0.0.1:$broker_port" --arg envoy "$(service_value ENVOY_URL)" \
    --arg ghLog "$R/calls.jsonl" \
    --arg omp "$omp" --arg home "$R/home" --arg profile "$profile" --arg paneLogs "$R/panes" \
    --arg caseRepository "${case_repository:-}" \
    --arg paneDaemon "$pane_daemon" --arg runDir "$R" --arg envoyToken "$(service_value ENVOY_TOKEN_FILE)" '
    $w[0] as $w
    | {moment: $w.moment, role: $w.role, issue: $w.issue, steps: $w.steps, world: $world,
       dispatchUrl: $dispatch, dispatchTokenFile: $dispatchToken, brokerUrl: $broker, envoyUrl: $envoy,
       ghLog: $ghLog, omp: $omp, home: $home, profile: $profile,
       paneLogs: $paneLogs, paneDaemon: $paneDaemon, runDir: $runDir, envoyTokenFile: $envoyToken}
    | if $caseRepository == "" then . else . + {caseRepository: $caseRepository} end'
}

forward_ready() {
  local i why='' bound=300
  for ((i = 0; i < bound * 2; i++)); do
    if [ -s "$R/ready.json" ]; then
      why=$(forward_holds RigDaemonReady "$R/ready.json") && return 0
    fi
    kill -0 "$entry_pid" 2>/dev/null ||
      fail "label-texts.sh daemon of the label at $co exited before it wrote ready.json; see $evidence/logs/entry.log"
    sleep 0.5
  done
  [ -z "$why" ] || fail "$R/ready.json fails RigDaemonReady: $why"
  fail "the label daemon took no claims/ready of the real pane within ${bound}s: no ready.json; see $evidence/logs/entry.log"
}

forward_results() {
  (cd "$root/packages/dispatch" && DISPATCH_E2E_PORT=$dispatch_port "$bun_bin" "$here/seed.ts" results-hold "$R/fixture.json" "$1") 2>&1
}

forward_script() {
  local sessions identity taskRun tries
  sessions=$(forward_sessions)
  taskRun=$(jq -er .taskRun "$R/ready.json")
  for ((tries = 0; tries < 40; tries++)); do
    identity=$(jq -cer --arg run "$taskRun" '
      .. | strings | capture("Task report identity: (?<data>\\{[^\\n]+\\})").data
      | fromjson | select(.run == $run)' "$sessions"/*.jsonl 2>/dev/null) &&
      [ -n "$identity" ] && break
    sleep 0.25
  done
  [ -n "$identity" ] || fail "the worker transcript contains no report identity for $taskRun"
  jq -n --slurpfile request "$R/daemon-request.json" --slurpfile ready "$R/ready.json" \
    --arg defect "$path_check_defect" --argjson identity "$identity" '
    {calls: [
      {tool: "envoy_publish", input: {
        topic: $ready[0].architectTopic,
        message: ([$request[0].issue, $ready[0].task, $ready[0].head, $defect] | join(" "))
      }},
      {tool: "legion", input: {op: "handoff_complete", summary: "path check", plan_rating: 3, plan_reason: "path check",
        task_report: $identity}}]}' \
    >"$evidence/standin-script.json"
}

forward_sessions() {
  local sessions
  sessions=$(jq -r '.sessionDir // empty' "$R/ready.json" 2>/dev/null) || return 1
  [ -n "$sessions" ] || return 1
  printf '%s\n' "$sessions"
}

forward_turned() {
  local sessions
  sessions=$(forward_sessions) || return 1
  grep -qs '"role":"assistant"' "$sessions"/*.jsonl
}

forward_current() {
  local status=$1 sessions file
  sessions=$(forward_sessions) || return 1
  for file in "$sessions"/*.jsonl; do
    [ "$status" -nt "$file" ] || return 1
  done
}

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

seed_forward_tree() {
  local dispatch_db
  run_database_url dispatch_db SKILL_SCENARIOS_POSTGRES_URL "$1" "$2" "seeding the forward tree" ||
    fail "$dispatch_db"
  seed_ts forward "$R/fixture.json" "$3" "$dispatch_db"
}

fetch_case_repository() {
  local bundle=$1 dest=$2 source repo commit base common_dir case_objects=${SKILL_SCENARIOS_CASE_OBJECTS:-}
  source=$("$bun_bin" "$here/case-world.ts" source "$bundle") || return
  repo=$(jq -er '.repository | select(test("^[A-Za-z0-9_-][A-Za-z0-9_.-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*$"))' <<<"$source") || return
  commit=$(jq -er .commit <<<"$source") || return
  base=$(jq -er .baseCommit <<<"$source") || return
  local -a public_git=(env -i "PATH=$PATH" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 GIT_ALLOW_PROTOCOL=https git)
  common_dir=$("${public_git[@]}" -C "$root" rev-parse --path-format=absolute --git-common-dir) || return
  local -a alternates=("$common_dir/objects")
  if [ -n "$case_objects" ]; then
    if [[ $case_objects != /* || $case_objects == *$'\n'* ]] ||
      [ ! -r "$case_objects" ] || [ ! -x "$case_objects" ] ||
      [ ! -d "$case_objects/info" ] || [ ! -d "$case_objects/pack" ]; then
      printf 'SKILL_SCENARIOS_CASE_OBJECTS must name an absolute, readable Git object directory with info and pack subdirectories: %q\n' "$case_objects" >&2
      return 1
    fi
    alternates+=("$case_objects")
  fi
  "${public_git[@]}" init --bare --quiet --template= "$dest" &&
    printf '%s\n' "${alternates[@]}" >"$dest/objects/info/alternates" &&
    "${public_git[@]}" -C "$dest" fetch --quiet --no-tags "https://github.com/$repo.git" \
      "$commit:refs/case/commit" "$base:refs/case/base" &&
    "${public_git[@]}" -C "$dest" merge-base "$commit" "$base"
}

prepare_case_checkout() (
  local world=$1 source=$2 origin=$3 workspace=$4 case_tmp=${3%/*}
  local fields issue revision base head base_branch track head_branch branch objects actual
  umask 077
  fields=$(jq -er '[.issue, .case.commit, .case.baseCommit, .case.headCommit, .case.baseBranch,
    (.mergeForward == true or .moment == "implementing"), (.case.headBranch // "")] | @tsv' "$world") ||
    fail "could not read the case revisions and branches from $world"
  IFS=$'\t' read -r issue revision base head base_branch track head_branch <<<"$fields"
  [[ -n $issue && $revision =~ ^[0-9a-f]{40}$ && $base =~ ^[0-9a-f]{40}$ && $head =~ ^[0-9a-f]{40}$ ]] ||
    fail "$world must name an issue and full case commit, base commit and head commit"
  branch=legion/$issue
  [ "$base_branch" != "$branch" ] || fail "case base branch $base_branch is also the issue branch"
  mkdir -p "$case_tmp/home" || fail "could not create the private case checkout directory $case_tmp"
  local -a isolated=(env -i "PATH=$PATH" "HOME=$case_tmp/home" "JJ_CONFIG=$case_tmp/home/no-jj-config.toml"
    GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 GIT_ALLOW_PROTOCOL=file
    'JJ_USER=Legion test' JJ_EMAIL=legion-test@example.invalid)
  local -a git=("${isolated[@]}" git) jj=("${isolated[@]}" jj)
  "${git[@]}" check-ref-format "refs/heads/$branch" && "${git[@]}" check-ref-format "refs/heads/$base_branch" ||
    fail "invalid case base or issue branch in $world"
  "${git[@]}" -C "$source" cat-file -e "$revision^{commit}" ||
    fail "the case repository has no recorded revision $revision"
  objects=$("${git[@]}" -C "$source" rev-parse --path-format=absolute --git-path objects) ||
    fail "could not find the case repository's objects at $source"
  "${git[@]}" init --bare --quiet --template= --initial-branch="$base_branch" "$origin" &&
    mkdir -- "$origin/hooks" &&
    printf '%s\n' "$objects" >"$origin/objects/info/alternates" &&
    "${git[@]}" -C "$origin" update-ref "refs/heads/$base_branch" "$base" &&
    "${git[@]}" -C "$origin" update-ref "refs/heads/$branch" "$head" ||
    fail "could not seed the case origin with $base_branch at $base and $branch at $head"
  if [ -n "$head_branch" ] && [ "$head_branch" != "$branch" ] && [ "$head_branch" != "$base_branch" ]; then
    "${git[@]}" check-ref-format "refs/heads/$head_branch" &&
      "${git[@]}" -C "$origin" update-ref "refs/heads/$head_branch" "$head" ||
      fail "could not seed the recorded head branch $head_branch at $head"
  fi
  "${git[@]}" -C "$origin" merge-base "$head" "$base" ||
    fail "case head $head and base $base have no readable common ancestor"
  "${git[@]}" clone --shared --quiet --template= "$origin" "$workspace" ||
    fail "could not clone $base_branch into the case workspace"
  (cd "$workspace" && "${jj[@]}" git init --colocate) ||
    fail "could not initialize the colocated Jujutsu case workspace"
  "${jj[@]}" -R "$workspace" new "$branch@origin" ||
    fail "could not create the working copy at the recorded issue head"
  if [ "$track" = true ]; then
    "${jj[@]}" --ignore-working-copy -R "$workspace" bookmark track "$branch@origin" ||
      fail "could not track the case bookmark $branch@origin"
  fi
  actual=$("${jj[@]}" --ignore-working-copy -R "$workspace" log -r @- --no-graph -T commit_id) ||
    fail "could not read the Jujutsu case workspace's working parent"
  [ "$actual" = "$head" ] || fail "case workspace is at $actual, want the recorded case head $head"
  printf 'case workspace working parent %s\n' "$actual"
)

run_forward() {
  local scenario=$2 dir=$R/case-world why head bound=${SKILL_SCENARIOS_TIMEOUT:-1500}
  local case_repository=$R/tmp/case-repository.git case_id kind
  local database delivery='' github_port
  local prepared_origin=$R/tmp/case-checkout/origin.git prepared_workspace=$R/tmp/case-checkout/workspace
  mkdir -p -m 700 "$R/tmp"
  if [ "${SKILL_SCENARIOS_PATH_CHECK:-}" = 1 ]; then
    local -a fixture_git=(env GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null git)
    "${fixture_git[@]}" init --quiet --template= -b main "$case_repository" &&
      "${fixture_git[@]}" -C "$case_repository" -c user.name='Rig Worker' -c user.email=rig@example.invalid \
        commit --quiet --allow-empty -m 'Create the path check repository' ||
      fail "the path check's repository could not build"
    head=$("${fixture_git[@]}" -C "$case_repository" rev-parse HEAD)
    "$bun_bin" "$here/case-world.ts" path-check "$head" "$dir" ||
      fail "the path check's case could not build"
  else
    [ -n "${SKILL_SCENARIOS_CASE_BUNDLE:-}" ] || fail "a forward run needs a staged case bundle"
    fetch_case_repository "$SKILL_SCENARIOS_CASE_BUNDLE" "$case_repository" >"$evidence/logs/case-git.log" 2>&1 ||
      fail "case ${SKILL_SCENARIOS_CASE_BUNDLE##*/} could not fetch its recorded commit and base; see $evidence/logs/case-git.log"
    why=$("$bun_bin" "$here/case-world.ts" build "$SKILL_SCENARIOS_CASE_BUNDLE" "$dir" "$case_repository" 2>&1) ||
      fail "case ${SKILL_SCENARIOS_CASE_BUNDLE##*/} could not build: $why"
  fi
  case_id=$(jq -er .case.id "$dir/world.json")
  kind=$(jq -r '[.scenario, .world] | join("/")' "$dir/world.json")
  [ "$kind" = "$scenario/$3" ] || fail "case $case_id belongs to $kind, not $scenario/$3"
  require_label_texts "$co" "$4"
  why=$("$bun_bin" "$here/score.ts" forward-world "$dir" 2>&1) || fail "the world $scenario/$3 is refused: $why"
  prepare_case_checkout "$dir/world.json" "$case_repository" "$prepared_origin" "$prepared_workspace" >>"$evidence/logs/case-git.log" 2>&1 ||
    fail "case $case_id could not prepare its recorded workspace; see $evidence/logs/case-git.log"
  cp "$dir/fixtures.json" "$R/"
  cp "$dir/world.json" "$dir/anchors.json" "$R/"
  jq -r '.case | "case-commit \(.commit)", "case-head \(.headCommit)"' "$dir/world.json" >>"$maps/built-from/$1"
  if jq -e '.case.input.kind == "comment" or .moment == "retro-closed"' "$dir/world.json" >/dev/null; then
    delivery=with-comments
  fi
  start_forward_github "$dir/world.json" "$bound"
  own_dispatch '' "$co" "$delivery" "$github_port"
  database=$(jq -er '.database | select(test("^run_[a-z0-9_]+$"))' "$R/dispatch.json") ||
    fail "no scratch database in $R/dispatch.json"
  (
    set +x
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
  RIG_TEXTS_NATS_URL=$(service_value ENVOY_NATS_URL) RIG_TEXTS_POSTGRES_URL=$pg_url RIG_TEXTS_DISPATCH_DATABASE=$database \
    RIG_TEXTS_PREPARED_WORKSPACE=$prepared_workspace RIG_TEXTS_PREPARED_ORIGIN=$prepared_origin \
    start_process entry bash "$co/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" \
    daemon "$R/daemon-request.json" "$R/ready.json" "$R/status.json" "$R/record.json"
  forward_ready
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
  if [ "${SKILL_SCENARIOS_PATH_CHECK:-}" = 1 ]; then
    why=$("$bun_bin" "$here/score.ts" path-check "$R" 2>&1) || fail "$why"
    [[ "$why" = "PATH OK "* ]] || fail "$why"
    printf '%s\n' "$why"
  fi
}

build_label_texts() {
  if [ "${SKILL_SCENARIOS_PATH_CHECK:-}" = 1 ] ||
    { [ "${scenario:-}" = controller-p0 ] && [ -n "${SKILL_SCENARIOS_PREBUILT_TEXTS:-}" ] && current_prebuilt "$co"; }; then
    label_texts build --compile
  else
    label_texts build
  fi
}

cmd_forward_cell() {
  [ $# = 4 ] || fail "usage: rig.sh forward-cell <forward-only|forward-owner> <label> <world> <cases>"
  "$bun_bin" "$here/score.ts" forward-cell "$maps/runs" "$@"
}

rig_files=$here

cmd_label_tree() {
  [ $# = 3 ] || [ $# = 4 ] || fail "usage: rig.sh label-tree <name> <commit> <manifest|-> [<files dir>]"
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
    lines=$("$bun_bin" -e '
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
  git -C "$tree" diff --cached --numstat "$commit" >"$dir/diff.numstat"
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

label_tree_apply() {
  local tree=$1 kind path commit patch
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
  drop | replace)
    [ -f "$tree/$path" ] || {
      echo "the label tree holds no file $path" >&2
      return 1
    }
    if [ "$kind" = drop ]; then
      label_tree_text "$tree/$path" "$rig_files/$(jq -r .textFile <<<"$2")" ""
    else
      label_tree_text "$tree/$path" "$rig_files/$(jq -r .oldFile <<<"$2")" "$rig_files/$(jq -r .newFile <<<"$2")"
    fi
    ;;
  *)
    echo "no verb $kind" >&2
    return 1
    ;;
  esac
}

label_tree_text() {
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  "$bun_bin" -e '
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

cmd_unpatch_holds() {
  [ $# = 2 ] || [ $# = 3 ] || fail "usage: rig.sh unpatch-holds <name> [<base>] <patch>"
  local dir=$work/label-trees/$1 base patch from want got staged index why differ against
  patch=$(realpath -e -- "${!#}") || fail "the patch ${!#} does not exist"
  [ -f "$dir/label-tree" ] || fail "no label tree $1 under $work/label-trees"
  if [ $# = 3 ]; then
    base=$work/label-trees/$2
    [ -f "$base/label-tree" ] || fail "no label tree $2 under $work/label-trees"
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

plans_source() {
  jq -c --arg commit "$2" --arg sha256 "$(sha256sum <"$1" | cut -d' ' -f1)" --arg project "$world_project" '
    ([.issues[].issue] | unique | sort_by(sub("^.*-"; "") | tonumber)) as $keys
    | {commit: $commit, sha256: $sha256,
       keyMap: ({(.project): $project} + ([range(0; $keys | length) | {($keys[.]): "\($project)-\(. + 1)"}] | add // {}))}' "$1"
}

cmd_plans_capture() {
  [ $# = 2 ] || fail "usage: rig.sh plans-capture <historical checkout> <out dir>"
  local co out status=0 commit driver=scripts/e2e/plan-ratings.sh
  co=$(cd "$1" && pwd -P) || fail "no checkout $1"
  (cd "$co" && [ -f "$driver" ]) ||
    fail "plans-capture requires a historical checkout with $driver: $co has no driver"
  out=$(realpath -m -- "$2")
  mkdir -p "$out"
  commit=$(git -C "$co" rev-parse HEAD) || fail "cannot read the commit of $co"
  note "the plans capture at $co ($commit)"
  (
    cd "$co" &&
      PLAN_RATINGS_PLANS_ANSWER="$out/plans-answer.driver.json" bash "$driver"
  ) >"$out/plans-capture.log" 2>&1 || status=$?
  [ "$status" = 0 ] || fail "$driver at $co exited $status; see $out/plans-capture.log"
  decode_plans_answer "$out/plans-capture.log" "$out/plans-answer.json"
  cmp -s "$out/plans-answer.json" "$out/plans-answer.driver.json" ||
    fail "the answer decoded from $out/plans-capture.log is not the file the driver wrote, $out/plans-answer.driver.json"
  plans_source "$out/plans-answer.json" "$commit" >"$out/plans-answer.source"
  note "plans-answer.json, $(wc -c <"$out/plans-answer.json") bytes, sha256 $(jq -r .sha256 "$out/plans-answer.source"), key map $(jq -c .keyMap "$out/plans-answer.source")"
}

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

scored_scenario() {
  local row
  row=$("$bun_bin" "$here/scored-scenarios.ts" "$1" caseVariable caseReader run cell quota arms gateway429 labelFeatures 2>&1) ||
    fail "$row"
  read -r case_var case_reader run_command cell_command quota arms gateway_429 label_features <<<"$row"
  case $quota in
  scored | eligible) ;;
  *) fail "$1's row of scored-scenarios.ts counts its quota by '$quota', which is neither scored nor eligible" ;;
  esac
}

scored_scenarios() {
  "$bun_bin" "$here/scored-scenarios.ts" || fail "scored-scenarios.ts could not list the scored scenarios"
}

is_scored_scenario() {
  local scored
  scored=$(scored_scenarios) || exit 1
  grep -qxF -- "$1" <<<"$scored"
}

run_scenario() {
  local scenario
  scenario=$("$bun_bin" "$here/run-names/run-names.ts" scenario "$1" 2>&1) || fail "$scenario"
  printf '%s\n' "$scenario"
}

run_rows() {
  local dir
  for dir in "$maps/runs/$1-$3-$2-"*; do
    [[ ${dir##*/} =~ ^$1-$3-$2-[0-9]+$ ]] && [ -f "$dir/row.json" ] || continue
    printf '%s\n' "$dir"
  done
}

scored_count() {
  [ -n "${quota:-}" ] || scored_scenario "$1"
  if [ "$quota" = eligible ]; then
    "$bun_bin" "$here/score.ts" quota "$maps/runs" "$2" "$3"
    return
  fi
  local dir n=0
  while IFS= read -r dir; do
    [ "$(jq -r .outcome "$dir/row.json")" = scored ] || continue
    n=$((n + 1))
  done < <(run_rows "$1" "$2" "$3")
  printf '%s\n' "$n"
}

gateway_429_count() {
  local dirs=()
  mapfile -t dirs < <(run_rows "$1" "$2" "$3")
  "$bun_bin" "$here/owner-cases-run.ts" gateway-429 --count "${dirs[@]}"
}

score_scored_run() {
  "$bun_bin" "$here/score.ts" runs "$maps/runs" --run "$1" >/dev/null || fail "score.ts runs --run $1 failed"
}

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

name_gateway_429() {
  local row=$maps/runs/$1/row.json limited
  [ "$(jq -r .outcome "$row")" = rig-error ] || return 0
  limited=$("$bun_bin" "$here/owner-cases-run.ts" gateway-429 "$maps/runs/$1") || limited=''
  [ -n "$limited" ] || return 0
  ! jq -e '.error | test("\\b429\\b")' "$row" >/dev/null || return 0
  jq -c --arg limited "$limited" '.error += "; a turn of the run ended on a gateway 429: \($limited)"' "$row" >"$row.new"
  mv -- "$row.new" "$row"
}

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
  prune=( \( -type d \( -name home -o -name secrets \) -o -name pane.env
    -o -path "$run_tree/tmp/case-repository.git" -o -path "$run_tree/tmp/case-checkout"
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

unpack_fresh() {
  local fresh
  fresh=$(mktemp -d "$3/.unpack.XXXXXX") || fail "cannot make a directory under $3 to unpack $1 in"
  tar -xzf "$1" -C "$fresh" --no-same-owner || fail "the unpack of $1 failed"
  [ -d "$fresh/$2" ] && [ ! -L "$fresh/$2" ] || fail "$1 holds no directory $2"
  printf '%s\n' "$fresh"
}

sorted_counts() {
  local sorted
  sorted=$(printf '%s' "$1" | tr ' ' '\n' | sort -n | paste -sd' ')
  printf '%s' "${sorted// / and }"
}

same_row() {
  [ "$(jq -S -c 'del(.pack)' "$1" 2>/dev/null)" = "$(jq -S -c . "$2" 2>/dev/null)" ]
}

lay_built_from() {
  mkdir -p -- "${2%/*}"
  rm -f -- "$2"
  [ -f "$1/built-from" ] && [ ! -L "$1/built-from" ] || return 1
  mv -- "$1/built-from" "$2" || fail "the built-from of $1 could not be moved to $2"
}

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

stored_run_fields() {
  # shellcheck disable=SC2016 # JavaScript for bun, not shell
  "$bun_bin" -e '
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
  ' "$here/run-names/run-names.ts" "$here/scored-scenarios.ts"
}

cmd_check_stored() {
  [ $# -ge 2 ] || fail "usage: rig.sh check-stored <dir> <job log>..."
  local dir=$1 log line file name run object hex faults joined kase label form want problem fresh built fields scenario='' run_scenario
  local left=0 faulted=0 listed=0 unknown=0 uncovered=0 status cells shown cell counts clashing
  local nocount=0 clashed=0 surplus=0 unrun=0 scored_names
  local -A logged=() named=() conflict=() rowstored=() ran=() saw=() seen=() scored=() clash_key=()
  local key outcome filled eligible case_var case_reader run_command cell_command quota arms gateway_429 label_features
  scored_names=$("$bun_bin" "$here/scored-scenarios.ts" | paste -sd'|') && [ -n "$scored_names" ] ||
    fail "scored-scenarios.ts could not list the scored scenarios"
  local cell_count_re='^cell ('"$scored_names"') ([A-Za-z0-9_-]+) ([A-Za-z0-9-]+): .* count ([0-9]+)[;,]'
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
  scored_scenario "$scenario"
  for log in "$@"; do
    while IFS= read -r line; do
      [[ $line =~ $cell_count_re ]] && [ "${BASH_REMATCH[1]}" = "$scenario" ] || continue
      key=${BASH_REMATCH[2]}$'\t'${BASH_REMATCH[3]}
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
    cells=$("$bun_bin" "$here/score.ts" cells "$dir/checked" "$scenario" "$counts")
    status=$?
  fi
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
    filled=$("$bun_bin" "$here/score.ts" quota "$dir/checked") ||
      fail "score.ts quota could not count $scenario runs in $dir/checked"
    while IFS=$'\t' read -r label kase eligible; do
      [ -n "$label" ] || continue
      scored[$label$'\t'$kase]=$eligible
    done <<<"$filled"
  fi
  while IFS=$'\t' read -r run run_scenario kase label form; do
    [ -n "$run_scenario" ] || continue
    [ "$cell_command" != - ] || continue
    key=$label$'\t'$kase
    seen[$key]=$((${seen[$key]:-0} + 1))
    if [ "$quota" = scored ]; then
      outcome=$(jq -r '.outcome // empty' "$dir/checked/$run/row.json" 2>/dev/null)
      [ "$outcome" != scored ] || scored[$key]=$((${scored[$key]:-0} + 1))
    fi
    jq -e -n --slurpfile cell <(printf '%s\n' "$cells") --arg run_label "$label" --arg case "$kase" --arg form "$form" \
      '[$cell[] | select(.label == $run_label and (.cell == $case or (.cell | endswith("/" + $case) or ($form != "" and (endswith("/" + $form)
        or startswith("item:" + $form + "/") or startswith("control:" + $form + "/"))))))] | length > 0' >/dev/null && continue
    echo "UNKNOWN: no cell covers $label $kase: its runs are in none, so nothing was measured of it"
    uncovered=$((uncovered + 1))
  done <<<"$fields"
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
  if [ "$faulted" != 0 ] || [ "$left" != 0 ] || [ "$unknown" != 0 ] || [ "$uncovered" != 0 ] ||
    [ "$nocount" != 0 ] || [ "$clashed" != 0 ] || [ "$surplus" != 0 ] || [ "$unrun" != 0 ]; then
    echo "check-stored: $faulted of ${#named[@]} runs are rig errors of the store, $left entries of the download were left out, $unknown cells are UNKNOWN at the counts the Job ran, $uncovered runs are in no cell, $nocount cases the logs name no count for, $clashed cases whose logs name two counts, $surplus cases hold scored runs beyond their count, and $unrun cases a cell line names have no run"
    return 1
  fi
}

read_label_features() {
  local features
  features=$(
    [ -z "${5:-}" ] || exec 2>>"$5"
    "$bun_bin" "$here/label-features.ts" "$1" "$work/features"
  ) || fail "$4"
  cp -- "$features" "$2"
  printf '%s %s\n' "$3" "$(<"$2")"
}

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

cmd_batch_scored() {
  [ $# -ge 3 ] || fail "usage: rig.sh batch-scored <scored scenario> <count> <label>..."
  local scenario=$1 count=$2 label case case_var case_reader run_command cell_command quota arms gateway_429 label_features
  scored_scenario "$scenario"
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
  [[ ${SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS-0} =~ ^(0|[1-9][0-9]{0,8})$ ]] ||
    fail "SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS '${SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS}' is not a whole number from 0 to 999999999"
  [[ ${SKILL_SCENARIOS_TURN_TIMEOUT-1} =~ ^[1-9][0-9]{0,8}$ ]] ||
    fail "SKILL_SCENARIOS_TURN_TIMEOUT '${SKILL_SCENARIOS_TURN_TIMEOUT}' is not a whole number from 1 to 999999999"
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

cmd_cell() {
  [ $# = 4 ] || fail "usage: rig.sh cell <scenario> <label> <case> <count>"
  local case_var case_reader run_command cell_command quota arms gateway_429 label_features
  scored_scenario "$1"
  [ "$cell_command" != - ] || fail "$1's cells are decided by rig.sh forward-cell"
  "$cell_command" "$2" "$3" "$4"
}

owner_walk_cell() {
  "$bun_bin" "$here/score.ts" cell "$maps/runs" owner-walk "$owner_walk_stage" "$1" "$2" "$3"
}

separate_pod_cell() {
  "$bun_bin" "$here/score.ts" cell "$maps/runs" separate-pod - "$1" "$2" "$3"
}

controller_p0_cell() {
  "$bun_bin" "$here/score.ts" cell "$maps/runs" controller-p0 step3 "$1" "$2" "$3"
}

# shellcheck disable=SC2016 # the backticks are Markdown's fences, not substitutions
cmd_evidence() {
  local scenario=${1:-owner-walk} dir
  printf '# Scored runs of %s\n\nThe rig: %s\n\n## Labels\n' "$scenario" "$(checkout_commit "$root")"
  for dir in "$maps/profiles"/*/; do
    [ -f "$dir/built-from" ] || continue
    printf '\n### %s\n\n```text\n%s\n```\n' "$(basename -- "$dir")" "$(<"$dir/built-from")"
  done
  printf '\n## Cells\n\n```json\n%s\n```\n\n## Runs\n' "$("$bun_bin" "$here/score.ts" cells "$maps/runs" "$scenario" 2>&1)"
  for dir in "$maps/runs/$scenario"-*/; do
    [ -f "$dir/row.json" ] || continue
    printf '\n### %s\n\nModel: %s\n\n```json\n%s\n```\n' "$(basename -- "$dir")" \
      "$(paste -sd' ' "$dir/model.txt" 2>/dev/null || echo none)" "$(jq . "$dir/row.json")"
  done
}

cmd_score() {
  local scenario=${1:-} dir scored names=() scenarios=() case_var case_reader run_command cell_command quota arms gateway_429 label_features
  if [ -n "$scenario" ] && is_scored_scenario "$scenario"; then
    scenarios=("$scenario")
  else
    "$bun_bin" "$here/score.ts" runs "$maps/runs" "$@" || return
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
    "$bun_bin" "$here/score.ts" cells "$maps/runs" "$scored" || return
    [ "$arms" != yes ] || "$bun_bin" "$here/score.ts" arms "$maps/runs"
  done
}

map_run() {
  local dir
  dir=$work/runs/$(openssl rand -hex 8)
  mkdir -p "$dir" "$maps/runs"
  ln -s -- "../../runs/${dir##*/}" "$maps/runs/$1"
  printf '%s\n' "$dir"
}

run_name() {
  local name=$1${2:+-$2}-$3-$4 fields
  fields=$("$bun_bin" "$here/run-names/run-names.ts" fields "$name") || fail "run-names.ts could not read the run name $name"
  jq -e --arg s "$1" --arg c "$2" --arg l "$3" --arg n "$4" \
    '.scenario == $s and .case == $c and .label == $l and .n == ($n | tonumber)' <<<"$fields" >/dev/null ||
    fail "label $3 makes the run name $name, which run-names.ts reads as $(jq -r 'if . == null then "no run name" else "scenario \(.scenario), case \(if (.case // "") == "" then "none" else .case end), label \(.label) and number \(.n)" end' <<<"$fields"), not as scenario $1, case ${2:-none}, label $3 and number $4: give the label another name"
  printf '%s\n' "$name"
}

run_deadline() {
  local seconds=${1:-${SKILL_SCENARIOS_TIMEOUT:-1500}} now=$EPOCHREALTIME
  [ -z "${run_deadline_given:-}" ] || return 0
  [[ $seconds =~ ^[1-9][0-9]*$ ]] ||
    fail "the deadline's bound is '$seconds', not a whole number of seconds (SKILL_SCENARIOS_TIMEOUT, or SKILL_SCENARIOS_TURN_TIMEOUT for an owner-cases session)"
  export LEGION_PROOF_DEADLINE_MS=$((${now%.*} * 1000 + 10#${now#*.} / 1000 + seconds * 1000))
}

cmd_run() {
  [ $# = 5 ] || fail "usage: rig.sh run <ask-on-message|measure-before-ask|tester-proof|brainstorm|spec-writing|spec-rewrite|owner-walk|owner-cases|separate-pod|controller-p0|forward-only|forward-owner> <label> <n> <index> <start>"
  local scenario=$1 label=$2 n=$3 index=$4 start=$5 name old run_case='' case_var case_reader run_command='' cell_command quota arms gateway_429 label_features
  export run_deadline_given=${LEGION_PROOF_DEADLINE_MS:+1}
  run_deadline
  load_label "$label"
  [[ $n =~ ^[0-9]+$ ]] || fail "run number '$n' is not a number"
  [[ $index =~ ^[0-9]+$ && $start =~ ^[0-9]+$ ]] || fail "run index '$index' or batch start '$start' is not a number"
  [ -f "$services_env" ] || fail "a run needs its batch's services: run \`rig.sh batch $scenario 1 $2\` (\`rig.sh batch-scored $scenario 1 $2\` for a scored scenario)"
  case $scenario in
  ask-on-message | measure-before-ask | tester-proof | brainstorm | spec-writing | spec-rewrite) ;;
  *)
    if is_scored_scenario "$scenario"; then
      scored_scenario "$scenario"
      run_case=$("$case_reader") || exit 1
    fi
    ;;
  esac
  name=$(run_name "$scenario" "$run_case" "$label" "$n") || exit 1
  if [ -L "$maps/runs/$name" ]; then
    old=$(readlink -f -- "$maps/runs/$name")
    [ "${old%/*}" != "$work/runs" ] || rm -rf -- "$old" "$(run_logs_dir "$old")"
    rm -f -- "$maps/runs/$name"
  fi
  R=$(map_run "$name")
  [ "${SKILL_SCENARIOS_SMOKE:-}" != 1 ] || : >"$R/smoke-mode"
  evidence=$(run_logs_dir "$R")
  if [ "$scenario" = separate-pod ]; then
    on_exit 'stop_run separate-pod'
  else
    on_exit stop_run
  fi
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
  forward-only | forward-owner) run_forward "$name" "$scenario" "$run_case" "$label" ;;
  *)
    [ -n "$run_command" ] || fail "unknown scenario $scenario"
    "$run_command" "$name" "$run_case" "$label"
    ;;
  esac
  echo "$name (${R##*/}): $(tail -n 1 "$R/out.txt")"
  [ ! -s "$R/no-route.log" ] || sed "s|^|$name (${R##*/}): |" "$R/no-route.log"
  [ ! -s "$R/case/no-route.log" ] || sed "s|^|$name (${R##*/}): |" "$R/case/no-route.log"
}

# shellcheck disable=SC2329 # on_exit's trap runs it
stop_batch() {
  local status=$? s sessions=() swept=0 cleanup_status=0
  stop_tree "${runs_pid:-}" || cleanup_status=$?
  for s in $(tmux list-sessions -F '#{session_name}' 2>/dev/null || true); do
    case $s in "$tag"-*) [ ! -d "$work/runs/${s#"$tag"-}" ] || sessions+=("$s") ;; esac
  done
  for s in "${sessions[@]}"; do stop_panes "$s" || cleanup_status=$?; done
  stop_env_processes "$work/runs" || swept=$?
  services_down || cleanup_status=$?
  [ "$swept" = 0 ] || return "$((status == 0 ? 1 : status))"
  return "$cleanup_status"
}

cmd_batch() {
  [ $# -ge 3 ] || fail "usage: rig.sh batch <ask-on-message|measure-before-ask|tester-proof|brainstorm|spec-writing|spec-rewrite> <runs> <label>..."
  local runs=$2 label n index=0 start parallel=${SKILL_SCENARIOS_PARALLEL:-5} scored
  batch_scenario=$1
  case $batch_scenario in
  ask-on-message | measure-before-ask | tester-proof | brainstorm | spec-writing | spec-rewrite) ;;
  *)
    ! is_scored_scenario "$batch_scenario" ||
      fail "$batch_scenario is a scored scenario: it runs with \`rig.sh batch-scored $batch_scenario <count> <label>...\`"
    scored=$(scored_scenarios) || exit 1
    fail "rig.sh batch runs ask-on-message, measure-before-ask, tester-proof, brainstorm, spec-writing or spec-rewrite, not $batch_scenario; a scored scenario (${scored//$'\n'/, }) runs with \`rig.sh batch-scored <scenario> <count> <label>...\`"
    ;;
  esac
  [[ $runs =~ ^[0-9]+$ ]] || fail "run count '$runs' is not a number"
  case $batch_scenario in spec-writing | spec-rewrite)
    [ $((runs * ($# - 2))) = 1 ] ||
      fail "a $batch_scenario batch takes one run of one label (got $runs of $(($# - 2))); run each label as its own batch"
    ;;
  esac
  shift 2
  for label in "$@"; do load_label "$label"; done
  local first=1
  case $batch_scenario in spec-writing | spec-rewrite)
    source_dir "$batch_scenario" "${SKILL_SCENARIOS_SOURCE:-}" >/dev/null
    require_superpowers "$batch_scenario" "$1"
    first=$(next_run "$batch_scenario" "$1")
    ;;
  esac
  for label in "$@"; do run_name "$batch_scenario" '' "$label" "$first" >/dev/null; done
  lock_services
  on_exit stop_batch
  services_up "$parallel"
  start=$(date +%s)
  for label in "$@"; do
    for n in $(seq "$first" $((first + runs - 1))); do
      index=$((index + 1))
      printf '%s %s %s %s %s\n' "$batch_scenario" "$label" "$n" "$index" "$start"
    done
  done | xargs -r -P "$parallel" -L 1 bash "$here/rig.sh" run &
  runs_pid=$!
  wait "$runs_pid"
}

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

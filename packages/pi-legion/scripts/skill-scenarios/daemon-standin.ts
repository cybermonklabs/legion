#!/usr/bin/env bun
/**
 * A stand-in for the Legion daemon that serves exactly the routes a Legion role's `legion` tool and
 * plugin hit in a skill scenario: the claim registration (`claims/register`, `claims/ready`, the
 * daemon's claim routes the plugin boots through), the session's activity report
 * (`claims/activity`, after each turn), what the claim owes (`claims/owed`, which the phase
 * reminder and the stall watch ask), the grant the tool mints in-process before each of its own
 * daemon calls (`grants`), the issue's record (`GET /legion/v1/issues/<key>/record`, the tool's
 * `read_record`, with `GET /legion/v1/state` beside it), the health route (`GET /healthz`, which
 * the tool's `read_build` reads for the contract this stand-in states on it), the phase completion
 * (`handoff/complete`, the tool's `handoff_complete`), and an owner's routes: `signoff`
 * (`sign_off`), `phase/backward` (`request_backward_move`), `tasks/stop` (`stop_task`),
 * `waves/release` (`release_children`), `gates/register` (`register_gate`) and `plans/register`
 * (`register_plan`). Each of the last eight redeems a grant. No credential route and no grant
 * file: a pane's `gh` and `git` read the rig's token from the gh files under its `GH_CONFIG_DIR`,
 * which `daemon-pane.go` writes, and no agent runs `legion` from bash.
 *
 * Every request and response body is the Go daemon's (`@legion/contracts/legion-api`): each body is
 * parsed with its route's schema, and one that does not parse is answered 400 naming the schema.
 * The grant rule mirrors the real daemon's: a grant lives for 60 seconds and redeems any number of
 * times while it lives; an unknown or expired grant id answers 403
 * `{"error":"Invalid or expired grant"}`. Nothing is single-use. A completion of a phase that ends
 * with a handoff record (daemon-pane.go's handoff word for the role's phase) must carry its
 * handoff report, `report`, and is refused 400 `HANDOFF_REPORT_REQUIRED` otherwise; a completion
 * of a phase that ends with none and carries one is refused 400 `HANDOFF_REPORT_UNEXPECTED`; both
 * as the real daemon refuses them (`L/api/handoff.go`). Any other completion, and every sign-off,
 * move back, task stop, release and gate registration, answers `{}`: the stand-in moves no phase,
 * so an issue's record keeps the phase it started in. The stand-in writes no handoff record to
 * Dispatch: it logs the report the completion carried, which the real daemon writes as the record
 * under the claim's session, and the rig's scorer reads that report from the log (score.ts
 * testerProof).
 *
 * `register_plan` is answered by the label's own route: the stand-in reads the plan's document from
 * the run's Dispatch (`--dispatch`), its latest version and the blocks of the version given, as the
 * label's Dispatch client reads them (`dispatch.Client.PlanDocument`), and runs
 * `bash <label>/packages/pi-legion/scripts/skill-scenarios/label-texts.sh plan-check <request>
 * <answer>` with that version as C2's plan request, in the stand-in's own environment, so the
 * entry finds the binaries its RIG_TEXTS_BIN names. It answers the entry's answer, its status and
 * its body. Before it reads a block it refuses what the label's route refuses before it reads one
 * (`api/plan.go`, planOwner and documentOfIssue), in the daemon's codes and words. An issue the
 * stand-in records (the claim's, and each issue of `--issues` in a phase) is the claim's where it
 * is in the claim's tree, and is refused 403 `ISSUE_OUTSIDE_TREE` otherwise. An issue it records
 * nothing of it reads from the run's Dispatch at the call, as the daemon does
 * (`GET /api/v1/issues/<key>`, the form of the daemon's issue reads that the replay serves; it reads
 * no project listing): 404 `ISSUE_NOT_FOUND` where Dispatch holds no such issue, 403
 * `ISSUE_OUTSIDE_TREE` where its Dispatch parent chain, each ancestor read the same way, does not
 * reach the claim's tree or first reaches an issue of another project (`api/architect.go`
 * treeChain), and 409 `ISSUE_ALREADY_RELEASED` where Dispatch shows it neither triage, backlog,
 * icebox nor todo; without `--dispatch` it is answered 500 `DISPATCH_UNAVAILABLE`. A plan taken
 * for such an issue records nothing, as the daemon gives it at generation 0: the state and the
 * record route name no such issue after it either. Then 404 `ARTIFACT_NOT_ON_ISSUE` for a document
 * Dispatch does not hold, holds on no issue, or holds on another issue than the request's. None of
 * these runs the entry. An entry that exits non-zero is answered 500, naming its exit and one line
 * of its stderr: the first line that names the plan request's field `roles` as unknown (`unknown
 * field "roles"`, a label whose plan-check takes no deployment roles), else its last line, else
 * that it printed nothing. So is an entry that leaves no answer, an answer whose status no response
 * carries (below 200, or a body on a status that has none), and a stand-in started without
 * `--label` or `--dispatch`: it never answers a plan on its own. A read of the run's Dispatch that
 * fails, and a version whose blocks cannot be read, are answered 502. A version Dispatch answers
 * with a stored file's bytes, a 2xx whose `Content-Disposition` names an attachment, is refused
 * unread 409 `PLAN_VERSION_STORED_FILE`, as the label's route refuses it (`api/plan.go` planAt),
 * and runs no entry.
 *
 * A request whose path net/http cannot unescape (a `%` that two hex digits do not follow) is
 * answered as the daemon's net/http server answers it before any route sees it, 400 with `400 Bad
 * Request` in plain text (go-request-path.ts); a path it unescapes names the record's key as the
 * daemon's mux reads it, each escape unescaped.
 *
 * Every request appends one JSON line to the log file (C3's `StandinLogLine`), the run's record of
 * what reached the daemon. A completion's line carries the report it carried; the line of an owner's
 * route carries its whole parsed body (`ownerBody`), and an activity report's line the report's
 * activity, with no claim token, session id or secret.
 *
 * Usage: `bun daemon-standin.ts <port> <log file> <boot token file> <project> <issue> <role>
 * <repository> <default branch> [<phase>] [--tree <root>] [--issues <file>]
 * [--generation <n> [<issue>]]
 * [--label <checkout>] [--roles <file>] [--dispatch <url> [<token file>]] [--agent-file <file>]
 * [--dispatch-writes <file>]`
 *
 * `bun daemon-standin.ts <port> <log file> <boot token file> <project key> controller
 * [--label <checkout>] [--notices <launch answer>]` serves registration, ready, grants, state,
 * health and the read-back of a controller notice (`controller/notice`) alone. The controller has
 * no tree or issue, and its state names the Dispatch project key. `--notices` is the run's launch
 * answer (`texts/launch-answer.json`), read at each read-back, since the launch writes it after
 * this stand-in starts: the read-back answers the notice the label's launch published under the
 * key asked (its `published` entry's `issue` and `notice`), as the daemon answers the notice its
 * outbox published, and `404 NOTICE_NOT_FOUND` for any other key, every key without the option.
 *
 * - The claim is `<role>` of `<issue>` in the tree of `<root>`, `<issue>` itself without `--tree`.
 *   Its issue stands in the phase its role works (daemon-pane.go's `phase`), or in `<phase>` for a
 *   role that works none (the architect, which daemon-pane.go's `phase` refuses), whose phase ends
 *   with no handoff record.
 *   A sub-owner's claim (role `sub-owner`) is at `planning` where no `<phase>` is given, and its
 *   token ends in the agent the label's launch named (its launch answer's `agent`), which the rig
 *   writes to `--agent-file`. The launch request
 *   names this stand-in's URL, so the stand-in starts before the launch answers: it reads the file
 *   at each `claims/register`, which the pane sends after the launch, and answers 500 naming the
 *   file where it is missing, empty or holds no agent name. The option names a sub-owner's claim
 *   alone, and a sub-owner's claim needs it.
 * - Every issue the state document holds is on `<repository>` and its `<default branch>`: rig.sh's
 *   tester-proof world, or the world an owner's run walks.
 * - `--issues` names the world's issues, `{key, tree, phase, status}` (`StandinIssues`), which the
 *   state and the record route answer beside the claim's. An issue in no phase is one the daemon
 *   records nothing of, so neither names it, and `register_plan` reads it from the run's Dispatch,
 *   whatever tree the file gives it. A file that gives the claim's issue another tree or phase than
 *   the command line does is refused.
 * - `--generation` is the generation the daemon records an issue at, the claim's issue without a
 *   key after the number, which the state and the record route answer, 1 without the option: an
 *   owner's catch-up states its issue's generation, and a sub-owner's stand-in holds the owner's
 *   issue at it, which the key names. It names an issue the daemon records, else it is refused.
 *   Every other issue stands at 1, as the label's world records it. The registration's generation
 *   is the launch's, 1, as that world's catch-up states its launch.
 * - `--label` is the run's label checkout: the `Legion-Daemon-Contract` header states the contract
 *   that label's plugin speaks, and `register_plan` runs its entry. Without it the header states
 *   this checkout's own.
 * - `--roles` is the file of the case's deployment roles, the JSON list of `{name, type,
 *   promptFile}` that an owner's launch request takes as `roles` (deployment-roles.ts
 *   LaunchRoles), which owner-cases-run.ts writes for a case of B3. `register_plan` sends them in
 *   each plan request. Without it a plan request names no role but Legion's.
 * - `--dispatch` is the run's Dispatch and the file of its bearer token, which `register_plan`
 *   reads the plan from, and each issue the stand-in records nothing of. With no token file it
 *   reads with no bearer: an owner-cases run's Dispatch is its case's replay stand-in (rebuild.ts),
 *   which takes none.
 * - `--dispatch-writes` names an owner-cases replay's write log. A successful `register_plan`
 *   records its complete-line count before returning, so the planning boundary does not depend
 *   on the next poll or the precision of timestamps from two processes.
 *
 * A command line it cannot serve exits 2, naming what is wrong: a file of it (the boot token file,
 * `--issues`, `--label`'s plugin manifest, `--roles`, `--dispatch`'s token file) that it cannot
 * read or decode among them, with the option and the file. `--agent-file` is read at each
 * `claims/register`, after the launch writes it, so it is answered 500 there, as above. Prints
 * `listening on http://127.0.0.1:<port>` once the socket is open (port 0: the kernel's pick).
 */
import { randomUUID } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { appendFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { controllerToken, isLegionRole, legionProjectToken, roleToken } from "@legion/contracts";
import { daemonContract } from "@legion/contracts/daemon-contract";
import {
  LEGION_PHASES,
  LegionActivityRequest,
  LegionControllerGrantRequest,
  LegionControllerNoticeRequest,
  LegionControllerNoticeResponse,
  LegionControllerRegisterResponse,
  LegionGateRegisterRequest,
  LegionGrantRequest,
  LegionHandoffCompleteRequest,
  LegionHealthResponse,
  LegionIssueStatusRequest,
  type LegionOwed,
  LegionOwedRequest,
  LegionOwedResponse,
  LegionPhaseBackwardRequest,
  LegionPlanRegisterRequest,
  LegionSignOffRequest,
  LegionStateResponse,
  LegionTaskStopRequest,
  LegionWaitRequest,
  LegionWaveReleaseRequest,
} from "@legion/contracts/legion-api";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { type ZodSafeParseResult, z } from "zod";
import pkg from "../../package.json";
import { DAEMON_MODULE, runDaemonPane } from "./daemon-pane";
import { type LaunchRole, LaunchRoles } from "./deployment-roles";
import { badRequestPath, goPathSegments } from "./go-request-path";
import { cutBlocks, DispatchDocument, DispatchVersion } from "./plan-version";
import { readReplayBoard, readReplayDocuments } from "./role-replay-dispatch";
import {
  LaunchAnswer,
  PlanAnswer,
  PlanRequest,
  positive,
  type StandinIssue,
  StandinIssues,
  type StandinLogLine,
} from "./scored-runs-contracts";

const GRANT_TTL_MS = 60_000;
const USAGE =
  "usage: bun daemon-standin.ts <port> <log file> <boot token file> <project> <issue> <role> <repository> <default branch> [<phase>] [--tree <root>] [--issues <file>] [--generation <n>] [--label <checkout>] [--roles <file>] [--dispatch <url> [<token file>]] [--agent-file <file>] [--dispatch-writes <file>]\n" +
  "   or: bun daemon-standin.ts <port> <log file> <boot token file> <project key> controller [--label <checkout>] [--notices <launch answer>]";

function refuse(message: string): never {
  console.error(message);
  process.exit(2);
}

// The command line: four common words, the claim, then its options.
const words = Bun.argv.slice(2);
const firstOption = words.findIndex((word) => word.startsWith("--"));
const positional = firstOption < 0 ? words : words.slice(0, firstOption);
const [portArg, logFile, bootTokenFile, project, ...claimArgs] = positional;
const controller = claimArgs.length === 1 && claimArgs[0] === "controller";
if (!controller && claimArgs.length !== 4 && claimArgs.length !== 5) refuse(USAGE);
const [issue = "", role = "", repository = "", defaultBranch = "", phaseArg] = controller
  ? []
  : claimArgs;
const options: {
  tree?: string;
  issues?: string;
  generation?: number;
  generationIssue?: string;
  agentFile?: string;
  notices?: string;
  label?: string;
  roles?: string;
  dispatchUrl?: string;
  dispatchTokenFile?: string;
  dispatchWrites?: string;
  replay?: string;
} = {};
const optionWords = firstOption < 0 ? [] : words.slice(firstOption);
const take = (option: string): string => {
  const value = optionWords.shift();
  if (value === undefined || value.startsWith("--")) refuse(`${option} needs a value; ${USAGE}`);
  return value;
};
while (optionWords.length > 0) {
  const option = optionWords.shift() ?? "";
  if (controller && !["--label", "--notices", "--replay"].includes(option))
    refuse(`${option} is no controller option; ${USAGE}`);
  if (!controller && option === "--notices")
    refuse(`--notices is a controller's option alone; ${USAGE}`);
  switch (option) {
    case "--tree":
      options.tree = take(option);
      break;
    case "--issues":
      options.issues = take(option);
      break;
    case "--generation": {
      const value = take(option);
      const generation = Number(value);
      if (!Number.isSafeInteger(generation) || generation < 1)
        refuse(`--generation ${value} is no positive whole number`);
      options.generation = generation;
      if (optionWords[0] !== undefined && !optionWords[0].startsWith("--"))
        options.generationIssue = take(option);
      break;
    }
    case "--label":
      options.label = take(option);
      break;
    case "--roles":
      options.roles = take(option);
      break;
    case "--agent-file":
      options.agentFile = take(option);
      break;
    case "--notices":
      options.notices = take(option);
      break;
    case "--replay":
      options.replay = take(option);
      break;
    case "--dispatch-writes":
      options.dispatchWrites = take(option);
      break;
    case "--dispatch":
      options.dispatchUrl = take(option);
      if (optionWords[0] !== undefined && !optionWords[0].startsWith("--"))
        options.dispatchTokenFile = take(option);
      break;
    default:
      refuse(`${option} is no option of the stand-in; ${USAGE}`);
  }
}
if (!controller && role !== "sub-owner" && !isLegionRole(role))
  refuse(`${role} is not a Legion role`);
if ((role === "sub-owner") !== (options.agentFile !== undefined))
  refuse("--agent-file is required for a sub-owner's claim and names no other role's");
if (phaseArg !== undefined && !LEGION_PHASES.some((phase) => phase === phaseArg)) {
  refuse(`${phaseArg} is not a phase of the daemon's (${LEGION_PHASES.join(", ")})`);
}

/** Encoded as the daemon encodes the claim's role token so the pane can claim it on Envoy. A
 * sub-owner's is read at each registration instead (subOwnerToken). */
const ROLE_TOKEN = controller
  ? controllerToken(legionProjectToken(project, "project key"))
  : options.agentFile === undefined
    ? roleToken(project, issue, role)
    : undefined;
/** The worker's registration secret: random, as the daemon's is, since the pane holds it and
 * scrubs it from every line it prints (`@legion/contracts/held-secrets`). */
const SESSION_SECRET = fixtureSecret("reg");
/** The root of the claim's tree. */
const TREE = options.tree ?? issue;
/** The generation the daemon records GENERATION_ISSUE at; every other issue stands at 1. */
const GENERATION = options.generation ?? 1;
/** The issue GENERATION is of: the one `--generation` names, else the claim's. */
const GENERATION_ISSUE = options.generationIssue ?? issue;

const startedAt = new Date().toISOString();
/** The phase the issue is in and the word of the handoff record it ends with, empty when none: the
 * phase the role works, or the one the ninth argument names, with no handoff record. */
const [PHASE = "", HANDOFF_WORD = ""] =
  controller || phaseArg !== undefined || role === "sub-owner"
    ? [phaseArg ?? (role === "sub-owner" ? "planning" : ""), ""]
    : runDaemonPane(DAEMON_MODULE, ["phase", role]).split("\n");

/** The token of a sub-owner's claim: the issue's token of the agent the label's launch named,
 * which FILE holds, or the 500 that names the file where it is missing, empty or holds no agent
 * name. */
function subOwnerToken(file: string): string | Response {
  let agent: string;
  try {
    agent = readFileSync(file, "utf8").trim();
  } catch (error) {
    return json(500, {
      error: `the sub-owner's agent file ${file} cannot be read: ${error instanceof Error ? error.message : String(error)}`,
    });
  }
  if (agent === "") return json(500, { error: `the sub-owner's agent file ${file} is empty` });
  try {
    return roleToken(project, issue, agent);
  } catch {
    return json(500, {
      error: `the sub-owner's agent file ${file} holds ${JSON.stringify(agent)}, which is no agent name`,
    });
  }
}

/** The label's plugin as far as the stand-in reads it: the contract its manifest states, which a
 *  manifest in a checkout leaves out from the daemon API contract cutover on. */
const LabelPlugin = z.object({
  legion: z.object({ daemonApiVersion: positive.optional() }).optional(),
});

/** The contract the `Legion-Daemon-Contract` header states: the label's plugin's, or this
 * checkout's own without `--label`. Each is `daemonContract` of that plugin's manifest from its
 * own directory: the manifest's `legion.daemonApiVersion` where it states one, else the frozen
 * list's greatest number plus the count of entry fixtures of the checkout that holds it. That is
 * the number the label's install writes into the plugin it packs. */
const DAEMON_CONTRACT = String(
  options.label === undefined ? daemonContract(pkg, import.meta.dir) : labelContract(options.label)
);

function labelContract(checkout: string): number {
  const plugin = path.join(checkout, "packages", "pi-legion");
  const file = path.join(plugin, "package.json");
  try {
    return daemonContract(LabelPlugin.parse(JSON.parse(readFileSync(file, "utf8"))), plugin);
  } catch (error) {
    refuse(`--label ${checkout}: its plugin states no contract (${file}): ${error}`);
  }
}

/** The label checkout whose entry answers `register_plan`. */
const LABEL = options.label;
/** The same role context the case gives its owner and sub-owner launches. */
const DEPLOYMENT_ROLES = options.roles === undefined ? undefined : deploymentRoles(options.roles);

function deploymentRoles(file: string): LaunchRole[] {
  try {
    return LaunchRoles.parse(JSON.parse(readFileSync(file, "utf8")));
  } catch (error) {
    refuse(`--roles ${file}: ${error}`);
  }
}

/** The run's Dispatch as the stand-in reads it: its root, and its bearer when it takes one. */
interface StandinDispatch {
  readonly url: string;
  readonly token: string | undefined;
}

/** The run's Dispatch, which `register_plan` reads the plan and each issue the stand-in records
 * nothing of from, and its bearer token, none without a token file. */
const DISPATCH =
  options.dispatchUrl === undefined
    ? undefined
    : dispatchOf(options.dispatchUrl, options.dispatchTokenFile);

function dispatchOf(url: string, tokenFile: string | undefined): StandinDispatch {
  if (!URL.canParse(url)) refuse(`--dispatch ${url} is no URL`);
  const at = url.replace(/\/+$/, "");
  if (tokenFile === undefined) return { url: at, token: undefined };
  let token: string;
  try {
    token = readFileSync(tokenFile, "utf8").trim();
  } catch (error) {
    refuse(`--dispatch: cannot read the token file ${tokenFile}: ${error}`);
  }
  if (token === "") refuse(`--dispatch: the token file ${tokenFile} is empty`);
  return { url: at, token };
}

/** The world's issues of `--issues`, none without it. */
const WORLD = options.issues === undefined ? [] : worldIssues(options.issues);

function worldIssues(file: string): StandinIssue[] {
  try {
    return StandinIssues.parse(JSON.parse(readFileSync(file, "utf8")));
  } catch (error) {
    refuse(`--issues ${file}: ${error}`);
  }
}

const claimInWorld = WORLD.find((each) => each.key === issue);
if (claimInWorld !== undefined && (claimInWorld.tree !== TREE || claimInWorld.phase !== PHASE)) {
  refuse(
    `--issues ${options.issues} gives the claim's issue ${issue} the tree ${claimInWorld.tree} and the phase ${claimInWorld.phase}, and the command line gives it the tree ${TREE} and the phase ${PHASE}`
  );
}

/** The issues the daemon records: the claim's, then each issue of the world in a phase. */
const RECORDED = controller
  ? []
  : [
      { key: issue, tree: TREE, phase: PHASE, status: claimInWorld?.status ?? "in_progress" },
      ...WORLD.flatMap((each) =>
        each.key === issue || each.phase === null ? [] : [{ ...each, phase: each.phase }]
      ),
    ];
if (
  options.generationIssue !== undefined &&
  !RECORDED.some((each) => each.key === GENERATION_ISSUE)
) {
  refuse(
    `--generation ${GENERATION} ${GENERATION_ISSUE}: this stand-in records nothing of ${GENERATION_ISSUE}, so no record of it states that generation`
  );
}

/** `GET /legion/v1/state`: the issues the daemon records, each admitted in its phase, in its tree,
 * on the repository and default branch the command line names; the claim's in PHASE (the phase
 * its role works, `rolePhases` through runDaemonPane, or the ninth argument's).
 * `capabilities` is the deployment's capability report, `strandedClaims` the claims nothing will
 * wake, `heldOutboxRows` the lifecycle rows held behind their issues' running ones, `consumers`
 * the lag of the daemon's durable consumers and `repositories` the repositories the live records
 * name, each of which the reader requires;
 * the rig has no deployment to report on, its one claim runs, it has no outbox and no NATS, so
 * the first four are the empty lists the daemon's MarshalJSON emits when there is none.
 * `wakesWaiting`, the wakes the pacing holds until their turn, is optional to the reader; the rig
 * carries it empty, as a daemon at this contract serves a caller in no pod holding no wake.
 * `settings` is the daemon's resolved legion.yaml with no credential in it, also required; the rig
 * has no file, so it carries the two keys the reader types at the daemon's defaults. */
const stateParse = LegionStateResponse.safeParse({
  daemon: { project, schemaVersion: 1, boots: 1, firstBootAt: startedAt, startedAt },
  admission: {
    cap: RECORDED.length,
    active: RECORDED.map((each) => each.key),
    waiting: [],
    trees: [...new Set(RECORDED.map((each) => each.tree))],
    blocked: [],
  },
  issues: Object.fromEntries(
    RECORDED.map((each) => [
      each.key,
      {
        key: each.key,
        generation: each.key === GENERATION_ISSUE ? GENERATION : 1,
        phase: each.phase,
        status: each.status,
        tree: each.tree,
        repo: repository,
        defaultBranch,
        workers: {},
      },
    ])
  ),
  pendingStatusWrites: [],
  heldOutboxRows: [],
  strandedClaims: [],
  wakesWaiting: [],
  capabilities: [],
  repositories: {
    live: controller ? [] : [{ repo: repository, apps: { implement: true, review: true } }],
    withoutWebhookApp: [],
    caches: [],
  },
  settings: { worker_boot_timeout_seconds: 120 },
  consumers: [],
});
if (!stateParse.success) {
  refuse(`the state document this command line makes is no state: ${stateParse.error.message}`);
}
const STATE = stateParse.data;

type ReplayRow = Record<string, unknown>;
const replayRow = (value: unknown): ReplayRow =>
  value !== null && typeof value === "object" ? (value as ReplayRow) : {};
const replay =
  options.replay === undefined
    ? undefined
    : (JSON.parse(readFileSync(options.replay, "utf8")) as ReplayRow);
const replayIssue = replayRow(replay?.fixtureIssue);
const replayRecords = new Map<string, ReplayRow>();
for (const each of [
  ...Object.values(STATE.issues),
  ...(Array.isArray(replay?.dispatchIssues) ? replay.dispatchIssues : []),
  replayIssue,
  ...(Array.isArray(replay?.records) ? replay.records : []),
]) {
  const item = replayRow(each);
  if (typeof item.key !== "string") continue;
  replayRecords.set(item.key, { ...replayRecords.get(item.key), ...item });
}
if (controller && typeof replayIssue.key === "string" && replay?.controllerPhase) {
  const record = replayRecords.get(replayIssue.key)!;
  Object.assign(record, {
    phase: replay.controllerPhase,
    tree: replayIssue.key,
    generation: 1,
    workers: {},
    ...(replay.architect ? { architect: replay.architect } : {}),
  });
}
if (replay && issue) {
  replayRecords.set(issue, {
    phase: PHASE,
    ...replayRecords.get(issue),
    ...replayRow(replay.issue),
    ...(replay.task ? { task: replay.task } : {}),
    ...(replay.productionCheck ? { productionCheck: replay.productionCheck } : {}),
  });
}
const REPLAY_ROUTES: Record<string, string> = {
  "/legion/v1/state": "read_state",
  "/legion/v1/claims/wait": "declare_wait",
  "/legion/v1/gates/register": "register_gate",
  "/legion/v1/plans/register": "register_plan",
  "/legion/v1/handoff/complete": "handoff_complete",
  "/legion/v1/phase/backward": "request_backward_move",
  "/legion/v1/phase/retry": "retry_or_escalate",
  "/legion/v1/signoff": "sign_off",
  "/legion/v1/waves/release": "release_children",
  "/legion/v1/issues/status": "set_status",
  "/legion/v1/reviews/submit": "submit_review",
  "/legion/v1/defects/report": "report_defect",
  "/legion/v1/agents/retry": "retry",
  "/legion/v1/agents/resume": "resume",
  "/legion/v1/agents/stop": "stop",
  "/legion/v1/claims/fresh-session": "fresh_session",
  "/legion/v1/issues/pod-update": "replace_pod",
  "/legion/v1/children/rerun": "rerun_child",
  "/legion/v1/roots/close": "close_root",
};
const usedRefusals = new Set<number>();
let replayWait: { id: string; waitingOn: string; wakeAt: string } | undefined;

function replayDispatchWorld() {
  const run = path.dirname(options.replay!);
  const world = JSON.parse(
    readFileSync(path.join(run, "dispatch-world.json"), "utf8")
  ) as Parameters<typeof readReplayBoard>[0] & Parameters<typeof readReplayDocuments>[0];
  return { run, world };
}

function replayDocumentLookup(method: string, route: string): Response | undefined {
  if (method !== "GET" || !options.replay) return undefined;
  const match = /^\/api\/v1\/issues\/([A-Z0-9-]+)(?:\/(artifacts))?$/.exec(route);
  if (!match) return undefined;
  const { run, world } = replayDispatchWorld();
  const row = readReplayBoard(world, run).find((item) => item.key === match[1]);
  if (!row) return failure(404, "ISSUE_NOT_FOUND", `${match[1]} is absent from the replay`);
  const artifacts = match[1] === world.issue?.key ? readReplayDocuments(world, run) : [];
  return json(
    200,
    match[2]
      ? artifacts
      : {
          ...row,
          spec_artifact_id: artifacts.find((item) => item.name === "spec.md")?.id,
        }
  );
}

function replayAnswer(op: string, key: string | undefined, body: unknown): Response | undefined {
  const args = replayRow(body);
  switch (op) {
    case "read_state":
      return json(200, {
        ...STATE,
        admission: replay?.admission ?? STATE.admission,
        issues: Object.fromEntries([...replayRecords].filter(([, row]) => row.phase)),
      });
    case "read_record": {
      const record = key === undefined ? undefined : replayRecords.get(key);
      return record?.phase
        ? json(200, {
            ...record,
            ...(key === issue
              ? { completionPhase: PHASE, completionRetroReport: PHASE === "retro" }
              : {}),
          })
        : failure(404, "RECORD_NOT_FOUND", `The daemon has no record for ${key}`);
    }
    case "declare_wait": {
      const parsed = LegionWaitRequest.safeParse(body);
      if (!parsed.success) return failure(400, "WAIT_INPUT", parsed.error.message);
      if (parsed.data.secret !== SESSION_SECRET) return forbidden("Invalid session secret");
      replayWait = {
        id: randomUUID(),
        waitingOn: parsed.data.waitingOn,
        wakeAt: parsed.data.wakeAt,
      };
      return json(200, { wait: replayWait });
    }
    case "set_status": {
      const parsed = LegionIssueStatusRequest.safeParse(body);
      if (!parsed.success) return failure(400, "STATUS_INPUT", parsed.error.message);
      const refused = resolveGrant(parsed.data.grantId);
      if (refused) return refused;
      const record = replayRecords.get(parsed.data.issue);
      if (!record)
        return failure(404, "ISSUE_NOT_FOUND", `${parsed.data.issue} is not on the replay board`);
      const { run, world } = replayDispatchWorld();
      const current = readReplayBoard(world, run).find((row) => row.key === parsed.data.issue);
      if (current?.last_seq !== undefined && current.last_seq !== parsed.data.expectedSequence) {
        return failure(409, "STALE_SEQUENCE", `Read ${parsed.data.issue} again before moving it.`);
      }
      record.status = parsed.data.status;
      if (record.phase === "done" && parsed.data.status === "todo") record.phase = "admitted";
      return json(200, { phase: record.phase });
    }
    default:
      break;
  }
  const scripted = Array.isArray(replay?.refusals) ? replay.refusals : [];
  for (const [index, raw] of scripted.entries()) {
    const refusal = replayRow(raw);
    const match = replayRow(refusal.match);
    if (
      usedRefusals.has(index) ||
      match.op !== op ||
      !Object.entries(replayRow(match.args)).every(([field, value]) => args[field] === value)
    )
      continue;
    if (typeof refusal.code !== "string" || typeof refusal.text !== "string") {
      return failure(500, "REPLAY_FIXTURE", `The refusal for ${op} has no code or text.`);
    }
    const invalid = typeof args.grantId === "string" ? resolveGrant(args.grantId) : undefined;
    if (invalid) return invalid;
    usedRefusals.add(index);
    return failure(409, refusal.code, refusal.text);
  }
  if (op === "register_plan") {
    const parsed = LegionPlanRegisterRequest.safeParse(body);
    if (!parsed.success) return failure(400, "PLAN_INPUT", parsed.error.message);
    const refused = resolveGrant(parsed.data.grantId);
    if (refused) return refused;
    const { run, world } = replayDispatchWorld();
    const doc = readReplayDocuments(world, run).find(
      (candidate) =>
        candidate.issue_key === parsed.data.issue &&
        candidate.id === parsed.data.artifactId &&
        candidate.slug === "plan-md"
    );
    if (!doc || doc.version !== parsed.data.version) {
      return failure(
        409,
        "PLAN_VERSION",
        "Read the replay's current plan document and name its version."
      );
    }
    return json(200, { plan: { version: doc.version } });
  }
  if (op === "handoff_complete") {
    const parsed = LegionHandoffCompleteRequest.safeParse(body);
    if (!parsed.success) return failure(400, "HANDOFF_INPUT", parsed.error.message);
    const refused = resolveGrant(parsed.data.grantId);
    if (refused) return refused;
    completed = true;
    return json(200, {});
  }
  return undefined;
}

/** `GET /healthz`: that this stand-in is serving, and the project its state names, which is the
 * one word the controller's boot check reads. The contract goes in the header beside it
 * (below), where the tool's `read_build` reads it. */
const HEALTH = LegionHealthResponse.parse({ status: "ok", project });

/** The local phase-to-role table for phases in which a phase worker is owed work.
 * A phase no phase worker works is in no row. */
const ROLE_FOR_PHASE: Readonly<Record<string, string>> = {
  planning: "planner",
  implementing: "implementer",
  testing: "tester",
  reviewing: "reviewer",
  retro: "implementer",
  merging: "merger",
};

/** Whether `handoff/complete` answered 200 for the claim. The real daemon moves the phase on a
 * completion, so a deployment's worker owes nothing after it; the stand-in moves no phase, and
 * keeps this instead. */
let completed = false;

/** `POST /legion/v1/claims/owed`'s answer for the one claim, as the daemon's `owedBy`
 * (`api/owed.go`) reads it from the record: owed exactly while the record holds the claim's issue
 * in the phase its role works, named as the daemon names that work, and until a completion of that
 * phase answered 200 (`completed`), which the real daemon would follow by moving the phase. A
 * phase worker's answer names the architect that owns the claim, the end of the daemon's owner
 * walk; no issue of the state holds an architect claim, so the walk ends at the tree root's
 * architect. An architect's answer names none. */
function owedAnswer(): LegionOwed {
  const phase = STATE.issues[issue]?.phase ?? "";
  const owes = !completed && ROLE_FOR_PHASE[phase] === role;
  return LegionOwedResponse.parse({
    owes,
    work: owes ? `the ${phase} phase of ${issue}` : "",
    ...(role === "architect" ? {} : { architect: roleToken(project, TREE, "architect") }),
    ...(replayWait === undefined ? {} : { wait: replayWait }),
  });
}

/** The response header the daemon states its own contract in
 * (`packages/daemon/internal/api/server.go`). */
const DAEMON_CONTRACT_HEADER = "Legion-Daemon-Contract";

/** The entry of the label's own code, under the label's checkout (C2). */
const ENTRY = path.join("packages", "pi-legion", "scripts", "skill-scenarios", "label-texts.sh");

let bootText: string;
try {
  bootText = await Bun.file(bootTokenFile).text();
} catch (error) {
  refuse(`boot token file ${bootTokenFile} cannot be read: ${error}`);
}
const expectedBootToken = bootText.trim();
if (expectedBootToken.length === 0) refuse(`boot token file ${bootTokenFile} is empty`);

const grants = new Map<string, { readonly expiresAt: number }>();

function json(status: number, body: unknown): Response {
  return Response.json(body, { status });
}

function forbidden(message: string): Response {
  return json(403, { error: message });
}

/** A workflow refusal in the daemon's `Failure` shape, `{code, error}` (`writeFailure`). */
function failure(status: number, code: string, message: string): Response {
  return json(status, { code, error: message });
}

function stringField(body: unknown, key: string): string | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const value = (body as Record<string, unknown>)[key];
  return typeof value === "string" ? value : undefined;
}

/** A body parsed with its route's schema, or the 400 that names the schema it is not. */
function parseBody<T>(
  schema: string,
  result: ZodSafeParseResult<T>
): { readonly data: T } | { readonly refusal: Response } {
  return result.success
    ? { data: result.data }
    : { refusal: json(400, { error: `the body is no ${schema}: ${result.error.message}` }) };
}

/** Mirrors the real daemon's rule: present and not yet expired, nothing else. Each route parses
 * its body with its own contract schema first, exactly as the daemon's route table does, and
 * hands the parsed id here. */
function resolveGrant(grantId: string): Response | undefined {
  const grant = grants.get(grantId);
  if (!grant || grant.expiresAt <= Date.now()) return forbidden("Invalid or expired grant");
  return undefined;
}

/** One read of the run's Dispatch with its bearer, if it has one, parsed with `schema`, or the 502
 * naming what Dispatch answered, whether Dispatch answered that it has no such thing (404), and
 * whether it answered a stored file's bytes, which the label's Dispatch client refuses unread
 * (`dispatch.ErrStoredFile`). */
async function dispatchRead<T>(
  dispatch: StandinDispatch,
  route: string,
  schema: z.ZodType<T>
): Promise<
  | { readonly data: T }
  | { readonly refusal: Response; readonly missing: boolean; readonly storedFile: boolean }
> {
  let answered: Response;
  try {
    answered = await fetch(`${dispatch.url}${route}`, {
      headers: {
        Accept: "application/json",
        ...(dispatch.token === undefined ? {} : { Authorization: `Bearer ${dispatch.token}` }),
      },
    });
  } catch (error) {
    return {
      refusal: failure(502, "DISPATCH_FAILED", `the read of GET ${route} failed: ${error}`),
      missing: false,
      storedFile: false,
    };
  }
  if (answered.ok && attachment(answered.headers)) {
    await answered.body?.cancel();
    return {
      refusal: failure(
        502,
        "DISPATCH_FAILED",
        `the run's Dispatch answered GET ${route} with ${answered.status} and a stored file's bytes (Content-Disposition: attachment), not its JSON`
      ),
      missing: false,
      storedFile: true,
    };
  }
  const text = await answered.text();
  let parsed: ZodSafeParseResult<T> | undefined;
  try {
    parsed = answered.ok ? schema.safeParse(JSON.parse(text)) : undefined;
  } catch {
    parsed = undefined;
  }
  if (parsed === undefined || !parsed.success) {
    return {
      refusal: failure(
        502,
        "DISPATCH_FAILED",
        `the run's Dispatch answered GET ${route} with ${answered.status} and a body the stand-in cannot read: ${text}`
      ),
      missing: answered.status === 404,
      storedFile: false,
    };
  }
  return { data: parsed.data };
}

/** Whether `headers` name the disposition type `attachment`, with or without parameters and in
 * any letter case, as the label's Dispatch client reads it (`attachment`). */
function attachment(headers: Headers): boolean {
  const [disposition = ""] = (headers.get("Content-Disposition") ?? "").split(";");
  return disposition.trim().toLowerCase() === "attachment";
}

/** An issue as the daemon's planOwner reads it from Dispatch (`dispatch.Issue`): its status, and
 *  its parent's key, none for an issue at the top of Dispatch's tree. */
const DispatchIssue = z.looseObject({
  status: z.string(),
  parent: z.string().nullable().optional(),
});
type DispatchIssue = z.infer<typeof DispatchIssue>;

/** Issue `key` as the daemon's planOwner reads it (cachedIssueReader), from the run's Dispatch, or
 * the daemon's refusal: 404 `ISSUE_NOT_FOUND` where Dispatch answers 404, and the read's 502
 * `DISPATCH_FAILED` for any other failure, where the daemon reads the project's listing before it
 * answers 502 (the stand-in reads no listing, which the replay would log as a read of the run's).
 * A replay answers a read it holds no record of `404 REBUILD_NOT_CAPTURED` (dispatchRead's
 * `missing`), and this answers that as Dispatch's "no such issue", as the document read beside it
 * does; the read stays in the run's `case/dispatch-reads.jsonl`, so a row's `uncaptured` names it
 * as the owner's reads are named. */
async function issueOf(dispatch: StandinDispatch, key: string): Promise<DispatchIssue | Response> {
  const read = await dispatchRead(
    dispatch,
    `/api/v1/issues/${encodeURIComponent(key)}`,
    DispatchIssue
  );
  if (!("refusal" in read)) return read.data;
  return read.missing
    ? failure(404, "ISSUE_NOT_FOUND", `${key} is not a Dispatch issue`)
    : read.refusal;
}

/**
 * The daemon's treeChain (`api/architect.go`) of `key`, an issue the stand-in records nothing of,
 * as Dispatch shows it (`issue`): undefined where its parent chain reaches the claim's tree, each
 * ancestor below the tree read from the run's Dispatch (`issueOf`, whose refusal it answers), else
 * 403 `ISSUE_OUTSIDE_TREE`. A chain that ends, or comes round on itself, before the tree ends
 * outside it; so does one that reaches an issue of another project than `key`'s (the part of a key
 * before its first `-`, in any letter case, claim.KeyOfProject), and that refusal says why, naming
 * the issue at the top of a tree of its own just below that issue.
 */
async function treeChain(
  dispatch: StandinDispatch,
  key: string,
  issue: DispatchIssue
): Promise<Response | undefined> {
  const project = key.split("-", 1)[0] ?? "";
  const below: string[] = [];
  let why = "";
  for (
    let parent = issue.parent ?? null;
    parent !== null && parent !== key && !below.includes(parent);
  ) {
    if ((parent.split("-", 1)[0] ?? "").toLowerCase() !== project.toLowerCase()) {
      const top = below.at(-1) ?? key;
      const under =
        below.length === 0
          ? `its parent ${parent} is of another project`
          : `it is under ${top}, whose parent ${parent} is of another project`;
      why = `: ${under}, so ${top} is at the top of a tree of its own, which the daemon of its own project, ${project}, runs once ${top} has the legion label and is todo`;
      break;
    }
    if (parent === TREE) return undefined;
    below.push(parent);
    const ancestor = await issueOf(dispatch, parent);
    if (ancestor instanceof Response) return ancestor;
    parent = ancestor.parent ?? null;
  }
  return failure(403, "ISSUE_OUTSIDE_TREE", `${key} is outside the architect tree ${TREE}${why}`);
}

/**
 * `register_plan`'s owner check, the daemon's planOwner (`api/plan.go`) once the grant is redeemed:
 * undefined where the claim gives `key` a plan, else the daemon's refusal. An issue the stand-in
 * records (RECORDED) is the claim's where it is in the claim's tree (record.ArchitectOfTree), and
 * is refused 403 `ISSUE_OUTSIDE_TREE` otherwise (notOwned). One it records nothing of is read from
 * the run's Dispatch at the call (`issueOf`): its parent chain must reach the claim's tree
 * (`treeChain`), and Dispatch must show it triage, backlog, icebox or todo, else 409
 * `ISSUE_ALREADY_RELEASED`; without `--dispatch` it is answered 500 `DISPATCH_UNAVAILABLE`.
 */
async function planOwner(key: string): Promise<Response | undefined> {
  const recorded = RECORDED.find((each) => each.key === key);
  if (recorded !== undefined) {
    return recorded.tree === TREE
      ? undefined
      : failure(403, "ISSUE_OUTSIDE_TREE", "issue is outside the architect tree");
  }
  if (DISPATCH === undefined) {
    return failure(500, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable");
  }
  const unrecorded = await issueOf(DISPATCH, key);
  if (unrecorded instanceof Response) return unrecorded;
  const outside = await treeChain(DISPATCH, key, unrecorded);
  if (outside !== undefined) return outside;
  if (["triage", "backlog", "icebox", "todo"].includes(unrecorded.status)) return undefined;
  return failure(
    409,
    "ISSUE_ALREADY_RELEASED",
    `${key} is ${unrecorded.status} in Dispatch and the daemon holds no record of it; register_plan takes a plan for an issue the daemon has not recorded only while it is triage, backlog, icebox or todo`
  );
}

/** `register_plan`'s answer: the version from the run's Dispatch, given to the label's own route
 * through the entry, once the document is the request's issue's (documentOfIssue's rule). */
async function planCheck(request: {
  readonly issue: string;
  readonly artifactId: string;
  readonly version: number;
}): Promise<Response> {
  if (LABEL === undefined || DISPATCH === undefined) {
    const missing = [
      LABEL === undefined ? "--label" : "",
      DISPATCH === undefined ? "--dispatch" : "",
    ]
      .filter((option) => option !== "")
      .join(" and ");
    return failure(
      500,
      "PLAN_CHECK_UNAVAILABLE",
      `this stand-in was started without ${missing}, so it has no label's register_plan to ask and no plan to give it; it answers no plan on its own`
    );
  }
  const artifactId = request.artifactId.toLowerCase();
  const documentRoute = `/api/v1/artifacts/${encodeURIComponent(artifactId)}`;
  const document = await dispatchRead(DISPATCH, documentRoute, DispatchDocument);
  const notOnIssue = failure(
    404,
    "ARTIFACT_NOT_ON_ISSUE",
    `${artifactId} is not a document of ${request.issue}`
  );
  if ("refusal" in document) return document.missing ? notOnIssue : document.refusal;
  if (document.data.issue_key !== request.issue) return notOnIssue;
  const latestVersion = document.data.approval.latest_version;
  // The label's route refuses a version above the latest before it reads any block, so none is
  // read for one.
  let blocks: PlanRequest["blocks"] = [];
  if (request.version <= latestVersion) {
    const route = `${documentRoute}/versions/${request.version}?blocks=true`;
    const version = await dispatchRead(DISPATCH, route, DispatchVersion);
    if ("refusal" in version && version.storedFile) {
      return failure(
        409,
        "PLAN_VERSION_STORED_FILE",
        `Dispatch serves version ${request.version} of ${artifactId} as a stored file's bytes, not as Markdown, so Legion cannot read a plan from it. Nothing was recorded; give register_plan a version of the plan written as Markdown`
      );
    }
    if ("refusal" in version) return version.refusal;
    const cut = cutBlocks(version.data, request.version);
    if ("error" in cut) {
      return failure(
        502,
        "PLAN_UNREADABLE",
        `version ${request.version} of ${artifactId} on the run's Dispatch: ${cut.error}`
      );
    }
    blocks = cut.blocks;
  }
  return runEntry(
    LABEL,
    PlanRequest.parse({
      artifactId,
      version: request.version,
      latestVersion,
      blocks,
      ...(DEPLOYMENT_ROLES === undefined ? {} : { roles: DEPLOYMENT_ROLES }),
    })
  );
}

/** The entry's answer to one plan request: its status and its body, or the 500 naming its exit and
 * one line of its stderr, the first that names the plan request's field `roles` as unknown, where a
 * line does (a label whose plan-check takes no deployment roles, which a later line of the test's
 * output would hide), else its last line. Its output goes to this process's stderr, the rig's log
 * of it. */
async function runEntry(label: string, request: PlanRequest): Promise<Response> {
  const scratch = mkdtempSync(path.join(os.tmpdir(), "daemon-standin-plan-"));
  try {
    const requestFile = path.join(scratch, "request.json");
    const answerFile = path.join(scratch, "answer.json");
    writeFileSync(requestFile, JSON.stringify(request));
    const entry = Bun.spawn(
      ["bash", path.join(label, ENTRY), "plan-check", requestFile, answerFile],
      { cwd: label, stdin: "ignore", stdout: 2, stderr: "pipe" }
    );
    const [exit, stderr] = await Promise.all([entry.exited, new Response(entry.stderr).text()]);
    process.stderr.write(stderr);
    if (exit !== 0) {
      const last =
        stderr.split("\n").find((line) => line.includes('unknown field "roles"')) ||
        stderr.trimEnd().split("\n").at(-1)?.trim() ||
        "nothing on stderr";
      const reason = `label-texts.sh plan-check exited ${exit}: ${last}`;
      console.error(`daemon-standin: register_plan answered 500: ${reason}`);
      return failure(500, "PLAN_CHECK_FAILED", reason);
    }
    let answer: PlanAnswer;
    try {
      answer = PlanAnswer.parse(JSON.parse(readFileSync(answerFile, "utf8")));
    } catch (error) {
      const reason = `label-texts.sh plan-check exited 0 and left no plan answer: ${error}`;
      console.error(`daemon-standin: register_plan answered 500: ${reason}`);
      return failure(500, "PLAN_CHECK_FAILED", reason);
    }
    // A status below 200 is no answer the Fetch standard's `Response` takes; Bun sends it anyway
    // (a 101 reaches the client as an upgrade), so it is refused here, as is a body on a status
    // that has none.
    if (answer.status < 200 || (answer.body !== "" && BODILESS_STATUSES.has(answer.status))) {
      const reason = `the label's register_plan answered status ${answer.status} with a body of ${answer.body.length} characters, which no response carries`;
      console.error(`daemon-standin: register_plan answered 500: ${reason}`);
      return failure(500, "PLAN_CHECK_FAILED", reason);
    }
    return new Response(answer.body === "" ? null : answer.body, {
      status: answer.status,
      headers: { "Content-Type": "application/json" },
    });
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

/** The statuses whose response has no body (the Fetch standard's null body statuses that a
 *  response can be made with). */
const BODILESS_STATUSES: ReadonlySet<number> = new Set([204, 205, 304]);

/** What one request is answered, and what its log line keeps beside the request's own fields: the
 * grant a grant request minted, and `body`. */
interface Answer {
  readonly response: Response;
  readonly mintedGrantId?: string;
  readonly logged?: Record<string, unknown>;
}

/** The owner's routes the stand-in answers `{}`, each body parsed with its route's schema;
 * undefined for any other route. */
function ownerBody(
  route: string,
  body: unknown
):
  | { readonly data: { readonly grantId: string } & Record<string, unknown> }
  | { readonly refusal: Response }
  | undefined {
  switch (route) {
    case "/legion/v1/signoff":
      return parseBody("LegionSignOffRequest", LegionSignOffRequest.safeParse(body));
    case "/legion/v1/phase/backward":
      return parseBody("LegionPhaseBackwardRequest", LegionPhaseBackwardRequest.safeParse(body));
    case "/legion/v1/tasks/stop":
      return parseBody("LegionTaskStopRequest", LegionTaskStopRequest.safeParse(body));
    case "/legion/v1/waves/release":
      return parseBody("LegionWaveReleaseRequest", LegionWaveReleaseRequest.safeParse(body));
    case "/legion/v1/gates/register":
      return parseBody("LegionGateRegisterRequest", LegionGateRegisterRequest.safeParse(body));
    default:
      return undefined;
  }
}

async function handle(route: string, body: unknown): Promise<Answer> {
  switch (route) {
    case "/legion/v1/claims/register": {
      if (stringField(body, "bootToken") !== expectedBootToken) {
        return { response: forbidden("Invalid boot token") };
      }
      if (controller) {
        return {
          response: json(
            200,
            LegionControllerRegisterResponse.parse({
              claimToken: ROLE_TOKEN,
              role: "controller",
              generation: 1,
              secret: SESSION_SECRET,
            })
          ),
        };
      }
      const claimToken =
        options.agentFile === undefined ? ROLE_TOKEN : subOwnerToken(options.agentFile);
      if (claimToken instanceof Response) return { response: claimToken };
      return {
        response: json(200, {
          claimToken,
          tree: TREE,
          issue,
          role,
          generation: 1,
          secret: SESSION_SECRET,
          promptAgents: [],
        }),
      };
    }
    case "/legion/v1/claims/ready": {
      if (stringField(body, "secret") !== SESSION_SECRET) {
        return { response: forbidden("Invalid session secret") };
      }
      return { response: new Response(null, { status: 204 }) };
    }
    case "/legion/v1/grants": {
      const parsed = controller
        ? parseBody("LegionControllerGrantRequest", LegionControllerGrantRequest.safeParse(body))
        : parseBody("LegionGrantRequest", LegionGrantRequest.safeParse(body));
      if ("refusal" in parsed) return { response: parsed.refusal };
      if (parsed.data.secret !== SESSION_SECRET) {
        return { response: forbidden("Invalid session secret") };
      }
      const grantId = randomUUID();
      const expiresAt = Date.now() + GRANT_TTL_MS;
      // Every route that redeems a grant takes it: a tree's POST routes, and a controller's
      // read-back of its notices.
      grants.set(grantId, { expiresAt });
      return {
        response: json(200, { grantId, expiresAt: new Date(expiresAt).toISOString() }),
        mintedGrantId: grantId,
      };
    }
    default:
      if (controller && route === "/legion/v1/controller/notice") {
        return { response: await controllerNotice(body) };
      }
      return controller ? noPostRoute(route) : handleTreePost(route, body);
  }
}

function noPostRoute(route: string): Answer {
  return { response: json(404, { error: `no route for ${route}` }) };
}

/** The greatest number an outbox key names: Go's math.MaxInt64, the bound of the int64 the daemon
 *  parses the row's id and its created_at into. */
const OUTBOX_NUMBER_MOST = 9_223_372_036_854_775_807n;

/**
 * The row an outbox key names as the daemon reads one (record.ParseOutboxKey): `legion-outbox:`,
 * the row's id, and after it `:` and the row's created_at in microseconds since the epoch, or no
 * time at all, the form of a release before; each number a positive int64 written as
 * `strconv.FormatInt` writes it, with no sign and no leading zero. A number past the int64 range is
 * no key, as the daemon's parse of it fails.
 */
function outboxKeyRow(key: string): { id: bigint; timed: boolean } | undefined {
  const parts = /^legion-outbox:([1-9][0-9]*)(?::([1-9][0-9]*))?$/.exec(key);
  if (parts?.[1] === undefined) return undefined;
  const id = BigInt(parts[1]);
  if (id > OUTBOX_NUMBER_MOST) return undefined;
  if (parts[2] !== undefined && BigInt(parts[2]) > OUTBOX_NUMBER_MOST) return undefined;
  return { id, timed: parts[2] !== undefined };
}

/**
 * `POST /legion/v1/controller/notice`, in the daemon's order (`api/controller_notice.go`): the body
 * (a 400 naming its schema), an outbox key (`400 INVALID_KEY`), a live grant (the 403 every grant
 * route gives), then the notice the label's launch published under the key, read from `--notices`
 * now, `{issue, notice}`, or `404 NOTICE_NOT_FOUND`. A key that names the row's created_at reads
 * the notice published under that very key; one of a release before, the row's id alone, reads the
 * notice of that row whatever its key (store.PublishedControllerNotice). A launch answer that
 * cannot be read is the daemon's failed read of its store, `500 NOTICE_READ_FAILED`.
 */
async function controllerNotice(body: unknown): Promise<Response> {
  const parsed = parseBody(
    "LegionControllerNoticeRequest",
    LegionControllerNoticeRequest.safeParse(body)
  );
  if ("refusal" in parsed) return parsed.refusal;
  const { grantId, key } = parsed.data;
  const asked = outboxKeyRow(key);
  if (asked === undefined) {
    return failure(
      400,
      "INVALID_KEY",
      "key must be an outbox key, legion-outbox:<id>:<created_at>"
    );
  }
  const refused = resolveGrant(grantId);
  if (refused) return refused;
  let published: LaunchAnswer["published"] = [];
  if (options.notices !== undefined) {
    try {
      published = LaunchAnswer.parse(JSON.parse(await Bun.file(options.notices).text())).published;
    } catch (error) {
      return failure(
        500,
        "NOTICE_READ_FAILED",
        `the launch answer --notices names, ${options.notices}, cannot be read: ${error}`
      );
    }
  }
  const kept = published.find((each) =>
    asked.timed ? each.key === key : outboxKeyRow(each.key)?.id === asked.id
  );
  if (kept?.issue === undefined || kept.notice === undefined) {
    return failure(
      404,
      "NOTICE_NOT_FOUND",
      `this daemon published no notice to its project's controller under ${key}, or no longer keeps it`
    );
  }
  return json(
    200,
    LegionControllerNoticeResponse.parse({ issue: kept.issue, notice: kept.notice })
  );
}

async function handleTreePost(route: string, body: unknown): Promise<Answer> {
  switch (route) {
    case "/legion/v1/claims/activity": {
      const parsed = parseBody("LegionActivityRequest", LegionActivityRequest.safeParse(body));
      if ("refusal" in parsed) return { response: parsed.refusal };
      const logged = parsed.data.activity;
      if (parsed.data.secret !== SESSION_SECRET) {
        return { response: forbidden("Invalid session secret"), logged };
      }
      return { response: new Response(null, { status: 204 }), logged };
    }
    case "/legion/v1/claims/owed": {
      const parsed = parseBody("LegionOwedRequest", LegionOwedRequest.safeParse(body));
      if ("refusal" in parsed) return { response: parsed.refusal };
      if (parsed.data.secret !== SESSION_SECRET) {
        return { response: forbidden("Invalid session secret") };
      }
      return { response: json(200, owedAnswer()) };
    }
    case "/legion/v1/handoff/complete": {
      const parsed = parseBody(
        "LegionHandoffCompleteRequest",
        LegionHandoffCompleteRequest.safeParse(body)
      );
      if ("refusal" in parsed) return { response: parsed.refusal };
      const refused = resolveGrant(parsed.data.grantId);
      if (refused) return { response: refused };
      if (parsed.data.failedTasks !== undefined && PHASE !== "testing" && PHASE !== "reviewing") {
        return {
          response: failure(
            409,
            "FAILED_TASKS_UNEXPECTED",
            "this step attests no implementation inputs; nothing was recorded"
          ),
        };
      }
      const { report } = parsed.data;
      if (HANDOFF_WORD !== "" && report === undefined) {
        return {
          response: failure(
            400,
            "HANDOFF_REPORT_REQUIRED",
            `phase ${PHASE} of ${issue} ends with its ${HANDOFF_WORD} handoff recorded on the Dispatch issue, and this completion carries no report: complete again with \`report\`, the text of your ${HANDOFF_WORD} handoff as one JSON object; this completion changed nothing`
          ),
        };
      }
      if (HANDOFF_WORD === "" && report !== undefined) {
        return {
          response: failure(
            400,
            "HANDOFF_REPORT_UNEXPECTED",
            `phase ${PHASE} of ${issue} ends with no handoff record, and this completion carries a report: complete without \`report\`; this completion changed nothing`
          ),
        };
      }
      completed = true;
      return { response: json(200, {}) };
    }
    case "/legion/v1/plans/register": {
      const parsed = parseBody(
        "LegionPlanRegisterRequest",
        LegionPlanRegisterRequest.safeParse(body)
      );
      if ("refusal" in parsed) return { response: parsed.refusal };
      // The route's order: the grant, the issue's owner (planOwner), then the document's issue.
      const refused = resolveGrant(parsed.data.grantId) ?? (await planOwner(parsed.data.issue));
      return { response: refused ?? (await planCheck(parsed.data)), logged: parsed.data };
    }
    default: {
      const owner = ownerBody(route, body);
      if (owner === undefined) return noPostRoute(route);
      if ("refusal" in owner) return { response: owner.refusal };
      return { response: resolveGrant(owner.data.grantId) ?? json(200, {}), logged: owner.data };
    }
  }
}

/** The key matched by GET /legion/v1/issues/<key>/record, with segment boundaries kept even
 *  where a key contains an escaped slash (goPathSegments). */
function recordKey(segments: readonly string[]): string | undefined {
  const [legion, version, issues, key, operation, ...rest] = segments;
  return legion === "legion" &&
    version === "v1" &&
    issues === "issues" &&
    key !== undefined &&
    key !== "" &&
    operation === "record" &&
    rest.length === 0
    ? key
    : undefined;
}

/** The answer to one request: net/http's 400 for a path it cannot unescape, then the POST routes
 * `handle` serves, then the three GET routes and the 404 for other requests. `claim` is the claim
 * token the request's query names (`?claim=`), null for none: the record of the claim's own issue
 * read for the claim's own token carries the completion metadata the daemon serves it,
 * `completionPhase` (PHASE, the phase the claim's role works there, or, for the architect, the
 * phase its issue stands in) and `completionRetroReport` false, since the stand-in runs no retro of
 * no phase. Any other read carries neither, as the daemon's does. */
async function answer(
  method: string,
  route: string,
  body: unknown,
  claim: string | null
): Promise<Answer> {
  const segments = goPathSegments(route);
  if (segments === undefined) return { response: badRequestPath() };
  if (method === "POST") return handle(route, body);
  if (method === "GET") {
    if (route === "/healthz") {
      return {
        response: Response.json(HEALTH, {
          headers: { [DAEMON_CONTRACT_HEADER]: DAEMON_CONTRACT },
        }),
      };
    }
    if (route === "/legion/v1/state") return { response: json(200, STATE) };
    const key = recordKey(segments);
    if (!controller && key !== undefined) {
      const held = Object.hasOwn(STATE.issues, key) ? STATE.issues[key] : undefined;
      const completion =
        key === issue && claim === ROLE_TOKEN && PHASE !== ""
          ? { completionPhase: PHASE, completionRetroReport: false }
          : {};
      return {
        response:
          held === undefined
            ? json(404, {
                code: "RECORD_NOT_FOUND",
                error: `The daemon has no record for ${key}`,
              })
            : json(200, { ...held, ...completion }),
      };
    }
  }
  return { response: json(404, { error: `no route for ${method} ${route}` }) };
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: Number(portArg),
  // register_plan waits on the label's entry, which runs a test binary, for longer than Bun's
  // default of ten idle seconds.
  idleTimeout: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const route = url.pathname;
    const documentLookup = replayDocumentLookup(request.method, route);
    if (documentLookup) return documentLookup;
    let body: unknown;
    if (request.method === "POST") {
      try {
        body = await request.json();
      } catch {
        body = undefined;
      }
    }
    const record = recordKey(goPathSegments(route) ?? []);
    const op = record !== undefined ? "read_record" : REPLAY_ROUTES[route];
    const replayResponse =
      replay !== undefined && op !== undefined ? replayAnswer(op, record, body) : undefined;
    const { response, mintedGrantId, logged } =
      replayResponse === undefined
        ? await answer(request.method, route, body, url.searchParams.get("claim"))
        : { response: replayResponse, mintedGrantId: undefined, logged: undefined };
    if (replay !== undefined && op !== undefined) {
      const {
        grantId: _grant,
        secret: _secret,
        claimToken: _claim,
        sessionId: _session,
        ...args
      } = replayRow(body);
      const result = replayRow(await response.clone().json());
      await appendFile(
        path.join(path.dirname(options.replay!), "daemon-actions.jsonl"),
        `${JSON.stringify({
          kind: "daemon",
          op,
          at: new Date().toISOString(),
          args: {
            ...args,
            ...(record ? { issue: record } : {}),
            ...(args.expectedSequence === undefined ? {} : { sequence: args.expectedSequence }),
            ...(args.waitingOn === undefined ? {} : { waiting_on: args.waitingOn }),
            ...(args.wakeAt === undefined ? {} : { wake_at: args.wakeAt }),
          },
          answer: { code: response.ok ? null : (result.code ?? response.status), body: result },
        })}\n`
      );
    }
    const grantId = stringField(body, "grantId");
    const sessionId = stringField(body, "sessionId");
    const report = stringField(body, "report");
    const line: StandinLogLine = {
      at: new Date().toISOString(),
      path: route,
      status: response.status,
      ...(grantId === undefined ? {} : { grantId }),
      ...(sessionId === undefined ? {} : { sessionId }),
      ...(mintedGrantId === undefined ? {} : { mintedGrantId }),
      ...(report === undefined || route !== "/legion/v1/handoff/complete" ? {} : { report }),
      ...(logged === undefined ? {} : { body: logged }),
      ...(route === "/legion/v1/plans/register" &&
      response.status >= 200 &&
      response.status < 300 &&
      options.dispatchWrites !== undefined
        ? {
            dispatchWrites: readFileSync(options.dispatchWrites, "utf8").split("\n").length - 1,
          }
        : {}),
    };
    await appendFile(logFile, `${JSON.stringify(line)}\n`);
    return response;
  },
});

console.log(`listening on http://127.0.0.1:${server.port}`);

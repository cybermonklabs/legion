#!/usr/bin/env bun
import { randomUUID } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { appendFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import {
  controllerToken,
  DISPATCH_KEY_PATTERN,
  isLegionRole,
  legionProjectToken,
  roleToken,
} from "@legion/contracts";
import { daemonContract } from "@legion/contracts/daemon-contract";
import {
  COMMIT_ID_PATTERN,
  COMMIT_ID_RULE_WORDS,
} from "@legion/contracts/dispatch-tools-constants";
import { goBlankPattern } from "@legion/contracts/go-blank";
import {
  LEGION_PHASES,
  LegionActivityRequest,
  LegionControllerGrantRequest,
  LegionControllerNoticeRequest,
  LegionControllerNoticeResponse,
  LegionControllerRegisterResponse,
  LegionDefectReportRequest,
  LegionDefectReportResponse,
  LegionGateRegisterRequest,
  LegionGrantRequest,
  LegionHandoffCompleteRequest,
  LegionHealthResponse,
  type LegionOwed,
  LegionOwedRequest,
  LegionOwedResponse,
  LegionPhaseBackwardRequest,
  LegionPlanRegisterRequest,
  LegionReviewSubmitRequest,
  LegionReviewSubmitResponse,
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
import { badRequestPath, goPathSegments } from "./go-request-path";
import { cutBlocks, DispatchDocument, DispatchVersion } from "./plan-version";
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
  "usage: bun daemon-standin.ts <port> <log file> <boot token file> <project> <issue> <role> <repository> <default branch> [<phase>] [--tree <root>] [--issues <file>] [--generation <n>] [--label <checkout>] [--roles <directory>] [--dispatch <url> [<token file>]] [--agent-file <file>] [--dispatch-writes <file>] [--pull-request <number> <head>]\n" +
  "   or: bun daemon-standin.ts <port> <log file> <boot token file> <project key> controller [--label <checkout>] [--notices <launch answer>]";

function refuse(message: string): never {
  console.error(message);
  process.exit(2);
}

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
  pullRequest?: { readonly number: number; readonly head: string };
} = {};
const optionWords = firstOption < 0 ? [] : words.slice(firstOption);
const take = (option: string): string => {
  const value = optionWords.shift();
  if (value === undefined || value.startsWith("--")) refuse(`${option} needs a value; ${USAGE}`);
  return value;
};
while (optionWords.length > 0) {
  const option = optionWords.shift() ?? "";
  if (controller && option !== "--label" && option !== "--notices")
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
    case "--dispatch-writes":
      options.dispatchWrites = take(option);
      break;
    case "--pull-request": {
      const number = take(option);
      const head = take(option);
      const parsed = Number(number);
      if (!Number.isSafeInteger(parsed) || parsed < 1)
        refuse(`--pull-request ${number}: a pull request's number is a positive whole number`);
      if (!/^[0-9a-f]{40}$/.test(head))
        refuse(
          `--pull-request ${number} ${head}: the head is the full commit, 40 lowercase hex characters, that the daemon takes a review at`
        );
      options.pullRequest = { number: parsed, head };
      break;
    }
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

const ROLE_TOKEN = controller
  ? controllerToken(legionProjectToken(project, "project key"))
  : options.agentFile === undefined
    ? roleToken(project, issue, role)
    : undefined;
const SESSION_SECRET = fixtureSecret("reg");
const TREE = options.tree ?? issue;
const GENERATION = options.generation ?? 1;
const GENERATION_ISSUE = options.generationIssue ?? issue;

const startedAt = new Date().toISOString();
const [PHASE = "", HANDOFF_WORD = ""] =
  controller || phaseArg !== undefined || role === "sub-owner"
    ? [phaseArg ?? (role === "sub-owner" ? "planning" : ""), ""]
    : runDaemonPane(DAEMON_MODULE, ["phase", role]).split("\n");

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

const LabelPlugin = z.object({
  legion: z.object({ daemonApiVersion: positive.optional() }).optional(),
});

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

const LABEL = options.label;
const ROLES_DIR = options.roles;
if (ROLES_DIR !== undefined && !path.isAbsolute(ROLES_DIR))
  refuse(
    `--roles ${ROLES_DIR}: the directory of the case's role files is named by an absolute path`
  );

interface StandinDispatch {
  readonly url: string;
  readonly token: string | undefined;
}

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

const RECORDED = controller
  ? []
  : [
      { key: issue, tree: TREE, phase: PHASE, status: claimInWorld?.status ?? "in_progress" },
      ...WORLD.flatMap((each) =>
        each.key === issue || each.phase === null ? [] : [{ ...each, phase: each.phase }]
      ),
    ].map((each) => ({ ...each, generation: each.key === GENERATION_ISSUE ? GENERATION : 1 }));
if (
  options.generationIssue !== undefined &&
  !RECORDED.some((each) => each.key === GENERATION_ISSUE)
) {
  refuse(
    `--generation ${GENERATION} ${GENERATION_ISSUE}: this stand-in records nothing of ${GENERATION_ISSUE}, so no record of it states that generation`
  );
}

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
        generation: each.generation,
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

const HEALTH = LegionHealthResponse.parse({ status: "ok", project });

const ROLE_FOR_PHASE: Readonly<Record<string, string>> = {
  planning: "planner",
  implementing: "implementer",
  testing: "tester",
  reviewing: "reviewer",
  retro: "implementer",
  merging: "merger",
};

let completed = false;
let registeredSession: string | undefined;
let registeredClaim: string | undefined;

function owedAnswer(): LegionOwed {
  const phase = STATE.issues[issue]?.phase ?? "";
  const owes = !completed && ROLE_FOR_PHASE[phase] === role;
  return LegionOwedResponse.parse({
    owes,
    work: owes ? `the ${phase} phase of ${issue}` : "",
    ...(role === "architect" ? {} : { architect: roleToken(project, TREE, "architect") }),
  });
}

const DAEMON_CONTRACT_HEADER = "Legion-Daemon-Contract";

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

function failure(status: number, code: string, message: string): Response {
  return json(status, { code, error: message });
}

function stringField(body: unknown, key: string): string | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const value = (body as Record<string, unknown>)[key];
  return typeof value === "string" ? value : undefined;
}

function parseBody<T>(
  schema: string,
  result: ZodSafeParseResult<T>
): { readonly data: T } | { readonly refusal: Response } {
  return result.success
    ? { data: result.data }
    : { refusal: json(400, { error: `the body is no ${schema}: ${result.error.message}` }) };
}

function resolveGrant(grantId: string): Response | undefined {
  const grant = grants.get(grantId);
  if (!grant || grant.expiresAt <= Date.now()) return forbidden("Invalid or expired grant");
  return undefined;
}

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

function attachment(headers: Headers): boolean {
  const [disposition = ""] = (headers.get("Content-Disposition") ?? "").split(";");
  return disposition.trim().toLowerCase() === "attachment";
}

const DispatchIssue = z.looseObject({
  status: z.string(),
  parent: z.string().nullable().optional(),
});
type DispatchIssue = z.infer<typeof DispatchIssue>;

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
      ...(ROLES_DIR === undefined ? {} : { rolesDir: ROLES_DIR }),
    })
  );
}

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
        stderr.split("\n").find((line) => line.includes('unknown field "rolesDir"')) ||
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

const BODILESS_STATUSES: ReadonlySet<number> = new Set([204, 205, 304]);

interface Answer {
  readonly response: Response;
  readonly mintedGrantId?: string;
  readonly logged?: Record<string, unknown>;
}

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
      registeredSession = stringField(body, "sessionId");
      registeredClaim = claimToken;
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

const OUTBOX_NUMBER_MOST = 9_223_372_036_854_775_807n;

function outboxKeyRow(key: string): { id: bigint; timed: boolean } | undefined {
  const parts = /^legion-outbox:([1-9][0-9]*)(?::([1-9][0-9]*))?$/.exec(key);
  if (parts?.[1] === undefined) return undefined;
  const id = BigInt(parts[1]);
  if (id > OUTBOX_NUMBER_MOST) return undefined;
  if (parts[2] !== undefined && BigInt(parts[2]) > OUTBOX_NUMBER_MOST) return undefined;
  return { id, timed: parts[2] !== undefined };
}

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

function completion(request: z.infer<typeof LegionHandoffCompleteRequest>): Response {
  const refused = resolveGrant(request.grantId);
  if (refused) return refused;
  if (request.failedTasks !== undefined && PHASE !== "testing" && PHASE !== "reviewing") {
    return failure(
      409,
      "FAILED_TASKS_UNEXPECTED",
      "this step attests no implementation inputs; nothing was recorded"
    );
  }
  const { report } = request;
  if (HANDOFF_WORD !== "" && report === undefined) {
    return failure(
      400,
      "HANDOFF_REPORT_REQUIRED",
      `phase ${PHASE} of ${issue} ends with its ${HANDOFF_WORD} handoff recorded on the Dispatch issue, and this completion carries no report: complete again with \`report\`, the text of your ${HANDOFF_WORD} handoff as one JSON object; this completion changed nothing`
    );
  }
  if (HANDOFF_WORD === "" && report !== undefined) {
    return failure(
      400,
      "HANDOFF_REPORT_UNEXPECTED",
      `phase ${PHASE} of ${issue} ends with no handoff record, and this completion carries a report: complete without \`report\`; this completion changed nothing`
    );
  }
  completed = true;
  return json(200, {});
}

const reviews = new Map<string, number>();

function submittedReview(request: z.infer<typeof LegionReviewSubmitRequest>): Response {
  const refused = resolveGrant(request.grantId);
  if (refused) return refused;
  if (role !== "reviewer") {
    return failure(
      403,
      "REVIEW_ROLE_FORBIDDEN",
      `the ${role} of ${issue} submits no review through the daemon: only the reviewer and a role whose step is of the type review do; nothing was posted`
    );
  }
  const own = options.pullRequest;
  const named = request.pullRequest;
  if (
    named !== undefined &&
    (own === undefined ||
      named.repo.toLowerCase() !== repository.toLowerCase() ||
      named.number !== own.number)
  ) {
    return failure(
      409,
      "REVIEW_PULL_REQUEST_NOT_ASSIGNED",
      `${named.repo}#${named.number} is neither the pull request of this claim's task of ${issue}, an open pull request the issue links that the task works, nor the pull request a review assignment of the issue records; nothing was posted`
    );
  }
  if (own === undefined) {
    return failure(
      409,
      "REVIEW_NO_PULL_REQUEST",
      `the record holds no pull request of this claim's task of ${issue}; nothing was posted`
    );
  }
  if (request.head !== undefined && request.head !== own.head) {
    return failure(
      409,
      "REVIEW_HEAD_MOVED",
      `the pull request head moved from ${request.head}, which you read, to ${own.head}; nothing was posted or recorded.`
    );
  }
  // The daemon answers a submission it already took, sent again, with the review it posted then.
  const key = JSON.stringify([request.event, request.body, request.comments ?? null]);
  const reviewId = reviews.get(key) ?? reviews.size + 1;
  reviews.set(key, reviewId);
  return json(200, LegionReviewSubmitResponse.parse({ reviewId, head: own.head }));
}

const OPEN_DEFECTS_MOST = 20;
const BLOCK_ID_MOST_BYTES = 256;
const defects: { readonly id: number; readonly issue: string; readonly text: string }[] = [];

function reportedDefect(request: z.infer<typeof LegionDefectReportRequest>): Response {
  if (!DISPATCH_KEY_PATTERN.test(request.issue)) {
    return failure(400, "INVALID_ISSUE", "issue is not an issue key");
  }
  if (goBlankPattern.test(request.defect)) {
    return failure(
      400,
      "DEFECT_TEXT_REQUIRED",
      "defect is required: say what is wrong in the change, with its evidence; nothing was recorded"
    );
  }
  if (!COMMIT_ID_PATTERN.test(request.head)) {
    return failure(
      400,
      "DEFECT_HEAD_REQUIRED",
      `head is required: the whole commit id of the pull request's head where you saw the defect, ${COMMIT_ID_RULE_WORDS}; nothing was recorded`
    );
  }
  const check = request.check ?? "";
  const checkBytes = Buffer.byteLength(check, "utf8");
  const checkFault =
    checkBytes > BLOCK_ID_MOST_BYTES
      ? `check is ${checkBytes} bytes and a block id holds at most ${BLOCK_ID_MOST_BYTES}`
      : [...check].some((char) => {
            const code = char.codePointAt(0) ?? 0;
            return code < 0x20 || (code >= 0x7f && code <= 0x9f);
          })
        ? "check holds a control character, which no block id of a Dispatch document holds"
        : "";
  if (checkFault !== "") {
    return failure(
      400,
      "DEFECT_CHECK_INVALID",
      `${checkFault}: name the block id of the issue's check the defect is about, as its Verification document spells it; nothing was recorded`
    );
  }
  const refused = resolveGrant(request.grantId);
  if (refused) return refused;
  if (role !== "architect" && request.issue !== issue) {
    return failure(
      403,
      "DEFECT_CALLER_NOT_ALLOWED",
      `a phase worker reports a defect of its own issue alone, and the controller reports none; ${request.issue} is no issue of this grant, and nothing was recorded`
    );
  }
  const held = RECORDED.find((each) => each.key === request.issue);
  if (held === undefined) {
    return failure(
      404,
      "ISSUE_NOT_FOUND",
      `${request.issue} is not recorded; this report of a defect recorded nothing.`
    );
  }
  if (held.phase === "done" || held.status === "done") {
    return failure(
      409,
      "DEFECT_ISSUE_CLOSED",
      `${held.key} is closed, so no change of it carries a defect; report it as a finding outside the issue. This report recorded nothing.`
    );
  }
  if (!["retro", "merging", "verifying"].includes(held.phase)) {
    return failure(
      409,
      "DEFECT_BEFORE_LAST_STEP",
      `${held.key} stands in ${held.phase}, and a step of its task is still to pass: a gap found now goes back by request_backward_move, or by the owner's return in accepting. This report recorded nothing.`
    );
  }
  // This stand-in runs no retro after a close and records no failed check, so no other role
  // reports a defect and no report joins a check's reason.
  const allowed =
    (role === "implementer" && held.phase === "retro") ||
    (role === "merger" &&
      (held.phase === "merging" || (held.phase === "verifying" && !completed))) ||
    (role === "architect" && held.tree === TREE);
  if (!allowed) {
    return failure(
      403,
      "DEFECT_CALLER_NOT_ALLOWED",
      `the ${role} may not report a defect of ${held.key} while it stands in ${held.phase}: a worker reports during its retro, the merger in merging and in verifying until its completion of the merged generation lands, and the owning architect from retro on. This report recorded nothing.`
    );
  }
  const nextChange = held.generation + 1;
  const text = [...request.defect]
    .map((char) => (goBlankPattern.test(char) ? " " : char))
    .join("")
    .split(" ")
    .filter((word) => word !== "")
    .join(" ");
  const open = defects.filter((each) => each.issue === held.key);
  const same = open.find((each) => each.text === text);
  if (same !== undefined) {
    return json(
      200,
      LegionDefectReportResponse.parse({ defect: String(same.id), state: "same", nextChange })
    );
  }
  if (open.length >= OPEN_DEFECTS_MOST) {
    return failure(
      409,
      "DEFECT_LIMIT_REACHED",
      `${held.key} holds ${open.length} open reported defects, the most an issue holds: withdraw one that is no defect, or fold this one into one that stands. This report recorded nothing.`
    );
  }
  const id = defects.length + 1;
  defects.push({ id, issue: held.key, text });
  return json(
    200,
    LegionDefectReportResponse.parse({ defect: String(id), state: "recorded", nextChange })
  );
}

async function handleTreePost(route: string, body: unknown): Promise<Answer> {
  switch (route) {
    case "/legion/v1/claims/wait": {
      const parsed = parseBody("LegionWaitRequest", LegionWaitRequest.safeParse(body));
      if ("refusal" in parsed) return { response: parsed.refusal };
      const { claimToken, secret, sessionId, waitingOn, wakeAt } = parsed.data;
      const logged = { claimToken, sessionId, waitingOn, wakeAt };
      if (secret !== SESSION_SECRET || claimToken !== registeredClaim) {
        return { response: forbidden("Invalid session secret"), logged };
      }
      if (sessionId !== registeredSession) {
        return {
          response: json(409, { error: "Worker respawn must resume the same agent session" }),
          logged,
        };
      }
      return {
        response: failure(
          500,
          "FACTS_UNAVAILABLE",
          "this daemon runs no workflow, so it records no wait"
        ),
        logged,
      };
    }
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
      return { response: completion(parsed.data), logged: parsed.data };
    }
    case "/legion/v1/reviews/submit": {
      const parsed = parseBody(
        "LegionReviewSubmitRequest",
        LegionReviewSubmitRequest.safeParse(body)
      );
      if ("refusal" in parsed) return { response: parsed.refusal };
      return { response: submittedReview(parsed.data), logged: parsed.data };
    }
    case "/legion/v1/defects/report": {
      const parsed = parseBody(
        "LegionDefectReportRequest",
        LegionDefectReportRequest.safeParse(body)
      );
      if ("refusal" in parsed) return { response: parsed.refusal };
      return { response: reportedDefect(parsed.data), logged: parsed.data };
    }
    case "/legion/v1/plans/register": {
      const parsed = parseBody(
        "LegionPlanRegisterRequest",
        LegionPlanRegisterRequest.safeParse(body)
      );
      if ("refusal" in parsed) return { response: parsed.refusal };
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
  idleTimeout: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const route = url.pathname;
    let body: unknown;
    if (request.method === "POST") {
      try {
        body = await request.json();
      } catch {
        body = undefined;
      }
    }
    const { response, mintedGrantId, logged } = await answer(
      request.method,
      route,
      body,
      url.searchParams.get("claim")
    );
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

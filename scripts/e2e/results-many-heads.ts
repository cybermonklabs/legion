import { createHmac, randomBytes } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { connect, type NatsConnection } from "nats";
import {
  awaitDeliveryIntake,
  type DispatchRun,
  devSignIn,
  dispatchCall,
  issuePath,
  type Json,
  note,
  psql,
  publishPullRequestEnvelope,
  publishRoleHolders,
  reportCase,
  runDispatchCommand,
} from "./lib/dispatch-results-rig";
import { holdForStatementCost, productionStatementMs } from "./lib/pg-delay-proxy";
import {
  type AppCallRule,
  answerBoundMs,
  answerBoundProblems,
  appCallRetryProblems,
  atAnswerProblems,
  type ClientRun,
  type ColdReadFigures,
  type CredentialRow,
  type CredentialWant,
  causeLinesOf,
  checkBlockOf,
  checkOf,
  checksOfAnswer,
  clientTimeoutProblems,
  coldReadControlProblems,
  coldReadProblems,
  coldReadRouteProblems,
  credentialProblems,
  type DiagnosedRead,
  type DiagnosedTarget,
  defaultAnswerProblems,
  dependencies,
  diagnosticFields,
  diagnosticsProblems,
  type FailedDiscoveryRule,
  failedDiscoveryProblems,
  fieldNumber,
  githubCallsByInstallation,
  githubDeadlineText,
  type HistoryTiming,
  type HungCause,
  headReadFailedWords,
  headReadFailedWordsProblems,
  historyPeakProblems,
  historyRateLimitMessage,
  historyReadMessage,
  historyStopMessage,
  historyStopProblems,
  historyTimingProblems,
  hungCauseProblems,
  type IntakeWidthEvidence,
  intakeHistoryDeadlineMs,
  intakeHistoryWidth,
  intakeWidthControlProblems,
  intakeWidthProblems,
  isRequestLine,
  type JsonObject,
  type JsonValue,
  jsonDiff,
  type LogFields,
  linkedHeadReadProblems,
  logFieldsOf,
  logLinesOf,
  maxHistoryCommits,
  mergedOnlyFaultProblems,
  mergedOnlyHealthyProblems,
  middleMergeAnswerProblems,
  middleMergeCauseProblems,
  middleMergePrintedProblems,
  namesPullHead,
  normalizeAnswer,
  normalizeText,
  notKnownChecks,
  numberOf,
  objectOf,
  objectsOf,
  oncePerKeyProblems,
  ownDeadlineText,
  parsedJson,
  passLineOf,
  passOf,
  printedWithoutFieldsTheOracleLacks,
  type ReadFailedWordsRule,
  type ReconcileEvidence,
  rateReadingMessage,
  rateReadingProblems,
  readFailedProblems,
  readFailedWordsProblems,
  reconcileProblems,
  resultsReadCallCap,
  type StoredHead,
  standsOf,
  statementMsOf,
  stopControlProblems,
  textDiff,
  textOf,
  unreadAttributionProblems,
  withoutAppRoutes,
  withoutFieldsTheOracleLacks,
} from "./results-many-heads-answers";
import {
  ciDeliveriesOf,
  envelopeOf,
  githubSeedOf,
  type HistoryKeys,
  type HistoryManifest,
  type HistoryPullName,
  type HistoryRole,
  historyCaseOf,
  historyEnvelopeOf,
  historyInstallation,
  historyProject,
  historyPullOf,
  historyRepo,
  historyRoles,
  historyTitles,
  historyVerificationOf,
  type IssueRole,
  installations,
  type Manifest,
  manifestOf,
  middleMerge,
  middleMergeSeedOf,
  middleMergeVerificationOf,
  own,
  project,
  pullsOf,
  repos,
  resultsOf,
  verificationOf,
} from "./results-many-heads-fixture";

const session = "results-many-heads-e2e";
const person = "alice";
const controlDelayMs = 130;
const clientBoundMs = 60_000;
const releasedClients = ["latest", "21.93.0", "21.56.0"] as const;
const wordsClient = "21.104.0";
const historyLatencyMs = 1_370;
const productionLatency = {
  check_runs: 750,
  commit_pulls: 750,
  compare: 750,
  every_nth: { commit_pulls: { ms: 1_200, nth: 10 } },
  history: historyLatencyMs,
  pull: 750,
  repository: 750,
} as const;
const intakeHoldMs = 45_000;
const farReconcileInterval = "8760h";
const rateReadingWithinMs = 90_000;

const [mode, ...args] = process.argv.slice(2);
const agentToken = process.env.RESULTS_MANY_HEADS_AGENT_TOKEN ?? "";
const databaseUrl = process.env.RESULTS_MANY_HEADS_DATABASE_URL ?? "";
const workDir = process.env.RESULTS_MANY_HEADS_WORK ?? "";
const evidenceDir = process.env.RESULTS_MANY_HEADS_EVIDENCE ?? "";
const pgDelay = process.env.RESULTS_MANY_HEADS_PG_DELAY ?? "on";
const webhookSecret = process.env.RESULTS_MANY_HEADS_WEBHOOK_SECRET ?? "";

function usage(): never {
  process.stderr.write(
    "usage: bun results-many-heads.ts cells | released | seed <stack.json> |\n" +
      "  seed-prior <stack.json> | seed-read <stack.json> | before <id> <stack.json> |\n" +
      "  cell <id> <stack.json> | report\n" +
      "  each mode but cells and released reads RESULTS_MANY_HEADS_AGENT_TOKEN,\n" +
      "  RESULTS_MANY_HEADS_DATABASE_URL, RESULTS_MANY_HEADS_WORK, RESULTS_MANY_HEADS_EVIDENCE\n" +
      "  and RESULTS_MANY_HEADS_WEBHOOK_SECRET\n"
  );
  process.exit(2);
}

function stopped(step: string, error: unknown): never {
  process.stderr.write(
    `${step} failed: ${error instanceof Error ? error.message : String(error)}\n`
  );
  process.exit(2);
}

function readOwn<T>(path: string): T {
  return JSON.parse(readFileSync(path, "utf8")) as T;
}

function writeJson(path: string, value: unknown): void {
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`);
}

type ServerLabel = "base" | "head" | "prior" | "before";
type Template = "base" | "prior" | "read";
type ColdRead = "first" | "expired";
type Form = "full" | "brief" | "json" | "at-open" | "at-none" | "v2";
type FaultName = "5a" | "5b" | "5b2" | "5c" | "5d" | "5e" | "5f" | "5g" | "5i";
type ReadIssue = IssueRole | HistoryRole | "middle_merge";

type HistoryCaseName =
  | "merged31"
  | "sized"
  | "reconcile"
  | "read-through"
  | "intake"
  | "a10"
  | "closed-a8"
  | "closed-a10"
  | "seeded-x"
  | "seeded-y"
  | "claim"
  | "overlap"
  | "a15"
  | "diagnosis"
  | "intake-width";

type Dependency =
  | "commit-pulls"
  | "history"
  | "pull"
  | "merge"
  | "check-runs"
  | "repository"
  | "commit-list"
  | "pull-unproven"
  | "pull-merge"
  | AppCall;
type AppCall = "installation" | "mint";
const isAppCall = (dependency: Dependency): dependency is AppCall =>
  dependency === "installation" || dependency === "mint";
interface Diagnosis {
  readonly dependency: Dependency;
  readonly status: 502 | 429 | 403;
}

type HangKind = "commit-list" | "compare" | "check-runs";

type LateKind = "commit-pulls" | "pull-unproven" | "pull-merge" | "compares" | "repository";

interface ReadSpec {
  readonly client: string;
  readonly form: Form;
  readonly issue: ReadIssue;
}

type Judge =
  | { readonly kind: "oracle" }
  | { readonly kind: "client-oracle" }
  | { readonly kind: "equal"; readonly to: string }
  | { readonly kind: "timeout" }
  | { readonly kind: "recorded" }
  | { readonly kind: "fault"; readonly fault: FaultName; readonly oracle: string }
  | { readonly kind: "words"; readonly released: string }
  | { readonly kind: "concurrent"; readonly to: string }
  | { readonly kind: "credentials"; readonly base: string }
  | { readonly kind: "history"; readonly beside?: string; readonly oracle?: string }
  | { readonly kind: "history-control" }
  | { readonly kind: "stop-control" }
  | { readonly kind: "hang" }
  | { readonly kind: "cold-read" }
  | { readonly kind: "middle-merge" }
  | { readonly kind: "cold-read-control" };

const controlJudges: readonly Judge["kind"][] = [
  "timeout",
  "history-control",
  "stop-control",
  "cold-read-control",
];

interface Cell {
  readonly id: string;
  readonly plan: string;
  readonly server: ServerLabel;
  readonly delayMs: number;
  readonly fault?: FaultName;
  readonly faultsEachRead?: boolean;
  readonly reads: readonly ReadSpec[];
  readonly concurrent?: boolean;
  readonly credentials?: boolean;
  readonly judge: Judge;
  readonly template?: Template;
  readonly history?: HistoryCaseName;
  readonly diagnosis?: Diagnosis;
  readonly coldRead?: ColdRead;
  readonly hang?: HangKind;
  readonly late?: LateKind;
  readonly middleMergeCaller?: "writer" | "read-only";
}

const mainRead = (form: Form, client = "head"): ReadSpec => ({ client, form, issue: "main" });

function cellsOf(): Cell[] {
  const cells: Cell[] = [];
  const oracleReads: readonly [string, ReadSpec][] = [
    ["full", mainRead("full")],
    ["brief", mainRead("brief")],
    ["json", mainRead("json")],
    ["at-open", mainRead("at-open")],
    ["at-none", mainRead("at-none")],
    ["v2", mainRead("v2")],
    ["merged-only", { client: "head", form: "json", issue: "merged_only" }],
  ];
  for (const [name, read] of oracleReads) {
    cells.push({
      delayMs: 0,
      id: `c1-${name}`,
      judge: { kind: "oracle" },
      plan: "1",
      reads: [read],
      server: "base",
    });
  }
  for (const [name, read] of oracleReads) {
    cells.push({
      delayMs: 0,
      id: `c2-${name}`,
      judge: { kind: "equal", to: `c1-${name}` },
      plan: "2",
      reads: [read],
      server: "head",
    });
  }
  for (const form of ["full", "brief"] as const) {
    cells.push({
      delayMs: controlDelayMs,
      id: `c3-base-${form}`,
      judge: { kind: "timeout" },
      plan: "3",
      reads: [mainRead(form)],
      server: "base",
    });
  }
  for (const form of ["full", "brief", "json"] as const) {
    cells.push({
      delayMs: controlDelayMs,
      id: `c3-head-${form}`,
      judge: { kind: "equal", to: `c1-${form}` },
      plan: "3",
      reads: [mainRead(form)],
      server: "head",
    });
  }
  for (const client of releasedClients) {
    for (const form of ["full", "brief", "at-open"] as const) {
      cells.push({
        delayMs: 0,
        id: `c4-${client}-base-${form}`,
        judge: { kind: "client-oracle" },
        plan: "4",
        reads: [mainRead(form, client)],
        server: "base",
      });
      cells.push({
        delayMs: 0,
        id: `c4-${client}-head-${form}`,
        judge: { kind: "equal", to: `c4-${client}-base-${form}` },
        plan: "4",
        reads: [mainRead(form, client)],
        server: "head",
      });
    }
    for (const form of ["full", "brief"] as const) {
      cells.push({
        delayMs: controlDelayMs,
        id: `c4-${client}-head-delay-${form}`,
        judge: { kind: "equal", to: `c4-${client}-base-${form}` },
        plan: "4",
        reads: [mainRead(form, client)],
        server: "head",
      });
    }
  }
  for (const fault of ["5a", "5b", "5b2", "5c", "5d", "5e", "5f"] as const) {
    const reads = fault === "5f" ? [mainRead("json"), mainRead("json")] : [mainRead("json")];
    for (const server of ["base", "head"] as const) {
      cells.push({
        delayMs: 0,
        fault,
        id: `c${fault}-${server}`,
        judge:
          server === "base" ? { kind: "recorded" } : { fault, kind: "fault", oracle: "c1-json" },
        plan: fault,
        reads,
        server,
      });
    }
  }
  for (const form of ["full", "brief", "json"] as const) {
    for (const server of ["base", "head"] as const) {
      cells.push({
        delayMs: 0,
        fault: "5g",
        id: `c5g-${server}-${form}`,
        judge:
          server === "base"
            ? { kind: "recorded" }
            : { fault: "5g", kind: "fault", oracle: "c1-merged-only" },
        plan: "5g",
        reads: [{ client: "head", form, issue: "merged_only" }],
        server,
      });
    }
  }
  cells.push({
    delayMs: 0,
    fault: "5b",
    faultsEachRead: true,
    id: "c5h-head",
    judge: { kind: "words", released: wordsClient },
    plan: "5h",
    reads: [mainRead("brief"), mainRead("brief", wordsClient)],
    server: "head",
  });
  for (const form of ["full", "brief", "json", "at-open"] as const) {
    for (const server of ["base", "head"] as const) {
      cells.push({
        delayMs: 0,
        fault: "5i",
        id: `c5i-${server}-${form}`,
        judge:
          server === "base"
            ? { kind: "recorded" }
            : { fault: "5i", kind: "fault", oracle: "c1-json" },
        plan: "5i",
        reads: [mainRead(form)],
        server,
      });
    }
  }
  for (const caller of ["read-only", "writer"] as const) {
    cells.push({
      delayMs: 0,
      id: `c5j-middle-merge-${caller}-head`,
      judge: { kind: "middle-merge" },
      middleMergeCaller: caller,
      plan: "5j",
      reads: [{ client: "head", form: "json", issue: "middle_merge" }],
      server: "head",
    });
  }
  cells.push(
    {
      concurrent: true,
      delayMs: 0,
      id: "c6-base",
      judge: { kind: "recorded" },
      plan: "6",
      reads: [mainRead("full"), mainRead("full")],
      server: "base",
    },
    {
      concurrent: true,
      delayMs: controlDelayMs,
      id: "c6-head",
      judge: { kind: "concurrent", to: "c1-full" },
      plan: "6",
      reads: [mainRead("full"), mainRead("full")],
      server: "head",
    }
  );
  for (const server of ["base", "head"] as const) {
    cells.push({
      credentials: true,
      delayMs: 0,
      id: `c7-${server}`,
      judge: server === "base" ? { kind: "recorded" } : { base: "c7-base", kind: "credentials" },
      plan: "7",
      reads: [],
      server,
    });
  }
  cells.push(...historyCellsOf(), ...coldReadCellsOf());
  return cells;
}

function coldReadCellsOf(): Cell[] {
  return [
    {
      coldRead: "first",
      delayMs: 0,
      id: "c9k-first-read-prior",
      judge: { kind: "cold-read-control" },
      plan: "9k",
      reads: [mainRead("json")],
      server: "prior",
      template: "prior",
    },
    {
      coldRead: "first",
      delayMs: 0,
      id: "c9k-first-read-head",
      judge: { kind: "cold-read" },
      plan: "9k",
      reads: [mainRead("json")],
      server: "head",
      template: "prior",
    },
    {
      coldRead: "expired",
      delayMs: 0,
      id: "c9l-expired-read-head",
      judge: { kind: "cold-read" },
      plan: "9l",
      reads: [mainRead("json")],
      server: "head",
      template: "read",
    },
  ];
}

const historyRead = (issue: HistoryRole): ReadSpec => ({ client: "head", form: "json", issue });

function historyCellsOf(): Cell[] {
  const cells: Cell[] = [];
  const controls: Readonly<Record<ServerLabel, Judge>> = {
    base: { kind: "history" },
    before: { kind: "stop-control" },
    head: { kind: "history" },
    prior: { kind: "history-control" },
  };
  const cell = (fields: Omit<Cell, "delayMs" | "judge"> & { readonly judge?: Judge }): Cell => ({
    delayMs: 0,
    judge: controls[fields.server],
    ...fields,
  });
  for (const server of ["prior", "before", "head"] as const) {
    cells.push(
      cell({
        history: "merged31",
        id: `c9a-merged31-${server}`,
        plan: "9a",
        reads: [historyRead("merged31")],
        server,
      })
    );
  }
  for (const server of ["before", "head"] as const) {
    cells.push(
      cell({
        history: "sized",
        id: `c9b-sized-${server}`,
        plan: "9b",
        reads: [historyRead("sized")],
        server,
      })
    );
  }
  cells.push(
    cell({ history: "reconcile", id: "c9c-reconcile-head", plan: "9c", reads: [], server: "head" })
  );
  for (const [name, history, issues] of [
    ["read", "read-through", ["y3", "y4", "x5", "y7"]],
    ["intake", "intake", ["y3", "y4", "x5"]],
  ] as const) {
    for (const server of ["prior", "head"] as const) {
      cells.push(
        cell({
          history,
          id: `c9d-${name}-${server}`,
          plan: "9d",
          reads: issues.map(historyRead),
          server,
        })
      );
    }
  }
  cells.push(
    cell({
      history: "a10",
      id: "c9e-a10-head",
      plan: "9e",
      reads: [historyRead("y10")],
      server: "head",
    })
  );
  for (const [name, history, issue] of [
    ["a8", "closed-a8", "w8"],
    ["a10", "closed-a10", "w10"],
  ] as const) {
    cells.push(
      cell({
        history,
        id: `c9f-${name}-closed-prior`,
        judge: { kind: "recorded" },
        plan: "9f",
        reads: [historyRead(issue)],
        server: "prior",
      }),
      cell({
        history,
        id: `c9f-${name}-closed-head`,
        judge: { beside: `c9f-${name}-closed-prior`, kind: "history" },
        plan: "9f",
        reads: [historyRead(issue)],
        server: "head",
      })
    );
  }
  for (const [name, history, issue] of [
    ["x", "seeded-x", "x_seeded"],
    ["y", "seeded-y", "y_seeded"],
  ] as const) {
    for (const server of ["prior", "head"] as const) {
      cells.push(
        cell({
          history,
          id: `c9g-seeded-${name}-${server}`,
          plan: "9g",
          reads: [historyRead(issue)],
          server,
          template: "prior",
        })
      );
    }
  }
  cells.push(
    cell({
      history: "claim",
      id: "c9h-claim-head",
      plan: "9h",
      reads: [mainRead("json"), mainRead("json")],
      server: "head",
    }),
    cell({
      concurrent: true,
      history: "overlap",
      id: "c9h-overlap-head",
      plan: "9h",
      reads: [mainRead("json"), { client: "head", form: "json", issue: "merged_only" }],
      server: "head",
    }),
    cell({
      history: "a15",
      id: "c9i-a15-head",
      plan: "9i",
      reads: [historyRead("y15")],
      server: "head",
    })
  );
  for (const dependency of [
    "commit-pulls",
    "history",
    "pull",
    "merge",
    "check-runs",
    "repository",
    "installation",
    "mint",
  ] as const) {
    for (const status of [502, 429] as const) {
      cells.push(
        cell({
          diagnosis: { dependency, status },
          history: "diagnosis",
          id: `c9j-${dependency}-${status}-head`,
          ...(isAppCall(dependency) ? { judge: appCallJudge } : {}),
          plan: "9j",
          reads: [
            dependency === "history" || dependency === "pull"
              ? historyRead("y3")
              : mainRead("json"),
          ],
          server: "head",
        })
      );
    }
  }
  for (const hang of hangKinds) {
    const reads =
      hang === "commit-list" || hang === "compare" ? [historyRead("y3")] : [mainRead("json")];
    cells.push({
      delayMs: 0,
      hang,
      id: `c9m-${hang}-head`,
      judge: { kind: "hang" },
      plan: "9m",
      reads,
      server: "head",
    });
  }
  for (const late of lateKinds) {
    cells.push({
      delayMs: 0,
      id: `c9r-${late}-head`,
      judge: { kind: "hang" },
      late,
      plan: "9r",
      reads: [mainRead("json")],
      server: "head",
    });
  }
  for (const status of [403, 429] as const) {
    cells.push(
      cell({
        diagnosis: { dependency: "commit-list", status },
        history: "diagnosis",
        id: `c9n-commit-list-${status}-head`,
        plan: "9n",
        reads: [historyRead("y3")],
        server: "head",
      })
    );
  }
  for (const dependency of ["pull-unproven", "pull-merge"] as const) {
    for (const status of [502, 429] as const) {
      cells.push(
        cell({
          diagnosis: { dependency, status },
          history: "diagnosis",
          id: `c9o-${dependency}-${status}-head`,
          plan: "9o",
          reads: [mainRead("json")],
          server: "head",
        })
      );
    }
  }
  cells.push(
    cell({
      history: "intake-width",
      id: "c9q-intake-width-before",
      judge: { kind: "history-control" },
      plan: "9q",
      reads: [],
      server: "before",
    }),
    cell({
      history: "intake-width",
      id: "c9q-intake-width-head",
      plan: "9q",
      reads: [],
      server: "head",
    })
  );
  return cells;
}

const hangKinds: readonly HangKind[] = ["commit-list", "compare", "check-runs"];
const lateKinds: readonly LateKind[] = [
  "commit-pulls",
  "pull-unproven",
  "pull-merge",
  "compares",
  "repository",
];

function feedsCIRecord(cell: Cell): boolean {
  return (
    cell.server === "head" &&
    cell.credentials !== true &&
    cell.hang !== "check-runs" &&
    cell.diagnosis?.dependency !== "check-runs" &&
    !(cell.diagnosis !== undefined && isAppCall(cell.diagnosis.dependency))
  );
}

function dependenciesOf(cell: Cell): string[] {
  const j = cell.judge;
  switch (j.kind) {
    case "equal":
    case "concurrent":
      return [j.to];
    case "fault":
      return [j.oracle, cell.id.replace("-head", "-base")];
    case "credentials":
      return [j.base];
    case "history":
      return [j.beside, j.oracle].filter((id): id is string => id !== undefined);
    default:
      return [];
  }
}

function chosenCells(): Cell[] {
  const all = cellsOf();
  const names = (process.env.RESULTS_MANY_HEADS_CELLS ?? "")
    .split(",")
    .map((name) => name.trim())
    .filter((name) => name !== "");
  if (names.length === 0) return all;
  const chooses = (name: string, id: string) =>
    name.endsWith("*") ? id.startsWith(name.slice(0, -1)) : id === name;
  const unknown = names.filter((name) => !all.some((cell) => chooses(name, cell.id)));
  if (unknown.length > 0) {
    throw new Error(`RESULTS_MANY_HEADS_CELLS names no cell as ${unknown.join(", ")}`);
  }
  const chosen = new Set(
    all.filter((cell) => names.some((name) => chooses(name, cell.id))).map((cell) => cell.id)
  );
  for (let grew = true; grew; ) {
    grew = false;
    for (const cell of all.filter((each) => chosen.has(each.id))) {
      for (const id of dependenciesOf(cell)) {
        if (chosen.has(id)) continue;
        chosen.add(id);
        grew = true;
      }
    }
  }
  return all.filter((cell) => chosen.has(cell.id));
}

interface Stack {
  readonly dispatch_url: string;
  readonly proxy_url: string;
  readonly github_url: string;
  readonly nats_url: string;
  readonly listener_url?: string;
  readonly server_log: string;
  readonly exchanges_dir: string;
  readonly cell_dir: string;
}

interface Provenance {
  readonly servers: Readonly<
    Partial<Record<ServerLabel, { commit: string; sha256: string; source: string }>>
  >;
  readonly clients: Readonly<
    Record<string, { dir: string; version: string; integrity: string; source: string }>
  >;
  readonly cpus: number;
}

function issueKeyOf(issue: ReadIssue, manifest: Manifest): string {
  if (issue === "main") return manifest.issue;
  if (issue === "merged_only") return manifest.merged_only_issue;
  if (issue === "middle_merge") {
    return readOwn<{ issue: string }>(join(workDir, "middle-merge.json")).issue;
  }
  return manifest.history.issues[issue];
}

function requireEnvironment(): void {
  const missing = Object.entries({
    RESULTS_MANY_HEADS_AGENT_TOKEN: agentToken,
    RESULTS_MANY_HEADS_DATABASE_URL: databaseUrl,
    RESULTS_MANY_HEADS_EVIDENCE: evidenceDir,
    RESULTS_MANY_HEADS_WEBHOOK_SECRET: webhookSecret,
    RESULTS_MANY_HEADS_WORK: workDir,
  }).filter(([, value]) => value === "");
  if (missing.length > 0) {
    process.stderr.write(`${missing.map(([name]) => name).join(", ")} unset\n`);
    usage();
  }
}

async function fixture(
  stack: Stack,
  method: string,
  path: string,
  body?: unknown
): Promise<JsonObject> {
  const response = await fetch(new URL(path, stack.github_url), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? {} : { "Content-Type": "application/json" },
    method,
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`fake GitHub ${method} ${path}: ${response.status} ${text}`);
  return objectOf(parsedJson(text));
}

async function callJson(
  base: string,
  method: string,
  path: string,
  headers: Record<string, string>,
  body?: Json
): Promise<JsonObject> {
  const answer: unknown = await dispatchCall(base, method, path, headers, body);
  return objectOf(answer === undefined ? null : parsedJson(JSON.stringify(answer)));
}

async function awaitFact(what: string, ms: number, read: () => Promise<string>): Promise<void> {
  const deadline = Date.now() + ms;
  for (;;) {
    const reason = await read();
    if (reason === "") return;
    if (Date.now() >= deadline) throw new Error(`${what} within ${ms / 1000} s: ${reason}`);
    await Bun.sleep(250);
  }
}

const ciLaneActivatedAt = "2000-01-01T00:00:00Z";

async function feedCIRecord(stack: Stack, manifest: Manifest): Promise<string> {
  const listener = stack.listener_url;
  if (listener === undefined) throw new Error("a head stack runs no listener");
  await awaitFact("the CI intake to bind its copy durable", 60_000, async () =>
    (await psql(
      databaseUrl,
      "select count(*) from ci_event_positions where durable in ('dispatch-ci-copies', 'dispatch-ci')"
    )) === "0"
      ? "it holds no position"
      : ""
  );
  await psql(
    databaseUrl,
    `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
     values (1, 'activate', 'results-many-heads-long-ago', 'results-many-heads', '${ciLaneActivatedAt}', 0, 0,
       'lane-control:1:results-many-heads-long-ago', '{}')`
  );
  const posted: string[] = [];
  for (const run of manifest.ci_runs) {
    for (const { body, event } of ciDeliveriesOf(run)) {
      const delivery = `results-many-heads-${event}-${run.id}-${randomBytes(4).toString("hex")}`;
      const bytes = JSON.stringify(body);
      const response = await fetch(new URL("/webhook/github", listener), {
        body: bytes,
        headers: {
          "Content-Type": "application/json",
          "X-GitHub-Delivery": delivery,
          "X-GitHub-Event": event,
          "X-Hub-Signature-256": `sha256=${createHmac("sha256", webhookSecret).update(bytes).digest("hex")}`,
        },
        method: "POST",
      });
      const text = await response.text();
      if (!response.ok) {
        throw new Error(
          `the listener answered the ${event} delivery ${delivery} ${response.status}: ${text.slice(0, 300)}`
        );
      }
      posted.push(delivery);
    }
  }
  const ids = posted.map((delivery) => `'${delivery}'`).join(", ");
  await awaitFact(
    `Dispatch's CI intake to apply the ${posted.length} deliveries`,
    60_000,
    async () => {
      const [applied = "", parked = ""] = (
        await psql(
          databaseUrl,
          `select (select count(distinct a.delivery_id) from applied_deliveries a
                   where a.delivery_id in (${ids}) and a.effect like 'ci\\_%'
                     and not exists (select 1 from ci_event_held h
                                     where h.delivery_id = a.delivery_id and h.effect = a.effect))
            || '|' || (select count(*) from ci_event_parked p where p.delivery in (${ids}))`
        )
      ).split("|");
      if (parked !== "0")
        throw new Error(
          `Dispatch's CI intake parked ${parked} of the deliveries; see ci_event_parked`
        );
      return applied === String(posted.length) ? "" : `${applied} of ${posted.length} applied`;
    }
  );
  if (
    (await psql(
      databaseUrl,
      `update ci_lane_controls set serving = true, backfill_completed_at = clock_timestamp()
       where generation = 1 and op = 'activate'
         and generation = (select max(generation) from ci_lane_controls)
       returning generation`
    )) !== "1"
  ) {
    throw new Error("could not select event serving for the head cell's activation");
  }
  await psql(databaseUrl, `select pg_notify('dispatch_ci_serving', '')`);
  return `fed Dispatch's CI record ${manifest.ci_runs.length} whole heads through the listener (${posted.length} deliveries)`;
}

async function seed(stack: Stack): Promise<void> {
  const started = Date.now();
  const base = stack.dispatch_url;
  const origin = new URL(base).origin;
  const nats = await connect({ name: "results-many-heads-seed", servers: stack.nats_url });
  const cookie = await devSignIn(base, person);
  const asPerson = (method: string, path: string, body?: Json) =>
    callJson(base, method, path, { Cookie: cookie, Origin: origin }, body);
  const asSession = (method: string, path: string, body?: Json) =>
    callJson(
      base,
      method,
      path,
      { Authorization: `Bearer ${agentToken}` },
      body === undefined ? undefined : { ...body, actor: { id: session, kind: "session" } }
    );

  await fixture(stack, "PUT", "/__fixture/repos", {
    ...Object.fromEntries(
      repos.map((repo) => [
        repo,
        {
          actions: "read",
          contents: "read",
          default_branch: "main",
          installation_id: installations[repo],
          pull_requests: "read",
        },
      ])
    ),
    [historyRepo]: {
      actions: "read",
      contents: "read",
      default_branch: "main",
      installation_id: historyInstallation,
      pull_requests: "read",
    },
  });
  await asPerson("POST", "/api/v1/projects", {
    key: project,
    name: "Ten heads in three repositories",
  });
  await asPerson("PUT", `/api/v1/projects/${project}/default-repository`, { repo: own });
  await asPerson("POST", "/api/v1/projects", {
    key: historyProject,
    name: "Histories longer than GitHub lists",
  });
  await asPerson("PUT", `/api/v1/projects/${historyProject}/default-repository`, {
    repo: historyRepo,
  });
  await awaitDeliveryIntake(nats, 60_000, 250);

  const keys: string[] = [];
  for (const title of [
    "Ten open pull requests in three repositories",
    "Merged pull requests only",
  ]) {
    const issue = await asPerson("POST", "/api/v1/issues", {
      force: true,
      project,
      spec: `${title}.\n\n:::requirement{#r1}\nThe default results read compares every head.\n:::\n`,
      title,
    });
    keys.push(textOf(issue.key));
  }
  const [key = "", mergedOnlyKey = ""] = keys;
  const created: Partial<Record<HistoryRole, string>> = {};
  for (const role of historyRoles) {
    const title = historyTitles[role];
    const issue = await asPerson("POST", "/api/v1/issues", {
      force: true,
      project: historyProject,
      spec: `${title}.\n\n:::requirement{#r1}\nThe default results read compares every head.\n:::\n`,
      title,
    });
    created[role] = textOf(issue.key);
  }
  const historyKeys = created as HistoryKeys;
  const history = historyCaseOf(historyKeys);
  const pulls = pullsOf(key, mergedOnlyKey);
  await fixture(stack, "PUT", "/__fixture/repos", githubSeedOf(pulls, "record", history));
  for (const [issue, role] of [
    [key, "main"],
    [mergedOnlyKey, "merged_only"],
  ] as const) {
    await asSession("POST", issuePath(issue, "/artifacts"), {
      content: verificationOf(issue, role),
      name: "verification.md",
    });
    await publishRoleHolders(base, agentToken, issue, { tester: session });
  }
  for (const [role, checks] of Object.entries(history.checks) as [HistoryRole, string[]][]) {
    await asSession("POST", issuePath(historyKeys[role], "/artifacts"), {
      content: historyVerificationOf(historyKeys[role], checks),
      name: "verification.md",
    });
    await publishRoleHolders(base, agentToken, historyKeys[role], { tester: session });
  }
  await asPerson("PATCH", issuePath(key), {
    external_links: pulls
      .filter((pull) => pull.repo !== own)
      .map((pull) => ({ url: `https://github.com/${pull.repo}/pull/${pull.number}` })),
  });
  const announced = pulls.filter((pull) => pull.announced);
  for (const pull of announced) {
    await publishPullRequestEnvelope(nats, pull.repo, envelopeOf(pull), "results-many-heads-pr");
  }
  const historyAnnounced = history.pulls.filter((pull) => pull.announce === "seed");
  for (const pull of historyAnnounced) {
    await publishPullRequestEnvelope(
      nats,
      historyRepo,
      historyEnvelopeOf(pull),
      "results-many-heads-pr"
    );
  }
  note(
    `published ${announced.length + historyAnnounced.length} pull_request envelopes; ${pulls.length - announced.length} open pull requests of the ten-head case are announced by none, and ${history.pulls.length - historyAnnounced.length} of the history case's are not yet`
  );

  const repoList = [...repos, historyRepo].map((repo) => `'${repo}'`).join(", ");
  const want = announced.length + historyAnnounced.length;
  const deadline = Date.now() + 180_000;
  for (;;) {
    const stored = Number(
      await psql(databaseUrl, `select count(*) from pull_request_heads where repo in (${repoList})`)
    );
    if (stored >= want) break;
    if (Date.now() >= deadline) {
      throw new Error(`${stored} of ${want} head rows stored after 180 s`);
    }
    await Bun.sleep(500);
  }
  const rows = (
    await psql(
      databaseUrl,
      `select repo, number, head_sha, coalesce(issue_key, 'nobody') from pull_request_heads where repo in (${repoList})`
    )
  ).split("\n");
  const historyCredit: Readonly<Partial<Record<HistoryPullName, string>>> = {
    merged31: historyKeys.merged31,
    own_w10: historyKeys.w10,
    own_w8: historyKeys.w8,
    own_y10: historyKeys.y10,
  };
  for (const pull of [
    ...announced.map((each) => ({
      head: each.head,
      issue: each.repo !== own ? "nobody" : each.issue === "main" ? key : mergedOnlyKey,
      number: each.number,
      repo: each.repo,
    })),
    ...historyAnnounced.map((each) => ({
      head: each.head,
      issue: (each.name === null ? undefined : historyCredit[each.name]) ?? "nobody",
      number: each.number,
      repo: historyRepo,
    })),
  ]) {
    const row = rows.find((line) => line.startsWith(`${pull.repo}|${pull.number}|`));
    if (row !== `${pull.repo}|${pull.number}|${pull.head}|${pull.issue}`) {
      throw new Error(
        `${pull.repo}#${pull.number} is stored as ${row ?? "nothing"}, want ${pull.head} credited to ${pull.issue}`
      );
    }
  }

  const planned = resultsOf(pulls);
  const ids: string[] = [];
  for (const [index, result] of planned.entries()) {
    const answer = await asSession(
      "POST",
      issuePath(result.issue === "main" ? key : mergedOnlyKey, "/results"),
      {
        check: result.check,
        commit: result.commit,
        negative_control: "The same check failed with the change taken out.",
        observed: `synthetic reading ${index + 1} for ${result.check} at ${result.commit.slice(0, 12)}`,
        role: "tester",
        run: "bash scripts/e2e/results-many-heads.sh",
        surface: "cli",
        verdict: result.verdict,
      }
    );
    ids.push(textOf(objectOf(answer.result).id));
  }
  for (const [index, result] of planned.entries()) {
    if (result.retract !== true) continue;
    await asSession("POST", `/api/v1/results/${encodeURIComponent(ids[index] ?? "")}/retract`, {
      reason: "The run it records read the wrong head.",
    });
  }
  for (const [index, result] of history.results.entries()) {
    await asSession("POST", issuePath(historyKeys[result.issue], "/results"), {
      check: result.check,
      commit: result.commit,
      negative_control: "The same check failed with the change taken out.",
      observed: `synthetic history reading ${index + 1} for ${result.check} at ${result.commit.slice(0, 12)}`,
      role: "tester",
      run: "bash scripts/e2e/results-many-heads.sh",
      surface: "cli",
      verdict: "pass",
    });
  }
  for (const pull of [
    ...pulls.filter((each) => !each.announced),
    ...history.pulls
      .filter((each) => each.announce !== "seed")
      .map((each) => ({ number: each.number, repo: historyRepo })),
  ]) {
    const stored = await psql(
      databaseUrl,
      `select count(*) from pull_request_heads where repo = '${pull.repo}' and number = ${pull.number}`
    );
    if (stored !== "0")
      throw new Error(`${pull.repo}#${pull.number} was stored while results were recorded`);
  }
  const counted = await psql(
    databaseUrl,
    `select count(*) || ' results at ' || count(distinct commit_sha) || ' commits' from check_results where check_issue_key = '${key}'`
  );
  const manifest = manifestOf(key, mergedOnlyKey, ids, historyKeys);
  writeJson(join(workDir, "manifest.json"), manifest);
  writeJson(join(evidenceDir, "manifest.json"), manifest);
  writeJson(join(workDir, "github-seed.json"), manifest.github_seed);
  console.log(
    `seed: ${key} holds ${counted}, its six history checks ${manifest.cardinality.rows} results at ${manifest.cardinality.distinct_commits} commits; ${manifest.open_heads.length} open heads in ${new Set(manifest.open_heads.map((head) => head.repo)).size} repositories and ${manifest.merged} merged; ${mergedOnlyKey} has merged pull requests only as far as its envelopes tell; the history case's ${historyRoles.length} issues hold ${history.results.length} results in ${historyRepo}; ${Math.round((Date.now() - started) / 1000)} s`
  );
  await nats.close();
}

interface Exchange {
  readonly n: number;
  readonly path: string;
  readonly status: number | null;
  readonly complete: boolean;
  readonly bytes: number;
  readonly ended: boolean;
  readonly t0: number | null;
  readonly t_end: number | null;
}

function exchangesOf(dir: string): Exchange[] {
  if (!existsSync(dir)) return [];
  const out: Exchange[] = [];
  for (const name of readdirSync(dir).filter((each) => each.endsWith(".json"))) {
    let record: JsonObject;
    try {
      record = objectOf(parsedJson(readFileSync(join(dir, name), "utf8")));
    } catch {
      continue;
    }
    out.push({
      bytes: numberOf(record.bytes) ?? 0,
      complete: record.complete === true,
      ended: numberOf(record.t_end) !== null,
      n: numberOf(record.n) ?? 0,
      path: textOf(record.path),
      status: numberOf(record.status),
      t0: numberOf(record.t0),
      t_end: numberOf(record.t_end),
    });
  }
  return out.sort((a, b) => a.n - b.n);
}

interface AccessLine {
  readonly line: string;
  readonly path: string;
  readonly status: number | null;
  readonly elapsed_ms: number | null;
  readonly db_calls: number | null;
  readonly db_ms: number | null;
  readonly bytes: number | null;
  readonly github_calls: number | null;
  readonly github_history_calls: number | null;
  readonly log_id: string;
}

function accessLinesOf(log: string, from: number): AccessLine[] {
  if (!existsSync(log)) return [];
  const out: AccessLine[] = [];
  for (const line of readFileSync(log).subarray(from).toString("utf8").split("\n")) {
    const fields = logFieldsOf(line);
    if (
      fields === undefined ||
      !isRequestLine(fields) ||
      !/^\/api\/v[12]\/issues\/\{key\}\/(results|checks)$/.test(textOf(fields.route))
    ) {
      continue;
    }
    out.push({
      bytes: fieldNumber(fields, "bytes"),
      db_calls: fieldNumber(fields, "db_calls"),
      db_ms: fieldNumber(fields, "db_ms"),
      elapsed_ms: fieldNumber(fields, "elapsed_ms"),
      github_calls: fieldNumber(fields, "github_calls"),
      github_history_calls: fieldNumber(fields, "github_history_calls") ?? 0,
      line,
      log_id: textOf(fields[diagnosticFields.logId]),
      path: textOf(fields.path),
      status: fieldNumber(fields, "status"),
    });
  }
  return out;
}

interface AnswerRecord {
  readonly exchange: number;
  readonly path: string;
  readonly status: number | null;
  readonly complete: boolean;
  readonly bytes: number;
  readonly body_file: string;
  readonly t0: number | null;
  readonly t_end: number | null;
}

interface ReadRecord {
  readonly client: { label: string; version: string; integrity: string; source: string };
  readonly form: Form;
  readonly issue: ReadIssue;
  readonly command: string;
  readonly code: number;
  readonly wall_ms: number;
  readonly stdout_file: string;
  readonly stderr_file: string;
  readonly answers: readonly AnswerRecord[];
  readonly access: readonly AccessLine[];
  readonly request: AccessLine | null;
  readonly github: {
    readonly file: string;
    readonly requests: number;
    readonly fetches: number;
    readonly peak_in_flight: number;
    readonly peak_commit_pulls_in_flight: number;
    readonly peak_compare_history_in_flight: number;
    readonly peaks: Readonly<Record<string, number>>;
    readonly requests_by_route: Readonly<Record<string, number>>;
    readonly history_calls: number;
    readonly last_history_end: number | null;
    readonly repeated_keys: readonly string[];
    readonly after_release: number;
    readonly gate_fired_key: string | null;
  };
}

interface LoadedRead {
  readonly record: ReadRecord;
  readonly stdout: string;
  readonly stderr: string;
  readonly answers: readonly (JsonValue | undefined)[];
}

function answerOf(read: LoadedRead): JsonValue | undefined {
  return read.answers.at(-1);
}

function clientRunOf(read: LoadedRead): ClientRun {
  return {
    code: read.record.code,
    stderr: read.stderr,
    stdout: read.stdout,
    wall_ms: read.record.wall_ms,
  };
}

function loadRead(cellDir: string, record: ReadRecord): LoadedRead {
  const answers = record.answers.map((answer) => {
    if (!answer.complete || answer.status !== 200) return undefined;
    try {
      return parsedJson(readFileSync(join(cellDir, answer.body_file), "utf8"));
    } catch {
      return undefined;
    }
  });
  return {
    answers,
    record,
    stderr: readFileSync(join(cellDir, record.stderr_file), "utf8"),
    stdout: readFileSync(join(cellDir, record.stdout_file), "utf8"),
  };
}

function argvOf(read: ReadSpec, manifest: Manifest): string[] {
  const key = issueKeyOf(read.issue, manifest);
  const flags: Readonly<Record<Form, readonly string[]>> = {
    "at-none": ["--at", manifest.at_none],
    "at-open": ["--at", manifest.at_open],
    brief: ["--brief"],
    full: [],
    json: ["--json"],
    v2: [],
  };
  return ["results", "--issue", key, ...flags[read.form]];
}

async function runOne(
  stack: Stack,
  manifest: Manifest,
  provenance: Provenance,
  read: ReadSpec,
  bearer = agentToken
): Promise<DispatchRun & { readonly command: string }> {
  if (read.form === "v2") {
    const key = issueKeyOf(read.issue, manifest);
    const path = `/api/v2/issues/${encodeURIComponent(key)}/checks`;
    const started = performance.now();
    const response = await fetch(new URL(path, stack.proxy_url), {
      headers: { Authorization: `Bearer ${agentToken}` },
    });
    const body = await response.text();
    return {
      code: response.ok ? 0 : 1,
      command: `GET ${path} with the shared agent token`,
      stderr: response.ok ? "" : `${response.status} ${body.slice(0, 2000)}`,
      stdout: `${response.status} ${body.length} bytes\n`,
      wallMs: Math.round(performance.now() - started),
    };
  }
  const client = provenance.clients[read.client];
  if (client === undefined) throw new Error(`provenance.json names no client ${read.client}`);
  const argv = argvOf(read, manifest);
  const run = await runDispatchCommand([join(client.dir, "bin", "dispatch")], argv, {
    killAfterMs: 3 * clientBoundMs,
    session,
    token: bearer,
    url: stack.proxy_url,
  });
  return { ...run, command: `dispatch ${argv.join(" ")}` };
}

async function runReads(
  stack: Stack,
  manifest: Manifest,
  provenance: Provenance,
  reads: readonly ReadSpec[],
  name: string,
  during?: () => Promise<void>,
  bearer = agentToken
): Promise<ReadRecord[]> {
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const firstExchange = (exchangesOf(stack.exchanges_dir).at(-1)?.n ?? 0) + 1;
  const logFrom = existsSync(stack.server_log) ? statSync(stack.server_log).size : 0;
  const [runs] = await Promise.all([
    Promise.all(reads.map((read) => runOne(stack, manifest, provenance, read, bearer))),
    during === undefined ? Promise.resolve() : during(),
  ]);
  const settle = Date.now() + 30_000;
  const open = () =>
    exchangesOf(stack.exchanges_dir).some((each) => each.n >= firstExchange && !each.ended);
  while (Date.now() < settle && open()) await Bun.sleep(250);
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  const githubFile = `${name}.github-requests.json`;
  writeJson(join(stack.cell_dir, githubFile), requests);
  const totals = objectOf(requests.totals);
  const peaks = objectOf(requests.peak_in_flight);
  const repeated: string[] = [];
  for (const [route, keys] of Object.entries(objectOf(requests.routes))) {
    for (const [key, counts] of Object.entries(objectOf(keys))) {
      const fetches = numberOf(objectOf(counts).fetches) ?? 0;
      if (fetches > 1) repeated.push(`${route} ${key} (${fetches} fetches)`);
    }
  }
  const answers: AnswerRecord[] = exchangesOf(stack.exchanges_dir)
    .filter((each) => each.n >= firstExchange)
    .filter((each) => /^\/api\/v[12]\/issues\/[^/]+\/(results|checks)(\?|$)/.test(each.path))
    .map((each) => ({
      body_file: join("exchanges", `${each.n}.body`),
      bytes: each.bytes,
      complete: each.complete,
      exchange: each.n,
      path: each.path,
      status: each.status,
      t0: each.t0,
      t_end: each.t_end,
    }));
  const access = accessLinesOf(stack.server_log, logFrom);
  const historyPulls = new Set(
    Object.values(manifest.history.pulls)
      .filter((pull) => pull.compare_key !== null)
      .map((pull) => pull.key)
  );
  const historyCalls = objectsOf(requests.log).filter(
    (entry) =>
      entry.route === "pull_commits" ||
      entry.route === "compare_history" ||
      (entry.route === "pull" && historyPulls.has(textOf(entry.key)))
  );
  const historyEnds = historyCalls.map((entry) => numberOf(entry.t1) ?? 0).filter((t1) => t1 > 0);
  const github = {
    after_release: objectsOf(requests.log).filter((entry) => entry.gate === "after_release").length,
    fetches: numberOf(totals.fetches) ?? 0,
    file: githubFile,
    gate_fired_key: textOf(objectOf(objectOf(requests.gate).fired).key) || null,
    history_calls: historyCalls.length,
    last_history_end: historyEnds.length === 0 ? null : Math.max(...historyEnds),
    peak_commit_pulls_in_flight: numberOf(peaks.commit_pulls) ?? 0,
    peak_compare_history_in_flight: numberOf(peaks.compare_history) ?? 0,
    peak_in_flight: numberOf(peaks["*"]) ?? 0,
    peaks: Object.fromEntries(
      Object.entries(peaks).map(([route, peak]) => [route, numberOf(peak) ?? 0])
    ),
    repeated_keys: repeated,
    requests: numberOf(totals.requests) ?? 0,
    requests_by_route: Object.fromEntries(
      Object.entries(objectOf(totals.routes)).map(([route, total]) => [
        route,
        numberOf(objectOf(total).requests) ?? 0,
      ])
    ),
  };
  return runs.map((run, index) => {
    const read = reads[index] ?? mainRead("full");
    const label = reads.length === 1 ? name : `${name}-${index + 1}`;
    writeFileSync(join(stack.cell_dir, `${label}.stdout`), run.stdout);
    writeFileSync(join(stack.cell_dir, `${label}.stderr`), run.stderr);
    const client = provenance.clients[read.client];
    const issuePrefix = `/issues/${encodeURIComponent(issueKeyOf(read.issue, manifest))}/`;
    return {
      access,
      answers: answers.filter((answer) => answer.path.includes(issuePrefix)),
      client: {
        integrity: client?.integrity ?? "",
        label: read.client,
        source: client?.source ?? "",
        version: client?.version ?? "",
      },
      code: run.code,
      command: run.command,
      form: read.form,
      github,
      issue: read.issue,
      request: access.find((line) => line.path.includes(issuePrefix)) ?? null,
      stderr_file: `${label}.stderr`,
      stdout_file: `${label}.stdout`,
      wall_ms: run.wallMs,
    };
  });
}

function faultsOf(fault: FaultName | undefined, manifest: Manifest): Record<string, unknown>[] {
  const t = manifest.targets;
  const pulls = (key: string, status: number, count: number) => ({
    count,
    key,
    route: "commit_pulls",
    status,
  });
  switch (fault) {
    case "5a":
      return [pulls(t.unannounced_head, 502, 3)];
    case "5b":
    case "5i":
      return [pulls(t.unannounced_head, 500, 1)];
    case "5c":
      return t.closed_history.map((key) => pulls(key, 500, 1));
    case "5d":
      return [{ count: 1, repo: manifest.own, route: "compare", status: 500 }];
    case "5e":
      return [{ count: 1, key: t.ci_head, route: "check_runs", status: 500 }];
    case "5f":
      return [{ count: 1_000_000, key: t.unannounced_commits, route: "pull_commits", status: 500 }];
    case "5g":
      return [pulls(t.merged_only_revealing, 500, 1)];
    default:
      return [];
  }
}

const secondaryLimit = {
  body: {
    documentation_url:
      "https://docs.github.com/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits",
    message:
      "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.",
  },
  headers: { "retry-after": "60" },
};

function primaryLimitOf(installation: number): {
  readonly body: Record<string, string>;
  readonly headers: Record<string, string>;
} {
  return {
    body: {
      documentation_url:
        "https://docs.github.com/rest/using-the-rest-api/rate-limits-for-the-rest-api",
      message: `API rate limit exceeded for installation ID ${installation}.`,
    },
    headers: {
      "x-ratelimit-remaining": "0",
      "x-ratelimit-reset": String(Math.floor(Date.now() / 1000) + 600),
    },
  };
}

const appCallFaultCount = 1_000_000;

const staleTokenLifetimeS = 60;

const appCallJudge: Judge = { kind: "history", oracle: "c1-json" };

interface AppCallFault {
  readonly repo: string;
  readonly path: string;
  readonly rule: AppCallRule;
}

function appCallOf(call: AppCall, status: number, manifest: Manifest): AppCallFault {
  const repo = manifest.linked[0] ?? "";
  const installation = manifest.installations[repo] ?? 0;
  const asks = 1 + manifest.open_heads.filter((head) => head.repo === repo).length;
  const limit = status === 429;
  return call === "installation"
    ? {
        path: `/repos/${repo}/installation`,
        repo,
        rule: { asks, key: repo, limit, route: "installation", status },
      }
    : {
        path: `/app/installations/${installation}/access_tokens`,
        repo,
        rule: { asks, key: String(installation), limit, route: "access_token", status },
      };
}

function diagnosisOf(
  diagnosis: Diagnosis,
  manifest: Manifest
): { readonly fault: Record<string, unknown>; readonly target: DiagnosedTarget } {
  const t = manifest.targets;
  const a3 = manifest.history.pulls.a3;
  const { status } = diagnosis;
  const fault = (fields: Record<string, unknown>, installation = heldInstallation(manifest)) => ({
    count: 3,
    status,
    ...(status === 429 ? secondaryLimit : status === 403 ? primaryLimitOf(installation) : {}),
    ...fields,
  });
  switch (diagnosis.dependency) {
    case "commit-pulls":
      return {
        fault: fault({ key: t.unannounced_head, route: "commit_pulls" }),
        target: { names: { commit: commitOf(t.unannounced_head) }, repo: manifest.own, status },
      };
    case "history":
      return {
        fault: fault({ key: a3.compare_key, route: "compare_history" }),
        target: { names: { number: String(a3.number) }, repo: manifest.history.repo, status },
      };
    case "pull":
      return {
        fault: fault({ key: a3.key, route: "pull" }),
        target: { names: { number: String(a3.number) }, repo: manifest.history.repo, status },
      };
    case "commit-list":
      return {
        fault: fault({ key: a3.key, route: "pull_commits" }, manifest.history.installation),
        target: {
          message: historyRateLimitMessage,
          names: { number: String(a3.number) },
          repo: manifest.history.repo,
          status,
        },
      };
    case "pull-unproven":
    case "pull-merge": {
      const number = String(t.merged_reread);
      return {
        fault: fault({ key: `${manifest.own}#${number}`, route: "pull" }),
        target: { names: { dependency: dependencies.pull, number }, repo: manifest.own, status },
      };
    }
    case "merge": {
      const commit = manifest.recorded.find((each) => each.check === "c-default")?.commit ?? "";
      const merge = manifest.recorded.find((each) => each.check === "c-after")?.commit ?? "";
      return {
        fault: fault({ repo: manifest.own, route: "compare" }),
        target: { names: { commit, merge }, repo: manifest.own, status },
      };
    }
    case "check-runs":
      return {
        fault: fault({ key: t.ci_head, route: "check_runs" }),
        target: { names: { commit: commitOf(t.ci_head) }, repo: manifest.own, status },
      };
    case "repository":
      return {
        fault: fault({ key: manifest.own, route: "repository" }),
        target: {
          names: { dependency: dependencies.defaultBranch },
          repo: manifest.own,
          status,
        },
      };
    case "installation":
    case "mint": {
      const call = appCallOf(diagnosis.dependency, status, manifest);
      return {
        fault: fault({ count: appCallFaultCount, key: call.rule.key, route: call.rule.route }),
        target: {
          holds: [
            `mint installation token for ${call.repo}`,
            ...(call.rule.limit ? [] : [call.path]),
          ],
          names: { dependency: dependencies.defaultBranch },
          repo: call.repo,
          status,
        },
      };
    }
  }
}

interface Hang {
  readonly faults: readonly HangFault[];
  readonly causes: readonly HungCause[];
  readonly checks: readonly string[];
}

type HangFault = {
  readonly route: string;
  readonly key?: string | null;
  readonly repo?: string;
  readonly count: number;
  readonly status: "never" | 502;
};

function hangOf(kind: HangKind, manifest: Manifest): Hang {
  const t = manifest.targets;
  const own = manifest.own;
  const a3 = manifest.history.pulls.a3;
  const never = (fields: Pick<HangFault, "route" | "key" | "repo">): HangFault => ({
    count: 1_000_000,
    status: "never",
    ...fields,
  });
  const tries = [githubDeadlineText];
  const oneTry = [githubDeadlineText, ownDeadlineText];
  const history = (route: string, key: string | null): Hang => ({
    causes: [
      {
        dependency: dependencies.history,
        errors: tries,
        names: { number: String(a3.number) },
        repo: manifest.history.repo,
      },
    ],
    checks: manifest.history.checks.y3 ?? [],
    faults: [never({ key, route })],
  });
  switch (kind) {
    case "commit-list":
      return history("pull_commits", a3.key);
    case "compare":
      return history("compare_history", a3.compare_key);
    case "check-runs":
      return {
        causes: [
          {
            dependency: dependencies.checkRuns,
            errors: oneTry,
            names: { commit: commitOf(t.ci_head) },
            repo: own,
          },
        ],
        checks: ["c-ci"],
        faults: [never({ key: t.ci_head, route: "check_runs" })],
      };
  }
}

function lateOf(kind: LateKind, manifest: Manifest): Hang {
  const t = manifest.targets;
  const own = manifest.own;
  const late = [ownDeadlineText, "502"];
  const firstHeld = (fields: Pick<HangFault, "route" | "key">, paged: boolean): HangFault[] => [
    { count: 1, status: "never", ...fields },
    ...(paged ? [{ count: 2, status: 502 as const, ...fields }] : []),
  ];
  switch (kind) {
    case "commit-pulls":
      return {
        causes: [
          {
            dependency: dependencies.commitPulls,
            errors: late,
            names: { commit: commitOf(t.unannounced_head) },
            repo: own,
          },
        ],
        checks: manifest.checks
          .filter((check) => check.issue === "main" && check.when === "before_merge")
          .map((check) => check.id),
        faults: firstHeld({ key: t.unannounced_head, route: "commit_pulls" }, true),
      };
    case "pull-unproven":
    case "pull-merge":
      return {
        causes: [
          {
            dependency: dependencies.pull,
            errors: late,
            names: { number: String(t.merged_reread) },
            repo: own,
          },
        ],
        checks: ["c-after", "c-default"],
        faults: firstHeld({ key: `${own}#${t.merged_reread}`, route: "pull" }, true),
      };
    case "compares": {
      const commit = manifest.recorded.find((each) => each.check === "c-default")?.commit ?? "";
      const merge = manifest.recorded.find((each) => each.check === "c-after")?.commit ?? "";
      return {
        causes: [
          { dependency: dependencies.holds, errors: late, names: { commit, merge }, repo: own },
        ],
        checks: ["c-default"],
        faults: firstHeld({ key: `${own}:${commit}...${merge}`, route: "compare" }, false),
      };
    }
    case "repository":
      return {
        causes: [{ dependency: dependencies.defaultBranch, errors: late, names: {}, repo: own }],
        checks: manifest.checks.filter((check) => check.issue === "main").map((check) => check.id),
        faults: firstHeld({ key: own, route: "repository" }, false),
      };
  }
}

function hungOf(cell: Cell, manifest: Manifest): Hang | undefined {
  if (cell.hang !== undefined) return hangOf(cell.hang, manifest);
  if (cell.late !== undefined) return lateOf(cell.late, manifest);
  return undefined;
}

function faultsOfCell(cell: Cell, manifest: Manifest): Record<string, unknown>[] {
  if (cell.middleMergeCaller !== undefined) {
    return [70, 71].map((number) => ({
      count: 1_000_000,
      key: `${middleMerge.own}#${number}`,
      route: "pull",
      status: 502,
    }));
  }
  const hung = hungOf(cell, manifest);
  if (hung !== undefined) return [...hung.faults];
  return cell.history === undefined
    ? faultsOf(cell.fault, manifest)
    : historyFaultsOf(cell, manifest);
}

function historyFaultsOf(cell: Cell, manifest: Manifest): Record<string, unknown>[] {
  if (cell.history === "claim") return faultsOf("5b", manifest);
  if (cell.history === "overlap") return [...faultsOf("5b", manifest), ...faultsOf("5g", manifest)];
  if (cell.diagnosis !== undefined) return [diagnosisOf(cell.diagnosis, manifest).fault];
  return [];
}

function delaysOf(cell: Cell): Readonly<Record<string, unknown>> {
  if (cell.coldRead !== undefined) return productionLatency;
  if (
    cell.history === "merged31" ||
    cell.history === "sized" ||
    cell.history === "reconcile" ||
    cell.history === "intake-width"
  ) {
    return { history: historyLatencyMs };
  }
  return cell.delayMs > 0 ? { commit_pulls: cell.delayMs } : {};
}

function envelopesOf(cell: Cell): HistoryPullName[] {
  if (cell.history === "intake") return ["a3", "a4", "a5"];
  if (cell.history === "a15") return ["a15"];
  if (cell.history === "intake-width") return ["width"];
  return [];
}

function judgedPullsOf(cell: Cell): HistoryPullName[] {
  switch (cell.history) {
    case "read-through":
      return ["a3", "a4", "a5", "a7"];
    case "intake":
      return ["a3", "a4", "a5"];
    case "a10":
      return ["a10"];
    case "a15":
      return ["a15"];
    case "intake-width":
      return ["width"];
    case "reconcile":
      return ["sized"];
    case "seeded-x":
    case "seeded-y":
      return ["seeded"];
    default:
      return [];
  }
}

async function storedHeadsOf(
  history: HistoryManifest,
  names: readonly HistoryPullName[],
  server: ServerLabel
): Promise<Record<string, StoredHead | null>> {
  if (names.length === 0) return {};
  const marked =
    server === "head" || server === "before" ? "attribution_whole_read_at is not null" : "false";
  const numbers = names.map((name) => history.pulls[name].number);
  const rows = (
    await psql(
      databaseUrl,
      `select number, coalesce(issue_key, ''), attribution_source, attribution_complete, ${marked} from pull_request_heads where lower(repo) = lower('${history.repo}') and number in (${numbers.join(", ")})`
    )
  ).split("\n");
  const out: Record<string, StoredHead | null> = {};
  for (const name of names) {
    const row = rows.find((line) => line.startsWith(`${history.pulls[name].number}|`));
    const [, issue = "", source = "", complete = "", whole = ""] = row?.split("|") ?? [];
    out[name] =
      row === undefined
        ? null
        : { complete: complete === "t", issue, marked: whole === "t", source };
  }
  return out;
}

interface PublishedEnvelope {
  readonly name: HistoryPullName;
  readonly number: number;
  readonly event_id: string;
  readonly published_ms: number;
}

async function publishHistoryEnvelopes(
  nats: NatsConnection,
  manifest: Manifest,
  names: readonly HistoryPullName[],
  waitMs: number
): Promise<PublishedEnvelope[]> {
  const history = historyCaseOf(manifest.history.issues);
  const published: PublishedEnvelope[] = [];
  for (const name of names) {
    const pull = historyPullOf(history.pulls, name);
    const payload = historyEnvelopeOf(pull);
    const eventId = `results-many-heads-${name}-${pull.number}-${payload.action}-${pull.head.slice(0, 7)}`;
    const publishedMs = Date.now();
    await publishPullRequestEnvelope(
      nats,
      historyRepo,
      payload,
      "results-many-heads-history",
      eventId
    );
    published.push({ event_id: eventId, name, number: pull.number, published_ms: publishedMs });
  }
  const numbers = published.map((each) => each.number).join(", ");
  const deadline = Date.now() + waitMs;
  for (;;) {
    const stored = Number(
      await psql(
        databaseUrl,
        `select count(*) from pull_request_heads where lower(repo) = lower('${historyRepo}') and number in (${numbers})`
      )
    );
    if (stored >= published.length) return published;
    if (Date.now() >= deadline) {
      throw new Error(
        `${stored} of ${published.length} head rows (${numbers}) stored after ${waitMs} ms`
      );
    }
    await Bun.sleep(500);
  }
}

async function reconcileEvidenceOf(stack: Stack, manifest: Manifest): Promise<ReconcileEvidence> {
  const sized = manifest.history.pulls.sized;
  const where = `lower(repo) = lower('${manifest.history.repo}') and number = ${sized.number}`;
  const deadline = Date.now() + 180_000;
  let delivery = "";
  for (;;) {
    const head = (await storedHeadsOf(manifest.history, ["sized"], "head")).sized;
    delivery = await psql(
      databaseUrl,
      `select (attribution_whole_read_at is not null)::text || '|' || (attribution_title_keys is not null)::text from delivery_pull_requests where ${where}`
    );
    const read = head?.complete === true && head.marked && delivery === "true|true";
    if (read || Date.now() >= deadline) {
      break;
    }
    await Bun.sleep(1_000);
  }
  await Bun.sleep(2_000);
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  writeJson(join(stack.cell_dir, "pass.github-requests.json"), requests);
  const routes = objectOf(requests.routes);
  const requestsOf = (route: string, key: string | null) =>
    key === null ? 0 : (numberOf(objectOf(objectOf(routes[route])[key]).requests) ?? 0);
  const [marked = "", read = ""] = delivery.split("|");
  return {
    compare_pages: requestsOf("compare_history", sized.compare_key),
    delivery: delivery === "" ? null : { marked: marked === "true", read: read === "true" },
    head: (await storedHeadsOf(manifest.history, ["sized"], "head")).sized ?? null,
    lines: logLinesOf(readFileSync(stack.server_log, "utf8"))
      .filter(
        (line) =>
          line.msg === historyReadMessage &&
          textOf(line.repo).toLowerCase() === manifest.history.repo &&
          textOf(line.number) === String(sized.number)
      )
      .map((line) => ({
        calls: fieldNumber(line, "calls"),
        whole: line.whole === true || textOf(line.whole) === "true",
      })),
    list_pages: requestsOf("pull_commits", sized.key),
    pull_reads: requestsOf("pull", sized.key),
    want_pages: sized.pages,
  };
}

async function intakeWidthEvidenceOf(
  stack: Stack,
  manifest: Manifest,
  published: readonly PublishedEnvelope[]
): Promise<IntakeWidthEvidence> {
  const width = manifest.history.pulls.width;
  const announced = published.find((each) => each.name === "width")?.published_ms;
  if (announced === undefined) {
    throw new Error(`the cell published no envelope of #${width.number}`);
  }
  const row = await psql(
    databaseUrl,
    `select attribution_complete, round(extract(epoch from attribution_whole_read_at) * 1000) from pull_request_heads where lower(repo) = lower('${manifest.history.repo}') and number = ${width.number}`
  );
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  writeJson(join(stack.cell_dir, "intake.github-requests.json"), requests);
  const routes = objectOf(requests.routes);
  const pagesOf = (route: string, key: string | null) =>
    key === null ? 0 : Object.keys(objectOf(objectOf(objectOf(routes[route])[key]).pages)).length;
  const historyEnds = objectsOf(requests.log)
    .filter((entry) =>
      entry.route === "compare_history"
        ? entry.key === width.compare_key
        : (entry.route === "pull_commits" || entry.route === "pull") && entry.key === width.key
    )
    .map((entry) => numberOf(entry.t1) ?? 0)
    .filter((t1) => t1 > 0);
  const [complete = "", wholeRead = ""] = row.split("|");
  return {
    announced_ms: announced,
    compare_pages: pagesOf("compare_history", width.compare_key),
    compare_peak: numberOf(objectOf(requests.peak_in_flight).compare_history) ?? 0,
    complete: complete === "t",
    failed_read_errors: logLinesOf(readFileSync(stack.server_log, "utf8"))
      .filter(
        (line) =>
          diagnosticFields.failedReadMessages.some((message) => line.msg === message) &&
          textOf(line.repo).toLowerCase() === manifest.history.repo &&
          textOf(line.number) === String(width.number)
      )
      .map((line) => textOf(line.error)),
    last_history_ms: historyEnds.length === 0 ? null : Math.max(...historyEnds),
    list_pages: pagesOf("pull_commits", width.key),
    number: width.number,
    want_pages: width.pages,
    whole_read_ms: wholeRead === "" ? null : Number(wholeRead),
  };
}

async function historyMetricsOf(stack: Stack): Promise<Record<string, number>> {
  const response = await fetch(new URL("/metrics", stack.dispatch_url));
  const text = await response.text();
  if (!response.ok) {
    throw new Error(`GET /metrics answered ${response.status} ${text.slice(0, 300)}`);
  }
  writeFileSync(join(stack.cell_dir, "metrics.txt"), text);
  return githubCallsByInstallation(text, "commit_history");
}

async function awaitRateReading(stack: Stack, manifest: Manifest): Promise<number | null> {
  const first = numberOf(
    objectOf(objectOf(await fixture(stack, "GET", "/__fixture/requests")).rate_limit)
      .first_core_read_ms
  );
  if (first === null) return null;
  const installation = String(manifest.history.installation);
  while (Date.now() < first + rateReadingWithinMs) {
    const read = logLinesOf(readFileSync(stack.server_log, "utf8")).some(
      (line) =>
        line.msg === rateReadingMessage &&
        textOf(line.installation_id) === installation &&
        line.before_reset === true
    );
    if (read) break;
    await Bun.sleep(1_000);
  }
  return first;
}

function reconcileSeedSQL(manifest: Manifest): string {
  const history = historyCaseOf(manifest.history.issues);
  const sized = historyPullOf(history.pulls, "sized");
  const repo = manifest.history.repo;
  const url = `https://github.com/${repo}/pull/${sized.number}`;
  const actor = JSON.stringify({ id: session, kind: "session" });
  return [
    `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at) values ('${repo}', ${sized.number}, '${sized.head}', '${sized.head_ref}', 'main', 'merged', null, 'none', '${sized.title}', '${url}', '${sized.updated_at}', now(), 14, '${sized.merge_commit}', '${sized.merged_at}')`,
    `insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, merge_commit_sha) values ('${repo}', ${sized.number}, '${sized.title}', '${url}', 'octocat', '${sized.updated_at}', '${sized.merged_at}', '${sized.merge_commit}')`,
    `insert into delivery_settings (singleton, deploy_repo, deploy_workflow_path, production_job_names, pr_checks_workflow_path, population_authors, updated_by) values (true, '${repo}', '.github/workflows/deploy.yml', array['release'], '.github/workflows/checks.yml', array['octocat'], '${actor}'::jsonb)`,
    "delete from duty_passes where lease = 'delivery-reconcile' or starts_with(lease, 'delivery-reconcile/')",
  ].join("; ");
}

async function prepareColdRead(cold: ColdRead, stack: Stack, manifest: Manifest): Promise<void> {
  const { off_branch_commits: offBranch, title_credited: credited } = manifest.cold_read;
  const own = manifest.own;
  const offBranchRows = `repo = '${own}' and branch = 'main' and sha in (${offBranch.map((commit) => `'${commit}'`).join(", ")})`;
  const creditedRows = `lower(repo) = lower('${own}') and number in (${credited.join(", ")})`;
  if (cold === "expired") {
    const held = await psql(
      databaseUrl,
      `select count(*) from branch_commits where ${offBranchRows} and not on_branch`
    );
    if (held !== String(offBranch.length)) {
      throw new Error(
        `the template's read stored ${held} of the ${offBranch.length} answers that a commit off the default branch is not on it`
      );
    }
  }
  const statements = [
    "update commit_pull_reads set not_before = now() - interval '1 second'",
    `update branch_commits set checked_at = now() - interval '6 minutes' where ${offBranchRows}`,
  ];
  if (cold === "first") {
    statements.push(
      `update pull_request_heads set attribution_source = 'title_body' where ${creditedRows}`
    );
  }
  await psql(databaseUrl, statements.join("; "));
  if (cold !== "first") return;
  const titled = await psql(
    databaseUrl,
    `select count(*) from pull_request_heads where ${creditedRows} and issue_key = '${manifest.issue}' and attribution_source = 'title_body' and attribution_complete`
  );
  if (titled !== String(credited.length)) {
    throw new Error(
      `${titled} of the ${credited.length} merged pull requests are credited to ${manifest.issue} by title, complete`
    );
  }
  const repo = objectOf(parsedJson(JSON.stringify(manifest.github_seed[own] ?? null)));
  const pulls = objectOf(repo.pulls);
  for (const number of credited) {
    pulls[String(number)] = {
      ...objectOf(pulls[String(number)]),
      body: "Merged work.",
      head_ref: `work/merged-${number}`,
    };
  }
  await fixture(stack, "PATCH", `/__fixture/repos/${own}`, { pulls });
}

async function prepareReread(
  how: "pull-unproven" | "pull-merge",
  stack: Stack,
  manifest: Manifest
): Promise<void> {
  const number = manifest.targets.merged_reread;
  const row = `lower(repo) = lower('${manifest.own}') and number = ${number} and state = 'merged' and issue_key = '${manifest.issue}'`;
  const changed = await psql(
    databaseUrl,
    how === "pull-unproven"
      ? `with changed as (update pull_request_heads set attribution_source = 'title_body' where ${row} returning 1) select count(*) from changed`
      : `with changed as (update pull_request_heads set merged_at = null, attribution_rule = 1 where ${row} returning 1) select count(*) from changed`
  );
  if (changed !== "1") {
    throw new Error(
      `${manifest.own}#${number}, merged and credited to ${manifest.issue}, was changed in ${changed} rows for ${how}, want 1`
    );
  }
  const seed = objectOf(parsedJson(JSON.stringify(manifest.github_seed)));
  const seeded = objectOf(seed[manifest.own]);
  const commitPulls = Object.fromEntries(
    Object.entries(objectOf(seeded.commit_pulls)).map(([commit, numbers]) => [
      commit,
      (Array.isArray(numbers) ? numbers : []).filter((each) => each !== number),
    ])
  );
  await fixture(stack, "PATCH", `/__fixture/repos/${manifest.own}`, { commit_pulls: commitPulls });
}

async function prepareAppCall(stack: Stack, manifest: Manifest): Promise<string> {
  const installations = [
    ...Object.values(manifest.installations),
    manifest.history.installation,
  ].map(String);
  const routes = async () => objectOf((await fixture(stack, "GET", "/__fixture/requests")).routes);
  const answered = (route: JsonValue | undefined, key: string, status: number) =>
    (numberOf(objectOf(objectOf(objectOf(route)[key]).statuses)[String(status)]) ?? 0) > 0;
  const deadline = Date.now() + 60_000;
  for (;;) {
    const minted = (await routes()).access_token;
    const waiting = installations.filter((id) => !answered(minted, id, 201));
    if (waiting.length === 0) break;
    if (Date.now() >= deadline) {
      throw new Error(
        `the rate reading minted no token of installation ${waiting.join(", ")} within 60 s`
      );
    }
    await Bun.sleep(250);
  }
  await dispatchCall(stack.dispatch_url, "GET", issuePath(manifest.merged_only_issue, "/results"), {
    Authorization: `Bearer ${agentToken}`,
  });
  if (!answered((await routes()).installation, manifest.own, 200)) {
    throw new Error(
      `the read of ${manifest.merged_only_issue} looked up no installation of ${manifest.own}`
    );
  }
  return `before the fault was set, the rate reading had minted a token of each installation (${installations.join(", ")}) and a read of ${manifest.merged_only_issue} had looked up the installation of ${manifest.own}`;
}

async function beforeServer(id: string, stack: Stack): Promise<void> {
  const cell = cellsOf().find((each) => each.id === id);
  if (cell === undefined) throw new Error(`no cell ${id}`);
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const settings: Record<string, string> = {};
  if ((cell.server === "head" || cell.server === "before") && cell.history !== "reconcile") {
    settings.DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL = farReconcileInterval;
  }
  if (cell.history === "sized" && cell.server === "head") {
    await fixture(stack, "PUT", "/__fixture/rate_limit", { core_reset_after_s: 75 });
    settings.DISPATCH_TEST_RATE_READING_BEFORE_RESET = "10s";
  }
  if (cell.history === "reconcile") {
    await fixture(stack, "PUT", "/__fixture/delays", delaysOf(cell));
    await psql(databaseUrl, reconcileSeedSQL(manifest));
    settings.DISPATCH_TEST_RECONCILE_AT_START = "1";
  }
  const reread = cell.late ?? cell.diagnosis?.dependency;
  if (reread === "pull-unproven" || reread === "pull-merge") {
    await prepareReread(reread, stack, manifest);
  }
  if (cell.diagnosis?.dependency === "mint") {
    const { repo } = appCallOf("mint", cell.diagnosis.status, manifest);
    await fixture(stack, "PATCH", `/__fixture/repos/${repo}`, {
      token_lifetime_s: staleTokenLifetimeS,
    });
  }
  if (cell.coldRead !== undefined) await prepareColdRead(cell.coldRead, stack, manifest);
  for (const [name, value] of Object.entries(settings)) console.log(`${name}=${value}`);
}

async function seedPrior(stack: Stack): Promise<void> {
  const started = Date.now();
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const issues = manifest.history.issues;
  const seeded = manifest.history.pulls.seeded;
  const nats = await connect({ name: "results-many-heads-seed-prior", servers: stack.nats_url });
  await awaitDeliveryIntake(nats, 60_000, 250);
  await publishHistoryEnvelopes(nats, manifest, ["seeded"], 120_000);
  await nats.close();
  const stored = (await storedHeadsOf(manifest.history, ["seeded"], "prior")).seeded;
  if (stored?.issue !== issues.y_seeded || !stored.complete) {
    throw new Error(
      `the prior build stored ${historyRepo}#${seeded.number} as ${JSON.stringify(stored)}, want credited to ${issues.y_seeded} from its cut list, complete`
    );
  }
  await dispatchCall(stack.dispatch_url, "GET", issuePath(issues.x_seeded, "/results"), {
    Authorization: `Bearer ${agentToken}`,
  });
  const settled = await psql(
    databaseUrl,
    `select count(*) from commit_pull_reads where lower(repo) = lower('${historyRepo}') and sha = '${manifest.history.seeded_result}' and answered`
  );
  if (settled !== "1") {
    throw new Error(
      `the prior build's read of ${issues.x_seeded} settled no answer of ${historyRepo}@${manifest.history.seeded_result}'s pull requests`
    );
  }
  console.log(
    `seed-prior: the prior build credited ${historyRepo}#${seeded.number} to ${issues.y_seeded} from ${stored.source} and settled ${issues.x_seeded}'s result commit; ${Math.round((Date.now() - started) / 1000)} s`
  );
}

async function seedRead(stack: Stack): Promise<void> {
  const started = Date.now();
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const nats = await connect({ name: "results-many-heads-seed-read", servers: stack.nats_url });
  await awaitDeliveryIntake(nats, 60_000, 250);
  await nats.close();
  await Bun.sleep(1_000);
  await fixture(stack, "PUT", "/__fixture/delays", productionLatency);
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const logFrom = existsSync(stack.server_log) ? statSync(stack.server_log).size : 0;
  await dispatchCall(stack.dispatch_url, "GET", issuePath(manifest.issue, "/results"), {
    Authorization: `Bearer ${agentToken}`,
  });
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  writeJson(join(stack.cell_dir, "read.github-requests.json"), requests);
  const issuePrefix = `/issues/${encodeURIComponent(manifest.issue)}/`;
  const deadline = Date.now() + 10_000;
  let request: AccessLine | undefined;
  while (request === undefined && Date.now() < deadline) {
    request = accessLinesOf(stack.server_log, logFrom).find((line) =>
      line.path.includes(issuePrefix)
    );
    if (request === undefined) await Bun.sleep(250);
  }
  const calls = request?.db_calls ?? 0;
  const ms = request?.db_ms ?? null;
  if (request === undefined || calls === 0 || ms === null) {
    throw new Error(
      `the head's cold read of ${manifest.issue} wrote no request line counting its statements and their time within 10 s of its answer`
    );
  }
  const statementMs = ms / calls;
  const holdMs = Number(holdForStatementCost(statementMs).toFixed(3));
  const calibration = {
    db_calls: calls,
    db_ms: ms,
    elapsed_ms: request.elapsed_ms,
    github_calls: request.github_calls,
    hold_ms: holdMs,
    production_statement_ms: productionStatementMs,
    statement_ms: statementMs,
  };
  writeJson(join(workDir, "calibration.json"), calibration);
  writeJson(join(evidenceDir, "calibration.json"), calibration);
  console.log(
    `seed-read: the head's cold read of ${manifest.issue} took ${request.elapsed_ms} ms, ${calls} statements in ${ms} ms (${statementMs.toFixed(2)} ms each) and ${request.github_calls} GitHub calls; the delay proxy holds each chunk ${holdMs} ms each way, for ${productionStatementMs} ms a statement; ${Math.round((Date.now() - started) / 1000)} s`
  );
}

function heldInstallation(manifest: Manifest): number {
  return manifest.installations[manifest.own] ?? 0;
}

function rateLimitGate(manifest: Manifest): Record<string, unknown> {
  const installation = heldInstallation(manifest);
  const limit = primaryLimitOf(installation);
  return {
    body: limit.body,
    headers: { "retry-after": "600", ...limit.headers },
    installation,
    route: "commit_pulls",
    status: 403,
  };
}

async function releaseOnceHeld(stack: Stack, manifest: Manifest): Promise<string> {
  const scope = `installation:${heldInstallation(manifest)}`;
  const deadline = Date.now() + 45_000;
  let seen = "";
  while (Date.now() < deadline) {
    seen = await psql(
      databaseUrl,
      `select count(*) from github_rate_limits where scope = '${scope}' and until > now()`
    ).catch(
      (error: unknown) => `unread: ${error instanceof Error ? error.message : String(error)}`
    );
    if (seen === "1") break;
    await Bun.sleep(100);
  }
  await fixture(stack, "POST", "/__fixture/gate/release");
  return seen === "1"
    ? `the server recorded the hold of ${scope}, and the gate was released after it`
    : `the server recorded no hold of ${scope} within 45 s (${seen}); the gate was released anyway`;
}

const credentialWants: readonly CredentialWant[] = [
  { credential: "a read-only personal token", status: 200 },
  {
    code: "READ_ONLY_TOKEN",
    credential: "a read-only personal token on a write route",
    status: 403,
  },
  { credential: "the person's sign-in cookie", status: 200 },
  { credential: "no Authorization and no cookie", status: 401 },
  { credential: "an Authorization: Basic header", status: 401 },
  { credential: "an empty bearer", status: 401 },
  { credential: "the shared agent token", status: 200 },
  { credential: "a personal token of scope person", status: 200 },
  { credential: "a revoked personal token", status: 401 },
  { credential: "an unknown bearer", status: 401 },
  { credential: "a JWT-shaped bearer with no OIDC issuer", status: 401 },
  { code: "UNAUTHORIZED", credential: "a DPoP presentation with no broker", status: 401 },
];

async function credentialRows(stack: Stack, manifest: Manifest): Promise<CredentialRow[]> {
  const base = stack.dispatch_url;
  const origin = new URL(base).origin;
  const cookie = await devSignIn(base, person);
  const asPerson = (method: string, path: string, body?: Json) =>
    callJson(base, method, path, { Cookie: cookie, Origin: origin }, body);
  const mint = async (name: string, scopes: string[]) => {
    const minted = await asPerson("POST", "/api/v1/me/agent-tokens", { name, scopes });
    return { id: textOf(minted.id), token: textOf(minted.token) };
  };
  const writer = await mint("results-many-heads-person", ["person"]);
  const reader = await mint("results-many-heads-read", ["read"]);
  const revoked = await mint("results-many-heads-revoked", ["person"]);
  await asPerson("DELETE", `/api/v1/me/agent-tokens/${encodeURIComponent(revoked.id)}`);
  const counts = async () => {
    const [heads = 0, branches = 0, events = 0] = (
      await psql(
        databaseUrl,
        "select (select count(*) from pull_request_heads) || '|' || (select count(*) from branch_commits) || '|' || (select count(*) from events)"
      )
    )
      .split("|")
      .map(Number);
    return { branch_commits: branches, events, pull_request_heads: heads };
  };
  const results = issuePath(manifest.issue, "/results");
  const ask = async (
    credential: string,
    headers: Record<string, string>,
    write?: { readonly path: string; readonly body: string }
  ): Promise<CredentialRow> => {
    const method = write === undefined ? "GET" : "POST";
    const path = write?.path ?? results;
    const response = await fetch(new URL(path, stack.proxy_url), {
      body: write?.body,
      headers,
      method,
    });
    const text = await response.text();
    let code = "";
    if (!response.ok) {
      try {
        code = textOf(objectOf(parsedJson(text)).code);
      } catch {
        code = "";
      }
    }
    return { code, credential, request: `${method} ${path}`, status: response.status };
  };
  const before = await counts();
  const readOnly = await ask("a read-only personal token", {
    Authorization: `Bearer ${reader.token}`,
  });
  const rows: CredentialRow[] = [
    { ...readOnly, counts_after: await counts(), counts_before: before },
  ];
  rows.push(
    await ask(
      "a read-only personal token on a write route",
      { Authorization: `Bearer ${reader.token}`, "Content-Type": "application/json" },
      {
        body: JSON.stringify({ body: "A read-only token writes nothing." }),
        path: issuePath(manifest.issue, "/comments"),
      }
    ),
    await ask("the person's sign-in cookie", { Cookie: cookie }),
    await ask("no Authorization and no cookie", {}),
    await ask("an Authorization: Basic header", { Authorization: "Basic cmVzdWx0czpyZWFk" }),
    await ask("an empty bearer", { Authorization: "Bearer " }),
    await ask("the shared agent token", { Authorization: `Bearer ${agentToken}` }),
    await ask("a personal token of scope person", { Authorization: `Bearer ${writer.token}` }),
    await ask("a revoked personal token", { Authorization: `Bearer ${revoked.token}` }),
    await ask("an unknown bearer", { Authorization: `Bearer ${randomBytes(24).toString("hex")}` }),
    await ask("a JWT-shaped bearer with no OIDC issuer", {
      Authorization: `Bearer ${jwtShaped({ alg: "RS256" }, { sub: "results-many-heads" })}`,
    }),
    await ask("a DPoP presentation with no broker", {
      Authorization: "DPoP a-token-nobody-here-decides",
      DPoP: jwtShaped({ typ: "dpop+jwt", alg: "ES256" }, {}),
    })
  );
  return rows;
}

function jwtShaped(header: Record<string, string>, claims: Record<string, string>): string {
  const part = (value: object) => Buffer.from(JSON.stringify(value)).toString("base64url");
  return `${part(header)}.${part(claims)}.${Buffer.from("signature").toString("base64url")}`;
}

interface HistoryEvidence {
  readonly envelopes: readonly PublishedEnvelope[];
  readonly rows_after_intake: Readonly<Record<string, StoredHead | null>>;
  readonly rows: Readonly<Record<string, StoredHead | null>>;
  readonly metrics: Readonly<Record<string, number>> | null;
  readonly first_core_read_ms: number | null;
  readonly reconcile: ReconcileEvidence | null;
  readonly intake_width: IntakeWidthEvidence | null;
}

interface StoredCell {
  readonly id: string;
  readonly plan: string;
  readonly server: {
    readonly label: ServerLabel;
    readonly commit: string;
    readonly sha256: string;
  };
  readonly delay_ms: number;
  readonly delays_set: readonly Readonly<Record<string, unknown>>[];
  readonly fault: FaultName | null;
  readonly faults_set: readonly Record<string, unknown>[];
  readonly gate_set: Record<string, unknown> | null;
  readonly cpus: number;
  readonly judge: Judge;
  readonly reads: readonly ReadRecord[];
  readonly credentials: readonly CredentialRow[];
  readonly history: HistoryEvidence | null;
  readonly diagnosed: readonly DiagnosedRead[];
  readonly cold_read: ColdReadFigures | null;
  readonly notes: readonly string[];
  readonly problems: readonly string[];
  readonly ok: boolean;
}

function cellDirOf(id: string): string {
  return join(evidenceDir, "cells", id);
}

function loadCell(id: string): StoredCell | undefined {
  const file = join(cellDirOf(id), "cell.json");
  return existsSync(file) ? readOwn<StoredCell>(file) : undefined;
}

function firstReadOf(id: string): LoadedRead | undefined {
  const record = loadCell(id)?.reads[0];
  return record === undefined ? undefined : loadRead(cellDirOf(id), record);
}

function contentProblems(read: ReadSpec, answer: JsonValue, manifest: Manifest): string[] {
  if (read.issue === "merged_only") return mergedOnlyHealthyProblems(answer, manifest);
  if (read.form === "at-open") return atAnswerProblems(answer, manifest.at_open);
  if (read.form === "at-none") return atAnswerProblems(answer, manifest.at_none);
  if (read.form === "v2") return [];
  return defaultAnswerProblems(answer, manifest);
}

let recordedGithubOrigins: readonly string[] | undefined;
function githubOrigins(): readonly string[] {
  if (recordedGithubOrigins === undefined) {
    const cells = join(evidenceDir, "cells");
    const files = [
      join(evidenceDir, "seed", "stack.json"),
      ...(existsSync(cells) ? readdirSync(cells).map((id) => join(cells, id, "stack.json")) : []),
    ];
    const origins = new Set<string>();
    for (const file of files) {
      if (existsSync(file)) origins.add(new URL(readOwn<Stack>(file).github_url).origin);
    }
    recordedGithubOrigins = [...origins].sort();
  }
  return recordedGithubOrigins;
}

function answerDiff(
  got: JsonValue,
  want: JsonValue,
  limit = 20,
  origins = githubOrigins()
): string[] {
  const compared = withoutFieldsTheOracleLacks(got, want);
  return jsonDiff(
    normalizeAnswer(compared, origins).value,
    normalizeAnswer(want, origins).value,
    limit
  );
}

function printedDiff(got: string, want: string, origins = githubOrigins()): string[] {
  return textDiff(
    normalizeText(printedWithoutFieldsTheOracleLacks(got, want), origins).value,
    normalizeText(want, origins).value
  );
}

function equalityProblems(
  read: LoadedRead,
  want: LoadedRead,
  wantId: string,
  file: string
): string[] {
  const problems: string[] = [];
  const lines: string[] = [];
  const got = answerOf(read);
  const oracle = answerOf(want);
  if (oracle === undefined) problems.push(`${wantId} holds no complete answer to compare with`);
  else if (got !== undefined) {
    const diff = answerDiff(got, oracle);
    if (diff.length > 0)
      problems.push(`the answer differs from ${wantId}'s: ${diff.slice(0, 3).join("; ")}`);
    lines.push(...diff.map((line) => `answer ${line}`));
  }
  if (read.record.form !== "v2") {
    const diff = printedDiff(read.stdout, want.stdout);
    if (diff.length > 0)
      problems.push(`the printed text differs from ${wantId}'s: ${diff.slice(0, 2).join("; ")}`);
    lines.push(...diff.map((line) => `text ${line}`));
  }
  if (lines.length > 0) writeFileSync(file, `${lines.join("\n")}\n`);
  return problems;
}

function githubRequestsOf(cellDir: string, record: ReadRecord): JsonObject {
  return objectOf(parsedJson(readFileSync(join(cellDir, record.github.file), "utf8")));
}

function routesOf(cellDir: string, record: ReadRecord): JsonObject {
  return objectOf(githubRequestsOf(cellDir, record).routes);
}

function boundProblems(
  read: LoadedRead,
  routes: JsonObject,
  once: boolean,
  fed: boolean
): string[] {
  const problems: string[] = [];
  const printed = read.stderr.trim() || read.stdout.trim();
  if (read.record.code !== 0) {
    problems.push(`${read.record.command} exited ${read.record.code}: ${printed.slice(0, 300)}`);
  }
  if (read.record.wall_ms >= clientBoundMs) {
    problems.push(`it took ${read.record.wall_ms} ms, past the client's ${clientBoundMs}`);
  }
  if (answerOf(read) === undefined) problems.push("its client got no complete 200 answer");
  const listed = Object.keys(objectOf(routes.check_runs));
  if (fed && listed.length > 0) {
    problems.push(
      `it asked GitHub for the check runs of ${listed.join(", ")}, where the head build reads CI only from Dispatch's CI record`
    );
  }
  if (once) problems.push(...oncePerKeyProblems(routes));
  return problems;
}

function linkedHeadsProblems(
  dir: string,
  reads: readonly ReadRecord[],
  manifest: Manifest
): string[] {
  const judged = new Map<string, ReadRecord>();
  for (const read of reads) {
    if (read.issue === "main" && read.form !== "at-open" && read.form !== "at-none") {
      judged.set(read.github.file, read);
    }
  }
  return [...judged].flatMap(([file, read]) =>
    linkedHeadReadProblems(routesOf(dir, read), manifest.targets.linked_heads).map(
      (problem) => `${file}: ${problem}`
    )
  );
}

const commitOf = (key: string) => key.slice(key.indexOf("@") + 1);

function heldCommits(routes: JsonObject, record: ReadRecord, manifest: Manifest): Set<string> {
  const asked = objectOf(routes.commit_pulls);
  const commits = new Set<string>();
  if (record.github.gate_fired_key !== null) commits.add(commitOf(record.github.gate_fired_key));
  const unannounced = commitOf(manifest.targets.unannounced_head);
  const beforeMerge = new Set(
    manifest.checks.filter((check) => check.when === "before_merge").map((check) => check.id)
  );
  for (const result of manifest.recorded) {
    if (result.issue !== "main" || result.repo !== manifest.own) continue;
    if (!beforeMerge.has(result.check)) continue;
    const discovered = result.stands === "other_commit" || result.commit === unannounced;
    if (discovered && asked[`${manifest.own}@${result.commit}`] === undefined) {
      commits.add(result.commit);
    }
  }
  return commits;
}

function linkedResultsOf(manifest: Manifest): Map<string, string> {
  return new Map(
    manifest.recorded
      .filter((each) => each.repo !== manifest.own)
      .map((each) => [each.id, each.repo])
  );
}

function failedDiscoveryRuleOf(
  fault: FaultName | undefined,
  manifest: Manifest,
  held: ReadonlySet<string> = new Set()
): FailedDiscoveryRule {
  const t = manifest.targets;
  const linkedResults = linkedResultsOf(manifest);
  if (fault === "5b2") {
    const installation = heldInstallation(manifest);
    const repos = new Set(
      Object.entries(manifest.installations)
        .filter(([, each]) => each === installation)
        .map(([repo]) => repo)
    );
    return {
      commits: held,
      freeSubjects: ["c-ci"],
      linkedResults,
      looseBranchChecks: true,
      own: manifest.own,
      repos,
      unreadCI: new Set(),
    };
  }
  const keys: readonly string[] =
    fault === "5c"
      ? t.closed_history
      : fault === "5a" || fault === "5b" || fault === "5i"
        ? [t.unannounced_head]
        : [];
  return {
    commits: new Set(keys.map(commitOf)),
    freeSubjects: [],
    linkedResults,
    looseBranchChecks: false,
    own: manifest.own,
    repos: new Set(keys.map((key) => key.slice(0, key.indexOf("@")))),
    unreadCI: new Set(),
  };
}

function readFailedWordsRuleOf(
  fault: FaultName | undefined,
  manifest: Manifest
): ReadFailedWordsRule {
  const failed = failedDiscoveryRuleOf(fault, manifest).repos;
  return {
    answered: manifest.linked.filter((repo) => !failed.has(repo)),
    check: "h-selectors",
    heads: manifest.open_heads.filter((each) => each.announced).length,
  };
}

function faultProblems(
  fault: FaultName,
  read: LoadedRead,
  firstRead: LoadedRead,
  routes: JsonObject,
  oracle: JsonValue | undefined,
  base: JsonValue | undefined,
  manifest: Manifest
): string[] {
  const answer = answerOf(read);
  if (answer === undefined) return [];
  const t = manifest.targets;
  if (fault === "5g") return mergedOnlyFaultProblems(answer, manifest);
  if (fault === "5f") {
    const problems = unreadAttributionProblems(answer);
    const first = answerOf(firstRead);
    if (read !== firstRead && first !== undefined) {
      const diff = answerDiff(answer, first);
      if (diff.length > 0)
        problems.push(`the second read differs from the first: ${diff.slice(0, 3).join("; ")}`);
    }
    return problems;
  }
  if (fault === "5e") {
    const problems: string[] = [];
    if (oracle === undefined) problems.push("the oracle holds no complete answer to compare with");
    else {
      const diff = answerDiff(answer, oracle);
      if (diff.length > 0)
        problems.push(
          `the head's answer differs from the oracle's: ${diff.slice(0, 3).join("; ")}`
        );
    }
    if (
      !checksOfAnswer(answer).some((check) => check.block_id === "c-ci" && passOf(check) === "yes")
    ) {
      problems.push(
        "c-ci's pass does not stand, though the check-runs fault touches no read of the head"
      );
    }
    return problems;
  }
  if (fault === "5d") {
    const problems: string[] = [];
    if (base === undefined) problems.push("the base cell holds no complete answer to compare with");
    else {
      const diff = answerDiff(answer, base);
      if (diff.length > 0)
        problems.push(`the head's answer differs from the base's: ${diff.slice(0, 3).join("; ")}`);
    }
    const branchChecks = checksOfAnswer(answer).filter(
      (each) => each.block_id === "c-after" || each.block_id === "c-default"
    );
    for (const check of branchChecks) {
      if (objectsOf(check.results).some((result) => standsOf(result).startsWith("other_commit"))) {
        problems.push(
          `${textOf(check.block_id)}: a result stands other_commit while its comparison failed`
        );
      }
    }
    const unknown = branchChecks
      .flatMap((check) => objectsOf(check.results))
      .some((result) => standsOf(result).startsWith("unknown"));
    if (!unknown)
      problems.push("no branch check's result is unknown, so the compare fault reached no read");
    return problems;
  }
  if (fault === "5i" && read.record.form === "at-open") {
    return atAnswerProblems(answer, manifest.at_open);
  }
  if (oracle === undefined) return [];
  if (fault === "5b2") {
    const problems: string[] = [];
    if (read.record.github.gate_fired_key === null) {
      problems.push(
        "the gate never fired: no commit-pulls request was made under the own installation"
      );
    }
    if (read.record.github.after_release > 0) {
      problems.push(
        `${read.record.github.after_release} requests under the held installation were sent after its hold was recorded`
      );
    }
    const held = heldCommits(routes, read.record, manifest);
    return problems.concat(
      failedDiscoveryProblems(answer, oracle, failedDiscoveryRuleOf(fault, manifest, held))
    );
  }
  const keys = fault === "5c" ? t.closed_history : [t.unannounced_head];
  const problems = failedDiscoveryProblems(answer, oracle, failedDiscoveryRuleOf(fault, manifest));
  const want = fault === "5a" ? 3 : 1;
  const asked = objectOf(routes.commit_pulls);
  for (const key of keys) {
    const requests = numberOf(objectOf(asked[key]).requests) ?? 0;
    if (requests !== want) {
      problems.push(`commit_pulls ${key}: ${requests} requests, want ${want}, one fetch`);
    }
  }
  if (fault === "5i" && (read.record.form === "full" || read.record.form === "brief")) {
    problems.push(
      ...headReadFailedWordsProblems(answer, read.stdout, readFailedWordsRuleOf(fault, manifest))
    );
  }
  return problems;
}

function walkProblems(
  routes: JsonObject,
  history: HistoryManifest,
  names: readonly HistoryPullName[]
): string[] {
  const problems: string[] = [];
  const pagesOf = (route: string, key: string | null) =>
    key === null ? [] : Object.keys(objectOf(objectOf(objectOf(routes[route])[key]).pages));
  for (const name of names) {
    const pull = history.pulls[name];
    const compared = pagesOf("compare_history", pull.compare_key).length;
    const listed = pagesOf("pull_commits", pull.key).length;
    if (compared !== pull.pages) {
      problems.push(`#${pull.number}: ${compared} compare pages read, want ${pull.pages}`);
    }
    if (listed !== 3) problems.push(`#${pull.number}: ${listed} list pages read, want 3`);
  }
  return problems;
}

function diagnosedOf(
  read: LoadedRead,
  name: string,
  target?: DiagnosedTarget,
  earlier?: string
): DiagnosedRead {
  return {
    earlier,
    log_id: read.record.request?.log_id ?? "",
    name,
    not_known: notKnownChecks(answerOf(read) ?? null),
    target,
  };
}

function serverLinesOf(dir: string): LogFields[] {
  const log = join(dir, "logs", "dispatch.log");
  return existsSync(log) ? logLinesOf(readFileSync(log, "utf8")) : [];
}

interface AppCallEvidence {
  readonly planted: AppCallFault;
  readonly requests: JsonObject;
  readonly failed: ReadonlySet<string>;
}

function appCallEvidenceOf(
  call: AppCall,
  status: number,
  dir: string,
  record: ReadRecord,
  manifest: Manifest
): AppCallEvidence {
  const planted = appCallOf(call, status, manifest);
  const requests = githubRequestsOf(dir, record);
  const failed = new Set([planted.repo]);
  if (planted.rule.limit) {
    const looked = objectOf(objectOf(requests.routes).installation);
    for (const repo of manifest.linked) {
      if (looked[repo] === undefined) failed.add(repo);
    }
  }
  return { failed, planted, requests };
}

function appCallAnswerProblems(
  answer: JsonValue,
  oracle: JsonValue,
  failed: ReadonlySet<string>,
  manifest: Manifest
): string[] {
  const checks = manifest.checks.filter((check) => check.issue === "main");
  const problems = [
    ...readFailedProblems(
      answer,
      checks.filter((check) => check.when === "before_merge").map((check) => check.id)
    ),
    ...failedDiscoveryProblems(answer, oracle, {
      commits: new Set(),
      freeSubjects: [],
      linkedResults: linkedResultsOf(manifest),
      looseBranchChecks: false,
      own: manifest.own,
      repos: failed,
      unreadCI: failed,
    }),
  ];
  for (const { id } of checks.filter((check) => check.when !== "before_merge")) {
    const diff = answerDiff(checkOf(answer, id), checkOf(oracle, id));
    if (diff.length > 0) {
      problems.push(
        `${id}: answers otherwise than the oracle, though it rests on no read the failure reached: ${diff.slice(0, 3).join("; ")}`
      );
    }
  }
  return problems;
}

function appCallVerdict(
  call: AppCall,
  status: number,
  oracleId: string,
  dir: string,
  read: LoadedRead,
  manifest: Manifest
): { problems: string[]; notes: string[] } {
  const { failed, planted, requests } = appCallEvidenceOf(call, status, dir, read.record, manifest);
  const { rule } = planted;
  const counts = objectOf(objectOf(objectOf(requests.routes)[rule.route])[rule.key]);
  const oracleRead = firstReadOf(oracleId);
  const oracle = oracleRead === undefined ? undefined : answerOf(oracleRead);
  const answer = answerOf(read);
  const problems = [
    ...answerBoundProblems(read.record.request?.elapsed_ms ?? null),
    ...appCallRetryProblems(requests, rule),
  ];
  if (oracle === undefined) problems.push(`${oracleId} holds no complete answer to judge against`);
  else if (answer !== undefined) {
    problems.push(...appCallAnswerProblems(answer, oracle, failed, manifest));
  }
  return {
    notes: [
      `${rule.route} ${rule.key}: ${numberOf(counts.requests) ?? 0} requests, by status ${JSON.stringify(counts.statuses ?? {})}; the read asks for the token of ${planted.repo} at most ${rule.asks} times`,
      `the repositories whose reads the failure reached: ${[...failed].join(", ")}`,
    ],
    problems,
  };
}

function hangVerdict(
  hang: Hang,
  dir: string,
  read: LoadedRead,
  fed: boolean
): { problems: string[]; notes: string[]; diagnosed: DiagnosedRead } {
  const routes = routesOf(dir, read.record);
  const lines = serverLinesOf(dir);
  const diagnosed = diagnosedOf(read, "read");
  const answer = answerOf(read);
  const { key: hungKey, route } = hang.faults[0] ?? { key: null, route: "" };
  const hung = Object.entries(objectOf(routes[route]))
    .filter(([key]) => hungKey === undefined || hungKey === null || key === hungKey)
    .map(([key, counts]) => `${key} ${JSON.stringify(objectOf(counts).statuses)}`);
  const problems = [
    ...boundProblems(read, routes, true, fed),
    ...historyPeakProblems(read.record.github.peak_compare_history_in_flight, {
      atMost: resultsReadCallCap,
    }),
    ...answerBoundProblems(read.record.request?.elapsed_ms ?? null),
    ...(answer === undefined ? [] : readFailedProblems(answer, hang.checks)),
    ...diagnosticsProblems(lines, [diagnosed]),
    ...hungCauseProblems(lines, diagnosed.log_id, hang.causes),
  ];
  const causes = causeLinesOf(lines, diagnosed.log_id);
  const notes = [
    `request line: elapsed_ms ${read.record.request?.elapsed_ms ?? "none"}, log_id ${diagnosed.log_id || "none"}; the client's own time ${read.record.wall_ms} ms`,
    `the hung route ${route}, its keys asked and their answers by status (0 for none): ${hung.join("; ") || "none"}`,
    ...causes.map(
      (line) =>
        `cause line: ${textOf(line.dependency)} of ${textOf(line.repo)}: ${textOf(line.error).slice(0, 200)}`
    ),
  ];
  return { diagnosed, notes, problems };
}

function historyVerdict(
  cell: Cell,
  dir: string,
  loaded: readonly LoadedRead[],
  manifest: Manifest,
  evidence: HistoryEvidence | null
): { problems: string[]; notes: string[]; diagnosed: DiagnosedRead[] } {
  const problems: string[] = [];
  const notes: string[] = [];
  const diagnosed: DiagnosedRead[] = [];
  const h = manifest.history;
  const lines = serverLinesOf(dir);
  const control = cell.judge.kind === "history-control";
  const answers = loaded.map((read) => answerOf(read) ?? null);
  const [first] = loaded;
  const firstAnswer = answers[0] ?? null;
  const checkOfRole = (answer: JsonValue, role: HistoryRole) =>
    checkOf(answer, h.checks[role]?.[0] ?? "");
  const pullOf = (name: HistoryPullName) => ({
    head: h.pulls[name].head,
    number: h.pulls[name].number,
    repo: h.repo,
  });
  const pagesOf = (read: LoadedRead, route: string, key: string | null) =>
    Object.keys(objectOf(objectOf(objectOf(routesOf(dir, read.record)[route])[key ?? ""]).pages));
  const credits = (
    name: HistoryPullName,
    issue: string,
    whole: boolean,
    when: "after the reads" | "after the intake"
  ): string[] => {
    const stored = when === "after the intake" ? evidence?.rows_after_intake : evidence?.rows;
    const row = stored?.[name];
    const number = h.pulls[name].number;
    const want = issue === "" ? "nobody" : issue;
    if (row === null || row === undefined) return [`#${number} has no head row ${when}`];
    if (row.issue !== issue) {
      return [
        `#${number} credits ${row.issue || "nobody"} from ${row.source} ${when}, want ${want}`,
      ];
    }
    if (whole && !(row.complete && row.marked)) {
      return [
        `#${number} credits ${want} ${when}, ${row.complete ? "complete" : "incomplete"}${row.marked ? " with" : " without"} a whole read's marker, want complete with one`,
      ];
    }
    return [];
  };
  const timingOf = (read: LoadedRead): HistoryTiming => {
    const answer = read.record.answers.at(-1);
    return {
      end: answer?.t_end ?? null,
      last_history_end: read.record.github.last_history_end,
      start: answer?.t0 ?? null,
    };
  };
  const timed = (read: LoadedRead) => {
    const { end, last_history_end: last, start } = timingOf(read);
    if (start !== null) {
      notes.push(
        `the last history page ended ${last === null ? "never" : `${last - start} ms`} after the request started, which ended ${end === null ? "never" : `${end - start} ms`} after it`
      );
    }
    return historyTimingProblems(timingOf(read), clientBoundMs);
  };

  for (const [index, read] of loaded.entries()) {
    const request = read.record.request;
    notes.push(
      `read ${index + 1}: log_id ${request?.log_id || "none"}, github_calls ${request?.github_calls ?? "none"}, github_history_calls ${request?.github_history_calls ?? "none"}; the fake served ${read.record.github.history_calls} history calls, and compare_history peaked at ${read.record.github.peak_compare_history_in_flight} in flight`
    );
    if (control) {
      if (answerOf(read) === undefined) {
        problems.push(`read ${index + 1}: the prior build gave no complete answer`);
      }
      continue;
    }
    const once = cell.concurrent !== true;
    const routes = routesOf(dir, read.record);
    const appCall = cell.diagnosis !== undefined && isAppCall(cell.diagnosis.dependency);
    problems.push(
      ...boundProblems(
        read,
        appCall ? withoutAppRoutes(routes) : routes,
        once,
        feedsCIRecord(cell)
      ).map((problem) => `read ${index + 1}: ${problem}`)
    );
    if (once) {
      problems.push(
        ...historyPeakProblems(read.record.github.peak_compare_history_in_flight, {
          atMost: resultsReadCallCap,
        })
      );
    }
  }

  switch (cell.history) {
    case "merged31": {
      for (const id of h.checks.merged31 ?? []) {
        const pass = passOf(checkOf(firstAnswer, id));
        if (control && !pass.startsWith("unknown")) {
          problems.push(
            `${id}: a pass stands ${pass || "nothing"} at the prior build, want not known`
          );
        }
        if (!control && pass !== "yes") problems.push(`${id}: a pass stands ${pass}, want yes`);
      }
      if (control || first === undefined) break;
      const unknown = notKnownChecks(firstAnswer);
      if (unknown.length > 0) problems.push(`not known: ${unknown.join(", ")}`);
      problems.push(
        ...historyPeakProblems(first.record.github.peak_compare_history_in_flight, { atLeast: 2 }),
        ...timed(first),
        ...walkProblems(routesOf(dir, first.record), h, ["long_a", "long_b", "long_c", "sized"]),
        ...historyStopProblems(lines)
      );
      break;
    }
    case "sized": {
      if (first === undefined) break;
      const unknown = notKnownChecks(firstAnswer);
      if (unknown.length > 0) problems.push(`not known: ${unknown.join(", ")}`);
      const result = objectsOf(checkOfRole(firstAnswer, "sized").results).find(
        (each) => each.commit_sha === h.sized_result
      );
      if (result === undefined || standsOf(result) !== "other_commit") {
        problems.push(
          `the result at ${h.sized_result.slice(0, 12)} stands ${result === undefined ? "nowhere" : standsOf(result)}, want other_commit: the sized pull request credits nobody`
        );
      }
      problems.push(
        ...timed(first),
        ...walkProblems(routesOf(dir, first.record), h, ["sized"]),
        ...historyStopProblems(lines)
      );
      const want = 3 + 1 + h.pulls.sized.pages;
      const counted = first.record.request?.github_history_calls ?? null;
      if (counted !== first.record.github.history_calls || counted !== want) {
        problems.push(
          `the request line counts github_history_calls=${counted ?? "none"} and the fake served ${first.record.github.history_calls} history calls, want ${want} each: 3 list pages, the read of the pull request and ${h.pulls.sized.pages} compare pages`
        );
      }
      const metered = evidence?.metrics?.[String(h.installation)] ?? 0;
      notes.push(
        `/metrics counts commit_history calls by installation: ${JSON.stringify(evidence?.metrics ?? {})}`
      );
      if (metered < (counted ?? 0)) {
        problems.push(
          `envoy_dispatch_github_requests_total{caller="commit_history",installation="${h.installation}"} is ${metered}, fewer than the request line's ${counted}`
        );
      }
      problems.push(
        ...rateReadingProblems(lines, {
          firstCoreReadMs: evidence?.first_core_read_ms ?? null,
          historyCalls: counted ?? 0,
          installation: h.installation,
          withinMs: rateReadingWithinMs,
        })
      );
      break;
    }
    case "reconcile": {
      const pass = evidence?.reconcile ?? null;
      if (pass === null) problems.push("the cell kept nothing of the reconcile's pass");
      else {
        notes.push(`the pass: ${JSON.stringify(pass)}`);
        problems.push(...reconcileProblems(pass));
      }
      break;
    }
    case "read-through":
    case "intake": {
      const cases = [
        { cut: h.issues.held_newest, name: "a3", role: "y3", whole: h.issues.y3 },
        { cut: "", name: "a4", role: "y4", whole: h.issues.y4 },
        { cut: h.issues.x5, name: "a5", role: "x5", whole: h.issues.x5 },
        { cut: h.issues.held_newest, name: "a7", role: "y7", whole: h.issues.y7 },
      ] as const;
      for (const [index, each] of cases.slice(0, loaded.length).entries()) {
        const pass = passOf(checkOfRole(answers[index] ?? null, each.role));
        const credited = control ? each.cut : each.whole;
        const agrees = each.cut === each.whole;
        if ((!control || agrees) && pass !== "yes") {
          problems.push(`${each.role}: a pass stands ${pass || "nothing"}, want yes`);
        }
        if (control && !agrees && pass === "yes") {
          problems.push(
            `${each.role}: a pass stands yes at the prior build, which credits #${h.pulls[each.name].number} to ${credited || "nobody"} from its cut list`
          );
        }
        problems.push(...credits(each.name, credited, !control, "after the reads"));
        if (cell.history === "intake") {
          problems.push(...credits(each.name, credited, !control, "after the intake"));
        }
      }
      const a7 = loaded[3];
      if (cell.history === "read-through" && !control && a7 !== undefined) {
        const statuses = objectOf(
          objectOf(objectOf(routesOf(dir, a7.record).compare_history)[h.pulls.a7.compare_key ?? ""])
            .statuses
        );
        if ((numberOf(statuses["200"]) ?? 0) === 0) {
          problems.push(
            `#${h.pulls.a7.number}'s compare, whose page 1 passes 1 MiB, answered no page 200`
          );
        }
      }
      break;
    }
    case "a10": {
      if (first === undefined) break;
      const check = checkOfRole(firstAnswer, "y10");
      const a10 = h.pulls.a10;
      if (!passOf(check).startsWith("unknown")) {
        problems.push(
          `y10: a pass stands ${passOf(check)}, want not known: #${a10.number} may be y10's`
        );
      }
      const result = objectsOf(check.results).find((each) => each.commit_sha === a10.head);
      if (result === undefined || !standsOf(result).startsWith("unknown")) {
        problems.push(
          `the result at #${a10.number}'s head stands ${result === undefined ? "nowhere" : standsOf(result)}, want unknown`
        );
      }
      const a10Row = evidence?.rows.a10 ?? null;
      if (a10Row === null || a10Row.complete) {
        problems.push(
          `#${a10.number}'s head row is ${a10Row === null ? "not stored" : "complete"}, want stored incomplete: its compare's total passes ${maxHistoryCommits} commits`
        );
      }
      const pages = pagesOf(first, "compare_history", a10.compare_key);
      if (pages.join(",") !== "1") {
        problems.push(
          `#${a10.number}'s compare was read at pages ${pages.join(",") || "none"}, want page 1 alone`
        );
      }
      diagnosed.push(
        diagnosedOf(first, "read", { names: { number: String(a10.number) }, repo: h.repo })
      );
      break;
    }
    case "closed-a8":
    case "closed-a10": {
      const unknown = notKnownChecks(firstAnswer);
      if (unknown.length > 0) {
        problems.push(
          `not known: ${unknown.join(", ")}, where a closed pull request whose history is incomplete changes no comparison`
        );
      }
      const beside = cell.judge.kind === "history" ? cell.judge.beside : undefined;
      const besideRead = beside === undefined ? undefined : firstReadOf(beside);
      const besideAnswer = besideRead === undefined ? undefined : answerOf(besideRead);
      if (besideAnswer === undefined) {
        problems.push(`${beside} holds no complete answer to compare with`);
      } else if (firstAnswer !== null) {
        const diff = answerDiff(firstAnswer, besideAnswer);
        if (diff.length > 0) {
          problems.push(`the answer differs from ${beside}'s: ${diff.slice(0, 3).join("; ")}`);
        }
      }
      break;
    }
    case "seeded-x": {
      const named = namesPullHead(checkOfRole(firstAnswer, "x_seeded"), pullOf("seeded"));
      const seeded = h.pulls.seeded;
      if (control) {
        if (named.basis) {
          problems.push(
            `x_seeded compares with #${seeded.number} at the prior build, which credits it to ${h.issues.y_seeded} from its cut list`
          );
        }
        break;
      }
      if (!named.basis || !named.subject) {
        problems.push(
          `x_seeded's check names #${seeded.number} at its head as ${named.basis ? "a basis but no subject" : "no basis"}, want both: its whole history credits x_seeded`
        );
      }
      problems.push(...credits("seeded", h.issues.x_seeded, true, "after the reads"));
      if (first === undefined) break;
      const routes = routesOf(dir, first.record);
      const pulls = objectOf(routes.commit_pulls);
      const fetched = numberOf(objectOf(pulls[`${h.repo}@${h.seeded_result}`]).fetches) ?? 0;
      if (fetched !== 1) {
        problems.push(
          `the read fetched the pull requests of ${h.seeded_result.slice(0, 12)} ${fetched} times, want once: the prior build's settled answer holds off no read`
        );
      }
      if (pagesOf(first, "compare_history", seeded.compare_key).length === 0) {
        problems.push(`the read read no page of #${seeded.number}'s history`);
      }
      break;
    }
    case "seeded-y": {
      const check = checkOfRole(firstAnswer, "y_seeded");
      const pass = passOf(check);
      const seeded = h.pulls.seeded;
      if (control) {
        if (pass !== "yes") {
          problems.push(
            `y_seeded: a pass stands ${pass || "nothing"} at the prior build, want yes from the cut list's credit of #${seeded.number}`
          );
        }
        break;
      }
      if (pass === "yes") {
        problems.push("y_seeded: a pass stands yes, which only the cut list's credit gives");
      }
      if (namesPullHead(check, pullOf("seeded")).basis) {
        problems.push(
          `y_seeded compares with #${seeded.number}, which only its cut list credits to it`
        );
      }
      problems.push(...credits("seeded", h.issues.x_seeded, true, "after the reads"));
      break;
    }
    case "claim": {
      const [a, b] = loaded;
      if (a === undefined || b === undefined) {
        problems.push("the cell holds no two reads");
        break;
      }
      const unannounced = manifest.targets.unannounced_head;
      const claimed: DiagnosedTarget = {
        names: { commit: commitOf(unannounced) },
        repo: manifest.own,
      };
      const claimer = diagnosedOf(a, "read 1", claimed);
      diagnosed.push(claimer, diagnosedOf(b, "read 2", claimed, claimer.log_id));
      const pulls = objectOf(routesOf(dir, b.record).commit_pulls);
      const asked = numberOf(objectOf(pulls[unannounced]).requests) ?? 0;
      if (asked > 0) {
        problems.push(
          `read 2 asked GitHub for ${unannounced}'s pull requests ${asked} times, want none: read 1's failed claim holds it off`
        );
      }
      break;
    }
    case "overlap": {
      const targets = [manifest.targets.unannounced_head, manifest.targets.merged_only_revealing];
      for (const [index, read] of loaded.entries()) {
        diagnosed.push(
          diagnosedOf(read, `read ${index + 1}`, {
            names: { commit: commitOf(targets[index] ?? "") },
            repo: manifest.own,
          })
        );
      }
      break;
    }
    case "a15": {
      const left = evidence?.rows_after_intake.a15;
      const a15 = h.pulls.a15;
      if (left === null || left === undefined) {
        problems.push(`the intake stored no head row of #${a15.number}`);
      } else if (left.complete) {
        problems.push(
          `the intake stored #${a15.number} complete, want incomplete: its history read passed the intake's deadline`
        );
      }
      const delivery = evidence?.envelopes.find((each) => each.name === "a15")?.event_id ?? "";
      if (first !== undefined) {
        const target: DiagnosedTarget = { names: { number: String(a15.number) }, repo: h.repo };
        diagnosed.push(diagnosedOf(first, "read", target, delivery));
      }
      break;
    }
    case "intake-width": {
      const intake = evidence?.intake_width ?? null;
      if (intake === null) {
        problems.push("the cell kept nothing of the intake");
        break;
      }
      const { announced_ms: announced, last_history_ms: last, whole_read_ms: whole } = intake;
      const marked =
        whole === null
          ? "with no whole read's marker"
          : `marked whole ${whole - announced} ms after the envelope`;
      notes.push(
        `#${intake.number}'s head row is ${intake.complete ? "complete" : "incomplete"}, ${marked}; its last history call ended ${last === null ? "never" : `${last - announced} ms after the envelope`}; compare_history peaked at ${intake.compare_peak} in flight; the intake asked ${intake.list_pages} list pages and ${intake.compare_pages} of ${intake.want_pages} compare pages`,
        control
          ? `expected of the build before at ${historyLatencyMs} ms a call: 44 calls one after another, about 60 s, past the intake's ${intakeHistoryDeadlineMs} ms history deadline`
          : `expected at ${historyLatencyMs} ms a call: 44 calls in 25 rounds, ${intakeHistoryWidth} compare pages at a time, about 34 s, about 6 s inside the intake's ${intakeHistoryDeadlineMs} ms history deadline`
      );
      problems.push(...(control ? intakeWidthControlProblems : intakeWidthProblems)(intake));
      break;
    }
    case "diagnosis": {
      const diagnosis = cell.diagnosis;
      if (diagnosis !== undefined && first !== undefined) {
        diagnosed.push(diagnosedOf(first, "read", diagnosisOf(diagnosis, manifest).target));
        if (isAppCall(diagnosis.dependency)) {
          const oracle = (cell.judge.kind === "history" ? cell.judge.oracle : undefined) ?? "";
          const verdict = appCallVerdict(
            diagnosis.dependency,
            diagnosis.status,
            oracle,
            dir,
            first,
            manifest
          );
          problems.push(...verdict.problems);
          notes.push(...verdict.notes);
        }
      }
      notes.push(
        "a failed stored-heads read cannot be planted in the real process: api/results_diagnostics_test.go's rows prove it; a GitHub that never answers a history read or check runs is cell 9m's, and one that holds a route's first request is cell 9r's"
      );
      break;
    }
    default:
      break;
  }
  if (diagnosed.length > 0) {
    notes.push(
      ...diagnosed.map(
        (read) =>
          `${read.name}: ${causeLinesOf(lines, read.log_id).length} cause lines on log_id ${read.log_id || "none"}, not known: ${read.not_known.join(", ") || "none"}${read.earlier === undefined ? "" : `, resting on the earlier read ${read.earlier}`}`
      )
    );
    problems.push(...diagnosticsProblems(lines, diagnosed));
  }
  return { diagnosed, notes, problems };
}

function coldReadVerdict(
  cell: Cell,
  dir: string,
  read: LoadedRead | undefined,
  manifest: Manifest
): { problems: string[]; notes: string[]; figures: ColdReadFigures | null } {
  if (read === undefined) return { figures: null, notes: [], problems: ["the cell kept no read"] };
  const request = read.record.request;
  const figures: ColdReadFigures = {
    db_calls: request?.db_calls ?? null,
    db_ms: request?.db_ms ?? null,
    elapsed_ms: request?.elapsed_ms ?? null,
    github_calls: request?.github_calls ?? null,
    peak_in_flight: read.record.github.peaks,
  };
  const statement = statementMsOf(figures);
  const calibration = join(workDir, "calibration.json");
  const hold = existsSync(calibration) ? readOwn<{ hold_ms: number }>(calibration).hold_ms : null;
  const notes = [
    `five figures: elapsed_ms ${figures.elapsed_ms ?? "none"}, db_calls ${figures.db_calls ?? "none"}, db_ms ${figures.db_ms ?? "none"} (${statement === null ? "no" : statement.toFixed(2)} ms a statement), github_calls ${figures.github_calls ?? "none"}, peak in flight by route ${JSON.stringify(figures.peak_in_flight)}`,
    `the fake's requests by route, recorded beside github_calls and not compared with it: ${JSON.stringify(read.record.github.requests_by_route)}`,
    `latency: production's on each route the read takes, ${JSON.stringify(productionLatency)}; database: ${pgDelay === "off" ? "read directly, as RESULTS_MANY_HEADS_PG_DELAY=off asks" : `the delay proxy held each chunk ${hold ?? "an unknown number of"} ms each way`}`,
  ];
  if (cell.judge.kind === "cold-read-control") {
    return { figures, notes, problems: coldReadControlProblems(figures, read.record.wall_ms) };
  }
  const routes = routesOf(dir, read.record);
  const answer = answerOf(read);
  const reread =
    cell.coldRead === "first"
      ? manifest.cold_read.title_credited.map((number) => `${manifest.own}#${number}`)
      : [];
  return {
    figures,
    notes,
    problems: [
      ...boundProblems(read, routes, true, feedsCIRecord(cell)),
      ...(answer === undefined ? [] : defaultAnswerProblems(answer, manifest)),
      ...coldReadProblems(figures),
      ...historyPeakProblems(read.record.github.peak_compare_history_in_flight, {
        atMost: resultsReadCallCap,
      }),
      ...coldReadRouteProblems(routes, { compared: manifest.cold_read.off_branch_commits, reread }),
    ],
  };
}

function judge(
  cell: Cell,
  dir: string,
  reads: readonly ReadRecord[],
  rows: readonly CredentialRow[],
  manifest: Manifest,
  evidence: HistoryEvidence | null
): {
  problems: string[];
  notes: string[];
  diagnosed: DiagnosedRead[];
  cold_read: ColdReadFigures | null;
} {
  const problems: string[] = [];
  const notes: string[] = [];
  const diagnosed: DiagnosedRead[] = [];
  const loaded = reads.map((record) => loadRead(dir, record));
  const first = loaded[0];
  const spec = cell.reads[0] ?? mainRead("full");
  const j = cell.judge;
  const fed = feedsCIRecord(cell);
  for (const read of loaded) {
    const answers = read.record.answers
      .map(
        (each) =>
          `${each.status ?? "no status"} ${each.complete ? "complete" : "cut"} ${each.bytes} B`
      )
      .join(", ");
    notes.push(
      `${read.record.command}: exit ${read.record.code} in ${read.record.wall_ms} ms; answer ${answers || "none"}; GitHub ${read.record.github.requests} requests, ${read.record.github.fetches} fetches, peak ${read.record.github.peak_in_flight} in flight`
    );
    for (const line of read.record.access) {
      notes.push(
        `access: status=${line.status} elapsed_ms=${line.elapsed_ms} db_calls=${line.db_calls} db_ms=${line.db_ms} bytes=${line.bytes}`
      );
    }
    const answer = answerOf(read);
    if (answer !== undefined && read.record.form !== "v2") {
      const passes = checksOfAnswer(answer).map(
        (check) => `${textOf(check.block_id)}=${passOf(check)}`
      );
      notes.push(`passes: ${passes.slice(0, 13).join(" ")}${passes.length > 13 ? " …" : ""}`);
    }
  }
  if (j.kind === "oracle" || j.kind === "client-oracle") {
    for (const read of loaded) {
      const answer = answerOf(read);
      if (read.record.code !== 0) {
        problems.push(
          `${read.record.command} exited ${read.record.code}: ${read.stderr.trim().slice(0, 300)}`
        );
      }
      if (answer === undefined) {
        problems.push("its client got no complete 200 answer");
        continue;
      }
      problems.push(...contentProblems(spec, answer, manifest));
      writeJson(join(dir, "answer.normalized.json"), normalizeAnswer(answer, githubOrigins()));
    }
  } else if (j.kind === "equal") {
    const want = firstReadOf(j.to);
    if (first === undefined || want === undefined)
      problems.push(`no read, or no cell ${j.to} to compare with`);
    else {
      problems.push(...boundProblems(first, routesOf(dir, first.record), true, fed));
      const answer = answerOf(first);
      if (answer !== undefined) problems.push(...contentProblems(spec, answer, manifest));
      problems.push(...equalityProblems(first, want, j.to, join(dir, "diff.txt")));
    }
  } else if (j.kind === "timeout") {
    if (first === undefined) problems.push("no read");
    else problems.push(...clientTimeoutProblems(clientRunOf(first), clientBoundMs));
  } else if (j.kind === "fault") {
    const oracleRead = firstReadOf(j.oracle);
    const oracle = oracleRead === undefined ? undefined : answerOf(oracleRead);
    if (oracle === undefined)
      problems.push(`${j.oracle} holds no complete answer to judge against`);
    const baseId = cell.id.replace("-head", "-base");
    const baseCell = loadCell(baseId);
    for (const [index, read] of loaded.entries()) {
      const routes = routesOf(dir, read.record);
      const baseRecord = baseCell?.reads[index];
      const baseRead =
        baseRecord === undefined ? undefined : loadRead(cellDirOf(baseId), baseRecord);
      const base = baseRead === undefined ? undefined : answerOf(baseRead);
      problems.push(...boundProblems(read, routes, true, fed));
      problems.push(...faultProblems(j.fault, read, first ?? read, routes, oracle, base, manifest));
      if (j.fault === "5i" && read.record.form === "at-open") {
        if (baseRead === undefined) problems.push(`${baseId} holds no read to compare with`);
        else problems.push(...equalityProblems(read, baseRead, baseId, join(dir, "diff.txt")));
      }
      const answer = answerOf(read);
      if (answer !== undefined && base !== undefined) {
        const diff = answerDiff(answer, base, 60);
        writeFileSync(join(dir, `base-difference-${index + 1}.txt`), `${diff.join("\n")}\n`);
        notes.push(
          `beside ${baseId}: ${diff.length === 0 ? "the same answer" : `${diff.length}${diff.length === 60 ? "+" : ""} differences, the first ${diff.slice(0, 2).join("; ")}`}`
        );
      }
    }
  } else if (j.kind === "words") {
    const head = loaded.find((read) => read.record.client.label === "head");
    const released = loaded.find((read) => read.record.client.label === j.released);
    if (head === undefined || released === undefined) {
      problems.push(`no read of the head's client and of the ${j.released} client`);
    } else {
      const rule = readFailedWordsRuleOf(cell.fault, manifest);
      for (const read of [head, released]) {
        const label = read.record.client.label;
        problems.push(
          ...boundProblems(read, routesOf(dir, read.record), true, fed).map(
            (problem) => `${label}: ${problem}`
          )
        );
        notes.push(
          `${label} ${read.record.client.version} prints for ${rule.check}: ${passLineOf(read.stdout, rule.check) || "no pass line"}`
        );
      }
      const answer = answerOf(head);
      if (answer !== undefined) {
        problems.push(...readFailedWordsProblems(answer, head.stdout, released.stdout, rule));
      }
    }
  } else if (j.kind === "concurrent") {
    const want = firstReadOf(j.to);
    const wantAnswer = want === undefined ? undefined : answerOf(want);
    if (want === undefined || wantAnswer === undefined)
      problems.push(`no answer of ${j.to} to compare with`);
    for (const [index, read] of loaded.entries()) {
      problems.push(
        ...boundProblems(read, {}, false, fed).map((problem) => `read ${index + 1}: ${problem}`)
      );
      if (want !== undefined) {
        const diff = printedDiff(read.stdout, want.stdout);
        if (diff.length > 0) {
          problems.push(
            `read ${index + 1}: the printed text differs from ${j.to}'s: ${diff.slice(0, 2).join("; ")}`
          );
        }
      }
    }
    for (const [index, answer] of (first?.answers ?? []).entries()) {
      if (answer === undefined) problems.push(`answer ${index + 1} is no complete 200`);
      else if (wantAnswer !== undefined) {
        const diff = answerDiff(answer, wantAnswer);
        if (diff.length > 0)
          problems.push(
            `answer ${index + 1} differs from ${j.to}'s: ${diff.slice(0, 3).join("; ")}`
          );
      }
    }
    notes.push(
      `the two reads' GitHub requests together, held to no count of one read: ${first?.record.github.requests ?? 0} requests, ${first?.record.github.fetches ?? 0} fetches, ${first?.record.github.repeated_keys.length ?? 0} keys fetched more than once`
    );
  } else if (j.kind === "credentials") {
    problems.push(
      ...credentialProblems(loadCell(j.base)?.credentials ?? [], rows, credentialWants)
    );
  } else if (j.kind === "stop-control") {
    const lines = serverLinesOf(dir);
    const run =
      first === undefined
        ? undefined
        : {
            ...clientRunOf(first),
            whole:
              first.record.code === 0 &&
              first.record.wall_ms < clientBoundMs &&
              answerOf(first) !== undefined,
          };
    notes.push(...historyStopProblems(lines));
    problems.push(...stopControlProblems(lines, run, clientBoundMs));
  } else if (j.kind === "hang") {
    const hung = hungOf(cell, manifest);
    if (first === undefined || hung === undefined) {
      problems.push("the cell kept no read of a route GitHub held");
    } else {
      const verdict = hangVerdict(hung, dir, first, fed);
      problems.push(...verdict.problems);
      notes.push(...verdict.notes);
      diagnosed.push(verdict.diagnosed);
    }
  } else if (j.kind === "middle-merge") {
    if (first === undefined) {
      problems.push("the cell kept no middle-merge read");
    } else {
      problems.push(...boundProblems(first, routesOf(dir, first.record), true, fed));
      const answer = answerOf(first);
      if (answer !== undefined) problems.push(...middleMergeAnswerProblems(answer));
      const lines = serverLinesOf(dir);
      problems.push(...middleMergePrintedProblems(first.stdout));
      problems.push(...middleMergeCauseProblems(lines, first.record.request?.log_id ?? ""));
      for (const number of [70, 71]) {
        const read = diagnosedOf(first, `${cell.middleMergeCaller} middle merge #${number}`, {
          names: { dependency: dependencies.pull, number: String(number) },
          repo: middleMerge.own,
          status: 502,
        });
        diagnosed.push(read);
        problems.push(...diagnosticsProblems(lines, [read]));
      }
    }
  }
  if (!controlJudges.includes(j.kind)) problems.push(...linkedHeadsProblems(dir, reads, manifest));
  if (cell.history !== undefined && j.kind !== "recorded" && j.kind !== "stop-control") {
    const verdict = historyVerdict(cell, dir, loaded, manifest, evidence);
    problems.push(...verdict.problems);
    notes.push(...verdict.notes);
    diagnosed.push(...verdict.diagnosed);
  }
  if (cell.delayMs > 0) {
    notes.push(
      `control delay: ${cell.delayMs} ms added by the fake GitHub to each commit-pulls request, a stated control and not a GitHub latency`
    );
  }
  if (
    cell.history === "merged31" ||
    cell.history === "sized" ||
    cell.history === "reconcile" ||
    cell.history === "intake-width"
  ) {
    notes.push(
      `history latency: ${historyLatencyMs} ms added by the fake GitHub to each history call, the slowest compare page timed for pull request 10241's 6,829-commit history; every other read keeps its own cost`
    );
  }
  if (cell.hang !== undefined) {
    notes.push(
      `GitHub never answers ${cell.hang}: the fake holds each request of it until its caller goes away, and the server keeps production's GitHub settings (githubapp.RequestTimeout 20 s, three tries a page)`
    );
  }
  if (cell.late !== undefined) {
    notes.push(
      `GitHub holds the first request of ${cell.late} until its caller goes away and answers the retries of a page 502: the server keeps production's GitHub settings (githubapp.RequestTimeout 20 s, three tries a page), so the read meets one try's timeout inside main's bounds`
    );
  }
  let coldRead: ColdReadFigures | null = null;
  if (cell.coldRead !== undefined) {
    const verdict = coldReadVerdict(cell, dir, first, manifest);
    problems.push(...verdict.problems);
    notes.push(...verdict.notes);
    coldRead = verdict.figures;
  }
  return { cold_read: coldRead, diagnosed, notes, problems };
}

async function prepareMiddleMerge(
  stack: Stack,
  manifest: Manifest,
  caller: "writer" | "read-only"
): Promise<string> {
  await fixture(stack, "PUT", "/__fixture/repos", {
    ...manifest.github_seed,
    ...middleMergeSeedOf(),
  });
  const base = stack.dispatch_url;
  const cookie = await devSignIn(base, person);
  const asPerson = (method: string, path: string, body?: Json) =>
    callJson(base, method, path, { Cookie: cookie, Origin: base }, body);
  const asSession = (method: string, path: string, body: Json) =>
    callJson(
      base,
      method,
      path,
      { Authorization: `Bearer ${agentToken}` },
      { ...body, actor: { id: session, kind: "session" } }
    );
  await asPerson("POST", "/api/v1/projects", {
    key: middleMerge.project,
    name: "Independent uncertain merge credits",
  });
  await asPerson("PUT", `/api/v1/projects/${middleMerge.project}/default-repository`, {
    repo: middleMerge.own,
  });
  const created = await asPerson("POST", "/api/v1/issues", {
    force: true,
    project: middleMerge.project,
    spec: ":::requirement{#r1}\nEvery independently possible newest merge changes the comparison.\n:::\n",
    title: "Intermediate merge selection",
  });
  const issue = textOf(created.key);
  await asSession("POST", issuePath(issue, "/artifacts"), {
    content: middleMergeVerificationOf(),
    name: "verification.md",
  });
  await publishRoleHolders(base, agentToken, issue, { tester: session });
  await asPerson("PATCH", issuePath(issue), {
    external_links: [{ url: `https://github.com/${middleMerge.linked}/pull/9` }],
  });
  for (const check of middleMerge.checks) {
    const results = check.scoped
      ? [{ commit: middleMerge.main, verdict: "pass" }]
      : [
          { commit: middleMerge.linkedMain, verdict: "pass" },
          { commit: middleMerge.main, verdict: "fail" },
        ];
    for (const result of results) {
      await asSession("POST", issuePath(issue, "/results"), {
        check: check.id,
        ...result,
        negative_control:
          "The intermediate own merge cannot be discarded between two off-main merges.",
        observed: `${result.verdict} at ${result.commit}`,
        role: "tester",
        run: "bash scripts/e2e/results-many-heads.sh",
        surface: "cli",
      });
    }
  }
  const rows = [
    ...middleMerge.merges.map((merge) => ({ ...merge, repo: middleMerge.own, issue })),
    {
      number: 9,
      base: "main",
      merge: middleMerge.linkedMain,
      proven: true,
      time: "12:00:00",
      repo: middleMerge.linked,
      issue: null,
    },
  ];
  for (const row of rows) {
    const head = row.number.toString(16).padStart(40, "0");
    await psql(
      databaseUrl,
      `
      insert into pull_request_heads
        (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
         attribution_complete, title, url, event_at, checked_at, attribution_rule,
         merge_commit_sha, merged_at, attribution_whole_read_at)
      values ('${row.repo}', ${row.number}, '${head}', 'work/${row.number}', '${row.base}',
        'merged', ${row.issue === null ? "null" : `'${row.issue}'`}, 'commit_message',
        ${row.proven}, 'Tidy the work', 'https://github.com/${row.repo}/pull/${row.number}',
        now(), now(), 20, '${row.merge}', '2026-12-01T${row.time}Z',
        ${row.proven ? "clock_timestamp()" : "null"})
      on conflict (repo, number) do update set issue_key = excluded.issue_key,
        attribution_source = excluded.attribution_source,
        attribution_complete = excluded.attribution_complete,
        attribution_whole_read_at = excluded.attribution_whole_read_at,
        head_sha = excluded.head_sha, head_ref = excluded.head_ref, base_ref = excluded.base_ref,
        attribution_rule = excluded.attribution_rule, read_via = null,
        merge_commit_sha = excluded.merge_commit_sha, merged_at = excluded.merged_at`
    );
  }
  const planted = await psql(
    databaseUrl,
    `select number || '|' || coalesce(issue_key, '') || '|' || base_ref || '|' ||
       attribution_complete || '|' || (attribution_whole_read_at is not null) || '|' ||
       (read_via is null)
     from pull_request_heads where repo = '${middleMerge.own}' order by merged_at`
  );
  const expected = [
    `69|${issue}|side-a|true|true|true`,
    `70|${issue}|main|false|false|true`,
    `71|${issue}|side-b|false|false|true`,
  ].join("\n");
  if (planted !== expected) {
    throw new Error(`middle merge rows are ${planted}, want ${expected}`);
  }
  const facts = { issue, rows, stored: planted };
  writeJson(join(workDir, "middle-merge.json"), facts);
  writeJson(join(stack.cell_dir, "middle-merge.json"), facts);
  if (caller === "writer") return agentToken;
  const reader = await asPerson("POST", "/api/v1/me/agent-tokens", {
    name: "results-many-heads-middle-merge-reader",
    scopes: ["read"],
  });
  return textOf(reader.token);
}

async function runCell(id: string, stack: Stack): Promise<void> {
  const cell = cellsOf().find((each) => each.id === id);
  if (cell === undefined) throw new Error(`no cell ${id}`);
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const provenance = readOwn<Provenance>(join(workDir, "provenance.json"));
  mkdirSync(stack.cell_dir, { recursive: true });
  const nats = await connect({ name: `results-many-heads-${id}`, servers: stack.nats_url });
  await awaitDeliveryIntake(nats, 60_000, 250);
  await Bun.sleep(1_000);
  const fed = feedsCIRecord(cell) ? await feedCIRecord(stack, manifest) : undefined;
  let faults = faultsOfCell(cell, manifest);
  const firstDelays = cell.history === "a15" ? { compare_history: intakeHoldMs } : delaysOf(cell);
  const bearer =
    cell.middleMergeCaller === undefined
      ? agentToken
      : await prepareMiddleMerge(stack, manifest, cell.middleMergeCaller);
  const delays: Readonly<Record<string, unknown>>[] = [firstDelays];
  await fixture(stack, "PUT", "/__fixture/delays", firstDelays);
  const prepared =
    cell.diagnosis !== undefined && isAppCall(cell.diagnosis.dependency)
      ? await prepareAppCall(stack, manifest)
      : undefined;
  await fixture(stack, "PUT", "/__fixture/faults", faults);
  const gate = cell.fault === "5b2" ? rateLimitGate(manifest) : null;
  const server = provenance.servers[cell.server];
  if (server === undefined) throw new Error(`provenance.json names no ${cell.server} server`);
  console.log(
    `== ${id}: plan cell ${cell.plan}, the ${cell.server} server ${server.commit.slice(0, 12)}${cell.template === "prior" ? " on the prior build's seed" : cell.template === "read" ? " on the head's cold read's seed" : ""}, ${cell.delayMs > 0 ? `a control delay of ${cell.delayMs} ms on each commit-pulls request` : "no control delay"}${cell.fault === undefined ? "" : `, fault ${cell.fault}`}${cell.history === undefined ? "" : `, history case ${cell.history}`}${cell.hang === undefined ? "" : `, GitHub never answering ${cell.hang}`}${cell.late === undefined ? "" : `, GitHub holding the first request of ${cell.late}`}${cell.coldRead === undefined ? "" : `, a ${cell.coldRead} cold read at production's latency`}`
  );
  const envelopes = envelopesOf(cell);
  let published: PublishedEnvelope[] = [];
  let rowsAfterIntake: Record<string, StoredHead | null> = {};
  if (envelopes.length > 0) {
    await fixture(stack, "PUT", "/__fixture/requests", {});
    published = await publishHistoryEnvelopes(
      nats,
      manifest,
      envelopes,
      cell.history === "a15" ? 150_000 : 120_000
    );
    rowsAfterIntake = await storedHeadsOf(manifest.history, judgedPullsOf(cell), cell.server);
  }
  await nats.close();
  if (cell.history === "a15") {
    const a15 = manifest.history.pulls.a15;
    await psql(
      databaseUrl,
      `insert into commit_pull_reads (repo, sha, not_before, answered, answered_whole_at) values ('${manifest.history.repo}', '${a15.head}', now() + interval '1 hour', true, clock_timestamp()) on conflict (repo, sha) do update set not_before = excluded.not_before, answered = true, answered_whole_at = clock_timestamp()`
    );
    faults = [{ count: 1_000_000, key: a15.compare_key, route: "compare_history", status: 502 }];
    delays.push({});
    await fixture(stack, "PUT", "/__fixture/delays", {});
    await fixture(stack, "PUT", "/__fixture/faults", faults);
  }
  const reads: ReadRecord[] = [];
  const notes: string[] = [fed, prepared].filter((each): each is string => each !== undefined);
  let rows: CredentialRow[] = [];
  if (cell.credentials === true) {
    rows = await credentialRows(stack, manifest);
  } else if (cell.concurrent === true) {
    reads.push(...(await runReads(stack, manifest, provenance, cell.reads, "read")));
  } else {
    for (const [index, read] of cell.reads.entries()) {
      if (index > 0 && cell.faultsEachRead === true) {
        await fixture(stack, "PUT", "/__fixture/faults", faults);
      }
      let during: (() => Promise<void>) | undefined;
      if (gate !== null) {
        await fixture(stack, "PUT", "/__fixture/gate", gate);
        during = async () => {
          notes.push(await releaseOnceHeld(stack, manifest));
        };
      }
      const name = cell.reads.length === 1 ? "read" : `read-${index + 1}`;
      reads.push(...(await runReads(stack, manifest, provenance, [read], name, during, bearer)));
    }
  }
  let reconcile: ReconcileEvidence | null = null;
  let metrics: Record<string, number> | null = null;
  let firstCoreRead: number | null = null;
  let intakeWidth: IntakeWidthEvidence | null = null;
  if (cell.history === "reconcile") reconcile = await reconcileEvidenceOf(stack, manifest);
  if (cell.history === "intake-width") {
    intakeWidth = await intakeWidthEvidenceOf(stack, manifest, published);
  }
  if (cell.history === "sized" && cell.server === "head") {
    metrics = await historyMetricsOf(stack);
    firstCoreRead = await awaitRateReading(stack, manifest);
  }
  const evidence: HistoryEvidence | null =
    cell.history === undefined
      ? null
      : {
          envelopes: published,
          first_core_read_ms: firstCoreRead,
          intake_width: intakeWidth,
          metrics,
          reconcile,
          rows: await storedHeadsOf(manifest.history, judgedPullsOf(cell), cell.server),
          rows_after_intake: rowsAfterIntake,
        };
  const verdict = judge(cell, stack.cell_dir, reads, rows, manifest, evidence);
  const stored: StoredCell = {
    cold_read: verdict.cold_read,
    cpus: provenance.cpus,
    credentials: rows,
    delay_ms: cell.delayMs,
    delays_set: delays,
    diagnosed: verdict.diagnosed,
    fault: cell.fault ?? null,
    faults_set: faults,
    gate_set: gate,
    history: evidence,
    id,
    judge: cell.judge,
    notes: [...notes, ...verdict.notes],
    ok: verdict.problems.length === 0,
    plan: cell.plan,
    problems: verdict.problems,
    reads,
    server: { commit: server.commit, label: cell.server, sha256: server.sha256 },
  };
  writeJson(join(stack.cell_dir, "cell.json"), stored);
  for (const line of stored.notes) note(line);
  for (const row of rows) note(`${row.credential}: ${row.status} ${row.code}`.trim());
  const shown = stored.problems.slice(0, 6).join("; ");
  const more = stored.problems.length > 6 ? ` (and ${stored.problems.length - 6} more)` : "";
  if (stored.ok) console.log(`ok ${id}${cell.judge.kind === "recorded" ? " (recorded)" : ""}`);
  else console.log(`FAIL ${id}: ${shown}${more}`);
}

interface NegativeControl {
  readonly name: string;
  readonly rejected: boolean;
  readonly problems: readonly string[];
}

function negativeControls(
  manifest: Manifest,
  ran: ReadonlySet<string>
): { controls: NegativeControl[]; skipped: string[] } {
  const out: NegativeControl[] = [];
  const skipped: string[] = [];
  const answerOfCell = (id: string) => {
    const read = firstReadOf(id);
    return read === undefined ? undefined : answerOf(read);
  };
  const plant = (
    name: string,
    inputs: readonly string[],
    planted: JsonValue | undefined,
    check: (value: JsonValue) => string[],
    names: (problem: string) => boolean
  ) => {
    if (inputs.some((id) => !ran.has(id))) {
      skipped.push(name);
      return;
    }
    const problems = planted === undefined ? [] : check(planted);
    const named = problems.filter(names);
    out.push({
      name,
      problems:
        planted === undefined
          ? ["the input to plant was not read"]
          : [...named, ...problems.filter((problem) => !names(problem))].slice(0, 5),
      rejected: named.length > 0,
    });
  };
  const oracle = answerOfCell("c1-json");
  const removed = manifest.open_heads.at(-1);
  let withoutHead: JsonValue | undefined;
  if (oracle !== undefined && removed !== undefined) {
    withoutHead = structuredClone(oracle);
    const kept = (basis: JsonValue | undefined) => {
      const b = objectOf(basis);
      return !(
        b.kind === "pull_request" &&
        b.commit === removed.head &&
        b.pull_request === removed.number
      );
    };
    for (const check of checksOfAnswer(withoutHead)) {
      check.compared_with = objectsOf(check.compared_with).filter(kept);
      const pass = objectOf(check.pass_stands);
      pass.subjects = objectsOf(pass.subjects).filter((subject) => kept(subject.basis));
    }
  }
  plant(
    "an answer with one open head removed",
    ["c1-json"],
    withoutHead,
    (value) => defaultAnswerProblems(value, manifest),
    (problem) => removed !== undefined && problem.includes(`${removed.repo}#${removed.number} `)
  );
  let stalePass: JsonValue | undefined;
  if (oracle !== undefined) {
    stalePass = structuredClone(oracle);
    for (const check of checksOfAnswer(stalePass).filter(
      (each) => each.block_id === "c-left-behind"
    )) {
      const { reason: _reason, ...pass } = objectOf(check.pass_stands);
      check.pass_stands = { ...pass, answer: "yes" };
      for (const result of objectsOf(check.results)) result.commit_stands = { answer: "at_basis" };
    }
  }
  plant(
    "an answer whose stale pass reads yes",
    ["c1-json"],
    stalePass,
    (value) => defaultAnswerProblems(value, manifest),
    (problem) => problem.startsWith("c-left-behind: a pass stands yes")
  );
  plant(
    "the --at answer in place of the default answer",
    ["c1-at-open"],
    answerOfCell("c1-at-open"),
    (value) => defaultAnswerProblems(value, manifest),
    (problem) => / bases, want \d+$/.test(problem)
  );
  const failedUrl = "GET https://api.github.test/repos/o/r/commits/c0ffee/check-runs";
  plant(
    "a CI detail whose GitHub URL differs in a query value, not only in its order",
    [],
    { detail: `${failedUrl}?filter=all&per_page=99&page=1: 500` },
    (value) => answerDiff(value, { detail: `${failedUrl}?filter=all&page=1&per_page=100: 500` }),
    (problem) => problem.startsWith("$.detail")
  );
  const [baseGithub, headGithub] = ["http://127.0.0.1:40001", "http://127.0.0.1:40002"];
  const runsPath = "/repos/acme/many/commits/c0ffee/check-runs?filter=all&page=1&per_page=100";
  plant(
    "a CI detail on a recorded fake GitHub whose path differs",
    [],
    {
      detail: `GET ${headGithub}/repos/acme/other/commits/c0ffee/check-runs?filter=all&page=1&per_page=100: 500`,
    },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, 20, [
        baseGithub,
        headGithub,
      ]),
    (problem) => problem.startsWith("$.detail")
  );
  plant(
    "a CI detail on a host no stack recorded",
    [],
    { detail: `GET http://127.0.0.2:40002${runsPath}: 500` },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, 20, [
        baseGithub,
        headGithub,
      ]),
    (problem) => problem.startsWith("$.detail")
  );
  plant(
    "a CI detail on 127.0.0.1 at a port no stack recorded",
    [],
    { detail: `GET http://127.0.0.1:40003${runsPath}: 500` },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, 20, [
        baseGithub,
        headGithub,
      ]),
    (problem) => problem.startsWith("$.detail")
  );
  const runLink = (run: number) => `https://github.com/acme/many-heads-own/runs/${run}`;
  plant(
    "a CI job link that names another run where both answers carry one",
    [],
    { checks: [{ ci: { conclusion: "success", url: runLink(7402) } }] },
    (value) =>
      answerDiff(value, { checks: [{ ci: { conclusion: "success", url: runLink(7401) } }] }),
    (problem) => problem.startsWith("$.checks[0].ci.url:")
  );
  plant(
    "a CI field other than its job link that the oracle's answer lacks",
    [],
    { checks: [{ ci: { conclusion: "success", job: "unit tests", url: runLink(7401) } }] },
    (value) => answerDiff(value, { checks: [{ ci: { conclusion: "success" } }] }),
    (problem) => problem.startsWith("$.checks[0].ci.job:")
  );
  plant(
    "a check's own repository that names another repository where both answers carry one",
    [],
    { checks: [{ repo: "acme/many-heads-other", when: "before_merge" }] },
    (value) =>
      answerDiff(value, { checks: [{ repo: "acme/many-heads-own", when: "before_merge" }] }),
    (problem) => problem.startsWith("$.checks[0].repo:") && problem.includes("many-heads-other")
  );
  plant(
    "a result's repository that the oracle's answer lacks",
    [],
    {
      checks: [
        { results: [{ commit_stands: { repo: "acme/many-heads-own" } }], when: "before_merge" },
      ],
    },
    (value) =>
      answerDiff(value, { checks: [{ results: [{ commit_stands: {} }], when: "before_merge" }] }),
    (problem) => problem.startsWith("$.checks[0].results[0].commit_stands.repo:")
  );
  const printedLink = (run: number) =>
    `${JSON.stringify({ checks: [{ ci: { conclusion: "success", url: runLink(run) } }] }, null, 2)}\n`;
  plant(
    "a printed --json answer whose CI job link names another run where both prints carry one",
    [],
    printedLink(7402),
    (value) => printedDiff(textOf(value), printedLink(7401)),
    (problem) => problem.includes(runLink(7402))
  );
  const kept = loadCell("c7-base")?.credentials ?? [];
  const base: readonly CredentialRow[] = kept.some(
    (row) => row.credential === "an unknown bearer" && row.status === 401
  )
    ? kept
    : credentialWants.map((want) => ({
        code: want.code ?? "",
        credential: want.credential,
        request: "planted",
        status: want.status,
      }));
  plant(
    "a credential table whose unknown bearer, refused at the base, is answered 200 at the head",
    [],
    null,
    () =>
      credentialProblems(
        base,
        base.map((row) =>
          row.credential === "an unknown bearer" ? { ...row, code: "", status: 200 } : row
        ),
        credentialWants
      ),
    (problem) => problem.startsWith("an unknown bearer: the base answers 401")
  );
  const discoveryRule = failedDiscoveryRuleOf("5b", manifest);
  const faulted = answerOfCell("c5b-head");
  let misnamed: JsonValue | undefined;
  let misnamedRepo = "";
  if (faulted !== undefined && oracle !== undefined) {
    misnamed = structuredClone(faulted);
    const linked = checksOfAnswer(misnamed)
      .filter((check) => check.when === "before_merge")
      .flatMap((check) => objectsOf(check.results))
      .find(
        (result) =>
          standsOf(result) === "unknown:read_failed" &&
          discoveryRule.linkedResults.has(textOf(result.id))
      );
    if (linked === undefined) misnamed = undefined;
    else {
      misnamedRepo = discoveryRule.linkedResults.get(textOf(linked.id)) ?? "";
      linked.commit_stands = { ...objectOf(linked.commit_stands), repo: misnamedRepo };
    }
  }
  plant(
    "c5b-head's answer with a linked result naming its repository, whose discoveries all answered",
    ["c1-json", "c5b-head"],
    misnamed,
    (value) => failedDiscoveryProblems(value, oracle ?? null, discoveryRule),
    (problem) =>
      misnamedRepo !== "" && problem.includes(`naming ${misnamedRepo}, want no repository`)
  );
  let ownAtBasis: JsonValue | undefined;
  if (faulted !== undefined && oracle !== undefined) {
    ownAtBasis = structuredClone(faulted);
    const check = checksOfAnswer(ownAtBasis).find((each) => each.block_id === "c-after");
    const was = checksOfAnswer(oracle).find((each) => each.block_id === "c-after");
    if (check === undefined || was === undefined) ownAtBasis = undefined;
    else {
      const oracleResults = new Map(
        objectsOf(was.results).map((result) => [textOf(result.id), result])
      );
      for (const result of objectsOf(check.results)) {
        const stood = oracleResults.get(textOf(result.id));
        if (stood !== undefined) result.commit_stands = structuredClone(stood.commit_stands);
      }
      check.pass_stands = structuredClone(was.pass_stands);
    }
  }
  plant(
    "c5b-head's answer with c-after's own result left at the oracle's at_basis under the own repository's failed discovery",
    ["c1-json", "c5b-head"],
    ownAtBasis,
    (value) => failedDiscoveryProblems(value, oracle ?? null, discoveryRule),
    (problem) =>
      problem.startsWith("c-after: the result at ") &&
      problem.endsWith(`want unknown:read_failed, since the discovery of ${manifest.own} failed`)
  );
  const wordsCell = loadCell("c5h-head");
  const wordsReads = (wordsCell?.reads ?? []).map((record) =>
    loadRead(cellDirOf("c5h-head"), record)
  );
  const headRead = wordsReads.find((read) => read.record.client.label === "head");
  const releasedRead = wordsReads.find((read) => read.record.client.label === wordsClient);
  const headAnswer = headRead === undefined ? undefined : answerOf(headRead);
  const wordsRule = readFailedWordsRuleOf(wordsCell?.fault ?? undefined, manifest);
  const bareTally =
    headRead !== undefined && headAnswer !== undefined && releasedRead !== undefined
      ? withBareTally(headRead.stdout, wordsRule.check)
      : undefined;
  plant(
    "c5h-head's head text with h-selectors' words replaced by the released tally line",
    ["c5h-head"],
    bareTally,
    (value) =>
      readFailedWordsProblems(
        headAnswer ?? null,
        textOf(value),
        releasedRead?.stdout ?? "",
        wordsRule
      ),
    (problem) => problem.startsWith(`${wordsRule.check}: the head's client prints`)
  );
  const linesOfCell = (id: string) => {
    const log = join(cellDirOf(id), "logs", "dispatch.log");
    return existsSync(log) ? logLinesOf(readFileSync(log, "utf8")) : undefined;
  };
  const diagnosedOfCell = (id: string) => loadCell(id)?.diagnosed ?? [];
  const { earlierAt, earlierError, earlierLogId, logId } = diagnosticFields;
  const causesTaken = "c9j-commit-pulls-502-head";
  const causedReads = diagnosedOfCell(causesTaken);
  plant(
    `${causesTaken}'s log with its cause lines taken out`,
    [causesTaken],
    linesOfCell(causesTaken)?.filter((line) =>
      causedReads.every((read) => causeLinesOf([line], read.log_id).length === 0)
    ),
    (value) => diagnosticsProblems(objectsOf(value), causedReads),
    (problem) => problem.includes("and no cause line with")
  );
  const overlapped = "c9h-overlap-head";
  const [one, two] = diagnosedOfCell(overlapped);
  plant(
    `${overlapped}'s log with the ${logId} of its two requests swapped on their cause lines`,
    [overlapped],
    one === undefined || two === undefined
      ? undefined
      : linesOfCell(overlapped)?.map((line) => {
          if (causeLinesOf([line], one.log_id).length > 0) return { ...line, [logId]: two.log_id };
          if (causeLinesOf([line], two.log_id).length > 0) return { ...line, [logId]: one.log_id };
          return line;
        }),
    (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(overlapped)),
    (problem) => problem.includes("a diagnostic line of its request names")
  );
  const earlierTaken = "c9i-a15-head";
  plant(
    `${earlierTaken}'s log with no line carrying ${earlierLogId}`,
    [earlierTaken],
    linesOfCell(earlierTaken)?.map((line) => {
      const { [earlierLogId]: _earlier, ...rest } = line;
      return rest;
    }),
    (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(earlierTaken)),
    (problem) => problem.includes(`carries ${earlierLogId}=`)
  );
  const earlierFacts = "c9h-claim-head";
  plant(
    `${earlierFacts}'s log with no ${earlierAt} and no ${earlierError}`,
    [earlierFacts],
    linesOfCell(earlierFacts)?.map((line) => {
      const { [earlierAt]: _at, [earlierError]: _error, ...rest } = line;
      return rest;
    }),
    (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(earlierFacts)),
    (problem) =>
      problem.includes(`carries no ${earlierAt}`) || problem.includes(`carries no ${earlierError}`)
  );
  const timedCell = "c9a-merged31-head";
  const timedAnswer = loadCell(timedCell)?.reads[0]?.answers.at(-1);
  const timedStart = timedAnswer?.t0 ?? null;
  plant(
    `${timedCell}'s last history page moved to 31 s after its request started`,
    [timedCell],
    timedStart === null
      ? undefined
      : { end: timedAnswer?.t_end ?? null, last: timedStart + 31_000, start: timedStart },
    (value) => {
      const timing = objectOf(value);
      return historyTimingProblems(
        {
          end: numberOf(timing.end),
          last_history_end: numberOf(timing.last),
          start: numberOf(timing.start),
        },
        clientBoundMs
      );
    },
    (problem) => problem.includes("leaving under")
  );
  const sizedCell = "c9b-sized-head";
  const sizedLines = linesOfCell(sizedCell);
  plant(
    `${sizedCell}'s log with a line of its history read stopped at the history deadline`,
    [sizedCell],
    sizedLines === undefined
      ? undefined
      : [
          ...sizedLines,
          {
            calls: "20",
            level: "INFO",
            msg: historyStopMessage,
            number: String(manifest.history.pulls.sized.number),
            pages_left: "12",
            repo: manifest.history.repo,
          },
        ],
    (value) => historyStopProblems(objectsOf(value)),
    (problem) => problem.startsWith("a history read stopped at the results history deadline")
  );
  const figuresOf = (value: JsonValue): ColdReadFigures => {
    const figures = objectOf(value);
    return {
      db_calls: numberOf(figures.db_calls),
      db_ms: numberOf(figures.db_ms),
      elapsed_ms: numberOf(figures.elapsed_ms),
      github_calls: numberOf(figures.github_calls),
      peak_in_flight: Object.fromEntries(
        Object.entries(objectOf(figures.peak_in_flight)).map(([route, peak]) => [
          route,
          numberOf(peak) ?? 0,
        ])
      ),
    };
  };
  const firstRead = "c9k-first-read-head";
  const firstFigures = loadCell(firstRead)?.cold_read ?? null;
  plant(
    `${firstRead}'s request line with elapsed_ms moved to ${answerBoundMs + 1}`,
    [firstRead],
    firstFigures === null ? undefined : { ...firstFigures, elapsed_ms: answerBoundMs + 1 },
    (value) => coldReadProblems(figuresOf(value)),
    (problem) => problem.includes("(elapsed_ms), past")
  );
  const expiredRead = "c9l-expired-read-head";
  const expiredFigures = loadCell(expiredRead)?.cold_read ?? null;
  plant(
    `${expiredRead}'s commit_pulls peak moved to 8 in flight, the build before's calls of one read`,
    [expiredRead],
    expiredFigures === null
      ? undefined
      : {
          ...expiredFigures,
          peak_in_flight: { ...expiredFigures.peak_in_flight, commit_pulls: 8 },
        },
    (value) => coldReadProblems(figuresOf(value)),
    (problem) => problem.startsWith("commit_pulls peaked at 8 in flight, want at least")
  );
  const hungCell = "c9m-compare-head";
  const hungElapsed = loadCell(hungCell)?.reads[0]?.request?.elapsed_ms;
  plant(
    `${hungCell}'s request line with elapsed_ms moved to ${answerBoundMs + 1}`,
    [hungCell],
    hungElapsed === undefined || hungElapsed === null ? undefined : answerBoundMs + 1,
    (value) => answerBoundProblems(numberOf(value)),
    (problem) => problem.includes("(elapsed_ms), past")
  );
  const hungCells: readonly (readonly [string, Hang])[] = [
    ...hangKinds.map((kind) => [`c9m-${kind}-head`, hangOf(kind, manifest)] as const),
    ...lateKinds.map((kind) => [`c9r-${kind}-head`, lateOf(kind, manifest)] as const),
  ];
  for (const [id, hang] of hungCells) {
    const [read] = diagnosedOfCell(id);
    const lines = linesOfCell(id);
    const hungLogId = read?.log_id ?? "";
    const hungLines = (moved: (line: LogFields) => LogFields) =>
      read === undefined
        ? undefined
        : lines?.map((line) =>
            causeLinesOf([line], hungLogId).length > 0 &&
            hang.causes.some((cause) => cause.dependency === textOf(line.dependency))
              ? moved(line)
              : line
          );
    const judged = (value: JsonValue) =>
      hungCauseProblems(objectsOf(value), hungLogId, hang.causes);
    const bounds = [...new Set(hang.causes.flatMap((cause) => cause.errors))];
    plant(
      `${id}'s log with its cause lines of the route GitHub held naming another dependency`,
      [id],
      hungLines((line) => ({ ...line, dependency: "the pull request heads stored at a commit" })),
      judged,
      (problem) => problem.startsWith("no cause line of its request names")
    );
    plant(
      `${id}'s log with the bound that ended each call taken out of its cause lines' errors`,
      [id],
      hungLines((line) => ({
        ...line,
        error: bounds.reduce(
          (error, bound) => error.replaceAll(bound, "status 500"),
          textOf(line.error)
        ),
      })),
      judged,
      (problem) => problem.includes("holds none of")
    );
  }
  const limited = "c9n-commit-list-403-head";
  plant(
    `${limited}'s log with Delivery's line of the history read that met the rate limit taken out`,
    [limited],
    linesOfCell(limited)?.filter((line) => line.msg !== historyRateLimitMessage),
    (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(limited)),
    (problem) => problem.includes("no diagnostic line of its request names")
  );
  for (const reread of ["c9o-pull-unproven-502-head", "c9o-pull-merge-502-head"]) {
    plant(
      `${reread}'s log with its cause line of the pull request moved to the pull request's history`,
      [reread],
      linesOfCell(reread)?.map((line) =>
        line.msg === diagnosticFields.causeMessage && line.dependency === dependencies.pull
          ? { ...line, dependency: dependencies.history }
          : line
      ),
      (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(reread)),
      (problem) => problem.includes("no diagnostic line of its request names")
    );
  }
  for (const call of ["installation", "mint"] as const) {
    for (const status of [502, 429] as const) {
      const id = `c9j-${call}-${status}-head`;
      const record = loadCell(id)?.reads[0];
      const answer = record === undefined ? undefined : answerOf(loadRead(cellDirOf(id), record));
      const evidence =
        record === undefined
          ? undefined
          : appCallEvidenceOf(call, status, cellDirOf(id), record, manifest);
      const judgedAnswer = (value: JsonValue) =>
        oracle === undefined || evidence === undefined
          ? []
          : appCallAnswerProblems(value, oracle, evidence.failed, manifest);
      let known: JsonValue | undefined;
      let moved: JsonValue | undefined;
      if (answer !== undefined && oracle !== undefined) {
        const was = checkOf(oracle, "h-selectors");
        known = structuredClone(answer);
        for (const check of checksOfAnswer(known).filter(
          (each) => each.block_id === "h-selectors"
        )) {
          check.pass_stands = structuredClone(was.pass_stands);
          check.results = structuredClone(was.results);
        }
        moved = structuredClone(answer);
        for (const check of checksOfAnswer(moved).filter((each) => each.block_id === "c-default")) {
          check.pass_stands = { answer: "unknown", reason: "read_failed" };
        }
      }
      plant(
        `${id}'s answer with h-selectors' pass and results, which the failure leaves not known, put back to the oracle's`,
        [id, "c1-json"],
        known,
        judgedAnswer,
        (problem) => problem.startsWith("h-selectors: a pass stands")
      );
      plant(
        `${id}'s answer with c-default, which rests on no read the failure reached, reading its pass unknown for read_failed`,
        [id, "c1-json"],
        moved,
        judgedAnswer,
        (problem) => problem.startsWith("c-default: answers otherwise than the oracle")
      );
      plant(
        `${id}'s log with the status taken out of its cause lines' errors`,
        [id],
        linesOfCell(id)?.map((line) =>
          line.msg === diagnosticFields.causeMessage
            ? {
                ...line,
                error: textOf(line.error).replaceAll(`status ${status}`, "status unknown"),
              }
            : line
        ),
        (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(id)),
        (problem) => problem.includes("no diagnostic line of its request names")
      );
      const { rule } = appCallOf(call, status, manifest);
      const past = (rule.limit ? 1 : rule.asks) + 1;
      let counted: JsonObject | undefined;
      let after: JsonObject | undefined;
      if (evidence !== undefined) {
        counted = structuredClone(evidence.requests);
        const counts = objectOf(objectOf(objectOf(counted.routes)[rule.route])[rule.key]);
        counts.requests = past;
        counts.statuses = { [String(status)]: past };
        after = structuredClone(evidence.requests);
        const log = after.log;
        if (Array.isArray(log)) {
          const last = Math.max(0, ...objectsOf(log).map((entry) => numberOf(entry.seq) ?? 0));
          log.push({ key: manifest.own, route: "installation", seq: last + 1, status: 200 });
        }
      }
      plant(
        `${id}'s GitHub counts with ${past} requests of ${rule.route} ${rule.key}`,
        [id],
        counted,
        (value) => appCallRetryProblems(value, rule),
        (problem) => problem.startsWith(`${rule.route} ${rule.key}: ${past} requests`)
      );
      if (!rule.limit) continue;
      plant(
        `${id}'s GitHub log with a lookup of ${manifest.own}'s installation after the limit`,
        [id],
        after,
        (value) => appCallRetryProblems(value, rule),
        (problem) => problem.includes("reached GitHub after the limit")
      );
    }
  }
  type WidthPlant = readonly [
    string,
    (evidence: IntakeWidthEvidence) => IntakeWidthEvidence,
    (problem: string) => boolean,
  ];
  const plantWidth = (
    cell: string,
    judged: (evidence: IntakeWidthEvidence) => string[],
    plants: readonly WidthPlant[]
  ) => {
    const intake = loadCell(cell)?.history?.intake_width ?? null;
    for (const [moved, move, names] of plants) {
      const planted = intake === null ? undefined : move(intake);
      plant(
        `${cell}'s evidence with ${moved}`,
        [cell],
        planted === undefined ? undefined : { ...planted },
        () => (planted === undefined ? [] : judged(planted)),
        names
      );
    }
  };
  plantWidth("c9q-intake-width-head", intakeWidthProblems, [
    [
      `its compare_history peak moved to ${intakeHistoryWidth + 1}`,
      (evidence) => ({ ...evidence, compare_peak: intakeHistoryWidth + 1 }),
      (problem) =>
        problem.startsWith(`compare_history peaked at ${intakeHistoryWidth + 1} in flight`),
    ],
    [
      `its row read whole ${intakeHistoryDeadlineMs + 1} ms after the envelope`,
      (evidence) => ({
        ...evidence,
        whole_read_ms: evidence.announced_ms + intakeHistoryDeadlineMs + 1,
      }),
      (problem) => problem.includes("not before the intake's"),
    ],
    [
      "its row still incomplete at the history deadline, with no whole read's marker",
      (evidence) => ({ ...evidence, complete: false, whole_read_ms: null }),
      (problem) => problem.includes("head row is stored incomplete"),
    ],
  ]);
  plantWidth("c9q-intake-width-before", intakeWidthControlProblems, [
    [
      `its compare_history peak moved to ${intakeHistoryWidth}`,
      (evidence) => ({ ...evidence, compare_peak: intakeHistoryWidth }),
      (problem) =>
        problem.startsWith(`compare_history peaked at ${intakeHistoryWidth} in flight, where`),
    ],
    [
      `its last history call ending ${intakeHistoryDeadlineMs - 1} ms after the envelope and its failed history read's error a status 500 in place of the deadline`,
      (evidence) => ({
        ...evidence,
        failed_read_errors: ["fetch the comparison: status 500"],
        last_history_ms: evidence.announced_ms + intakeHistoryDeadlineMs - 1,
      }),
      (problem) => problem.includes("nothing shows that deadline stopped its history read"),
    ],
  ]);
  const formsCell = "c5i-head-full";
  const formsRead = firstReadOf(formsCell);
  const formsRule = readFailedWordsRuleOf("5i", manifest);
  plant(
    `${formsCell}'s text with h-selectors' words replaced by the released tally line`,
    [formsCell],
    formsRead === undefined ? undefined : withBareTally(formsRead.stdout, formsRule.check),
    (value) =>
      headReadFailedWordsProblems(
        (formsRead === undefined ? undefined : answerOf(formsRead)) ?? null,
        textOf(value),
        formsRule
      ),
    (problem) => problem.startsWith(`${formsRule.check}: the head's client prints`)
  );
  for (const caller of ["read-only", "writer"] as const) {
    const id = `c5j-middle-merge-${caller}-head`;
    const original = answerOfCell(id);
    for (const [check, answer] of [
      ["k8", "no"],
      ["k6", "yes"],
    ] as const) {
      const planted = original === undefined ? undefined : structuredClone(original);
      if (planted !== undefined) {
        checkOf(planted, check).pass_stands = { answer };
      }
      plant(
        `${caller} middle merge ${check} with a definite ${answer}`,
        [id],
        planted,
        middleMergeAnswerProblems,
        (problem) => problem.startsWith(`${check}: a pass stands ${answer}`)
      );
    }
    const read = firstReadOf(id);
    const lines = read === undefined ? undefined : serverLinesOf(cellDirOf(id));
    for (const number of [70, 71]) {
      const target: DiagnosedTarget = {
        names: { dependency: dependencies.pull, number: String(number) },
        repo: middleMerge.own,
        status: 502,
      };
      plant(
        `${caller} middle merge with no diagnostic of #${number}`,
        [id],
        lines?.filter(
          (line) => textOf(line.repo) !== middleMerge.own || textOf(line.number) !== String(number)
        ),
        (value) =>
          read === undefined
            ? []
            : diagnosticsProblems(objectsOf(value), [diagnosedOf(read, id, target)]),
        (problem) => problem.includes("no diagnostic line") && problem.includes(`number=${number}`)
      );
    }
    for (const [number, checks] of [
      [70, ["k6", "k7", "k8"]],
      [71, ["k5", "k6", "k7", "k8"]],
    ] as const) {
      const planted = lines?.map((line) =>
        line.msg === diagnosticFields.causeMessage &&
        textOf(line.repo) === middleMerge.own &&
        textOf(line.number) === String(number)
          ? { ...line, checks: [...checks] }
          : line
      );
      plant(
        `${caller} middle merge with #${number}'s checks mis-associated`,
        [id],
        planted,
        (value) => middleMergeCauseProblems(objectsOf(value), read?.record.request?.log_id ?? ""),
        (problem) => problem.startsWith(`#${number}: cause names checks`)
      );
    }
    let wrongPrinted: JsonValue | undefined;
    if (read !== undefined) {
      try {
        wrongPrinted = parsedJson(read.stdout);
      } catch {
        wrongPrinted = undefined;
      }
    }
    if (wrongPrinted !== undefined) {
      checkOf(wrongPrinted, "k8").pass_stands = { answer: "no" };
    }
    plant(
      `${caller} middle merge with a definite no printed for k8`,
      [id],
      wrongPrinted === undefined ? undefined : JSON.stringify(wrongPrinted),
      (value) => middleMergePrintedProblems(textOf(value)),
      (problem) => problem.includes("the packaged client's JSON: k8: a pass stands no")
    );
    plant(
      `${caller} middle merge with malformed packaged-client JSON`,
      [id],
      read === undefined ? undefined : "{",
      (value) => middleMergePrintedProblems(textOf(value)),
      (problem) => problem === "the packaged client printed no valid JSON answer"
    );
  }
  return { controls: out, skipped };
}

function withBareTally(text: string, check: string): string | undefined {
  const block = checkBlockOf(text, check);
  const planted = block.replace(
    headReadFailedWords,
    (_words: string, yes: string, heads: string) =>
      `A pass stands: not known, as ${yes} of ${heads} heads read yes.`
  );
  return planted === block ? undefined : text.replace(block, () => planted);
}

function caseOf(id: string): string {
  const [name] = id.split("-");
  return name ?? id;
}

function report(): number {
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const provenance = readOwn<Provenance>(join(workDir, "provenance.json"));
  const rows: Record<string, unknown>[] = [];
  const failures: string[] = [];
  const table = [
    "| cell | plan | server | clients | delay ms | fault | exits | wall ms | GitHub requests / fetches / peak in flight | verdict |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
  ];
  const chosen = chosenCells();
  const chosenIds = new Set(chosen.map((cell) => cell.id));
  const cases = new Set(chosen.map((cell) => caseOf(cell.id)));
  const unrun = new Set(
    cellsOf()
      .filter((cell) => !chosenIds.has(cell.id))
      .map((cell) => caseOf(cell.id))
  );
  for (const cell of chosen) {
    const stored = loadCell(cell.id);
    const kind = cell.judge.kind;
    if (stored === undefined) {
      failures.push(`${cell.id}: not run`);
      unrun.add(caseOf(cell.id));
      rows.push({ id: cell.id, plan: cell.plan, verdict: "not run" });
      table.push(`| ${cell.id} | ${cell.plan} | ${cell.server} | | | | | | | not run |`);
      continue;
    }
    let verdict = stored.ok ? "pass" : "FAIL";
    if (kind === "recorded") verdict = "recorded";
    if (controlJudges.includes(kind)) {
      verdict = stored.ok ? "failed, as the control must" : "DID NOT FAIL";
    }
    if (!stored.ok) failures.push(`${cell.id}: ${stored.problems.slice(0, 3).join("; ")}`);
    const github = stored.reads.map(
      (read) => `${read.github.requests} / ${read.github.fetches} / ${read.github.peak_in_flight}`
    );
    rows.push({
      access: stored.reads.flatMap((read) => read.access.map((line) => line.line)),
      clients: stored.reads.map((read) => `${read.client.label} ${read.client.version}`),
      cold_read: stored.cold_read,
      credentials: stored.credentials,
      delay_ms: stored.delay_ms,
      exits: stored.reads.map((read) => read.code),
      fault: stored.fault,
      github: stored.reads.map((read) => read.github),
      id: cell.id,
      notes: stored.notes,
      plan: cell.plan,
      problems: stored.problems,
      server: stored.server,
      verdict,
      wall_ms: stored.reads.map((read) => read.wall_ms),
    });
    table.push(
      `| ${cell.id} | ${cell.plan} | ${stored.server.label} ${stored.server.commit.slice(0, 12)} | ${[...new Set(stored.reads.map((read) => `${read.client.label} ${read.client.version}`))].join(", ")} | ${stored.delay_ms} | ${stored.fault ?? ""} | ${stored.reads.map((read) => read.code).join(", ")} | ${stored.reads.map((read) => read.wall_ms).join(", ")} | ${github.join(", ")} | ${verdict} |`
    );
  }
  for (const name of cases) if (!unrun.has(name)) reportCase(name);
  const { controls, skipped } = negativeControls(manifest, chosenIds);
  for (const control of controls) {
    if (!control.rejected) failures.push(`cell 8: the checker did not reject ${control.name}`);
  }
  const calibrationFile = join(workDir, "calibration.json");
  const calibration = existsSync(calibrationFile)
    ? readOwn<{ hold_ms: number; statement_ms: number }>(calibrationFile)
    : null;
  writeJson(join(evidenceDir, "summary.json"), {
    calibration,
    cells: rows,
    control_delay_ms: controlDelayMs,
    cpus: provenance.cpus,
    failures,
    history_latency_ms: historyLatencyMs,
    negative_controls: controls,
    negative_controls_skipped: skipped,
    production_latency: productionLatency,
    provenance,
  });
  const lines = [
    "# results-many-heads.sh",
    "",
    `The runner had ${provenance.cpus} CPUs.`,
    ...Object.entries(provenance.servers).map(
      ([label, server]) =>
        `The ${label} server is ${server?.commit ?? "unknown"} (envoy-dispatch ${server?.sha256 ?? "unknown"}).`
    ),
    ...Object.entries(provenance.clients).map(
      ([label, client]) =>
        `The client ${label} is ${client.version} (${client.integrity}, ${client.source}).`
    ),
    `The ${controlDelayMs} ms delay on each commit-pulls request of cells 3, 4 and 6 is a stated control, not a GitHub latency.`,
    `The ${historyLatencyMs} ms latency on each history call of cells 9a, 9b, 9c and 9q is the slowest compare page timed for pull request 10241's 6,829-commit history; every other read keeps its own cost and is timed at no measured latency.`,
    "Cell 9m's fake GitHub holds each request of the route it never answers until its caller goes away, and its servers keep production's GitHub settings (githubapp.RequestTimeout 20 s, three tries a page).",
    "Cell 9r's fake GitHub holds the first request of its route until its caller goes away and answers a page's two retries 502, at the same settings.",
    ...(calibration === null
      ? []
      : [
          `Cells 9k and 9l read at production's latency on each route their read takes (${JSON.stringify(productionLatency)}), through a delay proxy that held each database chunk ${calibration.hold_ms} ms each way, from this runner's own ${calibration.statement_ms.toFixed(2)} ms a statement to ${productionStatementMs} ms${pgDelay === "off" ? "; this run read the database directly (RESULTS_MANY_HEADS_PG_DELAY=off)" : ""}.`,
        ]),
    "",
    ...table,
    "",
    "## The checker's negative controls (cell 8)",
    "",
    ...controls.map(
      (control) =>
        `- ${control.name}: ${control.rejected ? `rejected (${control.problems[0] ?? ""})` : "NOT REJECTED"}`
    ),
    ...skipped.map((name) => `- ${name}: not run, as the run chose none of the cells it reads`),
    "",
    "## Failures",
    "",
    ...(failures.length === 0 ? ["None."] : failures.map((failure) => `- ${failure}`)),
    "",
  ];
  writeFileSync(join(evidenceDir, "summary.md"), lines.join("\n"));
  console.log(table.join("\n"));
  for (const control of controls) {
    console.log(`cell 8: ${control.name}: ${control.rejected ? "rejected" : "NOT REJECTED"}`);
  }
  console.log(
    `summary: ${rows.length} cells, ${failures.length} failure(s)${failures.length === 0 ? "" : `:\n  ${failures.join("\n  ")}`}`
  );
  return failures.length === 0 ? 0 : 1;
}

if (mode === "cells") {
  try {
    for (const cell of chosenCells()) {
      console.log(
        `${cell.id} ${cell.server} ${cell.template ?? "base"} ${cell.coldRead === undefined ? "direct" : "delayed"}`
      );
    }
  } catch (error) {
    stopped("choosing the cells", error);
  }
  process.exit(0);
}
if (mode === "released") {
  const read = new Set(chosenCells().flatMap((cell) => cell.reads.map((each) => each.client)));
  for (const label of [...releasedClients, wordsClient].filter((each) => read.has(each))) {
    console.log(label);
  }
  process.exit(0);
}
if (!["seed", "seed-prior", "seed-read", "before", "cell", "report"].includes(mode ?? "")) {
  usage();
}
requireEnvironment();
if (mode === "report") process.exit(report());
const [first, second] = args;
if (first === undefined || ((mode === "cell" || mode === "before") && second === undefined)) {
  usage();
}
if (mode === "seed") {
  await seed(readOwn<Stack>(first)).catch((error: unknown) => stopped("the seed", error));
} else if (mode === "seed-prior") {
  await seedPrior(readOwn<Stack>(first)).catch((error: unknown) =>
    stopped("the prior build's seed", error)
  );
} else if (mode === "seed-read") {
  await seedRead(readOwn<Stack>(first)).catch((error: unknown) =>
    stopped("the head's cold read", error)
  );
} else if (mode === "before") {
  await beforeServer(first, readOwn<Stack>(second ?? "")).catch((error: unknown) =>
    stopped(`the setup of cell ${first}`, error)
  );
} else {
  await runCell(first, readOwn<Stack>(second ?? "")).catch((error: unknown) =>
    stopped(`cell ${first}`, error)
  );
}

import { createHmac, randomBytes } from "node:crypto";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { withDatabase } from "@legion/dispatch-e2e/pg-url";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { dispatchRequestLine, requestNumber } from "./lib/dispatch-request-line";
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
  ciOfSubject,
  clientTimeoutProblems,
  coldReadControlProblems,
  coldReadProblems,
  comparisonBasisProblems,
  credentialProblems,
  type DiagnosedRead,
  type DiagnosedTarget,
  defaultAnswerProblems,
  dependencies,
  diagnosticFields,
  diagnosticsProblems,
  diffSummary,
  type FailedDiscoveryRule,
  failedDiscoveryProblems,
  fieldNumber,
  fixedComparisonSendProblems,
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
  type JsonObject,
  type JsonValue,
  jsonDiff,
  type KnownAdditions,
  type LogFields,
  linkedHeadReadProblems,
  logLinesOf,
  mapCauseErrors,
  maxHistoryCommits,
  mergedOnlyFaultProblems,
  mergedOnlyHealthyProblems,
  middleMergeAnswerProblems,
  middleMergePrintedProblems,
  namesPullHead,
  normalizeAnswer,
  normalizeText,
  notKnownChecks,
  numberOf,
  objectOf,
  objectsOf,
  oncePerKeyProblems,
  oracleWithUnreadBranchResult,
  ownDeadlineText,
  parsedJson,
  passLineOf,
  passOf,
  plantedLegacySends,
  type ReadFailedWordsRule,
  type ReconcileEvidence,
  rateReadingMessage,
  rateReadingProblems,
  readFailedProblems,
  readFailedWordsProblems,
  reconcileProblems,
  resultsReadCallCap,
  type StoredHead,
  type StoredHeadTime,
  standsOf,
  statementMsOf,
  stopControlProblems,
  textDiff,
  textOf,
  unreadAttributionProblems,
  unreadCIProblems,
  withoutAppRoutes,
  withoutKnownAdditions,
  writerOrderedOracle,
} from "./results-many-heads-answers";
import {
  type CIRun,
  checkRunLink,
  ciDeliveriesOf,
  coldHistoryCheck,
  coldHistoryOf,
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
  repositoryId,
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
const serverUrl = process.env.RESULTS_MANY_HEADS_DATABASE_URL ?? "";
const database = process.env.RESULTS_MANY_HEADS_DATABASE ?? "";
const databaseUrl = serverUrl === "" || database === "" ? "" : withDatabase(serverUrl, database);
const workDir = process.env.RESULTS_MANY_HEADS_WORK ?? "";
const evidenceDir = process.env.RESULTS_MANY_HEADS_EVIDENCE ?? "";
const pgDelay = process.env.RESULTS_MANY_HEADS_PG_DELAY ?? "on";
const webhookSecret = process.env.RESULTS_MANY_HEADS_WEBHOOK_SECRET ?? "";

function usage(): never {
  process.stderr.write(
    "usage: bun results-many-heads.ts cells | released | seed <stack.json> |\n" +
      "  seed-stored <stack.json> | seed-prior <stack.json> | seed-read <stack.json> |\n" +
      "  seed-cold-history <stack.json> | record-cold-misses <stack.json> |\n" +
      "  github-paths <fake URL> <log file> | before <id> <stack.json> | cell <id> <stack.json> | report\n" +
      "  the seed, before, cell and report modes read RESULTS_MANY_HEADS_AGENT_TOKEN,\n" +
      "  RESULTS_MANY_HEADS_DATABASE_URL, RESULTS_MANY_HEADS_DATABASE, RESULTS_MANY_HEADS_WORK,\n" +
      "  RESULTS_MANY_HEADS_EVIDENCE and RESULTS_MANY_HEADS_WEBHOOK_SECRET\n"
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

type ServerLabel = "base" | "head" | "prior" | "before" | "serial";
type Template = "base" | "prior" | "before" | "read" | "stored";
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

type HangKind =
  | "commit-pulls"
  | "pull-unproven"
  | "pull-merge"
  | "commit-list"
  | "compare"
  | "check-runs"
  | "compares"
  | "repository";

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
  | { readonly kind: "cold-read-control" }
  | { readonly kind: "writer-control" }
  | { readonly kind: "cold-history" | "cold-history-control" }
  | { readonly kind: "unrecorded-pull" | "unrecorded-pull-control" };

const controlJudges: readonly Judge["kind"][] = [
  "timeout",
  "history-control",
  "stop-control",
  "cold-read-control",
  "cold-history-control",
  "unrecorded-pull-control",
  "writer-control",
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
  readonly incompleteCI?: boolean;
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
      server: "serial",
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
  for (const control of [true, false]) {
    cells.push(
      {
        delayMs: 0,
        id: `c9508-unrecorded-pull${control ? "-baseline" : ""}`,
        judge: { kind: control ? "unrecorded-pull-control" : "unrecorded-pull" },
        plan: "unrecorded-pull",
        reads: [mainRead("json"), mainRead("v2")],
        server: control ? "base" : "head",
      },
      {
        delayMs: 0,
        id: `c7179-cold-long-history-miss${control ? "-every-get" : ""}`,
        judge: { kind: control ? "cold-history-control" : "cold-history" },
        plan: "cold-long-history-miss",
        reads: (["json", "v2"] as const).flatMap((form) => {
          const read: ReadSpec = { ...historyRead("merged31"), form };
          return [read, read];
        }),
        server: "head",
      }
    );
  }
  return cells.flatMap((cell): Cell[] => {
    const head: Cell =
      cell.server === "prior" || cell.server === "before"
        ? { ...cell, template: cell.server }
        : [
              "1",
              "2",
              "4",
              "5a",
              "5b",
              "5b2",
              "5c",
              "5d",
              "5e",
              "5f",
              "5g",
              "5h",
              "5i",
              "6",
            ].includes(cell.plan) ||
            (cell.plan === "3" && cell.server === "head") ||
            ciFaultCell(cell)
          ? { ...cell, template: "stored" }
          : cell;
    if (!needsWriterControl(head)) return [head];
    return [
      {
        ...cell,
        id: `${cell.id}-baseline`,
        coldRead: undefined,
        judge: { kind: "writer-control" },
        server: "base",
        template: head.template === "prior" || head.template === "stored" ? head.template : "base",
      },
      head,
    ];
  });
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
      template: "stored",
    },
    {
      coldRead: "expired",
      delayMs: 0,
      id: "c9l-expired-read-head",
      judge: { kind: "cold-read" },
      plan: "9l",
      reads: [mainRead("json")],
      server: "head",
      template: "stored",
    },
  ];
}

const historyRead = (issue: HistoryRole): ReadSpec => ({ client: "head", form: "json", issue });

function historyCellsOf(): Cell[] {
  const cells: Cell[] = [];
  const controls: Readonly<Record<Exclude<ServerLabel, "serial">, Judge>> = {
    base: { kind: "history" },
    before: { kind: "stop-control" },
    head: { kind: "history" },
    prior: { kind: "history-control" },
  };
  const cell = (
    fields: Omit<Cell, "delayMs" | "judge" | "server"> & {
      readonly judge?: Judge;
      readonly server: Exclude<ServerLabel, "serial">;
    }
  ): Cell => ({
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
    const servers = hangControlled.includes(hang)
      ? (["before", "head"] as const)
      : (["head"] as const);
    for (const server of servers) {
      cells.push({
        delayMs: 0,
        hang,
        id: `c9m-${hang}-${server}`,
        judge: server === "before" ? { kind: "timeout" } : { kind: "hang" },
        plan: "9m",
        reads,
        server,
      });
    }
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
      id: "c9j-check-runs-incomplete-head",
      incompleteCI: true,
      plan: "9j",
      reads: [mainRead("json")],
      server: "head",
    })
  );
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

const hangKinds: readonly HangKind[] = [
  "commit-pulls",
  "pull-unproven",
  "pull-merge",
  "commit-list",
  "compare",
  "check-runs",
  "compares",
  "repository",
];
const hangControlled: readonly HangKind[] = [
  "commit-pulls",
  "pull-unproven",
  "pull-merge",
  "compares",
  "repository",
];

function isColdHistory(cell: Cell): boolean {
  return cell.judge.kind === "cold-history" || cell.judge.kind === "cold-history-control";
}

function isUnrecordedPull(cell: Cell): boolean {
  return cell.judge.kind === "unrecorded-pull" || cell.judge.kind === "unrecorded-pull-control";
}

function needsWriterControl(cell: Cell): boolean {
  return (
    cell.server === "head" &&
    cell.reads.length > 0 &&
    (cell.plan === "5h" || /^9[a-o]$/.test(cell.plan))
  );
}

function ciFaultCell(cell: Cell): boolean {
  return (
    cell.server === "head" &&
    (cell.fault === "5e" ||
      cell.diagnosis?.dependency === "check-runs" ||
      cell.hang === "check-runs" ||
      cell.incompleteCI === true)
  );
}

function feedsCIRecord(cell: Cell): boolean {
  return (
    cell.server === "head" &&
    cell.credentials !== true &&
    !(cell.diagnosis !== undefined && isAppCall(cell.diagnosis.dependency))
  );
}

function dependenciesOf(cell: Cell): string[] {
  const writerControl = needsWriterControl(cell) ? [`${cell.id}-baseline`] : [];
  if (ciFaultCell(cell)) {
    return [...writerControl, "c1-json", ...(cell.fault === "5e" ? ["c5e-base"] : [])];
  }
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
      return [
        ...writerControl,
        ...[j.beside, j.oracle].filter((id): id is string => id !== undefined),
      ];
    case "cold-history":
      return [`${cell.id}-every-get`];
    case "unrecorded-pull":
      return [`${cell.id}-baseline`];
    default:
      return writerControl;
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
  readonly github_sends_file?: string;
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
    RESULTS_MANY_HEADS_DATABASE: database,
    RESULTS_MANY_HEADS_DATABASE_URL: serverUrl,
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

async function feedCIRecord(stack: Stack, manifest: Manifest, cell: Cell): Promise<string> {
  const listener = stack.listener_url;
  if (!listener) throw new Error("a head stack runs no listener");
  const servingBefore = await psql(databaseUrl, "select serving from ci_lane_serving");
  if (servingBefore !== "f")
    throw new Error(`the cell starts with CI record serving ${servingBefore}, want false`);
  await awaitFact("the CI intake to record its copy and repair positions", 60_000, async () =>
    (await psql(
      databaseUrl,
      `select count(*) from ci_event_positions where worker = 0
         and durable in ('dispatch-ci-copies', 'dispatch-ci-notifications')`
    )) === "2"
      ? ""
      : "the CI intake has not recorded both worker-zero positions"
  );
  const generation = await psql(
    databaseUrl,
    `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
     select 1, 'activate', 'results-many-heads-long-ago', 'results-many-heads', '${ciLaneActivatedAt}',
       stream_epoch, 0, 'lane-control:1:results-many-heads-long-ago', '{}'
     from ci_event_positions where durable = 'dispatch-ci-notifications' and worker = 0
     returning generation`
  );
  if (generation !== "1") throw new Error("could not activate the head cell's CI checkpoint");
  const posted: string[] = [];
  for (const run of manifest.ci_runs) {
    const target = ciFaultCell(cell) && `${run.repo}@${run.head}` === manifest.targets.ci_head;
    if (target && cell.incompleteCI !== true) continue;
    for (const { body, event } of ciDeliveriesOf(run, target ? 2 : 1)) {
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
      if (!target || event !== "check_suite") posted.push(delivery);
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
  const servingAfter = await psql(databaseUrl, "select serving from ci_lane_serving");
  writeJson(join(stack.cell_dir, "ci-serving.json"), {
    before: servingBefore,
    after: servingAfter,
  });
  if (servingAfter !== "t") throw new Error(`the CI record is serving ${servingAfter}, want true`);
  return `fed Dispatch's CI record through the listener (${posted.length} deliveries)`;
}

async function seed(stack: Stack, kind: "base" | "stored" | "prior" | "before"): Promise<Manifest> {
  const storedFacts = kind === "stored";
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
          database_id: repositoryId(repo),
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
  const announced = storedFacts ? pulls : pulls.filter((pull) => pull.announced);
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
    ...(storedFacts ? [] : pulls.filter((each) => !each.announced)),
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
  const manifestName = kind === "base" ? "manifest.json" : `${kind}-manifest.json`;
  writeJson(join(workDir, manifestName), manifest);
  writeJson(join(evidenceDir, manifestName), manifest);
  if (kind === "base") writeJson(join(workDir, "github-seed.json"), manifest.github_seed);
  console.log(
    `seed: ${key} holds ${counted}, its six history checks ${manifest.cardinality.rows} results at ${manifest.cardinality.distinct_commits} commits; ${manifest.open_heads.length} open heads in ${new Set(manifest.open_heads.map((head) => head.repo)).size} repositories and ${manifest.merged} merged; ${mergedOnlyKey} has merged pull requests only as far as its envelopes tell; the history case's ${historyRoles.length} issues hold ${history.results.length} results in ${historyRepo}; ${Math.round((Date.now() - started) / 1000)} s`
  );
  await nats.close();
  return manifest;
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
  const text = readFileSync(log).subarray(from).toString("utf8");
  const results = /^\/api\/v[12]\/issues\/\{key\}\/(results|checks)$/;
  return text.split("\n").flatMap((line): AccessLine[] => {
    const request = dispatchRequestLine(line);
    if (typeof request?.route !== "string" || !results.test(request.route)) return [];
    return [
      {
        bytes: requestNumber(request.bytes) ?? null,
        db_calls: requestNumber(request.db_calls) ?? null,
        db_ms: requestNumber(request.db_ms) ?? null,
        elapsed_ms: requestNumber(request.elapsed_ms) ?? null,
        github_calls: requestNumber(request.github_calls) ?? null,
        github_history_calls: requestNumber(request.github_history_calls) ?? 0,
        line,
        log_id: typeof request.log_id === "string" ? request.log_id : "",
        path: typeof request.path === "string" ? request.path : "",
        status: requestNumber(request.status) ?? null,
      },
    ];
  });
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
  readonly fault: HangFault;
  readonly causes: readonly HungCause[];
  readonly chained: readonly string[];
  readonly checks: readonly string[];
}

type HangFault = {
  readonly route: string;
  readonly key?: string | null;
  readonly repo?: string;
  readonly count: number;
  readonly status: "never";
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
        dependency: dependencies.storedHeads,
        errors: oneTry,
        names: { number: String(a3.number) },
        repo: manifest.history.repo,
      },
    ],
    chained: [],
    checks: manifest.history.checks.y3 ?? [],
    fault: never({ key, route }),
  });
  switch (kind) {
    case "commit-pulls":
      return {
        causes: [
          {
            dependency: dependencies.commitPulls,
            errors: tries,
            names: { commit: commitOf(t.unannounced_head) },
            repo: own,
          },
        ],
        chained: [],
        checks: manifest.checks
          .filter((check) => check.issue === "main" && check.when === "before_merge")
          .map((check) => check.id),
        fault: never({ key: t.unannounced_head, route: "commit_pulls" }),
      };
    case "pull-unproven":
    case "pull-merge":
      return {
        causes: [
          {
            dependency: dependencies.pull,
            errors: tries,
            names: { number: String(t.merged_reread) },
            repo: own,
          },
        ],
        chained: [],
        checks: ["c-after", "c-default"],
        fault: never({ key: `${own}#${t.merged_reread}`, route: "pull" }),
      };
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
        chained: [],
        checks: ["c-ci"],
        fault: never({ key: t.ci_head, route: "check_runs" }),
      };
    case "compares": {
      const commit = manifest.recorded.find((each) => each.check === "c-default")?.commit ?? "";
      const merge = manifest.recorded.find((each) => each.check === "c-after")?.commit ?? "";
      return {
        causes: [
          {
            dependency: dependencies.onBranch,
            errors: oneTry,
            names: { branch: "main" },
            repo: own,
          },
          { dependency: dependencies.holds, errors: oneTry, names: { commit, merge }, repo: own },
        ],
        chained: [dependencies.onBranch, dependencies.holds],
        checks: ["d-branch-1", "d-branch-2", "d-branch-3", "d-branch-4", "c-default"],
        fault: never({ repo: own, route: "compare" }),
      };
    }
    case "repository":
      return {
        causes: [own, ...manifest.linked].map((repo) => ({
          dependency: dependencies.defaultBranch,
          errors: oneTry,
          names: {},
          repo,
        })),
        chained: [dependencies.defaultBranch],
        checks: manifest.checks.filter((check) => check.issue === "main").map((check) => check.id),
        fault: never({ route: "repository" }),
      };
  }
}

function faultsOfCell(cell: Cell, manifest: Manifest): Record<string, unknown>[] {
  if (cell.hang !== undefined) return [hangOf(cell.hang, manifest).fault];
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
  if (cell.coldRead !== undefined || isColdHistory(cell)) return productionLatency;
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
  if (cell.server === "head") {
    switch (cell.history) {
      case "merged31":
        return ["long_a", "long_b", "long_c", "sized"];
      case "sized":
        return ["sized"];
      case "read-through":
        return ["a3", "a4", "a5", "a7"];
      case "a10":
        return ["a10"];
      case "closed-a8":
        return ["closed_a8"];
      case "closed-a10":
        return ["closed_a10"];
    }
    if (
      ["commit-list", "compare"].includes(cell.hang ?? "") ||
      ["history", "pull", "commit-list"].includes(cell.diagnosis?.dependency ?? "")
    )
      return ["a3"];
  }
  if (cell.history === "intake" && cell.judge.kind !== "writer-control") return ["a3", "a4", "a5"];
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

async function githubMetricsOf(
  stack: Stack,
  caller: string,
  file: string
): Promise<Record<string, number>> {
  const response = await fetch(new URL("/metrics", stack.dispatch_url));
  const text = await response.text();
  if (!response.ok) {
    throw new Error(`GET /metrics answered ${response.status} ${text.slice(0, 300)}`);
  }
  writeFileSync(join(stack.cell_dir, file), text);
  return githubCallsByInstallation(text, caller);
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
  await recordGuardResult(
    stack,
    manifest.merged_only_issue,
    manifest.merged_only.check,
    manifest.merged_only.revealing_commit
  );
  if (!answered((await routes()).installation, manifest.own, 200)) {
    throw new Error(
      `the read of ${manifest.merged_only_issue} looked up no installation of ${manifest.own}`
    );
  }
  return `before injecting the fault, the rate reader minted tokens for ${installations.join(", ")} and the result writer looked up ${manifest.own}`;
}

function manifestForCell(cell: Cell): Manifest {
  const template = cell.template;
  const name =
    template === "stored" || template === "prior" || template === "before"
      ? `${template}-manifest.json`
      : "manifest.json";
  return readOwn<Manifest>(join(workDir, name));
}

async function beforeServer(id: string, stack: Stack): Promise<void> {
  const cell = cellsOf().find((each) => each.id === id);
  if (cell === undefined) throw new Error(`no cell ${id}`);
  const manifest = manifestForCell(cell);
  if (cell.template === "prior" || cell.template === "before" || cell.template === "stored") {
    await fixture(stack, "PUT", "/__fixture/repos", manifest.github_seed);
  }
  if (cell.template === "stored" && cell.fault !== undefined) {
    await leaveFaultTargetsUnrecorded(cell.fault, manifest);
  }
  const settings: Record<string, string> = {};
  if ((cell.server === "head" || cell.server === "before") && cell.history !== "reconcile") {
    settings.DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL = farReconcileInterval;
  }
  if (cell.judge.kind === "cold-history-control") {
    settings.DISPATCH_TEST_RESULTS_MISS_MODE = "every_get";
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
  const reread = cell.hang ?? cell.diagnosis?.dependency;
  if (reread === "pull-unproven" || reread === "pull-merge") {
    await prepareReread(reread, stack, manifest);
  }
  if (cell.diagnosis?.dependency === "mint") {
    const { repo } = appCallOf("mint", cell.diagnosis.status, manifest);
    await fixture(stack, "PATCH", `/__fixture/repos/${repo}`, {
      token_lifetime_s: staleTokenLifetimeS,
    });
  }
  if (cell.coldRead !== undefined && cell.server !== "head") {
    await prepareColdRead(cell.coldRead, stack, manifest);
  }
  for (const [name, value] of Object.entries(settings)) console.log(`${name}=${value}`);
}

async function leaveFaultTargetsUnrecorded(fault: FaultName, manifest: Manifest): Promise<void> {
  const target = manifest.targets;
  const numbers =
    fault === "5g" ? [2010] : ["5a", "5b", "5b2", "5f", "5i"].includes(fault) ? [404] : [];
  const keys =
    fault === "5c"
      ? target.closed_history
      : fault === "5g"
        ? [target.merged_only_revealing]
        : fault !== "5f" && numbers.length > 0
          ? [target.unannounced_head]
          : [];
  if (numbers.length > 0) {
    await psql(
      databaseUrl,
      `delete from pull_request_heads where repo = '${manifest.own}'
      and number in (${numbers.join(", ")})`
    );
  }
  if (keys.length > 0) {
    await psql(
      databaseUrl,
      `delete from commit_pull_coverage where repo = '${manifest.own}'
      and sha in (${keys.map((key) => `'${commitOf(key)}'`).join(", ")})`
    );
  }
  if (fault === "5d") {
    const commit = manifest.recorded.find((result) => result.check === "c-default")?.commit;
    if (!commit) throw new Error("the compare fault has no default-branch result");
    const key = `repo = '${manifest.own}' and branch = 'main' and sha = '${commit}'`;
    await psql(
      databaseUrl,
      `delete from branch_commit_reads where ${key};
      delete from branch_commits where ${key}`
    );
  }
}

async function seedPrior(stack: Stack): Promise<void> {
  const started = Date.now();
  const manifest = await seed(stack, "prior");
  await fixture(stack, "PUT", "/__fixture/repos", manifest.github_seed);
  const issues = manifest.history.issues;
  const seeded = manifest.history.pulls.seeded;
  const nats = await connect({ name: "results-many-heads-seed-prior", servers: stack.nats_url });
  await awaitDeliveryIntake(nats, 60_000, 250);
  await publishHistoryEnvelopes(nats, manifest, ["seeded"], 120_000);
  await awaitIntakeWrites(nats, "the prior build's seeded pull-request write");
  await nats.close();
  const stored = (await storedHeadsOf(manifest.history, ["seeded"], "prior")).seeded;
  if (stored?.issue !== issues.y_seeded || !stored.complete) {
    const requests = await fixture(stack, "GET", "/__fixture/requests");
    const reads = objectsOf(requests.log).filter(
      (entry) => entry.key === seeded.key || entry.key === seeded.compare_key
    );
    writeJson(join(stack.cell_dir, "writer.github-requests.json"), requests);
    note(`prior seed requests for ${seeded.key}: ${JSON.stringify(reads)}`);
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

let manifestAdditions: KnownAdditions | undefined;

function knownAdditions(): KnownAdditions {
  if (manifestAdditions === undefined) {
    const file = join(workDir, "manifest.json");
    const manifest = existsSync(file) ? readOwn<Manifest>(file) : undefined;
    const repositories = new Map<string, string>(
      manifest === undefined
        ? []
        : [
            [manifest.issue, manifest.own],
            [manifest.merged_only_issue, manifest.own],
          ]
    );
    const links = new Map(
      (manifest?.ci_runs ?? []).map((run) => [`${run.repo}@${run.head}`, checkRunLink(run)])
    );
    manifestAdditions = {
      ownRepository: (issueKey) => repositories.get(issueKey),
      runLink: (repo, commit) => links.get(`${repo}@${commit}`),
    };
  }
  return manifestAdditions;
}

function answerDiff(
  got: JsonValue,
  want: JsonValue,
  origins = githubOrigins(),
  accept = true
): string[] {
  const compared = accept ? withoutKnownAdditions(got, want, knownAdditions()) : got;
  return jsonDiff(normalizeAnswer(compared, origins).value, normalizeAnswer(want, origins).value);
}

function printedPair(got: string, want: string): readonly [string, string] {
  let answer: JsonValue;
  let expected: JsonValue;
  try {
    answer = parsedJson(got);
    expected = parsedJson(want);
  } catch {
    return [got, want];
  }
  if (
    got !== `${JSON.stringify(answer, null, 2)}\n` ||
    want !== `${JSON.stringify(expected, null, 2)}\n`
  ) {
    return [got, want];
  }
  return [
    `${JSON.stringify(withoutKnownAdditions(answer, expected, knownAdditions()), null, 2)}\n`,
    want,
  ];
}

function printedDiff(got: string, want: string, json: boolean): string[] {
  const [printed, expected] = json ? printedPair(got, want) : [got, want];
  const origins = githubOrigins();
  return textDiff(normalizeText(printed, origins).value, normalizeText(expected, origins).value);
}

interface RankedOracle {
  readonly heads: StoredHeadTime[];
  readonly provenance: Provenance;
  readonly dispatchUrl: string;
}

async function oracleWithWriterOrder(
  baseline: LoadedRead,
  spec: ReadSpec,
  manifest: Manifest,
  ranked: RankedOracle | undefined
): Promise<LoadedRead> {
  const answer = answerOf(baseline);
  if (!ranked || answer === undefined || spec.form === "at-open" || spec.form === "at-none") {
    return baseline;
  }
  const expected = writerOrderedOracle(answer, manifest.own, ranked.heads);
  if (spec.form === "v2") return { ...baseline, answers: [expected] };
  const client = ranked.provenance.clients[spec.client];
  if (client === undefined)
    throw new Error(`no packed client ${spec.client} for the ordered oracle`);
  const path = issuePath(issueKeyOf(spec.issue, manifest), "/results");
  let answered = false;
  const proxy = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const requested = new URL(request.url);
      if (request.method === "GET" && requested.pathname === "/api/v1/whoami") {
        const headers = new Headers(request.headers);
        headers.delete("host");
        return fetch(new URL(requested.pathname, ranked.dispatchUrl), {
          headers,
          redirect: "manual",
        });
      }
      if (request.method !== "GET" || requested.pathname !== path) {
        return new Response("No such oracle route", { status: 404 });
      }
      answered = true;
      return Response.json(expected);
    },
  });
  try {
    const printed = await runDispatchCommand(
      [join(client.dir, "bin", "dispatch")],
      argvOf(spec, manifest),
      {
        killAfterMs: clientBoundMs,
        session,
        token: agentToken,
        url: proxy.url.toString(),
      }
    );
    if (!answered || printed.code !== 0) {
      throw new Error(
        `the ${spec.client} client could not render the ordered oracle (exit ${printed.code}): ${(printed.stderr || printed.stdout).trim().slice(0, 400)}`
      );
    }
    return { ...baseline, answers: [expected], stdout: printed.stdout };
  } finally {
    await proxy.stop(true);
  }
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
    if (diff.length > 0) problems.push(`the answer differs from ${wantId}'s: ${diffSummary(diff)}`);
    lines.push(...diff.map((line) => `answer ${line}`));
  }
  if (read.record.form !== "v2") {
    const diff = printedDiff(
      read.stdout,
      want.stdout,
      read.record.form === "json" && want.record.form === "json"
    );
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

function writerRequestsOf(dir: string): JsonObject | null {
  const file = join(dir, "writer.github-requests.json");
  return existsSync(file) ? readOwn<JsonObject>(file) : null;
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
  manifest: Manifest,
  writer: JsonObject | null,
  keep: (name: string, diff: readonly string[]) => void
): string[] {
  const answer = answerOf(read);
  if (answer === undefined) return [];
  const t = manifest.targets;
  const writerRoutes = objectOf(writer?.routes ?? routes);
  if (fault === "5g") {
    return [
      ...mergedOnlyFaultProblems(answer, manifest),
      ...commitPullCountProblems(writerRoutes, [t.merged_only_revealing], 1),
    ];
  }
  if (fault === "5f") {
    const problems = unreadAttributionProblems(answer);
    const first = answerOf(firstRead);
    if (read !== firstRead && first !== undefined) {
      const diff = answerDiff(answer, first, githubOrigins(), false);
      keep("first-read-difference", diff);
      if (diff.length > 0)
        problems.push(`the second read differs from the first: ${diffSummary(diff)}`);
    }
    return problems;
  }
  if (fault === "5e") {
    const problems: string[] = [];
    if (oracle === undefined) problems.push("the oracle holds no complete answer to compare with");
    else {
      const diff = answerDiff(answer, oracle);
      keep("oracle-difference", diff);
      if (diff.length > 0)
        problems.push(`the head's answer differs from the oracle's: ${diffSummary(diff)}`);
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
    if (oracle === undefined) return ["the healthy oracle has no complete answer"];
    const commit = manifest.recorded.find((result) => result.check === "c-default")?.commit;
    if (!commit) return ["the compare fault has no default-branch result"];
    const expected = oracleWithUnreadBranchResult(oracle, commit);
    const diff = answerDiff(answer, expected);
    keep("oracle-difference", diff);
    return diff.length === 0
      ? []
      : [
          `the head differs from the healthy answer with c-default's stored read_failed: ${diffSummary(diff)}`,
        ];
  }
  if (fault === "5i" && read.record.form === "at-open") {
    return atAnswerProblems(answer, manifest.at_open);
  }
  if (oracle === undefined) return [];
  if (fault === "5b2") {
    const problems: string[] = [];
    const gateKey = textOf(objectOf(objectOf(writer?.gate).fired).key);
    if (gateKey === "") problems.push("the writer's commit-pulls gate never fired");
    const late = objectsOf(writer?.log).filter((entry) => entry.gate === "after_release");
    if (late.length !== 0)
      problems.push(`${late.length} sends followed the writer's recorded installation hold`);
    const held = new Set(
      objectsOf(writer?.log)
        .filter(
          (entry) =>
            entry.route === "commit_pulls" && ["fired", "held"].includes(textOf(entry.gate))
        )
        .map((entry) => commitOf(textOf(entry.key)))
    );
    return problems.concat(
      failedDiscoveryProblems(answer, oracle, failedDiscoveryRuleOf(fault, manifest, held))
    );
  }
  const keys = fault === "5c" ? t.closed_history : [t.unannounced_head];
  const problems = failedDiscoveryProblems(answer, oracle, failedDiscoveryRuleOf(fault, manifest));
  problems.push(...commitPullCountProblems(writerRoutes, keys, fault === "5a" ? 3 : 1));
  if (fault === "5i" && (read.record.form === "full" || read.record.form === "brief")) {
    problems.push(
      ...headReadFailedWordsProblems(answer, read.stdout, readFailedWordsRuleOf(fault, manifest))
    );
  }
  return problems;
}

function commitPullCountProblems(
  routes: JsonObject,
  keys: readonly string[],
  want: number
): string[] {
  const asked = objectOf(routes.commit_pulls);
  return keys.flatMap((key) => {
    const counts = objectOf(asked[key]);
    return counts.requests === want && counts.fetches === 1
      ? []
      : [
          `writer commit_pulls ${key}: ${textOf(counts.requests) || "0"} sends, ${textOf(counts.fetches) || "0"} fetches, want ${want} sends and one fetch`,
        ];
  });
}

function noDiscoveryProblems(read: ReadRecord): string[] {
  const commitPulls = read.github.requests_by_route.commit_pulls ?? 0;
  return commitPulls === 0 && read.github.history_calls === 0
    ? []
    : [
        `${read.form} GET made ${commitPulls} commit-pulls requests and ${read.github.history_calls} history requests`,
      ];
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

const middleMergeFailures = [
  { number: 70, checks: ["k5", "k6", "k7", "k8"] },
  { number: 71, checks: ["k6", "k8"] },
] as const;
const middleMergeFailure = "GitHub answered status 502";
const middleMergeWriter = (number: number) => `middle-merge-writer-${number}`;

function middleMergeTarget(number: number): DiagnosedTarget {
  return {
    names: { dependency: dependencies.history, number: String(number) },
    repo: middleMerge.own,
    status: 502,
  };
}

function middleMergeCauseProblems(
  lines: readonly LogFields[],
  logId: string,
  failedAt: string
): string[] {
  const problems: string[] = [];
  const causes = causeLinesOf(lines, logId);
  for (const { number, checks } of middleMergeFailures) {
    const matching = causes.filter(
      (line) =>
        line.dependency === dependencies.history &&
        line.repo === middleMerge.own &&
        textOf(line.number) === String(number)
    );
    const [cause] = matching;
    if (matching.length !== 1 || cause === undefined) {
      problems.push(`#${number}: ${matching.length} matching cause lines, want one`);
      continue;
    }
    const names = Array.isArray(cause.checks)
      ? cause.checks.map(textOf)
      : textOf(cause.checks)
          .replace(/^\[|\]$/g, "")
          .split(" ")
          .filter(Boolean);
    const named = names.sort().join(",");
    if (named !== checks.join(",")) {
      problems.push(`#${number}: cause names checks ${named}, want ${checks.join(",")}`);
    }
    if (
      cause.earlier_log_id !== middleMergeWriter(number) ||
      cause.earlier_error !== middleMergeFailure ||
      Date.parse(textOf(cause.earlier_at)) !== Date.parse(failedAt)
    ) {
      problems.push(`#${number}: cause does not name its stored writer, error and time`);
    }
  }
  return problems;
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
  const requests = writerRequestsOf(dir) ?? githubRequestsOf(dir, record);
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
  kind: HangKind,
  dir: string,
  read: LoadedRead,
  manifest: Manifest,
  fed: boolean
): { problems: string[]; notes: string[]; diagnosed: DiagnosedRead } {
  const hang = hangOf(kind, manifest);
  const routes = routesOf(dir, read.record);
  const writerRoutes = objectOf(writerRequestsOf(dir)?.routes);
  const lines = serverLinesOf(dir);
  const diagnosed = diagnosedOf(read, "read");
  const answer = answerOf(read);
  const { key: hungKey, route } = hang.fault;
  const hung = Object.entries(objectOf(writerRoutes[route]))
    .filter(([key]) => hungKey === undefined || hungKey === null || key === hungKey)
    .map(([key, counts]) => `${key} ${JSON.stringify(objectOf(counts).statuses)}`);
  const problems = [
    ...(hung.length === 0 ? [`the writer did not ask the hung route ${route}`] : []),
    ...boundProblems(read, routes, true, fed),
    ...historyPeakProblems(read.record.github.peak_compare_history_in_flight, {
      atMost: resultsReadCallCap,
    }),
    ...answerBoundProblems(read.record.request?.elapsed_ms ?? null),
    ...(answer === undefined ? [] : readFailedProblems(answer, hang.checks)),
    ...diagnosticsProblems(lines, [diagnosed]),
    ...hungCauseProblems(lines, diagnosed.log_id, hang.causes, hang.chained),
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
  const writer = cell.server === "head" ? writerRequestsOf(dir) : null;
  const writerRoutes = objectOf(writer?.routes);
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
  const measuredRoutes = (read: LoadedRead) =>
    writer === null ? routesOf(dir, read.record) : writerRoutes;
  const pagesOf = (read: LoadedRead, route: string, key: string | null) =>
    Object.keys(objectOf(objectOf(objectOf(measuredRoutes(read)[route])[key ?? ""]).pages));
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
    return writer === null
      ? historyTimingProblems(timingOf(read), clientBoundMs)
      : answerBoundProblems(read.record.request?.elapsed_ms ?? null);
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
        ...historyPeakProblems(
          writer === null
            ? first.record.github.peak_compare_history_in_flight
            : (numberOf(objectOf(writer.peak_in_flight).compare_history) ?? 0),
          { atLeast: 2 }
        ),
        ...timed(first),
        ...walkProblems(measuredRoutes(first), h, ["long_a", "long_b", "long_c", "sized"]),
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
        ...walkProblems(measuredRoutes(first), h, ["sized"]),
        ...historyStopProblems(lines)
      );
      const want = 3 + 1 + h.pulls.sized.pages;
      const counted =
        writer === null
          ? (first.record.request?.github_history_calls ?? null)
          : objectsOf(writer.log).filter((entry) =>
              ["pull_commits", "pull", "compare_history"].includes(textOf(entry.route))
            ).length;
      if (counted !== want || (writer === null && counted !== first.record.github.history_calls)) {
        problems.push(
          `${counted ?? "no"} measured history calls, want ${want}: three list pages, the pull request and ${h.pulls.sized.pages} compare pages`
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
          objectOf(objectOf(measuredRoutes(a7).compare_history)[h.pulls.a7.compare_key ?? ""])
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
      const routes = measuredRoutes(first);
      const pulls = objectOf(routes.commit_pulls);
      const fetched = numberOf(objectOf(pulls[`${h.repo}@${h.seeded_result}`]).fetches) ?? 0;
      if (fetched !== 1) {
        problems.push(
          `the writer fetched the pull requests of ${h.seeded_result.slice(0, 12)} ${fetched} times, want once`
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
      const captured = join(dir, "writer.coverage.json");
      const stored = existsSync(captured) ? objectsOf(readOwn<JsonValue>(captured)) : [];
      const earlier = textOf(stored.find((row) => row.sha === commitOf(unannounced))?.failed_by);
      diagnosed.push(
        diagnosedOf(a, "read 1", claimed, earlier),
        diagnosedOf(b, "read 2", claimed, earlier)
      );
      const pulls = objectOf(routesOf(dir, b.record).commit_pulls);
      const asked = numberOf(objectOf(pulls[unannounced]).requests) ?? 0;
      if (asked > 0) {
        problems.push(
          `read 2 asked GitHub for ${unannounced}'s pull requests ${asked} times, though the writer's failed read is stored`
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
        "a failed stored-heads read cannot be planted in the real process: api/results_diagnostics_test.go's rows prove it; a GitHub that never answers a route is cell 9m's"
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
      ...noDiscoveryProblems(read.record),
    ],
  };
}

async function judge(
  cell: Cell,
  dir: string,
  reads: readonly ReadRecord[],
  rows: readonly CredentialRow[],
  manifest: Manifest,
  evidence: HistoryEvidence | null,
  ranked?: RankedOracle
): Promise<{
  problems: string[];
  notes: string[];
  diagnosed: DiagnosedRead[];
  cold_read: ColdReadFigures | null;
}> {
  const problems: string[] = [];
  const notes: string[] = [];
  const diagnosed: DiagnosedRead[] = [];
  const loaded = reads.map((record) => loadRead(dir, record));
  const first = loaded[0];
  const spec = cell.reads[0] ?? mainRead("full");
  const j = cell.judge;
  const fed = feedsCIRecord(cell);
  const writer = writerRequestsOf(dir);
  if (cell.server === "head") problems.push(...reads.flatMap(noDiscoveryProblems));
  if (cell.server === "base" && cell.fault !== undefined && cell.fault !== "5e") {
    const moved =
      cell.fault === "5d"
        ? reads.some((read) => (read.github.requests_by_route.compare ?? 0) > 0)
        : reads.flatMap(noDiscoveryProblems).length > 0;
    if (!moved) problems.push("the baseline did not perform the read now moved to the writer");
  }
  const legacyCI =
    (cell.server === "base" && cell.fault === "5e") ||
    (j.kind === "writer-control" &&
      (cell.hang === "check-runs" ||
        cell.diagnosis?.dependency === "check-runs" ||
        cell.incompleteCI));
  if (legacyCI) {
    const sends = reads.flatMap((read) =>
      ciListSends(githubRequestsOf(dir, read), manifest.targets.ci_head)
    );
    if (!sends.some((send) => (cell.incompleteCI ? send.status === 200 : send.fault === true))) {
      problems.push("the baseline GET did not read the target's check runs from GitHub");
    }
  }
  if (j.kind === "writer-control") {
    const rejected = reads.flatMap(noDiscoveryProblems);
    if (cell.hang === "pull-unproven" || cell.hang === "repository") {
      const { route, key } = hangOf(cell.hang, manifest).fault;
      const sends = reads.reduce(
        (count, read) => count + plantedLegacySends(githubRequestsOf(dir, read), route, key),
        0
      );
      if (sends === 0) problems.push(`the baseline did not reach the planted ${route} failure`);
      else notes.push(`the baseline GET sent ${sends} request(s) to the planted ${route} failure`);
    } else if (rejected.length === 0 && !legacyCI) {
      problems.push("the baseline did not break the zero-discovery assertion");
    }
    notes.push(...rejected);
  }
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
      const expected = await oracleWithWriterOrder(want, spec, manifest, ranked);
      problems.push(...equalityProblems(first, expected, j.to, join(dir, "diff.txt")));
    }
  } else if (j.kind === "timeout") {
    if (first === undefined) problems.push("no read");
    else problems.push(...clientTimeoutProblems(clientRunOf(first), clientBoundMs));
  } else if (ciFaultCell(cell)) {
    for (const read of loaded) {
      problems.push(...boundProblems(read, routesOf(dir, read.record), true, true));
      const answer = answerOf(read);
      const oracleRead = firstReadOf("c1-json");
      const oracle = oracleRead === undefined ? undefined : answerOf(oracleRead);
      if (answer === undefined || oracle === undefined) {
        problems.push("the unread CI cell or its oracle has no complete answer");
        continue;
      }
      const check = checkOf(answer, "c-ci");
      const run = ciTarget(manifest);
      problems.push(
        ...unreadCIProblems(answer, "c-ci", run.repo, run.head, "proof", ciMissingCause(cell, run))
      );
      if (read.record.github.requests !== 0)
        problems.push(`the unread CI GET sent ${read.record.github.requests} requests`);
      const expected = ranked ? writerOrderedOracle(oracle, manifest.own, ranked.heads) : oracle;
      const wanted = checkOf(expected, "c-ci").compared_with;
      if (wanted === undefined || check.compared_with === undefined)
        problems.push("c-ci has no comparison bases");
      else problems.push(...answerDiff(check.compared_with, wanted));
    }
  } else if (j.kind === "fault") {
    const oracleRead = firstReadOf(j.oracle);
    const oracle = oracleRead === undefined ? undefined : answerOf(oracleRead);
    if (oracle === undefined)
      problems.push(`${j.oracle} holds no complete answer to judge against`);
    const expected =
      oracle !== undefined && ranked && j.fault === "5d"
        ? writerOrderedOracle(oracle, manifest.own, ranked.heads)
        : oracle;
    const baseId = cell.id.replace("-head", "-base");
    const baseCell = loadCell(baseId);
    for (const [index, read] of loaded.entries()) {
      const routes = routesOf(dir, read.record);
      const baseRecord = baseCell?.reads[index];
      const baseRead =
        baseRecord === undefined ? undefined : loadRead(cellDirOf(baseId), baseRecord);
      const base = baseRead === undefined ? undefined : answerOf(baseRead);
      problems.push(...boundProblems(read, routes, true, fed));
      problems.push(
        ...faultProblems(
          j.fault,
          read,
          first ?? read,
          routes,
          expected,
          manifest,
          writer,
          (name, diff) =>
            writeFileSync(join(dir, `${name}-${index + 1}.txt`), `${diff.join("\n")}\n`)
        )
      );
      if (j.fault === "5i" && read.record.form === "at-open") {
        if (baseRead === undefined) problems.push(`${baseId} holds no read to compare with`);
        else problems.push(...equalityProblems(read, baseRead, baseId, join(dir, "diff.txt")));
      }
      const answer = answerOf(read);
      if (answer !== undefined && base !== undefined) {
        const diff = answerDiff(answer, base);
        writeFileSync(join(dir, `base-difference-${index + 1}.txt`), `${diff.join("\n")}\n`);
        notes.push(
          `beside ${baseId}: ${diff.length === 0 ? "the same answer" : diffSummary(diff, 2)}`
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
      problems.push(
        ...commitPullCountProblems(objectOf(writer?.routes), [manifest.targets.unannounced_head], 1)
      );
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
    const baseline = firstReadOf(j.to);
    const want =
      baseline === undefined
        ? undefined
        : await oracleWithWriterOrder(baseline, spec, manifest, ranked);
    const wantAnswer = want === undefined ? undefined : answerOf(want);
    if (want === undefined || wantAnswer === undefined)
      problems.push(`no answer of ${j.to} to compare with`);
    const lines: string[] = [];
    for (const [index, read] of loaded.entries()) {
      problems.push(
        ...boundProblems(read, {}, false, fed).map((problem) => `read ${index + 1}: ${problem}`)
      );
      if (want !== undefined) {
        const diff = printedDiff(
          read.stdout,
          want.stdout,
          read.record.form === "json" && want.record.form === "json"
        );
        lines.push(...diff.map((line) => `read ${index + 1} text ${line}`));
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
        lines.push(...diff.map((line) => `answer ${index + 1} ${line}`));
        if (diff.length > 0)
          problems.push(`answer ${index + 1} differs from ${j.to}'s: ${diffSummary(diff)}`);
      }
    }
    if (lines.length > 0) writeFileSync(join(dir, "diff.txt"), `${lines.join("\n")}\n`);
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
    if (first === undefined || cell.hang === undefined) {
      problems.push("the cell kept no read of a route GitHub never answers");
    } else {
      const verdict = hangVerdict(cell.hang, dir, first, manifest, fed);
      problems.push(...verdict.problems);
      notes.push(...verdict.notes);
      diagnosed.push(verdict.diagnosed);
    }
  } else if (j.kind === "middle-merge") {
    if (first === undefined) {
      problems.push("the cell kept no middle-merge read");
    } else {
      problems.push(...boundProblems(first, routesOf(dir, first.record), true, fed));
      const sends = first.record.request?.github_calls;
      const requests = first.record.github.requests;
      if (sends !== 0 || requests !== 0) {
        problems.push(
          `the middle-merge GET sent ${sends ?? "an unknown number of"} GitHub requests (fake saw ${requests}), want zero`
        );
      }
      const answer = answerOf(first);
      if (answer !== undefined) problems.push(...middleMergeAnswerProblems(answer));
      const lines = serverLinesOf(dir);
      problems.push(...middleMergePrintedProblems(first.stdout));
      const { failedAt } = readOwn<{ failedAt: string }>(join(dir, "middle-merge.json"));
      problems.push(
        ...middleMergeCauseProblems(lines, first.record.request?.log_id ?? "", failedAt)
      );
      for (const { number } of middleMergeFailures) {
        const read = diagnosedOf(
          first,
          `${cell.middleMergeCaller} middle merge #${number}`,
          middleMergeTarget(number)
        );
        diagnosed.push(read);
        problems.push(...diagnosticsProblems(lines, [read]));
      }
    }
  }
  if (!controlJudges.includes(j.kind)) problems.push(...linkedHeadsProblems(dir, reads, manifest));
  if (
    cell.history !== undefined &&
    !ciFaultCell(cell) &&
    j.kind !== "recorded" &&
    j.kind !== "stop-control" &&
    j.kind !== "writer-control"
  ) {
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
  let coldRead: ColdReadFigures | null = null;
  if (cell.coldRead !== undefined) {
    const verdict = coldReadVerdict(cell, dir, first, manifest);
    problems.push(...verdict.problems);
    notes.push(...verdict.notes);
    coldRead = verdict.figures;
  }
  return { cold_read: coldRead, diagnosed, notes, problems };
}

async function recordGuardResult(
  stack: Stack,
  issue: string,
  check: string,
  commit: string
): Promise<JsonObject> {
  return callJson(
    stack.dispatch_url,
    "POST",
    issuePath(issue, "/results"),
    {
      Authorization: `Bearer ${agentToken}`,
    },
    {
      actor: { id: session, kind: "session" },
      check,
      commit,
      negative_control: "The same check failed with the change taken out.",
      observed: `The check passed at ${commit}.`,
      role: "tester",
      run: "bash scripts/e2e/results-many-heads-history.sh",
      surface: "cli",
      verdict: "pass",
    }
  );
}

async function newGuardIssue(
  stack: Stack,
  targetProject: string,
  title: string,
  check: string
): Promise<string> {
  const base = stack.dispatch_url;
  const cookie = await devSignIn(base, person);
  const issue = textOf(
    (
      await callJson(
        base,
        "POST",
        "/api/v1/issues",
        {
          Cookie: cookie,
          Origin: new URL(base).origin,
        },
        {
          force: true,
          project: targetProject,
          title,
          spec: "A witness result exercises the production writer.\n\n:::requirement{#r1}\nRecord a result.\n:::\n",
        }
      )
    ).key
  );
  if (!issue) throw new Error(`Dispatch returned no issue key for ${title}`);
  await callJson(
    base,
    "POST",
    issuePath(issue, "/artifacts"),
    {
      Authorization: `Bearer ${agentToken}`,
    },
    {
      actor: { id: session, kind: "session" },
      content: historyVerificationOf(issue, [check]),
      name: "verification.md",
    }
  );
  await publishRoleHolders(base, agentToken, issue, { tester: session });
  return issue;
}

async function seedUnrecordedPull(stack: Stack): Promise<void> {
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const issue = await newGuardIssue(
    stack,
    project,
    "A pull request only GitHub knows about",
    "h-root"
  );
  const commit = commitOf(manifest.targets.unannounced_head);
  await recordGuardResult(stack, issue, "h-root", commit);
  await recordGuardResult(stack, issue, "h-root", manifest.at_open);
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  if (objectOf(requests.totals).requests !== 0)
    throw new Error("the keyless seed sent a GitHub request");
  writeJson(join(stack.cell_dir, "issue.json"), issue);
}

async function recordPullWitnesses(
  stack: Stack,
  cell: Cell,
  manifest: Manifest,
  gate: JsonObject | null
): Promise<{ failures: JsonObject[]; problems: string[]; notes: string[] }> {
  const target = manifest.targets;
  let keys: string[] = [];
  let targetProject = project;
  if (cell.history === "seeded-x" || cell.history === "seeded-y") {
    keys = [`${historyRepo}@${manifest.history.seeded_result}`];
    targetProject = historyProject;
  } else if (cell.history === "overlap") {
    keys = [target.unannounced_head, target.merged_only_revealing];
  } else if (cell.fault === "5c") {
    keys = [...target.closed_history];
  } else if (cell.fault === "5g") {
    keys = [target.merged_only_revealing];
  } else if (
    cell.fault === "5a" ||
    cell.fault === "5b" ||
    cell.fault === "5b2" ||
    cell.fault === "5i" ||
    cell.history === "claim" ||
    cell.hang === "commit-pulls" ||
    cell.diagnosis?.dependency === "commit-pulls"
  ) {
    keys = [target.unannounced_head];
  }
  if (keys.length === 0) return { failures: [], notes: [], problems: [] };
  const witnesses: { issue: string; commit: string }[] = [];
  for (const key of keys) {
    const commit = commitOf(key);
    const issue = await newGuardIssue(
      stack,
      targetProject,
      `A result writer reads ${commit.slice(0, 12)}`,
      "writer"
    );
    witnesses.push({ issue, commit });
  }
  await fixture(stack, "PUT", "/__fixture/requests", {});
  let release: Promise<string> | undefined;
  if (gate !== null) {
    await fixture(stack, "PUT", "/__fixture/gate", gate);
    release = releaseOnceHeld(stack, manifest);
  }
  const started = performance.now();
  await Promise.all(
    witnesses.map(({ issue, commit }) => recordGuardResult(stack, issue, "writer", commit))
  );
  const notes = release === undefined ? [] : [await release];
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  writeJson(join(stack.cell_dir, "writer.github-requests.json"), requests);
  notes.push(`result writer for ${keys.join(", ")}: ${Math.round(performance.now() - started)} ms`);
  const problems = oncePerKeyProblems(objectOf(requests.routes));
  if (cell.hang === "commit-pulls") {
    const key = keys[0];
    const attempts = objectsOf(requests.log).filter(
      (entry) => entry.route === "commit_pulls" && entry.key === key
    );
    if (
      attempts.length === 0 ||
      attempts.length > 2 ||
      attempts.some(
        (entry) =>
          entry.page !== 1 || entry.fault !== true || entry.aborted !== true || entry.status !== 0
      )
    ) {
      problems.push(
        `writer commit_pulls ${key}: want one fetch cancelled at the write deadline, with at most two sends`
      );
    }
    problems.push(...commitPullCountProblems(objectOf(requests.routes), keys, attempts.length));
  } else if (cell.fault !== "5b2") {
    const retries = cell.fault === "5a" || cell.diagnosis?.status === 502 ? 3 : 1;
    problems.push(...commitPullCountProblems(objectOf(requests.routes), keys, retries));
  }
  const repo = targetProject === historyProject ? historyRepo : manifest.own;
  const coverage = objectsOf(
    parsedJson(
      await psql(
        databaseUrl,
        `select coalesce(jsonb_agg(row_to_json(f)), '[]') from (
    select sha, unread_reason, failed_by, failure from commit_pull_coverage
    where repo = '${repo}' and sha in (${keys.map((key) => `'${commitOf(key)}'`).join(", ")})
  ) f`
      )
    )
  );
  writeJson(join(stack.cell_dir, "writer.coverage.json"), coverage);
  const failures = coverage.filter((row) => row.unread_reason === "read_failed");
  if (
    cell.hang === "commit-pulls" &&
    !failures.some(
      (row) =>
        row.sha === commitOf(target.unannounced_head) &&
        textOf(row.failed_by) &&
        textOf(row.failure).includes(githubDeadlineText)
    )
  ) {
    problems.push(
      "the writer stored no commit-pulls failure for the hung key naming its GitHub deadline"
    );
  }
  if (
    targetProject !== historyProject &&
    !failures.some((row) => textOf(row.failed_by) && textOf(row.failure))
  ) {
    problems.push("no commit-pulls read from the writer is recorded with its failure and log ID");
  }
  return { failures, notes, problems };
}

async function publishMergeWitness(
  stack: Stack,
  cell: Cell,
  manifest: Manifest,
  nats: NatsConnection
): Promise<string[]> {
  const dependency = cell.diagnosis?.dependency ?? cell.hang;
  if (
    cell.fault !== "5d" &&
    ![
      "merge",
      "compares",
      "repository",
      "installation",
      "mint",
      "pull-unproven",
      "pull-merge",
    ].includes(dependency ?? "")
  )
    return [];
  const pulls = pullsOf(manifest.issue, manifest.merged_only_issue);
  const pull = pulls.find((each) => each.number === 1196);
  if (pull === undefined) throw new Error("the fact writer has no merged pull request to settle");
  const payload = envelopeOf(pull);
  payload.updated_at = new Date().toISOString();
  if (dependency === "repository" || dependency === "installation" || dependency === "mint") {
    delete payload.default_branch;
  }
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const delivery = await publishPullRequestEnvelope(
    nats,
    pull.repo,
    payload,
    "results-merge-writer"
  );
  await awaitIntakeWrites(nats, "the merge writer to settle the issue's facts");
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  writeJson(join(stack.cell_dir, "writer.github-requests.json"), requests);
  if (cell.fault === "5d") {
    const commit = manifest.recorded.find((result) => result.check === "c-default")?.commit;
    const rows = objectsOf(
      parsedJson(
        await psql(
          databaseUrl,
          `select coalesce(json_agg(row_to_json(fact)), '[]')
      from branch_commit_reads fact where repo = '${manifest.own}' and branch = 'main' and sha = '${commit}'`
        )
      )
    );
    writeJson(join(stack.cell_dir, "writer.branch-coverage.json"), rows);
    if (
      !rows.some(
        (row) => row.unread_reason === "read_failed" && textOf(row.failed_by) && textOf(row.failure)
      )
    ) {
      return [`${delivery}: no stored failure for the default-branch result at ${commit}`];
    }
  }
  const faults = objectsOf(requests.log).filter((entry) => entry.fault === true);
  return [
    ...oncePerKeyProblems(objectOf(requests.routes)),
    ...(faults.length === 0
      ? [`${delivery}: the merge writer did not reach the planted fault`]
      : []),
  ];
}

async function settleColdReadSeed(
  stack: Stack,
  manifest: Manifest,
  nats: NatsConnection,
  kind: ColdRead
): Promise<void> {
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const repo = manifest.own;
  const started = performance.now();
  const { off_branch_commits: offBranch, title_credited: titleCredited } = manifest.cold_read;
  if (kind === "first") {
    const numbers = titleCredited.join(", ");
    await psql(
      databaseUrl,
      `update pull_request_heads set attribution_source = 'title_body'
      where repo = '${repo}' and number in (${numbers})`
    );
    const selected = pullsOf(manifest.issue, manifest.merged_only_issue).filter((pull) =>
      titleCredited.includes(pull.number)
    );
    for (const pull of selected) {
      const payload = envelopeOf(pull);
      payload.updated_at = new Date().toISOString();
      await publishPullRequestEnvelope(nats, repo, payload, "results-cold-title");
    }
    await awaitFact(
      "the merged pull request writers to replace the provisional attribution",
      120_000,
      async () => {
        const count = await psql(
          databaseUrl,
          `select count(*) from pull_request_heads
        where repo = '${repo}' and number in (${numbers}) and attribution_source = 'branch'
          and issue_key = '${manifest.issue}' and attribution_complete`
        );
        return count === String(titleCredited.length)
          ? ""
          : `${count} of ${titleCredited.length} credited`;
      }
    );
  } else {
    const commits = offBranch.map((sha) => `'${sha}'`).join(", ");
    const tip = await psql(
      databaseUrl,
      `select tip from branch_tips where repo = '${repo}' and branch = 'main'`
    );
    if (!/^[a-f0-9]{40}$/.test(tip))
      throw new Error(`the stored seed holds no main tip for ${repo}`);
    const before = await psql(
      databaseUrl,
      `select count(*) from branch_commit_reads
      where repo = '${repo}' and branch = 'main' and on_branch = false
        and compared_tip = '${tip}' and sha in (${commits})`
    );
    if (before !== String(offBranch.length))
      throw new Error(`the seed held ${before} of ${offBranch.length} negatives at ${tip}`);
    const after = randomBytes(20).toString("hex");
    const at = new Date();
    const payload = {
      after,
      before: tip,
      default_branch: "main",
      forced: "false",
      kind: "push",
      pushed_at: at.toISOString(),
      ref: "refs/heads/main",
      repo,
    };
    const seed = objectOf(parsedJson(JSON.stringify(manifest.github_seed[repo])));
    const branches = objectOf(seed.branch_commits);
    const main = [...(Array.isArray(branches.main) ? branches.main : []), after];
    await fixture(stack, "PATCH", `/__fixture/repos/${repo}`, {
      branch_commits: { ...branches, main, [after]: main },
    });
    const topic = `notifications.github.${repo.replace("/", ".")}.push.branch.main`;
    const id = `results-cold-tip-${after.slice(0, 12)}`;
    nats.publish(
      topic,
      new TextEncoder().encode(
        JSON.stringify({
          dedupe_key: id,
          event_id: id,
          issued_at: at.getTime(),
          github_body: JSON.stringify({
            after,
            before: tip,
            commits: [{ id: after }],
            forced: false,
            ref: payload.ref,
            repository: { default_branch: "main", full_name: repo },
          }),
          github_event: "push",
          payload: JSON.stringify(payload),
          payload_summary: topic,
          source: "github",
          source_event_id: id,
          topic,
          trace_id: id,
        })
      )
    );
    await nats.flush();
    await awaitFact("the push writer to store the negatives at the new tip", 120_000, async () => {
      const count = await psql(
        databaseUrl,
        `select count(*) from branch_commit_reads
        where repo = '${repo}' and branch = 'main' and on_branch = false
          and compared_tip = '${after}' and sha in (${commits})`
      );
      return count === String(offBranch.length)
        ? ""
        : `${count} of ${offBranch.length} at ${after}`;
    });
  }
  await awaitIntakeWrites(nats, "the cold read's evidence writer");
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  writeJson(join(stack.cell_dir, "writer.github-requests.json"), {
    ...requests,
    elapsed_ms: Math.round(performance.now() - started),
  });
  const repeated = oncePerKeyProblems(objectOf(requests.routes));
  if (repeated.length > 0) throw new Error(`cold read writer: ${repeated.join("; ")}`);
}

async function awaitIntakeWrites(nats: NatsConnection, what: string): Promise<void> {
  const manager = await jetstreamManager(nats);
  await awaitFact(what, 180_000, async () => {
    const info = await manager.consumers.info("ENVOY_NOTIFICATIONS", "delivery-events");
    return info.num_pending === 0 && info.num_ack_pending === 0
      ? ""
      : `${info.num_pending} pending and ${info.num_ack_pending} unacknowledged`;
  });
}

async function seedColdHistory(stack: Stack, keyless: boolean): Promise<void> {
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const history = historyCaseOf(manifest.history.issues);
  const cold = coldHistoryOf(history);
  const issue = history.keys.merged31;
  await fixture(stack, "PATCH", `/__fixture/repos/${historyRepo}`, cold.seed);
  await fixture(stack, "PUT", "/__fixture/requests", {});
  if (keyless) {
    for (const commit of cold.missing)
      await recordGuardResult(stack, issue, coldHistoryCheck, commit);
  } else {
    const nats = await connect({
      name: "results-many-heads-cold-history",
      servers: stack.nats_url,
    });
    try {
      await awaitDeliveryIntake(nats, 60_000, 250);
      for (const pull of [...history.pulls, ...cold.companions]) {
        if (pull.announce === "cell" || pull.state === "closed") continue;
        await publishPullRequestEnvelope(
          nats,
          historyRepo,
          historyEnvelopeOf(pull),
          "cold-history"
        );
      }
      await awaitIntakeWrites(nats, "the cold history's pull request writes");
      const wanted = [...history.pulls, ...cold.companions].filter(
        (pull) => pull.announce !== "cell" && pull.state !== "closed" && pull.name !== "a10"
      );
      await awaitFact("the cold history's whole pull request rows", 30_000, async () => {
        const seen = await psql(
          databaseUrl,
          `select count(*) from pull_request_heads
          where repo = '${historyRepo}' and attribution_complete
          and number in (${wanted.map((pull) => pull.number).join(",")})`
        );
        return seen === String(wanted.length) ? "" : `${seen} of ${wanted.length} whole`;
      });
    } finally {
      await nats.close();
    }
    await callJson(
      stack.dispatch_url,
      "POST",
      issuePath(issue, "/artifacts"),
      {
        Authorization: `Bearer ${agentToken}`,
      },
      {
        actor: { id: session, kind: "session" },
        content: cold.verification,
        name: "verification.md",
      }
    );
    await recordGuardResult(stack, issue, coldHistoryCheck, cold.stored);
  }
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  writeJson(join(stack.cell_dir, "writer.github-requests.json"), requests);
  if (keyless && numberOf(objectOf(requests.totals).requests) !== 0) {
    throw new Error("the keyless record sent a GitHub request");
  }
}

async function coldHistoryRows(merge: string): Promise<Record<string, boolean>> {
  const output = await psql(
    databaseUrl,
    `
    select coalesce(jsonb_object_agg(commit_sha, holds), '{}') from commit_holds
    where repo = '${historyRepo}' and merge_sha = '${merge}'`
  );
  return JSON.parse(output) as Record<string, boolean>;
}

async function forgetColdHistoryRows(merge: string, commits: readonly string[]): Promise<void> {
  await psql(
    databaseUrl,
    `
    delete from commit_holds where repo = '${historyRepo}' and merge_sha = '${merge}'
    and commit_sha in (${commits.map((commit) => `'${commit}'`).join(",")})`
  );
}

async function runColdHistoryReads(
  cell: Cell,
  stack: Stack,
  manifest: Manifest,
  provenance: Provenance
): Promise<{ reads: ReadRecord[]; problems: string[]; notes: string[] }> {
  const capture = stack.github_sends_file;
  if (capture === undefined) throw new Error("the cold history cell has no GitHub path capture");
  if (pgDelay !== "on" || stack.pg_proxy_url === undefined) {
    throw new Error("the cold history miss requires the database delay proxy");
  }
  const cold = coldHistoryOf(historyCaseOf(manifest.history.issues));
  await fixture(stack, "PATCH", `/__fixture/repos/${historyRepo}`, cold.seed);
  const problems: string[] = [];
  const notes: string[] = [];
  const reads: ReadRecord[] = [];
  const evidence = [];
  const coldForms = new Set<Form>();
  for (const spec of cell.reads) {
    const isCold = !coldForms.has(spec.form);
    const name = `${spec.form === "v2" ? "v2-" : ""}${isCold ? "cold" : "warm"}`;
    if (isCold && coldForms.size > 0) await forgetColdHistoryRows(cold.merge, cold.missing);
    coldForms.add(spec.form);
    const before = await coldHistoryRows(cold.merge);
    if (
      isCold &&
      (before[cold.stored] !== true || cold.missing.some((commit) => commit in before))
    ) {
      problems.push(
        `before ${name}: expected only the pre-stored positive pair among the seven pairs, got ${JSON.stringify(before)}`
      );
    }
    const start = statSync(capture).size;
    const countersBefore = await githubMetricsOf(stack, "results", `${name}.metrics-before.txt`);
    const [record] = await runReads(stack, manifest, provenance, [spec], name);
    if (record === undefined) throw new Error(`${name} recorded no read`);
    reads.push(record);
    const countersAfter = await githubMetricsOf(stack, "results", `${name}.metrics-after.txt`);
    const delta = Object.fromEntries(
      Object.keys(countersAfter).map((label) => [
        label,
        (countersAfter[label] ?? 0) - (countersBefore[label] ?? 0),
      ])
    );
    const sends = readFileSync(capture)
      .subarray(start)
      .toString("utf8")
      .split("\n")
      .filter(Boolean);
    const expected = isCold
      ? cold.missing.map(
          (commit) =>
            `GET /repos/${historyRepo}/compare/${commit}...${cold.merge}?per_page=1&page=2`
        )
      : [];
    const sendProblems = fixedComparisonSendProblems(
      sends,
      expected,
      historyRepo,
      historyInstallation
    );
    if (cell.judge.kind === "cold-history-control") {
      const storedSend = `GET /repos/${historyRepo}/compare/${cold.stored}...${cold.merge}?per_page=1&page=2`;
      if (isCold && (sendProblems.length === 0 || !sends.includes(storedSend))) {
        problems.push(
          `${name}: every_get did not fail the cold assertion by comparing the already-stored pair`
        );
      }
      if (sends.length > 0 && sendProblems.length > 0)
        notes.push(`${name} send control: ${sendProblems.join("; ")}`);
    } else {
      problems.push(...sendProblems.map((problem) => `${name}: ${problem}`));
    }
    if (sends.length !== record.github.requests) {
      problems.push(
        `${name}: the proxy saw ${sends.length} sends, the fake saw ${record.github.requests}`
      );
    }
    if (Object.values(delta).reduce((sum, count) => sum + count, 0) !== record.github.requests) {
      problems.push(
        `${name}: results metric delta ${JSON.stringify(delta)} does not count the fake's ${record.github.requests} sends`
      );
    }
    if (
      record.code !== 0 ||
      record.wall_ms >= clientBoundMs ||
      record.request?.log_id === undefined
    ) {
      problems.push(
        `${name}: exit ${record.code} in ${record.wall_ms} ms with log_id ${record.request?.log_id ?? "missing"}`
      );
    }
    if (record.answers.length !== 1) {
      problems.push(`${name}: the proxy captured ${record.answers.length} results GETs, want one`);
    }
    const body = answerOf(loadRead(stack.cell_dir, record));
    const answer =
      body !== undefined && record.form === "v2" ? { checks: objectOf(body).items ?? [] } : body;
    if (answer === undefined) problems.push(`${name}: the read got no complete answer`);
    else {
      problems.push(
        ...comparisonBasisProblems(answer, cold.bases).map((problem) => `${name}: ${problem}`)
      );
      for (const check of checksOfAnswer(answer)) {
        if (passOf(check) !== "yes")
          problems.push(`${name}: ${textOf(check.block_id)} stands ${passOf(check)}, want yes`);
      }
      for (const result of objectsOf(checkOf(answer, coldHistoryCheck).results)) {
        if (standsOf(result) !== "at_basis")
          problems.push(
            `${name}: ${textOf(result.commit_sha)} stands ${standsOf(result)}, want at_basis`
          );
      }
      const commits = objectsOf(checkOf(answer, coldHistoryCheck).results)
        .map((result) => textOf(result.commit_sha))
        .sort();
      problems.push(
        ...jsonDiff(commits, [cold.stored, ...cold.missing].sort()).map(
          (problem) => `${name}: ${problem}`
        )
      );
    }
    const after = await coldHistoryRows(cold.merge);
    if (
      cell.judge.kind !== "cold-history-control" &&
      cold.missing.some((commit) => after[commit] !== true)
    ) {
      problems.push(`${name}: not all missing pairs are now positive rows in commit_holds`);
    }
    evidence.push({
      after,
      before,
      countersAfter,
      countersBefore,
      delta,
      expected,
      name,
      sends,
      sendProblems,
      causes: causeLinesOf(serverLinesOf(stack.cell_dir), record.request?.log_id ?? ""),
      verdicts: checksOfAnswer(answer ?? null).map((check) => ({
        check: check.block_id,
        compared_with: check.compared_with,
        pass_stands: check.pass_stands,
        results: objectsOf(check.results).map((result) => ({
          commit: result.commit_sha,
          commit_stands: result.commit_stands,
        })),
      })),
      wall_ms: record.wall_ms,
    });
  }
  writeJson(join(stack.cell_dir, "comparison-miss.json"), {
    evidence,
    merge: cold.merge,
    missing: cold.missing,
    stored: cold.stored,
  });
  return { notes, problems, reads };
}

function unrecordedPullProblems(
  cell: Cell,
  stack: Stack,
  manifest: Manifest,
  reads: readonly ReadRecord[]
): string[] {
  const problems: string[] = [];
  const commit = commitOf(manifest.targets.unannounced_head);
  const lines = serverLinesOf(stack.cell_dir);
  for (const record of reads) {
    const answer = answerOf(loadRead(stack.cell_dir, record));
    if (answer === undefined || record.code !== 0 || !record.request?.log_id) {
      problems.push(`${record.form}: no complete answer and request log`);
      continue;
    }
    const check = checkOf(
      record.form === "v2" ? { checks: objectOf(answer).items ?? [] } : answer,
      "h-root"
    );
    const result = objectsOf(check.results).find((each) => each.commit_sha === commit);
    const cause = causeLinesOf(lines, record.request.log_id).some(
      (line) =>
        line.dependency === dependencies.commitPulls &&
        line.repo === manifest.own &&
        line.commit === commit &&
        !line.earlier_log_id &&
        textOf(line.error).includes("has stored the fact")
    );
    const goodAnswer =
      passOf(check) === "unknown:not_recorded" &&
      result !== undefined &&
      standsOf(result) === "unknown:not_recorded" &&
      cause;
    if (cell.judge.kind === "unrecorded-pull-control") {
      if (
        record.form === "json" &&
        (goodAnswer || (record.github.requests_by_route.commit_pulls ?? 0) === 0)
      ) {
        problems.push(
          "the old build did not disprove the not-recorded answer and zero discovery sends"
        );
      }
      continue;
    }
    if (!goodAnswer)
      problems.push(
        `${record.form}: h-root did not keep #404's result not_recorded with its own cause`
      );
    if (record.github.requests !== 0)
      problems.push(`${record.form}: the GET sent ${record.github.requests} requests`);
  }
  return problems;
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
  // Store the known branch facts so only the uncertain attribution can affect the answer.
  await psql(
    databaseUrl,
    `
    insert into repository_default_branches (repo, branch, observed_at, source)
    values ('${middleMerge.own}', 'main', now(), 'pull_request'),
      ('${middleMerge.linked}', 'main', now(), 'pull_request')
    on conflict (repo) do update set branch = excluded.branch, observed_at = excluded.observed_at,
      source = excluded.source, refused_cause = null, unread_reason = null, failure = null,
      failed_by = null;
    insert into branch_commit_reads (repo, branch, sha, on_branch, read_at)
    values ('${middleMerge.own}', 'main', '${middleMerge.main}', true, now()),
      ('${middleMerge.linked}', 'main', '${middleMerge.linkedMain}', true, now())
    on conflict (repo, branch, sha) do update set on_branch = true, read_at = excluded.read_at,
      unread_reason = null, failure = null, failed_by = null;
  `
  );
  const failedAt = new Date().toISOString();
  for (const row of rows) {
    const head = row.number.toString(16).padStart(40, "0");
    const stamp = row.proven
      ? "null, null, null"
      : `'${middleMergeWriter(row.number)}', '${middleMergeFailure}', '${failedAt}'`;
    await psql(
      databaseUrl,
      `
      insert into pull_request_heads
        (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
         attribution_complete, title, url, event_at, checked_at, attribution_rule,
         merge_commit_sha, merged_at, attribution_whole_read_at,
         attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at)
      values ('${row.repo}', ${row.number}, '${head}', 'work/${row.number}', '${row.base}',
        'merged', ${row.issue === null ? "null" : `'${row.issue}'`}, 'commit_message',
        ${row.proven}, 'Tidy the work', 'https://github.com/${row.repo}/pull/${row.number}',
        now(), now(), 20, '${row.merge}', '2026-12-01T${row.time}Z',
        ${row.proven ? "clock_timestamp()" : "null"}, ${stamp})
      on conflict (repo, number) do update set issue_key = excluded.issue_key,
        attribution_source = excluded.attribution_source,
        attribution_complete = excluded.attribution_complete,
        attribution_whole_read_at = excluded.attribution_whole_read_at,
        head_sha = excluded.head_sha, head_ref = excluded.head_ref, base_ref = excluded.base_ref,
        attribution_rule = excluded.attribution_rule, read_via = null,
        attribution_incomplete_by = excluded.attribution_incomplete_by,
        attribution_incomplete_cause = excluded.attribution_incomplete_cause,
        attribution_incomplete_at = excluded.attribution_incomplete_at,
        merge_commit_sha = excluded.merge_commit_sha, merged_at = excluded.merged_at`
    );
  }
  const planted = await psql(
    databaseUrl,
    `select number || '|' || coalesce(issue_key, '') || '|' || base_ref || '|' ||
       attribution_complete || '|' || (attribution_whole_read_at is not null) || '|' ||
       (read_via is null) || '|' || coalesce(attribution_incomplete_by, '') || '|' ||
       coalesce(attribution_incomplete_cause, '') || '|' ||
       coalesce((attribution_incomplete_at = '${failedAt}')::text, '')
     from pull_request_heads where repo = '${middleMerge.own}' order by merged_at`
  );
  const expected = [
    `69|${issue}|side-a|true|true|true|||`,
    `70|${issue}|main|false|false|true|${middleMergeWriter(70)}|${middleMergeFailure}|true`,
    `71|${issue}|side-b|false|false|true|${middleMergeWriter(71)}|${middleMergeFailure}|true`,
  ].join("\n");
  if (planted !== expected) {
    throw new Error(`middle merge rows are ${planted}, want ${expected}`);
  }
  const facts = { issue, rows, stored: planted, failedAt };
  writeJson(join(workDir, "middle-merge.json"), facts);
  writeJson(join(stack.cell_dir, "middle-merge.json"), facts);
  if (caller === "writer") return agentToken;
  const reader = await asPerson("POST", "/api/v1/me/agent-tokens", {
    name: "results-many-heads-middle-merge-reader",
    scopes: ["read"],
  });
  return textOf(reader.token);
}

function ciTarget(manifest: Manifest): CIRun {
  const run = manifest.ci_runs.find(
    (each) => `${each.repo}@${each.head}` === manifest.targets.ci_head
  );
  if (run === undefined) throw new Error(`no CI fixture run for ${manifest.targets.ci_head}`);
  return run;
}

function ciMissingCause(cell: Cell, run: CIRun): string {
  return cell.incompleteCI
    ? `check suite ${run.suite} counts more runs of its newest attempt than the record holds`
    : "the record holds no row of the head";
}

const extraCIRunOffset = 100_000;

async function seedCIBackfillAnswers(
  stack: Stack,
  manifest: Manifest,
  run: CIRun,
  incomplete: boolean
): Promise<void> {
  const deliveries = ciDeliveriesOf(run, incomplete ? 2 : 1);
  const github = objectOf(parsedJson(JSON.stringify(manifest.github_seed[run.repo])));
  const bodyOf = (event: string) =>
    objectOf(
      parsedJson(
        JSON.stringify(deliveries.find((delivery) => delivery.event === event)?.body[event] ?? null)
      )
    );
  const { app, check_suite, ...checkRun } = bodyOf("check_run");
  const suite = bodyOf("check_suite");
  const listedRun = {
    ...checkRun,
    app_id: objectOf(app).id,
    check_suite_id: objectOf(check_suite).id,
  };
  const listedRuns = incomplete
    ? [
        listedRun,
        {
          ...listedRun,
          id: run.id + extraCIRunOffset,
          name: "lint",
          html_url: checkRunLink({ ...run, id: run.id + extraCIRunOffset }),
        },
      ]
    : [listedRun];
  await fixture(stack, "PATCH", `/__fixture/repos/${run.repo}`, {
    check_runs: { ...objectOf(github.check_runs), [run.head]: listedRuns },
    check_suites: {
      ...objectOf(github.check_suites),
      [run.head]: [{ ...suite, app_id: objectOf(suite.app).id }],
    },
    workflow_runs: {
      ...objectOf(github.workflow_runs),
      [run.head]: [{ ...bodyOf("workflow_run"), updated_at: suite.updated_at }],
    },
  });
}

async function ciBackfill(
  stack: Stack,
  name: string,
  faults: readonly Record<string, unknown>[]
): Promise<{ code: number; requests: JsonObject }> {
  const reset = Math.floor(Date.now() / 1000) + 3600;
  const core = { limit: 15_000, remaining: 15_000, reset, used: 0 };
  const headers = {
    "X-RateLimit-Limit": String(core.limit),
    "X-RateLimit-Remaining": String(core.remaining),
    "X-RateLimit-Reset": String(reset),
    "X-RateLimit-Used": String(core.used),
  };
  await fixture(stack, "PUT", "/__fixture/rate_limit", { core_reset_after_s: 3600 });
  await fixture(stack, "PUT", "/__fixture/faults", [
    ...faults.map((fault) => ({
      ...fault,
      headers: { ...headers, ...(fault.headers as Record<string, string> | undefined) },
    })),
    {
      route: "other",
      key: "/rate_limit",
      count: 1,
      status: 200,
      body: { resources: { core } },
      headers,
    },
  ]);
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const binary = process.env.RESULTS_MANY_HEADS_DISPATCH_BIN;
  if (binary === undefined) throw new Error("no envoy-dispatch binary for CI backfill");
  const child = Bun.spawn([binary, "ci-backfill", "--steady-hour", "acme=1"], {
    env: {
      PATH: process.env.PATH,
      HOME: stack.cell_dir,
      DATABASE_URL: databaseUrl,
      DISPATCH_APP_CLIENT_ID: "Iv1.e2efake",
      DISPATCH_APP_PEM_B64: process.env.RESULTS_MANY_HEADS_APP_KEY,
      DISPATCH_GITHUB_API_BASE: stack.github_url,
      NATS_URLS: stack.nats_url,
    },
    stderr: "pipe",
    stdout: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  const log = `${stdout}\n${stderr}`;
  writeFileSync(join(stack.cell_dir, `${name}.log`), log);
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  return { code, requests };
}

function ciListSends(requests: JsonObject, key: string): JsonObject[] {
  return objectsOf(requests.log).filter(
    (entry) =>
      entry.method === "GET" &&
      entry.route === "check_runs" &&
      entry.key === key &&
      entry.page === 1
  );
}

function ciBackfillFaultProblems(
  code: number,
  requests: JsonObject,
  key: string,
  status: number | "never"
): string[] {
  const requestsAtTarget = ciListSends(requests, key);
  const hit =
    requestsAtTarget.length > 0 &&
    requestsAtTarget.every(
      (send) =>
        send.fault === true &&
        (status === "never"
          ? send.status === 0 && send.aborted === true
          : send.status === status && send.aborted === false)
    );
  return code === 1 && hit
    ? []
    : [
        `CI backfill exited ${code}: want exit 1 and ${key}'s page 1 check-runs fault ${status} in the capture`,
      ];
}

async function ciStoredEvidence(run: CIRun): Promise<JsonValue> {
  const head = `repo = '${run.repo}' and head_sha = '${run.head}'`;
  return parsedJson(
    await psql(
      databaseUrl,
      `select json_build_object(
    'runs', (select coalesce(json_agg(json_build_array(check_run_id, name, conclusion) order by check_run_id), '[]')
      from ci_check_runs where ${head}),
    'suite', (select json_build_array(check_suite_id, latest_check_runs_count, status)
      from ci_check_suites where ${head} and check_suite_id = ${run.suite}),
    'workflow', (select json_build_array(run_id, run_attempt, status)
      from ci_workflow_runs where ${head} and run_id = ${run.workflow_run} and run_attempt = 1))`
    )
  );
}

function expectedCIEvidence(
  run: CIRun,
  state: "absent" | "partial" | "complete",
  incomplete: boolean
): JsonValue {
  if (state === "absent") return { runs: [], suite: null, workflow: null };
  const runs = [[run.id, "proof", "success"]];
  if (incomplete && state === "complete") runs.push([run.id + extraCIRunOffset, "lint", "success"]);
  return {
    runs,
    suite: [run.suite, incomplete ? 2 : 1, "completed"],
    workflow: [run.workflow_run, 1, "completed"],
  };
}

async function proveCIRecovery(
  stack: Stack,
  cell: Cell,
  manifest: Manifest,
  provenance: Provenance,
  reads: readonly ReadRecord[],
  run: CIRun
): Promise<string[]> {
  const key = manifest.targets.ci_head;
  const incomplete = cell.incompleteCI === true;
  const problems: string[] = [];
  if (cell.diagnosis?.status === 429) {
    const scope = `installation:${heldInstallation(manifest)}`;
    const where = `from github_rate_limits where scope = '${scope}'`;
    const expires = await psql(databaseUrl, `select until ${where}`);
    if (expires === "") problems.push(`the HTTP 429 backfill stored no rate limit for ${scope}`);
    await awaitFact(`the secondary rate limit for ${scope} to expire`, 75_000, async () => {
      const active = await psql(
        databaseUrl,
        `select count(*) ${where} and until > clock_timestamp()`
      );
      return active === "0" ? "" : `the database still holds ${scope} until ${expires}`;
    });
  }
  if (incomplete) await seedCIBackfillAnswers(stack, manifest, run, true);
  const backfill = await ciBackfill(stack, "ci-backfill-healthy", []);
  writeJson(join(stack.cell_dir, "ci-backfill-healthy.github-requests.json"), {
    code: backfill.code,
    requests: backfill.requests,
  });
  await fixture(stack, "PUT", "/__fixture/faults", []);
  if (backfill.code !== 0) {
    problems.push(`healthy CI backfill exited ${backfill.code}, see ci-backfill-healthy.log`);
  }
  if (
    !ciListSends(backfill.requests, key).some((send) => send.status === 200 && send.fault === false)
  ) {
    problems.push(`healthy CI backfill made no successful check-runs send for ${key}`);
  }
  const stored = await ciStoredEvidence(run);
  writeJson(join(stack.cell_dir, "ci-evidence-healthy.json"), stored);
  problems.push(...jsonDiff(stored, expectedCIEvidence(run, "complete", incomplete)));
  const [record] = await runReads(
    stack,
    manifest,
    provenance,
    [mainRead("json")],
    "ci-healthy-read"
  );
  if (record === undefined) return [...problems, "the healthy CI control kept no GET"];
  writeJson(join(stack.cell_dir, "ci-healthy-read.json"), record);
  const read = loadRead(stack.cell_dir, record);
  problems.push(...boundProblems(read, routesOf(stack.cell_dir, record), true, true));
  if (record.github.requests !== 0)
    problems.push(`the healthy CI GET sent ${record.github.requests} requests`);
  const check = checkOf(answerOf(read) ?? null, "c-ci");
  const ci = ciOfSubject(check, run.head);
  if (passOf(check) !== "yes" || ci.state !== "pass" || ci.url !== checkRunLink(run)) {
    problems.push(
      `healthy c-ci stands ${passOf(check)}, target ${textOf(ci.state)} at ${textOf(ci.url)}, want yes with ${checkRunLink(run)}`
    );
  }
  const first = reads[0];
  const failed = first === undefined ? undefined : answerOf(loadRead(stack.cell_dir, first));
  const wanted = checkOf(failed ?? null, "c-ci").compared_with;
  if (wanted === undefined || check.compared_with === undefined)
    problems.push("a CI control has no comparison bases");
  else problems.push(...answerDiff(check.compared_with, wanted));
  return problems;
}

async function runCell(id: string, stack: Stack): Promise<void> {
  const cell = cellsOf().find((each) => each.id === id);
  if (cell === undefined) throw new Error(`no cell ${id}`);
  const seed = manifestForCell(cell);
  const manifest = isUnrecordedPull(cell)
    ? { ...seed, issue: readOwn<string>(join(stack.cell_dir, "keyless-seed", "issue.json")) }
    : seed;
  const provenance = readOwn<Provenance>(join(workDir, "provenance.json"));
  mkdirSync(stack.cell_dir, { recursive: true });
  const nats = await connect({ name: `results-many-heads-${id}`, servers: stack.nats_url });
  await awaitDeliveryIntake(nats, 60_000, 250);
  await Bun.sleep(1_000);
  const fed = feedsCIRecord(cell) ? await feedCIRecord(stack, manifest, cell) : undefined;
  if (isUnrecordedPull(cell)) {
    const stored = await psql(
      databaseUrl,
      `select count(*) from pull_request_heads where repo = '${manifest.own}' and number = 404`
    );
    if (stored !== "0")
      throw new Error("the unrecorded pull control starts with #404 already stored");
    const fake = objectOf(parsedJson(JSON.stringify(manifest.github_seed[manifest.own])));
    const pulls = objectOf(fake.pulls);
    const known = objectOf(pulls["404"]);
    if (known.head_sha !== commitOf(manifest.targets.unannounced_head)) {
      throw new Error("the fake does not hold the unrecorded pull request at the result's commit");
    }
    pulls["404"] = { ...known, messages: [`Carry the result\n\nDispatch: ${manifest.issue}`] };
    const seen = pullsOf(manifest.issue, manifest.merged_only_issue).find(
      (pull) => pull.number === 401
    );
    if (seen === undefined) throw new Error("the unrecorded pull case has no known head fixture");
    const knownPull = {
      ...seen,
      number: 405,
      body: "The part the intake already knows about.",
      head_ref: `legion/${manifest.issue}`,
      title: `${manifest.issue}: the known part`,
    };
    pulls["405"] = {
      ...objectOf(pulls["401"]),
      body: knownPull.body,
      head_ref: knownPull.head_ref,
      title: knownPull.title,
    };
    await fixture(stack, "PATCH", `/__fixture/repos/${manifest.own}`, { pulls });
    await publishPullRequestEnvelope(
      nats,
      manifest.own,
      envelopeOf(knownPull),
      "results-known-pull"
    );
    await awaitFact("the unrecorded pull case's known head to be stored", 30_000, async () => {
      const count = await psql(
        databaseUrl,
        `select count(*) from pull_request_heads
        where repo = '${manifest.own}' and number = 405 and issue_key = '${manifest.issue}' and attribution_complete`
      );
      return count === "1" ? "" : `#405 is not a whole head of ${manifest.issue}`;
    });
  }
  const faults = faultsOfCell(cell, manifest);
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
  const ciRun = ciFaultCell(cell) ? ciTarget(manifest) : undefined;
  const ciProblems: string[] = [];
  if (ciRun !== undefined) {
    const incomplete = cell.incompleteCI === true;
    const expected = expectedCIEvidence(ciRun, incomplete ? "partial" : "absent", incomplete);
    if (incomplete)
      await awaitFact("the partial CI suite to reach the record", 60_000, async () =>
        jsonDiff(await ciStoredEvidence(ciRun), expected).join(", ")
      );
    const before = await ciStoredEvidence(ciRun);
    ciProblems.push(...jsonDiff(before, expected));
    if (!incomplete) {
      await seedCIBackfillAnswers(stack, manifest, ciRun, false);
      const backfill = await ciBackfill(stack, "ci-backfill", faults);
      writeJson(join(stack.cell_dir, "writer.github-requests.json"), {
        code: backfill.code,
        requests: backfill.requests,
      });
      ciProblems.push(
        ...ciBackfillFaultProblems(
          backfill.code,
          backfill.requests,
          manifest.targets.ci_head,
          cell.hang === "check-runs" ? "never" : (cell.diagnosis?.status ?? 500)
        )
      );
    }
    const after = await ciStoredEvidence(ciRun);
    writeJson(join(stack.cell_dir, "ci-evidence-before-get.json"), { before, after });
    ciProblems.push(...jsonDiff(after, expected));
  }
  const gate = cell.fault === "5b2" ? rateLimitGate(manifest) : null;
  const server = provenance.servers[cell.server];
  if (server === undefined) throw new Error(`provenance.json names no ${cell.server} server`);
  console.log(
    `== ${id}: plan cell ${cell.plan}, the ${cell.server} server ${server.commit.slice(0, 12)}${cell.template === "prior" ? " on the prior build's seed" : cell.template === "read" ? " on the head's cold read's seed" : ""}, ${cell.delayMs > 0 ? `a control delay of ${cell.delayMs} ms on each commit-pulls request` : "no control delay"}${cell.fault === undefined ? "" : `, fault ${cell.fault}`}${cell.history === undefined ? "" : `, history case ${cell.history}`}${cell.hang === undefined ? "" : `, GitHub never answering ${cell.hang}`}${cell.coldRead === undefined ? "" : `, a ${cell.coldRead} cold read at production's latency`}`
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
    if (cell.server === "head") {
      await awaitIntakeWrites(nats, "the cell's pull request writes");
      writeJson(
        join(stack.cell_dir, "writer.github-requests.json"),
        await fixture(stack, "GET", "/__fixture/requests")
      );
    }
    rowsAfterIntake = await storedHeadsOf(manifest.history, judgedPullsOf(cell), cell.server);
  }
  if (cell.server === "head" && cell.fault === "5f") {
    const pull = pullsOf(manifest.issue, manifest.merged_only_issue).find(
      (each) => each.number === 404
    );
    if (pull === undefined) throw new Error("the history fault has no pull request #404");
    await fixture(stack, "PUT", "/__fixture/requests", {});
    await publishPullRequestEnvelope(nats, pull.repo, envelopeOf(pull), "results-failed-history");
    await awaitIntakeWrites(nats, "the #404 attribution writer");
    writeJson(
      join(stack.cell_dir, "writer.github-requests.json"),
      await fixture(stack, "GET", "/__fixture/requests")
    );
  }
  const witness =
    cell.server === "head" ? await recordPullWitnesses(stack, cell, manifest, gate) : null;
  const mergeWriterProblems =
    cell.server === "head" ? await publishMergeWitness(stack, cell, manifest, nats) : [];
  if (cell.coldRead !== undefined && cell.server === "head") {
    await settleColdReadSeed(stack, manifest, nats, cell.coldRead);
  }
  await nats.close();
  if (cell.server === "head") await fixture(stack, "PUT", "/__fixture/faults", []);
  let ranked: RankedOracle | undefined;
  const checksOrderedBases =
    cell.judge.kind === "equal" ||
    cell.judge.kind === "concurrent" ||
    cell.fault === "5d" ||
    ciFaultCell(cell);
  if (
    cell.server === "head" &&
    checksOrderedBases &&
    cell.reads.some((read) => read.form !== "at-open" && read.form !== "at-none")
  ) {
    const heads = JSON.parse(
      await psql(
        databaseUrl,
        `select coalesce(json_agg(row_to_json(facts)), '[]') from (
      select lower(repo) as repo, number, head_sha as commit, checked_at, event_at,
        (extract(epoch from checked_at)*1000000)::bigint as checked_us,
        (extract(epoch from event_at)*1000000)::bigint as event_us
      from pull_request_heads where repo in (${repos.map((repo) => `'${repo}'`).join(", ")})
        and state in ('open', 'merged')
    ) facts`
      )
    ) as StoredHeadTime[];
    if (heads.length === 0) throw new Error("the stored-order oracle read no fixture heads");
    writeJson(join(stack.cell_dir, "writer-head-times.json"), heads);
    ranked = { heads, provenance, dispatchUrl: stack.dispatch_url };
  }
  if (
    (isColdHistory(cell) || cell.judge.kind === "unrecorded-pull") &&
    (await psql(databaseUrl, "select serving from ci_lane_serving")) !== "t"
  ) {
    throw new Error(`${id}: the CI record must serve before the measured GETs`);
  }
  const reads: ReadRecord[] = [];
  const notes: string[] = [fed, prepared].filter((each): each is string => each !== undefined);
  notes.push(...(witness?.notes ?? []));
  let rows: CredentialRow[] = [];
  const coldHistory = isColdHistory(cell)
    ? await runColdHistoryReads(cell, stack, manifest, provenance)
    : undefined;
  if (coldHistory !== undefined) {
    reads.push(...coldHistory.reads);
  } else if (cell.credentials === true) {
    rows = await credentialRows(stack, manifest);
  } else if (cell.concurrent === true) {
    reads.push(...(await runReads(stack, manifest, provenance, cell.reads, "read")));
  } else {
    for (const [index, read] of cell.reads.entries()) {
      if (cell.server !== "head" && index > 0 && cell.faultsEachRead === true) {
        await fixture(stack, "PUT", "/__fixture/faults", faults);
      }
      let during: (() => Promise<void>) | undefined;
      if (cell.server !== "head" && gate !== null) {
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
    metrics = await githubMetricsOf(stack, "commit_history", "metrics.txt");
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
  const verdict = await judge(cell, stack.cell_dir, reads, rows, manifest, evidence, ranked);
  verdict.problems.push(...(witness?.problems ?? []), ...mergeWriterProblems);
  const lines = serverLinesOf(stack.cell_dir);
  const coverageFile = join(stack.cell_dir, "writer.branch-coverage.json");
  const branchFailures = existsSync(coverageFile)
    ? objectsOf(readOwn<JsonValue>(coverageFile)).filter(
        (row) => row.unread_reason === "read_failed"
      )
    : [];
  for (const read of reads) {
    if (read.form === "at-open" || read.form === "at-none") continue;
    const causes = causeLinesOf(lines, read.request?.log_id ?? "");
    for (const failure of branchFailures) {
      if (
        !causes.some(
          (cause) =>
            cause.dependency === "a commit on a branch" &&
            cause.repo === failure.repo &&
            cause.branch === failure.branch &&
            cause.commit === failure.sha &&
            cause.earlier_log_id === failure.failed_by &&
            cause.earlier_error === failure.failure
        )
      ) {
        verdict.problems.push(
          `${read.form}: no branch cause for ${textOf(failure.sha)} cites its writer`
        );
      }
    }
    for (const failure of witness?.failures ?? []) {
      const issue =
        failure.sha === commitOf(manifest.targets.merged_only_revealing) ? "merged_only" : "main";
      if (read.issue !== issue) continue;
      if (
        !causes.some(
          (cause) =>
            cause.commit === failure.sha &&
            cause.earlier_log_id === failure.failed_by &&
            textOf(cause.earlier_error) === textOf(failure.failure)
        )
      ) {
        verdict.problems.push(
          `${read.form}: no cause for ${textOf(failure.sha)} cites writer ${textOf(failure.failed_by)}`
        );
      }
    }
  }
  if (coldHistory !== undefined) {
    verdict.problems.push(...coldHistory.problems);
    verdict.notes.push(...coldHistory.notes);
  }
  if (isUnrecordedPull(cell))
    verdict.problems.push(...unrecordedPullProblems(cell, stack, manifest, reads));
  if (ciRun !== undefined) {
    const after = await ciStoredEvidence(ciRun);
    const incomplete = cell.incompleteCI === true;
    writeJson(join(stack.cell_dir, "ci-evidence-after-get.json"), after);
    verdict.problems.push(
      ...ciProblems,
      ...jsonDiff(after, expectedCIEvidence(ciRun, incomplete ? "partial" : "absent", incomplete))
    );
    verdict.problems.push(
      ...(await proveCIRecovery(stack, cell, manifest, provenance, reads, ciRun))
    );
  }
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
  readonly unknown?: true;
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
  const plantFromEvidence = (
    name: string,
    id: string,
    original: JsonValue | undefined,
    corrupt: (value: JsonValue) => JsonValue,
    check: (value: JsonValue) => string[],
    names: (problem: string) => boolean,
    relevant: (problem: string) => boolean = () => true
  ) => {
    if (!ran.has(id)) {
      skipped.push(name);
      return;
    }
    if (original === undefined || check(original).some(relevant)) {
      out.push({
        name,
        problems: ["the original cell did not supply valid evidence for this mutation"],
        rejected: false,
        unknown: true,
      });
      return;
    }
    const changed = corrupt(structuredClone(original));
    if (jsonDiff(changed, original).length === 0) {
      out.push({ name, problems: ["the mutation did not change its input"], rejected: false });
      return;
    }
    plant(name, [id], changed, check, names);
  };
  const oracle = answerOfCell("c1-json");
  const timesFile = join(cellDirOf("c2-json"), "writer-head-times.json");
  const ordered =
    oracle !== undefined && existsSync(timesFile)
      ? writerOrderedOracle(oracle, manifest.own, readOwn<StoredHeadTime[]>(timesFile))
      : undefined;
  const reordered = ordered === undefined ? undefined : structuredClone(ordered);
  const reorderedBases = objectsOf(checkOf(reordered ?? null, "h-root").compared_with);
  const [newest, next] = reorderedBases;
  if (newest !== undefined && next !== undefined) {
    checkOf(reordered ?? null, "h-root").compared_with = [next, newest, ...reorderedBases.slice(2)];
  }
  plant(
    "an answer with its two newest learned heads swapped",
    ["c1-json", "c2-json"],
    reordered,
    (value) => (ordered === undefined ? [] : answerDiff(value, ordered)),
    (problem) => problem.includes(".compared_with[0].")
  );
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
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, [baseGithub, headGithub]),
    (problem) => problem.startsWith("$.detail")
  );
  plant(
    "a CI detail on a host no stack recorded",
    [],
    { detail: `GET http://127.0.0.2:40002${runsPath}: 500` },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, [baseGithub, headGithub]),
    (problem) => problem.startsWith("$.detail")
  );
  plant(
    "a CI detail on 127.0.0.1 at a port no stack recorded",
    [],
    { detail: `GET http://127.0.0.1:40003${runsPath}: 500` },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, [baseGithub, headGithub]),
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
    (value) => printedDiff(textOf(value), printedLink(7401), true),
    (problem) => problem.includes(runLink(7402))
  );
  const c2Answer = answerOfCell("c2-json");
  const c2Oracle = ordered ?? oracle;
  const otherRepository = manifest.linked[0] ?? "acme/not-its-own";
  let otherRepo: JsonValue | undefined;
  if (c2Answer !== undefined && oracle !== undefined) {
    otherRepo = structuredClone(c2Answer);
    const [first] = checksOfAnswer(otherRepo);
    if (first !== undefined) first.repo = otherRepository;
  }
  plant(
    `c2-json's answer with its first check naming ${otherRepository}, not the check's own repository`,
    ["c1-json", "c2-json"],
    otherRepo,
    (value) => answerDiff(value, c2Oracle ?? null),
    (problem) => problem.startsWith(`$.checks[0].repo: ${JSON.stringify(otherRepository)}, want `)
  );
  let otherLink: JsonValue | undefined;
  let otherLinkLine = "";
  if (c2Answer !== undefined && oracle !== undefined) {
    otherLink = structuredClone(c2Answer);
    const checks = checksOfAnswer(otherLink);
    const index = checks.findIndex((check) => check.block_id === "c-ci");
    const [first, second] = objectsOf(objectOf(checks[index]?.pass_stands).subjects);
    const link = objectOf(second?.ci).url;
    if (first === undefined || typeof link !== "string" || link === objectOf(first.ci).url) {
      otherLink = undefined;
    } else {
      first.ci = { ...objectOf(first.ci), url: link };
      otherLinkLine = `$.checks[${index}].pass_stands.subjects[0].ci.url: ${JSON.stringify(link)}, want `;
    }
  }
  plant(
    "c2-json's answer with c-ci's first subject naming the second subject's CI run link",
    ["c1-json", "c2-json"],
    otherLink,
    (value) => answerDiff(value, c2Oracle ?? null),
    (problem) => otherLinkLine !== "" && problem.startsWith(otherLinkLine)
  );
  let checkLink: JsonValue | undefined;
  let checkLinkLine = "";
  if (c2Answer !== undefined && oracle !== undefined) {
    checkLink = structuredClone(c2Answer);
    const checks = checksOfAnswer(checkLink);
    const index = checks.findIndex((check) => check.block_id === "c-ci");
    const check = checks[index];
    const own = objectOf(check?.ci).url;
    const link = objectsOf(objectOf(check?.pass_stands).subjects)
      .map((subject) => objectOf(subject.ci).url)
      .find((url) => typeof url === "string" && url !== own);
    if (check === undefined || typeof link !== "string") checkLink = undefined;
    else {
      check.ci = { ...objectOf(check.ci), url: link };
      checkLinkLine = `$.checks[${index}].ci.url: ${JSON.stringify(link)}, want `;
    }
  }
  plant(
    "c2-json's answer with c-ci's own CI naming a subject's run link, not its own run's",
    ["c1-json", "c2-json"],
    checkLink,
    (value) => answerDiff(value, c2Oracle ?? null),
    (problem) => checkLinkLine !== "" && problem.startsWith(checkLinkLine)
  );
  const v2Oracle = answerOfCell("c1-v2");
  const v2Answer = answerOfCell("c2-v2");
  let v2Repo: JsonValue | undefined;
  if (v2Answer !== undefined && v2Oracle !== undefined) {
    v2Repo = structuredClone(v2Answer);
    const [first] = objectsOf(objectOf(v2Repo).items);
    if (first === undefined) v2Repo = undefined;
    else first.repo = otherRepository;
  }
  plant(
    `c2-v2's answer with its first item naming ${otherRepository}, not the check's own repository`,
    ["c1-v2", "c2-v2"],
    v2Repo,
    (value) => answerDiff(value, v2Oracle ?? null),
    (problem) => problem.startsWith(`$.items[0].repo: ${JSON.stringify(otherRepository)}, want `)
  );
  const addedCommit = "e".repeat(40);
  let extraSubject: JsonValue | undefined;
  let extraSubjectPath = "";
  if (c2Answer !== undefined && oracle !== undefined) {
    extraSubject = structuredClone(c2Answer);
    const checks = checksOfAnswer(extraSubject);
    const index = checks.findIndex((check) => check.block_id === "c-ci");
    const subjects = objectOf(checks[index]?.pass_stands).subjects;
    const [first] = objectsOf(subjects);
    if (!Array.isArray(subjects) || first === undefined) extraSubject = undefined;
    else {
      const added = structuredClone(first);
      added.basis = { ...objectOf(added.basis), commit: addedCommit };
      subjects.push(added);
      extraSubjectPath = `$.checks[${index}].pass_stands.subjects[${subjects.length - 1}]: `;
    }
  }
  plant(
    "c2-json's answer with c-ci holding one extra subject, which the listing must write whole",
    ["c1-json", "c2-json"],
    extraSubject,
    (value) => answerDiff(value, c2Oracle ?? null),
    (problem) =>
      extraSubjectPath !== "" &&
      problem.startsWith(`${extraSubjectPath}{`) &&
      problem.endsWith("}, want absent") &&
      problem.includes(`"commit":"${addedCommit}"`) &&
      problem.includes('"ci":{') &&
      problem.includes('"url":')
  );
  const c2Read = firstReadOf("c2-json");
  let reindented: string | undefined;
  if (c2Read !== undefined) {
    try {
      reindented = `${JSON.stringify(parsedJson(c2Read.stdout), null, 4)}\n`;
    } catch {
      reindented = undefined;
    }
  }
  plant(
    "c2-json's printed --json with only its indent changed, to four spaces",
    ["c2-json"],
    reindented,
    (value) => {
      if (c2Read === undefined || typeof value !== "string") return [];
      return printedDiff(value, c2Read.stdout, true);
    },
    (problem) => problem.startsWith("line ")
  );
  const countedRead = loadCell("c1-full")?.reads[0];
  let extraFetch: JsonValue | undefined;
  let extraFetchKey = "";
  if (countedRead !== undefined) {
    const routes = structuredClone(routesOf(cellDirOf("c1-full"), countedRead));
    const [route, keys] =
      Object.entries(routes).find(([, each]) =>
        Object.values(objectOf(each)).some((raw) => objectOf(raw).fetches === 1)
      ) ?? [];
    const [key] =
      Object.entries(objectOf(keys)).find(([, raw]) => objectOf(raw).fetches === 1) ?? [];
    if (route !== undefined && key !== undefined) {
      const counts = objectOf(objectOf(keys)[key]);
      counts.fetches = (numberOf(counts.fetches) ?? 0) + 1;
      counts.requests = (numberOf(counts.requests) ?? 0) + 1;
      extraFetch = routes;
      extraFetchKey = `${route} ${key}: `;
    }
  }
  plant(
    "c1-full's GitHub counts with one key fetched once more inside its read",
    ["c1-full"],
    extraFetch,
    (value) => oncePerKeyProblems(value),
    (problem) =>
      extraFetchKey !== "" && problem.startsWith(extraFetchKey) && problem.includes(" fetches (")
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
    `${expiredRead}'s GET with eight in-flight commit-pulls requests`,
    [expiredRead],
    expiredFigures === null
      ? undefined
      : {
          ...expiredFigures,
          peak_in_flight: { ...expiredFigures.peak_in_flight, commit_pulls: 8 },
        },
    (value) => coldReadProblems(figuresOf(value)),
    (problem) => problem === "commit_pulls peaked at 8 in flight, want none from the GET"
  );
  const hungCell = "c9m-commit-pulls-head";
  const hungElapsed = loadCell(hungCell)?.reads[0]?.request?.elapsed_ms;
  plant(
    `${hungCell}'s request line with elapsed_ms moved to ${answerBoundMs + 1}`,
    [hungCell],
    hungElapsed === undefined || hungElapsed === null ? undefined : answerBoundMs + 1,
    (value) => answerBoundProblems(numberOf(value)),
    (problem) => problem.includes("(elapsed_ms), past")
  );
  for (const cell of cellsOf().filter(ciFaultCell)) {
    const id = cell.id;
    if (!ran.has(id)) continue;
    const ciRun = ciTarget(manifest);
    const answer = answerOfCell(id);
    const missing = ciMissingCause(cell, ciRun);
    const check = (value: JsonValue) =>
      unreadCIProblems(value, "c-ci", ciRun.repo, ciRun.head, "proof", missing);
    const rejected = (problem: string) => problem.startsWith("c-ci stands ");
    plantFromEvidence(
      `${id}'s unread CI cause naming another repository`,
      id,
      answer,
      (value) => {
        const ci = ciOfSubject(checkOf(value, "c-ci"), ciRun.head);
        ci.detail = textOf(ci.detail).replaceAll(ciRun.repo, "acme/other-repository");
        return value;
      },
      check,
      rejected
    );
    plantFromEvidence(
      `${id}'s unread CI cause with its detail removed`,
      id,
      answer,
      (value) => {
        delete ciOfSubject(checkOf(value, "c-ci"), ciRun.head).detail;
        return value;
      },
      check,
      rejected
    );
    plantFromEvidence(
      `${id}'s unread CI cause with only its target and no description of the missing evidence`,
      id,
      answer,
      (value) => {
        ciOfSubject(checkOf(value, "c-ci"), ciRun.head).detail =
          `No evidence for proof at ${ciRun.repo} ${ciRun.head}.`;
        return value;
      },
      check,
      rejected
    );
    if (cell.incompleteCI) continue;
    const key = manifest.targets.ci_head;
    const status = cell.hang === "check-runs" ? "never" : (cell.diagnosis?.status ?? 500);
    const captured = writerRequestsOf(cellDirOf(id)) ?? undefined;
    plantFromEvidence(
      `${id}'s CI writer capture with the fault moved to another commit`,
      id,
      captured,
      (value) => {
        for (const send of ciListSends(objectOf(objectOf(value).requests), key))
          send.key = `${ciRun.repo}@other`;
        return value;
      },
      (value) => {
        const capture = objectOf(value);
        return ciBackfillFaultProblems(
          numberOf(capture.code) ?? -1,
          objectOf(capture.requests),
          key,
          status
        );
      },
      (problem) => problem.startsWith("CI backfill exited")
    );
  }
  for (const kind of hangKinds) {
    if (kind === "check-runs") continue;
    const id = `c9m-${kind}-head`;
    const hang = hangOf(kind, manifest);
    const [read] = diagnosedOfCell(id);
    const lines = linesOfCell(id);
    const hungLogId = read?.log_id ?? "";
    const hungLines = (value: JsonValue, moved: (line: LogFields) => LogFields) =>
      objectsOf(value).map((line) =>
        causeLinesOf([line], hungLogId).length > 0 &&
        hang.causes.some((cause) => cause.dependency === textOf(line.dependency))
          ? moved(line)
          : line
      );
    const judged = (value: JsonValue) =>
      hungCauseProblems(objectsOf(value), hungLogId, hang.causes, hang.chained);
    plantFromEvidence(
      `${id}'s log with its cause lines of the route GitHub never answered naming another dependency`,
      id,
      lines,
      (value) => hungLines(value, (line) => ({ ...line, dependency: "an unrelated read" })),
      judged,
      (problem) => problem.startsWith("no cause line of its request names")
    );
    plantFromEvidence(
      `${id}'s log with the bound that ended each call taken out of its cause lines' errors`,
      id,
      lines,
      (value) =>
        hungLines(value, (line) =>
          mapCauseErrors(line, (error) =>
            error
              .replaceAll(githubDeadlineText, "status 500")
              .replaceAll(ownDeadlineText, "status 500")
          )
        ),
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
      const log = diagnosedOfCell(id);
      const isMissingTarget = (problem: string) =>
        problem.includes("no diagnostic line of its request names");
      plantFromEvidence(
        `${id}'s log with the status taken out of its cause lines' errors`,
        id,
        linesOfCell(id),
        (value) =>
          objectsOf(value).map((line) =>
            line.msg === diagnosticFields.causeMessage
              ? mapCauseErrors(line, (error) =>
                  error.replaceAll(`status ${status}`, "status unknown")
                )
              : line
          ),
        (value) => diagnosticsProblems(objectsOf(value), log),
        isMissingTarget,
        isMissingTarget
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
    const factsFile = join(cellDirOf(id), "middle-merge.json");
    const failedAt = existsSync(factsFile) ? readOwn<{ failedAt: string }>(factsFile).failedAt : "";
    for (const { number } of middleMergeFailures) {
      const target = middleMergeTarget(number);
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
      const logId = read?.record.request?.log_id ?? "";
      plantFromEvidence(
        `${caller} middle merge with #${number}'s checks mis-associated`,
        id,
        lines,
        (value) =>
          objectsOf(value).map((line) =>
            line.msg === diagnosticFields.causeMessage &&
            line.log_id === logId &&
            line.dependency === dependencies.history &&
            line.repo === middleMerge.own &&
            textOf(line.number) === String(number)
              ? { ...line, checks: [...checks] }
              : line
          ),
        (value) => middleMergeCauseProblems(objectsOf(value), logId, failedAt),
        (problem) => problem.startsWith(`#${number}: cause names checks`)
      );
    }
    const printedProblems = (value: JsonValue) => middleMergePrintedProblems(textOf(value));
    plantFromEvidence(
      `${caller} middle merge with a definite no printed for k8`,
      id,
      read?.stdout,
      (value) => {
        const wrong = parsedJson(textOf(value));
        checkOf(wrong, "k8").pass_stands = { answer: "no" };
        return JSON.stringify(wrong);
      },
      printedProblems,
      (problem) => problem.includes("the packaged client's JSON: k8: a pass stands no")
    );
    plantFromEvidence(
      `${caller} middle merge with malformed packaged-client JSON`,
      id,
      read?.stdout,
      () => "{",
      printedProblems,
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

function caseOf(cell: Cell): string {
  switch (cell.plan) {
    case "unrecorded-pull":
      return "c9508-unrecorded-pull";
    case "cold-long-history-miss":
      return "c7179-cold-long-history-miss";
    default:
      return `c${cell.plan}`;
  }
}

function report(): number {
  const storedManifest = join(workDir, "stored-manifest.json");
  const manifest = readOwn<Manifest>(
    existsSync(storedManifest) ? storedManifest : join(workDir, "manifest.json")
  );
  const provenance = readOwn<Provenance>(join(workDir, "provenance.json"));
  const rows: Record<string, unknown>[] = [];
  const failures: string[] = [];
  const table = [
    "| cell | plan | server | clients | delay ms | fault | exits | wall ms | GitHub requests / fetches / peak in flight | verdict |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
  ];
  const chosen = chosenCells();
  const chosenIds = new Set(chosen.map((cell) => cell.id));
  const cases = new Set(chosen.map(caseOf));
  const unrun = new Set(
    cellsOf()
      .filter((cell) => !chosenIds.has(cell.id))
      .map(caseOf)
  );
  for (const cell of chosen) {
    const stored = loadCell(cell.id);
    const kind = cell.judge.kind;
    if (stored === undefined) {
      failures.push(`${cell.id}: not run`);
      unrun.add(caseOf(cell));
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
    if (control.unknown) failures.push(`cell 8: UNKNOWN ${control.name}: ${control.problems[0]}`);
    else if (!control.rejected) failures.push(`cell 8: the checker did not reject ${control.name}`);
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
        `- ${control.name}: ${control.unknown ? `UNKNOWN (${control.problems[0]})` : control.rejected ? `rejected (${control.problems[0] ?? ""})` : "NOT REJECTED"}`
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
    console.log(
      `cell 8: ${control.name}: ${control.unknown ? "UNKNOWN" : control.rejected ? "rejected" : "NOT REJECTED"}`
    );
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
        `${cell.id} ${cell.server} ${cell.template ?? "base"} ${isColdHistory(cell) ? "cold-history" : cell.coldRead === undefined ? "direct" : "delayed"}`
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
if (mode === "github-paths") {
  const [upstream, log] = args;
  if (upstream === undefined || log === undefined) usage();
  writeFileSync(log, "");
  const proxy = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const path = url.pathname + url.search;
      appendFileSync(log, `${request.method} ${path}\n`);
      return fetch(new Request(new URL(path, upstream), request), { redirect: "manual" });
    },
  });
  console.log(`results-many-heads GitHub proxy on 127.0.0.1:${proxy.port}`);
} else if (
  ![
    "seed",
    "seed-stored",
    "seed-prior",
    "seed-before",
    "seed-read",
    "seed-cold-history",
    "record-cold-misses",
    "seed-unrecorded-pull",
    "before",
    "cell",
    "report",
  ].includes(mode ?? "")
) {
  usage();
}
if (mode !== "github-paths") requireEnvironment();
if (mode === "report") process.exit(report());
const [first, second] = args;
if (first === undefined || ((mode === "cell" || mode === "before") && second === undefined)) {
  usage();
}
if (mode === "seed" || mode === "seed-stored" || mode === "seed-before") {
  const kind = mode === "seed" ? "base" : mode === "seed-stored" ? "stored" : "before";
  await seed(readOwn<Stack>(first), kind).catch((error: unknown) => stopped(mode, error));
} else if (mode === "seed-unrecorded-pull") {
  await seedUnrecordedPull(readOwn<Stack>(first)).catch((error: unknown) => stopped(mode, error));
} else if (mode === "seed-cold-history" || mode === "record-cold-misses") {
  await seedColdHistory(readOwn<Stack>(first), mode === "record-cold-misses").catch(
    (error: unknown) => stopped(mode, error)
  );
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
} else if (mode !== "github-paths") {
  await runCell(first, readOwn<Stack>(second ?? "")).catch((error: unknown) =>
    stopped(`cell ${first}`, error)
  );
}

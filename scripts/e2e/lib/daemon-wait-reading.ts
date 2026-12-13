import { type Dirent, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";

export interface ReadingOptions {
  logProject: string;
  namespace: string;
  deployment: string;
  from: string;
  to: string;
  baselineFrom?: string;
  baselineTo?: string;
  evidence: string;
  loggingPages?: string;
  rigEvidence?: string;
}

type Json = Record<string, unknown>;
export interface Entry extends Json {
  insertId?: string;
  timestamp?: string;
  logName?: string;
  textPayload?: string;
  jsonPayload?: unknown;
  resource?: { type?: string; labels?: Record<string, string> };
  labels?: Record<string, string>;
}
export interface Problem {
  code: string;
  detail: string;
}
export interface LoggingRequest {
  resourceNames: string[];
  filter: string;
  orderBy: string;
  pageSize: number;
  pageToken?: string;
}
interface Coverage {
  from: string;
  to: string;
  complete: boolean;
  fullNamespace: boolean;
  request?: LoggingRequest;
}
interface Page {
  request: LoggingRequest;
  response: Json;
  file?: string;
}
export interface Source {
  kind: "logging-api" | "logging-pages" | "rig-evidence";
  entries: Entry[];
  pages: Page[];
  files: string[];
  coverage: Coverage[];
  problems: Problem[];
}
interface RecordRef {
  entry: number;
  insertId?: string;
  file?: string;
  line?: number;
}
export interface NormalizedRecord {
  kind: string;
  atMs: number | null;
  stream: string;
  daemon: boolean;
  boot: string | null;
  claimToken?: string;
  sessionId?: string;
  generation?: number;
  incarnation?: string;
  producer?: string;
  producerId?: string;
  waitId?: string;
  operation?: string;
  phase?: string;
  outcome?: string;
  elapsedDaemonWaitMs?: number;
  data: Json;
  ref: RecordRef;
}
interface NormalizedSource {
  records: NormalizedRecord[];
  daemonEntries: { atMs: number | null; stream: string }[];
  problems: Problem[];
  duplicates: { entries: number; records: number };
}
interface WaitReading {
  producer: string;
  producerId: string;
  waitId: string;
  claimToken: string;
  sessionId: string;
  generation: number;
  operation: string;
  fromMs: number | null;
  toMs: number | null;
  elapsedDaemonWaitMs: number | null;
  outcome: string;
  chargeStatus: "UNKNOWN" | "CHARGE_OBSERVED" | "NONE_OBSERVED";
  workerPhaseOutcome: "NOT_RECORDED";
  records: RecordRef[];
  boots: string[];
}
const terminal = ["success", "refused", "failed", "expired", "cancelled"] as const;
type Outcome = (typeof terminal)[number];
const weekMs = 7 * 24 * 60 * 60 * 1000;
const loggingEndpoint = "https://logging.googleapis.com/v2/entries:list";
const usage =
  "bun scripts/e2e/lib/daemon-wait-reading.ts --log-project <project> --namespace <namespace> --deployment <daemon-deployment> --from <RFC3339> --to <RFC3339> [--baseline-from <RFC3339> --baseline-to <RFC3339>] --evidence <directory> [--logging-pages <manifest.json> | --rig-evidence <directory>]";

function object(value: unknown): value is Json {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}
function instant(value: unknown): number | null {
  if (
    typeof value !== "string" ||
    !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)$/.test(value)
  )
    return null;
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) ? parsed : null;
}

export function parseArguments(args: string[]): ReadingOptions {
  const keys: Record<string, keyof ReadingOptions> = {
    "--log-project": "logProject",
    "--namespace": "namespace",
    "--deployment": "deployment",
    "--from": "from",
    "--to": "to",
    "--baseline-from": "baselineFrom",
    "--baseline-to": "baselineTo",
    "--evidence": "evidence",
    "--logging-pages": "loggingPages",
    "--rig-evidence": "rigEvidence",
  };
  const values: Partial<ReadingOptions> = {};
  for (let index = 0; index < args.length; index += 2) {
    const key = keys[args[index]];
    const value = args[index + 1];
    if (!key || !value || value.startsWith("--") || values[key] !== undefined)
      throw new Error("Invalid, repeated or missing argument");
    values[key] = value;
  }
  if (!values.logProject) throw new Error("Missing --log-project");
  if (!values.namespace) throw new Error("Missing --namespace");
  if (!values.deployment) throw new Error("Missing --deployment");
  if (!values.from) throw new Error("Missing --from");
  if (!values.to) throw new Error("Missing --to");
  if (!values.evidence) throw new Error("Missing --evidence");
  if (values.loggingPages && values.rigEvidence) throw new Error("Choose one offline source");
  for (const key of ["logProject", "namespace", "deployment"] as const) {
    const value = values[key];
    if (value === undefined || !/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(value))
      throw new Error(`Invalid ${key}`);
  }
  if ((values.baselineFrom === undefined) !== (values.baselineTo === undefined))
    throw new Error("Supply both baseline bounds");
  for (const [from, to] of [
    [values.from, values.to],
    [values.baselineFrom, values.baselineTo],
  ]) {
    if (from === undefined && to === undefined) continue;
    const start = instant(from),
      end = instant(to);
    if (start === null || end === null || start >= end)
      throw new Error("Window bounds must be ordered RFC3339 instants");
  }
  if (values.baselineTo && Date.parse(values.baselineTo) > Date.parse(values.from))
    throw new Error("Baseline must end before the observation");
  return values as ReadingOptions;
}

export function loggingRequest(options: ReadingOptions): LoggingRequest {
  return {
    resourceNames: [`projects/${options.logProject}`],
    filter: `resource.type="k8s_container" AND resource.labels.namespace_name=${JSON.stringify(options.namespace)} AND timestamp>=${JSON.stringify(options.baselineFrom ?? options.from)} AND timestamp<${JSON.stringify(options.to)}`,
    orderBy: "timestamp asc",
    pageSize: 1000,
  };
}

function coverageOf(request: LoggingRequest): Coverage {
  const from = /\btimestamp\s*>=\s*"([^"]+)"/.exec(request.filter)?.[1] ?? "";
  const to = /\btimestamp\s*<\s*"([^"]+)"/.exec(request.filter)?.[1] ?? "";
  return { from, to, complete: false, fullNamespace: false, request };
}

export async function collectLogging(
  initial: LoggingRequest,
  next: (request: LoggingRequest) => Promise<unknown>
): Promise<Source> {
  const result: Source = {
    kind: "logging-api",
    entries: [],
    pages: [],
    files: [],
    problems: [],
    coverage: [coverageOf(initial)],
  };
  const seen = new Set<string>();
  let pageToken: string | undefined;
  for (;;) {
    const request = { ...initial };
    if (pageToken !== undefined) request.pageToken = pageToken;
    let response: unknown;
    try {
      response = await next(request);
    } catch {
      result.problems.push({
        code: "PAGE_READ_FAILED",
        detail: `Logging page ${result.pages.length + 1} could not be read`,
      });
      break;
    }
    if (
      !object(response) ||
      response.error !== undefined ||
      (response.entries !== undefined &&
        (!Array.isArray(response.entries) || !response.entries.every(object))) ||
      (response.nextPageToken !== undefined && typeof response.nextPageToken !== "string")
    ) {
      result.problems.push({
        code: "INVALID_LOGGING_PAGE",
        detail: `Logging page ${result.pages.length + 1} has an invalid response`,
      });
      break;
    }
    result.pages.push({ request, response });
    result.entries.push(...((response.entries ?? []) as Entry[]));
    const token = response.nextPageToken as string | undefined;
    if (!token) {
      result.coverage[0].complete = true;
      break;
    }
    if (seen.has(token)) {
      result.problems.push({
        code: "CYCLIC_PAGINATION",
        detail: "Logging repeated a continuation token",
      });
      break;
    }
    seen.add(token);
    pageToken = token;
  }
  return result;
}

export async function readLoggingPages(path: string, options: ReadingOptions): Promise<Source> {
  const result: Source = {
    kind: "logging-pages",
    entries: [],
    pages: [],
    files: [],
    coverage: [],
    problems: [],
  };
  let manifest: unknown;
  try {
    manifest = JSON.parse(readFileSync(path, "utf8"));
  } catch {
    result.problems.push({
      code: "MANIFEST_READ_FAILED",
      detail: "The Logging page manifest could not be read",
    });
    return result;
  }
  const queries =
    object(manifest) && Array.isArray(manifest.queries) ? manifest.queries : [manifest];
  for (const query of queries) {
    if (!object(query) || !Array.isArray(query.pages) || query.pages.length === 0) {
      result.problems.push({
        code: "INVALID_MANIFEST",
        detail: "Each captured query must name its pages in order",
      });
      continue;
    }
    const loaded: { request?: unknown; response: unknown; file: string }[] = [];
    for (const page of query.pages) {
      const name = typeof page === "string" ? page : object(page) ? page.file : undefined;
      if (typeof name !== "string") {
        result.problems.push({ code: "INVALID_MANIFEST", detail: "A captured page has no file" });
        break;
      }
      const file = resolve(dirname(path), name);
      try {
        const value: unknown = JSON.parse(readFileSync(file, "utf8"));
        loaded.push({
          request: object(value) ? value.request : undefined,
          response: object(value) && value.response !== undefined ? value.response : value,
          file,
        });
        result.files.push(file);
      } catch {
        result.problems.push({
          code: "PAGE_READ_FAILED",
          detail: `Captured page ${loaded.length + 1} could not be read`,
        });
        break;
      }
    }
    const initial = query.request ?? loaded[0]?.request;
    if (
      !object(initial) ||
      !Array.isArray(initial.resourceNames) ||
      !initial.resourceNames.every((value) => typeof value === "string") ||
      typeof initial.filter !== "string" ||
      typeof initial.orderBy !== "string" ||
      typeof initial.pageSize !== "number" ||
      initial.pageToken
    ) {
      result.problems.push({
        code: "MISSING_QUERY",
        detail: "The capture must retain its initial entries:list request",
      });
      continue;
    }
    let index = 0;
    let mismatch = false;
    const read = await collectLogging(initial as unknown as LoggingRequest, async (request) => {
      const page = loaded[index++];
      if (!page) throw new Error("truncated");
      if (page.request !== undefined && JSON.stringify(page.request) !== JSON.stringify(request)) {
        const saved = page.request;
        if (
          !object(saved) ||
          saved.filter !== request.filter ||
          saved.orderBy !== request.orderBy ||
          saved.pageSize !== request.pageSize ||
          JSON.stringify(saved.resourceNames) !== JSON.stringify(request.resourceNames) ||
          (saved.pageToken ?? undefined) !== request.pageToken
        ) {
          mismatch = true;
          throw new Error("request mismatch");
        }
      }
      return page.response;
    });
    if (mismatch)
      read.problems.push({
        code: "PAGE_REQUEST_MISMATCH",
        detail: "A saved continuation request changed query or page token",
      });
    else if (index > loaded.length)
      read.problems.push({
        code: "TRUNCATED_PAGINATION",
        detail: "The last captured page still names a next page",
      });
    if (index < loaded.length || loaded.length !== query.pages.length) {
      read.coverage[0].complete = false;
      read.problems.push({
        code: "CAPTURE_PAGE_GAP",
        detail: "The manifest contains unread or missing pages",
      });
    }
    read.pages.forEach((page, pageIndex) => {
      page.file = loaded[pageIndex].file;
    });
    const coverage = read.coverage[0];
    const canonical = loggingRequest({
      ...options,
      baselineFrom: undefined,
      baselineTo: undefined,
      from: coverage.from,
      to: coverage.to,
    });
    coverage.fullNamespace =
      initial.filter === canonical.filter &&
      JSON.stringify(initial.resourceNames) === JSON.stringify(canonical.resourceNames);
    result.entries.push(...read.entries);
    result.pages.push(...read.pages);
    result.coverage.push(...read.coverage);
    result.problems.push(...read.problems);
  }
  return result;
}

export async function readRigEvidence(directory: string): Promise<Source> {
  const result: Source = {
    kind: "rig-evidence",
    entries: [],
    pages: [],
    files: [],
    coverage: [],
    problems: [],
  };
  const visit = (dir: string) => {
    let children: Dirent[];
    try {
      children = readdirSync(dir, { withFileTypes: true });
    } catch {
      result.problems.push({
        code: "RIG_READ_FAILED",
        detail: "A rig evidence directory could not be read",
      });
      return;
    }
    for (const child of children) {
      const file = join(dir, child.name);
      if (child.isDirectory()) {
        visit(file);
        continue;
      }
      if (!child.isFile() || !/\.(?:log|jsonl|ndjson)$/.test(child.name)) continue;
      result.files.push(file);
      try {
        readFileSync(file, "utf8")
          .split("\n")
          .forEach((line, index) => {
            if (line.trim())
              result.entries.push({ textPayload: line, rigFile: file, rigLine: index + 1 });
          });
      } catch {
        result.problems.push({
          code: "RIG_READ_FAILED",
          detail: "A rig evidence log could not be read",
        });
      }
    }
  };
  visit(directory);
  if (result.files.length === 0)
    result.problems.push({ code: "NO_RIG_LOGS", detail: "No rig log files were found" });
  return result;
}

function payloadOf(entry: Entry): { payload: Json; text: string } {
  if (object(entry.jsonPayload)) {
    const nested =
      typeof entry.jsonPayload.message === "string"
        ? entry.jsonPayload.message
        : typeof entry.jsonPayload.msg === "string"
          ? entry.jsonPayload.msg
          : "";
    if (nested.includes('"event":"daemon_wait"') || nested.includes('"event": "daemon_wait"'))
      return payloadOf({ textPayload: nested });
    return { payload: entry.jsonPayload, text: nested };
  }
  const text = typeof entry.textPayload === "string" ? entry.textPayload : "";
  const start = text.indexOf("{");
  if (start >= 0) {
    try {
      const payload: unknown = JSON.parse(text.slice(start));
      if (object(payload)) return { payload, text };
    } catch {}
  }
  const payload: Json = {};
  for (const match of text.matchAll(
    /(?:^|\s)([A-Za-z][A-Za-z0-9_.]*)=("(?:\\.|[^"\\])*"|[^\s]+)/g
  )) {
    let value: unknown = match[2];
    if (match[2].startsWith('"')) {
      try {
        value = JSON.parse(match[2]);
      } catch {
        continue;
      }
    } else if (value === "true" || value === "false") value = value === "true";
    else if (/^-?\d+(?:\.\d+)?$/.test(match[2])) value = Number(match[2]);
    payload[match[1]] = value;
  }
  return { payload, text };
}

const dataFields = [
  "msg",
  "project",
  "boot",
  "run",
  "action",
  "timer",
  "reason",
  "window",
  "episode",
  "witness",
  "reporterPods",
  "at",
  "start",
  "end",
  "origin",
  "allowance",
  "postHello",
  "credit",
  "due",
  "armed",
  "armedFor",
  "recheckAt",
  "podUID",
  "reporter",
  "lease",
  "success",
  "outcome",
  "observed",
  "chargedBefore",
  "launchFailure",
  "launchFailures",
  "deaths",
];

function normalize(options: ReadingOptions, source: Source): NormalizedSource {
  const records: NormalizedRecord[] = [];
  const problems: Problem[] = [];
  const daemonEntries: { atMs: number | null; stream: string }[] = [];
  const seenEntries = new Map<string, string>();
  const seenRecords = new Set<string>();
  const projects = new Set<string>();
  const deploymentNames = new Set([options.deployment]);
  const deploymentPods = new Set<string>();
  if (source.kind !== "rig-evidence")
    for (const entry of source.entries) {
      if (entry.resource?.labels?.namespace_name !== options.namespace) continue;
      const { payload } = payloadOf(entry);
      if (
        payload.msg !== "legion daemon started" ||
        typeof payload.project !== "string" ||
        payload.project.toLowerCase() !== options.deployment.toLowerCase()
      )
        continue;
      const controller = entry.labels?.["logging.gke.io/top_level_controller_name"];
      const pod = entry.resource?.labels?.pod_name;
      if (controller) deploymentNames.add(controller);
      if (pod) deploymentPods.add(pod);
    }
  let duplicateEntries = 0,
    duplicateRecords = 0;
  for (let index = 0; index < source.entries.length; index++) {
    const entry = source.entries[index];
    const labels = entry.resource?.labels ?? {};
    if (
      (entry.textPayload !== undefined && typeof entry.textPayload !== "string") ||
      (entry.jsonPayload !== undefined && !object(entry.jsonPayload)) ||
      (source.kind !== "rig-evidence" &&
        (typeof labels.namespace_name !== "string" || typeof labels.pod_name !== "string"))
    ) {
      problems.push({
        code: "INVALID_LOGGING_ENTRY",
        detail: `Entry ${index} has an invalid payload or resource envelope`,
      });
      continue;
    }
    if (
      source.kind !== "rig-evidence" &&
      (labels.namespace_name !== options.namespace ||
        (labels.project_id && labels.project_id !== options.logProject))
    )
      continue;
    const encoded = JSON.stringify(entry);
    if (entry.insertId) {
      const key = JSON.stringify([
        entry.logName,
        labels.project_id,
        labels.cluster_name,
        labels.location,
        labels.namespace_name,
        labels.pod_name,
        labels.container_name,
        entry.insertId,
      ]);
      const existing = seenEntries.get(key);
      if (existing !== undefined) {
        duplicateEntries++;
        if (existing !== encoded)
          problems.push({
            code: "CONFLICTING_ENTRY",
            detail: `Logging entry ${index} reuses an entry ID with different content`,
          });
        continue;
      }
      seenEntries.set(key, encoded);
    }
    const { payload, text } = payloadOf(entry);
    const msg =
      typeof payload.msg === "string"
        ? payload.msg
        : typeof payload.message === "string"
          ? payload.message
          : text;
    const file = typeof entry.rigFile === "string" ? entry.rigFile : undefined;
    const rigDirectory = dirname(file ?? ".").replace(/\/panes$/, "");
    const stream =
      source.kind === "rig-evidence"
        ? `rig:${rigDirectory}`
        : (labels.pod_name ?? "unknown-daemon-pod");
    const isDaemon =
      source.kind === "rig-evidence"
        ? /(?:^|\/)daemon(?:[.-][^/]*)?\.(?:log|jsonl|ndjson)$/.test(file ?? "") ||
          msg.startsWith("legion daemon ") ||
          msg.startsWith("supervise:") ||
          msg.startsWith("api:") ||
          msg.startsWith("daemon contact ")
        : deploymentPods.has(labels.pod_name) ||
          [...deploymentNames].some(
            (name) =>
              entry.labels?.["logging.gke.io/top_level_controller_name"] === name ||
              labels.pod_name === name ||
              !!labels.pod_name?.startsWith(`${name}-`)
          );
    const timestamp =
      typeof payload.atMs === "number"
        ? payload.atMs
        : (instant(payload.at) ?? instant(payload.time) ?? instant(entry.timestamp));
    if (isDaemon) daemonEntries.push({ atMs: timestamp, stream });
    let kind: string | undefined;
    if (payload.event === "daemon_wait" || /"event"\s*:\s*"daemon_wait"/.test(text)) kind = "wait";
    else if (isDaemon && msg === "legion daemon started") {
      kind = "boot";
      if (typeof payload.project === "string") projects.add(payload.project.toLowerCase());
    } else if (
      isDaemon &&
      (msg === "legion daemon stopped" || msg === "legion daemon stopped waiting for its work")
    )
      kind = "boot-reference";
    else if (isDaemon && msg === "legion daemon state events on") kind = "boot-context";
    else if (isDaemon && msg === "supervise: launched") kind = "launch";
    else if (
      isDaemon &&
      (msg === "api: claim registered" || msg === "api: launched controller registered")
    )
      kind = "registration";
    else if (isDaemon && msg === "supervise: process died") kind = "process-death";
    else if (
      isDaemon &&
      (payload.launchFailure !== undefined ||
        payload.launchFailures !== undefined ||
        payload.deaths !== undefined)
    )
      kind = "charge";
    else if (isDaemon && msg.startsWith("daemon contact ")) kind = "contact";
    else if (
      /is being retried for up to 10 min(?:ute)?s?\b/i.test(msg) ||
      /is being sent again for up to 10 min(?:ute)?s?\b/i.test(msg)
    )
      kind = "baseline-notice";
    else if (
      /daemon was unreachable.*stayed so for 10 min(?:ute)?s?\b/i.test(msg) ||
      /daemon gave no answer within.*10 min(?:ute)?s?\b/i.test(msg)
    )
      kind = "baseline-failure";
    else if (/daemon wait observation unavailable/.test(msg)) kind = "observation-unavailable";
    if (!kind) continue;
    const record: NormalizedRecord = {
      kind,
      atMs: timestamp,
      stream,
      daemon: isDaemon,
      boot: null,
      data: {},
      ref: {
        entry: index,
        insertId: entry.insertId,
        file,
        line: typeof entry.rigLine === "number" ? entry.rigLine : undefined,
      },
    };
    for (const field of dataFields)
      if (payload[field] !== undefined) record.data[field] = payload[field];
    for (const [field, alias] of [
      ["claimToken", "claim"],
      ["sessionId", "session"],
      ["generation", "generation"],
      ["incarnation", "incarnation"],
      ["producer", "producer"],
      ["producerId", "producerId"],
      ["waitId", "waitId"],
      ["operation", "operation"],
      ["phase", "phase"],
      ["outcome", "outcome"],
      ["elapsedDaemonWaitMs", "elapsedDaemonWaitMs"],
    ] as const) {
      const value = payload[field] ?? payload[alias];
      if (value !== undefined) Object.assign(record, { [field]: value });
    }
    if (kind === "wait") {
      const identityFields = [
        record.producerId,
        record.waitId,
        record.claimToken,
        record.sessionId,
      ];
      if (
        payload.version !== 1 ||
        !["ts-retry", "go-turn-report"].includes(record.producer ?? "") ||
        !identityFields.every(
          (value) => typeof value === "string" && /^[A-Za-z0-9_.-]{1,512}$/.test(value)
        ) ||
        typeof record.generation !== "number" ||
        !Number.isSafeInteger(record.generation) ||
        record.generation <= 0 ||
        typeof record.operation !== "string" ||
        !/^[A-Za-z0-9_ /'-]{1,128}$/.test(record.operation) ||
        !["start", "end"].includes(record.phase ?? "") ||
        typeof timestamp !== "number" ||
        !Number.isSafeInteger(timestamp) ||
        typeof record.elapsedDaemonWaitMs !== "number" ||
        !Number.isFinite(record.elapsedDaemonWaitMs) ||
        record.elapsedDaemonWaitMs < 0 ||
        (record.phase === "start"
          ? record.outcome !== "waiting" || record.elapsedDaemonWaitMs !== 0
          : !terminal.includes(record.outcome as Outcome))
      ) {
        problems.push({
          code: "INVALID_WAIT_RECORD",
          detail: `Entry ${index} has an invalid correlated wait`,
        });
        continue;
      }
    }
    const signature = JSON.stringify([
      kind,
      record.atMs,
      record.claimToken,
      record.sessionId,
      record.generation,
      record.incarnation,
      record.producer,
      record.producerId,
      record.waitId,
      record.operation,
      record.phase,
      record.outcome,
      record.elapsedDaemonWaitMs,
      record.data,
      kind === "wait" ? undefined : stream,
    ]);
    if (seenRecords.has(signature)) {
      duplicateRecords++;
      continue;
    }
    seenRecords.add(signature);
    records.push(record);
  }
  const relevant = records.filter((record) => {
    if (record.daemon || source.kind === "rig-evidence" || projects.size === 0) return true;
    const entry = source.entries[record.ref.entry];
    return [...projects].some(
      (project) =>
        record.claimToken?.startsWith(`legion-${project}-`) ||
        entry.resource?.labels?.pod_name?.startsWith(`legion-${project}-`) ||
        entry.labels?.["k8s-pod/legion_dev/project"]?.toLowerCase() === project
    );
  });
  relevant.sort((a, b) => (a.atMs ?? Infinity) - (b.atMs ?? Infinity) || a.ref.entry - b.ref.entry);
  const nextBoot = new Map<string, NormalizedRecord>();
  const contextBoot = new Map<NormalizedRecord, string | null>();
  for (let index = relevant.length - 1; index >= 0; index--) {
    const record = relevant[index];
    if (record.kind === "boot") {
      if (record.data.boot === undefined || record.atMs === null)
        problems.push({
          code: "INVALID_BOOT",
          detail: `Entry ${record.ref.entry} lacks its boot identity or time`,
        });
      record.boot = `${record.stream}:${record.data.project ?? ""}:${record.data.boot ?? "unknown"}:${record.atMs}`;
      nextBoot.set(record.stream, record);
    } else if (record.kind === "boot-context") {
      contextBoot.set(record, nextBoot.get(record.stream)?.boot ?? null);
      nextBoot.delete(record.stream);
    }
  }
  const boots = new Map<string, string | null>();
  const identities = new Map<
    string,
    { generation?: number; sessionId?: string; incarnation?: string }
  >();
  for (const record of relevant) {
    if (!record.daemon) continue;
    if (record.kind === "boot") boots.set(record.stream, record.boot);
    else if (record.kind === "boot-context") {
      record.boot = contextBoot.get(record) ?? null;
      boots.set(record.stream, record.boot);
    } else record.boot = boots.get(record.stream) ?? null;
    if (record.claimToken) {
      const key = JSON.stringify([record.stream, record.claimToken]);
      const held = identities.get(key);
      if (record.kind === "launch")
        identities.set(key, { generation: record.generation, incarnation: record.incarnation });
      else if (record.kind === "registration") {
        const incarnation =
          held && held.generation === record.generation ? held.incarnation : undefined;
        identities.set(key, {
          generation: record.generation,
          sessionId: record.sessionId,
          incarnation,
        });
        record.incarnation ??= incarnation;
      } else {
        const compatible =
          held &&
          (record.generation === undefined || record.generation === held.generation) &&
          (record.sessionId === undefined || record.sessionId === held.sessionId) &&
          (record.incarnation === undefined || record.incarnation === held.incarnation);
        if (compatible) {
          record.generation ??= held.generation;
          record.sessionId ??= held.sessionId;
          record.incarnation ??= held.incarnation;
        }
      }
    }
  }
  return {
    records: relevant,
    daemonEntries,
    problems,
    duplicates: { entries: duplicateEntries, records: duplicateRecords },
  };
}

function windowReading(
  options: ReadingOptions,
  source: Source,
  normalized: NormalizedSource,
  from: string,
  to: string
) {
  const lower = Date.parse(from),
    upper = Date.parse(to);
  const unknown: Problem[] = [...source.problems, ...normalized.problems];
  const covers = source.coverage
    .filter((coverage) => coverage.complete && coverage.fullNamespace)
    .map((coverage) => [Date.parse(coverage.from), Date.parse(coverage.to)])
    .sort((a, b) => a[0] - b[0]);
  let reached = lower;
  for (const [start, end] of covers) if (start <= reached) reached = Math.max(reached, end);
  if (reached < upper || source.kind === "rig-evidence")
    unknown.push({
      code: "INCOMPLETE_SOURCE",
      detail: "The source does not establish a complete namespace read for this window",
    });
  const inside = (record: { atMs: number | null }) =>
    record.atMs !== null && record.atMs >= lower && record.atMs < upper;
  const records = normalized.records.filter(inside);
  const boots = records.filter((record) => record.kind === "boot");
  const streams = new Set(normalized.daemonEntries.filter(inside).map((entry) => entry.stream));
  if (streams.size === 0)
    unknown.push({
      code: "MISSING_BOOT",
      detail: `No daemon boot was read for deployment ${options.deployment}`,
    });
  for (const stream of streams) {
    if (!boots.some((boot) => boot.stream === stream))
      unknown.push({
        code: "MISSING_BOOT",
        detail: `No boot was read in this window for ${stream}`,
      });
  }
  for (const reference of records.filter((record) => record.kind === "boot-reference")) {
    const referenceAt = reference.atMs;
    if (
      !normalized.records.some(
        (record) =>
          record.kind === "boot" &&
          record.stream === reference.stream &&
          record.data.boot === reference.data.boot &&
          record.atMs !== null &&
          referenceAt !== null &&
          record.atMs <= referenceAt
      )
    ) {
      unknown.push({
        code: "MISSING_BOOT",
        detail: `Boot ${reference.data.boot} of ${reference.stream} was referenced but not read`,
      });
    }
  }
  const charges = records.filter(
    (record) =>
      record.kind === "charge" &&
      [record.data.launchFailure, record.data.launchFailures, record.data.deaths].some(
        (value) => typeof value === "number" && value > 0
      )
  );
  for (const record of records) {
    if (record.daemon && record.kind !== "boot" && record.boot === null)
      unknown.push({
        code: "UNASSIGNED_BOOT",
        detail: `Entry ${record.ref.entry} precedes its daemon boot evidence`,
      });
  }
  const groups = new Map<string, NormalizedRecord[]>();
  for (const record of normalized.records.filter((record) => record.kind === "wait")) {
    const key = JSON.stringify([record.producer, record.producerId, record.waitId]);
    const list = groups.get(key) ?? [];
    list.push(record);
    groups.set(key, list);
  }
  const counts = {
    success: 0,
    refused: 0,
    failed: 0,
    expired: 0,
    cancelled: 0,
    missingEnd: 0,
    missingStart: 0,
  };
  const waits: WaitReading[] = [];
  for (const list of groups.values()) {
    if (!list.some(inside)) continue;
    const starts = list.filter((record) => record.phase === "start"),
      ends = list.filter((record) => record.phase === "end");
    const first = starts[0] ?? ends[0];
    if (!first) {
      unknown.push({
        code: "INVALID_WAIT_RECORD",
        detail: "A wait group has no start or end record",
      });
      continue;
    }
    const { producer, producerId, waitId, claimToken, sessionId, generation, operation } = first;
    if (
      producer === undefined ||
      producerId === undefined ||
      waitId === undefined ||
      claimToken === undefined ||
      sessionId === undefined ||
      generation === undefined ||
      operation === undefined
    ) {
      unknown.push({
        code: "INVALID_WAIT_RECORD",
        detail: "A wait group lacks its correlated identity",
      });
      continue;
    }
    const start = starts[0],
      end = ends[0];
    const startAt = start?.atMs ?? null;
    const endAt = end?.atMs ?? null;
    const endElapsed = end?.elapsedDaemonWaitMs;
    let valid = starts.length === 1 && ends.length === 1;
    if (!start) {
      counts.missingStart++;
      unknown.push({
        code: "MISSING_WAIT_START",
        detail: `Wait ${first.producerId}/${first.waitId} has no start`,
      });
    }
    if (!end) {
      counts.missingEnd++;
      unknown.push({
        code: "MISSING_WAIT_END",
        detail: `Wait ${first.producerId}/${first.waitId} has no end`,
      });
    }
    if (start && end) {
      if (
        startAt === null ||
        endAt === null ||
        endElapsed === undefined ||
        ["claimToken", "sessionId", "generation", "operation"].some(
          (field) => start[field as keyof NormalizedRecord] !== end[field as keyof NormalizedRecord]
        ) ||
        endAt < startAt ||
        endElapsed > endAt - startAt
      )
        valid = false;
      if (!inside(start) || !inside(end)) {
        valid = false;
        unknown.push({
          code: "CENSORED_WAIT",
          detail: `Wait ${first.producerId}/${first.waitId} crosses a reading boundary`,
        });
      }
    }
    if (!valid && start && end)
      unknown.push({
        code: "MISMATCHED_WAIT",
        detail: `Wait ${first.producerId}/${first.waitId} has conflicting identities, times or phases`,
      });
    const matchingIdentity = (record: NormalizedRecord) =>
      record.claimToken === first.claimToken &&
      record.sessionId === first.sessionId &&
      record.generation === first.generation;
    const registration = normalized.records.find(
      (record) =>
        record.daemon &&
        ["registration", "contact"].includes(record.kind) &&
        matchingIdentity(record) &&
        (source.kind !== "rig-evidence" || record.stream === first.stream) &&
        record.atMs !== null &&
        record.atMs <= (end?.atMs ?? upper)
    );
    const bindings = normalized.records.filter(
      (record) =>
        record.daemon &&
        ["launch", "registration"].includes(record.kind) &&
        (source.kind !== "rig-evidence" || record.stream === first.stream) &&
        record.claimToken === first.claimToken &&
        record.atMs !== null &&
        record.atMs <= (end?.atMs ?? upper)
    );
    const current = bindings.at(-1);
    const conflicting =
      current !== undefined &&
      (current.generation !== first.generation ||
        (current.sessionId !== undefined && current.sessionId !== first.sessionId));
    const relatedCharges = charges.filter(
      (record) =>
        record.claimToken === first.claimToken &&
        record.atMs !== null &&
        record.atMs >= (startAt ?? lower) &&
        (source.kind !== "rig-evidence" || record.stream === first.stream) &&
        (record.generation === undefined || record.generation === first.generation) &&
        (record.sessionId === undefined || record.sessionId === first.sessionId)
    );
    let chargeStatus: WaitReading["chargeStatus"] = relatedCharges.length
      ? "CHARGE_OBSERVED"
      : "UNKNOWN";
    if (!relatedCharges.length && registration && !conflicting && valid && unknown.length === 0)
      chargeStatus = "NONE_OBSERVED";
    if (!registration || conflicting)
      unknown.push({
        code: "UNVERIFIED_WAIT_IDENTITY",
        detail: `Wait ${first.producerId}/${first.waitId} has no matching current daemon launch/session evidence`,
      });
    let completed: { outcome: Outcome; elapsedDaemonWaitMs: number } | undefined;
    if (valid && end && end.outcome !== undefined && endElapsed !== undefined) {
      completed = { outcome: end.outcome as Outcome, elapsedDaemonWaitMs: endElapsed };
      counts[completed.outcome]++;
    }
    const touchedBoots: string[] = [];
    for (const boot of boots) {
      if (boot.atMs !== null && boot.atMs <= (endAt ?? upper) && boot.boot !== null)
        touchedBoots.push(boot.boot);
    }
    waits.push({
      producer,
      producerId,
      waitId,
      claimToken,
      sessionId,
      generation,
      operation,
      fromMs: start?.atMs ?? null,
      toMs: end?.atMs ?? null,
      elapsedDaemonWaitMs: completed ? completed.elapsedDaemonWaitMs : null,
      outcome: completed ? completed.outcome : "UNKNOWN",
      chargeStatus,
      workerPhaseOutcome: "NOT_RECORDED",
      records: list.map((record) => record.ref),
      boots: touchedBoots,
    });
  }
  const legacy = {
    notices: records.filter((record) => record.kind === "baseline-notice").length,
    failures: records.filter((record) => record.kind === "baseline-failure").length,
    identity: "UNAVAILABLE" as const,
  };
  if (legacy.notices || legacy.failures)
    unknown.push({
      code: "UNCORRELATED_BASELINE",
      detail:
        "Historical ten-minute lines record notices/failures but no claim/session/wait identity",
    });
  if (records.some((record) => record.kind === "observation-unavailable"))
    unknown.push({
      code: "WAIT_OBSERVATION_UNAVAILABLE",
      detail: "A producer could not record a wait identity",
    });
  if (normalized.records.some((record) => record.atMs === null))
    unknown.push({
      code: "MISSING_RECORD_TIME",
      detail: "A relevant record has no timestamp and cannot be assigned to a reading window",
    });
  const completeness = unknown.length ? ("UNKNOWN" as const) : ("COMPLETE" as const);
  if (completeness === "UNKNOWN")
    for (const wait of waits)
      if (wait.chargeStatus === "NONE_OBSERVED") wait.chargeStatus = "UNKNOWN";
  const episodeObserved = records.some(
    (record) => record.kind === "contact" && record.data.msg === "daemon contact episode"
  );
  const behavior = charges.length
    ? "CHARGES_OBSERVED"
    : counts.failed + counts.expired + counts.cancelled + counts.refused > 0
      ? "NON_SUCCESS_OBSERVED"
      : completeness === "UNKNOWN"
        ? "UNKNOWN"
        : waits.length
          ? "SUCCESS_WITHOUT_OBSERVED_CHARGE"
          : episodeObserved
            ? "OUTAGE_WITHOUT_WAIT_CALLS"
            : "NO_OUTAGE_OBSERVED";
  return {
    from,
    to,
    completeness,
    behavior,
    unknown,
    counts,
    waits,
    boots,
    charges,
    legacy,
    contact: records.filter((record) => record.kind === "contact"),
  };
}

export function accountReading(options: ReadingOptions, source: Source, now = Date.now()) {
  const normalized = normalize(options, source);
  const observation = windowReading(options, source, normalized, options.from, options.to);
  const baseline =
    options.baselineFrom && options.baselineTo
      ? windowReading(options, source, normalized, options.baselineFrom, options.baselineTo)
      : null;
  const unknown: Problem[] = [];
  if (!baseline)
    unknown.push({ code: "MISSING_BASELINE", detail: "No preceding baseline window was supplied" });
  for (const [label, window] of [
    ["observation", observation],
    ["baseline", baseline],
  ] as const) {
    if (
      window &&
      (Date.parse(window.to) - Date.parse(window.from) < weekMs || Date.parse(window.to) > now)
    )
      unknown.push({
        code: "INCOMPLETE_WEEK",
        detail: `The ${label} is not a completed seven-day window`,
      });
  }
  if (source.kind !== "logging-api")
    unknown.push({
      code: "OFFLINE_EVIDENCE",
      detail: "An offline capture or rig parse is not an observed production week",
    });
  if (observation.completeness === "UNKNOWN" || baseline?.completeness === "UNKNOWN")
    unknown.push({
      code: "INCOMPLETE_EVIDENCE",
      detail: "A requested window has incomplete evidence",
    });
  return {
    schema: "daemon-wait-reading/v1",
    generatedAt: new Date(now).toISOString(),
    source: {
      kind: source.kind,
      logProject: options.logProject,
      namespace: options.namespace,
      deployment: options.deployment,
      coverage: source.coverage,
      files: source.files,
      pages: source.pages.map((page) => ({
        request: page.request,
        entries: Array.isArray(page.response.entries) ? page.response.entries.length : 0,
        nextPageToken: page.response.nextPageToken,
        file: page.file,
      })),
    },
    productionWeek: unknown.length ? "UNKNOWN" : "OBSERVED",
    unknown,
    observation,
    baseline,
    duplicates: normalized.duplicates,
    normalized: normalized.records,
  };
}

interface CLIEnvironment {
  fetch?: typeof fetch;
  now?: () => number;
  stdout?: (text: string) => void;
  stderr?: (text: string) => void;
  metadataHost?: string;
}

export async function runCLI(args: string[], environment: CLIEnvironment = {}): Promise<number> {
  const stdout =
    environment.stdout ??
    ((text: string) => {
      process.stdout.write(text);
    });
  const stderr =
    environment.stderr ??
    ((text: string) => {
      process.stderr.write(text);
    });
  if (args.length === 1 && args[0] === "--help") {
    stdout(`${usage}\n`);
    return 0;
  }
  let options: ReadingOptions;
  try {
    options = parseArguments(args);
  } catch (error) {
    stderr(`${(error as Error).message}\n${usage}\n`);
    return 2;
  }
  let source: Source;
  if (options.loggingPages) source = await readLoggingPages(options.loggingPages, options);
  else if (options.rigEvidence) source = await readRigEvidence(options.rigEvidence);
  else {
    const request = loggingRequest(options);
    const fetcher = environment.fetch ?? fetch;
    const now = environment.now ?? Date.now;
    let token = "",
      expiresAt = 0;
    source = await collectLogging(request, async (page) => {
      if (!token || now() >= expiresAt) {
        const host =
          environment.metadataHost ?? process.env.GCE_METADATA_HOST ?? "metadata.google.internal";
        if (!/^[A-Za-z0-9.-]+(?::\d+)?$/.test(host)) throw new Error("Invalid metadata host");
        const response = await fetcher(
          `http://${host}/computeMetadata/v1/instance/service-accounts/default/token`,
          {
            headers: { "Metadata-Flavor": "Google" },
            redirect: "error",
            signal: AbortSignal.timeout(10_000),
          }
        );
        if (!response.ok) throw new Error("Metadata authentication failed");
        const answer: unknown = await response.json();
        if (
          !object(answer) ||
          typeof answer.access_token !== "string" ||
          !answer.access_token ||
          typeof answer.expires_in !== "number" ||
          answer.expires_in <= 0
        )
          throw new Error("Invalid metadata answer");
        token = answer.access_token;
        expiresAt = now() + Math.max(0, answer.expires_in - 60) * 1000;
      }
      const response = await fetcher(loggingEndpoint, {
        method: "POST",
        headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
        body: JSON.stringify(page),
        redirect: "error",
        signal: AbortSignal.timeout(120_000),
      });
      if (!response.ok) throw new Error("Logging query failed");
      return response.json();
    });
    source.coverage[0].fullNamespace = true;
  }
  const report = accountReading(options, source, environment.now?.());
  try {
    mkdirSync(options.evidence, { recursive: true, mode: 0o700 });
    for (const [file, value] of [
      ["reading.json", report],
      ["pages.json", source.pages],
      ["entries.json", source.entries],
    ] as const) {
      writeFileSync(join(options.evidence, file), `${JSON.stringify(value, null, 2)}\n`, {
        mode: 0o600,
        flag: "wx",
      });
    }
  } catch {
    stderr("Evidence files could not be created; use a new writable evidence directory\n");
    return 2;
  }
  stdout(`${JSON.stringify(report)}\n`);
  if (report.productionWeek === "UNKNOWN") return 2;
  return ["CHARGES_OBSERVED", "NON_SUCCESS_OBSERVED"].includes(report.observation.behavior) ? 1 : 0;
}

if (import.meta.main) {
  process.exitCode = await runCLI(process.argv.slice(2));
}

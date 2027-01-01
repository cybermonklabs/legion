import { randomUUID } from "node:crypto";
import {
  captureCommand,
  captureKeyedDispatchCreate,
  dispatchApiAnswer,
  dispatchCreateKey,
  getOk,
} from "./commands.ts";
import { isDispatchCreateReplayable } from "./dispatch-create-attempt.ts";
import { DispatchCreateRefused, decodeDispatchCreateOutcome } from "./dispatch-create-outcome.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { DispatchCreateCommittedUnattributed } from "./failure-delivery.ts";
import { proxySession, type ReportConfig } from "./failure-report.ts";
import { field, stringField } from "./json.ts";
import type { Ledger } from "./ledger.ts";
import { reportUnknownDispatchCreate } from "./report-unknown-create.ts";
import { appendRunReportOnce } from "./run-report-file.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

const metadata =
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token";
const publish =
  "https://us-central1-pubsub.googleapis.com/v1/projects/theorem-agent-infra/topics/owner-proxy-downtime:publish";
export type DowntimeAction = "start" | "stop";
type Marker = {
  action: DowntimeAction | "route";
  nonce: string;
  reportTo: string;
  session: string;
  createdAt: number;
  commentId: string;
  eventId: unknown;
};
type MarkerHistory = { ledger: Ledger; records: readonly ProxyEntry[] };
type MarkerState = "sending" | "receipt" | "committed" | "proven" | "refused";
interface MarkerWrite {
  action: Marker["action"];
  issue: string;
  owner: string;
  nonce: string;
  transition?: string;
  reportTo: string;
  key: string;
  at: string;
  state: MarkerState;
  receipt?: string;
  refusal?: string;
}

const noncePattern = /^[0-9a-f-]{36}$/;
const markerKey = (issue: string, owner: string, action: string, nonce: string) =>
  dispatchCreateKey("lifecycle-marker", issue, owner, action, nonce);
const issueKey = /^[A-Z][A-Z0-9]*-[1-9][0-9]*$/;
const dispatchOptions = () => ({
  timeoutMs: 10_000,
  env: { ...process.env, DISPATCH_TOKEN_BROKER: "1" },
});

function lifecycleIssue(): string {
  const issue = process.env.OWNER_PROXY_DOWNTIME_ISSUE?.replace(/^dispatch:\/\//, "");
  if (!issue || !issueKey.test(issue)) {
    throw new Error("OWNER_PROXY_DOWNTIME_ISSUE must name a Dispatch issue");
  }
  return issue;
}

function reportDestination(config: ReportConfig): string {
  if (config.report_to?.startsWith("file:")) return "-";
  const reportTo = config.report_to?.replace(/^dispatch:\/\//, "");
  if (reportTo !== undefined && !issueKey.test(reportTo)) {
    throw new Error("report_to must name a Dispatch issue or file");
  }
  return reportTo ?? "-";
}

function savedWrite(row: ProxyEntry): MarkerWrite | undefined {
  const saved = row.downtime_marker;
  if (row.type !== "report" || row.kind !== "proxy" || saved === undefined) return;
  const action = field(saved, "action");
  const state = field(saved, "state");
  const issue = stringField(saved, "issue");
  const owner = stringField(saved, "owner");
  const reportTo = stringField(saved, "reportTo");
  const nonce = stringField(saved, "nonce");
  const transition = field(saved, "transition");
  const key = stringField(saved, "key");
  const at = stringField(saved, "at");
  const receipt = stringField(saved, "receipt");
  const refusal = stringField(saved, "refusal");
  if (
    (action !== "start" && action !== "stop" && action !== "route") ||
    (state !== "sending" &&
      state !== "receipt" &&
      state !== "committed" &&
      state !== "proven" &&
      state !== "refused") ||
    !issueKey.test(issue) ||
    (reportTo !== "-" && !issueKey.test(reportTo)) ||
    !owner ||
    !noncePattern.test(nonce) ||
    (transition !== undefined &&
      (action === "route" || typeof transition !== "string" || !noncePattern.test(transition))) ||
    key !== markerKey(issue, owner, action, nonce) ||
    !Number.isFinite(Date.parse(at)) ||
    (state === "receipt" && !receipt) ||
    (state === "refused" && !refusal)
  ) {
    throw new Error("The ledger has an invalid lifecycle marker checkpoint");
  }
  return {
    action,
    state,
    issue,
    owner,
    reportTo,
    nonce,
    ...(transition !== undefined && { transition }),
    key,
    at,
    ...(receipt && { receipt }),
    ...(refusal && { refusal }),
  };
}

async function saveWrite(ledger: Ledger, write: MarkerWrite) {
  const session = proxySession();
  await ledger.append(
    newEntry({ type: "report", kind: "proxy", session, actor: session, downtime_marker: write })
  );
  return write;
}

function newWrite(
  issue: string,
  owner: string,
  action: Marker["action"],
  reportTo: string,
  nonce: string,
  transition?: string
): MarkerWrite {
  return {
    issue,
    owner,
    action,
    reportTo,
    nonce,
    ...(transition !== undefined && { transition }),
    key: markerKey(issue, owner, action, nonce),
    at: new Date(Date.now()).toISOString(),
    state: "sending",
  };
}

async function readDispatch(path: string) {
  return getOk(async (target) => {
    const result = await captureCommand(["dispatch", "api", "--path", target], dispatchOptions());
    return dispatchApiAnswer(result.code, result.stdout, result.stderr);
  }, path);
}

async function writeMarker(
  config: ReportConfig,
  { ledger, records }: MarkerHistory,
  sessionIds: ReadonlySet<string>,
  write: MarkerWrite,
  retry: boolean
) {
  if (write.state === "proven") return true;
  if (write.refusal) throw new DispatchCreateRefused(write.refusal);
  const session = proxySession();
  const writers = new Set(sessionIds);
  for (const row of records) {
    if (field(row.downtime_marker, "key") === write.key) writers.add(row.session);
  }
  const attemptedHere = records.some(
    (row) => field(row.downtime_marker, "key") === write.key && row.session === session
  );
  writers.add(session);
  const { issue, owner, action, nonce, reportTo, key } = write;
  const expired = retry && !isDispatchCreateReplayable(Date.parse(write.at));
  const path = `/api/v1/issues/${issue}/comments`;
  const body = `owner-proxy ${owner} ${action} ${nonce} ${reportTo}`;
  const verify = async () => {
    const target = action === "route" ? "route" : "lifecycle";
    const matches = (marker: Marker) =>
      marker.action === action &&
      marker.nonce === nonce &&
      marker.reportTo === reportTo &&
      (!write.receipt || marker.commentId === write.receipt);
    const proof = (await readLatestMarkers(issue, owner, writers, target, matches))[target];
    if (!proof) return false;
    if (write.state === "committed") {
      const rows = await readDispatch(path);
      if (!Array.isArray(rows)) throw new Error("Dispatch did not return an issue comment list");
      if (
        !proof.commentId ||
        typeof proof.eventId !== "number" ||
        rows.filter(
          (row) =>
            field(row, "id") === proof.commentId &&
            field(row, "body") === body &&
            field(row, "issue_key") === issue &&
            field(row, "edited_at") === null &&
            !field(row, "deleted_at") &&
            provenSession(field(row, "author"), writers) === proof.session
        ).length !== 1
      )
        return false;
    }
    await saveWrite(ledger, {
      ...write,
      state: "proven",
      ...(proof.commentId && { receipt: proof.commentId }),
    });
    return true;
  };
  const unproven = async () => {
    if (write.state === "committed") {
      const item = `dispatch://${issue}`;
      const failureType = "dispatch_committed_unattributed";
      const prior = records.find(
        (row) => row.failure_type === failureType && row.failure_key === key
      );
      const audit =
        prior ??
        (await ledger.append(
          newEntry({
            type: "report",
            kind: "proxy",
            session,
            actor: session,
            state: "committed_unattributed",
            failure_type: failureType,
            failure_key: key,
            failure_item: item,
            write_operation: "lifecycle_marker",
            downtime_marker: write,
          })
        ));
      await appendRunReportOnce({ ...audit, failure_key: key });
      if (action !== "stop")
        await reportUnknownDispatchCreate(config, { key, target: item, committed: true });
      throw new DispatchCreateCommittedUnattributed(
        `Dispatch did not show the proven ${action} marker`
      );
    }
    throw new Error(`Dispatch did not show the proven ${action} marker`);
  };
  if (retry && (await verify())) return true;
  if (write.state === "receipt" || write.state === "committed") return unproven();
  if (expired) return false;

  const result = await captureKeyedDispatchCreate(
    path,
    key,
    { body, mentions: [] },
    {
      ...dispatchOptions(),
      keyedOutcome: true,
      async beforeSpawn() {
        if (!isDispatchCreateReplayable(Date.parse(write.at)))
          throw new Error("The Dispatch lifecycle marker replay window has expired");
        if (!attemptedHere) await saveWrite(ledger, write);
      },
    }
  );
  const outcome = decodeDispatchCreateOutcome(result);
  if (outcome.status === "refused") {
    await saveWrite(ledger, { ...write, state: "refused", refusal: outcome.code });
    throw new DispatchCreateRefused(outcome.code);
  }
  if (outcome.status === "in_flight")
    throw new Error(`Dispatch is still writing the ${action} marker`);
  if (outcome.status === "uncertain") {
    throw new Error(`Dispatch lifecycle marker exited ${result.code}: ${outcome.detail}`);
  }
  const receipt =
    outcome.status === "created" || outcome.status === "replayed"
      ? stringField(outcome.receipt, "id")
      : "";
  write = await saveWrite(
    ledger,
    receipt ? { ...write, state: "receipt", receipt } : { ...write, state: "committed" }
  );
  return (await verify()) || unproven();
}

function provenSession(actor: unknown, sessions: ReadonlySet<string>): string | undefined {
  const session = stringField(actor, "id");
  if (
    field(actor, "kind") !== "session" ||
    !sessions.has(session) ||
    field(actor, "proven") !== true
  )
    return;
  const act = field(actor, "act");
  if (
    act &&
    (field(act, "session") !== session ||
      field(act, "session_proven") !== true ||
      (field(act, "token_id") !== undefined && field(act, "token_id") !== ""))
  )
    return;
  return session;
}

function readMarker(
  event: unknown,
  issue: string,
  owner: string,
  sessions: ReadonlySet<string>
): Marker | undefined {
  if (field(event, "type") !== "comment.created" || field(event, "issue_key") !== issue) return;
  const session = provenSession(field(event, "actor"), sessions);
  if (!session) return;
  const payload = field(event, "payload");
  const body = field(payload, "body");
  const prefix = `owner-proxy ${owner} `;
  if (typeof body !== "string" || !body.startsWith(prefix)) return;
  const match = /^(start|stop|route) ([0-9a-f-]{36}) (-|[A-Z][A-Z0-9]*-[1-9][0-9]*)$/.exec(
    body.slice(prefix.length)
  );
  if (!match) return;
  const [, action, nonce, reportTo] = match;
  if (
    action &&
    nonce &&
    reportTo &&
    (action === "start" || action === "stop" || action === "route")
  ) {
    const createdAt = field(event, "created_at");
    return {
      action,
      nonce,
      reportTo,
      session,
      commentId: stringField(payload, "id"),
      eventId: field(event, "id"),
      createdAt: typeof createdAt === "string" ? Date.parse(createdAt) : NaN,
    };
  }
}

async function readLatestMarkers(
  issue: string,
  owner: string,
  sessions: ReadonlySet<string>,
  target: "both" | "route" | "lifecycle" = "both",
  match: (marker: Marker) => boolean = () => true
) {
  let route: Marker | undefined;
  let lifecycle: Marker | undefined;
  let before: number | undefined;
  const limit = 50;
  for (;;) {
    const path = `/api/v1/issues/${issue}/events?order=desc&limit=${limit}${before === undefined ? "" : `&before=${before}`}`;
    const events = await readDispatch(path);
    if (!Array.isArray(events)) throw new Error("Dispatch did not return an issue event list");
    for (const event of events) {
      const marker = readMarker(event, issue, owner, sessions);
      if (!marker || !match(marker)) continue;
      if (marker.action === "route") route ??= marker;
      else lifecycle ??= marker;
      if ((lifecycle || target === "route") && (route || target === "lifecycle")) {
        return { route, lifecycle };
      }
    }
    if (events.length < limit) return { route, lifecycle };
    const next = field(events.at(-1), "seq");
    if (
      typeof next !== "number" ||
      !Number.isSafeInteger(next) ||
      next < 1 ||
      (before !== undefined && next >= before)
    ) {
      throw new Error("Dispatch issue event page did not advance");
    }
    before = next;
  }
}

export async function routeHeartbeat(
  config: ReportConfig,
  sessions: ReadonlySet<string>,
  history: MarkerHistory
) {
  const issue = lifecycleIssue();
  const owner = config.owner.github.toLowerCase();
  const reportTo = reportDestination(config);
  const { route, lifecycle } = await readLatestMarkers(issue, owner, sessions);
  const saved = history.records
    .map(savedWrite)
    .findLast(
      (write) => write?.issue === issue && write.owner === owner && write.action === "route"
    );
  if (
    saved &&
    saved.state !== "proven" &&
    (saved.reportTo === reportTo || saved.state !== "refused")
  ) {
    const superseded =
      saved.reportTo !== reportTo && !isDispatchCreateReplayable(Date.parse(saved.at));
    const verified = await writeMarker(config, history, sessions, saved, true).catch(
      (error: unknown) => {
        if (!superseded || error instanceof WakeDeadlineExceeded) throw error;
        console.error(String(error));
        return false;
      }
    );
    if (verified && saved.reportTo === reportTo) return lifecycle;
  } else if (route?.reportTo === reportTo) {
    return lifecycle;
  }
  await writeMarker(
    config,
    history,
    sessions,
    newWrite(issue, owner, "route", reportTo, randomUUID()),
    false
  );
  return lifecycle;
}

export async function proveDowntime(
  config: ReportConfig,
  action: DowntimeAction,
  nonce: string,
  sessions: ReadonlySet<string>,
  history: MarkerHistory,
  lifecycle?: Marker
) {
  const issue = lifecycleIssue();
  const owner = config.owner.github.toLowerCase();
  const saved = history.records
    .map(savedWrite)
    .findLast(
      (write) =>
        write?.issue === issue &&
        write.owner === owner &&
        write.action === action &&
        (write.transition ?? write.nonce) === nonce
    );
  if (saved && (await writeMarker(config, history, sessions, saved, true))) return saved.nonce;
  if (!saved) {
    const latest =
      lifecycle ?? (await readLatestMarkers(issue, owner, sessions, "lifecycle")).lifecycle;
    if (latest?.action === action && latest.nonce === nonce) return nonce;
  }
  const marker = newWrite(
    issue,
    owner,
    action,
    reportDestination(config),
    saved ? randomUUID() : nonce,
    saved ? nonce : undefined
  );
  await writeMarker(config, history, sessions, marker, false);
  return marker.nonce;
}

export async function provenLegacyStop(
  config: ReportConfig,
  stop: Pick<ProxyEntry, "session" | "at">,
  session: string
) {
  const issue = lifecycleIssue();
  const owner = config.owner.github.toLowerCase();
  const { lifecycle } = await readLatestMarkers(
    issue,
    owner,
    new Set([session, stop.session]),
    "lifecycle"
  );
  if (
    lifecycle?.action === "stop" &&
    lifecycle.session === stop.session &&
    lifecycle.createdAt >= Date.parse(stop.at)
  ) {
    return lifecycle.nonce;
  }
}

export async function publishDowntime(owner: string, nonce: string) {
  const identity = await fetch(metadata, {
    headers: { "Metadata-Flavor": "Google" },
    signal: AbortSignal.timeout(5_000),
    redirect: "error",
  });
  if (!identity.ok) throw new Error(`Workload identity returned HTTP ${identity.status}`);
  const token = field(await identity.json(), "access_token");
  if (typeof token !== "string" || !token) throw new Error("Workload identity returned no token");

  const response = await fetch(publish, {
    method: "POST",
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    body: JSON.stringify({
      messages: [
        {
          orderingKey: owner,
          data: Buffer.from(JSON.stringify({ owner, nonce })).toString("base64"),
        },
      ],
    }),
    signal: AbortSignal.timeout(5_000),
    redirect: "error",
  });
  if (!response.ok) throw new Error(`Downtime request publish returned HTTP ${response.status}`);
  const ids = field(await response.json(), "messageIds");
  if (!Array.isArray(ids) || ids.length !== 1 || typeof ids[0] !== "string" || !ids[0]) {
    throw new Error("Pub/Sub returned no downtime request receipt");
  }
}

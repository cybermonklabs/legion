import { captureCommand } from "./commands.ts";
import { PROJECT_KEY } from "./config.ts";
import { asObject, isStrings } from "./json.ts";
import { answerEventId, issueKey, namedOwnerActor, uuid } from "./learning-daily-store-identity.ts";
import { withinDailyCut } from "./learning-run-input.ts";
import { checkWakeDeadline, remainingWakeMs } from "./wake-deadline.ts";

const sourceTypes = ["comment.created", "ask.answered", "artifact.changes_requested"] as const;
type SourceType = (typeof sourceTypes)[number];
const isSourceType = (value: unknown): value is SourceType =>
  sourceTypes.some((type) => value === type);

const statement = `
SELECT toString(e.event_id) AS event_id, issued_at, type, project, issue_key, artifact_id,
       actor_kind, actor_id, JSONExtractString(payload, 'id') AS id,
       if(type = 'artifact.changes_requested', JSONExtractString(payload, 'reason'),
          JSONExtractString(payload, 'body')) AS body,
       substring(JSONExtractString(payload, if(type = 'ask.answered', 'question', 'ask_question')), 1, 600) AS question,
       JSONExtractString(payload, 'answer', 'text') AS answer,
       JSONExtract(payload, 'answer', 'selected', 'Array(String)') AS chose,
       if(type = 'artifact.changes_requested', JSONExtractString(payload, 'artifact_id'), '') AS review_artifact
FROM events.dispatch_events_public AS e
WHERE actor_kind = 'user' AND lower(actor_id) = {owner:String}
  AND type IN ('comment.created', 'ask.answered', 'artifact.changes_requested')
  AND (issued_at >= {from:DateTime64(3, 'UTC')} OR {after:UInt64} > 0)
  AND issued_at <= {to:DateTime64(3, 'UTC')}
  AND e.event_id > {after:UInt64} AND e.event_id <= {head:UInt64}
ORDER BY issued_at, e.event_id`;

interface StoreWindow {
  owner: string;
  from: Date;
  to: Date;
}
export interface StoreCapture extends StoreWindow {
  after: number;
  head: number;
}

interface StoreIdentity {
  at: number;
  type: SourceType;
  project: string;
  issue: string;
  artifact: string;
  source: string;
  reviewArtifact: string;
}

export type NativeSourceEvent = Record<string, unknown> & { id: number; created_at: string };

function clickHouseTime(date: Date): string {
  return date.toISOString().replace("T", " ").slice(0, -1);
}

function utcMillis(value: unknown): number {
  if (typeof value !== "string") return NaN;
  const parts = /^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}:\d{2})(?:\.(\d{3}))?Z?$/.exec(value);
  if (!parts) return NaN;
  const iso = `${parts[1]}T${parts[2]}.${parts[3] ?? "000"}Z`;
  const at = Date.parse(iso);
  return Number.isFinite(at) && new Date(at).toISOString() === iso ? at : NaN;
}

export async function readDailySourceStore(
  { owner, from, to, after, head }: StoreCapture,
  capture = captureCommand
): Promise<ReadonlyMap<number, StoreIdentity>> {
  if (
    !(+from < +to) ||
    !Number.isSafeInteger(after) ||
    after < 0 ||
    !Number.isSafeInteger(head) ||
    head < after
  )
    throw new Error("Invalid daily source store capture bounds");
  checkWakeDeadline();
  const result = await capture(
    [
      "tq",
      "sql",
      "--format",
      "JSONEachRow",
      "--param",
      `owner=${owner}`,
      "--param",
      `from=${clickHouseTime(from)}`,
      "--param",
      `to=${clickHouseTime(to)}`,
      "--param",
      `after=${after}`,
      "--param",
      `head=${head}`,
      "-",
    ],
    { stdin: statement, timeoutMs: Math.min(30_000, remainingWakeMs()) }
  );
  if (result.timedOut) throw new Error("The daily source store query timed out");
  if (result.code !== 0)
    throw new Error(`The daily source store query failed (exit ${result.code})`);
  checkWakeDeadline();

  const rows = new Map<number, StoreIdentity>();
  const rawRows = new Map<number, string>();
  let previousAt = -Infinity;
  let previousId = 0;
  for (const line of result.stdout.trim().split("\n")) {
    if (!line) continue;
    let row: Record<string, unknown> | null;
    try {
      row = asObject(JSON.parse(line));
    } catch {
      throw new Error("The daily source store returned invalid JSON");
    }
    const {
      event_id,
      issued_at,
      type,
      project,
      issue_key,
      artifact_id,
      actor_kind,
      actor_id,
      id,
      body,
      question,
      answer,
      chose,
      review_artifact,
    } = row ?? {};
    const event = answerEventId(event_id);
    const at = utcMillis(issued_at);
    if (
      event === undefined ||
      event <= after ||
      event > head ||
      !Number.isFinite(at) ||
      (after === 0 && at < +from) ||
      at > +to ||
      !isSourceType(type) ||
      typeof project !== "string" ||
      !PROJECT_KEY.test(project) ||
      typeof issue_key !== "string" ||
      (issue_key && !issueKey.test(issue_key)) ||
      typeof artifact_id !== "string" ||
      (artifact_id && !uuid.test(artifact_id)) ||
      !namedOwnerActor({ kind: actor_kind, id: actor_id }, owner) ||
      typeof id !== "string" ||
      (type === "artifact.changes_requested" ? id !== "" : !uuid.test(id)) ||
      typeof body !== "string" ||
      typeof question !== "string" ||
      typeof answer !== "string" ||
      !isStrings(chose) ||
      typeof review_artifact !== "string" ||
      (type === "artifact.changes_requested" ? !uuid.test(review_artifact) : review_artifact !== "")
    )
      throw new Error(
        "The daily source store returned a row outside the capture or with invalid fields"
      );
    if (at < previousAt || (at === previousAt && event < previousId))
      throw new Error("The daily source store returned rows out of order");
    previousAt = at;
    previousId = event;
    if (rawRows.has(event) && rawRows.get(event) !== line)
      throw new Error(`The daily source store returned conflicting rows for event ${event}`);
    rawRows.set(event, line);
    rows.set(event, {
      at,
      type,
      project,
      issue: issue_key,
      artifact: artifact_id,
      source: id,
      reviewArtifact: review_artifact,
    });
  }
  return rows;
}

function ownerSourceEvents(
  events: readonly NativeSourceEvent[],
  { owner, from, to, after = 0 }: StoreWindow & { after?: number }
) {
  return events.filter((event) => {
    const at = Date.parse(event.created_at);
    return (
      isSourceType(event.type) &&
      (after !== 0 || at >= +from) &&
      at <= +to &&
      namedOwnerActor(event.actor, owner)
    );
  });
}

export function assertDailySourceCoverage(
  rows: ReadonlyMap<number, StoreIdentity>,
  events: readonly NativeSourceEvent[],
  window: StoreWindow & { after?: number },
  explainMissing?: (event: NativeSourceEvent) => boolean
): void {
  const matching = new Set<number>();
  for (const event of ownerSourceEvents(events, window)) {
    const row = rows.get(event.id);
    if (!row && (!withinDailyCut(event.created_at, window.to) || explainMissing?.(event))) continue;
    const at = Date.parse(event.created_at);
    const payload = asObject(event.payload);
    if (
      !row ||
      row.at !== at ||
      row.type !== event.type ||
      row.project !== event.project ||
      row.issue !== (event.issue_key ?? "") ||
      row.artifact !== (event.artifact_id ?? "") ||
      row.source !== (payload?.id ?? "") ||
      row.reviewArtifact !==
        (event.type === "artifact.changes_requested" ? payload?.artifact_id : "")
    )
      throw new Error(`The daily source store did not match native Dispatch event ${event.id}`);
    matching.add(event.id);
  }
  for (const id of rows.keys()) {
    if (!matching.has(id))
      throw new Error(`Native Dispatch did not match daily source store event ${id}`);
  }
}

export function dailySourceThrough(
  events: readonly NativeSourceEvent[],
  to: Date,
  head: number,
  cursor: number | undefined
): number | undefined {
  let firstDeferred = head + 1;
  for (const event of events) {
    if (!withinDailyCut(event.created_at, to)) firstDeferred = Math.min(firstDeferred, event.id);
  }
  if (firstDeferred > head) return head;
  let through = cursor;
  for (const { id } of events) {
    if (id < firstDeferred && id > (through ?? 0)) through = id;
  }
  return through;
}

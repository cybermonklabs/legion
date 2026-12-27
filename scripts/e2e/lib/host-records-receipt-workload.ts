import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Host } from "./host-records-host";
import type { Model } from "./host-records-model";
import type { ReceiptObserver, Relay } from "./host-records-relay-wire";
import {
  eligible,
  type Json,
  jsonlFile,
  Refusal,
  rowText,
  until,
  writeJsonlFile,
} from "./host-records-runtime";

export const RECEIPT_LIMIT_MS = 2_000;
const COUNTED_MIN = 100;
const CONTROL_COUNTED_MIN = 10;
const QUIET_REPEATS_MAX = 15;
const MINUTE_MS = 60_000;
const WINDOW_MS = 10 * MINUTE_MS;
const PUBLISH_MS = 30_000;
const SETTLE_MS = 30 * MINUTE_MS;
const EVENTS_PER_ISSUE = 1_000_000;
const PROJECT = "REPLY";
const REPOSITORY = "acme/widgets";
const FILLER = "receipt-replay-";
const QUIET_BASIS =
  "The archived stream copy keeps no quiet flag. For 2026-12-23T23:02Z to 23:12Z, Dispatch's event log (events.dispatch_events_public) holds quiet: true for all 6,018 check.state_changed events of the window, and none of its other 157 Dispatch events is quiet by Dispatch's rule.";

type Route = "single" | "issue-old" | "issue-project";
type Copy = {
  offsetMs: number;
  sizeBytes: number;
  source: string;
  kind: string;
  event: number;
  route: Route;
};
export type ReceiptWorkload = { source: Json; copies: readonly Copy[] };
export type ReceiptPart = { origin: "window" | "quiet"; fromMs: number; toMs: number };
type Target = { session: string; issue: string; number: number };
export type ReplayEvent = {
  id: string;
  number: number;
  at: number;
  kind: string;
  origin: ReceiptPart["origin"];
  copies: number;
};
export type ReplayMessage = { offsetMs: number; event: ReplayEvent; subject: string; data: string };
type Envelope = (
  target: Target,
  event: ReplayEvent,
  route: Route,
  text: string,
  quiet: boolean
) => Json;
type Payload = (target: Target, event: ReplayEvent, text: string, quiet: boolean) => Json;

const iso = (event: ReplayEvent): string => new Date(event.at).toISOString();
const uuidOf = (event: ReplayEvent): string =>
  `00000000-0000-4000-8000-${String(event.number).padStart(12, "0")}`;
const shaOf = (event: ReplayEvent): string => event.number.toString(16).padStart(40, "0");
const group = (checks: string[] = []): Json => ({ count: checks.length, checks });
const PERSON = { kind: "user", id: "host-records-driver" };

function dispatch(type: string, actor: Json, payload: Payload): Envelope {
  return (target, event, route, text, quiet) => ({
    event_id: event.id,
    source: "dispatch",
    source_event_id: String(event.number),
    topic: `notifications.dispatch.issue.${route === "issue-project" ? `${PROJECT}.` : ""}${target.issue}.${type}`,
    dedupe_key: event.id,
    issued_at: event.at,
    payload_summary: `${target.issue} ${type.replace(".", " ")}`,
    payload: JSON.stringify({
      id: event.number,
      issue_key: target.issue,
      artifact_id: null,
      project: PROJECT,
      seq: event.number,
      type,
      actor,
      notify: actor.kind === "user" && !quiet,
      created_at: iso(event),
      payload: payload(target, event, text, quiet),
      quiet,
    }),
    trace_id: event.id,
  });
}
function github(kind: string, summary: string, payload: Payload): Envelope {
  return (target, event, _route, text, quiet) => ({
    event_id: event.id,
    source: "github",
    source_event_id: event.id,
    topic: `notifications.github.${REPOSITORY.replace("/", ".")}.pr.${target.number}.${kind}`,
    dedupe_key:
      kind === "checks"
        ? `github.checks.${REPOSITORY}.pr.${target.number}.${shaOf(event)}.g${event.number}`
        : `github.${event.id}`,
    issued_at: event.at,
    payload_summary: `${summary} ${REPOSITORY}#${target.number}`,
    payload: JSON.stringify({
      kind,
      repo: REPOSITORY,
      number: String(target.number),
      ...payload(target, event, text, quiet),
    }),
    trace_id: event.id,
  });
}
const sessionMessage: Envelope = (target, event, _route, text) => {
  const words = `Receipt replay message ${event.number}`;
  return {
    event_id: event.id,
    source: "agent",
    source_session: "host-records-driver",
    source_event_id: event.id,
    topic: `notifications.agent.${target.session}`,
    dedupe_key: `agent.${target.session}.${event.id}`,
    issued_at: event.at,
    payload_summary: words,
    payload: `${words}. ${text}`,
    trace_id: event.id,
  };
};

const KINDS: Readonly<Record<string, { readonly quiet: boolean; readonly envelope: Envelope }>> = {
  "dispatch:check.state_changed": {
    quiet: true,
    envelope: dispatch(
      "check.state_changed",
      { kind: "system", id: "dispatch-check-states" },
      (target, event, text, quiet) => ({
        issue: target.issue,
        check_artifact_id: uuidOf(event),
        repo: REPOSITORY,
        head: shaOf(event),
        pull_requests: [target.number],
        checks: ["receipt", text],
        check: "receipt",
        check_version: 1,
        state: "no",
        reason: "no_result",
        roles: [],
        results: [],
        ci_case: "absent",
        serial: event.number,
        ...(quiet ? { quiet } : {}),
      })
    ),
  },
  "dispatch:issue.pull_request_attribution_changed": {
    quiet: false,
    envelope: dispatch(
      "issue.pull_request_attribution_changed",
      { kind: "system", id: "delivery-attribution" },
      (target, _event, text) => ({
        repo: REPOSITORY,
        number: target.number,
        url: `https://github.com/${REPOSITORY}/pull/${target.number}`,
        from: null,
        to: target.issue,
        source: "branch",
        reason: `branch ${text}`,
      })
    ),
  },
  "dispatch:issue.updated": {
    quiet: false,
    envelope: dispatch("issue.updated", PERSON, (target, event, text) => ({
      key: target.issue,
      project: PROJECT,
      number: target.number,
      title: "Receipt replay",
      status: "todo",
      labels: [],
      priority: null,
      rank: "U",
      route: null,
      ancestors: [],
      external_links: [{ url: `https://example.com/${text}` }],
      updated_at: iso(event),
      changed: ["external_links"],
    })),
  },
  "dispatch:comment.created": {
    quiet: false,
    envelope: dispatch("comment.created", PERSON, (target, event, text) => ({
      id: uuidOf(event),
      issue_key: target.issue,
      artifact_id: null,
      artifact_name: "",
      author: PERSON,
      body: text,
      anchor: null,
      reply_to: null,
      ask_id: null,
      turn: null,
      resolved: false,
      suggestion: null,
      mentions: [],
      deliveries: [],
      created_at: iso(event),
    })),
  },
  "github:pr.checks": {
    quiet: false,
    envelope: github("checks", "checks settled on", (_target, event, text) => ({
      sha: shaOf(event),
      check_runs: [],
      generation: event.number,
      snapshot: shaOf(event),
      failed: group(),
      running: group(),
      passed: group([text]),
      queued: group(),
      cancelled: group(),
      skipped: group(),
      failing_checks: [],
    })),
  },
  "github:pr.comment": {
    quiet: false,
    envelope: github("comment", "comment on", (target, event, text) => ({
      action: "created",
      title: "Receipt replay",
      parent_kind: "pr",
      author: "host-records-driver",
      url: `https://github.com/${REPOSITORY}/pull/${target.number}#issuecomment-${event.number}`,
      body: text,
    })),
  },
  "github:pr.review": {
    quiet: false,
    envelope: github("review", "review commented on", (target, event, text) => ({
      action: "submitted",
      title: "Receipt replay",
      parent_kind: "pr",
      author: "host-records-driver",
      url: `https://github.com/${REPOSITORY}/pull/${target.number}#pullrequestreview-${event.number}`,
      state: "commented",
      review_id: String(event.number),
      submitted_at: iso(event),
      commit_id: shaOf(event),
      head_sha: shaOf(event),
      body: text,
    })),
  },
  "agent:message": { quiet: false, envelope: sessionMessage },
};
const shows = (event: ReplayEvent): boolean => !KINDS[event.kind]!.quiet;

function need(held: unknown, what: string): asserts held {
  if (!held) throw new Refusal(`HOST_RECORDS_WORKLOAD_FILE has no valid ${what}`);
}
const positive = (value: unknown): value is number =>
  Number.isSafeInteger(value) && (value as number) > 0;
const said = (value: unknown): value is string => typeof value === "string" && value !== "";
const dated = (value: unknown): value is string =>
  said(value) && Number.isFinite(Date.parse(value));

/** Reads the measured window, and refuses one that does not say how it was read. */
export function readReceiptWorkload(): ReceiptWorkload {
  const file = process.env.HOST_RECORDS_WORKLOAD_FILE;
  if (!file)
    throw new Refusal(
      "HOST_RECORDS_WORKLOAD_FILE must name the measured ten-minute replay: source and events[{offsetMs, sizeBytes, source, kind, event, route}]"
    );
  let workload: Json;
  try {
    workload = JSON.parse(readFileSync(file, "utf8")) as Json;
  } catch (error) {
    throw new Refusal(`HOST_RECORDS_WORKLOAD_FILE cannot be read: ${String(error)}`);
  }
  const source = workload?.source as Json | undefined;
  need(
    source && said(source.query) && said(source.document) && said(source.pairing),
    "source.query, source.document and source.pairing"
  );
  need(
    Array.isArray(source.limits) && source.limits.length > 0 && source.limits.every(said),
    "source.limits"
  );
  need(
    Array.isArray(source.window) &&
      source.window.length === 2 &&
      source.window.every(dated) &&
      Date.parse(source.window[1]) - Date.parse(source.window[0]) === WINDOW_MS,
    "ten-minute source.window"
  );

  need(
    Array.isArray(workload.events) &&
      workload.events.length > 0 &&
      workload.events.every(
        (copy: Json) =>
          Number.isFinite(copy?.offsetMs) &&
          copy.offsetMs >= 0 &&
          copy.offsetMs < WINDOW_MS &&
          positive(copy.sizeBytes) &&
          said(copy.source) &&
          said(copy.kind) &&
          Number.isSafeInteger(copy.event)
      ),
    "events[{offsetMs, sizeBytes, source, kind, event, route}] within the window"
  );
  const copies = (workload.events as Copy[]).toSorted(
    (left, right) => left.offsetMs - right.offsetMs
  );
  const byMinute = Array<number>(WINDOW_MS / MINUTE_MS).fill(0);
  const byEvent = new Map<number, Copy[]>();
  for (const copy of copies) {
    if (KINDS[`${copy.source}:${copy.kind}`] === undefined)
      throw new Refusal(`The receipt replay makes no ${copy.source}:${copy.kind} messages`);
    byMinute[Math.floor(copy.offsetMs / MINUTE_MS)]! += 1;
    const same = byEvent.get(copy.event);
    if (same === undefined) byEvent.set(copy.event, [copy]);
    else same.push(copy);
  }
  need(
    source.count === copies.length &&
      JSON.stringify(source.countsByMinute) === JSON.stringify(byMinute),
    "source.count and source.countsByMinute for its events"
  );
  for (const same of byEvent.values()) {
    const routes = same
      .map(({ route }) => route)
      .sort()
      .join();
    need(
      routes === (same[0]!.source === "dispatch" ? "issue-old,issue-project" : "single") &&
        same.every(({ source: from, kind }) => from === same[0]!.source && kind === same[0]!.kind),
      `pair of issue subjects for event ${same[0]!.event}`
    );
  }
  need(
    Number.isSafeInteger(source.peakMinuteIndex) && byMinute[source.peakMinuteIndex] !== undefined,
    "source.peakMinuteIndex"
  );
  const quiet = source.quietWindowMs;
  need(
    Array.isArray(quiet) &&
      quiet.length === 2 &&
      quiet[0] >= 0 &&
      quiet[0] < quiet[1] &&
      quiet[1] <= WINDOW_MS,
    "source.quietWindowMs"
  );
  return { source, copies };
}

/** Makes the messages of a replay. Both copies of one issue event carry one event id, and no other two messages do. */
export class ReceiptReplay {
  readonly events = new Map<string, ReplayEvent>();
  readonly target: Target;
  constructor(
    readonly workload: ReceiptWorkload,
    session: string,
    issue: string
  ) {
    this.target = { session, issue, number: Number(issue.split("-")[1]) };
  }
  get topics(): string[] {
    const { issue, number } = this.target;
    return [
      `notifications.dispatch.issue.${issue}.>`,
      `notifications.dispatch.issue.${PROJECT}.${issue}.>`,
      `notifications.github.${REPOSITORY.replace("/", ".")}.pr.${number}.>`,
    ];
  }
  /** Yields one part of the window in time order. `epoch` is the time its first millisecond plays. */
  *messages(part: ReceiptPart, epoch: number): Generator<ReplayMessage, void> {
    const starts = new Map<number, number>();
    const copies = this.workload.copies.filter(({ event, offsetMs }) => {
      if (!starts.has(event)) starts.set(event, offsetMs);
      return starts.get(event)! >= part.fromMs && starts.get(event)! < part.toMs;
    });
    const made = new Map<number, ReplayEvent>();
    for (const copy of copies) {
      const offsetMs = copy.offsetMs - part.fromMs;
      let event = made.get(copy.event);
      if (event === undefined) {
        event = this.event(
          `${copy.source}:${copy.kind}`,
          part.origin,
          copy.route === "single" ? 1 : 2,
          epoch + offsetMs
        );
        made.set(copy.event, event);
      }
      yield this.message(event, offsetMs, copy.route, copy.sizeBytes);
    }
  }
  private event(
    kind: string,
    origin: ReplayEvent["origin"],
    copies: number,
    at: number
  ): ReplayEvent {
    assert(
      this.events.size < EVENTS_PER_ISSUE,
      "The replay needs more event numbers than its issue has"
    );
    const number = this.target.number * EVENTS_PER_ISSUE + this.events.size;
    const event = {
      id: kind.startsWith("dispatch:") ? `dispatch-${number}` : randomUUID(),
      number,
      at: Math.floor(at),
      kind,
      origin,
      copies,
    };
    this.events.set(event.id, event);
    return event;
  }
  private message(
    event: ReplayEvent,
    offsetMs: number,
    route: Route,
    sizeBytes: number
  ): ReplayMessage {
    const { envelope, quiet } = KINDS[event.kind]!;
    const bare = envelope(this.target, event, route, "", quiet);
    const missing = sizeBytes - Buffer.byteLength(JSON.stringify(bare));
    const whole =
      missing > 0
        ? envelope(
            this.target,
            event,
            route,
            FILLER.repeat(Math.ceil(missing / FILLER.length)).slice(0, missing),
            quiet
          )
        : bare;
    return { offsetMs, event, subject: whole.topic, data: JSON.stringify(whole) };
  }
}

export type ReceiptRow = {
  eventId: string;
  subject: string;
  sequence: number;
  storedAt: number;
  hostAt: number;
  answerAt?: number;
};
export type ReceiptTurn = { at: number; running: boolean };

class Arrivals implements ReceiptObserver {
  readonly rows: ReceiptRow[] = [];
  readonly turns: ReceiptTurn[] = [];
  failure?: Error;
  unanswered = 0;
  redelivered = 0;
  unplanned = 0;
  private readonly bySequence = new Map<number, ReceiptRow>();
  private readonly byReply = new Map<string, ReceiptRow>();
  constructor(
    readonly session: string,
    readonly events: ReadonlyMap<string, ReplayEvent>
  ) {}
  delivery(frame: Json): void {
    if (frame.session !== this.session) return;
    const eventId = /^\{"event_id":"([^"]+)"/.exec(frame.data)?.[1];
    if (eventId === undefined || !this.events.has(eventId)) {
      this.unplanned += 1;
      return;
    }
    const header = (name: string): string => [frame.headers[name]].flat()[0];
    const sequence = Number(header("Envoy-Stream-Seq")),
      storedAt = Date.parse(header("Envoy-Stored-At"));
    if (!frame.reply || !Number.isSafeInteger(sequence) || !Number.isFinite(storedAt)) {
      this.failure ??= new Error(
        "A relay frame of the replay names no sequence, storage time or reply subject"
      );
      return;
    }
    let row = this.bySequence.get(sequence);
    if (row === undefined) {
      row = { eventId, subject: header("Envoy-Subject"), sequence, storedAt, hostAt: frame.at };
      this.bySequence.set(sequence, row);
      this.rows.push(row);
      this.unanswered += 1;
    } else this.redelivered += 1;
    this.byReply.set(frame.reply, row);
  }
  reply(answer: Json): void {
    const row = this.byReply.get(answer.subject);
    if (row === undefined) return;
    if (answer.data === "nak")
      this.failure ??= new Error("The host gave a message back during the replay");
    if (answer.data !== "done") return;
    this.byReply.delete(answer.subject);
    if (row.answerAt !== undefined) return;
    row.answerAt = answer.at;
    this.unanswered -= 1;
  }
  turn(row: Json): void {
    if (row.session === this.session && row.frame.kind === "turn")
      this.turns.push({ at: row.at, running: row.frame.running === true });
  }
  inStreamOrder(): ReceiptRow[] {
    return this.rows.toSorted((left, right) => left.sequence - right.sequence);
  }
}

/**
 * Judges rows in stream order. A message counts when the agent was free and no earlier message waited as the stream
 * stored it. `currentAt` is the first time from `after` on at which every message stored so far had its receipt.
 */
export function classifyReceipts(
  rows: readonly ReceiptRow[],
  turns: readonly ReceiptTurn[],
  receiptOf: (row: ReceiptRow) => number | undefined,
  after: number
) {
  const samples: (ReceiptRow & {
    receiptAt: number | undefined;
    busy: boolean;
    waited: boolean;
  })[] = [];
  const counted: { storedAt: number; hostAt: number; receiptAt: number }[] = [];
  let turn = 0,
    busy = false,
    earlier = 0;
  let currentAt: number | undefined;
  for (const row of rows) {
    for (; turn < turns.length && turns[turn]!.at <= row.storedAt; turn += 1)
      busy = turns[turn]!.running;
    const receiptAt = receiptOf(row);
    const waited = earlier > row.storedAt;
    if (!waited && row.storedAt > after) currentAt ??= Math.max(after, earlier);
    if (!waited && !busy && receiptAt !== undefined)
      counted.push({ storedAt: row.storedAt, hostAt: row.hostAt, receiptAt });
    samples.push({ ...row, receiptAt, busy, waited });
    earlier = Math.max(earlier, receiptAt ?? Infinity);
  }
  if (earlier < Infinity) currentAt ??= Math.max(after, earlier);
  return { samples, counted, currentAt };
}
function p99(values: readonly number[]): number {
  return values.toSorted((left, right) => left - right)[Math.ceil(values.length * 0.99) - 1]!;
}

type Spread = { count: number; medianMs: number; p99Ms: number; longestMs: number };
function spread(values: readonly number[]): Spread | undefined {
  if (values.length === 0) return undefined;
  const sorted = values.toSorted((left, right) => left - right);
  return {
    count: sorted.length,
    medianMs: sorted[Math.ceil(sorted.length / 2) - 1]!,
    p99Ms: p99(sorted),
    longestMs: sorted.at(-1)!,
  };
}
/** The time in which a crash can bring a message a second time: from its hand-over, and from its line, until the line is saved. */
export function repeatTimes(
  saved: {
    readonly handed: ReadonlyMap<string, number>;
    readonly lines: ReadonlyMap<string, number>;
    readonly confirmed: ReadonlyMap<string, number>;
  },
  turns: readonly ReceiptTurn[]
) {
  const running = (at: number): boolean =>
    turns.findLast((turn) => turn.at <= at)?.running === true;
  const free: number[] = [],
    busy: number[] = [],
    line: number[] = [];
  for (const [id, savedAt] of saved.confirmed) {
    const handedAt = saved.handed.get(id),
      lineAt = saved.lines.get(id);
    if (handedAt !== undefined) (running(handedAt) ? busy : free).push(savedAt - handedAt);
    if (lineAt !== undefined) line.push(savedAt - lineAt);
  }
  return { handOverToSaved: { free: spread(free), busy: spread(busy) }, lineToSaved: spread(line) };
}

/** The event ids that the header lines of a shown card name. */
export function cardEvents(content: string): Set<string> {
  return new Set(
    [...content.matchAll(/^[ \t]*id: "?([\w-]+)"?[ \t]*$/gm)].map((match) => match[1]!)
  );
}

async function readSaved(host: Host, events: ReadonlyMap<string, ReplayEvent>) {
  const records = new Map<string, string>();
  const completions = new Map<string, number>(),
    cards = new Map<string, number>(),
    receipts = new Map<string, number>();
  const handed = new Map<string, number>(),
    lines = new Map<string, number>(),
    confirmed = new Map<string, number>();
  const first = (times: Map<string, number>, id: string | undefined, at: number): void => {
    if (id !== undefined && events.has(id) && !times.has(id)) times.set(id, at);
  };
  const tally = (counts: Map<string, number>, id: string): void => {
    counts.set(id, (counts.get(id) ?? 0) + 1);
  };
  const read = async (
    name: string,
    save: (file: string) => Promise<void>,
    visit: (row: Json) => void
  ): Promise<void> => {
    const file = join(host.dir, `receipt-${name}.partial.jsonl`);
    try {
      await save(file);
      for await (const row of jsonlFile(file)) visit(row);
    } finally {
      rmSync(file, { force: true });
    }
  };
  await read(
    "records",
    (file) => host.saveStored("records", file),
    (row) => {
      const id = row.kind === "completion" ? (row.payload.identity.eventId as string) : undefined;
      if (id === undefined || !events.has(id)) return;
      records.set(row.id, id);
      tally(completions, id);
    }
  );
  await read(
    "events",
    (file) => host.saveFile("events", file),
    (event) => {
      if (event.operation === "hand-over") first(handed, event.identity?.eventId, event.at);
      if (event.operation === "after-confirmRow")
        first(confirmed, event.identity?.eventId, event.at);
      if (event.operation !== "after-append") return;
      for (const record of event.recordIds ?? []) {
        const id = records.get(record);
        if (id !== undefined) receipts.set(id, event.at);
      }
    }
  );
  await read(
    "transcript",
    (file) => host.saveStored("transcript", file),
    (row) => {
      if (eligible(row, host.id))
        for (const id of cardEvents(rowText(row)))
          if (events.has(id)) {
            tally(cards, id);
            first(lines, id, Date.parse(row.timestamp));
          }
    }
  );
  return { completions, cards, receipts, handed, lines, confirmed };
}

/**
 * Replays the measured window against a started host, and gives the p99 from storage to durable receipt. It throws when
 * the host lost, repeated or never caught up with the load. The caller compares the p99 with the limit.
 */
export async function measureReceipts(
  scenarios: { readonly model: Model; readonly relay: Relay },
  host: Host,
  workload: ReceiptWorkload,
  run: { readonly quietOnly?: boolean },
  follow: (topic: string) => Promise<void>
): Promise<number> {
  const { model, relay } = scenarios;
  const { source } = workload;
  const quietOnly = run.quietOnly === true;
  const countedMin = quietOnly ? CONTROL_COUNTED_MIN : COUNTED_MIN;
  host.receiptEvidence = true;
  const replay = new ReceiptReplay(
    workload,
    host.id,
    await relay.ensureIssue(PROJECT, "Receipt replay")
  );
  for (const topic of replay.topics) await follow(topic);

  const arrivals = new Arrivals(host.id, replay.events);
  const stream = relay.connection.jetstream();
  const detailed = model.summarize(),
    stopObserve = relay.observeReceipts(arrivals),
    stopWatch = relay.watchTurns(host.id);
  const started = Date.now();
  const peakFrom = started + source.peakMinuteIndex * MINUTE_MS,
    peakEnd = peakFrom + MINUTE_MS;
  let published = 0,
    publishing = 0,
    maxLaunchLagMs = 0,
    maxPublishMs = 0,
    played = 0,
    quietRepeats = 0;
  let failure: unknown;
  const check = (): void => {
    const problem = failure ?? arrivals.failure ?? relay.failure;
    if (problem !== undefined) throw problem;
  };
  const play = async (part: ReceiptPart): Promise<void> => {
    const epoch = started + played;
    const messages = replay.messages(part, epoch);
    let next = messages.next();
    while (!next.done) {
      await Bun.sleep(Math.max(0, Math.ceil(epoch + next.value.offsetMs - Date.now())));
      check();
      const now = Date.now();
      while (!next.done && epoch + next.value.offsetMs <= now) {
        const { offsetMs, subject, data } = next.value;
        const launchedAt = Date.now();
        maxLaunchLagMs = Math.max(maxLaunchLagMs, launchedAt - epoch - offsetMs);
        published += 1;
        publishing += 1;
        void stream.publish(subject, data, { timeout: PUBLISH_MS }).then(
          () => {
            publishing -= 1;
            maxPublishMs = Math.max(maxPublishMs, Date.now() - launchedAt);
          },
          (error: unknown) => {
            publishing -= 1;
            failure ??= error;
          }
        );
        next = messages.next();
      }
    }
    played += part.toMs - part.fromMs;
    await Bun.sleep(Math.max(0, started + played - Date.now()));
    check();
  };
  try {
    if (!quietOnly) await play({ origin: "window", fromMs: 0, toMs: WINDOW_MS });
    const judged = () =>
      classifyReceipts(
        arrivals.inStreamOrder(),
        arrivals.turns,
        (row) => row.answerAt,
        quietOnly ? started : peakEnd
      );
    for (
      let seen = judged();
      seen.counted.length < countedMin || seen.currentAt === undefined;
      seen = judged()
    ) {
      if (quietRepeats === QUIET_REPEATS_MAX)
        throw new Error(
          `After ${quietRepeats} repeats of the quiet window, ${seen.counted.length} messages count (at least ${countedMin} must), and the host ${seen.currentAt === undefined ? "never became current again after the peak minute" : "is current"}`
        );
      await play({
        origin: "quiet",
        fromMs: source.quietWindowMs[0],
        toMs: source.quietWindowMs[1],
      });
      quietRepeats += 1;
    }
    await until(
      "each replayed message to reach the host and settle",
      () => {
        check();
        return publishing === 0 && arrivals.rows.length === published && arrivals.unanswered === 0
          ? true
          : undefined;
      },
      SETTLE_MS,
      () => ({
        published,
        publishing,
        arrived: arrivals.rows.length,
        unanswered: arrivals.unanswered,
      })
    );
  } finally {
    stopWatch();
    stopObserve();
    detailed();
    await writeJsonlFile(join(host.dir, "receipt-arrivals.jsonl"), arrivals.rows);
    await writeJsonlFile(join(host.dir, "receipt-turns.jsonl"), arrivals.turns);
  }

  const { completions, cards, receipts, ...repeat } = await readSaved(host, replay.events);
  const receiptOf = (row: ReceiptRow): number | undefined => {
    const saved = receipts.get(row.eventId);
    return saved === undefined || saved >= row.storedAt ? saved : row.answerAt;
  };
  const { samples, counted, currentAt } = classifyReceipts(
    arrivals.inStreamOrder(),
    arrivals.turns,
    receiptOf,
    quietOnly ? started : peakEnd
  );
  await writeJsonlFile(join(host.dir, "receipt-samples.jsonl"), samples);

  const events = [...replay.events.values()];
  const unrecorded = events.filter(({ id }) => completions.get(id) !== 1 || !receipts.has(id));
  const misshown = events.filter((event) => (cards.get(event.id) ?? 0) !== (shows(event) ? 1 : 0));
  const made = (origin: ReplayEvent["origin"]): Json => {
    const own = events.filter((event) => event.origin === origin);
    return {
      events: own.length,
      copies: own.reduce((sum, { copies }) => sum + copies, 0),
      shown: own.filter(shows).length,
    };
  };
  const storedByMinute = Array<number>(Math.ceil(played / MINUTE_MS)).fill(0);
  let storedLater = 0;
  let peakMinuteMaxStorageToReceiptMs: number | undefined;
  for (const { storedAt, receiptAt } of samples) {
    const minute = Math.max(0, Math.floor((storedAt - started) / MINUTE_MS));
    if (minute < storedByMinute.length) storedByMinute[minute]! += 1;
    else storedLater += 1;
    if (!quietOnly && storedAt >= peakFrom && storedAt < peakEnd && receiptAt !== undefined)
      peakMinuteMaxStorageToReceiptMs = Math.max(
        peakMinuteMaxStorageToReceiptMs ?? 0,
        receiptAt - storedAt
      );
  }
  const result =
    counted.length === 0
      ? undefined
      : p99(counted.map(({ storedAt, receiptAt }) => receiptAt - storedAt));
  writeFileSync(
    join(host.dir, "receipt-summary.json"),
    JSON.stringify(
      {
        source,
        quietKinds: Object.keys(KINDS).filter((kind) => KINDS[kind]!.quiet),
        quietBasis: QUIET_BASIS,
        quietOnly,
        placement: host.placement,
        storage: host.placement === "pod" ? "sql" : "file",
        window: made("window"),
        quiet: { repeats: quietRepeats, ...made("quiet") },
        startedAt: new Date(started).toISOString(),
        playedMs: played,
        published,
        storedByMinute,
        storedLater,
        maxLaunchLagMs,
        maxPublishMs,
        redelivered: arrivals.redelivered,
        unplannedFrames: arrivals.unplanned,
        counted: counted.length,
        countedMinimum: countedMin,
        busy: samples.filter(({ busy }) => busy).length,
        waited: samples.filter(({ busy, waited }) => !busy && waited).length,
        p99StorageToReceiptMs: result,
        limitMs: RECEIPT_LIMIT_MS,
        p99StorageToHostMs:
          counted.length === 0
            ? undefined
            : p99(counted.map(({ storedAt, hostAt }) => hostAt - storedAt)),
        p99HostToReceiptMs:
          counted.length === 0
            ? undefined
            : p99(counted.map(({ hostAt, receiptAt }) => receiptAt - hostAt)),
        currentAfterPeakMs: quietOnly || currentAt === undefined ? undefined : currentAt - peakEnd,
        peakMinuteMaxStorageToReceiptMs,
        unrecordedEvents: unrecorded.length,
        misshownEvents: misshown.length,
        ...(repeat.handed.size === 0 ? {} : { repeatTimes: repeatTimes(repeat, arrivals.turns) }),
      },
      null,
      2
    )
  );

  const some = (wrong: readonly ReplayEvent[], counts: ReadonlyMap<string, number>): string =>
    wrong
      .slice(0, 5)
      .map(({ id, kind }) => `${kind} ${id}: ${counts.get(id) ?? 0}`)
      .join(", ");
  assert(
    unrecorded.length === 0,
    `${unrecorded.length} events have no single completion record with a receipt (${some(unrecorded, completions)})`
  );
  assert(
    misshown.length === 0,
    `${misshown.length} events did not show as their rule says, once or not at all (${some(misshown, cards)})`
  );
  assert(currentAt !== undefined, "The host never became current again after the peak minute");
  assert(
    counted.length >= countedMin && result !== undefined,
    `Only ${counted.length} messages count, and the p99 needs ${countedMin}`
  );
  return result;
}

import { asObject } from "../../skills/owner-proxy/scripts/lib/json.ts";
import { decisionReadPath } from "../../skills/owner-proxy/scripts/lib/judge-reader-tools.ts";
import type { DispatchPrincipal } from "./dispatch-principal";
import {
  type EarlierRecord,
  OWN_TEXT,
  ReplayRead,
  type ReplayVersion,
  recordIdentities,
} from "./replay-read";
import { compareReplayTimes, replayNanoseconds } from "./replay-time";

const OWNER_HISTORY_ROUTE = /^\/api\/v1\/me\/(?:answers|reviews)(?:\?|$)/;
const ASK_ROUTE = /^\/api\/v1\/asks\/[a-f0-9-]{36}$/;
const ISSUE_ASKS_ROUTE = /^\/api\/v1\/issues\/[A-Z][A-Z0-9]*-\d+\/asks$/;

type DatedRead = { operation: string; at: string; value: unknown };
export interface DispatchReplay {
  askedAt: string;
  whoami: unknown;
  sourcePrincipal?: DispatchPrincipal;
  reads: DatedRead[];
  /** Asks under judgement: removed from every list and search answer, refused by id. */
  withheld?: string[];
}

export type DispatchRefusal =
  | "request"
  | "undated"
  | "later"
  | "postdated"
  | "withheld"
  | "tape"
  | "miss"
  | "source"
  | "unavailable"
  | "evidence";

export interface DispatchTrace {
  operation: string;
  servedAt: string;
  versionAt?: string;
  value?: unknown;
  refused?: string;
  refusal?: DispatchRefusal;
  transient?: true;
  read?: string;
  fixedSpec?: true;
}

export class ReplayRefusal extends Error {
  constructor(
    readonly refusal: DispatchRefusal,
    message: string
  ) {
    super(message);
  }
}

export class JudgeReplayIntegrityError extends Error {
  override readonly name = "JudgeReplayIntegrityError";
}

class DispatchSourceRefusal extends Error {
  constructor(
    message: string,
    readonly status: number
  ) {
    super(message);
  }
}

class TransientDispatchFailure extends Error {}

function isTransientConnectionFailure(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  const code = asObject(error)?.code ?? asObject(error.cause)?.code;
  return error.name === "TimeoutError" || code === "ETIMEDOUT" || code === "ECONNRESET";
}

function datedArtifactDeleted(url: URL, body: Record<string, unknown>): boolean {
  if (body.code !== "ARTIFACT_DELETED" || typeof body.error !== "string" || !body.error)
    return false;
  const [, api, version, resource, id, child, member] = url.pathname.split("/");
  if (api !== "api" || version !== "v1" || !id) return false;
  if (resource !== "artifacts" && !(resource === "issues" && child === "artifacts" && member))
    return false;
  const deletedAt = sourceNanoseconds(body.deleted_at);
  const cutoff = replayNanoseconds(url.searchParams.get("as_of"));
  return deletedAt !== null && cutoff !== null && deletedAt <= cutoff;
}

const ISSUE_ROUTE = /^\/api\/v1\/issues\/[A-Z][A-Z0-9]*-\d+$/;
const ARTIFACT_ROUTE =
  /^\/api\/v1\/(?:artifacts\/|issues\/[A-Z][A-Z0-9]*-\d+\/artifacts\/)[A-Za-z0-9._-]+$/;
const COMMENT_ROUTE = /^\/api\/v1\/comments\/[a-f0-9-]{36}$/;

function typedMissing(url: URL, body: Record<string, unknown>) {
  if (typeof body.error !== "string" || !body.error || body.error.startsWith("no route "))
    return false;
  const path = url.pathname;
  return (
    (body.code === "ISSUE_NOT_FOUND" && ISSUE_ROUTE.test(path)) ||
    (body.code === "ARTIFACT_NOT_FOUND" && ARTIFACT_ROUTE.test(path)) ||
    (body.code === "COMMENT_NOT_FOUND" && COMMENT_ROUTE.test(path)) ||
    (body.code === "NOT_FOUND" && body.error === "ask not found" && ASK_ROUTE.test(path))
  );
}

function acknowledgedCut(reported: string | null, requested: string | null) {
  const cutoff = replayNanoseconds(requested);
  const served = replayNanoseconds(reported);
  return (
    cutoff !== null &&
    (served === cutoff || served === cutoff - (((cutoff % 1_000n) + 1_000n) % 1_000n))
  );
}

const ASK_AS_OF_METADATA =
  /^\/(?:referenced_by_count|revision|rewrite|waiting_on_person|options\/\*\/id|answer\/id)$/;
const ROUTE_AS_OF_METADATA = /^\/route_(?:holder|status|status_reason)$/;

function optionalAsOfOmission(path: string, pointer: string) {
  if (path === "/api/v1/me/answers")
    return /^\/rows\/\*\/(?:waiting_on_person|through_token\/scopes)$/.test(pointer);
  if (ASK_ROUTE.test(path))
    return (
      ROUTE_AS_OF_METADATA.test(pointer) ||
      (pointer.startsWith("/ask/") && ASK_AS_OF_METADATA.test(pointer.slice("/ask".length)))
    );
  if (ISSUE_ASKS_ROUTE.test(path) && pointer.startsWith("/*/")) {
    const member = pointer.slice("/*".length);
    return (
      ASK_AS_OF_METADATA.test(member) ||
      (member.startsWith("/thread/") && ROUTE_AS_OF_METADATA.test(member.slice("/thread".length)))
    );
  }
  return false;
}
function itemMismatch(path: string, value: unknown) {
  const row = asObject(value);
  if (!row) return false;
  const id = path.split("/").at(-1);
  if (ISSUE_ROUTE.test(path)) return typeof row.key === "string" && row.key !== id;
  if (ASK_ROUTE.test(path)) {
    const ask = asObject(row.ask);
    return typeof ask?.id === "string" && ask.id !== id;
  }
  if (ARTIFACT_ROUTE.test(path))
    return typeof row.id === "string" && row.id !== id && row.slug !== id;
  if (COMMENT_ROUTE.test(path)) return typeof row.id === "string" && row.id !== id;
  return false;
}

export function dispatchSocketReader(socket: string | undefined, principal?: DispatchPrincipal) {
  if (socket === undefined) return undefined;
  if (!socket.startsWith("/"))
    throw new Error("The dated Dispatch read socket needs an absolute path");
  return async (path: string): Promise<unknown> => {
    const address = new URL(path, "http://dispatch");
    const ownerHistory = OWNER_HISTORY_ROUTE.test(address.pathname);
    const cutoff = address.searchParams.get("as_of") ?? address.searchParams.get("until");
    if (ownerHistory) {
      if (cutoff === null || replayNanoseconds(cutoff) === null)
        throw new Error("Dated owner history needs an exact cutoff");
      address.searchParams.set("as_of", cutoff);
    }
    const response = await fetch(address, {
      unix: socket,
      method: "GET",
      redirect: "error",
      signal: AbortSignal.timeout(40_000),
    }).catch((cause: unknown) => {
      throw new TransientDispatchFailure(`Dated Dispatch could not reach the source for ${path}`, {
        cause,
      });
    });
    const detail = `Dated Dispatch returned HTTP ${response.status} for ${path}`;
    if (response.status === 404 || response.status === 410) {
      const body = asObject(await response.json().catch(() => null));
      const absence =
        body &&
        (response.status === 410
          ? datedArtifactDeleted(address, body)
          : principal !== undefined &&
            replayNanoseconds(cutoff) !== null &&
            typedMissing(address, body));
      if (absence) throw new DispatchSourceRefusal(detail, response.status);
    }
    if (!response.ok) {
      if (response.status === 404 || response.status === 410) throw new Error(detail);
      throw new TransientDispatchFailure(detail);
    }
    const acknowledged = response.headers.get("Dispatch-As-Of");
    if (
      (ownerHistory ||
        (cutoff !== null && (ASK_ROUTE.test(address.pathname) || acknowledged !== null))) &&
      !acknowledgedCut(acknowledged, cutoff)
    )
      throw new Error(`Dated Dispatch did not confirm ${path} at its cutoff`);
    const absent = response.headers.get("Dispatch-As-Of-Absent");
    const missing = absent
      ?.split(",")
      .map((pointer) => pointer.trim())
      .filter((pointer) => !optionalAsOfOmission(address.pathname, pointer));
    if (missing?.length)
      throw new Error(`Dated Dispatch left out fields for ${path}: ${missing.join(", ")}`);
    return await response.json().catch((cause: unknown) => {
      throw new TransientDispatchFailure(`Dated Dispatch returned invalid JSON for ${path}`, {
        cause,
      });
    });
  };
}

/** The key a dated read is recorded and served under: the API path with its query sorted. */
export function replayOperation(path: string) {
  const url = new URL(path, "https://example.invalid");
  url.searchParams.delete("as_of");
  url.searchParams.sort();
  return `${url.pathname}${url.search}`;
}

/**
 * Drops each record of a withheld ask from a Dispatch answer: the ask, its comments, a hit that
 * nests it, and a reply to its block, as the production reader's `withoutCurrentAsk` names them.
 */
export function servedValue(value: unknown, withheld: readonly string[]): unknown {
  if (withheld.length === 0) return value;
  const named = (node: unknown) => {
    if (typeof node !== "object" || node === null) return false;
    const { id, ask_id, ask, reply_block } = node as Record<string, unknown>;
    const nested = (ask as Record<string, unknown> | null | undefined)?.id;
    const reply = (reply_block as Record<string, unknown> | null | undefined)?.node;
    return withheld.some(
      (askId) =>
        id === askId ||
        ask_id === askId ||
        nested === askId ||
        (typeof reply === "string" && reply.startsWith(`ask/${askId}#`))
    );
  };
  const visible = (node: unknown): unknown => {
    if (Array.isArray(node)) return node.filter((child) => !named(child)).map(visible);
    if (typeof node !== "object" || node === null) return node;
    return Object.fromEntries(
      Object.entries(node)
        .filter(([, child]) => !named(child))
        .map(([key, child]) => [key, visible(child)])
    );
  };
  return named(value) ? { withheld: true } : visible(value);
}

/**
 * The records a sealed replay can show to have existed before its request, with their own words:
 * the owner's comments in the dated facts reads, and every other record in the dated support reads
 * (an earlier ask, its options and answer, a reply or a comment) whose own creation, edit and
 * answer times fall before the request and no later than the read that returned it.
 */
export function earlierRecords(input: {
  target: { id: string; issue?: string };
  requestedAt: string;
  sources: readonly DatedRead[];
  reads: readonly DatedRead[];
}): EarlierRecord[] {
  const { target } = input;
  const before = (at: unknown, read: DatedRead): at is string =>
    typeof at === "string" &&
    compareReplayTimes(at, input.requestedAt) < 0 &&
    compareReplayTimes(at, read.at) <= 0;
  const records: EarlierRecord[] = [];
  for (const read of input.sources) {
    if (!target.issue || read.operation !== `/api/v1/issues/${target.issue}/comments`) continue;
    for (const comment of Array.isArray(read.value) ? read.value : []) {
      const { id, body, created_at, edited_at, ask_id } = (comment ?? {}) as Record<
        string,
        unknown
      >;
      if (typeof id !== "string" || typeof body !== "string" || !body || ask_id === target.id)
        continue;
      const link = `dispatch://${target.issue}/comment/${id}`;
      if (before(created_at, read) && (edited_at == null || before(edited_at, read)))
        records.push({
          link,
          at: typeof edited_at === "string" ? edited_at : created_at,
          text: body,
        });
    }
  }
  const visit = (node: unknown, read: DatedRead): void => {
    if (Array.isArray(node)) {
      for (const child of node) visit(child, read);
      return;
    }
    if (typeof node !== "object" || node === null) return;
    const record = node as Record<string, unknown>;
    for (const child of Object.values(record)) visit(child, read);
    const { id, ask_id, created_at, edited_at, answer } = record;
    if (typeof id !== "string" || id === target.id || ask_id === target.id) return;
    if (!before(created_at, read) || !(edited_at == null || before(edited_at, read))) return;
    const at = typeof edited_at === "string" ? edited_at : created_at;
    const add = (time: string, text: unknown) => {
      if (typeof text !== "string" || !text) return;
      for (const link of recordIdentities(record)) records.push({ link, at: time, text });
    };
    for (const field of OWN_TEXT) add(at, record[field]);
    for (const option of Array.isArray(record.options) ? record.options : []) {
      add(at, (option as Record<string, unknown> | null)?.label);
      add(at, (option as Record<string, unknown> | null)?.description);
    }
    const decision = answer as Record<string, unknown> | null | undefined;
    if (!decision || !before(decision.at, read)) return;
    for (const text of [
      decision.text,
      ...(Array.isArray(decision.selected) ? decision.selected : []),
    ])
      add(decision.at, text);
  };
  for (const read of input.reads) visit(read.value, read);
  return records;
}

export function makeReplayDispatch(
  data: DispatchReplay,
  log: (row: DispatchTrace) => void = () => {}
) {
  const withheld = data.withheld ?? [];
  const versions: ReplayVersion[] = data.reads
    .filter(({ operation }) => !OWNER_HISTORY_ROUTE.test(operation))
    .map(({ operation, at, value }) => ({
      key: operation,
      phase: "facts",
      at,
      text: JSON.stringify(value),
    }));
  const history = new ReplayRead(data.askedAt, versions, { answer: [], argument: [] });
  return (args: string[]): unknown => {
    let operation = args.join(" ");
    let servedAt = data.askedAt;
    let read: string | undefined;
    try {
      const [command, flag, value, asOf, time] = args;
      if (command === "whoami" && (args.length === 1 || (args.length === 2 && flag === "--json"))) {
        log({ operation, servedAt, versionAt: servedAt, value: data.whoami });
        return data.whoami;
      }
      if (
        command === "api" &&
        flag === "--path" &&
        args.length === 3 &&
        value?.startsWith("/api/v1/")
      ) {
        const url = new URL(value, "https://example.invalid");
        if (value.split("?")[0] !== url.pathname)
          throw new ReplayRefusal("request", "A replay API read needs a canonical path");
        const date = url.searchParams.getAll("as_of");
        const until = url.searchParams.getAll("until");
        const historyRoute = OWNER_HISTORY_ROUTE.test(url.pathname);
        const bound =
          historyRoute && date.length === 0 && until.length === 1 && until[0] ? "until" : "as_of";
        if (bound === "until") {
          servedAt = until[0];
          url.searchParams.delete("until");
        } else {
          if (date.length !== 1 || !date[0] || until.length > 1)
            throw new ReplayRefusal("undated", "A replay API read needs one as_of time");
          servedAt = date[0];
        }
        if (until.length && !(compareReplayTimes(until[0], servedAt) <= 0)) {
          throw new ReplayRefusal(
            compareReplayTimes(until[0], servedAt) > 0 ? "later" : "undated",
            "Read window until is later than as_of or cannot be dated"
          );
        }
        url.searchParams.delete("as_of");
        operation = replayOperation(`${url.pathname}${url.search}`);
        if (withheld.some((id) => new RegExp(`^/api/v1/asks/${id}(?:/|$)`).test(url.pathname)))
          throw new ReplayRefusal(
            "withheld",
            "The ask under judgement is withheld from the replay"
          );
        const source = new URL(operation, "https://example.invalid");
        source.searchParams.append(bound, servedAt);
        read = `${source.pathname}${source.search}`;
      } else if (
        command === "doc-read" &&
        flag === "--ref" &&
        value?.startsWith("dispatch://") &&
        args.length === 5 &&
        asOf === "--as-of" &&
        time
      ) {
        operation = `doc-read ${value}`;
        servedAt = time;
      } else {
        throw new ReplayRefusal(
          "request",
          "The replay accepts only explicitly dated Dispatch reads"
        );
      }
      if (replayNanoseconds(servedAt) === null)
        throw new ReplayRefusal("undated", "Cannot date the evidence");
      if (compareReplayTimes(servedAt, data.askedAt) > 0)
        throw new ReplayRefusal("later", "Requested read is later than the decision request");
      if (
        !versions.some(
          (entry) => entry.key === operation && compareReplayTimes(entry.at, servedAt) <= 0
        )
      )
        throw new ReplayRefusal("miss", "No dated version at the requested time");
      const result = servedValue(JSON.parse(history.read(operation, servedAt)), withheld);
      log({ operation, servedAt, versionAt: history.reads.at(-1)?.versionAt, value: result });
      return result;
    } catch (error) {
      const refusal = error instanceof ReplayRefusal ? error.refusal : "tape";
      log({
        operation,
        servedAt,
        refused: error instanceof Error ? error.message : String(error),
        refusal,
        ...(refusal === "miss" && read ? { read } : {}),
      });
      throw error;
    }
  };
}

function validCalendarDay(day: string): boolean {
  const midnight = new Date(`${day}T00:00:00Z`);
  return Number.isFinite(midnight.getTime()) && midnight.toISOString().slice(0, 10) === day;
}

function sourceNanoseconds(value: unknown): bigint | null {
  if (typeof value !== "string" || value.trim() !== value || value.slice(11, 13) === "24")
    return null;
  const time = replayNanoseconds(value);
  return time !== null && validCalendarDay(value.slice(0, 10)) ? time : null;
}

const DATED_KEYS: Record<string, true> = {
  at: true,
  as_of: true,
  since: true,
  phase_since: true,
  last_seen: true,
  when: true,
};
const SCHEDULED_KEYS: Record<string, true> = {
  deadline: true,
  not_held_until: true,
  snoozed_until: true,
  takeable_at: true,
};

function invalidRecordDate(node: unknown, cutoff: bigint): boolean {
  if (Array.isArray(node)) return node.some((child) => invalidRecordDate(child, cutoff));
  if (typeof node !== "object" || node === null) return false;
  return Object.entries(node).some(([key, child]) => {
    if (child === null) return false;
    if (key === "due_date")
      return typeof child !== "string" || child.startsWith("0000") || !validCalendarDay(child);
    if (Object.hasOwn(SCHEDULED_KEYS, key)) return sourceNanoseconds(child) === null;
    const datedBound =
      (key === "from" || key === "to") &&
      typeof child === "string" &&
      /^\d{4}-\d{2}-\d{2}[Tt ]/.test(child);
    if (!Object.hasOwn(DATED_KEYS, key) && !key.endsWith("_at") && !datedBound)
      return invalidRecordDate(child, cutoff);
    const at = sourceNanoseconds(child);
    return at === null || at > cutoff;
  });
}

export interface DatedDispatchOptions {
  target: { id: string; issue?: string };
  answer: string[];
  argument: string[];
  labels?: string[];
  earlier?: EarlierRecord[];
  readAt?: (path: string) => Promise<unknown>;
  requiredRead?: (operation: string) => boolean;
  fixedSpec?: { at: string; reads: ReadonlyMap<string, unknown> };
  log?: (row: DispatchTrace) => void;
}

export function makeDatedDispatch(data: DispatchReplay, options: DatedDispatchOptions) {
  const { target, answer, argument, labels = [], readAt, log = () => {} } = options;
  const known = options.earlier ?? [];
  const withheld = data.withheld ?? [];
  const earlier: EarlierRecord[] = [];
  const pending: DispatchTrace[] = [];
  const tape = makeReplayDispatch(data, (row) => pending.push(row));
  const hidden = "Dispatch could not serve the dated read";

  async function fromSource(
    source: (path: string) => Promise<unknown>,
    miss: DispatchTrace,
    read: string
  ): Promise<unknown> {
    const { operation, servedAt } = miss;
    const refuse = (
      refusal: DispatchRefusal,
      detail: string,
      told = hidden,
      transient = false
    ): never => {
      log({
        operation,
        servedAt,
        read,
        refused: detail,
        refusal,
        ...(transient ? { transient: true } : {}),
      });
      throw new ReplayRefusal(refusal, told);
    };
    try {
      decisionReadPath(read, servedAt);
    } catch {
      return refuse(
        "miss",
        `${miss.refused}; the dated source serves only decision reader routes`,
        miss.refused
      );
    }
    let value: unknown;
    try {
      value = await source(read);
    } catch (error) {
      const detail = error instanceof Error ? error.message : String(error);
      if (error instanceof DispatchSourceRefusal) {
        return refuse(
          options.requiredRead?.(operation) ? "unavailable" : "source",
          detail,
          `Dispatch: not found (HTTP ${error.status})`
        );
      }
      return refuse(
        "unavailable",
        detail,
        hidden,
        error instanceof TransientDispatchFailure || isTransientConnectionFailure(error)
      );
    }
    if (value === undefined) return refuse("unavailable", "The dated source returned no value");
    if (itemMismatch(new URL(read, "http://dispatch").pathname, value)) {
      const mismatch = "Dispatch returned a different item";
      return refuse("unavailable", mismatch, mismatch);
    }
    const cutoff = replayNanoseconds(servedAt);
    if (cutoff === null || invalidRecordDate(value, cutoff))
      return refuse(
        "postdated",
        "The dated source returned an invalid date or a record dated after its read"
      );
    const served = servedValue(value, withheld);
    const shown = earlierRecords({
      target,
      requestedAt: data.askedAt,
      sources: [],
      reads: [{ operation, at: servedAt, value: served }],
    });
    try {
      new ReplayRead(data.askedAt, [], {
        answer,
        argument,
        labels,
        earlier: [...known, ...shown],
      }).packet(operation, JSON.stringify(served));
    } catch (error) {
      return refuse("evidence", error instanceof Error ? error.message : String(error));
    }
    earlier.push(...shown);
    log({ operation, servedAt, versionAt: servedAt, read, value: served });
    return served;
  }

  return {
    earlier,
    async serve(args: string[]): Promise<unknown> {
      const [command, flag, path] = args;
      const spec = options.fixedSpec;
      if (args.length === 3 && command === "api" && flag === "--path" && spec?.reads.has(path)) {
        const operation = replayOperation(path);
        const value = servedValue(spec.reads.get(path), withheld);
        const row = { operation, read: path, servedAt: spec.at, fixedSpec: true as const };
        try {
          new ReplayRead(data.askedAt, [], { answer, argument, earlier: known }).packet(
            operation,
            JSON.stringify(value)
          );
        } catch (error) {
          log({ ...row, refusal: "evidence", refused: String(error) });
          throw new ReplayRefusal("evidence", hidden);
        }
        log({ ...row, versionAt: spec.at, value });
        return value;
      }
      try {
        const value = tape(args);
        for (const row of pending.splice(0)) log(row);
        return value;
      } catch (error) {
        const [miss] = pending.splice(0);
        if (readAt && miss?.refusal === "miss" && miss.read)
          return fromSource(readAt, miss, miss.read);
        if (miss) log(miss);
        throw error;
      }
    },
  };
}

interface JudgeToolRead {
  name: string;
  at: string;
  value: unknown;
}

interface JudgeReadAudit {
  caseId: string;
  requestedAt: string;
  fixedAt: string;
  packet: unknown;
  dispatch: DispatchTrace[];
  tools: JudgeToolRead[];
  answer: string[];
  argument: string[];
  labels?: string[];
  earlier?: EarlierRecord[];
  specAt?: string;
}

export function verifyJudgeReads(input: JudgeReadAudit) {
  const { caseId, requestedAt, fixedAt, packet, dispatch, tools, answer, argument } = input;
  const { labels = [], earlier = [] } = input;
  const guard = new ReplayRead(requestedAt, [], { answer, argument, labels, earlier });
  // The instructions read carries the skill's own fixed text, so a short label proves nothing there.
  const rules = new ReplayRead(requestedAt, [], { answer, argument, earlier });
  const after = new ReplayRead(requestedAt, [], { answer, argument: [], earlier });
  const cut = replayNanoseconds(requestedAt);
  const fixed = replayNanoseconds(fixedAt);
  if (cut === null || fixed === null || cut >= fixed)
    throw new JudgeReplayIntegrityError(`${caseId}: first verdict has no later commitment time`);
  guard.packet(caseId, JSON.stringify(packet));
  for (const row of dispatch) {
    if (row.refused) continue;
    if (row.fixedSpec) {
      if (!input.specAt || row.servedAt !== input.specAt || row.versionAt !== input.specAt)
        throw new JudgeReplayIntegrityError(
          `${row.operation}: the Spec read differs from its fixed scope`
        );
      rules.packet(row.operation, JSON.stringify(row.value));
      continue;
    }
    if (
      !row.versionAt ||
      !(compareReplayTimes(row.versionAt, row.servedAt) <= 0) ||
      !(compareReplayTimes(row.servedAt, requestedAt) <= 0)
    ) {
      throw new JudgeReplayIntegrityError(
        `${row.operation}: missing or later date on a served Dispatch read`
      );
    }
    guard.packet(row.operation, JSON.stringify(row.value));
  }
  let argumentSeen = false;
  return tools.map((row) => {
    const at = replayNanoseconds(row.at);
    if (at === null) throw new JudgeReplayIntegrityError(`${row.name}: undated judge tool read`);
    if (row.name === "owner_proxy_argument") {
      if (at < fixed || argumentSeen)
        throw new JudgeReplayIntegrityError(
          `${row.name}: argument served before first verdict or read twice`
        );
      argumentSeen = true;
      after.packet(row.name, JSON.stringify(row.value));
    } else {
      if (
        typeof row.value === "object" &&
        row.value !== null &&
        "as_of" in row.value &&
        !(compareReplayTimes(row.value.as_of, requestedAt) <= 0)
      ) {
        throw new JudgeReplayIntegrityError(
          `${row.name}: judge tool read dated later than the request`
        );
      }
      const early = row.name === "owner_proxy_instructions" ? rules : guard;
      (argumentSeen ? after : early).packet(row.name, JSON.stringify(row.value));
    }
    return { ...row, servedAt: requestedAt };
  });
}

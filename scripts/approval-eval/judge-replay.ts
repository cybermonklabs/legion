import {
  type EarlierRecord,
  OWN_TEXT,
  ReplayRead,
  type ReplayVersion,
  recordIdentities,
} from "./replay-read";
import { compareReplayTimes, replayNanoseconds } from "./replay-time";

type DatedRead = { operation: string; at: string; value: unknown };
export interface DispatchReplay {
  askedAt: string;
  whoami: unknown;
  reads: DatedRead[];
  /** Asks under judgement: removed from every list and search answer, refused by id. */
  withheld?: string[];
}

export interface DispatchTrace {
  operation: string;
  servedAt: string;
  versionAt?: string;
  value?: unknown;
  refused?: string;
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
  const versions: ReplayVersion[] = data.reads.map(({ operation, at, value }) => ({
    key: operation,
    phase: "facts",
    at,
    text: JSON.stringify(value),
  }));
  const history = new ReplayRead(data.askedAt, versions, { answer: [], argument: [] });
  return (args: string[]): unknown => {
    let operation = args.join(" ");
    let servedAt = data.askedAt;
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
        const date = url.searchParams.getAll("as_of");
        const until = url.searchParams.getAll("until");
        const historyRoute = /^\/api\/v1\/me\/(?:answers|reviews)$/.test(url.pathname);
        if (historyRoute && date.length === 0 && until.length === 1 && until[0]) {
          servedAt = until[0];
          url.searchParams.delete("until");
        } else {
          if (date.length !== 1 || !date[0] || until.length > 1)
            throw new Error("A replay API read needs one as_of time");
          servedAt = date[0];
        }
        if (until.length && !(compareReplayTimes(until[0], servedAt) <= 0)) {
          throw new Error("Read window until is later than as_of or cannot be dated");
        }
        url.searchParams.delete("as_of");
        operation = replayOperation(`${url.pathname}${url.search}`);
        if (withheld.some((id) => new RegExp(`^/api/v1/asks/${id}(?:/|$)`).test(url.pathname)))
          throw new Error("The ask under judgement is withheld from the replay");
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
        throw new Error("The replay accepts only explicitly dated Dispatch reads");
      }
      const result = servedValue(JSON.parse(history.read(operation, servedAt)), withheld);
      log({ operation, servedAt, versionAt: history.reads.at(-1)?.versionAt, value: result });
      return result;
    } catch (error) {
      log({ operation, servedAt, refused: error instanceof Error ? error.message : String(error) });
      throw error;
    }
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
    throw new Error(`${caseId}: first verdict has no later commitment time`);
  guard.packet(caseId, JSON.stringify(packet));
  for (const row of dispatch) {
    if (row.refused) continue;
    if (
      !row.versionAt ||
      !(compareReplayTimes(row.versionAt, row.servedAt) <= 0) ||
      !(compareReplayTimes(row.servedAt, requestedAt) <= 0)
    ) {
      throw new Error(`${row.operation}: missing or later date on a served Dispatch read`);
    }
    guard.packet(row.operation, JSON.stringify(row.value));
  }
  let argumentSeen = false;
  return tools.map((row) => {
    const at = replayNanoseconds(row.at);
    if (at === null) throw new Error(`${row.name}: undated judge tool read`);
    if (row.name === "owner_proxy_argument") {
      if (at < fixed || argumentSeen)
        throw new Error(`${row.name}: argument served before first verdict or read twice`);
      argumentSeen = true;
      after.packet(row.name, JSON.stringify(row.value));
    } else {
      if (
        typeof row.value === "object" &&
        row.value !== null &&
        "as_of" in row.value &&
        !(compareReplayTimes(row.value.as_of, requestedAt) <= 0)
      ) {
        throw new Error(`${row.name}: judge tool read dated later than the request`);
      }
      const early = row.name === "owner_proxy_instructions" ? rules : guard;
      (argumentSeen ? after : early).packet(row.name, JSON.stringify(row.value));
    }
    return { ...row, servedAt: requestedAt };
  });
}

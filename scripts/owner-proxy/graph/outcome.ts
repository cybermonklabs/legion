import { captureCommand } from "./commands.ts";
import type { GhGet } from "./coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx } from "./ctx.ts";
import type { GraphEntry } from "./entry.ts";
import { RecordTextError, recordFacts } from "./frontmatter.ts";
import { asObject, field, listField, stringField, stringsField } from "./json.ts";
import { namesOf, ownsIt, waitsOnIt } from "./roles.ts";
import { ctxErrorText, type DispatchGet, envelopeData, Unreadable } from "./source.ts";

export type Outcome = "close" | "link" | "hand_on" | "ask";
export const OUTCOMES: readonly Outcome[] = ["close", "link", "hand_on", "ask"];

/** One version of a record: its commit, the commit's time, its `Session:` line and the text. */
export interface RecordVersion {
  commit: string;
  at: string;
  session: string | null;
  text: string;
}

/** The versions of a record committed between two times, oldest first. */
export type RecordHistory = (
  path: string,
  since: string,
  until: string
) => Promise<RecordVersion[]>;

export interface OwnerNames {
  person: string;
  github: string;
  email: string;
}

/** The times the sources a record cites give, each null when the source does not date it. */
export interface DatedFacts {
  /** The first render header of `ctx --json resolve <pointer>`. */
  message(pointer: string): Promise<{ ts: string; author: string } | null>;
  /** The Dispatch issue a URL names, as it stood at `at`. */
  issueAt(url: string, at: string): Promise<{ open: boolean; created_at: string } | null>;
  /** Who answered a Dispatch ask, and when. */
  answer(ref: string): Promise<{ user: string; at: string } | null>;
  /** When a GitHub item merged or closed, or when a Dispatch issue reached done. */
  doneAt(url: string): Promise<string | null>;
}

/** What later happened to a record: the verdict that was right from `from` to `cut`. */
export interface OutcomeEvent {
  path: string;
  outcome: Outcome;
  from: string;
  cut: string;
  /** The time and commit of the version that shows the outcome. */
  at: string;
  commit: string;
  evidence: string[];
}

/**
 * An outcome a record's history shows whose source gives no time, so no span can be cut for it:
 * something happened to the record, and when is not known.
 */
export interface UndatedOutcome {
  path: string;
  /** When the record became the owner's open item, where the span of a dated outcome would begin. */
  from: string;
  /** The time and commit of the version that shows the outcome. */
  at: string;
  commit: string;
  evidence: string[];
}

/** What a record's history shows happened to it: the dated outcomes and those with no date. */
export interface RecordOutcomes {
  events: OutcomeEvent[];
  undated: UndatedOutcome[];
}

export interface OutcomeReading {
  agreed: number;
  total: number;
  byVerdict: Record<Outcome, { agreed: number; total: number }>;
  /** Verdicts with no outcome within 7 days. */
  none: number;
  /** Verdicts with no dated outcome but an outcome with no date within 7 days: any act may be it. */
  undated: number;
  /** Verdicts whose record's history or sources could not be read. */
  unreadable: number;
}

/** A record status that still lists it as open (ctx-memory's schema). */
const OPEN_STATUSES = ["open", "deferred", "proposed"];
const PROXY_SESSION = "owner-proxy.graph_items.";
const SECOND = 1000;
const DAY = 24 * 60 * 60 * SECOND;
/** An outcome counts for a verdict only when it shows within this long after the verdict. */
export const OUTCOME_WINDOW_MS = 7 * DAY;
const GIT_TIMEOUT_MS = 60_000;
const PAGE = 100;

const SESSION_LINE = /^Session:[ \t]*(\S+)[ \t]*$/m;
const HEADER = /^\[(\d{4}-\d{2}-\d{2}T[^\]\s]+)\] (.+?) \[(?:reply in thread [^\]]*|top-level)\]$/m;
const DISPATCH_ISSUE = /^(?:dispatch:\/\/|https?:\/\/[^/]+\/issues\/)([A-Z][A-Z0-9]*-\d+)\/?$/;
const GITHUB_ITEM = /^https:\/\/github\.com\/([^/]+)\/([^/]+)\/(?:pull|issues)\/(\d+)\/?$/;
const ASK_ID = /\/asks?\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b/;

/** RFC 3339 in UTC, with milliseconds only when the time has them. */
export function rfc3339(time: number): string {
  return new Date(time).toISOString().replace(/\.000Z$/, "Z");
}

/**
 * A render header of a ctx message: `[<ts>] <author> [top-level]` or `[<ts>] <author> [reply in
 * thread <ts>]`. ctx writes the suffix on every header, so a body line that only starts with a
 * bracketed time, as a quoted log line does, is no header.
 */
export function renderHeader(line: string): { ts: string; author: string } | null {
  const match = HEADER.exec(line);
  if (match === null || Number.isNaN(Date.parse(match[1] as string))) return null;
  return { ts: match[1] as string, author: match[2] as string };
}

/** The history GitHub gives: `commits?path=&since=&until=`, then each version's `contents?ref=`. */
export function githubHistory(repository: string, gh: GhGet): RecordHistory {
  return async (path, since, until) => {
    const listed: { sha: string; at: string; message: string }[] = [];
    for (let page = 1; ; page += 1) {
      const query = new URLSearchParams({
        path,
        since,
        until,
        per_page: String(PAGE),
        page: String(page),
      });
      const route = `repos/${repository}/commits?${query}`;
      const r = await gh(route);
      if (r.status !== 200 || !Array.isArray(r.body)) {
        throw new Unreadable(`${route} answered ${r.status}`);
      }
      for (const row of r.body) {
        const sha = stringField(row, "sha");
        const at = stringField(field(field(row, "commit"), "committer"), "date");
        if (sha === "" || Number.isNaN(Date.parse(at)))
          throw new Unreadable(`${route} gave a commit with no sha or date`);
        listed.push({ sha, at, message: stringField(field(row, "commit"), "message") });
      }
      if (r.body.length < PAGE) break;
    }
    const encoded = path.split("/").map(encodeURIComponent).join("/");
    const versions: RecordVersion[] = [];
    for (const commit of listed.reverse()) {
      const route = `repos/${repository}/contents/${encoded}?ref=${commit.sha}`;
      const r = await gh(route);
      // A commit that removed the path has no version of it.
      if (r.status === 404) continue;
      const content = field(r.body, "content");
      if (
        r.status !== 200 ||
        typeof content !== "string" ||
        field(r.body, "encoding") !== "base64"
      ) {
        throw new Unreadable(`${route} answered ${r.status} with no base64 content`);
      }
      versions.push({
        commit: commit.sha,
        at: rfc3339(Date.parse(commit.at)),
        session: SESSION_LINE.exec(commit.message)?.[1] ?? null,
        text: Buffer.from(content, "base64").toString("utf8"),
      });
    }
    return versions;
  };
}

/**
 * The history of a local clone: `git log --reverse` of the commits that left the path in place,
 * then every version's text in one `git cat-file --batch`, since each git start costs time.
 */
export function gitHistory(clone: string): RecordHistory {
  const git = async (args: string[], stdin?: string): Promise<string> => {
    const r = await captureCommand(["git", "-C", clone, ...args], {
      timeoutMs: GIT_TIMEOUT_MS,
      stdin,
    });
    if (r.timedOut || r.code !== 0) {
      throw new Unreadable(
        `git ${args.join(" ")} ${r.timedOut ? "ran past its limit" : `exited ${r.code}: ${r.stderr.trim()}`}`
      );
    }
    return r.stdout;
  };
  return async (path, since, until) => {
    const fields = (
      await git([
        "log",
        "-z",
        "--reverse",
        // Every change but a removal; git 2.43 lists nothing for a lone lowercase `d`.
        "--diff-filter=ACMRTUXB",
        `--since=${since}`,
        `--until=${until}`,
        "--format=%H%x00%cI%x00%B",
        "--",
        path,
      ])
    ).split("\0");
    const listed: { commit: string; at: string; message: string }[] = [];
    for (let i = 0; i + 2 < fields.length; i += 3) {
      listed.push({
        commit: (fields[i] as string).trim(),
        at: fields[i + 1] as string,
        message: fields[i + 2] as string,
      });
    }
    if (listed.length === 0) return [];
    const batch = Buffer.from(
      await git(["cat-file", "--batch"], listed.map((c) => `${c.commit}:${path}\n`).join("")),
      "utf8"
    );
    const versions: RecordVersion[] = [];
    let offset = 0;
    for (const { commit, at, message } of listed) {
      const eol = batch.indexOf(10, offset);
      const header = batch.subarray(offset, eol === -1 ? undefined : eol).toString("utf8");
      const size = /^[0-9a-f]+ blob (\d+)$/.exec(header)?.[1];
      if (eol === -1 || size === undefined) {
        throw new Unreadable(`git cat-file read ${commit}:${path} as ${header}`);
      }
      const end = eol + 1 + Number(size);
      // Sizes count bytes of the text read back as UTF-8, so a blob that is not UTF-8 misaligns.
      if (batch[end] !== 10) throw new Unreadable(`${commit}:${path} is not UTF-8 text`);
      versions.push({
        commit,
        at: rfc3339(Date.parse(at)),
        session: SESSION_LINE.exec(message)?.[1] ?? null,
        text: batch.subarray(eol + 1, end).toString("utf8"),
      });
      offset = end + 1;
    }
    return versions;
  };
}

function issueKey(url: string): string | null {
  return DISPATCH_ISSUE.exec(url)?.[1] ?? null;
}

/**
 * The body of a read that answered 200, or null when Dispatch answered 404: Dispatch answers 404
 * only for an item that does not exist, which holds no date. GitHub answers 404 also for a private
 * repository the token cannot see, so a GitHub 404 is unreadable, as is a read that failed or
 * answered anything else: never dateless.
 */
async function bodyOrMissing(
  read: GhGet | DispatchGet,
  path: string,
  from: "dispatch" | "github"
): Promise<unknown | null> {
  let r: { status: number; body: unknown };
  try {
    r = await read(path);
  } catch (error) {
    throw new Unreadable(
      `${path} failed: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  if (r.status === 404 && from === "dispatch") return null;
  if (r.status === 404) {
    throw new Unreadable(
      `${path} answered 404, which GitHub also answers for a private repository the token cannot see`
    );
  }
  if (r.status !== 200) throw new Unreadable(`${path} answered ${r.status}`);
  return r.body;
}

/**
 * Each fact is null only when its source answered and holds no date: a pointer ctx answers it
 * cannot find or whose text has no render header, a Dispatch item that answers 404, an ask with no
 * answer, an item not closed. A read that fails, a pointer ctx cannot parse or whose source failed,
 * a GitHub 404, or an answer of an unexpected form throws Unreadable, so the record's outcome is not
 * known rather than undated.
 */
export function datedFacts(run: RunCtx, get: DispatchGet, gh: GhGet): DatedFacts {
  return {
    async message(pointer) {
      const name = `ctx resolve ${pointer}`;
      const r = await run(["--json", "resolve", pointer], { timeoutMs: CTX_READ_TIMEOUT_MS });
      if (r.timedOut) throw new Unreadable(`${name} ran past its limit`);
      // ctx prints its envelope and exits 1 whenever a result holds an error: a pointer it cannot
      // find, one it cannot parse, or a source that failed. Only the first holds no date.
      const result = listField(envelopeData(r.stdout, "resolve"), "results")[0];
      const error = field(result, "error");
      if (typeof error === "string") {
        if (error.trim() === "not found") return null;
        throw new Unreadable(`${name}: ${error}`);
      }
      if (r.code !== 0) {
        throw new Unreadable(`${name} exited ${r.code}${ctxErrorText(r.stdout, r.stderr)}`);
      }
      if (result === undefined) throw new Unreadable(`${name} printed no result`);
      const text = field(result, "text");
      if (typeof text !== "string") throw new Unreadable(`${name} gave a result with no text`);
      for (const line of text.split("\n")) {
        const header = renderHeader(line);
        if (header !== null) return { ts: rfc3339(Date.parse(header.ts)), author: header.author };
      }
      return null;
    },
    async issueAt(url, at) {
      const key = issueKey(url);
      if (key === null) return null;
      const path = `/api/v1/issues/${key}?${new URLSearchParams({ as_of: at })}`;
      const body = await bodyOrMissing(get, path, "dispatch");
      if (body === null) return null;
      const status = field(body, "status");
      const created = field(body, "created_at");
      if (typeof status !== "string" || typeof created !== "string") {
        throw new Unreadable(`${path} answered no status and created_at`);
      }
      return { open: status !== "done", created_at: rfc3339(Date.parse(created)) };
    },
    async answer(ref) {
      const id = ASK_ID.exec(ref)?.[1];
      if (id === undefined) return null;
      const path = `/api/v1/asks/${id}`;
      const body = await bodyOrMissing(get, path, "dispatch");
      if (body === null) return null;
      const ask = field(body, "ask");
      if (asObject(ask) === null) throw new Unreadable(`${path} answered no ask`);
      const answer = field(ask, "answer");
      if (answer === null || answer === undefined) return null;
      const user = field(answer, "user");
      const at = field(answer, "at");
      if (typeof user !== "string" || typeof at !== "string") {
        throw new Unreadable(`${path} answered an answer with no user and time`);
      }
      return { user, at: rfc3339(Date.parse(at)) };
    },
    async doneAt(url) {
      const github = GITHUB_ITEM.exec(url);
      if (github !== null) {
        const path = `repos/${github[1]}/${github[2]}/issues/${github[3]}`;
        const body = await bodyOrMissing(gh, path, "github");
        if (body === null) return null;
        const merged = field(field(body, "pull_request"), "merged_at");
        if (typeof merged === "string") return rfc3339(Date.parse(merged));
        const state = field(body, "state");
        const closed = field(body, "closed_at");
        if (state === "open") return null;
        if (state === "closed" && typeof closed === "string") return rfc3339(Date.parse(closed));
        throw new Unreadable(`${path} answered no open state and no closed_at`);
      }
      const key = issueKey(url);
      if (key === null) return null;
      const path = `/api/v1/issues/${key}`;
      const body = await bodyOrMissing(get, path, "dispatch");
      if (body === null) return null;
      const status = field(body, "status");
      const closed = field(body, "closed_at");
      if (typeof status !== "string") throw new Unreadable(`${path} answered no status`);
      if (status !== "done") return null;
      if (typeof closed !== "string") throw new Unreadable(`${path} is done with no closed_at`);
      return rfc3339(Date.parse(closed));
    },
  };
}

interface Read {
  version: RecordVersion;
  front: Record<string, unknown>;
  sources: string[];
}

function readVersion(version: RecordVersion): Read | null {
  let front: Record<string, unknown>;
  try {
    front = recordFacts(version.text).front;
  } catch (error) {
    if (error instanceof RecordTextError) return null;
    throw error;
  }
  // Two claims may cite one source; it is one piece of evidence.
  const sources = [
    ...new Set(
      [front.source, ...listField(front, "quotes").map((quote) => field(quote, "source"))].filter(
        (s): s is string => typeof s === "string"
      )
    ),
  ];
  return { version, front, sources };
}

function isOpen(front: Record<string, unknown>): boolean {
  return OPEN_STATUSES.includes(stringField(front, "status"));
}

function isOwner(author: string, who: OwnerNames): boolean {
  const name = author.trim().toLowerCase();
  return [who.person, who.github, who.email].some((n) => n !== "" && n.toLowerCase() === name);
}

/**
 * What later happened to a record, from its versions oldest first. A span is clamped to the time
 * the record became the owner's open item, and a span that ends before it begins is no outcome.
 * No span ends after the version before the one that shows the outcome: ctx can date a source
 * after the commit that cites it (a document's last edit, an event's start), and a later cut would
 * pick a version of the record that already shows the outcome.
 */
export async function outcomeEvents(
  path: string,
  versions: readonly RecordVersion[],
  who: OwnerNames,
  facts: DatedFacts
): Promise<RecordOutcomes> {
  const events: OutcomeEvent[] = [];
  const undated: UndatedOutcome[] = [];
  const reads = versions.map(readVersion).filter((r): r is Read => r !== null);
  let start: number | null = null;
  for (let i = 0; i + 1 < reads.length; i += 1) {
    const v = reads[i] as Read;
    const w = reads[i + 1] as Read;
    if (!isOpen(v.front) || !(ownsIt(v.front, who.person) || waitsOnIt(v.front, who.person))) {
      start = null;
      continue;
    }
    const begin: number = start ?? Date.parse(v.version.at);
    start = begin;
    if (w.version.session?.startsWith(PROXY_SESSION)) continue;

    let happened = false;
    const end = Date.parse(w.version.at) - SECOND;
    const add = (outcome: Outcome, from: number, cut: number, evidence: string): void => {
      happened = true;
      const clamped = Math.max(from, begin);
      const capped = Math.min(cut, end);
      if (clamped > capped) return;
      events.push({
        path,
        outcome,
        from: rfc3339(clamped),
        cut: rfc3339(capped),
        at: w.version.at,
        commit: w.version.commit,
        evidence: [evidence],
      });
    };
    const noDate = (evidence: string[]): void => {
      undated.push({
        path,
        from: rfc3339(begin),
        at: w.version.at,
        commit: w.version.commit,
        evidence,
      });
    };
    const added = w.sources.filter((source) => !v.sources.includes(source));

    if (!isOpen(w.front)) {
      // Each dated source `w` adds: when it settled the record, and the act it shows was needed
      // before then (`ask` for the owner's answer, `hand_on` for another's, none for a done link).
      const settling: {
        source: string;
        at: number;
        before: Extract<Outcome, "ask" | "hand_on"> | null;
      }[] = [];
      for (const source of added) {
        if (ASK_ID.test(source)) {
          const answer = await facts.answer(source);
          if (answer === null) noDate([source]);
          else {
            const own = answer.user.toLowerCase() === who.email.toLowerCase();
            settling.push({ source, at: Date.parse(answer.at), before: own ? "ask" : "hand_on" });
          }
        } else if (/^(?:https?|dispatch):\/\//.test(source)) {
          const done = await facts.doneAt(source);
          if (done === null) noDate([source]);
          else settling.push({ source, at: Date.parse(done), before: null });
        } else {
          const message = await facts.message(source);
          if (message === null) noDate([source]);
          else {
            const own = isOwner(message.author, who);
            settling.push({ source, at: Date.parse(message.ts), before: own ? "ask" : "hand_on" });
          }
        }
      }
      // A verdict is scored against the outcome in force at its time. The record is settled from
      // its first dated source on, so from then `close` is in force and no ask or hand_on span
      // reaches past it. Before then the act in force is the one the first answer shows: an answer
      // after it (another person's after the owner's, or the owner's after another's) came when
      // the record was already settled, so it gives no ask or hand_on.
      const settled = Math.min(...settling.map((s) => s.at));
      const firstAnswer = Math.min(...settling.flatMap((s) => (s.before === null ? [] : [s.at])));
      for (const { source, at, before } of settling) {
        if (before !== null && at === firstAnswer) add(before, begin, settled - SECOND, source);
        add("close", at, end, source);
      }
    }

    const tracked = stringsField(v.front, "tracked_by");
    for (const url of stringsField(w.front, "tracked_by")) {
      if (tracked.includes(url) || issueKey(url) === null) continue;
      const issue = await facts.issueAt(url, rfc3339(end));
      if (issue === null) noDate([url]);
      else if (issue.open) add("link", Date.parse(issue.created_at), end, url);
    }

    const ownerMoved =
      ownsIt(v.front, who.person) &&
      !ownsIt(w.front, who.person) &&
      // `unassigned` names no one, so an owner moving to it hands the record to no one.
      namesOf(w.front, "owner").some(
        (name) => !["", "unassigned"].includes(name.trim().toLowerCase())
      );
    const waitMoved =
      waitsOnIt(v.front, who.person) &&
      !waitsOnIt(w.front, who.person) &&
      namesOf(w.front, "waiting_on").some((name) => !namesOf(v.front, "waiting_on").includes(name));
    if (isOpen(w.front) && (ownerMoved || waitMoved)) {
      let dated = false;
      for (const source of added) {
        if (/^(?:https?|dispatch):\/\//.test(source)) continue;
        const message = await facts.message(source);
        if (message === null) continue;
        add("hand_on", begin, Date.parse(message.ts) - SECOND, source);
        dated = true;
        break;
      }
      if (!dated) noDate(added);
    }

    if (happened) start = null;
  }
  return { events, undated };
}

/** The final shadow entries made within `window`, both ends included. */
export function shadowVerdicts(
  entries: readonly GraphEntry[],
  window: { from: string; to: string }
): GraphEntry[] {
  return entries.filter(
    (e) =>
      e.state === "final" &&
      e.mode === "shadow" &&
      e.verdict !== null &&
      Date.parse(e.at) >= Date.parse(window.from) &&
      Date.parse(e.at) <= Date.parse(window.to)
  );
}

/**
 * The outcome a verdict is scored against: the event of its record whose span holds the verdict
 * and that showed within 7 days after it, the earliest cut first; null when there is none. Each
 * ask and hand_on span ends before its record was settled (`outcomeEvents`), so a verdict made
 * after that is never scored against one.
 */
export function outcomeOf(entry: GraphEntry, events: readonly OutcomeEvent[]): OutcomeEvent | null {
  const at = Date.parse(entry.at);
  const holding = events
    .filter(
      (e) =>
        Date.parse(e.from) <= at &&
        at <= Date.parse(e.cut) &&
        Date.parse(e.at) >= at &&
        Date.parse(e.at) - at <= OUTCOME_WINDOW_MS
    )
    .sort((a, b) => Date.parse(a.cut) - Date.parse(b.cut));
  return holding[0] ?? null;
}

/**
 * An outcome with no date that may be the verdict's: one shown within 7 days after the verdict,
 * whose record was the owner's open item at the verdict, the earliest shown first. It stands only
 * where no dated event holds the verdict: a dated outcome is scored, one with no date is not known.
 */
export function undatedOf(
  entry: GraphEntry,
  undated: readonly UndatedOutcome[]
): UndatedOutcome | null {
  const at = Date.parse(entry.at);
  const holding = undated
    .filter(
      (u) =>
        Date.parse(u.from) <= at &&
        Date.parse(u.at) >= at &&
        Date.parse(u.at) - at <= OUTCOME_WINDOW_MS
    )
    .sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
  return holding[0] ?? null;
}

/**
 * A shadow verdict and its outcome; else the outcome with no date that may be its; else why its
 * record's outcome cannot be read.
 */
export interface VerdictOutcome {
  entry: GraphEntry;
  event: OutcomeEvent | null;
  undated: UndatedOutcome | null;
  unreadable: string | null;
}

export async function verdictOutcomes(
  entries: readonly GraphEntry[],
  outcomesOf: (path: string) => Promise<RecordOutcomes>,
  window: { from: string; to: string }
): Promise<VerdictOutcome[]> {
  const rows: VerdictOutcome[] = [];
  for (const entry of shadowVerdicts(entries, window)) {
    try {
      const { events, undated } = await outcomesOf(entry.item);
      const event = outcomeOf(entry, events);
      rows.push({
        entry,
        event,
        undated: event === null ? undatedOf(entry, undated) : null,
        unreadable: null,
      });
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      rows.push({ entry, event: null, undated: null, unreadable: error.message });
    }
  }
  return rows;
}

/**
 * Agreed of total by verdict; a record that cannot be read, and an outcome with no date, each count
 * apart from a verdict with no outcome.
 */
export function agreementOf(rows: readonly VerdictOutcome[]): OutcomeReading {
  const reading: OutcomeReading = {
    agreed: 0,
    total: 0,
    byVerdict: {
      close: { agreed: 0, total: 0 },
      link: { agreed: 0, total: 0 },
      hand_on: { agreed: 0, total: 0 },
      ask: { agreed: 0, total: 0 },
    },
    none: 0,
    undated: 0,
    unreadable: 0,
  };
  for (const { entry, event, undated, unreadable } of rows) {
    if (unreadable !== null) {
      reading.unreadable += 1;
      continue;
    }
    if (event === null && undated !== null) {
      reading.undated += 1;
      continue;
    }
    if (event === null || entry.verdict === null) {
      reading.none += 1;
      continue;
    }
    const agreed = entry.verdict === event.outcome ? 1 : 0;
    reading.total += 1;
    reading.agreed += agreed;
    reading.byVerdict[entry.verdict].total += 1;
    reading.byVerdict[entry.verdict].agreed += agreed;
  }
  return reading;
}

export async function outcomeAgreement(
  entries: readonly GraphEntry[],
  outcomesOf: (path: string) => Promise<RecordOutcomes>,
  window: { from: string; to: string }
): Promise<OutcomeReading> {
  return agreementOf(await verdictOutcomes(entries, outcomesOf, window));
}

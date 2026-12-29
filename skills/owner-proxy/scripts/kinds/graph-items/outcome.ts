import { field, listField, stringField, stringsField } from "../../lib/json.ts";
import { RecordTextError, recordFacts } from "./frontmatter.ts";
import { namesOf, ownsIt, waitsOnIt } from "./roles.ts";
import { ASK_ID, issueKey } from "./outcome-facts.ts";
import { rfc3339 } from "./outcome-history.ts";

export type Outcome = "close" | "link" | "hand_on" | "ask";
export const OUTCOMES: readonly Outcome[] = ["close", "link", "hand_on", "ask"];

export interface RecordVersion {
  commit: string;
  at: string;
  session: string | null;
  text: string;
}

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

export interface DatedFacts {
  message(pointer: string): Promise<{ ts: string; author: string } | null>;
  issueAt(url: string, at: string): Promise<{ open: boolean; created_at: string } | null>;
  answer(ref: string): Promise<{ user: string; at: string } | null>;
  doneAt(url: string): Promise<string | null>;
}

export interface OutcomeEvent {
  path: string;
  outcome: Outcome;
  from: string;
  cut: string;
  at: string;
  commit: string;
  evidence: string[];
}

export interface UndatedOutcome {
  path: string;
  from: string;
  at: string;
  commit: string;
  evidence: string[];
}

export interface RecordOutcomes {
  events: OutcomeEvent[];
  undated: UndatedOutcome[];
}

const OPEN_STATUSES = ["open", "deferred", "proposed"];
const PROXY_SESSION = "owner-proxy.graph_items.";
const SECOND = 1000;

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

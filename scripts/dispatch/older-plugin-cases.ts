import { readFile } from "node:fs/promises";
import { parseArgs } from "node:util";
import { SQL } from "bun";
import { countBefore } from "./older-plugin-cases/count-before.ts";
import { countDirectPosts } from "./older-plugin-cases/direct-posts.ts";
import {
  DATABASE_VARIABLE,
  readComments,
  readDirectPosts,
  readEvents,
} from "./older-plugin-cases/dispatch-records.ts";
import { grouped } from "./older-plugin-cases/grouped.ts";
import { type Report, renderReport, windowReport } from "./older-plugin-cases/report.ts";
import {
  namesBySession,
  type Pair,
  pairsOf,
  type WindowCount,
  type WindowInput,
} from "./older-plugin-cases/rule.ts";
import { parseSessionList, sessionLists } from "./older-plugin-cases/session-lists.ts";
import {
  readAgain,
  readSessions,
  SESSIONS_AT_A_TIME,
  type TranscriptSource,
  transcriptStore,
} from "./older-plugin-cases/transcripts.ts";
import type { TurnAfter } from "./older-plugin-cases/turns.ts";
import { dayWindow, type TimeWindow } from "./older-plugin-cases/windows.ts";

export interface Options {
  readonly releaseAt: string;
  readonly countedAt: string;
  readonly after: TimeWindow;
  readonly before: string;
  readonly attached: readonly string[];
  readonly now: readonly string[];
  readonly saved: readonly string[];
  readonly json: boolean;
}

function instant(value: string | undefined, flag: string): string {
  if (value === undefined || !/^\d{4}-\d{2}-\d{2}T.*Z$/.test(value) || !Date.parse(value)) {
    throw new Error(`--${flag} takes a UTC time such as 2026-12-28T10:00:00Z`);
  }
  return new Date(value).toISOString();
}

function parseArguments(argv: readonly string[]): Options {
  const { values } = parseArgs({
    args: [...argv],
    options: {
      "release-at": { type: "string" },
      day: { type: "string" },
      from: { type: "string" },
      to: { type: "string" },
      before: { type: "string" },
      "sessions-attached": { type: "string", multiple: true },
      "sessions-now": { type: "string", multiple: true },
      "sessions-saved": { type: "string", multiple: true },
      "counted-at": { type: "string" },
      json: { type: "boolean" },
    },
    strict: true,
  });
  const releaseAt = instant(values["release-at"], "release-at");
  if (values.day !== undefined && (values.from !== undefined || values.to !== undefined)) {
    throw new Error("--day and --from with --to are two ways to give one window: give one");
  }
  const window =
    values.day === undefined
      ? { from: instant(values.from, "from"), to: instant(values.to, "to") }
      : dayWindow(values.day);
  if (window.from >= window.to) throw new Error("the window ends before it starts");
  if (window.to <= releaseAt) {
    throw new Error(
      "the window ends before the release: only a file of --before counts such a day"
    );
  }
  const attached = values["sessions-attached"] ?? [];
  if (attached.length === 0) {
    throw new Error("a count needs --sessions-attached, one for each hub");
  }
  const { before } = values;
  if (before === undefined) {
    throw new Error("a count needs --before, the JSON of a count of a day before the release");
  }
  return {
    releaseAt,
    countedAt: instant(values["counted-at"] ?? new Date().toISOString(), "counted-at"),
    after: { from: max(window.from, releaseAt), to: window.to },
    before,
    attached,
    now: values["sessions-now"] ?? [],
    saved: values["sessions-saved"] ?? [],
    json: values.json === true,
  };
}

const max = (left: string, right: string): string => (left > right ? left : right);

async function readLists(paths: readonly string[]) {
  const texts = await Promise.all(paths.map((path) => readFile(path, "utf8")));
  return texts.flatMap(parseSessionList);
}

export async function countWindow(
  source: TranscriptSource,
  from: string,
  input: Omit<WindowInput, "stored">
): Promise<WindowCount> {
  const names = namesBySession(input.comments);
  const stored = await readSessions(source, names, from);
  const { pairs, ...window } = pairsOf({ ...input, stored });
  const withNoCard = pairs.filter((pair) => pair.cards.length === 0 && pair.session !== undefined);
  const bySession = [...grouped(withNoCard, (pair) => pair.sessionId)];
  const turns = new Map<Pair, TurnAfter[]>();
  for (let start = 0; start < bySession.length; start += SESSIONS_AT_A_TIME) {
    const group = new Map(bySession.slice(start, start + SESSIONS_AT_A_TIME));
    const sessions = [...group.keys()].flatMap((id) => stored.get(id) ?? []);
    for (const [id, again] of await readAgain(source, sessions, names, from)) {
      stored.set(id, again.session);
      for (const pair of group.get(id) ?? []) turns.set(pair, pair.turnsIn(again.conversation));
    }
  }
  return { ...window, pairs: pairs.map((pair) => pair.judged(turns.get(pair))) };
}

export async function count(
  options: Options,
  connect: () => SQL,
  source: TranscriptSource,
  pause: () => Promise<void> = () => Bun.sleep(1000)
): Promise<Report> {
  const lists = sessionLists(
    await readLists(options.attached),
    await readLists(options.now),
    await readLists(options.saved)
  );
  const before = countBefore(await readFile(options.before, "utf8"), options.releaseAt);
  const { after: window } = options;
  const until = max(options.countedAt, window.to);
  const events = await readEvents(connect, window.from, until, pause);
  const comments = await readComments(connect, window, events);
  const posts = await readDirectPosts(connect, window, events);
  return {
    releaseAt: options.releaseAt,
    countedAt: options.countedAt,
    listsReadAtCount: options.now.length > 0,
    after: windowReport(
      window,
      await countWindow(source, window.from, { comments, lists }),
      await countDirectPosts(source, window, { posts, lists })
    ),
    before,
  };
}

async function run(argv: readonly string[]): Promise<string> {
  const options = parseArguments(argv);
  const url = process.env[DATABASE_VARIABLE];
  if (url === undefined || url === "") {
    throw new Error(`${DATABASE_VARIABLE} is not set: it holds the URL of a read-only login`);
  }
  const report = await count(options, () => new SQL(url, { max: 1 }), transcriptStore());
  return options.json ? `${JSON.stringify(report)}\n` : renderReport(report);
}

if (import.meta.main) {
  try {
    process.stdout.write(await run(Bun.argv.slice(2)));
  } catch (error) {
    process.stderr.write(`${error instanceof Error ? error.message : String(error)}\n`);
    process.exit(1);
  }
}

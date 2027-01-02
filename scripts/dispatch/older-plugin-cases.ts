import { readFile } from "node:fs/promises";
import { parseArgs } from "node:util";
import { SQL } from "bun";
import { countDirectPosts } from "./older-plugin-cases/direct-posts.ts";
import {
  DATABASE_VARIABLE,
  readComments,
  readDirectPosts,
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
import { dayWindow, lastWorkingDayBefore, type TimeWindow } from "./older-plugin-cases/windows.ts";

export interface Options {
  readonly releaseAt: string;
  readonly countedAt: string;
  readonly after: TimeWindow | null;
  readonly before: TimeWindow;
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
      "before-day": { type: "string" },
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
  const isBefore = window.to <= releaseAt;
  if (isBefore && values["before-day"] !== undefined) {
    throw new Error("--before-day is for a window after the release, and this one is before it");
  }
  const attached = values["sessions-attached"] ?? [];
  if (!isBefore && attached.length === 0) {
    throw new Error("a count after the release needs --sessions-attached, one for each hub");
  }
  const beforeDay = values["before-day"];
  const before = isBefore
    ? window
    : beforeDay === undefined
      ? lastWorkingDayBefore(releaseAt)
      : dayWindow(beforeDay);
  if (before.to > releaseAt) throw new Error("--before-day is not before the release");
  return {
    releaseAt,
    countedAt: instant(values["counted-at"] ?? new Date().toISOString(), "counted-at"),
    after: isBefore ? null : { from: max(window.from, releaseAt), to: window.to },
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
  source: TranscriptSource
): Promise<Report> {
  const lists = sessionLists(
    await readLists(options.attached),
    await readLists(options.now),
    await readLists(options.saved)
  );
  const read = async (window: TimeWindow, after: boolean) => {
    const comments = await readComments(connect, window, after);
    if (comments.length === 0) {
      throw new Error(
        `Dispatch's database gave no comment that was sent to a session from ${window.from} to ${window.to}, so there is nothing to count. Was the day empty, or can the login in ${DATABASE_VARIABLE} not see the rows?`
      );
    }
    return { window, after, comments, posts: await readDirectPosts(connect, window, after) };
  };
  type Read = Awaited<ReturnType<typeof read>>;
  const readAfter = options.after === null ? null : await read(options.after, true);
  const readBefore = await read(options.before, false);
  const reportOf = async ({ window, after, comments, posts }: Read) =>
    windowReport(
      window,
      await countWindow(source, window.from, { comments, lists, after }),
      await countDirectPosts(source, window, { posts, lists, after })
    );
  return {
    releaseAt: options.releaseAt,
    countedAt: options.countedAt,
    listsReadAtCount: options.now.length > 0,
    after: readAfter && (await reportOf(readAfter)),
    before: await reportOf(readBefore),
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

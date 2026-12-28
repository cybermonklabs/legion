import { afterEach, expect, jest, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import type { TranscriptSources } from "@legion/contracts";
import type { HostSessionFiles, SessionContext } from "@legion/pi-shared/pi-types";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { createTranscriptSources, TRANSCRIPT_SOURCES_WAIT_MS } from "./transcript-sources";

const root = temporaryDirectory("transcript-sources");
const bucket = (name: string): string => path.join(root, name);

afterEach(() => {
  jest.useRealTimers();
});

interface Header {
  readonly id: string;
  readonly parentSession?: string;
}

function fileOf(id: string, project = "project"): string {
  return path.join(bucket(project), `2026-12-28T00-00-00-000Z_${id}.jsonl`);
}

function saved(header: Header, project = "project"): string {
  const file = fileOf(header.id, project);
  mkdirSync(path.dirname(file), { recursive: true });
  const record = { type: "session", version: 3, timestamp: "2026-12-28T00:00:00.000Z", cwd: root };
  writeFileSync(file, `${JSON.stringify({ ...record, ...header })}\n`);
  return file;
}

const files: HostSessionFiles = {
  readSessionInfo: async (file) => {
    try {
      const header = JSON.parse(readFileSync(file, "utf8").split("\n", 1)[0] ?? "");
      return { id: header.id, parentSessionPath: header.parentSession };
    } catch {
      return undefined;
    }
  },
  findSessionFiles: async (id, sessionsRoot) =>
    sessionsRoot === undefined
      ? []
      : [...new Bun.Glob(`*/*_${id}*.jsonl`).scanSync({ absolute: true, cwd: sessionsRoot })],
};

function manager(
  header: Header | null | undefined,
  options: { readonly file?: string; readonly entries?: readonly unknown[] } = {}
): SessionContext["sessionManager"] {
  const id = header?.id ?? "unread";
  return {
    ensureOnDisk: async () => undefined,
    getEntries: () => options.entries ?? [],
    getSessionFile: () => options.file,
    getSessionId: () => id,
    ...(header === undefined ? {} : { getHeader: () => header }),
  };
}

async function sourcesOf(
  header: Header | null | undefined,
  options: Parameters<typeof manager>[1] = {},
  hostFiles: () => HostSessionFiles | undefined = () => files
): Promise<{ readonly first: TranscriptSources; readonly read: TranscriptSources }> {
  const session = manager(header, options);
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: hostFiles,
    session: () => session,
  });
  const first = sources.current(session.getSessionId());
  await sources.reading();
  return { first, read: sources.current(session.getSessionId()) };
}

test("a session whose header names no parent comes from none", async () => {
  const file = saved({ id: "root" });
  expect((await sourcesOf({ id: "root" }, { file })).read).toEqual({ kind: "none" });
});

test("a chain of forks names each session, by the id or the path that each header holds", async () => {
  saved({ id: "grandparent" });
  const parent = saved({ id: "parent", parentSession: "grandparent" }, "another-project");
  const file = saved({ id: "fork", parentSession: parent });
  const { first, read } = await sourcesOf({ id: "fork", parentSession: parent }, { file });
  expect(read).toEqual({ kind: "sessions", sessions: ["parent", "grandparent"] });
  expect(first).toEqual({ kind: "incomplete", sessions: ["parent"] });
});

test("a parent whose header cannot be read is named, and the list says that it may lack some", async () => {
  const incomplete: TranscriptSources = { kind: "incomplete", sessions: ["gone"] };
  for (const parentSession of ["gone", fileOf("gone")]) {
    const file = saved({ id: "orphan", parentSession });
    expect((await sourcesOf({ id: "orphan", parentSession }, { file })).read).toEqual(incomplete);
  }
  saved({ id: "middle", parentSession: "gone" });
  const file = saved({ id: "leaf", parentSession: "middle" });
  expect((await sourcesOf({ id: "leaf", parentSession: "middle" }, { file })).read).toEqual({
    kind: "incomplete",
    sessions: ["middle", "gone"],
  });
});

test("a path that holds no id names nothing, and is no transcript from none", async () => {
  const parentSession = path.join(root, "imported.jsonl");
  expect((await sourcesOf({ id: "fork", parentSession })).read).toEqual({
    kind: "incomplete",
    sessions: [],
  });
});

test("a host that shows no header, or serves no way to read another session's, cannot tell", async () => {
  for (const header of [undefined, null]) {
    expect((await sourcesOf(header)).read).toEqual({ kind: "incomplete", sessions: [] });
  }
  saved({ id: "root" });
  expect(
    (await sourcesOf({ id: "fork", parentSession: "root" }, {}, () => undefined)).read
  ).toEqual({ kind: "incomplete", sessions: ["root"] });
});

test("headers that name each other end the chain as a list that may lack some", async () => {
  saved({ id: "one", parentSession: "two" });
  const file = saved({ id: "two", parentSession: "one" });
  expect((await sourcesOf({ id: "two", parentSession: "one" }, { file })).read).toEqual({
    kind: "incomplete",
    sessions: ["one"],
  });
});

test("a chain past the bound is read no further, and is no complete list", async () => {
  const chain = Array.from({ length: 130 }, (_, index) => `link-${index + 1_000}`);
  for (const [index, id] of chain.entries()) {
    const parentSession = chain[index + 1];
    saved({ id, ...(parentSession === undefined ? {} : { parentSession }) });
  }
  let reads = 0;
  const counting: HostSessionFiles = {
    ...files,
    readSessionInfo: (file) => {
      reads += 1;
      return files.readSessionInfo(file);
    },
  };
  const { read } = await sourcesOf(
    { id: "link-1000", parentSession: "link-1001" },
    { file: fileOf("link-1000") },
    () => counting
  );
  expect(read).toEqual({ kind: "incomplete", sessions: chain.slice(1, 101) });
  expect(reads).toBe(101);
});

test("a session that the host imported from another agent names that one's session, and cannot tell what it came from", async () => {
  const entries = [
    { type: "message", id: "e1" },
    {
      type: "custom",
      customType: "foreign_session_import",
      data: { source: "claude", sourceId: "claude-session", sourcePath: "/x/claude-session.jsonl" },
    },
  ];
  const file = saved({ id: "imported" });
  expect((await sourcesOf({ id: "imported" }, { entries, file })).read).toEqual({
    kind: "incomplete",
    sessions: ["claude-session"],
  });
});

test("a session that the host keeps in memory cannot tell until the host says how it began: a branch names the session it left", async () => {
  saved({ id: "root" });
  let session = manager({ id: "unsaved", parentSession: "root" });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => ({
      ...files,
      findSessionFiles: (id) => files.findSessionFiles(id, root),
    }),
    session: () => session,
  });
  await sources.reading();

  session = manager({ id: "branch" });
  expect(sources.current("branch")).toEqual({
    kind: "incomplete",
    sessions: ["unsaved", "root"],
  });
  sources.moved(true);
  expect(sources.current("branch")).toEqual({ kind: "sessions", sessions: ["unsaved", "root"] });

  session = manager({ id: "fresh" });
  sources.moved(false);
  expect(sources.current("fresh")).toEqual({ kind: "none" });
});

test("a parent that moved after the fork is found by the id in the path that names it", async () => {
  saved({ id: "root" });
  saved({ id: "traveller", parentSession: "root" }, "new-place");
  const parentSession = fileOf("traveller", "old-place");
  const file = saved({ id: "fork", parentSession });
  expect((await sourcesOf({ id: "fork", parentSession }, { file })).read).toEqual({
    kind: "sessions",
    sessions: ["traveller", "root"],
  });
});

test("a registration waits no longer than a second for a store that does not answer, and once only", async () => {
  jest.useFakeTimers();
  const answers: (() => void)[] = [];
  const changes: TranscriptSources[] = [];
  const fork = manager({ id: "fork", parentSession: "slow" });
  let session = fork;
  const sources = createTranscriptSources({
    changed: () => changes.push(sources.current("fork")),
    files: () => ({
      findSessionFiles: async () => ["/slow"],
      readSessionInfo: () =>
        new Promise((resolve) => {
          answers.push(() => resolve({ id: "slow" }));
        }),
    }),
    session: () => session,
  });
  let waited = false;
  const waiting = sources.reading()?.then(() => {
    waited = true;
  });
  jest.advanceTimersByTime(TRANSCRIPT_SOURCES_WAIT_MS - 1);
  await Promise.resolve();
  expect(waited).toBe(false);
  jest.advanceTimersByTime(1);
  await waiting;
  expect(sources.reading()).toBeUndefined();
  expect(sources.current("fork")).toEqual({ kind: "incomplete", sessions: ["slow"] });

  session = manager({ id: "other" });
  expect(sources.reading()).toBeUndefined();
  session = fork;
  expect(sources.reading()).toBeUndefined();
  expect(sources.current("fork")).toEqual({ kind: "incomplete", sessions: ["slow"] });
  jest.useRealTimers();

  await until("the read of the visit after the return", () => answers.length === 2);
  for (const answer of answers) answer();
  await until("the change of the sources", () => changes.length > 0);
  expect(changes).toEqual([{ kind: "sessions", sessions: ["slow"] }]);
});

test("a parent that could not be read is asked for again at the next registration", async () => {
  const session = manager(
    { id: "fork", parentSession: "late" },
    { file: saved({ id: "fork", parentSession: "late" }) }
  );
  const changes: TranscriptSources[] = [];
  const sources = createTranscriptSources({
    changed: () => changes.push(sources.current("fork")),
    files: () => files,
    session: () => session,
  });
  await sources.reading();
  expect(sources.current("fork")).toEqual({ kind: "incomplete", sessions: ["late"] });

  saved({ id: "late" });
  expect(sources.reading()).toBeUndefined();
  await until("the change of the sources", () => changes.length > 0);
  expect(changes).toEqual([{ kind: "sessions", sessions: ["late"] }]);
});

test("a parent that stays unreadable is looked for at three registrations, and no more", async () => {
  const session = manager({ id: "fork", parentSession: "gone" }, { file: fileOf("fork") });
  let looks = 0;
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => ({
      ...files,
      findSessionFiles: async (_id, root) => {
        if (root === undefined) looks += 1;
        return [];
      },
    }),
    session: () => session,
  });
  await sources.reading();
  for (let registration = 2; registration <= 6; registration += 1) {
    void sources.reading();
    await new Promise((resolve) => setImmediate(resolve));
  }
  expect(looks).toBe(3);
  expect(sources.current("fork")).toEqual({ kind: "incomplete", sessions: ["gone"] });
});

test("a fork of a session whose sources are known names them at once, without a read", async () => {
  saved({ id: "root" });
  const parent = saved({ id: "parent", parentSession: "root" });
  let session = manager({ id: "parent", parentSession: "root" }, { file: parent });
  let reads = 0;
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => ({
      ...files,
      readSessionInfo: (file) => {
        reads += 1;
        return files.readSessionInfo(file);
      },
    }),
    session: () => session,
  });
  await sources.reading();
  const before = reads;

  session = manager({ id: "fork", parentSession: parent }, { file: fileOf("fork") });
  expect(sources.reading()).toBeUndefined();
  expect(sources.current("fork")).toEqual({ kind: "sessions", sessions: ["parent", "root"] });
  expect(reads).toBe(before);
});

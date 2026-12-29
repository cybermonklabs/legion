import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { appendFileSync, mkdirSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { type TranscriptSources, UNKNOWN_TRANSCRIPT_SOURCES } from "@legion/contracts";
import type { HostSessionFiles, SessionContext } from "@legion/pi-shared/pi-types";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { createTranscriptSources, TRANSCRIPT_SOURCES_WAIT_MS } from "./transcript-sources";

const temporary = temporaryDirectories("transcript-sources");
let root = "";
const bucket = (name: string): string => path.join(root, name);

beforeEach(() => {
  root = temporary();
});

afterEach(() => {
  jest.useRealTimers();
});

interface Header {
  readonly id: string;
  readonly parentSession?: unknown;
  readonly additionalDirectories?: readonly string[];
}

function fileOf(id: string, project = "project"): string {
  return path.join(bucket(project), `2026-12-28T00-00-00-000Z_${id}.jsonl`);
}

function lines(...rows: readonly object[]): string {
  return rows.map((row) => `${JSON.stringify(row)}\n`).join("");
}

function headerLine(header: Header): object {
  const record = { type: "session", version: 3, timestamp: "2026-12-28T00:00:00.000Z", cwd: root };
  return { ...record, ...header };
}

function saved(header: Header, project = "project", ...entries: readonly object[]): string {
  const file = fileOf(header.id, project);
  mkdirSync(path.dirname(file), { recursive: true });
  const title = { type: "title", v: 1, title: "", updatedAt: "2026-12-28T00:00:00.000Z", pad: " " };
  writeFileSync(file, lines(title, headerLine(header), ...entries));
  return file;
}

const said = (text: string): object => ({
  type: "message",
  message: { role: "user", content: [{ type: "text", text }] },
});

const imported = {
  type: "custom",
  customType: "foreign_session_import",
  data: { source: "claude", sourceId: "claude-session", sourcePath: "/x/claude-session.jsonl" },
};

const files: HostSessionFiles = {
  findSessionFiles: async (id, sessionsRoot) =>
    sessionsRoot === undefined
      ? []
      : [...new Bun.Glob(`*/*_${id}*.jsonl`).scanSync({ absolute: true, cwd: sessionsRoot })],
};

type Manager = SessionContext["sessionManager"];

interface Kept {
  readonly file?: string;
  readonly entries?: readonly unknown[];
  /** How many records the host says that it left out as it read the session. */
  readonly skipped?: number;
}

function manager(header: Header | null | undefined, options: Kept = {}): Manager {
  const id = header?.id ?? "unread";
  const shown = header && headerLine(header);
  return {
    ensureOnDisk: async () => undefined,
    getEntries: () => options.entries ?? [],
    getSessionFile: () => options.file,
    getSessionId: () => id,
    ...(options.skipped === undefined ? {} : { loadedMalformedRecords: options.skipped }),
    ...(shown === undefined
      ? {}
      : { getHeader: () => shown as { readonly parentSession?: string } | null }),
  };
}

async function sourcesOf(
  header: Header | null | undefined,
  options: Kept = {},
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
  writeFileSync(parentSession, lines(headerLine({ id: "parent" })));
  const file = saved({ id: "fork", parentSession });
  expect((await sourcesOf({ id: "fork", parentSession }, { file })).read).toEqual({
    kind: "incomplete",
    sessions: [],
  });
});

test("a host that shows no header, or serves no way to read another session's, cannot tell", async () => {
  for (const header of [undefined, null]) {
    expect((await sourcesOf(header)).read).toEqual({ kind: "incomplete", sessions: [] });
  }
  saved({ id: "root" });
  const fork = { id: "fork", parentSession: "root" };
  expect((await sourcesOf(fork, { file: saved(fork) }, () => undefined)).read).toEqual({
    kind: "incomplete",
    sessions: ["root"],
  });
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
  let searches = 0;
  const counting: HostSessionFiles = {
    findSessionFiles: (id, sessionsRoot) => {
      searches += 1;
      return files.findSessionFiles(id, sessionsRoot);
    },
  };
  const session = manager(
    { id: "link-1000", parentSession: "link-1001" },
    { file: fileOf("link-1000") }
  );
  const read = Promise.withResolvers<void>();
  const sources = createTranscriptSources({
    changed: () => read.resolve(),
    files: () => counting,
    session: () => session,
  });
  sources.current("link-1000");
  await read.promise;
  expect(sources.current("link-1000")).toEqual({
    kind: "incomplete",
    sessions: chain.slice(1, 101),
  });
  expect(searches).toBe(100);
});

test("a session that the host imported from another agent names that one's session, and cannot tell what it came from", async () => {
  const file = saved({ id: "imported" }, "project", said("Its question"), imported);
  expect((await sourcesOf({ id: "imported" }, { file })).read).toEqual({
    kind: "incomplete",
    sessions: ["claude-session"],
  });
});

const CHAIN: TranscriptSources = { kind: "sessions", sessions: ["parent", "root"] };
const NAMED: TranscriptSources = { kind: "incomplete", sessions: ["parent", "root"] };
const PARENT_ALONE: TranscriptSources = { kind: "incomplete", sessions: ["parent"] };
const IMPORTED: TranscriptSources = {
  kind: "incomplete",
  sessions: ["parent", "root", "claude-session"],
};
const MIB = 1 << 20;

/** Fills a file so that the import entry's name lies across a border of the reads of 1 MiB. */
function acrossTheBorder(file: string): void {
  const begin = Bun.file(file).size + lines(said("")).length;
  const name = lines(imported).indexOf("foreign_session_import");
  appendFileSync(file, lines(said("y".repeat(MIB - begin - name - 8)), imported));
}

test.each<[string, TranscriptSources, (parent: string, root: string, fork: string) => void]>([
  ["is whole", CHAIN, () => undefined],
  [
    "has a header far longer than the host's own reader reads",
    CHAIN,
    () => {
      const additionalDirectories = Array.from(
        { length: 1_500 },
        (_, at) => `/work/directory-${at}`
      );
      saved({ id: "parent", additionalDirectories, parentSession: "root" });
    },
  ],
  [
    "only speaks of an import",
    CHAIN,
    (parent) => appendFileSync(parent, lines(said(JSON.stringify(imported)))),
  ],
  [
    "holds an import entry in the parent's file",
    { kind: "incomplete", sessions: ["parent", "claude-session", "root"] },
    (parent) => appendFileSync(parent, lines(said("x".repeat(3 * MIB)), imported, said("more"))),
  ],
  [
    "holds an import entry across two reads of the last file",
    IMPORTED,
    (_, last) => acrossTheBorder(last),
  ],
  [
    "holds an import entry that cannot be parsed",
    NAMED,
    (_, last) => appendFileSync(last, JSON.stringify(imported).slice(0, -20)),
  ],
  [
    "holds another session at the parent's path",
    PARENT_ALONE,
    (parent) => writeFileSync(parent, lines(headerLine({ id: "other" }))),
  ],
  [
    "finds the parent's id in two files",
    PARENT_ALONE,
    (parent) => {
      writeFileSync(parent, lines(headerLine({ id: "other" })));
      for (const project of ["copied-to", "copied-again"]) {
        saved({ id: "parent", parentSession: "root" }, project);
      }
    },
  ],
  [
    "has a cut header",
    PARENT_ALONE,
    (parent) => writeFileSync(parent, '{"type":"session","id":"par'),
  ],
  [
    "has a header whose parent is no text",
    NAMED,
    (_, last) => writeFileSync(last, lines(headerLine({ id: "root", parentSession: 7 }))),
  ],
  [
    "does not begin with a header",
    NAMED,
    (_, last) => writeFileSync(last, lines(said("first"), headerLine({ id: "root" }))),
  ],
  [
    "holds another session in the session's own file",
    PARENT_ALONE,
    (_parent, _root, fork) => writeFileSync(fork, lines(headerLine({ id: "other" }))),
  ],
])(
  "a chain that %s says that it is whole only where each file proves it",
  async (_chain, sources, change) => {
    const last = saved({ id: "root" });
    const parent = saved({ id: "parent", parentSession: "root" });
    const fork = saved({ id: "fork", parentSession: parent });
    change(parent, last, fork);
    const { read } = await sourcesOf({ id: "fork", parentSession: parent }, { file: fork });
    expect(read).toEqual(sources);
  }
);

const CONTROLS = [{ type: "model_change" }, { type: "thinking_level_change" }];

test.each<[string, TranscriptSources, Header | null, readonly object[]]>([
  ["has no words", { kind: "none" }, { id: "new" }, CONTROLS],
  [
    "holds a plugin's own record",
    { kind: "none" },
    { id: "new" },
    [{ type: "custom", customType: "envoy-followed" }],
  ],
  ["holds a message", UNKNOWN_TRANSCRIPT_SOURCES, { id: "new" }, [...CONTROLS, said("before")]],
  [
    "holds a card",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "new" },
    [{ type: "custom_message", content: "before" }],
  ],
  [
    "holds an entry of a kind that nobody knows",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "new" },
    [{ type: "carried_over" }],
  ],
  ["holds an import entry", UNKNOWN_TRANSCRIPT_SOURCES, { id: "new" }, [imported]],
  [
    "names a parent",
    { kind: "incomplete", sessions: ["before"] },
    { id: "new", parentSession: "before" },
    CONTROLS,
  ],
  ["shows no header", UNKNOWN_TRANSCRIPT_SOURCES, null, []],
])(
  "a session that is not on disk and %s when the plugin sees it begin",
  async (_state, sources, header, entries) => {
    const places: Kept[] = [{}, { file: fileOf("never-written") }, { skipped: 0 }];
    for (const place of places) {
      const session = manager(header, { entries, ...place });
      const reader = createTranscriptSources({
        changed: () => undefined,
        files: () => files,
        session: () => session,
      });
      reader.began(session);
      await reader.reading();
      expect(reader.current(session.getSessionId())).toEqual(sources);
    }
  }
);

test("a session that is not on disk, and that nobody saw begin, cannot tell", async () => {
  expect((await sourcesOf({ id: "unseen" })).read).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
  const file = fileOf("unseen");
  expect((await sourcesOf({ id: "unseen" }, { file })).read).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
});

const WORDS = [...CONTROLS, said("before")];

test.each<[string, TranscriptSources, Header, Kept]>([
  ["was resumed", { kind: "none" }, { id: "kept" }, { entries: WORDS, skipped: 0 }],
  [
    "holds an import entry",
    { kind: "incomplete", sessions: ["claude-session"] },
    { id: "kept" },
    { entries: [...WORDS, imported], skipped: 0 },
  ],
  [
    "holds an import entry that names no session",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    { entries: [...WORDS, { type: "custom", customType: "foreign_session_import" }], skipped: 0 },
  ],
  [
    "has a parent that is on no disk either",
    { kind: "incomplete", sessions: ["gone"] },
    { id: "kept", parentSession: "/sessions/project/2026-12-28T00-00-00-000Z_gone.jsonl" },
    { entries: WORDS, skipped: 0 },
  ],
  [
    "lost a record as the host read it",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    { entries: WORDS, skipped: 1 },
  ],
  [
    "comes from a host that does not count the records it lost",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    { entries: WORDS },
  ],
  [
    "has no entry left, as one that the host has closed",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    { entries: [], skipped: 0 },
  ],
])(
  "a session that the host keeps in a database and that %s is known as far as the host's own list proves it",
  async (_state, sources, header, kept) => {
    const { read } = await sourcesOf(header, { file: fileOf("kept"), ...kept });
    expect(read).toEqual(sources);
  }
);

test("the header of another session proves nothing for the one that the host serves", async () => {
  const other = manager({ id: "other" }, { entries: WORDS, file: fileOf("kept"), skipped: 0 });
  const session: Manager = { ...other, getSessionId: () => "kept" };
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  await sources.reading();
  expect(sources.current("kept")).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
});

test("a fork that the host keeps in a database is whole where its parent's file proves the rest", async () => {
  saved({ id: "root" });
  const parentSession = saved({ id: "parent", parentSession: "root" });
  const kept = { entries: WORDS, file: fileOf("fork"), skipped: 0 };
  expect((await sourcesOf({ id: "fork", parentSession }, kept)).read).toEqual({
    kind: "sessions",
    sessions: ["parent", "root"],
  });
});

test("the host's list is asked for once, and a registration waits for nothing where it proves the whole", async () => {
  for (const [header, entries, kind] of [
    [{ id: "kept" }, WORDS, "none"],
    [{ id: "kept" }, [...WORDS, imported], "incomplete"],
    [{ id: "kept", parentSession: "gone" }, WORDS, "incomplete"],
  ] as const) {
    let lists = 0;
    const session: Manager = {
      ...manager(header, { file: fileOf("kept"), skipped: 0 }),
      getEntries: () => {
        lists += 1;
        return entries;
      },
    };
    const sources = createTranscriptSources({
      changed: () => undefined,
      files: () => files,
      session: () => session,
    });
    const waited = sources.reading();
    if (kind === "none") expect(waited).toBeUndefined();
    await waited;
    for (const _registration of [2, 3, 4]) {
      void sources.reading();
      expect(sources.current("kept").kind).toBe(kind);
      await new Promise((resolve) => setImmediate(resolve));
    }
    expect(lists).toBe(1);
  }
});

test("a list that the host has not read whole is asked for again at the next registration", async () => {
  let read = false;
  const session: Manager = {
    ...manager({ id: "kept" }, { file: fileOf("kept"), skipped: 0 }),
    getEntries: () => {
      if (!read) throw new Error("the entries before the newest compaction are not loaded");
      return WORDS;
    },
  };
  const changes: TranscriptSources[] = [];
  const sources = createTranscriptSources({
    changed: () => changes.push(sources.current("kept")),
    files: () => files,
    session: () => session,
  });
  sources.began(session);
  await sources.reading();
  expect(sources.current("kept")).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);

  read = true;
  void sources.reading();
  expect(changes).toEqual([{ kind: "none" }]);
});

test("a session that is on disk is read, also where the plugin sees it begin", async () => {
  const file = saved({ id: "loaded" }, "project", said("before"), imported);
  const session = manager({ id: "loaded" }, { file });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  sources.began(session);
  await sources.reading();
  expect(sources.current("loaded")).toEqual({ kind: "incomplete", sessions: ["claude-session"] });
});

test("another file under the same id is read for itself", async () => {
  let file = saved({ id: "twice" });
  const session: Manager = { ...manager({ id: "twice" }), getSessionFile: () => file };
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  await sources.reading();
  expect(sources.current("twice")).toEqual({ kind: "none" });

  file = saved({ id: "twice" }, "another-project", said("Its question"), imported);
  expect(sources.current("twice")).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
});

/** What a branch of the session `from` states, where the host keeps both in memory. */
function branchInMemory(from: "began" | "unseen" | undefined): TranscriptSources {
  let session = manager({ id: "unsaved" });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  if (from === "began") sources.began(session);
  if (from !== undefined) sources.current("unsaved");
  session = manager({ id: "branch" }, { entries: [said("before")] });
  sources.branched(session);
  return sources.current("branch");
}

test("a branch of a session that the host keeps in memory is whole only where that one was proven", () => {
  expect(branchInMemory("began")).toEqual({ kind: "sessions", sessions: ["unsaved"] });
  expect(branchInMemory("unseen")).toEqual({ kind: "incomplete", sessions: ["unsaved"] });
  expect(branchInMemory(undefined)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
});

test("a session that the host keeps in memory cannot tell until the host says how it began: a branch names the session it left", async () => {
  const saw = saved({ id: "root" });
  let session = manager({ id: "root" }, { file: saw });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  await sources.reading();
  session = manager({ id: "unsaved", parentSession: "root" });
  expect(sources.current("unsaved")).toEqual({ kind: "sessions", sessions: ["root"] });

  session = manager({ id: "branch" });
  expect(sources.current("branch")).toEqual({
    kind: "incomplete",
    sessions: ["unsaved", "root"],
  });
  sources.branched(session);
  expect(sources.current("branch")).toEqual({ kind: "sessions", sessions: ["unsaved", "root"] });

  session = manager({ id: "fresh" });
  expect(sources.current("fresh").kind).toBe("incomplete");
  sources.began(session);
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
  const asked = Promise.withResolvers<void>();
  const changes: TranscriptSources[] = [];
  const slow = saved({ id: "slow" });
  const header = { id: "fork", parentSession: "slow" };
  const fork = manager(header, { file: saved(header) });
  let session = fork;
  const sources = createTranscriptSources({
    changed: () => changes.push(sources.current("fork")),
    files: () => ({
      findSessionFiles: () => {
        const { promise, resolve } = Promise.withResolvers<readonly string[]>();
        answers.push(() => resolve([slow]));
        asked.resolve();
        return promise;
      },
    }),
    session: () => session,
  });
  let waited = false;
  const waiting = sources.reading()?.then(() => {
    waited = true;
  });
  await asked.promise;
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
  const header = { id: "fork", parentSession: "gone" };
  const session = manager(header, { file: saved(header) });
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
  for (const registration of [2, 3]) {
    void sources.reading();
    await until("the next search", () => looks === registration);
    await Bun.sleep(20);
  }
  for (const _later of [4, 5, 6]) {
    void sources.reading();
    await Bun.sleep(50);
  }
  expect(looks).toBe(3);
  expect(sources.current("fork")).toEqual({ kind: "incomplete", sessions: ["gone"] });
});

test("a fork of a session whose sources are known names them at once, without a read", async () => {
  saved({ id: "root" });
  const parent = saved({ id: "parent", parentSession: "root" });
  let session = manager({ id: "parent", parentSession: "root" }, { file: parent });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  await sources.reading();

  session = manager({ id: "fork", parentSession: parent }, { file: fileOf("fork") });
  expect(sources.reading()).toBeUndefined();
  expect(sources.current("fork")).toEqual({ kind: "sessions", sessions: ["parent", "root"] });
});

test("a session that an import made is read once, since no later look can prove it whole", async () => {
  const header = { id: "fork", parentSession: "imported" };
  const file = saved(header);
  saved({ id: "imported" }, "project", said("Its question"), imported);
  let searches = 0;
  const session = manager(header, { file });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => ({
      findSessionFiles: (id, sessionsRoot) => {
        searches += 1;
        return files.findSessionFiles(id, sessionsRoot);
      },
    }),
    session: () => session,
  });
  for (const _registration of [1, 2, 3]) {
    await sources.reading();
    await Bun.sleep(50);
  }
  expect(sources.current("fork")).toEqual({
    kind: "incomplete",
    sessions: ["imported", "claude-session"],
  });
  expect(searches).toBe(1);
});

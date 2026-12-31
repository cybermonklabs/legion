import { describe, expect, jest, test } from "bun:test";
import { existsSync } from "node:fs";
import path from "node:path";
import { setImmediate } from "node:timers/promises";
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamSubagent,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts";
import { AgentStreamChildren } from "@legion/pi-shared/agent-stream-children";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import { SessionSubagents, SessionWork } from "./agent-stream-work";
import { SubagentTranscripts } from "./subagent-transcripts";

const SESSION = "ses_parent";
const { historyMessages } = AGENT_STREAM_LIMITS;
const PARENT = "/stored-sessions/2026-12-28T20-00-00-000Z_parent.jsonl";

const childKey = (name: string) => path.join(PARENT.replace(/\.jsonl$/u, ""), `${name}.jsonl`);

class StoredSessions {
  readonly #texts = new Map<string, string>();

  write(key: string, text: string): void {
    this.#texts.set(key, text);
  }

  move(from: string, to: string): void {
    const text = this.#texts.get(from);
    if (text === undefined) throw new Error(`Expected a record at ${from}`);
    this.#texts.delete(from);
    this.#texts.set(to, text);
  }

  append(key: string, text: string): void {
    this.#texts.set(key, `${this.#texts.get(key) ?? ""}${text}`);
  }

  readonly readText = async (key: string): Promise<string> => {
    const text = this.#texts.get(key);
    if (text === undefined) throw Object.assign(new Error(`ENOENT: ${key}`), { code: "ENOENT" });
    return text;
  };

  readonly readTextFrom = async (key: string, offset: number, maxBytes?: number) => {
    const bytes = Buffer.from(await this.readText(key), "utf8");
    const end = maxBytes === undefined ? bytes.length : offset + maxBytes;
    return {
      size: bytes.length,
      text: bytes.toString("utf8", Math.min(offset, bytes.length), end),
    };
  };

  wholeTextsOnly(): HostSessionStorage {
    return { readText: this.readText };
  }
}

const header = {
  cwd: "/work",
  id: "child",
  timestamp: "2026-12-28T20:00:00.000Z",
  type: "session",
};

interface MessageEntry {
  readonly id: string;
  readonly message: {
    readonly content: readonly { readonly text: string; readonly type: "text" }[];
    readonly role: "user" | "assistant";
    readonly timestamp: number;
  };
  readonly parentId: string | null;
  readonly timestamp: string;
  readonly type: "message";
}

let written = 1_000;

function entry(
  id: string,
  parentId: string | null,
  role: "user" | "assistant",
  text: string
): MessageEntry {
  written += 1;
  return {
    id,
    message: { content: [{ text, type: "text" }], role, timestamp: written },
    parentId,
    timestamp: new Date(written).toISOString(),
    type: "message",
  };
}

function rowsOf(count: number, prefix = "reply"): MessageEntry[] {
  return [
    entry("e0", null, "user", "Read the relay"),
    ...Array.from({ length: count }, (_, index) =>
      entry(`e${index + 1}`, `e${index}`, "assistant", `${prefix} ${index + 1}`)
    ),
  ];
}

const lines = (entries: readonly unknown[]) =>
  entries.map((each) => `${JSON.stringify(each)}\n`).join("");

const words = (frames: readonly AgentStreamFrame[]) =>
  frames.flatMap((frame) =>
    frame.kind === "message"
      ? frame.message.parts.flatMap((part) => (part.type === "text" ? [part.text] : []))
      : []
  );

async function read(children: AgentStreamChildren, before: string | undefined) {
  if (before === undefined) throw new Error("Expected a cursor");
  const page = await children.history(SESSION, before);
  if (page === undefined) throw new Error(`Expected a page for ${before}`);
  return page;
}

function reader(
  storage: HostSessionStorage | undefined,
  sessionFile: () => string | undefined = () => PARENT
) {
  const transcripts = new SubagentTranscripts({
    sessionFile,
    sources: async () => () => UNKNOWN_TRANSCRIPT_SOURCES,
    storage: () => storage,
  });
  const children = new AgentStreamChildren();
  return {
    children,
    cursor: (key: string) => children.cursor(key, transcripts.source(key)),
    transcripts,
  };
}

function storedChild(name: string, entries: readonly unknown[]) {
  const sessions = new StoredSessions();
  const key = childKey(name);
  sessions.write(key, lines([header, ...entries]));
  return { key, sessions };
}

describe("a subagent's record in the session store", () => {
  test("is read through the store, whose keys need not be files, in pages of the child's own rows, newest first, and the earlier cursor reads the rest", async () => {
    const { key, sessions } = storedChild("Scout", rowsOf(historyMessages + 4));
    expect(existsSync(key)).toBe(false);
    const { children, cursor } = reader(sessions);

    const newest: AgentStreamHistoryPage = await read(children, cursor(key));
    expect(newest.session_id).toBe(SESSION);
    expect(words(newest.frames)).toHaveLength(historyMessages);
    expect(words(newest.frames).at(0)).toBe("reply 5");
    expect(words(newest.frames).at(-1)).toBe(`reply ${historyMessages + 4}`);

    const earlier = await read(children, newest.earlier);
    expect(words(earlier.frames)).toEqual([
      "Read the relay",
      "reply 1",
      "reply 2",
      "reply 3",
      "reply 4",
    ]);
    expect(earlier.earlier).toBeUndefined();
  });

  test("a store that reads only whole texts gives the same rows", async () => {
    const { key, sessions } = storedChild("Scout", rowsOf(2));
    const { children, cursor } = reader(sessions.wholeTextsOnly());
    const before = cursor(key);
    expect(words((await read(children, before)).frames)).toEqual([
      "Read the relay",
      "reply 1",
      "reply 2",
    ]);
    sessions.append(key, lines([entry("e3", "e2", "assistant", "reply 3")]));
    expect(words((await read(children, before)).frames).at(-1)).toBe("reply 3");
  });

  test("a row longer than one read of the store is read whole", async () => {
    const long = "x".repeat(9 * 1024 * 1024);
    const { key, sessions } = storedChild("Scout", [
      ...rowsOf(1),
      entry("e2", "e1", "assistant", long),
      entry("e3", "e2", "assistant", "after it"),
    ]);
    const { children, cursor } = reader(sessions);
    const shown = words((await read(children, cursor(key))).frames);
    expect(shown.at(-1)).toBe("after it");
    expect(shown).toHaveLength(4);
  });

  test("rows the child writes after a read appear on the next read, and a line still being written waits", async () => {
    const { key, sessions } = storedChild("Scout", rowsOf(1));
    const { children, cursor } = reader(sessions);
    const before = cursor(key);
    expect(words((await read(children, before)).frames)).toEqual(["Read the relay", "reply 1"]);

    const [second, third] = [
      entry("e2", "e1", "assistant", "reply 2"),
      entry("e3", "e2", "assistant", "reply 3"),
    ].map((each) => JSON.stringify(each));
    sessions.append(key, `${second}\n${third?.slice(0, 20)}`);
    expect(words((await read(children, before)).frames)).toEqual([
      "Read the relay",
      "reply 1",
      "reply 2",
    ]);

    sessions.append(key, `${third?.slice(20)}\n`);
    expect(words((await read(children, before)).frames).at(-1)).toBe("reply 3");
  });

  test("a record written anew is read from its start, also when the new one is longer", async () => {
    const { key, sessions } = storedChild("Scout", rowsOf(2, "old"));
    const { children, cursor } = reader(sessions);
    const before = cursor(key);
    expect(words((await read(children, before)).frames)).toHaveLength(3);
    sessions.write(key, lines([header, ...rowsOf(5, "new")]));
    expect(words((await read(children, before)).frames)).toEqual([
      "Read the relay",
      "new 1",
      "new 2",
      "new 3",
      "new 4",
      "new 5",
    ]);
  });

  test("an entry off the branch at the end, such as a late usage record, keeps the branch's newest rows", async () => {
    const { key, sessions } = storedChild("Scout", rowsOf(3));
    const { children, cursor } = reader(sessions);
    const before = cursor(key);
    sessions.append(
      key,
      lines([{ activeLeafId: "e3", id: "usage", parentId: "e1", type: "model_usage" }])
    );
    expect(words((await read(children, before)).frames)).toEqual([
      "Read the relay",
      "reply 1",
      "reply 2",
      "reply 3",
    ]);
  });

  test("a branch the child moved to replaces the rows past where it left the old one", async () => {
    const { key, sessions } = storedChild("Scout", rowsOf(2));
    const { children, cursor } = reader(sessions);
    const before = cursor(key);
    expect(words((await read(children, before)).frames)).toHaveLength(3);
    sessions.append(key, lines([entry("f2", "e1", "assistant", "another try")]));
    expect(words((await read(children, before)).frames)).toEqual([
      "Read the relay",
      "reply 1",
      "another try",
    ]);
  });

  test("a leaf the child cleared leaves no rows, and a leaf named but not written falls back to the newest row that chose itself", async () => {
    const cleared = storedChild("Scout", [
      ...rowsOf(2),
      { activeLeafId: null, id: "clear", parentId: "e2", type: "model_usage" },
    ]);
    const first = reader(cleared.sessions);
    expect((await read(first.children, first.cursor(cleared.key))).frames).toEqual([]);

    const unwritten = storedChild("Scout", [
      ...rowsOf(2),
      { activeLeafId: "never-written", id: "usage", parentId: "e1", type: "model_usage" },
    ]);
    const second = reader(unwritten.sessions);
    expect(words((await read(second.children, second.cursor(unwritten.key))).frames)).toEqual([
      "Read the relay",
      "reply 1",
      "reply 2",
    ]);
  });

  test("a read the store fails gets no page rather than an empty one, and the next read shows the rows", async () => {
    const { key, sessions } = storedChild("Scout", rowsOf(1));
    let failing = false;
    const flaky: HostSessionStorage = {
      readText: sessions.readText,
      readTextFrom: async (at, offset, maxBytes) => {
        if (failing) throw Object.assign(new Error("connection reset"), { code: "ECONNRESET" });
        return sessions.readTextFrom(at, offset, maxBytes);
      },
    };
    const { children, cursor } = reader(flaky);
    const before = cursor(key);
    expect(words((await read(children, before)).frames)).toHaveLength(2);
    sessions.append(key, lines([entry("e2", "e1", "assistant", "reply 2")]));
    failing = true;
    expect(await children.history(SESSION, before).catch(() => undefined)).toBeUndefined();
    failing = false;
    expect(words((await read(children, before)).frames)).toHaveLength(3);
  });

  test("rows before the child's newest reset are left out", async () => {
    const { key, sessions } = storedChild("Scout", [
      ...rowsOf(2),
      { id: "reset", parentId: "e2", type: "reset_boundary" },
      entry("e3", "reset", "user", "Start over"),
    ]);
    const { children, cursor } = reader(sessions);
    expect(words((await read(children, cursor(key))).frames)).toEqual(["Start over"]);
  });

  test("a child with no record, or a session with no store, answers an empty page", async () => {
    const empty: AgentStreamHistoryPage = {
      frames: [],
      kind: "history",
      session_id: SESSION,
      transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
      v: 1,
    };
    const stored = reader(new StoredSessions());
    expect(await read(stored.children, stored.cursor(childKey("Never")))).toEqual(empty);
    const storeless = reader(undefined);
    expect(await read(storeless.children, storeless.cursor(childKey("Never")))).toEqual(empty);
  });

  test("a record that moved with its session is read in the session's new folder, and one still in the old folder is read there", async () => {
    let parent = PARENT;
    const { key, sessions } = storedChild("Scout", rowsOf(1));
    const { children, cursor } = reader(sessions, () => parent);
    const [scout, late] = [cursor(key), cursor(childKey("Late"))];
    expect(words((await read(children, scout)).frames)).toEqual(["Read the relay", "reply 1"]);

    for (const folder of ["elsewhere", "further"]) {
      const from = path.join(parent.replace(/\.jsonl$/u, ""), "Scout.jsonl");
      parent = `/stored-sessions/${folder}/${path.basename(PARENT)}`;
      sessions.move(from, path.join(parent.replace(/\.jsonl$/u, ""), "Scout.jsonl"));
      expect(words((await read(children, scout)).frames)).toEqual(["Read the relay", "reply 1"]);
    }

    expect((await read(children, late)).frames).toEqual([]);
    sessions.write(childKey("Late"), lines([header, ...rowsOf(2)]));
    expect(words((await read(children, late)).frames)).toHaveLength(3);
  });

  test("a subagent that goes on writing at its old path after its session moved is read there, whether or not a page was read in between", async () => {
    for (const readAfterMove of [true, false]) {
      let parent = PARENT;
      const { key, sessions } = storedChild("Scout", rowsOf(1));
      const { children, cursor } = reader(sessions, () => parent);
      const scout = cursor(key);
      const replies = async () => words((await read(children, scout)).frames).length - 1;
      const written = (count: number) => sessions.write(key, lines([header, ...rowsOf(count)]));
      expect(await replies()).toBe(1);
      written(2);
      expect(await replies()).toBe(2);

      parent = `/stored-sessions/elsewhere/${path.basename(PARENT)}`;
      sessions.move(key, path.join(parent.replace(/\.jsonl$/u, ""), "Scout.jsonl"));
      if (readAfterMove) expect(await replies()).toBe(2);

      written(3);
      expect(await replies()).toBe(3);
      written(4);
      expect(await replies()).toBe(4);
    }
  });

  describe("longer than one read of the store", () => {
    const filler = "x".repeat(1024 * 1024);
    const filled = rowsOf(19).map((each) => ({ ...each, filler }));
    const cut = filled.map((each, index) => (index < 5 ? { ...each, filler: "" } : each));
    const [long, shortened] = [lines([header, ...filled]), lines([header, ...cut])];
    const every = ["Read the relay", ...filled.slice(1).map((_, index) => `reply ${index + 1}`)];

    function changedAfterRead(
      change: (read: number, key: string, sessions: StoredSessions) => void,
      sessionFile?: () => string
    ) {
      const { key, sessions } = storedChild("Scout", filled);
      let reads = 0;
      const readTextFrom: StoredSessions["readTextFrom"] = async (...window) => {
        const page = await sessions.readTextFrom(...window);
        reads += 1;
        change(reads, key, sessions);
        return page;
      };
      const { children, cursor } = reader(
        { readText: sessions.readText, readTextFrom },
        sessionFile
      );
      return { before: cursor(key), children, reads: () => reads };
    }

    test("a record rewritten between two of its reads keeps every message", async () => {
      for (const rewritten of [1, 2]) {
        const { before, children } = changedAfterRead((read, key, sessions) => {
          if (read === rewritten) sessions.write(key, shortened);
        });
        expect(words((await read(children, before)).frames)).toEqual(every);
        expect(words((await read(children, before)).frames)).toEqual(every);
      }
    });

    test("a record rewritten at every read gives no answer after a few tries, and the whole record once it rests", async () => {
      let writing = true;
      const { before, children, reads } = changedAfterRead((read, key, sessions) => {
        if (writing && read <= 50) sessions.write(key, read % 2 === 1 ? shortened : long);
      });
      expect(await children.history(SESSION, before).catch(() => undefined)).toBeUndefined();
      expect(reads()).toBeLessThan(10);
      writing = false;
      expect(words((await read(children, before)).frames)).toEqual(every);
    });

    test("a record that moves with its session between two of its reads is never answered as empty", async () => {
      let parent = PARENT;
      const { before, children } = changedAfterRead(
        (read, key, sessions) => {
          if (read !== 1) return;
          parent = `/stored-sessions/elsewhere/${path.basename(PARENT)}`;
          sessions.move(key, path.join(parent.replace(/\.jsonl$/u, ""), "Scout.jsonl"));
        },
        () => parent
      );
      expect(await children.history(SESSION, before).catch(() => undefined)).toBeUndefined();
      expect(words((await read(children, before)).frames)).toEqual(every);
    });
  });

  test("a path or a made-up cursor reads nothing", async () => {
    const { key, sessions } = storedChild("Scout", rowsOf(1));
    const { children, cursor } = reader(sessions);
    cursor(key);
    for (const before of [key, "child.AAAAAAAAAAAAAAAAAAAAAA", `child.${key}`]) {
      expect(await children.history(SESSION, before)).toBeUndefined();
    }
  });

  test("at most four records stay held, none past a minute of no reads, and a dropped one reads again whole", async () => {
    const sessions = new StoredSessions();
    for (const name of ["A", "B", "C", "D", "E"]) {
      sessions.write(childKey(name), lines([header, ...rowsOf(1)]));
    }
    jest.useFakeTimers();
    try {
      const { children, cursor, transcripts } = reader(sessions);
      const cursors = ["A", "B", "C", "D", "E"].map((name) => cursor(childKey(name)));
      for (const before of cursors) await read(children, before);
      expect(transcripts.kept()).toBe(4);
      jest.advanceTimersByTime(59_000);
      expect(transcripts.kept()).toBe(4);
      jest.advanceTimersByTime(1_000);
      expect(transcripts.kept()).toBe(0);
      expect(words((await read(children, cursors[0])).frames)).toEqual([
        "Read the relay",
        "reply 1",
      ]);
    } finally {
      jest.useRealTimers();
    }
  });

  describe("a page's rows", () => {
    function counted(sessions: StoredSessions, before?: (offset: number) => void) {
      const ranges: (readonly [number, number | undefined])[] = [];
      const store: HostSessionStorage = {
        readText: sessions.readText,
        readTextFrom: async (at, offset, maxBytes) => {
          if (offset > 0) before?.(offset);
          ranges.push([offset, maxBytes]);
          return sessions.readTextFrom(at, offset, maxBytes);
        },
      };
      return { ranges, store };
    }

    async function collected(): Promise<void> {
      await setImmediate();
      for (let pass = 0; pass < 3; pass += 1) Bun.gc(true);
      await setImmediate();
    }

    test("keep no message of the record, so with the view open and the record held each body it read collects", async () => {
      const long = "p".repeat(1_500_000);
      const { key, sessions } = storedChild("Scout", [
        entry("e0", null, "user", long),
        ...Array.from({ length: 5 }, (_, index) =>
          entry(`e${index + 1}`, `e${index}`, "assistant", long)
        ),
      ]);
      const parse = JSON.parse;
      const bodies: WeakRef<object>[] = [];
      JSON.parse = (text: string, reviver?: Parameters<typeof JSON.parse>[1]) => {
        const value = parse(text, reviver);
        const content = value?.message?.content;
        if (Array.isArray(content) && content[0]?.text?.length === long.length) {
          bodies.push(new WeakRef(content));
        }
        return value;
      };
      try {
        const { children, cursor, transcripts } = reader(sessions);
        const shown = words((await read(children, cursor(key))).frames);
        expect(shown).toHaveLength(6);
        expect(shown.every((each) => each.startsWith("ppp"))).toBe(true);
        await collected();
        expect(transcripts.kept()).toBe(1);
        expect(children.kept()).toBe(1);
        expect(bodies.length).toBeGreaterThanOrEqual(6);
        expect(bodies.filter((each) => each.deref() !== undefined)).toHaveLength(0);
      } finally {
        JSON.parse = parse;
      }
    });

    test("are each read again from their own line in the store, and a store of whole texts is read once for them", async () => {
      const { key, sessions } = storedChild("Scout", rowsOf(3));
      const { ranges, store } = counted(sessions);
      const { children, cursor } = reader(store);
      const every = ["Read the relay", "reply 1", "reply 2", "reply 3"];
      expect(words((await read(children, cursor(key))).frames)).toEqual(every);
      const text = Buffer.from(await sessions.readText(key), "utf8");
      const places: (readonly [number, number])[] = [];
      for (let at = text.indexOf("\n") + 1; at < text.length; ) {
        const end = text.indexOf("\n", at);
        places.push([at, end - at]);
        at = end + 1;
      }
      expect(ranges[0]).toEqual([0, 8 * 1024 * 1024]);
      expect(ranges.slice(1).sort(([left], [right]) => left - right)).toEqual(places);

      let wholeReads = 0;
      const whole = reader({
        readText: async (at) => {
          wholeReads += 1;
          return sessions.readText(at);
        },
      });
      expect(words((await read(whole.children, whole.cursor(key))).frames)).toEqual(every);
      expect(wholeReads).toBe(2);
    });

    test("of a child that writes while the page reads them are the rows the page placed", async () => {
      const { key, sessions } = storedChild("Scout", rowsOf(2));
      let written = false;
      const { store } = counted(sessions, () => {
        if (written) return;
        written = true;
        sessions.append(key, lines([entry("e3", "e2", "assistant", "reply 3")]));
      });
      const { children, cursor } = reader(store);
      const before = cursor(key);
      expect(words((await read(children, before)).frames)).toEqual([
        "Read the relay",
        "reply 1",
        "reply 2",
      ]);
      expect(written).toBe(true);
      expect(words((await read(children, before)).frames).at(-1)).toBe("reply 3");
    });

    test("of a record written anew, changed before its last line or cut short while the page reads them get the page no answer, never other words, and the next read shows the record as it is", async () => {
      const after = {
        cut: [],
        earlier: ["Read the relay", "new 1", "old 2"],
        rewritten: ["Read the relay", "new 1", "new 2"],
      };
      for (const change of ["rewritten", "earlier", "cut"] as const) {
        const { key, sessions } = storedChild("Scout", rowsOf(2, "old"));
        const stored = await sessions.readText(key);
        let changed = false;
        const { store } = counted(sessions, () => {
          if (changed) return;
          changed = true;
          sessions.write(
            key,
            change === "cut"
              ? lines([header])
              : change === "earlier"
                ? stored.replace("old 1", "new 1")
                : stored.replaceAll("old ", "new ")
          );
        });
        const { children, cursor } = reader(store);
        const before = cursor(key);
        expect(await children.history(SESSION, before).catch(() => undefined)).toBeUndefined();
        expect(changed).toBe(true);
        expect(words((await read(children, before)).frames)).toEqual(after[change]);
      }
    });
  });
});

describe("a subagent's row", () => {
  const started = (id: string, sessionFile?: string) => ({
    agent: "task",
    id,
    status: "started",
    ...(sessionFile !== undefined && { sessionFile }),
  });

  function tracker(sessionFile: () => string | undefined = () => PARENT) {
    const { key, sessions } = storedChild("Scout", rowsOf(2));
    const published: AgentStreamSubagent[][] = [];
    const { children, cursor } = reader(sessions);
    const subagents = new SessionSubagents({
      publish: (rows) => published.push([...rows]),
      sessionFile,
      transcriptCursor: cursor,
    });
    const row = (id: string) => published.at(-1)?.find((each) => each.id === id);
    return { children, key, row, subagents };
  }

  test("carries a cursor to the record it names beside the session's own, from start through progress to its end or the session's stop", async () => {
    const { children, key, row, subagents } = tracker();
    subagents.lifecycle(started("Scout", key));
    const cursor = row("Scout")?.transcriptCursor;
    expect(words((await read(children, cursor)).frames)).toEqual([
      "Read the relay",
      "reply 1",
      "reply 2",
    ]);

    subagents.progress({ progress: { currentTool: "read", id: "Scout", toolCount: 1 } });
    subagents.lifecycle({ id: "Scout", status: "completed" });
    expect(row("Scout")).toMatchObject({
      state: "completed",
      toolCount: 1,
      transcriptCursor: cursor,
    });

    subagents.lifecycle(started("Wren", childKey("Wren")));
    const stopped = row("Wren")?.transcriptCursor;
    expect(stopped).toBeString();
    subagents.stop();
    expect(row("Wren")).toMatchObject({ state: "incomplete", transcriptCursor: stopped });
  });

  test("keeps its cursor when it starts again after a fork moved the session to another file", () => {
    let sessionFile = PARENT;
    const { key, row, subagents } = tracker(() => sessionFile);
    subagents.lifecycle(started("Scout", key));
    const cursor = row("Scout")?.transcriptCursor;
    expect(cursor).toBeString();

    sessionFile = "/stored-sessions/2026-12-28T21-00-00-000Z_fork.jsonl";
    subagents.lifecycle(started("Scout", key));
    expect(row("Scout")).toMatchObject({ state: "running", transcriptCursor: cursor });
  });

  test("carries no cursor when it names no record, or the session has no file to hold it", () => {
    const named = tracker();
    named.subagents.lifecycle(started("Quiet"));
    expect(named.row("Quiet")).toMatchObject({ state: "running" });
    expect(named.row("Quiet")?.transcriptCursor).toBeUndefined();

    const unsaved = tracker(() => undefined);
    unsaved.subagents.lifecycle(started("Scout", unsaved.key));
    expect(unsaved.row("Scout")).toMatchObject({ state: "running" });
    expect(unsaved.row("Scout")?.transcriptCursor).toBeUndefined();
  });

  test("a cursor answers until the session moves to another session, and a fork keeps it", async () => {
    for (const reason of ["fork", "new"] as const) {
      const { key, sessions } = storedChild("Scout", rowsOf(1));
      const { children, cursor } = reader(sessions);
      let published: readonly AgentStreamSubagent[] = [];
      const session = new SessionWork({
        cleared: () => children.clear(),
        failed: (_action, error) => {
          throw error;
        },
        publish: (_plan, subagents) => {
          published = subagents;
        },
        sessionFile: () => PARENT,
        transcriptCursor: cursor,
      });
      session.restore(() => [], true);
      session.lifecycle(started("Scout", key));
      const before = published[0]?.transcriptCursor;
      if (before === undefined) throw new Error("Expected the subagent's cursor");
      session.switching(reason);
      session.restore(() => [], true);
      const answer = await children.history("ses_moved", before);
      if (reason === "fork") {
        expect(answer?.session_id).toBe("ses_moved");
        expect(words(answer?.frames ?? [])).toHaveLength(2);
      } else expect(answer).toBeUndefined();
    }
  });
});

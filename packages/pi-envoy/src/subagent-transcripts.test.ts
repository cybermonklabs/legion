import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { appendFileSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamSubagent,
} from "@legion/contracts";
import { AgentStreamChildren } from "@legion/pi-shared/agent-stream-children";
import { SessionSubagents } from "./agent-stream-work";
import { SubagentTranscripts } from "./subagent-transcripts";

const SESSION = "ses_parent";
const { historyMessages } = AGENT_STREAM_LIMITS;

let root: string;
let parent: string;

beforeEach(() => {
  root = mkdtempSync(path.join(tmpdir(), "subagent-transcripts-"));
  parent = path.join(root, "2026-12-28T20-00-00-000Z_parent.jsonl");
  mkdirSync(parent.replace(/\.jsonl$/u, ""));
  writeFileSync(parent, "");
});

afterEach(() => rmSync(root, { force: true, recursive: true }));

const childFile = (name: string) => path.join(parent.replace(/\.jsonl$/u, ""), `${name}.jsonl`);

const header = {
  cwd: "/work",
  id: "child",
  timestamp: "2026-12-28T20:00:00.000Z",
  type: "session",
};

function entry(index: number, role: "user" | "assistant", text: string) {
  return {
    id: `e${index}`,
    message: { content: [{ text, type: "text" }], role, timestamp: 1_000 + index },
    parentId: index === 0 ? null : `e${index - 1}`,
    timestamp: new Date(1_000 + index).toISOString(),
    type: "message",
  };
}

const lines = (entries: readonly unknown[]) =>
  entries.map((each) => `${JSON.stringify(each)}\n`).join("");

function writeChild(name: string, replies: number): string {
  const file = childFile(name);
  const rows = [entry(0, "user", "Read the relay"), ...replyEntries(1, replies)];
  writeFileSync(file, lines([header, ...rows]));
  return file;
}

const replyEntries = (from: number, count: number) =>
  Array.from({ length: count }, (_, offset) =>
    entry(from + offset, "assistant", `reply ${from + offset}`)
  );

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

function reader() {
  const transcripts = new SubagentTranscripts();
  const children = new AgentStreamChildren();
  return {
    children,
    cursor: (file: string) => children.cursor(file, transcripts.source(file)),
  };
}

describe("a subagent's session file", () => {
  test("is read in pages of the child's own rows, newest first, and the earlier cursor reads the rest", async () => {
    const { children, cursor } = reader();
    const file = writeChild("Scout", historyMessages + 4);

    const newest: AgentStreamHistoryPage = await read(children, cursor(file));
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

  test("rows the child writes after a read appear on the next read, and a line still being written waits", async () => {
    const { children, cursor } = reader();
    const file = writeChild("Scout", 1);
    const before = cursor(file);
    expect(words((await read(children, before)).frames)).toEqual(["Read the relay", "reply 1"]);

    const [second, third] = replyEntries(2, 2).map((each) => JSON.stringify(each));
    appendFileSync(file, `${second}\n${third?.slice(0, 20)}`);
    expect(words((await read(children, before)).frames)).toEqual([
      "Read the relay",
      "reply 1",
      "reply 2",
    ]);

    appendFileSync(file, `${third?.slice(20)}\n`);
    expect(words((await read(children, before)).frames).at(-1)).toBe("reply 3");
  });

  test("a file written anew is read from its start", async () => {
    const { children, cursor } = reader();
    const file = writeChild("Scout", 3);
    const before = cursor(file);
    expect(words((await read(children, before)).frames)).toHaveLength(4);
    rmSync(file);
    writeFileSync(file, lines([header, entry(0, "user", "Start again")]));
    expect(words((await read(children, before)).frames)).toEqual(["Start again"]);
  });

  test("a child whose file is missing answers an empty page", async () => {
    const { children, cursor } = reader();
    expect(await read(children, cursor(childFile("Never")))).toEqual({
      frames: [],
      kind: "history",
      session_id: SESSION,
      v: 1,
    });
  });

  test("a path or a made-up cursor reads no file", async () => {
    const { children, cursor } = reader();
    const file = writeChild("Scout", 1);
    cursor(file);
    for (const before of [file, "child.AAAAAAAAAAAAAAAAAAAAAA", `child.${file}`]) {
      expect(await children.history(SESSION, before)).toBeUndefined();
    }
  });
});

describe("a subagent's row", () => {
  const started = (id: string, sessionFile?: string) => ({
    agent: "task",
    id,
    status: "started",
    ...(sessionFile !== undefined && { sessionFile }),
  });

  function tracker(sessionFile: () => string | undefined = () => parent) {
    const published: AgentStreamSubagent[][] = [];
    const { children, cursor } = reader();
    const subagents = new SessionSubagents({
      publish: (rows) => published.push([...rows]),
      sessionFile,
      transcriptCursor: cursor,
    });
    const row = (id: string) => published.at(-1)?.find((each) => each.id === id);
    return { children, row, subagents };
  }

  test("carries a cursor to the session file it names beside the session's own, from start to end", async () => {
    const { children, row, subagents } = tracker();
    const file = writeChild("Scout", 2);
    subagents.lifecycle(started("Scout", file));
    const cursor = row("Scout")?.transcriptCursor;
    expect(words((await read(children, cursor)).frames)).toEqual([
      "Read the relay",
      "reply 1",
      "reply 2",
    ]);

    subagents.lifecycle({ id: "Scout", status: "completed" });
    expect(row("Scout")).toMatchObject({ state: "completed", transcriptCursor: cursor });
  });

  test("keeps its cursor when it starts again after a fork moved the session to another file", () => {
    let sessionFile = parent;
    const { row, subagents } = tracker(() => sessionFile);
    const file = writeChild("Scout", 1);
    subagents.lifecycle(started("Scout", file));
    const cursor = row("Scout")?.transcriptCursor;
    expect(cursor).toBeString();

    sessionFile = path.join(root, "2026-12-28T21-00-00-000Z_fork.jsonl");
    subagents.lifecycle(started("Scout", file));
    expect(row("Scout")).toMatchObject({ state: "running", transcriptCursor: cursor });
  });

  test("carries no cursor when it names no file, or the session has no file to hold it", () => {
    const named = tracker();
    named.subagents.lifecycle(started("Quiet"));
    expect(named.row("Quiet")).toMatchObject({ state: "running" });
    expect(named.row("Quiet")?.transcriptCursor).toBeUndefined();

    const unsaved = tracker(() => undefined);
    unsaved.subagents.lifecycle(started("Scout", writeChild("Scout", 1)));
    expect(unsaved.row("Scout")).toMatchObject({ state: "running" });
    expect(unsaved.row("Scout")?.transcriptCursor).toBeUndefined();
  });
});

import { describe, expect, test } from "bun:test";
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamHistoryPage,
  isAgentStreamHistoryCursor,
} from "@legion/contracts";
import { assistant, ids, materializedHistory, SESSION } from "../test/history-pages";
import type { AgentStreamHistorySource } from "./agent-stream";
import { AgentStreamChildren } from "./agent-stream-children";

const { historyMessages } = AGENT_STREAM_LIMITS;

const turns = (count: number) =>
  Array.from({ length: count }, (_, index) => assistant(index + 1, `turn ${index + 1}`));

const recorded = (messages: readonly unknown[]): AgentStreamHistorySource<unknown> => ({
  read: () => materializedHistory(messages),
});

async function page(
  children: AgentStreamChildren,
  before: string | undefined
): Promise<AgentStreamHistoryPage> {
  if (before === undefined) throw new Error("Expected a cursor");
  const answer = await children.history(SESSION, before);
  if (answer === undefined) throw new Error(`Expected a page for ${before}`);
  return answer;
}

describe("a subagent's transcript", () => {
  test("its cursor reads the child's newest rows, and the page's earlier cursor the rows before them", async () => {
    const children = new AgentStreamChildren();
    const rows = turns(historyMessages + 5);
    const cursor = children.cursor("/sessions/parent/Scout.jsonl", recorded(rows));
    expect(isAgentStreamHistoryCursor(cursor)).toBe(true);

    const newest = await page(children, cursor);
    expect(newest).toMatchObject({ kind: "history", session_id: SESSION, v: 1 });
    expect(ids(newest.frames)).toEqual(rows.slice(5).map(({ timestamp }) => `a${timestamp}`));
    expect(isAgentStreamHistoryCursor(newest.earlier)).toBe(true);

    const earlier = await page(children, newest.earlier);
    expect(ids(earlier.frames)).toEqual(["a1", "a2", "a3", "a4", "a5"]);
    expect(earlier.earlier).toBeUndefined();
  });

  test("a child named again keeps its cursor, and each child gets its own", () => {
    const children = new AgentStreamChildren();
    const first = children.cursor("/sessions/parent/Scout.jsonl", recorded([]));
    expect(children.cursor("/sessions/parent/Scout.jsonl", recorded([]))).toBe(first);
    expect(children.cursor("/sessions/parent/Wren.jsonl", recorded([]))).not.toBe(first);
  });

  test("the newest page is read again from the record, so rows the child added since appear", async () => {
    const children = new AgentStreamChildren();
    const rows = turns(2);
    const cursor = children.cursor("/sessions/parent/Scout.jsonl", recorded(rows));
    expect(ids((await page(children, cursor)).frames)).toEqual(["a1", "a2"]);
    rows.push(assistant(3, "turn 3"));
    expect(ids((await page(children, cursor)).frames)).toEqual(["a1", "a2", "a3"]);
  });

  test("a child with no readable record answers an empty page", async () => {
    const children = new AgentStreamChildren();
    const cursor = children.cursor("/sessions/parent/Gone.jsonl", { read: () => undefined });
    expect(await page(children, cursor)).toEqual({
      frames: [],
      kind: "history",
      session_id: SESSION,
      v: 1,
    });
  });

  test("a cursor no child of this process was given, or one whose position was changed, gets no page", async () => {
    const children = new AgentStreamChildren();
    const rows = turns(historyMessages + 1);
    const cursor = children.cursor("/sessions/parent/Scout.jsonl", recorded(rows));
    const { earlier } = await page(children, cursor);
    if (earlier === undefined) throw new Error("Expected an earlier cursor");
    const other = new AgentStreamChildren().cursor("/sessions/parent/Scout.jsonl", recorded(rows));
    const changed = earlier.replace(/\.(\d+):/u, (_whole, at: string) => `.${Number(at) + 1}:`);

    expect(changed).not.toBe(earlier);
    for (const foreign of [other, `${other}.${earlier.split(".").slice(2).join(".")}`, changed]) {
      expect(children.owns(foreign)).toBe(true);
      expect(await children.history(SESSION, foreign)).toBeUndefined();
    }
  });

  test("a cursor of the session's own history is not a child's", () => {
    const children = new AgentStreamChildren();
    for (const before of ["probe", "tail.c2lnbmF0dXJl", "child", "child.", "/sessions/x.jsonl"]) {
      expect(children.owns(before)).toBe(false);
    }
  });
});

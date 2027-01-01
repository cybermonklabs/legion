import { describe, expect, setSystemTime, test } from "bun:test";
import { randomBytes } from "node:crypto";
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  isAgentStreamHistoryCursor,
  readAgentStreamImagePiece,
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts";
import { assistant, ids, materializedHistory, SESSION } from "../test/history-pages";
import type { AgentStreamHistoryRead, AgentStreamHistorySource } from "./agent-stream";
import { AgentStreamChildren } from "./agent-stream-children";
import type { AgentStreamToolDescriber } from "./agent-stream-tools";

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

const commandRun = (command: string) => [
  {
    content: [{ arguments: { command }, id: "call-1", name: "bash", type: "toolCall" }],
    role: "assistant",
    timestamp: 1,
  },
  {
    content: [{ text: `ran ${command}`, type: "text" }],
    isError: false,
    role: "toolResult",
    timestamp: 2,
    toolCallId: "call-1",
    toolName: "bash",
  },
];

const describing: AgentStreamToolDescriber = {
  call: ({ arguments: args }) => ({
    kind: "execute",
    view: {
      command:
        typeof args === "object" && args !== null && "command" in args ? String(args.command) : "",
      kind: "execute",
    },
  }),
  result: () => ({ view: { exitCode: 2, kind: "execute" } }),
  started: () => 5,
};

const DESCRIBED: Readonly<Record<string, true>> = {
  endedAt: true,
  kind: true,
  startedAt: true,
  status: true,
  view: true,
};

function withoutDescriptions(frames: readonly AgentStreamFrame[]): unknown {
  return JSON.parse(
    JSON.stringify(frames, function (key, value: unknown) {
      const holder: unknown = this;
      const inPart =
        typeof holder === "object" &&
        holder !== null &&
        ("toolCallId" in holder || "output" in holder);
      return inPart && Object.hasOwn(DESCRIBED, key) ? undefined : value;
    })
  );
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

  test("a call whose work runs on reads running while the child runs, and incomplete once the child ended with no end of that work", async () => {
    let running = true;
    const children = new AgentStreamChildren({
      describeTools: () => ({ ...describing, result: () => ({ work: ["bg_1"] }) }),
      ended: () => !running,
    });
    const cursor = children.cursor("/sessions/parent/Scout.jsonl", recorded(commandRun("make")));
    const read = async () =>
      (await page(children, cursor)).frames.flatMap((frame) =>
        frame.kind === "tool-result" ? [frame.result.status] : []
      );
    expect(await read()).toEqual(["in_progress"]);
    running = false;
    expect(await read()).toEqual(["incomplete"]);
  });

  test("a child read again after the stream's watch window has passed still answers", async () => {
    const children = new AgentStreamChildren();
    const cursor = children.cursor("/sessions/parent/Scout.jsonl", recorded(turns(2)));
    const start = Date.now();
    try {
      for (const after of [0, 29_000, 31_000, 50_000, 95_000]) {
        setSystemTime(new Date(start + after));
        expect(ids((await page(children, cursor)).frames)).toEqual(["a1", "a2"]);
      }
    } finally {
      setSystemTime();
    }
  });

  test("after a fork the child's pages carry the new session's id", async () => {
    const children = new AgentStreamChildren();
    const cursor = children.cursor("/sessions/parent/Scout.jsonl", recorded(turns(2)));
    expect((await page(children, cursor)).session_id).toBe(SESSION);
    const forked = await children.history("ses_forked", cursor);
    expect(forked?.session_id).toBe("ses_forked");
    expect(ids(forked?.frames ?? [])).toEqual(["a1", "a2"]);
  });

  test("at most four children keep their pages ready, and a dropped one reads again", async () => {
    const children = new AgentStreamChildren();
    const cursors = ["A", "B", "C", "D", "E"].map((name) =>
      children.cursor(`/sessions/parent/${name}.jsonl`, recorded(turns(1)))
    );
    for (const cursor of cursors.slice(0, 4)) await page(children, cursor);
    expect(children.kept()).toBe(4);
    await page(children, cursors[4]);
    expect(children.kept()).toBe(4);
    expect(ids((await page(children, cursors[0])).frames)).toEqual(["a1"]);
    expect(children.kept()).toBe(4);
    children.clear();
    expect(children.kept()).toBe(0);
  });

  test("a child with no readable record answers an empty page", async () => {
    const children = new AgentStreamChildren();
    const cursor = children.cursor("/sessions/parent/Gone.jsonl", { read: () => undefined });
    expect(await page(children, cursor)).toEqual({
      frames: [],
      kind: "history",
      session_id: SESSION,
      transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
      v: 1,
    });
  });

  test("a page says what the read of its own rows says that they come from, as it is once the rows are taken, also when another read comes between", async () => {
    const children = new AgentStreamChildren();
    const taken = Promise.withResolvers<void>();
    const open = Promise.withResolvers<void>();
    let copied: TranscriptSources = { kind: "sessions", sessions: ["consulted"] };
    const reads: AgentStreamHistoryRead<unknown>[] = [
      {
        messages: turns(2),
        transcriptSources: () => copied,
        withMessageBodies: async (use) => {
          taken.resolve();
          await open.promise;
          return use(async (message) => message);
        },
      },
      { ...materializedHistory<unknown>(turns(1)), transcriptSources: () => ({ kind: "none" }) },
      materializedHistory<unknown>(turns(3)),
    ];
    const cursor = children.cursor("/sessions/parent/Sage.jsonl", { read: () => reads.shift() });
    const first = page(children, cursor);
    await taken.promise;
    const second = await page(children, cursor);
    expect([ids(second.frames), second.transcriptSources]).toEqual([["a1"], { kind: "none" }]);

    copied = { kind: "incomplete", sessions: ["consulted"] };
    open.resolve();
    const { frames, transcriptSources } = await first;
    expect([ids(frames), transcriptSources]).toEqual([["a1", "a2"], copied]);

    const silent = await page(children, cursor);
    expect([ids(silent.frames), silent.transcriptSources]).toEqual([
      ["a1", "a2", "a3"],
      UNKNOWN_TRANSCRIPT_SOURCES,
    ]);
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

  test("a page without a describer carries no tool fields, and one with a describer carries them and nothing else new", async () => {
    const plain = new AgentStreamChildren();
    const described = new AgentStreamChildren({ describeTools: () => describing });
    const rows = commandRun("ls");
    const before = await page(plain, plain.cursor("/sessions/parent/Scout.jsonl", recorded(rows)));
    const after = await page(
      described,
      described.cursor("/sessions/parent/Scout.jsonl", recorded(rows))
    );

    expect(before.frames).toEqual([
      {
        kind: "message",
        message: {
          at: 1,
          historyTie: expect.any(String),
          id: "a1",
          parts: [
            {
              argsText: '{\n  "command": "ls"\n}',
              title: "ls",
              toolCallId: "call-1",
              toolName: "bash",
              type: "tool-call",
            },
          ],
          role: "assistant",
          streaming: false,
        },
        seq: expect.any(Number),
        v: 1,
      },
      {
        kind: "tool-result",
        result: { at: 2, isError: false, output: "ran ls", toolCallId: "call-1", toolName: "bash" },
        seq: expect.any(Number),
        v: 1,
      },
    ]);
    expect(withoutDescriptions(after.frames)).toEqual(JSON.parse(JSON.stringify(before.frames)));
    expect(
      after.frames.flatMap((frame) => (frame.kind === "message" ? frame.message.parts : []))
    ).toEqual([
      {
        argsText: '{\n  "command": "ls"\n}',
        kind: "execute",
        startedAt: 5,
        title: "ls",
        toolCallId: "call-1",
        toolName: "bash",
        type: "tool-call",
        view: { command: "ls", kind: "execute" },
      },
    ]);
    expect(after.frames.find((frame) => frame.kind === "tool-result")).toMatchObject({
      result: { endedAt: 2, status: "completed", view: { exitCode: 2, kind: "execute" } },
    });
  });

  test("each child's page is described by the describer of its own record, and a child whose describer knows nothing carries nothing, also when two children use the same call id", async () => {
    const asked: string[] = [];
    const knowing = "/sessions/parent/Scout.jsonl";
    const children = new AgentStreamChildren({
      describeTools: (record) => {
        asked.push(record);
        return record === knowing
          ? describing
          : { call: () => ({}), result: () => ({}), started: () => undefined };
      },
    });
    const parts = async (record: string, command: string) =>
      (await page(children, children.cursor(record, recorded(commandRun(command))))).frames.flatMap(
        (frame) => (frame.kind === "message" ? frame.message.parts : [])
      );

    expect(await parts(knowing, "ls")).toEqual([
      expect.objectContaining({ kind: "execute", startedAt: 5, toolCallId: "call-1" }),
    ]);
    expect(await parts("/sessions/parent/Wren.jsonl", "pwd")).toEqual([
      {
        argsText: '{\n  "command": "pwd"\n}',
        title: "pwd",
        toolCallId: "call-1",
        toolName: "bash",
        type: "tool-call",
      },
    ]);
    expect(await parts(knowing, "ls")).toEqual([
      expect.objectContaining({ kind: "execute", view: { command: "ls", kind: "execute" } }),
    ]);
    expect(new Set(asked)).toEqual(new Set([knowing, "/sessions/parent/Wren.jsonl"]));
  });

  test("a cursor of the session's own history is not a child's", () => {
    const children = new AgentStreamChildren();
    for (const before of ["probe", "tail.c2lnbmF0dXJl", "child", "child.", "/sessions/x.jsonl"]) {
      expect(children.owns(before)).toBe(false);
    }
  });

  test("a picture on a subagent's page comes back whole through its cursor and each piece's next", async () => {
    const children = new AgentStreamChildren();
    const small = randomBytes(300).toString("base64");
    const large = randomBytes(600_000).toString("base64");
    const cursor = children.cursor(
      "/sessions/parent/Scout.jsonl",
      recorded([
        {
          content: [
            { text: "Read image file [image/png]", type: "text" },
            { data: small, mimeType: "image/png", type: "image" },
            { data: large, mimeType: "image/png", type: "image" },
          ],
          isError: false,
          role: "toolResult",
          timestamp: 1,
          toolCallId: "read-1",
          toolName: "read",
        },
        assistant(2, "seen"),
      ])
    );
    const [frame] = (await page(children, cursor)).frames;
    const listed = frame?.kind === "tool-result" ? (frame.result.images ?? []) : [];
    expect(listed).toHaveLength(2);
    const joined: { data: string; pieces: number }[] = [];
    for (const image of listed) {
      expect(children.owns(image.cursor)).toBe(true);
      let data = "";
      let pieces = 0;
      let next: string | undefined = image.cursor;
      while (next !== undefined) {
        const piece = readAgentStreamImagePiece(await page(children, next), SESSION);
        if (piece === undefined) throw new Error(`Expected a piece for ${next}`);
        data += piece.image.data;
        pieces += 1;
        next = piece.image.next;
      }
      joined.push({ data, pieces });
    }
    expect(joined).toEqual([
      { data: small, pieces: 1 },
      { data: large, pieces: 2 },
    ]);
  });

  test("a piece of a picture on a subagent's page says what that subagent's rows come from", async () => {
    const children = new AgentStreamChildren();
    const data = randomBytes(300).toString("base64");
    const sources: TranscriptSources = { kind: "sessions", sessions: ["ses_child"] };
    const cursor = children.cursor("/sessions/parent/Scout.jsonl", {
      read: () => ({
        ...materializedHistory<unknown>([
          {
            content: [{ data, mimeType: "image/png", type: "image" }],
            isError: false,
            role: "toolResult",
            timestamp: 1,
            toolCallId: "read-1",
            toolName: "read",
          },
        ]),
        transcriptSources: () => sources,
      }),
    });
    const [frame] = (await page(children, cursor)).frames;
    const image = frame?.kind === "tool-result" ? frame.result.images?.[0] : undefined;
    if (image === undefined) throw new Error("Expected a listed picture");

    const answer = await page(children, image.cursor);
    expect(readAgentStreamImagePiece(answer, SESSION)?.image.data).toBe(data);
    expect(answer.transcriptSources).toEqual(sources);
  });
});

import { afterEach, expect, mock, test } from "bun:test";
import type { HostEntry, SessionContext } from "@legion/pi-shared/pi-types";
import {
  hostAgentRegistryMock,
  type TestAgentRef,
  TestSessionHistoryNotLoadedError,
  testAgentRoster,
} from "@legion/pi-shared/test/host-registry";
import {
  fullAnswer,
  generatedHistory,
  resumedAcross,
} from "@legion/pi-shared/test/session-reducers";

mock.module("@oh-my-pi/pi-coding-agent/registry/agent-registry", () => hostAgentRegistryMock);
const { FIRST_REFLECTION_ENTRY, FIRST_TASK, firstReflection, reflectionContext } = await import(
  "./first-reflection"
);

afterEach(() => {
  testAgentRoster().splice(0);
});

const reply = { type: "message", message: { role: "assistant", content: "Done." } };
const person = { type: "message", message: { role: "user", content: "Inspect the project." } };

test("whether a branch had its first task is what a full read says, across cuts and abandoned branches", () => {
  let tailDiffers = 0;
  const answers = new Set<boolean>();
  for (let seed = 1; seed <= 48; seed++) {
    const tasks = new Set<string>();
    const { entries, branch, cuts, now } = generatedHistory(
      seed,
      200,
      Date.parse("2026-12-01T00:00:00.000Z"),
      60_000,
      (index, random) => {
        const wake = { type: "custom_message", customType: "envoy", startedTurn: true };
        const kind = random(400);
        if (kind < 3) tasks.add(`generated-${seed}-${index}`);
        switch (kind) {
          case 0:
            return person;
          case 1:
            return { ...wake, attribution: "user" };
          case 2:
            return { type: "custom_message", customType: FIRST_REFLECTION_ENTRY };
          case 3:
            return { ...wake, attribution: "agent" };
          case 4:
            return { type: "custom_message", customType: "envoy", attribution: "user" };
          case 5:
            return { type: "custom", customType: FIRST_REFLECTION_ENTRY };
          default:
            return reply;
        }
      }
    );
    const expected = branch.some(({ id }) => tasks.has(String(id)));
    answers.add(expected);
    expect(fullAnswer(FIRST_TASK, entries, branch, now, undefined)).toBe(expected);
    expect(resumedAcross(FIRST_TASK, entries, branch, undefined, cuts, now)).toBe(expected);
    const tail = branch.slice(branch.findIndex(({ id }) => id === cuts.at(-1)));
    if (fullAnswer(FIRST_TASK, tail, tail, now, undefined) !== expected) tailDiffers += 1;
  }
  expect([...answers].sort()).toEqual([false, true]);
  expect(tailDiffers).toBeGreaterThan(4);
});

test("a session opened from its newest compaction reflects only where its older entries hold no task", async () => {
  const queries: unknown[] = [];
  const reflectTool = {
    execute: async (_id: string, input: unknown) => {
      queries.push(input);
      return { content: [{ type: "text", text: "Use the project test command." }] };
    },
  };
  testAgentRoster().push({
    id: "Main",
    kind: "main",
    session: {
      sessionManager: { getSessionId: () => "ses_compacted" },
      hasBuiltInTool: (name: string) => name === "reflect",
      getToolForEvalBridge: () => reflectTool,
    },
    sessionFile: null,
  } as TestAgentRef);
  const opened = (first: Record<string, unknown>) => {
    const branch: HostEntry[] = [
      { ...first, id: "first", parentId: null },
      { ...reply, id: "cut", parentId: "first", timestamp: "2026-12-01T00:00:00.000Z" },
    ];
    const sessionManager: Partial<SessionContext["sessionManager"]> = {
      getSessionId: () => "ses_compacted",
      getBranch: () => {
        throw new TestSessionHistoryNotLoadedError("read the entries before the cut");
      },
      readReducer: (reducer, query) => resumedAcross(reducer, branch, branch, query, ["cut"], 0),
    };
    return { sessionManager } as SessionContext;
  };

  expect(await firstReflection()("Continue.", opened(person))).toBeUndefined();
  expect(queries).toEqual([]);
  expect(await firstReflection()("Inspect the project.", opened(reply))).toMatchObject({
    message: { customType: FIRST_REFLECTION_ENTRY, details: { status: "ok" } },
  });
  expect(queries).toEqual([{ query: "Inspect the project." }]);
});

test("reflection prepares each saved message once as the conversation grows", () => {
  let contentReads = 0;
  let taskReads = 0;
  const task = {
    get role() {
      taskReads += 1;
      return "user";
    },
    content: "Inspect the project.",
  };
  const reflection = {
    role: "custom",
    customType: "legion-first-reflection",
    timestamp: 42,
    get content() {
      contentReads += 1;
      return "Use the project test command.";
    },
  };
  const answer = { role: "assistant", content: "Done." };
  const initial = [task, reflection];
  const continued = [...initial, answer];

  const first = reflectionContext(initial, true)?.messages;
  expect(first?.[0]).toBe(task);
  expect(first?.[1]).toEqual({
    role: "user",
    attribution: "agent",
    timestamp: 42,
    content: "Use the project test command.",
  });
  const next = reflectionContext(continued, true)?.messages;
  expect(next?.[1]).toEqual(first?.[1]);
  expect(next?.[2]).toBe(answer);
  const withoutMemory = reflectionContext(continued, false)?.messages;
  expect(withoutMemory).toHaveLength(2);
  expect(withoutMemory?.[0]).toBe(task);
  expect(withoutMemory?.[1]).toBe(answer);
  expect(contentReads).toBe(1);
  expect(taskReads).toBe(1);
});

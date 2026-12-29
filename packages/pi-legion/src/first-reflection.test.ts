import { expect, test } from "bun:test";
import { reflectionContext } from "./first-reflection";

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

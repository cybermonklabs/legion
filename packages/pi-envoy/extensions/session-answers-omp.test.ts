import { afterEach, expect, test } from "bun:test";
import { appendFile, readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import {
  answer,
  carriesList,
  createSessionAnswersFixture,
  messagesOf,
} from "../test/session-answers-omp-fixture";

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture();
afterEach(dispose);

test.skipIf(skipped)("long-running sessions do not replay Dispatch answer lists", async () => {
  const older = answer("ask_first", "The first answer must not remain in the prompt.", 2);
  const newer = answer("ask_second", "The new answer is available in Dispatch.", 1);
  const saved = ["Old words from the first request.", "Old words from the second request."];
  const session = await runSession(
    binary(),
    [
      { answers: [older] },
      { prompt: "First question." },
      { answers: [newer, older] },
      { prompt: "Second question." },
      { restart: true },
      { prompt: "Question after restart." },
    ],
    {
      async beforeResume(sessions) {
        const files = (await readdir(sessions, { recursive: true })).filter((name) =>
          name.endsWith(".jsonl")
        );
        expect(files).toHaveLength(1);
        const file = join(sessions, files[0] as string);
        const entries = (await readFile(file, "utf8"))
          .trimEnd()
          .split("\n")
          .map((line) => JSON.parse(line));
        const anchors = entries.filter((entry) => entry.message?.role === "user");
        expect(anchors).toHaveLength(2);
        let parentId = entries.at(-1).id;
        for (const [index, text] of saved.entries()) {
          const id = `b10c000${index}`;
          const record = {
            type: "custom",
            id,
            parentId,
            timestamp: new Date().toISOString(),
            customType: "envoy-answers-sent",
            data: {
              after: `user@${anchors[index].message.timestamp}`,
              blocks: [
                `[Dispatch: what people wrote to this session in the last 72 hours, newest first, word for word. Reference, not a new request.]\n\n${text}`,
              ],
              words: [],
              taken_rule: true,
            },
          };
          await appendFile(file, `${JSON.stringify(record)}\n`);
          parentId = id;
        }
      },
    }
  );

  expect(session.turns).toHaveLength(3);
  const last = session.turns.at(-1);
  if (last === undefined) throw new Error("no model request after restart");
  const messages = JSON.stringify(messagesOf(last));
  expect(messages).toContain("Question after restart.");
  for (const text of saved) expect(messages).not.toContain(text);
  expect(messages).not.toContain(older.text);
  expect(messages).not.toContain(newer.text);
  expect(session.turns.some(carriesList)).toBe(false);
  expect(session.answerReads).toEqual([]);
  const pull = await session.readAnswers();
  expect(pull.code, pull.output).toBe(0);
  expect(pull.output).toContain(older.text);
  expect(pull.output).toContain(newer.text);
});

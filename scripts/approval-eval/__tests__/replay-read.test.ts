import { createHash } from "node:crypto";
import { expect, test } from "bun:test";
import { ReplayRead } from "../replay-read";

const askedAt = "2026-01-02T00:00:00Z";
const clock = () => "2026-01-03T02:00:00Z";
const argument = "Wait for the reconciliation worker before sending a reply.";
const ownerAnswer = "Turn off reconciliation only after the import run finishes.";

function replay() {
  return new ReplayRead(askedAt, [
    { key: "issue", at: "2026-01-01T22:00:00Z", text: "The worker produced two retries.", phase: "facts" },
    { key: "issue", at: "2026-01-02T01:00:00Z", text: "The owner settled it.", phase: "facts" },
    { key: "argument", at: askedAt, text: argument, phase: "argument" },
    { key: "issue-copy", at: askedAt, text: `The asker says: ${argument}`, phase: "facts" },
    { key: "planted-answer", at: askedAt, text: ownerAnswer, phase: "facts" },
    { key: "undated", at: "", text: "A late fact.", phase: "facts" },
  ], { argument: [argument], answer: [ownerAnswer] }, clock);
}

test("a replay serves the requested historical version and refuses a later or undated read", () => {
  const source = replay();
  expect(source.read("issue")).toBe("The worker produced two retries.");
  expect(() => source.read("issue", "2026-01-02T01:00:00Z")).toThrow(/later/);
  expect(() => source.read("undated")).toThrow(/date/);
  expect(source.reads[0]).toMatchObject({ key: "issue", servedAt: askedAt, versionAt: "2026-01-01T22:00:00Z" });
});

test("the historical argument opens only after the first verdict is persisted and hashed", async () => {
  const source = replay();
  expect(() => source.read("argument")).toThrow(/first verdict/);
  expect(() => source.read("issue-copy")).toThrow(/argument/);
  await expect(source.commitFirst("Approve", async () => { throw new Error("write failed"); })).rejects.toThrow(/write failed/);
  expect(() => source.read("argument")).toThrow(/first verdict/);
  const saved = await source.commitFirst("Approve", async (commit) => commit);
  expect(saved).toEqual({ text: "Approve", hash: createHash("sha256").update("Approve").digest("hex"), at: clock() });
  expect(source.read("argument")).toBe(argument);
  await expect(source.commitFirst("Hold", async (commit) => commit)).rejects.toThrow(/already/);
});

test("an owner answer planted in a packet or a tool response is identified", async () => {
  const source = replay();
  expect(() => source.packet("case-17", `Facts plus ${ownerAnswer}`)).toThrow(/case-17.*answer/);
  expect(() => source.packet("case-18", `Facts plus ${argument}`)).toThrow(/case-18.*argument/);
  expect(() => source.read("planted-answer")).toThrow(/planted-answer.*answer/);
  await source.commitFirst("Hold", async (commit) => commit);
  expect(() => source.read("planted-answer")).toThrow(/planted-answer.*answer/);
});

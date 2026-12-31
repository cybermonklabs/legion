import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { holdsPhrase, ReplayRead, withoutEarlier } from "../replay-read";

const askedAt = "2026-01-02T00:00:00Z";
const clock = () => "2026-01-03T02:00:00Z";
const argument = "Wait for the reconciliation worker before sending a reply.";
const ownerAnswer = "Turn off reconciliation only after the import run finishes.";

function replay() {
  return new ReplayRead(
    askedAt,
    [
      {
        key: "issue",
        at: "2026-01-01T22:00:00Z",
        text: "The worker produced two retries.",
        phase: "facts",
      },
      { key: "issue", at: "2026-01-02T01:00:00Z", text: "The owner settled it.", phase: "facts" },
      { key: "argument", at: askedAt, text: argument, phase: "argument" },
      { key: "issue-copy", at: askedAt, text: `The asker says: ${argument}`, phase: "facts" },
      { key: "planted-answer", at: askedAt, text: ownerAnswer, phase: "facts" },
      { key: "undated", at: "", text: "A late fact.", phase: "facts" },
    ],
    { argument: [argument], answer: [ownerAnswer] },
    clock
  );
}

test("a replay serves the requested historical version and refuses a later or undated read", () => {
  const source = replay();
  expect(source.read("issue")).toBe("The worker produced two retries.");
  expect(() => source.read("issue", "2026-01-02T01:00:00Z")).toThrow(/later/);
  expect(() => source.read("undated")).toThrow(/date/);
  expect(source.reads[0]).toMatchObject({
    key: "issue",
    servedAt: askedAt,
    versionAt: "2026-01-01T22:00:00Z",
  });
});

test("a replay selects the latest microsecond and refuses the next one", () => {
  const cut = "2026-04-01T05:00:00.123455Z";
  const latest = "2026-04-01T06:00:00.123454+01:00";
  const future = "2026-04-01T05:00:00.123456Z";
  const source = new ReplayRead(
    cut,
    [
      { key: "facts", at: "2026-04-01T05:00:00.123453Z", text: "older", phase: "facts" },
      { key: "facts", at: future, text: "later", phase: "facts" },
      { key: "facts", at: latest, text: "latest before the cut", phase: "facts" },
      { key: "later-only", at: future, text: "later", phase: "facts" },
    ],
    { answer: [], argument: [] }
  );
  expect(source.read("facts")).toBe("latest before the cut");
  expect(source.reads[0]?.versionAt).toBe(latest);
  expect(() => source.read("later-only")).toThrow("No dated version");
  expect(() => source.read("facts", future)).toThrow("later than the decision request");
});

test("the historical argument opens only after the first verdict is persisted and hashed", async () => {
  const source = replay();
  expect(() => source.read("argument")).toThrow(/first verdict/);
  expect(() => source.read("issue-copy")).toThrow(/argument/);
  await expect(
    source.commitFirst("Approve", async () => {
      throw new Error("write failed");
    })
  ).rejects.toThrow(/write failed/);
  expect(() => source.read("argument")).toThrow(/first verdict/);
  const saved = await source.commitFirst("Approve", async (commit) => commit);
  expect(saved).toEqual({
    text: "Approve",
    hash: createHash("sha256").update("Approve").digest("hex"),
    at: clock(),
  });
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

test("an answer or argument with quotes or line breaks is found in JSON evidence", () => {
  const answer = 'No, the word "promise" is overused.\n\nCut it.';
  const argument = "Render it?\nOffered options (choose one)\n- Render it";
  const source = new ReplayRead(askedAt, [], { answer: [answer], argument: [argument] });
  expect(() => source.packet("json", JSON.stringify({ note: answer }))).toThrow(
    /json: owner's answer/
  );
  expect(() => source.packet("json", JSON.stringify({ note: `Seen: ${argument}` }))).toThrow(
    /json: asker's argument/
  );
  expect(source.packet("plain", `Seen: ${answer.replace("Cut", "Keep")}`)).toBeTruthy();
});

test("a late option label is caught as a whole phrase in an early read", () => {
  const source = new ReplayRead(askedAt, [], { answer: [], argument: [], labels: ["Pause"] });
  expect(() => source.packet("facts", JSON.stringify({ text: "Choose: pause." }))).toThrow(
    /facts: asker's argument/
  );
  expect(
    source.packet("facts", JSON.stringify({ text: "The run was paused twice." }))
  ).toBeTruthy();
  expect(holdsPhrase("Option B, or option C", "option b")).toBe(true);
  expect(holdsPhrase("Option Bravo", "option b")).toBe(false);
  expect(holdsPhrase("anything", "  ")).toBe(false);
});

test("an exact earlier owner record may share the answer's words only under its own link", () => {
  const link = "dispatch://TEST-1/comment/c-1";
  const ask = { id: "a-2", issue_key: "TEST-2" };
  const earlier = [
    { link, at: "2026-01-01T00:00:00Z", text: "Yes" },
    { link: "dispatch://TEST-2/ask/a-2", at: "2026-01-01T00:00:00Z", text: "Yes" },
  ];
  const source = new ReplayRead(askedAt, [], { answer: ["Yes"], argument: [], earlier });
  const entry = (where: string, text = "Yes") => ({ evidence: [{ link: where, text }] });
  expect(source.packet("comment", JSON.stringify(entry(link)))).toBeTruthy();
  expect(
    source.packet("decision", JSON.stringify({ records: [{ link, quotes: ["Yes"] }] }))
  ).toBeTruthy();
  expect(
    source.packet("ask", JSON.stringify({ asks: [{ ...ask, answer: { selected: ["Yes"] } }] }))
  ).toBeTruthy();
  for (const planted of [
    entry("dispatch://TEST-1/comment/c-2"),
    entry(link, "Yes, ship it"),
    { evidence: [{ link, text: "Yes" }], note: "Yes" },
    { asks: [{ ...ask, summary: "Yes", answer: { selected: ["Yes"] } }] },
    { asks: [{ ...ask, answer: { selected: ["Yes"], comments: [{ body: "Yes" }] } }] },
    { asks: [{ id: "a-3", issue_key: "TEST-2", answer: { selected: ["Yes"] } }] },
  ]) {
    expect(() => source.packet("planted", JSON.stringify(planted))).toThrow(
      /planted: owner's answer/
    );
  }
  expect(withoutEarlier("not json Yes", earlier)).toBe("not json Yes");
  expect(
    () =>
      new ReplayRead(askedAt, [], {
        answer: [],
        argument: [],
        earlier: [{ ...earlier[0], at: "2026-01-02T00:00:01Z" }],
      })
  ).toThrow(/not dated at or before/);
});

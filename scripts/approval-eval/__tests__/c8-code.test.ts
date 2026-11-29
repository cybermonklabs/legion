import { expect, test } from "bun:test";
import * as c8 from "../c8";
import { rowForItem } from "../owner-evidence";
import type { CachedEvidence } from "../round-io";

const row = rowForItem(
  {
    id: "C1",
    t: "2026-01-03T00:00:00Z",
    item: "dispatch://ACME-1/ask/abcd",
    bar: "act",
    settled_by: "private label",
  },
  []
);
const cache: CachedEvidence = {
  version: 1,
  caseId: row.caseId,
  builtAt: "2026-01-01T00:00:00Z",
  issueTitle: null,
  documents: [],
  examples: 0,
  nearest: null,
  ownerWords: [],
};

test("C8 names unavailable historical code without substituting a present-day file", () => {
  const packet = c8.buildC8Packet(
    { ...row, question: "Does src/cache.ts implement the requested change?" },
    cache,
    [],
    []
  );
  expect(packet.packet).toContain("src/cache.ts");
  expect(packet.packet).toContain("no snapshot as of the case time is available");
  expect(Reflect.get(packet, "unknownReason")).toBeUndefined();
});

test("C8 does not treat an ordinary document or non-code question as unavailable code", () => {
  const packet = c8.buildC8Packet(
    { ...row, question: "Should the proposal in design.md use the shorter heading?" },
    cache,
    [],
    []
  );
  expect(packet.codeReferences).toEqual([]);
});

test("C8 counts arm answers, not code-naming packets, as UNKNOWN", () => {
  const read = c8.c8UnknownCounts([
    { kind: "approval", arm: "none" },
    { kind: "question", arm: "skill" },
  ]);
  expect(read).toEqual({
    approval: { skill: 0, none: 1, previous: 0 },
    question: { skill: 1, none: 0, previous: 0 },
  });
});

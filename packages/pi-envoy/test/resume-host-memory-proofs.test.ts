import { describe, expect, test } from "bun:test";
import { withoutResume } from "./resume-host-fixture";
import { recordWithCheckedProofs } from "./resume-host-memory-proofs";

const PARTIAL = [
  { type: "session", id: "session" },
  { type: "message", id: "one" },
  { type: "compaction", id: "older", resume: { carried: ["an older record"] } },
  { type: "message", id: "two" },
  { type: "message", id: "cut" },
]
  .map((entry) => `${JSON.stringify(entry)}\n`)
  .join("");
const FULL = withoutResume(PARTIAL);
/** Where the lines of `one`, `two` and `cut` start in both files. */
const [ONE, TWO, CUT] = [34, 140, 170];
/** Oh My Pi's `storedLineTerm` and `addStoredLineTerm` gave these sums for the two files. */
const PARTIAL_ONE = 353240751518712;
const FULL_ONE = 1681045789305134;
const EITHER_TWO = 955394595343143;

interface Item {
  line: { start: number };
  role: string;
  proof?: number;
}

function record(one: number, change: (items: { one: Item; two: Item }) => void = () => {}) {
  const items: { one: Item; two: Item } = {
    one: { line: { start: ONE }, role: "user", proof: one },
    two: { line: { start: TWO }, role: "assistant", proof: EITHER_TWO },
  };
  change(items);
  return stored({ items, proofEnd: CUT });
}

function stored(state: object) {
  const text = Bun.zstdCompressSync(Buffer.from(JSON.stringify(state)));
  return {
    version: 3,
    cutEntryId: "cut",
    reducers: { digest: "same", states: { "core.memory-transcript": text.toString("base64") } },
  };
}

describe("a comparison of two resume records", () => {
  test("passes over proofs that differ because each is right for its own arm's file", () => {
    const composed = recordWithCheckedProofs(PARTIAL, record(PARTIAL_ONE));
    expect(composed).toBe(recordWithCheckedProofs(FULL, record(FULL_ONE)));
    expect(JSON.parse(composed).reducers.states["core.memory-transcript"].items.two).toEqual({
      line: { start: TWO },
      role: "assistant",
      proof: "checked",
    });
  });

  test("refuses a proof that is right for the other arm's file alone", () => {
    expect(() => recordWithCheckedProofs(PARTIAL, record(FULL_ONE))).toThrow(
      `the memory proof of item one is ${FULL_ONE}, and its arm's stored lines give ${PARTIAL_ONE}`
    );
  });

  test("keeps an item that one arm alone proves, and any other change of an item, in the text", () => {
    const composed = recordWithCheckedProofs(PARTIAL, record(PARTIAL_ONE));
    const unproved = record(FULL_ONE, ({ two }) => {
      delete two.proof;
    });
    expect(recordWithCheckedProofs(FULL, unproved)).not.toBe(composed);
    const changed = record(FULL_ONE, ({ two }) => {
      two.role = "user";
    });
    expect(recordWithCheckedProofs(FULL, changed)).not.toBe(composed);
  });

  test("refuses proofs that end elsewhere than at the record's cut, and a record that proves nothing", () => {
    const early = stored({ items: {}, proofEnd: TWO });
    expect(() => recordWithCheckedProofs(PARTIAL, early)).toThrow(
      "the memory proofs end at entry two, not at the record's cut cut"
    );
    const none = stored({ items: { one: { line: { start: ONE } } }, proofEnd: CUT });
    expect(() => recordWithCheckedProofs(PARTIAL, none)).toThrow("proves no memory item");
  });
});

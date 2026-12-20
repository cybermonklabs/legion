import { beforeEach, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type EntryState, type GraphEntry, parseGraphEntry } from "../graph/entry.ts";
import { sha256Hex } from "../graph/frontmatter.ts";
import { main } from "../graph/shadow.ts";
import {
  A,
  CLOSE,
  fenced,
  harness,
  openItem,
  readEntries,
  recordText,
} from "./fixtures/shadow-harness.ts";

const scratch = temporaryDirectories("graph-shadow-reversal");
let state: string;
beforeEach(() => {
  state = scratch();
});

function entries(): GraphEntry[] {
  return readEntries(state);
}

const EARLIER_ACT = "01930000-0000-7000-8000-0000000000f1";
const REVERSED_LINE = `Reversed at the owner's word: owner proxy entry ${EARLIER_ACT}`;

const NO_LINE = `has no line "${REVERSED_LINE}"`;

test.each([
  [
    "its body holds the reversal line",
    `\n${REVERSED_LINE}\n`,
    "reversed",
    "Reversed by the owner.",
  ],
  [
    "it holds the line as a list item",
    `\n- ${REVERSED_LINE}\n`,
    "reversed",
    "Reversed by the owner.",
  ],
  ["its body has no reversal line", "\nThe owner wrote again.\n", "retry", NO_LINE],
  [
    "its line names another entry",
    "\nReversed at the owner's word: owner proxy entry 01930000-0000-7000-8000-0000000000f2\n",
    "retry",
    NO_LINE,
  ],
  [
    "its line names an entry whose id starts with that entry's",
    `\n${REVERSED_LINE}0\n`,
    "retry",
    NO_LINE,
  ],
  [
    "its line lacks a word",
    `\nReversed at the owner's word: owner entry ${EARLIER_ACT}\n`,
    "retry",
    NO_LINE,
  ],
  ["its line has more text after it", `\n${REVERSED_LINE} once Ada signs\n`, "retry", NO_LINE],
  ["its line has text before it", `\nNot yet. ${REVERSED_LINE}\n`, "retry", NO_LINE],
  [
    // The record's frontmatter is the graph's, not the owner's words in the body.
    "its line is only in the frontmatter",
    "\nThe owner wrote again.\n",
    "retry",
    NO_LINE,
    `${REVERSED_LINE}\n`,
  ],
] as [string, string, EntryState, string, string?][])(
  "a judge's reversal stands only when the record says so: %s",
  async (_name, body, expected, reason, front = "") => {
    // The item's last act, judged yesterday on the record before its owner's edit.
    const act = parseGraphEntry({
      kind: "graph_items",
      id: EARLIER_ACT,
      at: "2026-12-09T10:00:00.000Z",
      session: "judge-0",
      item: A,
      revision: sha256Hex(recordText(A)),
      roles: ["owner"],
      mode: "shadow",
      state: "final",
      ...CLOSE,
      sha_after: null,
      sha_expected: null,
      reverse: null,
    });
    writeFileSync(join(state, "entries.jsonl"), `${JSON.stringify(act)}\n`);
    const h = harness({
      owner: [openItem(A, "2026-11-01", body)],
      waiting: [],
      bodies: { [A]: body },
      fronts: { [A]: front },
      answers: {
        [A]: [
          () => ({
            text: fenced({
              verdict: null,
              act: null,
              reason: "Reversed by the owner.",
              reversed: true,
            }),
          }),
        ],
      },
    });
    expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
    const judged = entries().filter((e) => e.id !== EARLIER_ACT);
    expect(judged.map((e) => e.state)).toEqual(["in_progress", expected]);
    expect(judged.at(-1)?.reason).toContain(reason);
  }
);

import { afterAll, describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  censusReport,
  changedReaders,
  liveClass,
  type PmNode,
  type Reading,
  readRows,
  repliedBlockChanged,
  type StoredText,
  Tally,
  textClasses,
} from "../reading-change-census.ts";

const work = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "reading-change-census-test-"));
afterAll(() => rmSync(work, { recursive: true, force: true }));

const counts = {
  version: 1,
  comment: 0,
  message: 0,
  ask: 1,
  review: 0,
  priority: 0,
  live: 0,
  issue: 1,
  replied: 0,
};

function rowsFile(name: string, lines: readonly object[]): string {
  const path = join(work, name);
  writeFileSync(path, lines.map((line) => `${JSON.stringify(line)}\n`).join(""));
  return path;
}

const snapshotRow = {
  k: "snapshot",
  database: "dispatch",
  transaction_started: "2026-12-13T12:00:00Z",
  snapshot: "100:100:",
  counts,
};
const dataRows = [
  { k: "version", id: "v", artifact: "a", latest: true, approved: false, md: "text\n" },
  {
    k: "ask",
    id: "q",
    question: "Which?",
    options: [{ id: "o", label: "A", description: "" }],
    answer: null,
    resolution: { reason: "Settled." },
  },
  { k: "issue", key: "SEED-1" },
];

describe("reading the database's rows", () => {
  test("a read without the snapshot row counts nothing, as a statement cancelled at its timeout prints none", () => {
    expect(() => readRows(rowsFile("no-snapshot.txt", dataRows), join(work, "a"))).toThrow(
      /no snapshot row/
    );
  });

  test("a read that holds fewer rows of a source than its snapshot counted fails", () => {
    const cut = rowsFile("cut.txt", [snapshotRow, ...dataRows.filter((row) => row.k !== "ask")]);
    expect(() => readRows(cut, join(work, "b"))).toThrow(/ask 0 of 1/);
  });

  test("a whole read gives each stored text once, an ask as its parts, and the snapshot", () => {
    const corpus = readRows(rowsFile("whole.txt", [snapshotRow, ...dataRows]), join(work, "c"));
    const texts = readFileSync(corpus.texts, "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as StoredText);
    expect(texts.map((text) => [text.id, text.source])).toEqual([
      ["version/v", "document-version"],
      ["ask/q/question", "ask-question"],
      ["ask/q/option/o/label", "ask-option-label"],
      ["ask/q/resolution", "ask-resolution"],
    ]);
    expect(corpus.snapshot.snapshot).toBe("100:100:");
    expect(readFileSync(corpus.issues, "utf8").trim()).toBe("SEED-1");
  });
});

const code: PmNode = { type: "code_block", content: [{ type: "text", text: "code" }] };
const paragraphTwo: PmNode = { type: "paragraph", content: [{ type: "text", text: "2. b" }] };
const listTwo: PmNode = {
  type: "ordered_list",
  attrs: { order: 2 },
  content: [
    { type: "list_item", content: [{ type: "paragraph", content: [{ type: "text", text: "b" }] }] },
  ],
};
const baseTree: PmNode = { type: "doc", content: [code, paragraphTwo] };
const correctedTree: PmNode = { type: "doc", content: [code, listTwo] };
const plainTree: PmNode = {
  type: "doc",
  content: [{ type: "paragraph", content: [{ type: "text", text: "x" }] }],
};

function version(latest: boolean, approved: boolean): StoredText {
  return { id: "version/v", source: "document-version", artifact: "a", latest, approved };
}

describe("the classes of a stored text", () => {
  test("a version whose readings agree is in no class, approved or earlier", () => {
    const same: Reading = { display: plainTree, write: { tree: plainTree } };
    expect(textClasses(version(false, true), same, same, false)).toEqual([]);
  });

  test("an approved earlier version whose list starts at 2 after the change is counted as both", () => {
    const base: Reading = { display: baseTree, write: { tree: baseTree } };
    const corrected: Reading = { display: correctedTree, write: { tree: correctedTree } };
    expect(textClasses(version(false, true), base, corrected, false)).toEqual([
      "block type or nesting",
      "list start number",
      "block starts or rows",
      "approved version",
      "earlier version",
    ]);
  });

  test("a body the change makes a write refuse, for the ask it now reads, is in both classes", () => {
    const body: StoredText = { id: "message/m", source: "direct-message" };
    const base: Reading = { display: plainTree, check: "ok" };
    const corrected: Reading = {
      display: plainTree,
      check: "*itemblocks.DecisionBlock: body block 2 (ordered_list) holds an ask block",
    };
    expect(textClasses(body, base, corrected, false)).toEqual([
      "ask recognized or no longer",
      "write refused or accepted",
    ]);
  });

  test("a reference the display moves into code is counted even where both trees keep their types", () => {
    const body: StoredText = { id: "comment/c", source: "issue-comment" };
    const base: Reading = { display: plainTree, shown: [{ ref: "SEED-1", code: false }] };
    const corrected: Reading = { display: plainTree, shown: [{ ref: "SEED-1", code: true }] };
    expect(textClasses(body, base, corrected, false)).toEqual([
      "reference or mention moved into or out of code",
    ]);
  });

  test("a Go reader that refuses a text in one tree alone reads it otherwise", () => {
    const body: StoredText = { id: "comment/c", source: "issue-comment" };
    const blocks = [{ type: "paragraph", from: 0, to: 5, hash: "h" }];
    expect(
      textClasses(
        body,
        { display: plainTree, split: { blocks }, shown: [{ ref: "SEED-1", code: false }] },
        {
          display: plainTree,
          split: { refused: "mdengine: the call passed its CPU time limit" },
          shown: [{ code: false, refused: "mdengine: the call passed its CPU time limit" }],
        },
        false
      )
    ).toEqual(["block starts or rows", "reference or mention moved into or out of code"]);
  });

  test("an ask AskGate reads in one tree alone is an ask recognized, by AskGate's reader", () => {
    const body: StoredText = { id: "message/m", source: "direct-message" };
    const base: Reading = { display: plainTree, gateAsks: [] };
    const corrected: Reading = { display: plainTree, gateAsks: [{ id: "window", text: "Which?" }] };
    expect(textClasses(body, base, corrected, false)).toEqual(["ask recognized or no longer"]);
    expect(changedReaders(base, corrected)).toEqual(["askgate asks"]);
  });
});

describe("a block a reply answers", () => {
  const block = { node: "comment/c#b-1", owner: "comment/c", type: "paragraph", hash: "h1" };

  test("is changed where the change merges its text into another block", () => {
    const base = [[{ type: "paragraph", from: 9, to: 13, hash: "h1" }]];
    const corrected = [[{ type: "ordered_list", from: 9, to: 28, hash: "h2" }]];
    expect(repliedBlockChanged(block, base, corrected)).toBe(true);
  });

  test("keeps its id where only its type changes, since the re-index matches a block by its text", () => {
    const base = [[{ type: "paragraph", from: 9, to: 13, hash: "h1" }]];
    const corrected = [[{ type: "ordered_list", from: 9, to: 13, hash: "h1" }]];
    expect(repliedBlockChanged(block, base, corrected)).toBe(false);
  });

  test("is not the change's where the base's split does not hold it either", () => {
    const stale = [[{ type: "paragraph", from: 0, to: 5, hash: "other" }]];
    expect(repliedBlockChanged(block, stale, stale)).toBeUndefined();
  });
});

describe("a live document", () => {
  const explained = [
    { base: { write: { tree: baseTree } }, corrected: { write: { tree: correctedTree } } },
  ];

  test("whose tree holds the base reading's block of a stored class text is counted", () => {
    expect(liveClass(baseTree, explained)).toBe("actual");
  });

  test("whose tree holds that shape with no stored version that explains it is only bounded", () => {
    const unexplained = [
      { base: { write: { tree: plainTree } }, corrected: { write: { tree: plainTree } } },
    ];
    expect(liveClass(baseTree, unexplained)).toBe("bound");
  });

  test("whose tree holds no such paragraph is outside the class", () => {
    const bullet: PmNode = {
      type: "doc",
      content: [code, { type: "paragraph", content: [{ type: "text", text: "1. b" }] }],
    };
    expect(liveClass(bullet, [])).toBe("none");
    expect(liveClass(plainTree, explained)).toBe("none");
  });
});

describe("the report's completeness", () => {
  const snapshot = { database: "d", transactionStarted: "t", snapshot: "1:1:", counts: {} };

  test("a run in which a TypeScript reader gave no reading of some text is incomplete", () => {
    const tally = new Tally();
    tally.typescriptMissing["issue-comment"] = 1;
    const report = censusReport(snapshot, tally);
    expect(report.complete).toBe(false);
    expect(report.unknown.map((one) => one.what)).toContain(
      "issue-comment texts a TypeScript reader gave no reading of"
    );
  });

  test("an engine that throws on a text in one tree alone reads it otherwise", () => {
    const tree: PmNode = { type: "doc", content: [] };
    expect(
      changedReaders(
        { engine: tree, engineReadOnly: tree, gateAsks: [] },
        { engine: { error: "boom" }, engineReadOnly: tree, gateAsks: [] }
      )
    ).toEqual(["engine"]);
  });
});

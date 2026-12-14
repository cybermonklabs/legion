import { afterAll, describe, expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { until } from "@legion/test-fixtures/wait";
import {
  census,
  censusReport,
  changedReaders,
  failureClass,
  holdsWriterShape,
  liveClass,
  type PmNode,
  type Reading,
  raiseEngineLimits,
  readRows,
  refused,
  repliedBlockStanding,
  rowTexts,
  type StoredText,
  Tally,
  textClasses,
  treeSpecs,
  withEngineReading,
} from "../reading-change-census.ts";
import { censusBun, censusChildEnvironment } from "./census-child-environment.ts";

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
  read_only: "on",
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

  test("a read whose transaction was not read-only is refused", () => {
    const writable = rowsFile("writable.txt", [{ ...snapshotRow, read_only: "off" }, ...dataRows]);
    expect(() => readRows(writable, join(work, "d"))).toThrow(/not read-only/);
  });

  test("a priority's description is keyed by its node's kind and id, the table's key", () => {
    const ids = ["priority", "goal"].flatMap((kind) =>
      rowTexts({ k: "priority", kind, id: "p", md: "Ship it." }).map((text) => text.id)
    );
    expect(ids).toEqual(["priority/priority/p", "priority/goal/p"]);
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
          split: { refused: "the body is refused" },
          shown: [{ code: false, refused: "the body is refused" }],
        },
        false
      )
    ).toEqual(["block starts or rows", "reference or mention moved into or out of code"]);
  });

  test("a question block AskGate reads in one tree alone is an ask recognized", () => {
    const body: StoredText = { id: "message/m", source: "direct-message" };
    const base: Reading = { display: plainTree, gateBlocks: [] };
    const corrected: Reading = {
      display: plainTree,
      gateBlocks: [{ id: "window", attributes: { id: "window" } }],
    };
    expect(textClasses(body, base, corrected, false)).toEqual(["ask recognized or no longer"]);
    expect(changedReaders(base, corrected)).toEqual(["askgate question blocks"]);
  });
});

describe("AskGate's question blocks", () => {
  test("are read by their opening line, so a change to a block's body alone is none", () => {
    const input = rowsFile("asks-in.jsonl", [
      { id: "asked", md: ":::ask{#q}\nWhich one?\n:::\n" },
      { id: "reworded", md: ":::ask{#q}\nWhich other one?\n:::\n" },
      { id: "reopened", md: ':::ask{#q urgency="high"}\nWhich one?\n:::\n' },
    ]);
    const output = join(work, "asks-out.jsonl");
    const reader = Bun.spawnSync([
      "bun",
      join(import.meta.dir, "..", "reading-change-census-asks.ts"),
      input,
      output,
    ]);
    expect(reader.exitCode).toBe(0);
    const [asked, reworded, reopened] = readFileSync(output, "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.stringify(JSON.parse(line).blocks));
    expect(JSON.parse(asked)).toHaveLength(1);
    expect(reworded).toBe(asked);
    expect(reopened).not.toBe(asked);
  });
});

describe("a block a reply answers", () => {
  const block = { node: "comment/c#b-1", owner: "comment/c", type: "paragraph", hash: "h1" };

  test("is removed or reworded where the change merges its text into another block", () => {
    const base = [[{ type: "paragraph", from: 9, to: 13, hash: "h1" }]];
    const corrected = [[{ type: "ordered_list", from: 9, to: 28, hash: "h2" }]];
    expect(repliedBlockStanding(block, base, corrected)).toBe("removed or reworded");
  });

  test("keeps its id where only its type changes, since the re-index matches a block by its text", () => {
    const base = [[{ type: "paragraph", from: 9, to: 13, hash: "h1" }]];
    const corrected = [[{ type: "ordered_list", from: 9, to: 13, hash: "h1" }]];
    expect(repliedBlockStanding(block, base, corrected)).toBe("kept");
  });

  test("whose text the change holds in fewer blocks, one at least, keeps an id nobody can name", () => {
    const base = [
      [
        { type: "paragraph", from: 0, to: 4, hash: "h1" },
        { type: "paragraph", from: 6, to: 10, hash: "h1" },
      ],
    ];
    const corrected = [[{ type: "ordered_list", from: 0, to: 10, hash: "h1" }]];
    expect(repliedBlockStanding(block, base, corrected)).toBe("same text removed");
  });

  test("is not the change's where the base's split does not hold it either", () => {
    const stale = [[{ type: "paragraph", from: 0, to: 5, hash: "other" }]];
    expect(repliedBlockStanding(block, stale, stale)).toBe("not in the base");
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
    tally.typescriptMissing["document-version"] = 1;
    const report = censusReport(snapshot, tally);
    expect(report.complete).toBe(false);
    expect(report.unknown.map((one) => one.what)).toContain(
      "issue-comment texts a TypeScript reader gave no reading of"
    );
    const versions = report.unknown.find(
      (one) => one.what === "document-version texts a TypeScript reader gave no reading of"
    );
    expect(versions?.why).toContain("the class of a live document");
  });

  test("a text a reader did not read in one tree is no reading, counted once by source with each reader named", () => {
    const tally = new Tally();
    const text: StoredText = { id: "comment/c", source: "issue-comment" };
    const limit = "mdengine: the call passed its CPU time limit";
    expect(
      tally.unreadBy(text, { unread: { split: limit } }, { unread: { split: limit, check: limit } })
    ).toBe(true);
    expect(tally.unreadBy(text, { display: plainTree }, { display: plainTree })).toBe(false);
    tally.unreadBy(
      { id: "version/v", source: "document-version" },
      {},
      { unread: { parse: limit } }
    );
    const report = censusReport(snapshot, tally);
    expect(report.complete).toBe(false);
    const comments = report.unknown.find((one) => one.what.startsWith("issue-comment texts"));
    expect(comments).toEqual(
      expect.objectContaining({
        what: "issue-comment texts a reader did not read (check, split)",
        items: 1,
      })
    );
    expect(comments?.why).toContain("every other reader's reading of such a text is left out too");
    const versions = report.unknown.find((one) => one.what.startsWith("document-version texts"));
    expect(versions?.why).toContain("the class of a live document");
  });

  test("an engine's throw that is no refusal is no reading of the engine's, and leaves the text unread", () => {
    const deep = "RangeError: Maximum call stack size exceeded.";
    const limited = withEngineReading({}, "engine", { unread: deep });
    expect(limited.engine).toBeUndefined();
    expect(limited.unread).toEqual({ engine: deep });
    expect(
      withEngineReading({}, "engine read-only", { err: "Error: unknown typed block x" })
        .engineReadOnly
    ).toEqual({ error: "Error: unknown typed block x" });
  });

  test("an engine's refusal is told from its defects as the engine host tells them", () => {
    expect(refused(Object.assign(new Error("too many elements"), { kind: "elements" }))).toBe(true);
    expect(refused(Object.assign(new Error("no node"), { code: "parserMatchError" }))).toBe(true);
    expect(refused(new Error("unknown typed block `x`"))).toBe(true);
    expect(refused(new Error("line 3: a typed block opening continues a paragraph"))).toBe(true);
    expect(refused(new TypeError("unknown typed block `x`"))).toBe(false);
    expect(refused(new RangeError("Maximum call stack size exceeded."))).toBe(false);
    expect(refused(new Error("Cannot read properties of undefined"))).toBe(false);
  });

  test("two different refusals of one text are a change of that reader", () => {
    const refusedAs = (why: string): Reading => ({ parse: { refused: why } });
    expect(changedReaders(refusedAs("line 2: x"), refusedAs("line 3: x"))).toContain("go parse");
    expect(changedReaders(refusedAs("line 2: x"), refusedAs("line 2: x"))).not.toContain(
      "go parse"
    );
    expect(changedReaders({ engine: { error: "a" } }, { engine: { error: "b" } })).toContain(
      "engine"
    );
  });

  test("a document's newest version read as its head otherwise in one tree is a reader's change", () => {
    expect(
      changedReaders({ display_latest: baseTree }, { display_latest: correctedTree })
    ).toContain("go display latest");
  });

  test("a failed step is named by its log's class, which quotes none of the log", () => {
    const stored = "Secret stored words";
    const go = `=== RUN TestReadingCensusDump\n--- FAIL: TestReadingCensusDump (0.01s)\n    read: ${stored}\n`;
    expect(failureClass(go)).toBe("a failed test");
    expect(failureClass(`error: ${stored}\n`)).toBe("a thrown error");
    expect(failureClass("RangeError: Maximum call stack size exceeded.\n")).toBe(
      "Bun's runtime ran out of call stack"
    );
    expect(failureClass(stored)).toBe("no class this script knows");
  });

  test("names the replies and mentions it could not judge, where there are any, and its limits", () => {
    const tally = new Tally();
    tally.replies.stale = 2;
    tally.replies.sameText = 1;
    tally.unresolved["issue-comment"] = 1;
    const report = censusReport(snapshot, tally);
    const named = new Map(report.unknown.map((one) => [one.what, one.items]));
    expect(
      named.get("replies whose block's indexed hash matches no block of the base's split")
    ).toBe(2);
    expect(
      named.get(
        "replies whose block's text the change's split holds in fewer blocks than the base's, one at least"
      )
    ).toBe(1);
    expect(named.get("issue-comment texts with a #id or a short id")).toBe(1);
    expect(named.has("replies whose block has no block row the read found")).toBe(false);
    expect(report.complete).toBe(true);
    expect(report.engineLimits).toContain("30 minutes of CPU time and 6 GiB of heap");
  });

  test("an engine that throws on a text in one tree alone reads it otherwise", () => {
    const tree: PmNode = { type: "doc", content: [] };
    expect(
      changedReaders(
        { engine: tree, engineReadOnly: tree, gateBlocks: [] },
        { engine: { error: "boom" }, engineReadOnly: tree, gateBlocks: [] }
      )
    ).toEqual(["engine"]);
  });
});

describe("a census run", () => {
  const options = { printSql: false, json: false, base: "HEAD" };

  test("without a change to compare is refused, since both trees would be the base", async () => {
    await expect(
      census({ ...options, rows: join(work, "unchanged-rows.txt"), work: join(work, "unchanged") })
    ).rejects.toThrow(/--corrected or --corrected-patch is required/);
  });

  test("raises each tree's engine limits, and refuses a tree that states them otherwise", () => {
    const engineFile = (tree: string) =>
      join(tree, "packages/envoy/internal/dispatch/mdengine/engine.go");
    const stated = (tree: string, cpu: string) => {
      mkdirSync(join(tree, "packages/envoy/internal/dispatch/mdengine"), { recursive: true });
      writeFileSync(
        engineFile(tree),
        `const (\n\tDefaultCPULimit = ${cpu}\n\tDefaultHeapLimit = 934 << 20\n)\n`
      );
      return tree;
    };
    const raised = stated(join(work, "limits"), "33 * time.Second");
    raiseEngineLimits(raised);
    expect(readFileSync(engineFile(raised), "utf8")).toBe(
      "const (\n\tDefaultCPULimit = 30 * time.Minute\n\tDefaultHeapLimit = 6 << 30\n)\n"
    );
    const otherwise = stated(join(work, "limits-otherwise"), "40 * time.Second");
    expect(() => raiseEngineLimits(otherwise)).toThrow(/does not state DefaultCPULimit/);
  });

  test("whose corrected revision names the base's commit, with no patch, is refused", () => {
    const repository = join(work, "repository");
    mkdirSync(repository);
    const fixture = Object.fromEntries(
      Object.entries(process.env).filter(([name]) => !/^(GIT_|LEGION_|JJ_|GH_|GITHUB_)/.test(name))
    );
    const git = (...args: string[]) =>
      expect(
        Bun.spawnSync(
          ["git", "-c", "user.name=census", "-c", "user.email=census@example.com", ...args],
          { cwd: repository, env: { ...fixture, HOME: repository, GIT_CONFIG_NOSYSTEM: "1" } }
        ).exitCode
      ).toBe(0);
    git("init", "--quiet");
    git("commit", "--quiet", "--allow-empty", "--no-verify", "-m", "base");
    git("tag", "base");
    const same = { ...options, corrected: "base", work: join(work, "same") };
    expect(() => treeSpecs(same, repository)).toThrow(/names the commit --base HEAD names/);
    expect(treeSpecs({ ...same, correctedPatch: "change.diff" }, repository)[1]).toEqual({
      name: "corrected",
      rev: "base",
      patch: "change.diff",
    });
  });

  test("with its work directory outside $TMPDIR is refused, since that directory holds stored text", async () => {
    const outside = join(tmpdir(), "..", "reading-change-census-outside");
    await expect(
      census({
        ...options,
        correctedPatch: "change.diff",
        rows: join(work, "outside-rows.txt"),
        work: outside,
      })
    ).rejects.toThrow(/not under \$TMPDIR/);
  });

  test("that fails removes the stored text it wrote, its rows among it", async () => {
    const failed = join(work, "failed");
    const rows = rowsFile("failing.txt", dataRows);
    await expect(
      census({ ...options, correctedPatch: "change.diff", rows, work: failed })
    ).rejects.toThrow(/no snapshot row/);
    expect(existsSync(join(failed, "texts.jsonl"))).toBe(false);
    expect(existsSync(join(failed, "issues.txt"))).toBe(false);
    expect(existsSync(rows)).toBe(false);
  });

  test("writes the stored text it reads for its owner alone", () => {
    const read = join(work, "private");
    const corpus = readRows(rowsFile("private.txt", [snapshotRow, ...dataRows]), read);
    const mode = (path: string) => statSync(path).mode & 0o777;
    expect([mode(read), mode(corpus.texts), mode(corpus.issues)]).toEqual([0o700, 0o600, 0o600]);
  });

  test("stopped by SIGTERM removes the stored text it holds", async () => {
    const stopped = join(work, "stopped");
    const home = join(work, "stopped-home");
    const bin = join(work, "stopped-bin");
    mkdirSync(home);
    mkdirSync(bin);
    // A git that never answers holds the run at its trees' archives, with the texts on disk.
    writeFileSync(join(bin, "git"), "#!/bin/sh\nexec sleep 30\n", { mode: 0o755 });
    const rows = rowsFile("stopped-rows.txt", [snapshotRow, ...dataRows]);
    const child = Bun.spawn(
      [
        censusBun,
        join(import.meta.dir, "..", "reading-change-census.ts"),
        ...["--rows", rows, "--base", "HEAD"],
        ...["--corrected-patch", "change.diff", "--work", stopped],
      ],
      {
        env: censusChildEnvironment(home, { CC: "/bin/sh", PATH: `${bin}:${process.env.PATH}` }),
        stdout: "ignore",
        stderr: "ignore",
      }
    );
    await until("the census reached its trees' archives", () =>
      existsSync(join(stopped, "base-archive.log"))
    );
    child.kill("SIGTERM");
    expect(await child.exited).toBe(143);
    expect(existsSync(join(stopped, "texts.jsonl"))).toBe(false);
    expect(existsSync(rows)).toBe(false);
  });
});

describe("a live tree the change's writer writes otherwise", () => {
  const item = (spread: boolean, ...content: PmNode[]): PmNode => ({
    type: "list_item",
    attrs: { spread },
    content,
  });
  const list = (...items: PmNode[]): PmNode => ({ type: "bullet_list", content: items });
  const paragraph = (text?: string): PmNode =>
    text === undefined
      ? { type: "paragraph" }
      : { type: "paragraph", content: [{ type: "text", text }] };
  const doc = (...content: PmNode[]): PmNode => ({ type: "doc", content });

  test("is a spread item holding, before its last block, a list ending in an empty item", () => {
    const shape = item(true, paragraph(), list(item(false, paragraph())), paragraph("text"));
    expect(holdsWriterShape(doc(list(shape)))).toBe(true);
    expect(holdsWriterShape(doc({ type: "blockquote", content: [list(shape)] }))).toBe(true);
  });

  // In a typed block in a quote the quote's rule gives the blank line to the inner list, so the
  // item stays tight and the list it holds is the one spread.
  test("is a tight item whose list ending in an empty item is spread, before the item's last block", () => {
    const spreadList: PmNode = {
      type: "bullet_list",
      attrs: { spread: true },
      content: [item(false, paragraph())],
    };
    const shape = item(false, paragraph(), spreadList, paragraph("text"));
    const typed: PmNode = { type: "callout", attrs: { kind: "note" }, content: [list(shape)] };
    expect(holdsWriterShape(doc({ type: "blockquote", content: [typed] }))).toBe(true);
  });

  test("is not a tight item, a list that is the item's last block, or one ending in words", () => {
    const tight = item(false, paragraph(), list(item(false, paragraph())), paragraph("text"));
    const last = item(true, paragraph("a"), list(item(false, paragraph())));
    const words = item(true, paragraph(), list(item(false, paragraph("w"))), paragraph("text"));
    for (const node of [tight, last, words]) expect(holdsWriterShape(doc(list(node)))).toBe(false);
  });
});

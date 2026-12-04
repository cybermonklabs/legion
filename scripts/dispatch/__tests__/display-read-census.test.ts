import { afterAll, describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { POST_HISTORY_PAGE_LIMIT } from "../../../packages/contracts/src/dispatch-api-constants.ts";
import askHistory from "../__fixtures__/census-ask-history.json" with { type: "json" };
import postHistory from "../__fixtures__/census-post-history.json" with { type: "json" };
import projectArtifacts from "../__fixtures__/census-project-artifacts.json" with { type: "json" };
import unitAnswers from "../__fixtures__/census-unit-answers.json" with { type: "json" };
import fixture from "../__fixtures__/display-read-census.json" with { type: "json" };
// The census fix's own exports are read through the module object, so that this file still loads
// at the base, where they are missing and the rows that use them fail one by one.
import * as census from "../display-read-census.ts";
import {
  CLASSES,
  canonicalTree,
  censusReport,
  classify,
  classifyBatch,
  type Group,
  get,
  isSubsequence,
  MIN_STORED_PARAGRAPH,
  type PmNode,
  paragraphs,
  Rate,
  readingMode,
  type StoredText,
  storedParagraphs,
  storedTextIn,
  storedTexts,
  type TextClass,
  versionOrder,
  visibleText,
} from "../display-read-census.ts";
import { holdDeadlines } from "./held-deadlines.ts";

/** One fixture case: the two readings of one text and the class the census puts it in. */
interface FixtureCase {
  readonly id: string;
  readonly group: Group;
  readonly markdown: string;
  /** `the readers` for a reading this repository's own two readers made of `markdown`, `written`
   * for a pair written by hand because no text produced it. */
  readonly from: string;
  readonly why: string;
  readonly go: PmNode | null;
  readonly browser: PmNode | null;
  readonly browserError?: string;
  readonly class: TextClass;
}

const cases = fixture.cases as unknown as readonly FixtureCase[];

function reading(one: FixtureCase) {
  return {
    go: one.go,
    browser: one.browser,
    ...(one.browserError === undefined ? {} : { browserError: one.browserError }),
  };
}

describe("the display read census classes a text", () => {
  for (const one of cases) {
    test(`${one.class}: ${one.id}`, () => {
      expect(classify(reading(one))).toBe(one.class);
    });
  }

  test("every class the census can report has a case", () => {
    expect([...new Set(cases.map((one) => one.class))].sort()).toEqual([...CLASSES].sort());
  });

  test("the readers themselves made every case but the nine the fixture says are written", () => {
    expect(cases.filter((one) => one.from === "written").map((one) => one.class)).toEqual([
      "format differs",
      "Go cannot read it",
      "Go loses text",
      "Go loses text",
      "Go loses text",
      "a target differs",
      "a target differs",
      "a target differs",
      "a target differs",
    ]);
  });

  test("a document version is held to the editing engine, every other text to the read-only one", () => {
    expect(readingMode("document-version")).toBe("version");
    expect(readingMode("comment")).toBe("latest");
    expect(readingMode("ask-answer")).toBe("latest");
  });
});

describe("the comparison the classes rest on", () => {
  test("block ids, null attributes and mark order do not make two trees differ", () => {
    const left: PmNode = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          attrs: { blockId: "b-1" },
          content: [
            {
              type: "text",
              text: "x",
              marks: [{ type: "strong" }, { type: "emphasis", attrs: { marker: "*" } }],
            },
          ],
        },
      ],
    };
    const right: PmNode = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          attrs: { blockId: "b-9", title: null },
          content: [
            {
              type: "text",
              text: "x",
              marks: [{ type: "emphasis", attrs: { marker: "*" } }, { type: "strong" }],
            },
          ],
        },
      ],
    };
    expect(canonicalTree(left)).toBe(canonicalTree(right));
  });

  test("an attribute that is not the block id does make them differ", () => {
    expect(canonicalTree({ type: "doc", attrs: { a: 1 } })).not.toBe(
      canonicalTree({ type: "doc", attrs: { a: 2 } })
    );
  });

  test("a short table body row is padded to the header's width", () => {
    const cell = (alignment: string): PmNode => ({
      type: "table_cell",
      attrs: { alignment, colspan: 1, colwidth: null, rowspan: 1 },
      content: [{ type: "paragraph" }],
    });
    const table = (row: readonly PmNode[]): PmNode => ({
      type: "doc",
      content: [
        {
          type: "table",
          content: [
            { type: "table_header_row", content: [cell("left"), cell("right")] },
            { type: "table_row", content: [...row] },
          ],
        },
      ],
    });
    // The padded cell takes its header cell's alignment, which is `right` here, so a row padded
    // with a `left` cell would not compare equal.
    expect(canonicalTree(table([cell("left")]))).toBe(
      canonicalTree(table([cell("left"), cell("right")]))
    );
    expect(canonicalTree(table([cell("left")]))).not.toBe(
      canonicalTree(table([cell("left"), cell("left")]))
    );
    // A row holding no cell is a table with no body row to either reader, and stays empty.
    expect(canonicalTree(table([]))).not.toBe(canonicalTree(table([cell("left"), cell("right")])));
  });

  test("the visible text is the text content of the DOM the browser's schema draws, where a hard break adds nothing", () => {
    expect(
      visibleText({
        type: "doc",
        content: [
          { type: "heading", content: [{ type: "text", text: "Head" }] },
          {
            type: "paragraph",
            content: [
              { type: "text", text: "a" },
              { type: "hardbreak" },
              { type: "text", text: "b" },
            ],
          },
        ],
      })
    ).toBe("Headab");
  });

  test("a subsequence is the whole with characters deleted, equality included", () => {
    expect(isSubsequence("ace", "abcde")).toBe(true);
    expect(isSubsequence("abcde", "abcde")).toBe(true);
    expect(isSubsequence("aec", "abcde")).toBe(false);
    expect(isSubsequence("", "abc")).toBe(true);
    expect(isSubsequence("abc", "")).toBe(false);
  });

  test("versions are read newest first, one document at a time round the documents", () => {
    expect(
      versionOrder([
        { artifact: "long", number: 1 },
        { artifact: "long", number: 2 },
        { artifact: "long", number: 3 },
        { artifact: "short", number: 1 },
      ])
    ).toEqual([
      { artifact: "long", number: 3 },
      { artifact: "short", number: 1 },
      { artifact: "long", number: 2 },
      { artifact: "long", number: 1 },
    ]);
    expect(versionOrder([])).toEqual([]);
  });
});

describe("the report", () => {
  const classed = cases.map((one) => ({
    id: one.id,
    group: one.group,
    class: one.class,
  }));
  const spent = [
    { unit: "issue-comments/A-1", texts: [], requests: 3, at: 10_000, ms: 1_000 },
    { unit: "issue-asks/A-1", texts: [], requests: 2, at: 12_000, ms: 500, error: "404" },
  ];
  const report = censusReport(classed, spent, 4);

  test("every class is printed, a class with nothing in it as zero", () => {
    expect(report.classes.map((count) => count.class)).toEqual([...CLASSES]);
    expect(report.classes.reduce((total, count) => total + count.texts, 0)).toBe(classed.length);
  });

  test("each class splits by group", () => {
    const agree = report.classes.find((count) => count.class === "the two agree");
    expect(agree?.groups).toEqual({ comment: 2, "document-version": 1 });
  });

  test("the groups count the same texts as the classes", () => {
    expect(report.groups.reduce((total, row) => total + row.texts, 0)).toBe(classed.length);
  });

  test("a class that must be empty is reported text by text", () => {
    const mustBeEmpty: TextClass[] = [
      "Go cannot read it",
      "Go loses text",
      "a target differs",
      "the text differs both ways",
    ];
    expect([...new Set(report.defects.map((row) => row.class))].sort()).toEqual(mustBeEmpty);
    expect(report.defects.map((row) => row.id)).toEqual(
      cases.filter((one) => mustBeEmpty.includes(one.class)).map((one) => one.id)
    );
  });

  test("the requests, the reading time and the refused units come from the units read", () => {
    expect(report.requests).toBe(5);
    expect(report.readSeconds).toBe(3);
    expect(report.classSeconds).toBe(4);
    expect(report.failedUnits).toBe(1);
  });
});

describe("--check-no-stored-text", () => {
  const stored = fixture.guard.stored as readonly StoredText[];
  const index = storedParagraphs(stored);

  test("a paragraph shorter than the guard's length is not indexed", () => {
    expect(paragraphs("Short.")).toEqual([]);
    expect(paragraphs("x".repeat(MIN_STORED_PARAGRAPH))).toEqual([
      "x".repeat(MIN_STORED_PARAGRAPH),
    ]);
  });

  test("a file holding a stored paragraph is refused, and the stored text named", () => {
    const hits = storedTextIn("findings.md", fixture.guard.holds, index);
    expect(hits.map((hit) => hit.id)).toEqual(["version/guard-2/1"]);
    expect(hits[0].group).toBe("document-version");
  });

  test("a file holding none is accepted", () => {
    expect(storedTextIn("findings.md", fixture.guard.clean, index)).toEqual([]);
  });

  test("re-wrapping a stored paragraph does not hide it", () => {
    const wrapped = fixture.guard.holds.replace(/ /gu, "\n");
    expect(storedTextIn("wrapped.md", wrapped, index).map((hit) => hit.id)).toEqual([
      "version/guard-2/1",
    ]);
  });
});

describe("reading production", () => {
  test("display-read-census's read hands its credential the request's deadline", async () => {
    const held = holdDeadlines(() => Response.json([]));
    try {
      const config = { url: "http://dispatch.test", credential: held.credential };
      await get(config, "/api/v1/projects", new Rate(1000), { requests: 0 });
      held.expectEachRequestBoundByItsDeadline("display-read-census's read");
    } finally {
      held.restore();
    }
  });

  // An outage (`outage`: a 5xx, a 408 or a 429) is the server's weather and is read again; any
  // other refusal is this run's own answer, thrown at once. Each read again waits a second.
  test.each([408, 429, 503])("a read answered %i is read again, as an outage", async (status) => {
    let calls = 0;
    const held = holdDeadlines(() => {
      calls += 1;
      return calls === 1
        ? Response.json({ code: "BUSY", error: "busy" }, { status })
        : Response.json(["read"]);
    });
    try {
      const config = { url: "http://dispatch.test", credential: held.credential };
      const spend = { requests: 0 };
      const read = await get<string[]>(config, "/api/v1/projects", new Rate(1000), spend);
      expect(read).toEqual(["read"]);
      expect(spend.requests).toBe(2);
    } finally {
      held.restore();
    }
  });

  test("a read answered 404 is this run's own answer, thrown at once", async () => {
    const held = holdDeadlines(() =>
      Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 })
    );
    try {
      const config = { url: "http://dispatch.test", credential: held.credential };
      const spend = { requests: 0 };
      await expect(get(config, "/api/v1/projects", new Rate(1000), spend)).rejects.toThrow("404");
      expect(spend.requests).toBe(1);
    } finally {
      held.restore();
    }
  });
});

// --- what the census reads, and when a unit is done ---------------------------------------------

const FIXTURES = join(import.meta.dir, "..", "__fixtures__");
const SCRIPT = join(import.meta.dir, "..", "display-read-census.ts");
const REPO = join(import.meta.dir, "..", "..", "..");
/** The server's committed OpenAPI document, which names every display tree its answers carry. */
const OPENAPI = join(REPO, "packages/contracts/schemas/dispatch-openapi.json");
/** A corpus whose one unit's newest record failed, and the same corpus with a newer record of
 * that unit that succeeded. */
const FAILED = join(FIXTURES, "census-corpus-failed.jsonl");
const RECOVERED = join(FIXTURES, "census-corpus-recovered.jsonl");
/** A corpus where a project's document list and its issue's both hold one approval. */
const APPROVAL = join(FIXTURES, "census-corpus-approval.jsonl");

const scratch = mkdtempSync(join(tmpdir(), "display-read-census-"));
afterAll(() => rmSync(scratch, { recursive: true, force: true }));

function unitNamed(units: readonly census.Unit[], name: string): census.Unit {
  const unit = units.find((one) => one.unit === name);
  if (unit === undefined) {
    throw new Error(`no unit ${name} among ${units.map((one) => one.unit).join(", ")}`);
  }
  return unit;
}

/** One unit's record as the census writes it, each of its reads answered from `answers` by path,
 * with the paths it read in order. A path `answers` does not hold fails the read. */
async function readUnit(
  unit: census.Unit,
  answers: Readonly<Record<string, unknown>>
): Promise<{ record: census.UnitRecord; asked: string[] }> {
  const asked: string[] = [];
  const read: census.Read = async <T>(path: string): Promise<T> => {
    asked.push(path);
    if (!Object.hasOwn(answers, path)) throw new Error(`no fixture answers GET ${path}`);
    return structuredClone(answers[path]) as T;
  };
  const found = await unit.read(read);
  return { record: { unit: unit.unit, requests: asked.length, at: 0, ms: 0, ...found }, asked };
}

/** A corpus file of these records, one a line, as the census appends them. */
function corpusOf(name: string, records: readonly census.UnitRecord[]): string {
  const path = join(scratch, `${name}.jsonl`);
  writeFileSync(path, records.map((record) => `${JSON.stringify(record)}\n`).join(""));
  return path;
}

function idsAndTexts(texts: Iterable<StoredText>): [string, string][] {
  return [...texts].map((stored) => [stored.id, stored.markdown]);
}

function fetchOnly(corpus: string): { exitCode: number; stderr: string } {
  const run = Bun.spawnSync(
    [
      "bun",
      SCRIPT,
      "--no-fetch",
      "--fetch-only",
      "--corpus",
      corpus,
      "--work",
      mkdtempSync(join(scratch, "work-")),
    ],
    { cwd: REPO, stdout: "pipe", stderr: "pipe" }
  );
  return { exitCode: run.exitCode, stderr: run.stderr.toString() };
}

describe("the units the census reads", () => {
  test("a project's document of no issue gets a comment unit and an ask unit, an issue's document none", async () => {
    const { record } = await readUnit(
      unitNamed(census.projectUnits("ACME"), "project-artifacts/ACME"),
      { "/api/v1/projects/ACME/artifacts": projectArtifacts }
    );
    expect(record.unlinked).toEqual(["doc-4", "doc-5"]);
    expect(census.unitsNamedByProjects([record], ["ACME"]).map((unit) => unit.unit)).toEqual([
      "artifact-comments/doc-4",
      "artifact-asks/doc-4",
      "artifact-comments/doc-5",
      "artifact-asks/doc-5",
    ]);
  });

  test("a unit whose newest record failed is read again, and one read since it failed is not", () => {
    const units = census.issueUnits("ACME-1");
    expect(new census.Corpus(FAILED).pending(units).map((unit) => unit.unit)).toContain(
      "issue-comments/ACME-1"
    );
    expect(new census.Corpus(RECOVERED).pending(units).map((unit) => unit.unit)).not.toContain(
      "issue-comments/ACME-1"
    );
  });

  test("--fetch-only exits 1 and counts the units failed while a unit's newest record failed", () => {
    const run = fetchOnly(FAILED);
    expect(run.stderr).toContain("census: 1 units failed");
    expect(run.exitCode).toBe(1);
  });

  test("--fetch-only exits 0 once the failed unit has a newer record that succeeded", () => {
    const run = fetchOnly(RECOVERED);
    expect(run.stderr).not.toContain("units failed");
    expect(run.exitCode).toBe(0);
  });

  test("an ask's earlier wording and every answer but its current one are read, each once under its own id", async () => {
    const { record: list } = await readUnit(
      unitNamed(census.issueUnits("ACME-1"), "issue-asks/ACME-1"),
      { "/api/v1/issues/ACME-1/asks": askHistory.list }
    );
    expect(list.asks).toEqual(["ask-1"]);
    const history = unitNamed(census.unitsNamedByLists([list]), "ask-history/ask-1");
    const { record } = await readUnit(history, { "/api/v1/asks/ask-1": askHistory.read });
    const texts = [...storedTexts(corpusOf("ask-history", [list, record]))];
    const [edit] = askHistory.read.edits;
    const [earlier, current] = askHistory.read.answers;
    expect(idsAndTexts(texts)).toEqual([
      ["ask/ask-1/question", askHistory.list[0].question],
      ["ask/ask-1/option/b2/label", "Batch the pulls"],
      ["ask/ask-1/option/b2/description", "One build for every batch."],
      ["ask/ask-1/option/b3/label", "One build each"],
      ["ask/ask-1/option/b4/label", "Hold the queue"],
      ["ask/ask-1/answer", current.text],
      ["ask/ask-1/edit/0/question", edit.previous.question],
      ["ask/ask-1/edit/0/option/0/label", edit.previous.options[0].label],
      ["ask/ask-1/edit/0/option/0/description", edit.previous.options[0].description],
      ["ask/ask-1/edit/0/option/1/label", edit.previous.options[1].label],
      ["ask/ask-1/edit/0/option/1/description", edit.previous.options[1].description],
      ["ask/ask-1/answers/0", earlier.text],
    ]);
    expect(texts.filter((stored) => stored.group === "ask-answer")).toHaveLength(2);
  });

  test("a document's approval that a project's list and its issue's list both hold is read once", () => {
    expect(idsAndTexts(storedTexts(APPROVAL))).toEqual([
      ["approval/doc-1", "Approved once the census names its cut."],
    ]);
  });

  test("every display tree the server's answers carry is read by a group or named outside the census", () => {
    const document = JSON.parse(readFileSync(OPENAPI, "utf8")) as {
      components: { schemas: Record<string, { properties?: Record<string, unknown> }> };
    };
    const pairs = Object.entries(document.components.schemas).flatMap(([schema, value]) =>
      Object.keys(value.properties ?? {})
        .filter((property) => /(^|_)trees?$/u.test(property))
        .map((property) => `${schema}.${property}`)
    );
    const table: Readonly<Record<string, unknown>> = census.DISPLAY_TREE_FIELDS ?? {};
    expect(pairs.filter((pair) => !Object.hasOwn(table, pair))).toEqual([]);
    expect(Object.keys(table).filter((pair) => !pairs.includes(pair))).toEqual([]);
  });

  test("an edited comment's every earlier body is read, page after page, each whole", async () => {
    const { record: list } = await readUnit(
      unitNamed(census.issueUnits("ACME-1"), "issue-comments/ACME-1"),
      { "/api/v1/issues/ACME-1/comments": postHistory.comments }
    );
    expect(list.editedComments).toEqual(["comment-1"]);
    const units = census.unitsNamedByLists([list]);
    expect(units.map((unit) => unit.unit)).toEqual(["comment-history/comment-1"]);
    const [newest, older] = postHistory.history.entries;
    const newer = Array.from({ length: POST_HISTORY_PAGE_LIMIT }, (_, n) => ({
      ...newest,
      body: `Wording ${n} of the comment.`,
      edited_at: new Date(Date.parse(newest.edited_at) - n * 1000).toISOString(),
    }));
    const long = `${"Filler words that say nothing. ".repeat(1_100)}The one sentence of note.`;
    expect(long.indexOf("The one sentence of note.")).toBeGreaterThan(32_000);
    const path = "/api/v1/comments/comment-1/history";
    const { record, asked } = await readUnit(units[0], {
      [path]: { ...postHistory.history, entries: newer },
      [`${path}?before=${encodeURIComponent(newer[newer.length - 1].edited_at)}`]: {
        ...postHistory.history,
        entries: [{ ...older, body: long }],
      },
    });
    expect(asked).toHaveLength(2);
    const texts = [...storedTexts(corpusOf("post-history", [list, record]))];
    const earlier = texts.filter((stored) => stored.id.startsWith("comment/comment-1/history/"));
    expect(earlier).toHaveLength(POST_HISTORY_PAGE_LIMIT + 1);
    expect(earlier.at(-1)).toEqual({
      id: `comment/comment-1/history/${POST_HISTORY_PAGE_LIMIT}`,
      group: "comment",
      markdown: long,
    });
  });

  test("a document's newest version is read again as its head, in the latest mode, and an older one is not", async () => {
    const path = "/api/v1/artifacts/doc-1/versions/";
    const answers = { [`${path}2`]: { markdown: "Now." }, [`${path}1`]: { markdown: "Before." } };
    const newest = await readUnit(
      census.versionUnit({ artifact: "doc-1", number: 2 }, true),
      answers
    );
    const older = await readUnit(
      census.versionUnit({ artifact: "doc-1", number: 1 }, false),
      answers
    );
    expect(newest.record.texts).toEqual([
      { id: "version/doc-1/2", group: "document-version", markdown: "Now." },
      { id: "head/doc-1", group: "document-head", markdown: "Now." },
    ]);
    expect(older.record.texts).toEqual([
      { id: "version/doc-1/1", group: "document-version", markdown: "Before." },
    ]);
    expect(readingMode("document-head")).toBe("latest");
  });
});

describe("the corpus file", () => {
  const passes: StoredText = {
    id: "comment/comment-1",
    group: "comment",
    markdown: "The build passes on both runners.",
  };
  const agrees: StoredText = {
    id: "comment/comment-2",
    group: "comment",
    markdown: "Ship it once the second runner agrees — both of them.",
  };
  const approval: StoredText = {
    id: "approval/doc-1",
    group: "approval-reason",
    markdown: "Approved once the census names its cut.",
  };
  /** Units' records as the census makes them: two lists that read texts, a project's list that
   * reads again the approval an issue's list read, and two units the server would not answer. */
  const comments: census.UnitRecord = {
    unit: "issue-comments/ACME-1",
    texts: [passes, agrees],
    editedComments: [],
    requests: 1,
    at: 1764700000000,
    ms: 300,
  };
  const messages: census.UnitRecord = {
    unit: "issue-messages/ACME-1",
    texts: [],
    requests: 5,
    at: 1764700001000,
    ms: 61000,
    error: "HttpError: GET /api/v1/issues/ACME-1/messages: 5 attempts failed: 503",
  };
  const artifacts: census.UnitRecord = {
    unit: "issue-artifacts/ACME-1",
    texts: [approval],
    versions: [{ artifact: "doc-1", number: 1 }],
    requests: 1,
    at: 1764700002000,
    ms: 400,
  };
  const listed: census.UnitRecord = {
    ...artifacts,
    unit: "project-artifacts/ACME",
    at: 1764700003000,
  };
  const asks: census.UnitRecord = {
    unit: "issue-asks/ACME-1",
    texts: [],
    requests: 5,
    at: 1764700004000,
    ms: 61000,
    error: "HttpError: GET /api/v1/issues/ACME-1/asks: 5 attempts failed: 503",
  };

  test("a corpus Corpus.record writes holds no stored text in the clear, and storedTexts gives back each text recorded once", () => {
    const path = join(scratch, "recorded.jsonl");
    const corpus = new census.Corpus(path);
    for (const record of [comments, artifacts, listed, messages]) corpus.record(record);
    const written = readFileSync(path, "utf8");
    for (const stored of [passes, agrees, approval]) {
      expect(written).not.toContain(stored.markdown);
    }
    // Every field but the texts stays plain JSON on its unit's line, as
    // `jq -c '{unit, failed: has("error")}'` reads it.
    const lines = written
      .trimEnd()
      .split("\n")
      .map((line) => {
        const { unit, error } = JSON.parse(line) as census.UnitSummary;
        return { unit, failed: error !== undefined };
      });
    expect(lines).toEqual([
      { unit: comments.unit, failed: false },
      { unit: artifacts.unit, failed: false },
      { unit: listed.unit, failed: false },
      { unit: messages.unit, failed: true },
    ]);
    expect([...storedTexts(path)]).toEqual([passes, agrees, approval]);
  });

  test("a corpus begun with its texts plain and continued gzipped reads both, and plans the units of both alike", () => {
    // The lines the census wrote before it gzipped the texts, then the lines it writes now.
    const path = join(scratch, "both-forms.jsonl");
    writeFileSync(
      path,
      [comments, messages].map((record) => `${JSON.stringify(record)}\n`).join("")
    );
    const continued = new census.Corpus(path);
    continued.record(artifacts);
    continued.record(asks);
    const written = readFileSync(path, "utf8");
    expect(written).toContain(passes.markdown);
    expect(written).not.toContain(approval.markdown);
    expect([...storedTexts(path)]).toEqual([passes, agrees, approval]);
    const corpus = new census.Corpus(path);
    // A unit done in either form is done, and one that failed in either form is read again.
    expect(corpus.pending(census.issueUnits("ACME-1")).map((unit) => unit.unit)).toEqual([
      "issue-messages/ACME-1",
      "issue-asks/ACME-1",
      "issue-handoffs/ACME-1",
    ]);
    // The resume keeps what each line says of its unit, and neither form of its texts.
    expect(corpus.records).toEqual(
      [comments, messages, artifacts, asks].map(({ texts: _texts, ...summary }) => summary)
    );
  });
});

describe("each unit kind the fix adds reads the text of its own field", () => {
  test("artifact-comments: a document's comments, each edited one named for its history", async () => {
    const { record } = await readUnit(
      unitNamed(census.documentUnits("doc-2"), "artifact-comments/doc-2"),
      { "/api/v1/artifacts/doc-2/comments": unitAnswers["artifact-comments"] }
    );
    expect(idsAndTexts(record.texts)).toEqual([
      ["comment/comment-3", "A comment on a document of no issue."],
    ]);
    expect(record.editedComments).toEqual(["comment-3"]);
  });

  test("artifact-asks: a document's asks, each named for its history", async () => {
    const { record } = await readUnit(
      unitNamed(census.documentUnits("doc-2"), "artifact-asks/doc-2"),
      {
        "/api/v1/artifacts/doc-2/asks": unitAnswers["artifact-asks"],
      }
    );
    expect(idsAndTexts(record.texts)).toEqual([
      ["ask/ask-2/question", "Does this document need a section of its own?"],
      ["ask/ask-2/option/b1/label", "Yes"],
    ]);
    expect(record.asks).toEqual(["ask-2"]);
  });

  test("message-history: an edited message's earlier body", async () => {
    const { record: list } = await readUnit(
      unitNamed(census.issueUnits("ACME-1"), "issue-messages/ACME-1"),
      { "/api/v1/issues/ACME-1/messages": unitAnswers["message-threads"] }
    );
    expect(list.editedMessages).toEqual(["message-1"]);
    const history = unitNamed(census.unitsNamedByLists([list]), "message-history/message-1");
    const { record } = await readUnit(history, {
      "/api/v1/messages/message-1/history": unitAnswers["message-history"],
    });
    expect(idsAndTexts(record.texts)).toEqual([
      ["message/message-1/history/0", "Read the census."],
    ]);
  });

  test("priorities: each priority's description", async () => {
    const { record } = await readUnit(census.prioritiesUnit, {
      "/api/v1/priorities": unitAnswers.priorities,
    });
    expect(record.unit).toBe("priorities");
    expect(record.texts).toEqual([
      {
        id: "priority/priority-1/description",
        group: "priority-description",
        markdown: "Every stored text is read the way the browser reads it.",
      },
    ]);
  });

  test("project-issues: each issue's own reason for touching no component", async () => {
    const { record } = await readUnit(
      unitNamed(census.projectUnits("ACME"), "project-issues/ACME"),
      {
        "/api/v1/issues?project=ACME": unitAnswers.issues,
      }
    );
    expect(record.issues).toEqual(["ACME-1", "ACME-2", "ACME-3"]);
    expect(record.texts).toEqual([
      {
        id: "issue/ACME-1/components-reason",
        group: "components-reason",
        markdown: "A script change that touches no component of the model.",
      },
    ]);
  });

  test("artifact-reviews: every review's reason of each document a review was given, the earlier ones too", async () => {
    const { record: list } = await readUnit(
      unitNamed(census.projectUnits("ACME"), "project-artifacts/ACME"),
      { "/api/v1/projects/ACME/artifacts": unitAnswers.artifacts }
    );
    expect(list.reviewed).toEqual(["doc-1"]);
    const reviews = unitNamed(census.unitsNamedByLists([list]), "artifact-reviews/doc-1");
    const { record } = await readUnit(reviews, {
      "/api/v1/artifacts/doc-1/reviews": unitAnswers.reviews,
    });
    expect(record.texts).toEqual([
      {
        id: "review/review-1",
        group: "review-reason",
        markdown: "Name the cut each read is taken at.",
      },
    ]);
  });

  test("issue-results: each result's observed text, of each issue holding a Verification document", async () => {
    const { record: list } = await readUnit(
      unitNamed(census.projectUnits("ACME"), "project-artifacts/ACME"),
      { "/api/v1/projects/ACME/artifacts": unitAnswers.artifacts }
    );
    expect(list.verified).toEqual(["ACME-1"]);
    expect(census.unitsNamedByProjects([list], ["ACME"]).map((unit) => unit.unit)).toContain(
      "issue-results/ACME-1"
    );
    const now = Date.parse("2026-12-03T12:00:00Z");
    const cut = new Date(now - census.RESULTS_CUT_LAG_MS).toISOString();
    const { record } = await readUnit(
      census.resultsUnit("ACME-1", () => now),
      {
        [`/api/v1/issues/ACME-1/results?as_of=${encodeURIComponent(cut)}`]: unitAnswers.results,
      }
    );
    expect(record.texts).toEqual([
      {
        id: "result/result-1",
        group: "result-observed",
        markdown: "Every row passed, and the census read 3 results.",
      },
    ]);
  });

  test("issue-handoffs: every string each handoff's body holds", async () => {
    const { record, asked } = await readUnit(
      unitNamed(census.issueUnits("ACME-1"), "issue-handoffs/ACME-1"),
      {
        "/api/v1/issues/ACME-1/handoffs": unitAnswers.handoffs,
        "/api/v1/issues/ACME-1/handoffs/bodies?ids=handoff-1": unitAnswers["handoff-bodies"],
      }
    );
    expect(asked).toHaveLength(2);
    expect(idsAndTexts(record.texts)).toEqual([
      ["handoff/handoff-1/note", "The census reads each handoff's fields."],
      ["handoff/handoff-1/proof/0", "bun test scripts/dispatch passed"],
    ]);
    expect(new Set(record.texts.map((stored) => stored.group))).toEqual(new Set(["handoff-field"]));
  });
});

describe("the scan's hits, each classed in the mode it was found in", () => {
  test("a markdown that loses text in its version reading alone is Go loses text for its versions and in no class for its comment", () => {
    const hash = "hash-of-the-markdown";
    const markdown = "Shipped in two steps.";
    const holders: readonly { hash: string; id: string; group: Group }[] = [
      { hash, id: "version/doc-1/1", group: "document-version" },
      { hash, id: "comment/comment-1", group: "comment" },
      { hash, id: "version/doc-2/3", group: "document-version" },
    ];
    const shown: PmNode = {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: markdown }] }],
    };
    // Go's dumps of that markdown at the base and at the head: the head's version reading is
    // emptied, as the scan's control plants a loss in one mode.
    type Dump = Record<"display" | "display_version", PmNode>;
    const base: Dump = { display: shown, display_version: shown };
    const head: Dump = { display: shown, display_version: { type: "doc", content: [] } };
    const field = (group: Group) =>
      readingMode(group) === "version" ? "display_version" : "display";
    const hits = holders.filter(
      (holder) =>
        canonicalTree(base[field(holder.group)]) !== canonicalTree(head[field(holder.group)])
    );
    // hits-corpus.jsonl holds, in the corpus's own form, one holder for each (hash, mode) that is
    // a hit, since classifyBatch picks each text's trees from its group.
    const picked = new Map<string, (typeof holders)[number]>();
    for (const hit of hits) {
      const key = `${hit.hash} ${readingMode(hit.group)}`;
      if (!picked.has(key)) picked.set(key, hit);
    }
    const hitsCorpus = corpusOf("hits-corpus", [
      {
        unit: "hits-0",
        texts: [...picked.values()].map(({ id, group }) => ({ id, group, markdown })),
        requests: 0,
        at: 0,
        ms: 0,
      },
    ]);
    // The batch the census's readers write for that corpus: the browser's reading and Go's head
    // dump, a line for each text it holds.
    const places = [...storedTexts(hitsCorpus)].map(({ id, group }) => ({ id, group }));
    const browser: PmNode = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          attrs: { blockId: "b-000001" },
          content: [{ type: "text", text: markdown }],
        },
      ],
    };
    const batch = mkdtempSync(join(scratch, "hits-batch-"));
    const lines = (line: (id: string) => object) =>
      places.map(({ id }) => `${JSON.stringify(line(id))}\n`).join("");
    writeFileSync(
      join(batch, "engine.jsonl"),
      lines((id) => ({ id, md: { pm: browser } }))
    );
    writeFileSync(
      join(batch, "engine-readonly.jsonl"),
      lines((id) => ({ id, md_readonly: { pm: browser } }))
    );
    writeFileSync(
      join(batch, "go-dump.jsonl"),
      lines((id) => ({ id, ...head }))
    );
    // The record maps each class back to every holder of that hash in that mode.
    const keyOf = new Map([...picked].map(([key, holder]) => [holder.id, key]));
    const classOf = new Map(
      classifyBatch(places, batch).map((one) => [keyOf.get(one.id), one.class])
    );
    const classes = Object.fromEntries(
      holders.flatMap((holder) => {
        const found = classOf.get(`${holder.hash} ${readingMode(holder.group)}`);
        return found === undefined ? [] : [[holder.id, found]];
      })
    );
    expect(classes).toEqual({
      "version/doc-1/1": "Go loses text",
      "version/doc-2/3": "Go loses text",
    });
  });
});

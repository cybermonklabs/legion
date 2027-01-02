import { describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type DocumentNode, judge, type Side, summarize, verdicts, type Written } from "./judge.ts";

const text = (words: string, ...marks: string[]): DocumentNode => ({
  type: "text",
  text: words,
  ...(marks.length > 0 ? { marks: marks.map((type) => ({ type })) } : {}),
});
const paragraph = (...content: DocumentNode[]): DocumentNode => ({ type: "paragraph", content });
const doc = (...content: DocumentNode[]): DocumentNode => ({ type: "doc", content });
const list = (spread: boolean, words = "a"): DocumentNode => ({
  type: "bullet_list",
  attrs: { spread },
  content: [{ type: "list_item", attrs: { spread }, content: [paragraph(text(words))] }],
});
const picture = (link: string | null): DocumentNode => ({
  type: "image",
  attrs: { src: "i.png", alt: "x", link, linkTitle: null },
});
const cell = (type: string, ...content: DocumentNode[]): DocumentNode => ({
  type,
  attrs: { alignment: "left", colspan: 1, colwidth: null, rowspan: 1 },
  content: [paragraph(...content)],
});
const table = (...rows: DocumentNode[][]): DocumentNode => ({
  type: "table",
  content: rows.map((content, index) => ({
    type: index === 0 ? "table_header_row" : "table_row",
    content,
  })),
});

const read = doc(paragraph(text("a")));
const other = doc(paragraph(text("b")));

const wrote = (tree: DocumentNode, changed: Partial<Written> = {}): Written => ({
  text: "a\n",
  stored: tree,
  editor: { pm: tree },
  ...changed,
});

function side(tree: DocumentNode = read, changed: Partial<Side> = {}): Side {
  return {
    id: "one",
    md: "a\n",
    editor: { pm: tree },
    shown: { pm: tree },
    stored: tree,
    refusal: "",
    refusesOwnText: false,
    editorRefused: false,
    text: "a\n",
    textStored: tree,
    textEditor: { pm: tree },
    written: wrote(tree),
    display: tree,
    version: tree,
    panics: [],
    ...changed,
  };
}

const refused: Partial<Side> = {
  stored: null,
  refusal: "a block of HTML",
  text: null,
  textStored: null,
  textEditor: null,
};

const faults: { fault: string; of: Side; kinds: string[] }[] = [
  { fault: "none", of: side(), kinds: [] },
  { fault: "another document", of: side(read, { stored: other }), kinds: ["reading"] },
  {
    fault: "another spacing of a list in the reading",
    of: side(doc(list(true)), { stored: doc(list(false)) }),
    kinds: ["reading"],
  },
  {
    fault: "a text that the editor cannot read and the server stores",
    of: side(read, { editor: { err: "no" }, shown: { err: "no" }, text: null, textStored: null }),
    kinds: ["reading"],
  },
  {
    fault: "a text of the server's that the server reads otherwise",
    of: side(read, { textStored: other }),
    kinds: ["server's text"],
  },
  {
    fault: "a text of the server's that the editor reads otherwise",
    of: side(read, { textEditor: { pm: other } }),
    kinds: ["server's text"],
  },
  {
    fault: "a text of the server's that the server refuses",
    of: side(read, { textStored: null }),
    kinds: ["server's text"],
  },
  {
    fault: "a document that the server cannot write",
    of: side(read, { text: null, textStored: null, textEditor: null }),
    kinds: ["server's text"],
  },
  {
    fault: "a text of the server's with another spacing of a list",
    of: side(doc(list(true)), { textStored: doc(list(false)) }),
    kinds: ["server's spacing"],
  },
  {
    fault: "a text of the editor's that the server reads as another document",
    of: side(read, { written: wrote(read, { stored: other }) }),
    kinds: ["editor's text"],
  },
  {
    fault: "a text of the editor's that the editor reads as another document",
    of: side(read, { written: wrote(read, { editor: { pm: other } }) }),
    kinds: ["editor's text"],
  },
  {
    fault: "a text of the editor's that the server refuses",
    of: side(read, { written: wrote(read, { stored: null }) }),
    kinds: ["refused for the editor's text"],
  },
  {
    fault: "a document that the editor cannot write",
    of: side(read, { written: wrote(read, { text: null, stored: null, editor: null }) }),
    kinds: ["no text from the editor"],
  },
  {
    fault: "a text of the editor's with another spacing of a list",
    of: side(doc(list(true)), { written: wrote(doc(list(false))) }),
    kinds: ["editor's spacing"],
  },
  {
    fault: "a text that the server refuses for its own text of it",
    of: side(read, { ...refused, refusesOwnText: true }),
    kinds: ["refused for the server's own text"],
  },
  { fault: "a text that the server refuses", of: side(read, refused), kinds: [] },
  {
    fault: "a reading of the editor that the server's schema refuses",
    of: side(read, { ...refused, editorRefused: true }),
    kinds: ["server's schema"],
  },
  {
    fault: "a display reading unlike the read-only editor's",
    of: side(read, { display: other }),
    kinds: ["display"],
  },
  {
    fault: "a version reading unlike the editor's",
    of: side(read, { version: other }),
    kinds: ["version"],
  },
  {
    fault: "a version reading with another spacing of a list",
    of: side(doc(list(true)), { version: doc(list(false)) }),
    kinds: ["version"],
  },
  {
    fault: "a display reading with another spacing of a list",
    of: side(doc(list(true)), { display: doc(list(false)) }),
    kinds: ["display"],
  },
  {
    fault: "display and version readings of a text that the server refuses",
    of: side(read, { ...refused, display: other, version: other }),
    kinds: [],
  },
  {
    fault: "a picture that loses its link",
    of: side(doc(paragraph(picture("https://u.test"))), { stored: doc(paragraph(picture(null))) }),
    kinds: ["reading", "picture's link"],
  },
  {
    fault: "a panic",
    of: side(read, { ...refused, panics: ["write"] }),
    kinds: ["panic in write"],
  },
];

describe("the faults of one side", () => {
  test.each(faults)("$fault", ({ of, kinds }) => {
    expect(judge(of)).toEqual(kinds);
  });
});

const allowed: { difference: string; of: Side }[] = [
  {
    difference: "block ids and attributes that hold nothing",
    of: side(
      doc({ type: "paragraph", attrs: { blockId: "b-1", align: null }, content: [text("a")] }),
      {
        stored: read,
        display: read,
        version: read,
      }
    ),
  },
  {
    difference: "the order of marks, and one run of text in two parts",
    of: side(doc(paragraph(text("ab", "strong", "emphasis"))), {
      stored: doc(paragraph(text("a", "emphasis", "strong"), text("b", "emphasis", "strong"))),
    }),
  },
  {
    difference: "the empty cells that both add to a short row",
    of: side(
      doc(
        table(
          [cell("table_header", text("a")), cell("table_header", text("b"))],
          [cell("table_cell", text("c"))]
        )
      ),
      {
        stored: doc(
          table(
            [cell("table_header", text("a")), cell("table_header", text("b"))],
            [cell("table_cell", text("c")), cell("table_cell")]
          )
        ),
      }
    ),
  },
  {
    difference: "the marks of comments, which do not stand in the server's text",
    of: side(doc(paragraph(text("a", "proofComment"))), {
      textStored: read,
      textEditor: { pm: read },
    }),
  },
];

describe("the differences that are allowed", () => {
  test.each(allowed)("$difference", ({ of }) => {
    expect(judge(of)).toEqual([]);
  });

  test("the marks of comments still count in a reading", () => {
    expect(judge(side(doc(paragraph(text("a", "proofComment"))), { stored: read }))).toEqual([
      "reading",
    ]);
  });

  test("a full cell that one copy drops from a row is a fault", () => {
    const row = (...cells: DocumentNode[]) =>
      doc(table([cell("table_header", text("a")), cell("table_header", text("b"))], cells));
    const whole = row(cell("table_cell", text("c")), cell("table_cell", text("d")));
    expect(judge(side(whole, { stored: row(cell("table_cell", text("c"))) }))).toEqual(["reading"]);
  });
});

const against: { change: string; base: Side; head: Side; found: string[] }[] = [
  {
    change: "regression: the base stores the text right and the head does not",
    base: side(),
    head: side(read, { stored: other }),
    found: ["NEW reading"],
  },
  {
    change: "misread: the base refuses the text and the head stores another document",
    base: side(read, refused),
    head: side(read, { stored: other }),
    found: ["NEW reading"],
  },
  {
    change: "engine-tree regression: the base writes the editor's document right",
    base: side(read, { stored: other }),
    head: side(read, { stored: other, textStored: other }),
    found: ["HELD reading", "NEW server's text"],
  },
  {
    change: "newly refused",
    base: side(),
    head: side(read, refused),
    found: ["NEW refused"],
  },
  {
    change: "newly refused by the writer",
    base: side(),
    head: side(read, { ...refused, refusesOwnText: true }),
    found: ["NEW refused for the server's own text", "NEW refused"],
  },
  {
    change: "newly refused where the base read the text otherwise",
    base: side(read, { stored: other }),
    head: side(read, refused),
    found: ["NEW refused"],
  },
  {
    change: "both refuse the text",
    base: side(read, refused),
    head: side(read, refused),
    found: [],
  },
  {
    change: "both have the same kind of fault",
    base: side(read, { stored: other }),
    head: side(read, { stored: doc(paragraph(text("c"))) }),
    found: ["HELD reading"],
  },
  {
    change: "the editor alone changed: each side is judged with its own editor",
    base: side(),
    head: side(other, { stored: read, display: read, version: read, shown: { pm: read } }),
    found: ["NEW reading", "NEW version"],
  },
  {
    change: "the head repairs the fault",
    base: side(read, { stored: other }),
    head: side(),
    found: [],
  },
];

describe("a change against its base", () => {
  test.each(against)("$change", ({ base, head, found }) => {
    expect(verdicts(head, base).map(({ state, kind }) => `${state} ${kind}`)).toEqual(found);
  });

  test("with no base each fault is found, and none is new or held", () => {
    expect(verdicts(side(read, { stored: other }))).toEqual([{ state: "FOUND", kind: "reading" }]);
  });

  test("where the base's own editor did not read the text, no fault is held", () => {
    const wrong = side(read, { stored: other });
    expect(verdicts(wrong, { ...wrong, editor: null })).toEqual([
      { state: "FOUND", kind: "reading" },
    ]);
    expect(verdicts(side(read, refused), { ...side(), editor: null })).toEqual([
      { state: "NEW", kind: "refused" },
    ]);
  });
});

describe("the summary", () => {
  const long = side(read, { id: "long", md: "a long text\n", stored: other });
  const short = side(read, { id: "short", md: "b\n", stored: other });

  test("names the shortest text of a kind, counts the texts, and fails on a new fault", () => {
    const { lines, failed } = summarize(
      [
        { head: long, base: side() },
        { head: short, base: side() },
        { head: side(), base: side() },
      ],
      { failOnFound: false }
    );
    expect(failed).toBe(true);
    expect(lines).toContain("judged 3 texts, of which the server stores 3");
    expect(lines).toContain('NEW reading: 2 texts, the shortest "b\\n" (short)');
  });

  test("passes a fault that the base has too, and prints it as held", () => {
    const { lines, failed } = summarize([{ head: short, base: short }], { failOnFound: false });
    expect(failed).toBe(false);
    expect(lines).toContain('HELD reading: 1 text, the shortest "b\\n" (short)');
  });

  test("with no base fails on a fault only where it is asked to", () => {
    expect(summarize([{ head: short }], { failOnFound: false }).failed).toBe(false);
    expect(summarize([{ head: short }], { failOnFound: true }).failed).toBe(true);
    expect(summarize([{ head: side() }], { failOnFound: true }).failed).toBe(false);
  });

  test("with a base fails on each fault that is not held", () => {
    const base = { ...short, editor: null };
    expect(summarize([{ head: short, base }], { failOnFound: false }).failed).toBe(true);
  });

  test("counts changed bytes of texts that were right, and fails on none", () => {
    const base = side();
    const { lines, failed } = summarize([{ head: side(read, { text: "a\n\n" }), base }], {
      failOnFound: false,
    });
    expect(failed).toBe(false);
    expect(lines).toContain("REPORTED the server writes otherwise than the base: 1 text");
    expect(lines).toContain("REPORTED the server no longer writes the text as it was sent: 1 text");
  });

  test("fails where it judged no text", () => {
    expect(summarize([], { failOnFound: false }).failed).toBe(true);
  });
});

describe("the command line", () => {
  const right = { pm: read };
  const wrong = { pm: other };

  function run(
    texts: Record<string, { id?: string; head: { pm: DocumentNode }; base?: { pm: DocumentNode } }>,
    ...args: string[]
  ) {
    const at = mkdtempSync(join(tmpdir(), "judge-"));
    const write = (path: string, keys: string[], line: (key: string) => object) =>
      writeFileSync(
        join(at, path),
        keys
          .map((key) => `${JSON.stringify({ id: texts[key].id ?? key, ...line(key) })}\n`)
          .join("")
      );
    const sideFiles = (path: string, ids: string[], reading: (id: string) => object) => {
      mkdirSync(join(at, path));
      write(`${path}/corpus.jsonl`, ids, (key) => ({ md: `${key}\n` }));
      write(`${path}/editor.jsonl`, ids, (id) => ({ md: reading(id) }));
      write(`${path}/shown.jsonl`, ids, (id) => ({ md_readonly: reading(id) }));
      write(`${path}/back.jsonl`, ids, () => ({ render: right }));
      write(`${path}/written.jsonl`, ids, (key) => ({ text: wrote?.[key] ?? "a\n" }));
      mkdirSync(join(at, path, "written"));
      const again = ids.filter((key) => wrote?.[key]);
      write(`${path}/written/editor.jsonl`, again, () => ({ md: wrong }));
      write(`${path}/written/server.jsonl`, again, () => ({ stored: other, render: null }));
      write(`${path}/server.jsonl`, ids, () => ({
        stored: read,
        render: "a\n",
        render_stored: read,
      }));
    };
    try {
      const ids = Object.keys(texts);
      write("corpus.jsonl", ids, (key) => ({ md: `${key}\n` }));
      sideFiles("head", ids, (id) => texts[id].head);
      sideFiles("base", ids, () => right);
      const again = ids.filter((id) => texts[id].base);
      if (again.length > 0) sideFiles("base-read", again, (id) => texts[id].base ?? right);
      const { exitCode, stdout } = Bun.spawnSync(
        [process.execPath, join(import.meta.dir, "judge.ts"), ...args, at],
        { stderr: "inherit" }
      );
      return { exitCode, out: stdout.toString() };
    } finally {
      rmSync(at, { recursive: true, force: true });
    }
  }

  test("names the texts with a fault at the head, for the base's editor to read", () => {
    const { exitCode, out } = run({ a: { head: right }, b: { head: wrong } }, "--faults");
    expect(out).toBe('{"id":"b","md":"b\\n"}\n');
    expect(exitCode).toBe(0);
  });

  test("holds a fault that the base's own editor shows too, and fails on a new one", () => {
    const held = run({ a: { head: right }, b: { head: wrong, base: wrong } });
    expect(held.out).toContain("HELD reading: 1 text");
    expect(held.exitCode).toBe(0);
    const both = run({ b: { head: wrong, base: wrong }, c: { head: wrong, base: right } });
    expect(both.out).toContain("HELD reading: 1 text");
    expect(both.out).toContain("NEW reading: 1 text");
    expect(both.exitCode).toBe(1);
  });

  test("reads the base's second reading for the text that it is of, where two texts share an id", () => {
    const { exitCode, out } = run({
      a: { id: "same", head: right },
      b: { id: "same", head: wrong, base: wrong },
    });
    expect(out).toContain("judged 2 texts");
    expect(out).toContain('HELD reading: 1 text, the shortest "b\\n"');
    expect(exitCode).toBe(0);
  });

  test("with a base fails on a fault that the base's editor did not read", () => {
    expect(run({ b: { head: wrong } }).exitCode).toBe(1);
  });

  test("with no base fails on a fault only with --fail-on-main", () => {
    const { exitCode, out } = run({ b: { head: wrong } }, "--no-base");
    expect(out).toContain("FOUND reading: 1 text");
    expect(exitCode).toBe(0);
    expect(run({ b: { head: wrong } }, "--no-base", "--fail-on-main").exitCode).toBe(1);
  });
});

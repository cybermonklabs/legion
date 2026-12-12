// The counts-only report's closed vocabulary (closed.ts) and the U+0085 boundary class
// (nel-boundary.ts): no label carries a word of a text, and the class is counted from either
// parser's tree.
//
//   bun test scripts/engine-parity/closed-vocabulary.test.ts
import { describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { closedLabel, closedRefusal, OTHER, vocabularyOf } from "./closed.ts";
import { createParityEngine, type JSONNode } from "./engine.ts";
import { nelBoundaryRanges } from "./nel-boundary.ts";

const root = resolve(import.meta.dir, "../..");
const vocabulary = vocabularyOf((await createParityEngine(root, "headless")).schema);

/** Words of the fixture texts, none of them a name of the editor's schema. */
const WORDS = ["Zebracornquux", "plinthwobble", "Marmalogic"];
const TEXT = `${WORDS[0]} met ${WORDS[1]} at ${WORDS[2]}.`;

const paragraph = (...content: JSONNode[]): JSONNode => ({
  type: "doc",
  content: [{ type: "paragraph", content }],
});
const text = (value: string, ...marks: string[]): JSONNode =>
  marks.length > 0
    ? { type: "text", text: value, marks: marks.map((type) => ({ type })) }
    : { type: "text", text: value };

describe("the closed vocabulary", () => {
  test("a label built from the schema's names keeps them", () => {
    expect(closedLabel("node paragraph≠code_block", "c", vocabulary)).toBe(
      "node paragraph→code_block"
    );
    expect(closedLabel("marks -strong+emphasis", "c", vocabulary)).toBe("mark -strong +emphasis");
    expect(closedLabel("attrs code_block.language", "c", vocabulary)).toBe(
      "attribute code_block.language"
    );
    expect(closedLabel("content of bullet_list +list_item", "c", vocabulary)).toBe(
      "content of bullet_list +list_item"
    );
    expect(closedLabel("value differs: Headings.Start", "c", vocabulary)).toBe(
      "fact field Headings.Start"
    );
    expect(
      closedLabel("the base refuses (ErrBlockHTML+ErrSchema), the candidate reads", "c", vocabulary)
    ).toBe("refusal ErrBlockHTML+ErrSchema→none");
    expect(
      closedLabel("refusal ErrSchema became *pmdoc.MarkNotAllowedError", "c", vocabulary)
    ).toBe("refusal ErrSchema→*pmdoc.MarkNotAllowedError");
    expect(
      closedLabel("spelling, read-backs equal: escape/literal,+literal", "c", vocabulary)
    ).toBe("spelling escape/literal,+literal");
    expect(
      closedLabel(
        "writer keeps what the base loses: R3 U+0009, U+00A0, U+3000 or U+FEFF at a mark's edge",
        "b",
        vocabulary
      )
    ).toBe("rule R3");
  });

  test("a label any part of which a text could supply is other", () => {
    for (const word of WORDS) {
      expect(closedLabel(`node paragraph≠${word}`, "c", vocabulary)).toBe(OTHER);
      expect(closedLabel(`marks +${word}`, "c", vocabulary)).toBe(OTHER);
      expect(closedLabel(`attrs paragraph.${word}`, "c", vocabulary)).toBe(OTHER);
      expect(closedLabel(`attrs ${word}.blockId`, "c", vocabulary)).toBe(OTHER);
      expect(closedLabel(`value differs: Headings.${word}`, "c", vocabulary)).toBe(OTHER);
      expect(closedLabel(`spelling, read-backs equal: ${word}`, "c", vocabulary)).toBe(OTHER);
      expect(closedLabel(`the base refuses (${word}), the candidate reads`, "c", vocabulary)).toBe(
        OTHER
      );
      expect(closedLabel(`a class naming ${word}`, "c", vocabulary)).toBe(OTHER);
      expect(closedLabel(`rule naming ${word}`, "b", vocabulary)).toBe(OTHER);
    }
  });

  test("a refusal is named by its sentinels or its Go type, never its message", () => {
    const message = `unknown directive ${WORDS[0]}`;
    expect(closedRefusal({ classes: ["ErrSchema"], types: ["*fmt.wrapError"] })).toBe("ErrSchema");
    expect(closedRefusal({ types: ["*fmt.wrapError", "*pmdoc.MarkNotAllowedError"] })).toBe(
      "*pmdoc.MarkNotAllowedError"
    );
    expect(closedRefusal({ types: ["*errors.errorString"] })).toBe("*errors.errorString");
    expect(closedRefusal({ types: [`*${WORDS[1].toLowerCase()}.Thing`] })).toBe("refusal");
    expect(closedRefusal({ panic: true, classes: ["ErrSchema"] })).toBe("panic");
    expect(closedRefusal({ classes: [message] })).toBe("refusal");
  });
});

describe("the U+0085 boundary class", () => {
  // x, U+0085, then strong over `!Zed`: U+0085 right outside the strong's opening edge and `!`
  // right inside it.
  const marked = paragraph(text("x\u0085"), text("!Zed", "strong"), text(" y"));
  // The same text where a parser lost the strong.
  const lost = paragraph(text("x\u0085!Zed y"));

  test("a range with U+0085 outside an edge and punctuation inside it is counted", () => {
    expect(nelBoundaryRanges(marked)).toEqual([{ mark: "strong", isolation: "isolated" }]);
    expect(nelBoundaryRanges(lost)).toEqual([]);
    // A letter inside the edge is no member, nor is U+0085 inside the range.
    expect(nelBoundaryRanges(paragraph(text("x\u0085"), text("Zed", "strong")))).toEqual([]);
    expect(nelBoundaryRanges(paragraph(text("x"), text("\u0085!Zed", "emphasis")))).toEqual([]);
    // The closing edge: punctuation inside, U+0085 right after.
    expect(
      nelBoundaryRanges(paragraph(text("x"), text("Zed!", "strike_through"), text("\u0085y")))
    ).toEqual([{ mark: "strike_through", isolation: "isolated" }]);
  });

  test("a range another mark's range shares a character with is overlapping", () => {
    const overlapping = paragraph(
      text("x\u0085"),
      text("!", "strong"),
      text("Ze", "strong", "emphasis"),
      text("d", "emphasis"),
      text(" y")
    );
    expect(nelBoundaryRanges(overlapping)).toEqual([{ mark: "strong", isolation: "overlapping" }]);
  });
});

describe("a counts-only report", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "engine-parity-test."));
  const id = `comment:${WORDS[0]}-0001`;
  const boundaryID = "comment:boundary-0002";
  const source = "production:comment";
  const jsonl = (name: string, values: unknown[]) => {
    const path = join(scratch, name);
    writeFileSync(path, values.map((value) => `${JSON.stringify(value)}\n`).join(""));
    return path;
  };
  // The second text: pmdoc at both revisions keeps the strong over `!Zed` after U+0085, and the
  // base's engine loses it.
  const marked = paragraph(text("x\u0085"), text("!Zed", "strong"), text(" y"));
  const boundary = { id: boundaryID, source, reads: { parse: { tree: marked } } };
  const inputs = jsonl("inputs.jsonl", [
    { id, source, md: TEXT },
    { id: boundaryID, source, md: "x\u0085**!Zed** y" },
  ]);
  const reference = jsonl("base.jsonl", [
    {
      id,
      source,
      reads: {
        parse: { tree: paragraph(text(TEXT)) },
        display_latest: { tree: paragraph(text(TEXT)) },
        written: { refusal: { classes: ["ErrSchema"], message: `refused ${WORDS[1]}` } },
        fragment: { refusal: { types: ["*errors.errorString"], message: `no ${WORDS[2]}` } },
      },
      facts: {
        outline: { value: { [WORDS[0]]: 1 } },
        tasks: { value: { Done: 0, Total: 1 } },
      },
    },
    boundary,
  ]);
  const candidate = jsonl("head.jsonl", [
    {
      id,
      source,
      reads: {
        parse: { tree: { type: "doc", content: [{ type: WORDS[1], content: [text(TEXT)] }] } },
        display_latest: {
          tree: {
            type: "doc",
            content: [
              { type: "paragraph", attrs: { [WORDS[2]]: WORDS[0] }, content: [text(TEXT)] },
            ],
          },
        },
        written: { tree: paragraph(text(TEXT)) },
        fragment: { tree: paragraph(text(TEXT)) },
      },
      facts: {
        outline: { value: { [WORDS[0]]: 2 } },
        tasks: { value: { Done: 1, Total: 1 } },
      },
    },
    boundary,
  ]);
  const browser = jsonl("browser.jsonl", [
    { id, source, reads: { parse: { tree: paragraph(text(TEXT)) } } },
    { id: boundaryID, source, reads: { parse: { tree: paragraph(text("x\u0085!Zed y")) } } },
  ]);

  const run = Bun.spawnSync(
    [
      "bun",
      join(import.meta.dir, "compare.ts"),
      "--stage",
      "2",
      "--root",
      root,
      "--inputs",
      inputs,
      "--reference",
      reference,
      "--candidate",
      candidate,
      "--browser",
      browser,
      "--counts-only",
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  const output = `${run.stdout.toString()}${run.stderr.toString()}`;
  rmSync(scratch, { recursive: true, force: true });

  test("it runs", () => {
    expect(run.exitCode).toBe(0);
  });

  test("it prints no word of the texts, no id and no message", () => {
    for (const word of WORDS) expect(output.toLowerCase()).not.toContain(word.toLowerCase());
    expect(output).not.toContain(id);
  });

  test("it labels each difference from the closed vocabulary, else other", () => {
    expect(output).toContain("production:comment\tread:parse\tc\tother\t1");
    expect(output).toContain("production:comment\tread:display_latest\tc\tother\t1");
    expect(output).toContain("production:comment\tread:written\tc\trefusal ErrSchema→none\t1");
    expect(output).toContain(
      "production:comment\tread:fragment\tc\trefusal *errors.errorString→none\t1"
    );
    expect(output).toContain("production:comment\tfact:outline\tc\tother\t1");
    expect(output).toContain("production:comment\tfact:tasks\tc\tfact field Done\t1");
  });

  test("it counts the U+0085 boundary class where only one parser keeps the mark", () => {
    expect(output).toContain("production:comment\t1\t1\t0\t0");
    expect(output).toContain("production:comment\tstrong\tisolated\t1\t1\t0");
    expect(output).toContain("production:comment\temphasis\toverlapping\t0\t0\t0");
  });
});

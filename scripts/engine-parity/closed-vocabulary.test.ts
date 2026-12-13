// The counts-only report's closed vocabulary and its stored-text classes: no label carries a
// word of a text, and each class is counted from either parser's tree.
//
//   bun test scripts/engine-parity/closed-vocabulary.test.ts
import { describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { autolinkEnds } from "./autolink-ends.ts";
import { closedLabel, closedRefusal, OTHER, vocabularyOf } from "./closed.ts";
import { closingTagListItem } from "./closing-tag-item.ts";
import { tagClasses } from "./data-proof.ts";
import { createParityEngine, type JSONNode } from "./engine.ts";
import { htmlAfterBreak } from "./html-after-break.ts";
import { tagAlone } from "./html-paragraph.ts";
import { MAIN_REFUSAL_CLASSES, mainRefusals, mixedBuild } from "./main-refusals.ts";
import { nelBoundaryRanges } from "./nel-boundary.ts";
import { renderingOverLimit, STORE_LIMIT } from "./rendering-limit.ts";
import { framingOnly, snippetFence } from "./snippet-fence.ts";
import { tableRowLine } from "./table-row-line.ts";
import { URL_END_CANDIDATES, URL_END_WRITTEN } from "./url-end-inputs.ts";

const root = resolve(import.meta.dir, "../..");
const parityEngine = await createParityEngine(root, "headless");
const vocabulary = vocabularyOf(parityEngine.schema);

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
    expect(closedLabel("spelling, read-backs equal: +empty-link", "c", vocabulary)).toBe(
      "spelling +empty-link"
    );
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
  // The engine's display read of pmdoc/nesting_test.go's 1 MiB of `>`: 100 quotes, then one text
  // node of the 1,048,476 markers past the block bound, more code points than Bun takes as one
  // call's arguments.
  const pastTheBlockBound = (content: JSONNode[]): JSONNode => {
    let node: JSONNode = { type: "paragraph", content };
    for (let depth = 0; depth < 100; depth++) node = { type: "blockquote", content: [node] };
    return { type: "doc", content: [node] };
  };
  test("the text past the block bound of a mebibyte of quote markers is read whole", () => {
    const markers = ">".repeat(1_048_476);
    expect(nelBoundaryRanges(pastTheBlockBound([text(markers)]))).toEqual([]);
    expect(
      nelBoundaryRanges(pastTheBlockBound([text(`${markers}\u0085`), text("!Zed", "strong")]))
    ).toEqual([{ mark: "strong", isolation: "isolated" }]);
  });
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

const hardbreak: JSONNode = { type: "hardbreak" };
const html = (value: string): JSONNode => ({ type: "html", attrs: { value } });
// The named row's tree, as goldmark reads its 4-space spelling (the later line's indentation
// removed) and as the engine reads it (the one column past the third kept): the row is
// TestBothWritersKeepAHardBreakBeforeInlineHTMLInASetextHeadingAsInAParagraph.
const MARKER_HTML = '<span a="\n- y\n">';
const MARKER_HTML_KEPT = '<span a="\n - y\n">';
// The same HTML with no marker on the later line.
const PLAIN_HTML = '<span a="\ny\n">';
const PLAIN_HTML_KEPT = '<span a="\n y\n">';

describe("the hard-break HTML class", () => {
  test("a later line opening with a marker in inline HTML after a hard break is counted", () => {
    const pmdoc = paragraph(text("x"), hardbreak, html(MARKER_HTML));
    const engine = paragraph(text("x"), hardbreak, html(MARKER_HTML_KEPT));
    expect(htmlAfterBreak(pmdoc, engine)).toEqual({
      pmdoc: true,
      engine: true,
      differs: true,
      indentationAlone: true,
    });
    expect(htmlAfterBreak(pmdoc, pmdoc)).toEqual({
      pmdoc: true,
      engine: true,
      differs: false,
      indentationAlone: false,
    });
    // In a setext heading as in a paragraph.
    const heading = (value: string): JSONNode => ({
      type: "doc",
      content: [
        { type: "heading", attrs: { level: 1 }, content: [text("x"), hardbreak, html(value)] },
      ],
    });
    expect(htmlAfterBreak(heading(MARKER_HTML), heading(MARKER_HTML_KEPT))?.differs).toBe(true);
  });

  test("the same HTML with no marker on the later line is not counted", () => {
    expect(
      htmlAfterBreak(
        paragraph(text("x"), hardbreak, html(PLAIN_HTML)),
        paragraph(text("x"), hardbreak, html(PLAIN_HTML_KEPT))
      )
    ).toBeUndefined();
  });

  test("the HTML with no hard break before it is not counted", () => {
    expect(
      htmlAfterBreak(paragraph(text("x"), html(MARKER_HTML)), paragraph(text("x")))
    ).toBeUndefined();
  });

  test("an engine whose marker opened a block reads it differently, not by indentation", () => {
    const pmdoc = paragraph(text("x"), hardbreak, html(MARKER_HTML));
    const engine: JSONNode = {
      type: "doc",
      content: [
        { type: "paragraph", content: [text("x"), hardbreak, text('<span a="')] },
        { type: "bullet_list", content: [{ type: "list_item", content: [] }] },
      ],
    };
    expect(htmlAfterBreak(pmdoc, engine)).toEqual({
      pmdoc: true,
      engine: false,
      differs: true,
      indentationAlone: false,
    });
  });
});

/** The two autolink classes of `markdown` as this checkout's engine reads it, so the tests run on
 *  trees a parser gives from these spellings and not only on trees built by hand. */
function readAutolinkEnds(markdown: string) {
  const answer = parityEngine.read(markdown, {
    softBreaks: "space",
    rawHtml: "refuse",
    typedBlocks: "strict",
    mintIds: false,
  });
  if (!("doc" in answer)) throw new Error("fixture read refused");
  return autolinkEnds(markdown, answer.doc);
}

describe("the autolink paragraph-end classes", () => {
  test("the six recorded trailing-break spellings count in their own class", () => {
    for (const { md } of URL_END_WRITTEN.slice(0, 6)) {
      expect(readAutolinkEnds(md)).toEqual({ hardBreak: true, markerLine: false });
    }
  });

  test("the quoted autolink and marker line count, not the same link without that line", () => {
    expect(readAutolinkEnds("> <https://x.y/a>\n>\n")).toEqual({
      hardBreak: false,
      markerLine: true,
    });
    expect(readAutolinkEnds("> <https://x.y/a>\n")).toEqual({
      hardBreak: false,
      markerLine: false,
    });
  });

  test("a break inside a paragraph, an escaped backslash and non-paragraphs do not count", () => {
    for (const md of [
      "<https://x.y/a>\\\nz\n",
      "<https://x.y/a>\\\\\n",
      "[https://x.y/a](https://x.y/a)\\\n",
      "# <https://x.y/a>\\\n",
      "```\n<https://x.y/a>\\\n```\n",
      "`<https://x.y/a>\\`\n",
      "> <https://x.y/a>\n> z\n>\n",
    ]) {
      expect(readAutolinkEnds(md)).toEqual({ hardBreak: false, markerLine: false });
    }
  });

  test("the omit-break candidate spellings fall in neither class", () => {
    for (const { md } of URL_END_CANDIDATES) {
      expect(readAutolinkEnds(md)).toEqual({ hardBreak: false, markerLine: false });
    }
  });
});

describe("the tag-alone paragraph class", () => {
  const doc = (...paragraphs: JSONNode[][]): JSONNode => ({
    type: "doc",
    content: paragraphs.map((content) => ({ type: "paragraph", content })),
  });
  // A replacement of `Body.` by `<br>`: main refuses the paragraph as block HTML, and the engine
  // stores a paragraph of the one tag.
  const stored = doc([text("Intro.")], [html("<br>")]);

  test("a paragraph of one inline-HTML tag alone is counted by how each parser reads it", () => {
    expect(tagAlone(true, undefined, stored)).toBe("refuses");
    expect(tagAlone(false, stored, stored)).toBe("both");
    expect(tagAlone(false, doc([text("Intro.")], [text("<br>")]), stored)).toBe("engine");
    expect(tagAlone(false, stored, doc([text("Intro.")], [text("<br>")]))).toBe("pmdoc");
  });

  test("a tag with text beside it on its line, or a paragraph of text, is not counted", () => {
    expect(tagAlone(true, undefined, doc([html("<br>"), text("after")]))).toBeUndefined();
    expect(tagAlone(false, doc([text("Body.")]), doc([text("Body.")]))).toBeUndefined();
  });
});

describe("the table-row line class", () => {
  const TABLE = "| Key | Value |\n| --- | --- |\n| A10 | old |\n";
  const table = (...rows: string[][]): JSONNode => ({
    type: "table",
    content: rows.map((row) => ({
      type: "table_row",
      content: row.map((cell) => ({
        type: "table_cell",
        content: [{ type: "paragraph", content: [text(cell)] }],
      })),
    })),
  });
  // goldmark's tree: the line after the last row is one more body row.
  const goldmark: JSONNode = {
    type: "doc",
    content: [table(["Key", "Value"], ["A10", "old"], ["A11", "new"])],
  };
  /** This checkout's engine's tree, so the class is held to what the parser reads. */
  const engineTree = (markdown: string): JSONNode => {
    const answer = parityEngine.read(markdown, {
      softBreaks: "space",
      rawHtml: "refuse",
      typedBlocks: "strict",
      mintIds: false,
    });
    if (!("doc" in answer)) throw new Error("fixture read refused");
    return answer.doc;
  };

  test("indented code, an ordered item not numbered 1 or an empty item after the last row", () => {
    for (const line of ["    | A11 | new |", "\t| A11 | new |", "2. A11", "-"]) {
      const markdown = `${TABLE}${line}\n`;
      expect(tableRowLine(markdown, goldmark, engineTree(markdown))).toBe("pmdocRow");
    }
  });

  test("a plain row, a blank line before the line, an item numbered 1 or fenced code are not counted", () => {
    for (const markdown of [
      `${TABLE}| A11 | new |\n`,
      `${TABLE}\n    | A11 | new |\n`,
      `${TABLE}1. A11\n`,
      `\`\`\`\n${TABLE}    | A11 | new |\n\`\`\`\n`,
    ]) {
      expect(tableRowLine(markdown, goldmark, engineTree(markdown))).toBeUndefined();
    }
  });
});

describe("main's refusal classes", () => {
  const tree = { tree: paragraph(text("para")) };
  const typedBlocks = new Set(["callout"]);

  test("each class is recognized by main's own refusal, with every caller's answer", () => {
    for (const { name, words } of MAIN_REFUSAL_CLASSES) {
      const guard = { refusal: { message: `outside Proof schema: ${words[0]}` } };
      expect(
        mainRefusals(
          {
            "read:parse": guard,
            "read:written": { refusal: { message: "another refusal" } },
            "read:display_latest": tree,
            "fact:outline": { value: 1 },
            "read:inline": { unsupported: "not a text" },
          },
          {
            "read:parse": tree,
            "read:written": tree,
            "read:display_latest": tree,
            "fact:outline": { refusal: { message: "refused" } },
            "read:inline": { unsupported: "not a text" },
          },
          typedBlocks
        )
      ).toEqual([
        [name, "fact:outline", "answers", "refuses otherwise"],
        [name, "read:display_latest", "falls back block by block", "answers"],
        [name, "read:inline", "no answer", "no answer"],
        [name, "read:parse", "refuses with the class's words", "answers"],
        [name, "read:written", "refuses otherwise", "answers"],
      ]);
    }
  });

  test("the head's answer tells a typed block, literal text and refusal reasons apart", () => {
    const entry = MAIN_REFUSAL_CLASSES.find(({ name }) => name === "malformed-directive");
    if (!entry) throw Error("the malformed-directive class is missing");
    const guard = { refusal: { message: `outside Proof schema: ${entry.words[0]}` } };
    const variants: [object, string][] = [
      [{ tree: { type: "doc", content: [{ type: "callout" }] } }, "opens a typed block"],
      [{ tree: paragraph(text(":::callout{#} Body. :::")) }, "answers as literal directive text"],
      [guard, "refuses with the class's words"],
      [
        { refusal: { message: 'typed block "callout" does not declare attribute "title\tkind"' } },
        "refuses with an undeclared attribute",
      ],
      [
        {
          refusal: {
            message: "line 1 opens a block inside 100 blocks; a document nests at most 100 blocks",
          },
        },
        "refuses with the nesting bound",
      ],
    ];
    for (const [answer, label] of variants) {
      expect(mainRefusals({ "read:parse": guard }, { "read:parse": answer }, typedBlocks)).toEqual([
        ["malformed-directive", "read:parse", "refuses with the class's words", label],
      ]);
    }
  });

  test("a display answer falls back only where main's whole-document read refused", () => {
    const guard = { refusal: { message: MAIN_REFUSAL_CLASSES[0]?.words[0] ?? "" } };
    const result = mainRefusals(
      { "read:parse": tree, "read:written": guard, "read:display_latest": tree },
      { "read:parse": tree, "read:written": tree, "read:display_latest": tree },
      typedBlocks
    );
    expect(result.find(([, field]) => field === "read:display_latest")?.[2]).toBe("answers");
  });

  test("a text main refuses for another reason, or reads, is not counted", () => {
    expect(
      mainRefusals({ "read:parse": { refusal: { message: "another refusal" } } }, {}, typedBlocks)
    ).toEqual([]);
    expect(mainRefusals({ "read:parse": tree }, { "read:parse": tree }, typedBlocks)).toEqual([]);
  });

  test("a legacy fence decoding refusal remains a counted refusal, not a success", () => {
    const guard = {
      refusal: {
        message:
          "outside Proof schema: a code block whose language holds a backslash escape or a character reference",
      },
    };
    expect(
      mainRefusals(
        { "read:parse": guard, "read:written": guard },
        { "read:parse": { tree: { type: "doc", content: [{ type: "code_block" }] } } },
        typedBlocks
      )
    ).toEqual([
      ["fence-info-decodes", "read:parse", "refuses with the class's words", "answers"],
      ["fence-info-decodes", "read:written", "refuses with the class's words", "no answer"],
    ]);
  });

  test("the mixed build counts main's refusal of the head's bytes apart from the original's", () => {
    const lazy = {
      refusal: {
        message:
          "outside Proof schema: a table a line continuing its container lazily would be a row of",
      },
    };
    expect(
      mixedBuild({ "read:parse": tree }, { "read:parse": lazy, "read:display_latest": tree })
    ).toEqual([["lazy-line-after-table", false]]);
    expect(mixedBuild({ "read:written": lazy }, { "read:parse_rendering": lazy })).toEqual([
      ["lazy-line-after-table", true],
    ]);
    // A display read that falls back is no refusal of the bytes.
    expect(mixedBuild({ "read:parse": tree }, { "read:display_latest": lazy })).toEqual([]);
  });
});

describe("the rendering over 1 MiB class", () => {
  const within = "a".repeat(STORE_LIMIT);
  const over = `${within}a`;

  test("the bound includes 1 MiB and counts rendered UTF-8 bytes, not characters", () => {
    expect(renderingOverLimit(within, within, over)).toEqual({ base: false, head: true });
    expect(renderingOverLimit(over, within, over)).toBeUndefined();
    expect(
      renderingOverLimit("a", "é".repeat(STORE_LIMIT / 2), "é".repeat(STORE_LIMIT / 2 + 1))
    ).toEqual({ base: false, head: true });
  });

  test("a text main does not render still counts when the head's rendering crosses the bound", () => {
    expect(renderingOverLimit("a", undefined, over)).toEqual({ head: true });
    expect(renderingOverLimit("a", within, undefined)).toBeUndefined();
  });
});

describe("the data-proof and data-dispatch classes", () => {
  const tagged = (opening: string): JSONNode =>
    paragraph(html(opening), text("Zed"), html("</span>"));
  const marked = (mark: string): JSONNode => paragraph(text("Zed", mark));
  const authoredHtml = tagged('<span data-proof="authored" data-by="human:a">');
  const proof = (main: JSONNode | undefined, engine: JSONNode | undefined, writing?: string) =>
    tagClasses(main, engine, writing).dataProof;

  test("a written data-proof tag is counted by how each reader reads it", () => {
    expect(proof(authoredHtml, marked("proofAuthored"))).toEqual({
      reading: "pmdocHtmlEngineMark",
      kinds: ["authored"],
      unclosed: false,
      closed: true,
    });
    expect(proof(marked("proofFlagged"), marked("proofFlagged"))).toEqual({
      reading: "bothMark",
      kinds: ["flagged"],
    });
    expect(proof(tagged("<span data-proof='approved'>"), authoredHtml)).toEqual({
      reading: "bothHtml",
      kinds: ["authored", "approved"],
      unclosed: false,
      closed: true,
    });
    expect(proof(tagged('<span data-proof="comment">'), marked("proofComment"))?.kinds).toEqual([
      "comment",
    ]);
    expect(
      proof(tagged('<span data-proof="suggestion" data-id="s1">'), marked("proofSuggestion"))
    ).toEqual({
      reading: "pmdocHtmlEngineMark",
      kinds: ["suggestion"],
      unclosed: false,
      closed: true,
    });
    expect(proof(authoredHtml, paragraph(text("Zed")))?.reading).toBe("other");
  });

  // The paired span rows of pmdoc/testdata/display-html-provenance.json: an opening tag alone on
  // its line, which main keeps as an HTML atom and the engine reads as a mark over the next
  // block, or drops where no block follows inside its container.
  test("an opening tag main never sees closed is counted as an unclosed span", () => {
    const opening = html('<span data-proof="comment" data-id="c1" data-by="ai:x">');
    const mainPaired5: JSONNode = {
      type: "doc",
      content: [
        { type: "paragraph", content: [opening] },
        { type: "paragraph", content: [text("After")] },
      ],
    };
    expect(proof(mainPaired5, marked("proofComment"))).toEqual({
      reading: "pmdocHtmlEngineMark",
      kinds: ["comment"],
      unclosed: true,
      closed: false,
    });
    const quoted = (content: JSONNode[]): JSONNode => ({
      type: "doc",
      content: [{ type: "blockquote", content: [{ type: "paragraph", content }] }],
    });
    expect(proof(quoted([opening]), quoted([]))).toEqual({
      reading: "other",
      kinds: ["comment"],
      unclosed: true,
      closed: false,
    });
    const ask = html('<span data-dispatch="ask" data-id="a1" data-by="ai:x">');
    expect(tagClasses(paragraph(ask, text("Zed")), marked("dispatchAsk")).dataDispatch).toEqual({
      reading: "pmdocHtmlEngineMark",
      kinds: ["ask"],
      unclosed: true,
      closed: false,
    });
  });

  test("whether the head's writing keeps the tag is counted with it", () => {
    expect(proof(authoredHtml, marked("proofAuthored"), "Zed\n")?.headKeepsTag).toBe(false);
    expect(
      proof(authoredHtml, marked("proofAuthored"), '<span data-proof="authored">Zed</span>\n')
        ?.headKeepsTag
    ).toBe(true);
    expect(
      proof(authoredHtml, marked("proofAuthored"), '<span data-dispatch="ask">Zed</span>\n')
        ?.headKeepsTag
    ).toBe(false);
  });

  test("a data-dispatch ask tag is a class of its own, and an unknown kind a defect", () => {
    const ask = tagged('<span data-dispatch="ask" data-id="a1" data-by="ai:x">');
    expect(tagClasses(ask, marked("dispatchAsk"))).toEqual({
      dataDispatch: {
        reading: "pmdocHtmlEngineMark",
        kinds: ["ask"],
        unclosed: false,
        closed: true,
      },
    });
    expect(tagClasses(tagged('<span data-dispatch="bogus" data-id="b1">'), undefined)).toEqual({
      dispatchUnknown: true,
    });
  });

  test("another tag or no tag is in neither class", () => {
    for (const opening of ['<span class="note">', '<span data-proof="other">', "<b>"]) {
      expect(tagClasses(tagged(opening), paragraph(text("Zed")))).toEqual({});
    }
    expect(tagClasses(paragraph(text("Zed", "strong")), undefined)).toEqual({});
  });
});

describe("the closing-tag list item class", () => {
  const item = (...content: JSONNode[]): JSONNode => ({ type: "list_item", content });
  const list = (...items: JSONNode[]): JSONNode => ({
    type: "doc",
    content: [{ type: "bullet_list", content: items }],
  });
  const line = (...content: JSONNode[]): JSONNode => ({ type: "paragraph", content });
  // `* </pre>\n  * Bravo\n* Charlie\n`: main's display tree keeps the nested list after the
  // closing tag, the engine reads the tag and the next line as one HTML block.
  const mainKeeps = list(
    item(line(html("</pre>")), list(item(line(text("Bravo"))))),
    item(line(text("Charlie")))
  );
  const engineAbsorbs = list(item(line(html("</pre>\n* Bravo"))), item(line(text("Charlie"))));

  test("a following block main keeps and the engine absorbs is counted by each reading", () => {
    expect(closingTagListItem(mainKeeps, engineAbsorbs)).toBe("pmdocBlockEngineAbsorbed");
    expect(closingTagListItem(mainKeeps, mainKeeps)).toBe("bothBlock");
    expect(closingTagListItem(engineAbsorbs, engineAbsorbs)).toBe("bothAbsorbed");
    expect(closingTagListItem(mainKeeps, undefined)).toBe("other");
  });

  test("a closing tag alone in its item, an opening tag or a plain list is not counted", () => {
    const alone = list(item(line(html("</pre>"))), item(line(text("Charlie"))));
    expect(closingTagListItem(alone, alone)).toBeUndefined();
    const opening = list(item(line(html("<pre>")), list(item(line(text("Bravo"))))));
    expect(closingTagListItem(opening, opening)).toBeUndefined();
    const plain = list(item(line(text("Alpha")), list(item(line(text("Bravo"))))));
    expect(closingTagListItem(plain, plain)).toBeUndefined();
  });
});

describe("the snippet-fence class", () => {
  // fragment_test.go's two rows: a fenced block after a closed HTML comment block, which main's
  // code reader misses, and each build's answer for the search hit inside it.
  const rowOne = {
    main: "`\uE000y\uE001-z` one two three",
    head: "```\n`\uE000y\uE001-z` one two three and the rest of the line",
  };
  const rowTwo = {
    main: "```\n\n| col |\n| --- |\n| `a\\|b` \uE000zqai\uE001 w1 |\n\n```",
    head: "```\n| col |\n| --- |\n| `a\\|b` \uE000zqai\uE001 w1 |",
  };
  const markdown = "<!-- a note\n\n```--> closes it\n\n```\n`y-z` one two three\n```\n";
  const block = { Start: markdown.indexOf("```\n`y"), End: markdown.length, Block: true };

  test("answers that differ by code-block framing alone are told from other differences", () => {
    expect(framingOnly(rowOne.main, rowOne.head)).toBe(true);
    expect(framingOnly(rowTwo.main, rowTwo.head)).toBe(true);
    expect(framingOnly("a \uE000b\uE001 c", "d \uE000e\uE001 f")).toBe(false);
  });

  test("a block the head reads and main misses is counted with its hits", () => {
    expect(
      snippetFence(
        markdown,
        [],
        [block],
        [{ Line: 6, Answer: rowOne.main }],
        [{ Line: 6, Answer: rowOne.head }]
      )
    ).toEqual({ inClass: true, afterHtml: true, hits: 1, framing: 1, other: 0 });
  });

  test("main's scanner pairing the fences otherwise covers the fence lines and misses the code", () => {
    const mispaired = [
      { Start: markdown.indexOf("```-->"), End: markdown.indexOf("`y"), Block: true },
      { Start: markdown.lastIndexOf("```"), End: markdown.length, Block: true },
    ];
    expect(snippetFence(markdown, mispaired, [block], [], [])?.inClass).toBe(true);
  });

  test("a head block that main covers but for whitespace is not in the class", () => {
    const shorter = { ...block, End: block.End - 1 };
    expect(snippetFence(markdown, [shorter], [block], [], [])?.inClass).toBe(false);
  });

  test("a block both read, or a text whose facts one side lacks, is not in the class", () => {
    expect(snippetFence(markdown, [block], [block], [], [])).toEqual({
      inClass: false,
      afterHtml: false,
      hits: 0,
      framing: 0,
      other: 0,
    });
    expect(snippetFence(markdown, undefined, [block], [], [])).toBeUndefined();
  });
});

describe("a counts-only report", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "engine-parity-test."));
  const id = `comment:${WORDS[0]}-0001`;
  const boundaryID = "comment:boundary-0002";
  const markerID = "comment:html-0003";
  const plainID = "comment:html-0004";
  const breakID = "comment:autolink-0005";
  const escapedID = "comment:autolink-0006";
  const quoteID = "comment:quote-0007";
  const quoteControlID = "comment:quote-0008";
  const replacementID = "comment:replacement-0009";
  const listID = "comment:list-0010";
  const proofID = "comment:proof-0011";
  const fenceID = "comment:fence-0012";
  const fenceMarkdown = "<!-- a note\n\n```--> closes it\n\n```\n`y-z` one two three\n```\n";
  const fenceBlock = {
    Start: fenceMarkdown.indexOf("```\n`y"),
    End: fenceMarkdown.length,
    Block: true,
  };
  const fenceTree = paragraph(text("note"));
  // Its rendering stays small at main and passes 1 MiB at the head.
  const fenceRecord = (ranges: unknown[], answer: string, markdown: string) => ({
    id: fenceID,
    source,
    reads: { parse: { tree: fenceTree } },
    facts: {
      code_ranges: { value: ranges },
      snippet_fence_hits: { value: [{ Line: 6, Answer: answer }] },
    },
    write: { markdown },
  });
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
  // The third and fourth texts: inline HTML after a hard break, with a marker on its later line
  // and with none, read by pmdoc with the indentation removed and by the base's engine with one
  // column kept.
  const htmlRecord = (inputID: string, value: string) => ({
    id: inputID,
    source,
    reads: { parse: { tree: paragraph(text("x"), hardbreak, html(value)) } },
  });
  const markerSpelling = 'x\\\n<span a="\n    - y\n">';
  const plainSpelling = 'x\\\n<span a="\n    y\n">';
  // The fifth to eighth texts: a hard break written after an autolink at a paragraph's end, the
  // same tree from an escaped backslash, a quoted autolink followed by a marker-only line, and
  // the same quote without that line. Both parsers read them alike.
  const autolinkText: JSONNode = {
    type: "text",
    text: "https://x.y/a",
    marks: [{ type: "link", attrs: { href: "https://x.y/a", title: null } }],
  };
  const backslashTree = paragraph(autolinkText, text("\\"));
  const quoteTree: JSONNode = {
    type: "doc",
    content: [{ type: "blockquote", content: [{ type: "paragraph", content: [autolinkText] }] }],
  };
  const autolinkRecords = [
    { id: breakID, source, reads: { parse: { tree: backslashTree } } },
    { id: escapedID, source, reads: { parse: { tree: backslashTree } } },
    { id: quoteID, source, reads: { parse: { tree: quoteTree } } },
    { id: quoteControlID, source, reads: { parse: { tree: quoteTree } } },
  ];
  const replacementTree: JSONNode = {
    type: "doc",
    content: [
      { type: "paragraph", content: [text("Intro.")] },
      { type: "paragraph", content: [html("<br>")] },
    ],
  };
  const replacementRecord = {
    id: replacementID,
    source,
    reads: { display_latest: { tree: replacementTree } },
  };
  // The eleventh text: main's guard refuses its whole-document read and its display answers;
  // the head reads both.
  const listTree = paragraph(text("t"));
  const listReference = {
    id: listID,
    source,
    reads: {
      parse: {
        refusal: {
          classes: ["ErrSchema"],
          message:
            "schema: an empty list item followed by a blank line inside another list item, " +
            "where goldmark ends the outer item and the browser editor does not",
        },
      },
      display_latest: { tree: listTree },
    },
  };
  const listCandidate = {
    id: listID,
    source,
    reads: { parse: { tree: listTree }, display_latest: { tree: listTree } },
  };
  // The twelfth text: a written authored tag, inline HTML to pmdoc at both revisions and the mark
  // to the base's engine.
  const proofHtml = {
    id: proofID,
    source,
    reads: {
      parse: {
        tree: paragraph(
          html('<span data-proof="authored" data-by="human:a">'),
          text("Zed"),
          html("</span>")
        ),
      },
    },
  };
  const proofMark = {
    id: proofID,
    source,
    reads: { parse: { tree: paragraph(text("Zed", "proofAuthored")) } },
  };
  const inputs = jsonl("inputs.jsonl", [
    { id, source, md: TEXT },
    { id: boundaryID, source, md: "x\u0085**!Zed** y" },
    { id: markerID, source, md: markerSpelling },
    { id: plainID, source, md: plainSpelling },
    { id: breakID, source, md: "<https://x.y/a>\\\n" },
    { id: escapedID, source, md: "<https://x.y/a>\\\\\n" },
    { id: quoteID, source, md: "> <https://x.y/a>\n>\n" },
    { id: quoteControlID, source, md: "> <https://x.y/a>\n" },
    { id: replacementID, source, md: "Intro.\n\n<br>\n" },
    { id: listID, source, md: "- t\n\n  -\n\n  para\n" },
    { id: proofID, source, md: '<span data-proof="authored" data-by="human:a">Zed</span>\n' },
    { id: fenceID, source, md: fenceMarkdown },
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
    htmlRecord(markerID, MARKER_HTML),
    htmlRecord(plainID, PLAIN_HTML),
    ...autolinkRecords,
    replacementRecord,
    listReference,
    proofHtml,
    fenceRecord([], "`\uE000y\uE001-z` one two three", "note\n"),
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
    htmlRecord(markerID, MARKER_HTML),
    htmlRecord(plainID, PLAIN_HTML),
    ...autolinkRecords,
    replacementRecord,
    listCandidate,
    proofHtml,
    fenceRecord([fenceBlock], "```\n`\uE000y\uE001-z` one two three", "x".repeat(STORE_LIMIT + 1)),
  ]);
  const browser = jsonl("browser.jsonl", [
    { id, source, reads: { parse: { tree: paragraph(text(TEXT)) } } },
    { id: boundaryID, source, reads: { parse: { tree: paragraph(text("x\u0085!Zed y")) } } },
    htmlRecord(markerID, MARKER_HTML_KEPT),
    htmlRecord(plainID, PLAIN_HTML_KEPT),
    ...autolinkRecords,
    replacementRecord,
    { id: listID, source, reads: { parse: { tree: listTree } } },
    proofMark,
    { id: fenceID, source, reads: { parse: { tree: fenceTree } } },
  ]);
  const replacementReference = jsonl("replacement-reference.jsonl", [
    { id: "html-replacement", edit: { refusal: { types: ["*docs.ErrInvalidOp"], field: "with" } } },
  ]);
  const replacementCandidate = jsonl("replacement-candidate.jsonl", [
    { id: "html-replacement", edit: { tree: replacementTree, markdown: "Intro.\n\n<br>\n" } },
  ]);
  // Main refuses the bytes the head stores the twelfth text as, with the lazy-table words, and
  // read the original text.
  const mixed = jsonl("mixed.jsonl", [
    {
      id: fenceID,
      source,
      reads: {
        parse: {
          refusal: {
            classes: ["ErrSchema"],
            message:
              "outside Proof schema: a table a line continuing its container lazily would be a row of",
          },
        },
        display_latest: { tree: fenceTree },
      },
    },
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
      "--replacement-reference",
      replacementReference,
      "--replacement-candidate",
      replacementCandidate,
      "--mixed",
      mixed,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  const output = `${run.stdout.toString()}${run.stderr.toString()}`;
  const lines = output.split("\n");
  /** The first row under a section's heading line and its column line. */
  const rowUnder = (heading: string) => lines[lines.indexOf(heading) + 2];
  rmSync(scratch, { recursive: true, force: true });

  test("it runs", () => {
    expect(run.exitCode).toBe(0);
  });

  test("it prints no word of the texts, no id and no message", () => {
    for (const word of WORDS) expect(output.toLowerCase()).not.toContain(word.toLowerCase());
    for (const inputID of [
      id,
      boundaryID,
      markerID,
      plainID,
      breakID,
      quoteID,
      listID,
      proofID,
      fenceID,
    ]) {
      expect(output).not.toContain(inputID);
    }
    expect(output).not.toContain("span");
    expect(output).not.toContain("x.y");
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
    expect(lines).toContain("production:comment\t1\t1\t0\t0");
    expect(lines).toContain("production:comment\tstrong\tisolated\t1\t1\t0");
    expect(lines).toContain("production:comment\temphasis\toverlapping\t0\t0\t0");
  });

  test("it counts the hard-break HTML text with a marker and not the one without", () => {
    expect(lines).toContain(
      "html-after-hard-break-marker-line: inline HTML after a hard break, a later line of its " +
        "value opening with a list or block marker"
    );
    // One text, in both trees, read differently, and by the indentation alone.
    expect(lines).toContain("production:comment\t1\t0\t0\t1\t1\t1");
  });

  test("it counts each autolink paragraph end and not its control", () => {
    // One text each, in both trees: the escaped backslash and the quote with no marker-only line
    // are not counted.
    expect(
      rowUnder(
        "autolink-hard-break-paragraph-end: a paragraph whose last inline is a hard break " +
          "written after an autolink"
      )
    ).toBe("production:comment\t1\t0\t0\t1");
    expect(
      rowUnder(
        "quote-autolink-marker-line-end: a quote paragraph that ends after an autolink, then a " +
          "line of the quote marker alone"
      )
    ).toBe("production:comment\t1\t0\t0\t1");
  });

  test("it counts the standalone break replacement's caller consequence", () => {
    expect(lines).toContain("html-tag-alone-paragraph: document-edit replacement consequence");
    expect(lines).toContain("production:comment\trefusal-to-stored-paragraph\t1");
    expect(lines.filter((line) => line.endsWith("\trefusal-to-stored-paragraph\t2"))).toEqual([]);
  });

  test("it counts each main-refusal class, zero included, with each field's answer", () => {
    expect(lines).toContain("production:comment\tempty-item-blank-line-in-item\t1");
    expect(lines).toContain("production:comment\tmalformed-directive\t0");
    expect(lines).toContain(
      "production:comment\tempty-item-blank-line-in-item\tread:parse\trefuses with the class's words\tanswers\t1"
    );
    expect(lines).toContain(
      "production:comment\tempty-item-blank-line-in-item\tread:display_latest\tfalls back block by block\tanswers\t1"
    );
  });

  test("it counts a text whose head rendering alone crosses 1 MiB", () => {
    expect(
      rowUnder(
        "rendering-over-1mib: stored texts within the 1 MiB bound whose rendering is over it"
      )
    ).toBe("production:comment\t1\t0\t1\t1\t0");
  });

  test("it counts main refusing the bytes the head stores a text as, apart from the original", () => {
    expect(
      rowUnder(
        "mixed build: main reading the bytes the head stores a text as, where those differ and the head reads them back"
      )
    ).toBe("production:comment\t1");
    expect(lines).toContain("production:comment\tlazy-line-after-table\t1\t1\t0");
  });

  test("it counts the written data-proof tag and its caller outcomes", () => {
    expect(
      rowUnder(
        "data-proof-literal: literal data-proof authored, flagged, approved, comment or suggestion tags in stored text"
      )
      // One text: main HTML and the engine the mark, authored, a closed span.
    ).toBe("production:comment\t1\t1\t0\t0\t0\t1\t0\t0\t0\t0\t0\t1\t0\t0");
    expect(lines).toContain("production:comment\tread:parse\tequal\t1");
    expect(rowUnder("data-dispatch-literal: literal data-dispatch ask tags in stored text")).toBe(
      "production:comment\t0\t0\t0\t0\t0\t0\t0\t0\t0\t0"
    );
    expect(rowUnder("data-dispatch tags of a kind with no mark (a defect, no reading class)")).toBe(
      "production:comment\t0"
    );
    expect(
      rowUnder(
        "closing-tag-list-item: a list item opening with a closing HTML tag followed by another block"
      )
    ).toBe("production:comment\t0\t0\t0\t0\t0");
  });

  test("it counts the code block main's code reader misses and its differing snippets", () => {
    expect(
      rowUnder(
        "code-block-after-html-block: a code block the head's code reader reads and main's " +
          "misses, and its search snippets"
      )
    ).toBe("production:comment\t1\t1\t1\t1\t1\t0\t0\t0");
  });
});

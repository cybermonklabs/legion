import { beforeAll, describe, expect, test } from "bun:test";
import type { TextCounts } from "@legion/contracts/dispatch-editor-text";
import { type Node as ProseMirrorNode, Slice } from "@milkdown/prose/model";
import type { DocumentJSON } from "../src/document-json.js";
import { firstMisread } from "../src/read-back.js";
import { createServerText, type ServerText } from "../src/server-text.js";
import {
  type Inside,
  readStretch,
  type Seat,
  type StoredStretch,
  type WrittenStretch,
  writeStretches,
} from "../src/stretch.js";
import { uploadStretches } from "../src/upload-stretches.js";
import { serverBlockSchema } from "./block-schema-fixture";

let text: ServerText;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
});

const inside = (given: Partial<Inside> = {}): Inside => ({
  starts: false,
  ends: false,
  nested: true,
  seat: "line",
  marks: [],
  ...given,
});

function readBlock(markdown: string): ProseMirrorNode | undefined {
  const [read] = text.readPieces([{ markdown, source: "sent", place: "inside" }]);
  return read.kind === "answered" && read.blocks.length === 1 ? read.blocks[0] : undefined;
}

const lineOf = (words: string): DocumentJSON => ({
  type: "paragraph",
  content: [{ type: "text", text: words }],
});

function upload(
  sent: string,
  given: Partial<Inside> = {},
  markdown = " one ",
  line = lineOf(" one ")
) {
  const { paragraphs } = uploadStretches(text, {
    op: "upload stretches",
    paragraphs: [[{ line, markdown, inside: inside(given), sent }]],
  });
  return paragraphs[0]?.[0];
}

describe("a stretch of a paragraph", () => {
  test.each<[string, Partial<Inside>, string]>([
    [" two ", {}, " two "],
    [" *two* and `a` ", {}, " *two* and `a` "],
    [" [two](https://example.test/a) ", {}, " [two](https://example.test/a) "],
    [" two.", { ends: true }, " two."],
    ["Two ", { starts: true }, "Two "],
    [" `a | b` ", {}, " `a | b` "],
  ])("holds the words that were sent: %p, %p", (sent, given, markdown) => {
    const [line, stored] = given.starts
      ? [lineOf("one "), "one "]
      : given.ends
        ? [lineOf(" one"), " one"]
        : [lineOf(" one "), " one "];
    expect(upload(sent, given, stored, line)?.markdown).toBe(markdown);
  });

  test("has every backslash, unless it is the whole paragraph", () => {
    const sent = " two_words [x] ";
    expect(upload(sent)?.markdown).toBe(" two\\_words \\[x] ");
    const whole = { starts: true, ends: true };
    expect(upload("two_words [x]", whole, "one", lineOf("one"))?.markdown).toBe("two_words [x]");
  });

  test("keeps the stored text of a whole paragraph that was sent with fewer backslashes", () => {
    const stored = "two\\_words \\[x]";
    const sent = "two_words [x]";
    const answer = upload(sent, { starts: true, ends: true }, stored, lineOf(sent));
    expect(answer?.markdown).toBe(stored);
    expect(answer?.counts.after).toEqual(answer?.counts.before as TextCounts);
  });

  test("is taken only if its stored text holds the blanks at its start", () => {
    const whole = { starts: true, ends: true };
    const line = lineOf("  one");
    expect(upload("&#x20; two", whole, "&#x20; one", line)?.markdown).toBe("&#x20; two");
    expect(upload("two", whole, "one", line)).toBeUndefined();
  });

  test.each([" two **three** ", " **two** ", " **two** three ", " two[^a] ", " `two`, a\\* "])(
    "grows by as much as its paragraph: %p",
    (sent) => {
      const footnotes = ["a"];
      const countsOf = (words: string) => {
        const markdown = `The words before it${words}and the words after it.`;
        const [read] = text.readPieces([
          { markdown, source: "stored", place: "inside", footnotes },
        ]);
        return read.kind === "answered" ? read.counts : undefined;
      };
      const grew = (before?: TextCounts, after?: TextCounts) =>
        before && after && [after.elements - before.elements, after.nodes - before.nodes];
      const stretch = { line: lineOf(" one "), markdown: " one ", inside: inside(), sent };
      const { paragraphs } = uploadStretches(text, {
        op: "upload stretches",
        paragraphs: [[{ ...stretch, footnotes }]],
      });
      const counts = paragraphs[0]?.[0].counts;
      const whole = grew(countsOf(" one "), countsOf(sent));
      expect(whole).toBeDefined();
      expect(grew(counts?.before, counts?.after)).toEqual(whole);
    }
  );

  test.each<[string, string, Partial<Inside>]>([
    ["a line break in a list", " one\ntwo ", {}],
    ["the border of a cell", " `a | b` ", { seat: "cell" }],
    ["a box of a task", "[x] one ", { starts: true, seat: "item" }],
    ["a line that makes a table of the one above it", " one\n| --- ", { nested: false }],
    ["an end of a paragraph", " one\n\ntwo ", { nested: false }],
    ["no blank at its border", "one ", {}],
    ["nothing", "  ", {}],
    ["a lone code sign", " the `road ", {}],
    ["the end of a link", " the road](u) ", {}],
  ])("is not taken with %s", (_, sent, given) => {
    expect(upload(sent, given)).toBeUndefined();
  });

  test.each([
    [" ~5 minutes ", [" gone~ "], [" ~6 ", " ~ ", " *a "]],
    [" gone~ ", [" ~5 "], [" gone~ ", " ~ "]],
    [" *word ", [" a* "], [" *a ", " a_ "]],
    [" a~~word~~ ", [" ~5 ", " a~ "], [" *a "]],
    [" a**word** ", [" *a ", " a* "], [" a_a "]],
    [" (**`word`**) ", [" *a ", " a* "], [" a_a "]],
    [" [word ", [" a]. "], [" a) "]],
    [" [word](u) ", [" [a "], [" a]. "]],
  ])("is taken unless a sign in it may pair with one in the next: %s", (sent, pair, others) => {
    const stretch = { line: lineOf(" one "), markdown: " one ", inside: inside() };
    const taken = (next: string) =>
      uploadStretches(text, {
        op: "upload stretches",
        paragraphs: [[sent, next].map((words) => ({ ...stretch, sent: words }))],
      }).paragraphs[0] !== null;
    expect(pair.filter(taken)).toEqual([]);
    expect(others.filter(taken)).toEqual(others);
  });

  test.each([
    [" *word ", "strong", false],
    [" *word ", "strike_through", true],
    [" a *word* ", "strong", true],
  ])("is taken unless a lone sign may pair with a mark outside it: %s, %s", (sent, mark, is) => {
    expect(upload(sent, { marks: [mark] }) !== undefined).toBe(is);
  });

  test.each<[string, Seat, string, string]>([
    ["a cell", "cell", "two \\| three", "# one"],
    ["an item", "item", "two [x]", "one"],
    ["an open task", "open task", "*two*", "one"],
  ])("is written as in %s", (_, seat, sent, markdown) => {
    const whole = { starts: true, ends: true, seat };
    expect(upload(sent, whole, markdown, lineOf(markdown))?.markdown).toBe(sent);
  });

  test.each([
    ["strong", " two ", " two "],
    ["strong", " two*three ", undefined],
    ["strong", " two** three **four ", undefined],
    ["emphasis", " two **three** ", " two **three** "],
    ["inlineCode", " two ", undefined],
  ])("ends in words that are %s: %p", (mark, sent, markdown) => {
    const line: DocumentJSON = {
      type: "paragraph",
      content: [{ type: "text", text: " one ", marks: [{ type: mark }] }],
    };
    expect(upload(sent, { marks: [mark] }, " one ", line)?.markdown).toBe(markdown);
  });

  test.each([
    [" one **two ", " one two "],
    [" one ", " two "],
    [" one\ntwo ", " one two "],
  ])("is not taken if its stored text %p does not read as its stored words", (markdown, words) => {
    expect(upload(" a ", {}, markdown, lineOf(words))).toBeUndefined();
  });
});

const ROUNDS = 60;

function generator(from: number): () => number {
  let state = from;
  return () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state / 2 ** 32;
  };
}

const random = generator(20270102);

const pick = <Item>(items: readonly Item[]): Item =>
  items[Math.floor(random() * items.length)] as Item;

const WORDS = ["gate", "road", "the", "a", "who", "river", "early", "2", "and,", "it's", "é"];

const SIGNS = [
  ..."*_~`<>[]()|&\\#-+=!:.",
  ..."*a _a ~a `a <a [a (a !a a* a_ a~ a` a> a] a) a*b a_b a~b a`b ~~a a~~ **a a** __a a__".split(
    " "
  ),
  ..."](u) b](u) b](u)c ![a <!-- --> </a <a> [^a [^a] [x] [ ] <https://a https://a.b a@b.c &amp; 1. a| |a".split(
    " "
  ),
];

const MARKED: readonly ((words: string) => string)[] = [
  (words) => `**${words}**`,
  (words) => `~~${words}~~`,
  (words) => `*${words}*`,
  (words) => `\`${words}\``,
  (words) => `[${words}](https://example.test/a)`,
  (words) => `a**${words}**b`,
  (words) => `***${words}***`,
];

const BLOCKS: readonly (readonly [Seat, (line: string) => string])[] = [
  ["line", (line) => line],
  ["line", (line) => line],
  ["item", (line) => `- ${line}\n- other`],
  ["line", (line) => `- other\n\n  ${line}`],
  ["open task", (line) => `- [ ] ${line}`],
  ["done task", (line) => `- [x] ${line}`],
  ["line", (line) => `> ${line}`],
  ["line", (line) => `:::callout{kind="note" title="T"}\n${line}\n:::`],
  ["cell", (line) => `| ${line} | b |\n| --- | --- |\n| c | d |`],
  ["cell", (line) => `| a | b |\n| --- | --- |\n| ${line} | d |`],
];

const LINE_ENDS = ["", "\n", "\n\n", "\n- a", "\n--- | ---", "  ", "# a", "- a"];

interface Stored {
  readonly seat: Seat;
  readonly markdown: string;
  readonly block: ProseMirrorNode;
  readonly everyEscape: boolean;
}

function endsInAMark({ line, inside: { starts, ends } }: StoredStretch): boolean {
  const marked = (node: ProseMirrorNode | null) => (node?.marks.length ?? 0) > 0;
  return (!starts && marked(line.firstChild)) || (!ends && marked(line.lastChild));
}

interface Found {
  readonly stored: StoredStretch;
  readonly at: number;
  readonly from: number;
  readonly to: number;
}

describe("the same block as the whole one", () => {
  let signs = 0;

  const words = (count: number) =>
    Array.from({ length: count }, () => pick(random() < signs ? SIGNS : WORDS)).join(" ");

  const part = () =>
    pick([words(1), words(2), words(3), pick(MARKED)(pick(WORDS)), pick(MARKED)(words(2))]);

  function stored([seat, around]: (typeof BLOCKS)[number], line: string): Stored | undefined {
    const markdown = around(line);
    const block = readBlock(markdown);
    if (block === undefined) return undefined;
    const everyEscape = random() < 0.7;
    const [written] = text.writeRuns([{ blocks: [block], place: "inside", everyEscape }]);
    if (written.kind !== "written" || !written.same) return undefined;
    return { seat, markdown: written.markdown, block, everyEscape };
  }

  function stretchesOf({ seat, markdown, block, everyEscape }: Stored): Found[] {
    let line = block;
    let start = 0;
    block.descendants((node, position) => {
      if (!node.isTextblock || !node.textContent.includes("m1 ")) return;
      line = node;
      start = position + 1;
    });
    const nested = line !== block;
    if (!everyEscape) {
      const own = /^(?:\| |- \[[ x]\] |- | {2}|> )?(.*m1 .*?)(?: \| [bd] \|)?$/m.exec(markdown);
      if (own === null) return [];
      const from = own.index + own[0].indexOf(own[1]);
      const inside = { starts: true, ends: true, nested, seat, marks: [] };
      const to = from + own[1].length;
      return [{ at: start, from, to, stored: { line, markdown: own[1], inside } }];
    }
    const flat = line.textBetween(0, line.content.size, undefined, "\ufffc");
    return [1, 3].map((first) => {
      const starts = !nested && first === 1 && random() < 0.2;
      const ends = !nested && first === 3 && random() < 0.2;
      const places = (own: string, end: number) => ({
        from: starts ? 0 : own.indexOf(`m${first} `) + 2,
        to: ends ? end : own.indexOf(` m${first + 1}`) + 1,
      });
      const inner = places(flat, line.content.size);
      const around = [line.cut(0, inner.from), line.cut(inner.to)];
      const own = places(markdown, markdown.replace(/\n$/, "").length);
      return {
        at: start + inner.from,
        ...own,
        stored: {
          line: line.cut(inner.from, inner.to),
          markdown: markdown.slice(own.from, own.to),
          inside: {
            starts,
            ends,
            nested,
            seat,
            marks: around.flatMap((side) =>
              side.children.flatMap((node) => node.marks.map(({ type }) => type.name))
            ),
          },
        },
      };
    });
  }

  function sentFor({ stored: { markdown, inside: own } }: Found): string {
    signs = pick([0.05, 0.3]);
    const middle = pick([
      part(),
      `${part()} ${part()}`,
      `a${pick(LINE_ENDS)}`,
      `${pick(LINE_ENDS)}a`,
    ]);
    const sent = pick([` ${middle} `, markdown.replace(pick(markdown.split(" ")), () => middle)]);
    if (own.starts && own.ends) return sent.trim();
    return sent.slice(own.starts && sent.startsWith(" ") ? 1 : 0);
  }

  function inPlace(
    { markdown, block }: Pick<Stored, "markdown" | "block">,
    changes: readonly {
      readonly found: Found;
      readonly line: ProseMirrorNode;
      readonly by: string;
    }[]
  ): Pick<Stored, "markdown" | "block"> {
    return changes.reduceRight(
      (on, { found, line, by }) => ({
        markdown: on.markdown.slice(0, found.from) + by + on.markdown.slice(found.to),
        block: on.block.replace(
          found.at,
          found.at + found.stored.line.content.size,
          new Slice(line.content, 0, 0)
        ),
      }),
      { markdown, block }
    );
  }

  test("for words that are sent, and for words that an edit puts there", () => {
    const taken = { sent: 0, edited: 0, both: 0, whole: 0, marked: 0 };
    const wrong: unknown[] = [];
    for (let round = 0; round < ROUNDS; round++) {
      signs = pick([0.05, 0.15, 0.3]);
      const parts = Array.from({ length: 8 }, part);
      const line = [0, 2, 4, 5].map((at, index) => `${parts[at]} m${index + 1} ${parts[at + 1]}`);
      const around = pick([(words: string) => words, (words: string) => words, pick(MARKED)]);
      const on = stored(pick(BLOCKS), around(line.join(" ")));
      if (on === undefined) continue;
      const stretches = stretchesOf(on);
      if (stretches.length === 0) continue;
      for (let turn = 0; turn < 4; turn++) {
        const chosen = pick([stretches, stretches.slice(0, 1), stretches.slice(-1)]);
        const changes = chosen.flatMap((found) => {
          const sent = sentFor(found);
          const read = readStretch(text, found.stored, sent);
          return read === undefined ? [] : [{ found, read, sent }];
        });
        if (changes.length < chosen.length) continue;
        const write = (of: "sent" | "edited"): readonly WrittenStretch[] | undefined =>
          writeStretches(
            text,
            changes.map(({ found, read }) => ({
              stored: found.stored,
              words: of === "sent" ? read : { line: read.line },
            }))
          );
        for (const of of ["sent", "edited"] as const) {
          const written = write(of);
          if (written === undefined) continue;
          taken[of]++;
          if (written.length === 2) taken.both++;
          if (!on.everyEscape) taken.whole++;
          if (changes.some(({ found: { stored: one } }) => endsInAMark(one))) taken.marked++;
          const texts = [written.map(({ markdown }) => markdown)];
          if (of === "sent") texts.push(changes.map(({ sent }) => sent));
          for (const by of texts) {
            const now = inPlace(
              on,
              written.map(({ line: own }, at) => ({
                found: (changes[at] as (typeof changes)[number]).found,
                line: own,
                by: by[at] as string,
              }))
            );
            const whole = readBlock(now.markdown);
            const reason = whole ? firstMisread(now.block, whole)?.reason : "it is no one block";
            if (reason !== undefined)
              wrong.push({ of, was: on.markdown, is: now.markdown, reason });
          }
        }
      }
    }
    expect(wrong.slice(0, 12)).toEqual([]);
    expect(Math.min(...Object.values(taken))).toBeGreaterThan(ROUNDS / 8);
  });
});

import { beforeAll, describe, expect, test } from "bun:test";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/prose/model";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import {
  type Change,
  EngineHost,
  type EngineRequest,
  type Inside,
  sameTree,
  type WrittenPart,
} from "../src/engine-host.js";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

const ids = Array.from({ length: 64 }, (_, index) => `b-new-${index}`);

let host: EngineHost;
let editor: HeadlessProofEditor;

beforeAll(async () => {
  host = await EngineHost.create(serverBlockSchema);
  editor = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

interface Stored {
  readonly markdown: string;
  readonly doc: ProseMirrorNode;
}

function stored(text: string): Stored {
  const read = host.call({ op: "read", markdown: text, ids }) as { doc: DocumentJSON };
  const { markdown } = host.call({ op: "write", doc: read.doc }) as { markdown: string };
  return { markdown, doc: documentFromJSON(editor.schema, read.doc) };
}

interface Range {
  readonly from: number;
  readonly to: number;
}

interface Written {
  readonly markdown: string;
  readonly block: ProseMirrorNode;
}

const WORDS = ["gate", "road", "the", "a", "who", "river", "early", "1.", "-", "#", "and,", "2"];

const NEW = [
  "gate",
  "",
  "**",
  "`",
  "the early road",
  "[",
  "*a*",
  "~~",
  "1. ",
  "# ",
  "_",
  "\\",
  "| ",
];

const PAIRS: readonly (readonly [string, string])[] = [
  [" **gate ", " road** "],
  [" *gate ", " road* "],
  [" `gate ", " road` "],
  [" ~~gate ", " road~~ "],
  [" [gate ", " road](https://example.test) "],
  [" <a ", " b> "],
  [" <!-- gate ", " road --> "],
];

const MARKED: readonly ((words: string) => string)[] = [
  (words) => `**${words}**`,
  (words) => `~~${words}~~`,
  (words) => `*${words}*`,
  (words) => `\`${words}\``,
  (words) => `[${words}](https://example.test/the "a road")`,
];

const BLOCKS: readonly ((line: () => string) => string)[] = [
  (line) => line(),
  (line) => `## ${line()}`,
  (line) => `- ${line()}\n- ${line()}\n\n  ${line()}`,
  (line) => `1. ${line()}\n2. ${line()}`,
  (line) => `> ${line()}\n>\n> ${line()}`,
  (line) => `:::callout{kind="note" title="T"}\n${line()}\n:::`,
  (line) => `| ${line()} | b |\n| --- | --- |\n| ${line()} | ${line()} |`,
];

type Pick = <Item>(items: readonly Item[]) => Item;

function blockOf(pick: Pick, mark: () => string): string {
  const line = () =>
    Array.from({ length: 3 }, () => {
      const last = pick(WORDS.slice(0, 7));
      const marked = pick(MARKED)(`${pick(WORDS.slice(0, 7))} ${last}`);
      return `${mark()} ${pick(WORDS)} ${marked} ${last} ${pick(WORDS)} ${mark()} ${pick(WORDS)}`;
    }).join(" ");
  return pick(BLOCKS)(line);
}

function generator(seed: number): () => number {
  let state = seed;
  return () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state / 2 ** 32;
  };
}

const textWith = (markdown: string, changes: readonly Change[]) =>
  changes.reduceRight(
    (text, { from, to, with: by }) => text.slice(0, from) + by + text.slice(to),
    markdown
  );

function answer(request: EngineRequest): WrittenPart {
  const { parts } = host.call({ ids, ...request }) as { parts: readonly WrittenPart[] };
  return parts[0] as WrittenPart;
}

const nodesOf = (content: readonly unknown[]) => Fragment.fromJSON(editor.schema, content);

interface Stretch {
  readonly line: ProseMirrorNode;
  readonly start: number;
  readonly inner: Range;
  readonly written: Range;
  readonly inside: Inside;
}

function stretchOf({ markdown, doc }: Stored, first: string, last: string): Stretch {
  const block = doc.child(0);
  const found: Stretch[] = [];
  doc.descendants((node, position) => {
    if (!node.isTextblock) return;
    const flat = node.textBetween(0, node.content.size, undefined, "\ufffc");
    const between = (text: string) => ({
      from: text.indexOf(`${first} `) + first.length,
      to: text.indexOf(` ${last}`) + 1,
    });
    if (!flat.includes(`${first} `)) return;
    const inside = {
      starts: false,
      ends: false,
      nested: block.type.name !== "paragraph",
      cell: block.type.name === "table",
      markdown: "",
      signs: {},
      marks: [],
    };
    const [inner, written] = [between(flat), between(markdown)];
    found.push({ line: node, start: position + 1, inner, written, inside });
  });
  return found[0] as Stretch;
}

function changeInside(
  op: "edit blocks" | "upload",
  { markdown, doc }: Stored,
  { inner, inside, line, start, written }: Stretch,
  changes: readonly Change[]
): Written | undefined {
  const moved = (by: number) =>
    changes.map((change) => ({ ...change, from: change.from - by, to: change.to - by }));
  const old = markdown.slice(written.from, written.to);
  const block = editor.schema.nodes.paragraph
    ?.create(null, line.content.cut(inner.from, inner.to))
    .toJSON() as DocumentJSON;
  const got =
    op === "edit blocks"
      ? answer({
          op,
          blocks: [
            {
              block,
              changes: moved(start + inner.from - 1),
              inside: { ...inside, markdown: old },
            },
          ],
        })
      : answer({
          op,
          parts: [
            {
              markdown: textWith(old, moved(written.from)),
              inside: { ...inside, markdown: old, block },
            },
          ],
        });
  if (!got.same) return undefined;
  const { content } = nodesOf(got.content).child(0);
  return {
    markdown: markdown.slice(0, written.from) + got.markdown + markdown.slice(written.to),
    block: doc.replace(start + inner.from, start + inner.to, new Slice(content, 0, 0)).child(0),
  };
}

function changeWhole(
  op: "edit blocks" | "upload",
  { markdown, doc }: Stored,
  changes: readonly Change[]
): Written | undefined {
  const block = doc.child(0).toJSON() as DocumentJSON;
  const got =
    op === "edit blocks"
      ? answer({ op, blocks: [{ block, changes }] })
      : answer({ op, parts: [{ markdown: textWith(markdown, changes) }] });
  return got.same ? { markdown: got.markdown, block: nodesOf(got.content).child(0) } : undefined;
}

function changesIn(within: Range, count: number, pick: Pick, random: () => number): Change[] {
  const places = Array.from(
    { length: count },
    () => within.from + Math.floor(random() * (within.to - within.from))
  ).sort((a, b) => a - b);
  const pair = count > 1 ? pick([...PAIRS, undefined, undefined]) : undefined;
  return places.map((from, index) => {
    const end = places[index + 1] ?? within.to;
    const to = Math.min(from + pick([0, 0, 1, 4, 9, 20]), end);
    const paired = index === 0 ? pair?.[0] : index === count - 1 ? pair?.[1] : undefined;
    return { from, to, with: paired ?? pick(NEW) };
  });
}

const paragraphOf = (text: string): DocumentJSON => ({
  type: "paragraph",
  content: [{ type: "text", text }],
});

const inside = (given: Partial<Inside>): Inside => ({
  starts: false,
  ends: false,
  nested: true,
  cell: false,
  markdown: " one ",
  block: paragraphOf(" one "),
  signs: {},
  marks: [],
  ...given,
});

type Counts = Inside["signs"];

describe("a stretch of a paragraph", () => {
  test.each([
    ["edit blocks", { starts: false, ends: true }, " and [more", " the road and \\[more."],
    ["upload", { starts: false, ends: true }, " and **more**", " the road and **more**."],
    ["edit blocks", { starts: true, ends: false }, "# two", "\\# two road "],
    ["upload", { starts: true, ends: false }, "two", "two road "],
  ] as const)("keeps its open ends: %s, %p", (op, open, by, markdown) => {
    const text = open.starts ? "one road " : " the road.";
    const at = open.starts ? { from: 0, to: 3 } : { from: 9, to: 9 };
    const block = paragraphOf(text);
    const own = inside({ ...open, markdown: text, block });
    const got =
      op === "edit blocks"
        ? answer({
            op,
            blocks: [
              { block, changes: [{ from: at.from + 1, to: at.to + 1, with: by }], inside: own },
            ],
          })
        : answer({ op, parts: [{ markdown: textWith(text, [{ ...at, with: by }]), inside: own }] });
    expect(got).toMatchObject({ same: true, markdown, content: [{ type: "paragraph" }] });
    expect(nodesOf(got.content).child(0).textContent).toBe(
      markdown.replace("\\", "").replaceAll("**", "")
    );
  });

  test.each([
    ["a line break in a heading", " one\ntwo ", { nested: true }],
    ["the border of a cell", " one | two ", { nested: true, cell: true }],
    ["a list", "- one ", { nested: true, starts: true }],
    ["a lone code sign", " the `road ", {}],
    ["the end of a link", " the road](u) ", {}],
  ])("is not taken by itself with %s", (_, markdown, given) => {
    const own = inside({ nested: false, ...given });
    expect(answer({ op: "upload", parts: [{ markdown, inside: own }] }).same).toBe(false);
  });

  test.each([
    [" a https://road b ", [" [a"], ["a] ", " *a"]],
    [" a https://road.example/a`b` c ", [" [a"], ["a] ", " *a"]],
    [" a (https://road.example/a_b). [c](https://d) <https://e> ", [" <a"], [" [a"]],
    [" a word> ", [" <a", " </"], [" [a", " <0", " < ", " <n"]],
    [" ~5 minutes ", ["a~ "], [" ~0", " ~ ", " *a"]],
    [" gone~ ", [" ~0"], ["a~ ", " ~ "]],
    [" *word ", ["a* "], [" *a", "a_ "]],
    [" a~~word~~ ", [" ~0", ".~a"], ["a~ ", "a~.", " *a"]],
    [" a**word** ", [" *a"], ["a* ", "a_a"]],
    [" a\\~*word* ", [" *a"], ["a* "]],
    [" ~~a.~~*word* ", [" *a"], ["a* "]],
    [" ~~*word*~~ ", [" *a", " ~a"], ["a* "]],
    [" (**`word`**) ", [" *a"], ["a* "]],
  ])("is taken unless a sign in it may pair with one outside it: %s", (markdown, pair, others) => {
    const same = (sign: string) =>
      answer({ op: "upload", parts: [{ markdown, inside: inside({ signs: { [sign]: 1 } }) }] })
        .same;
    expect(pair.filter(same)).toEqual([]);
    expect(others.filter(same)).toEqual(others);
  });

  test.each([
    [" a**word** ", { " *a": 2 }, { " *a": 2 }, {}, true],
    [" a**word** ", { " *a": 2, "a*a": 1 }, { " *a": 2 }, {}, false],
    [" a**word** ", { " *a": 2 }, { " *a": 2 }, { "*": 1 }, false],
    [" a**word** ", { " *a": 2 }, { " *a": 1, ";*a": 1 }, {}, false],
    [" a word> ", { " <a": 1, " < ": 4, "a<=": 2 }, { " <a": 1 }, {}, true],
    [" a word> ", { " <a": 1, " <!": 1 }, { " <a": 1, " <=": 1 }, {}, false],
    [" a word> ", { " <a": 1, " <i": 1 }, { " <a": 1, " <=": 1 }, {}, false],
    [" a word> ", { " <a": 1, " <n": 1 }, { " <a": 2 }, { " <a": 1, " <=": 1 }, true],
    [" a word> ", { " <a": 1 }, { " <a": 1 }, { " <a": 1 }, false],
  ] as [string, Counts, Counts, Counts, boolean][])(
    "is taken if each sign outside that may pair is escaped there: %s, %p, %p, %p",
    (markdown, signs, slashed, elsewhere, is) => {
      const taken = (given: Partial<Inside>) =>
        answer({ op: "upload", parts: [{ markdown, inside: inside({ signs, ...given }) }] }).same;
      expect(taken({ slashed, elsewhere })).toBe(is);
      expect(taken({})).toBe(false);
      expect(taken({ slashed, elsewhere, brought: Object.keys(signs) })).toBe(false);
    }
  );

  test("may begin with a mark at the start of the paragraph", () => {
    const own = inside({
      starts: true,
      markdown: "one ",
      block: paragraphOf("one "),
      signs: { " *a": 1 },
    });
    const part = { markdown: "**`word`** ", inside: own };
    expect(answer({ op: "upload", parts: [part] }).same).toBe(true);
  });

  test.each([
    [" *word ", "strong", false],
    [" *word ", "strike_through", true],
    [" a *word* ", "strong", true],
  ])(
    "is taken unless a lone sign may pair with a mark outside it: %s, %s",
    (markdown, mark, is) => {
      const own = inside({ marks: [mark] });
      expect(answer({ op: "upload", parts: [{ markdown, inside: own }] }).same).toBe(is);
    }
  );

  test.each([
    [" one **two ", " one two "],
    [" one ", " two "],
    [" one\ntwo ", " one two "],
  ])("is not taken if its stored text %p does not read as its stored tree", (markdown, text) => {
    const block = paragraphOf(text);
    const changes = [{ from: 2, to: 2, with: "a" }];
    const own = inside({ markdown, block });
    expect(answer({ op: "upload", parts: [{ markdown: " a ", inside: own }] }).same).toBe(false);
    expect(answer({ op: "edit blocks", blocks: [{ block, changes, inside: own }] }).same).toBe(
      false
    );
  });

  test.each([
    ["the same place", " early ~", "**", " a ~**b** ", true],
    ["another place", " early (", "**", " a ~**b** ", false],
    ["another mark", " early ~", "**", " a ~*b* ", false],
    ["another sign", " early ~", "__", " a ~**b** ", false],
  ])("may hold a mark that could close one outside, if it did before: %s", (...given) => {
    const [, text, sign, markdown, is] = given;
    const content = [
      { type: "text", text },
      { type: "text", text: "road", marks: [{ type: "strong" }] },
      { type: "text", text: " " },
    ];
    const block = { type: "paragraph", content } as DocumentJSON;
    const own = inside({
      markdown: `${text.replace("~", "\\~")}${sign}road${sign} `,
      block,
      signs: { " *a": 1 },
    });
    expect(answer({ op: "upload", parts: [{ markdown, inside: own }] }).same).toBe(is);
  });

  test.each([
    ["*", "*[iv](https://example.com) e*"],
    ["*", "*[iv](https://example.com)*"],
    ["**", "**[iv](https://example.com)**"],
    ["_", '_"iv"_'],
    ["__", '__"iv"__'],
    ["*", '*"iv"*'],
    ["*", "*`iv`*"],
  ])(
    "is taken by the signs of the upload, not by those written for it: a bare %s, %s",
    (sign, by) => {
      const text = `one ${sign}two three (five) six`;
      const { doc } = stored(text);
      const at = text.indexOf("five");
      const changes = [{ from: at, to: at + 4, with: by }];
      const own = stretchOf({ markdown: text, doc }, "three", "six");
      const signs = { [` ${sign.slice(0, 1)}a`]: 1 };
      const with_ = (given: Counts) => ({ ...own, inside: { ...own.inside, signs: given } });
      expect(
        changeInside("upload", { markdown: text, doc }, with_(signs), changes)
      ).toBeUndefined();
      expect(changeInside("upload", { markdown: text, doc }, with_({}), changes)).toBeDefined();
    }
  );

  test("may hold a mark as before only if no other stretch of the change brings a sign", () => {
    const content = [
      { type: "text", text: " early ~" },
      { type: "text", text: "road", marks: [{ type: "strong" }] },
      { type: "text", text: " " },
    ];
    const block = { type: "paragraph", content } as DocumentJSON;
    const own = inside({ markdown: " early \\~**road** ", block });
    const same = (given: Partial<Inside>) =>
      answer({ op: "upload", parts: [{ markdown: " a ~**b** ", inside: { ...own, ...given } }] })
        .same;
    expect(same({ signs: { " *a": 1 } })).toBe(true);
    expect(same({ brought: [" *a"] })).toBe(false);
  });

  test("may not take a mark in a link as proof that the sign outside stays alone", () => {
    const text = "one \\*two three [mi*dd*le](https://example.com) four five six";
    const bare = text.replace("\\", "");
    const { doc } = stored(text);
    expect(stored(bare).markdown).toBe(text);
    const at = bare.indexOf("five") + 1;
    const changes = [{ from: at, to: at + 2, with: "*iv*" }];
    const own = stretchOf({ markdown: bare, doc }, "three", "six");
    const signs = { " *a": 1 };
    const stretch = { ...own, inside: { ...own.inside, signs } };
    expect(changeWhole("upload", { markdown: bare, doc }, changes)?.markdown).toContain("*two");
    expect(changeInside("upload", { markdown: bare, doc }, stretch, changes)).toBeUndefined();
  });

  test.each([
    ["in a bold run", "strong", " one two ", " one road two "],
    ["in a struck run", "strike_through", " one two ", " one road two "],
    ["in an italic run", "emphasis", " one \\*two ", " one road \\*two "],
  ])("may begin and end %s", (_, type, markdown, by) => {
    const text = markdown.replace("\\", "");
    const block = {
      type: "paragraph",
      content: [{ type: "text", text, marks: [{ type }] }],
    } as DocumentJSON;
    const own = inside({ markdown, block });
    const changes = [{ from: 6, to: 6, with: "road " }];
    for (const got of [
      answer({ op: "upload", parts: [{ markdown: by, inside: own }] }),
      answer({ op: "edit blocks", blocks: [{ block, changes, inside: own }] }),
    ]) {
      expect(got).toMatchObject({ same: true, markdown: by });
      const line = nodesOf(got.content).child(0);
      expect(line.textContent).toBe(by.replace("\\", ""));
      expect(line.firstChild?.marks.map((mark) => mark.type.name)).toEqual([type]);
      expect(line.childCount).toBe(1);
    }
  });

  test.each([
    ["strike_through", "upload", " one~~(two)~~three four ", false],
    ["strike_through", "upload", " one three four ", true],
    ["emphasis", "edit blocks", "<br> ", false],
    ["emphasis", "edit blocks", "three ", true],
  ] as const)(
    "may not end a run that reaches beyond it on both sides, whose signs it does not see: %s, %s %s",
    (type, op, by, is) => {
      const markdown = " one four ";
      const content = [{ type: "text", text: markdown, marks: [{ type }] }];
      const block = { type: "paragraph", content } as DocumentJSON;
      const own = inside({ markdown, block });
      const changes = [{ from: 6, to: 6, with: by }];
      const got =
        op === "upload"
          ? answer({ op, parts: [{ markdown: by, inside: own }] })
          : answer({ op, blocks: [{ block, changes, inside: own }] });
      expect(got.same).toBe(is);
    }
  );

  test("may begin in plain words and end in a linked run", () => {
    const marks = [{ type: "link", attrs: { href: "https://example.test", title: "a zz" } }];
    const content = [
      { type: "text", text: " one " },
      { type: "text", text: "two ", marks },
    ];
    const block = { type: "paragraph", content } as DocumentJSON;
    const own = inside({ markdown: " one [two ", block });
    const parts = [{ markdown: " a **road** [three ", inside: own }];
    expect(answer({ op: "upload", parts })).toMatchObject({
      same: true,
      markdown: " a **road** [three ",
    });
  });

  test.each([
    [" one** two ", ["strong"]],
    [" one **two ", ["strong"]],
    [" one_ two ", ["strong"]],
    [" one.**two** ", ["strong"]],
  ])("is not taken if it may end the run that it begins in: %s", (markdown, marks) => {
    const content = [{ type: "text", text: " one ", marks: [{ type: "strong" }] }];
    const own = inside({ block: { type: "paragraph", content } as DocumentJSON, marks });
    expect(answer({ op: "upload", parts: [{ markdown, inside: own }] }).same).toBe(false);
  });

  test.each([
    ["begin", [" one ", "two "]],
    ["end", [" one", " two "]],
  ])(
    "may not %s where two marks overlap, which the text outside can nest otherwise",
    (at, texts) => {
      const both = [{ type: "strong" }, { type: "emphasis" }];
      const content = texts.map((text, index) => ({
        type: "text",
        text,
        marks: (at === "begin") === (index === 0) ? both : [{ type: "strong" }],
      }));
      const block = { type: "paragraph", content } as DocumentJSON;
      const markdown = at === "begin" ? " one* two " : " one *two ";
      const own = inside({ markdown, block, marks: ["strong", "emphasis"] });
      const changes = [{ from: 3, to: 3, with: "a" }];
      expect(answer({ op: "upload", parts: [{ markdown, inside: own }] }).same).toBe(false);
      expect(answer({ op: "edit blocks", blocks: [{ block, changes, inside: own }] }).same).toBe(
        false
      );
    }
  );

  test("keeps a list under an item to whose text an upload adds a blank in front", () => {
    const text = "- one road\n  - the gate";
    const whole = stored(text);
    const changes = [{ from: 2, to: 2, with: " " }];
    expect(changeWhole("upload", whole, changes)?.markdown).toBe("- one road\n- the gate");
    const own = (nested: boolean) =>
      inside({ starts: true, nested, markdown: "one ", block: paragraphOf("one ") });
    const taken = (nested: boolean) =>
      answer({ op: "upload", parts: [{ markdown: " one ", inside: own(nested) }] }).same;
    expect([taken(true), taken(false)]).toEqual([false, true]);
  });

  test.each([
    [{ starts: true, ends: false }, "one ", "1. one ", true],
    [{ starts: true, ends: false }, "one ", "# one ", true],
    [{ starts: true, ends: false }, "one ", " one ", true],
    [{ starts: true, ends: false }, "one ", ":one ", true],
    [{ starts: false, ends: true }, " one", " one **two**", true],
    [{ starts: false, ends: true }, " one", " one ", true],
    [{ starts: false, ends: true }, " one", " one\\\\", true],
    [{ starts: false, ends: true }, " one", " one \\| `a\\|b`", true],
    [{ starts: false, ends: true }, " one", " one | two", false],
    [{ starts: false, ends: false }, " one ", " one | two ", false],
    [{ starts: true, ends: true }, "one", "", true],
  ])("may begin or end where its cell does: %p, %p to %p", (open, old, markdown, same) => {
    const own = inside({ ...open, cell: true, markdown: old, block: paragraphOf(old) });
    const got = answer({ op: "upload", parts: [{ markdown, inside: own }] });
    const text = `${open.starts ? "" : " "}${markdown.trim()}${open.ends ? "" : " "}`;
    expect(got).toMatchObject(same ? { same, markdown: text } : { same });
  });

  test("may hold an upright line in a list", () => {
    const markdown = " `a | b` ";
    expect(answer({ op: "upload", parts: [{ markdown, inside: inside({}) }] })).toMatchObject({
      same: true,
      markdown,
    });
  });

  test.each(["edit blocks", "upload"] as const)(
    "gets the same answer beside others as by itself: %s",
    (op) => {
      const block = paragraphOf("one two ");
      const own = inside({ starts: true, markdown: "one two ", block });
      const texts = ["road ", "# road ", "**gate** ", "```", "- road ", "", "[a]: b ", "<!-- "];
      const ask = (given: readonly string[]) => {
        const request: EngineRequest =
          op === "upload"
            ? { op, parts: given.map((text) => ({ markdown: `${text}two `, inside: own })) }
            : {
                op,
                blocks: given.map((text) => ({
                  block,
                  changes: [{ from: 1, to: 5, with: text }],
                  inside: own,
                })),
              };
        return (host.call({ ids, ...request }) as { parts: readonly WrittenPart[] }).parts;
      };
      const alone = texts.flatMap((text) => ask([text]));
      expect(alone.filter(({ same }) => same).length).toBeGreaterThan(2);
      expect(ask(texts)).toEqual(alone);
      const lines = alone.flatMap(({ same }, index) => (same ? [index] : []));
      expect(ask(lines.map((index) => texts[index] as string))).toEqual(
        lines.map((index) => alone[index] as WrittenPart)
      );
    }
  );

  test("gives the same block as the whole one, wherever the changes stand", () => {
    const random = generator(20270102);
    const pick: Pick = (items) =>
      items[Math.floor(random() * items.length)] as (typeof items)[number];
    let marks = 0;
    const mark = () => `m${++marks}`;
    const taken = { "edit blocks": 0, upload: 0 };
    for (let round = 0; round < 40; round++) {
      marks = 0;
      const on = stored(blockOf(pick, mark));
      const line = Math.floor(random() * (marks / 6)) * 6;
      const stretch = stretchOf(on, `m${line + 1}`, `m${line + 6}`);
      const { inner, start, written } = stretch;
      for (let turn = 0; turn < 3; turn++) {
        const edits = { from: start + inner.from + 1, to: start + inner.to - 1 };
        const uploads = { from: written.from + 1, to: written.to - 1 };
        for (const [op, within] of [
          ["edit blocks", edits],
          ["upload", uploads],
        ] as const) {
          const changes = changesIn(within, pick([1, 1, 2, 3]), pick, random);
          const cut = changeInside(op, on, stretch, changes);
          if (cut === undefined) continue;
          taken[op]++;
          const whole = changeWhole(op, on, changes);
          const about = `${op} ${JSON.stringify(changes)} in ${on.markdown}`;
          expect({ about, markdown: cut.markdown }).toEqual({
            about,
            markdown: whole?.markdown as string,
          });
          const same = whole !== undefined && sameTree(cut.block, whole.block);
          expect({ about, same }).toEqual({ about, same: true });
        }
      }
    }
    expect(taken["edit blocks"]).toBeGreaterThan(85);
    expect(taken.upload).toBeGreaterThan(35);
  });
});

describe("the ids of new blocks", () => {
  const typed = ':::callout{kind="note" title="T"}\nInside.\n\n- one\n:::\n\nAfter it.';

  const read = (given?: readonly string[]) =>
    documentFromJSON(
      editor.schema,
      (host.call({ op: "read", markdown: typed, ids: given }) as { doc: DocumentJSON }).doc
    );

  test("come from the request, for the blocks whose Markdown holds one", () => {
    const found: [string, unknown][] = [];
    read(["c-1", "c-2"]).descendants((node) => {
      if (node.isBlock) found.push([node.type.name, node.attrs.blockId]);
    });
    expect(found).toEqual([
      ["callout", "c-1"],
      ["paragraph", null],
      ["bullet_list", null],
      ["list_item", null],
      ["paragraph", null],
      ["paragraph", null],
    ]);
  });

  test("are not made up when the request brings too few", () => {
    expect(() => read()).toThrow("the request brings 0 block ids, and needs more");
  });
});

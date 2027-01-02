import { beforeAll, describe, expect, test } from "bun:test";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/prose/model";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import {
  type Change,
  EngineHost,
  type EngineRequest,
  type Inside,
  type Seat,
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
  (line) => `- [ ] ${line()}\n\n  - ${line()}\n\n- [x] ${line()}`,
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
    const inside: Inside = {
      starts: false,
      ends: false,
      nested: block.type.name !== "paragraph",
      seat: block.type.name === "table" ? "cell" : "line",
      markdown: "",
    };
    const [inner, written] = [between(flat), between(markdown)];
    found.push({ line: node, start: position + 1, inner, written, inside });
  });
  return found[0] as Stretch;
}

function seatOf(doc: ProseMirrorNode, position: number): Seat {
  const place = doc.resolve(position);
  if (place.parent.type.name.startsWith("table_")) return "cell";
  if (place.parent.type.name !== "list_item" || place.index() > 0) return "line";
  const { checked } = place.parent.attrs;
  return checked === null ? "item" : checked ? "done task" : "open task";
}

function wholeOf({ markdown, doc }: Stored, first: string): Stretch | undefined {
  let found: Stretch | undefined;
  doc.descendants((line, position) => {
    if (line.type.name !== "paragraph" || !line.textContent.startsWith(first)) return;
    const seat = seatOf(doc, position);
    const from = markdown.indexOf(first);
    const rest = /^.*/.exec(markdown.slice(from))?.[0] ?? "";
    const to = from + (seat === "cell" ? rest.search(/ \|/) : rest.length);
    found ??= {
      line,
      start: position + 1,
      inner: { from: 0, to: line.content.size },
      written: { from, to },
      inside: { starts: true, ends: true, nested: position > 0, seat, markdown: "" },
    };
  });
  return found;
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
  seat: "line",
  markdown: " one ",
  block: paragraphOf(" one "),
  ...given,
});

describe("a stretch of a paragraph", () => {
  test.each([
    ["edit blocks", { starts: false, ends: true }, " and [more", " the road and \\[more."],
    ["upload", { starts: false, ends: true }, " and **more**", " the road and **more**."],
    ["edit blocks", { starts: true, ends: false }, "two #", "two # road "],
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
    ["the border of a cell", " one | two ", { nested: true, seat: "cell" }],
    ["a list", "- one ", { nested: true, starts: true }],
    ["a lone code sign", " the `road ", {}],
    ["the end of a link", " the road](u) ", {}],
  ] as const)("is not taken by itself with %s", (_, markdown, given) => {
    const own = inside({ nested: false, ...given });
    expect(answer({ op: "upload", parts: [{ markdown, inside: own }] }).same).toBe(false);
  });

  test.each([
    [" \\! *c three ", false],
    [" \\! `c three ", false],
    [" a\\_b _c three ", false],
    [" a* three ", false],
    [" [three ", false],
    [" <b three ", false],
    [" __c__ three ", false],
    [" https://example.com/road._ three ", false],
    [" **c** three ", true],
    [" a\\_b three ", true],
    [" a \\* 2 (c) - three? ", true],
    [" [c](https://example.com) three ", true],
  ])("is not taken if the file escapes a sign that the upload left bare: %s", (markdown, same) => {
    const own = inside({ markdown: " three ", block: paragraphOf(" three ") });
    expect(answer({ op: "upload", parts: [{ markdown, inside: own }] }).same).toBe(same);
  });

  test.each([
    ["one two three `code` six", " \\! `c three ", "one two ! `c three `code\\` six"],
    ["one two three fo*ur* six", " \\! *c three ", "one two ! *c three fo*ur\\* six"],
    ["one two three `code` six", " `c three ", "one two `c three `code\\` six"],
  ])("reads otherwise in %s than by itself: %s", (text, by, markdown) => {
    const on = stored(text);
    const at = text.indexOf(" three ");
    const changes = [{ from: at, to: at + 7, with: by }];
    const own = stretchOf(on, "two", text.includes("fo*") ? "fo" : "`code`");
    expect(changeWhole("upload", on, changes)?.markdown).toBe(markdown);
    expect(changeInside("upload", on, own, changes)).toBeUndefined();
  });

  test("needs a block whose text the file writes with the same bytes", () => {
    const bare = "alpha <beta 1c d> end";
    const known = stored(bare);
    expect(known.markdown).toBe("alpha \\<beta 1c d> end");
    const both = ({ markdown, doc }: Stored) => {
      const from = markdown.indexOf("1c");
      const on = { markdown, doc };
      const changes = [{ from, to: from + 2, with: "c" }];
      const own = stretchOf(on, "beta", "d>");
      return [changeWhole("upload", on, changes), changeInside("upload", on, own, changes)];
    };
    const tags = (one: Written | undefined) => one?.block.childCount === 3;
    expect(both(known).map(tags)).toEqual([false, false]);
    expect(both({ ...known, markdown: bare }).map(tags)).toEqual([true, false]);
  });

  test.each([
    ["one ", "[ ] one ", false],
    ["one ", "<!-- c --> one ", false],
    ["one ", "1. one ", false],
    ["one ", "# one ", false],
    ["one ", " one ", false],
    ["one ", "**two** one ", false],
    ["one ", "road one ", true],
    ["**one** two ", "**one** road ", true],
    ["**one** two ", "**road** two ", false],
  ])(
    "is not taken at the start of a block whose first word is new and no letter begins it: %s, %s",
    (old, markdown, same) => {
      const { doc } = stored(`${old}z`);
      const line = doc.child(0);
      const block = line.cut(0, line.content.size - 1).toJSON() as DocumentJSON;
      for (const nested of [true, false]) {
        const own = inside({ starts: true, nested, markdown: old, block });
        expect(answer({ op: "upload", parts: [{ markdown, inside: own }] }).same).toBe(same);
      }
    }
  );

  test.each([
    ["(one) two", "line", true],
    ["**one** two", "item", true],
    ["2027 two", "item", true],
    ["\\- two", "line", true],
    ["- two", "line", false],
    ["1. two", "item", false],
    ["# two", "line", false],
    ["<!-- c --> two", "line", false],
    ["<!-- two", "item", false],
    ["[a]: two", "line", false],
    [" two", "item", false],
    ["", "item", false],
    [":::", "line", false],
    [":: two", "line", false],
  ] as const)(
    "is taken as a whole paragraph with another first word, unless that may end a block around it: %s, %s",
    (markdown, seat, same) => {
      const block = paragraphOf("one two");
      const own = inside({
        starts: true,
        ends: true,
        nested: true,
        seat,
        markdown: "one two",
        block,
      });
      expect(answer({ op: "upload", parts: [{ markdown, inside: own }] }).same).toBe(same);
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
    ["every rain", "  every rain", "line", false],
    ["every rain", "\u00a0 every rain", "cell", false],
    ["every rain", "every rain  ", "item", false],
    ["every rain", "every rain\n", "cell", false],
    ["&#x20; every rain", "  every rain", "line", true],
    ["every rain&#x20;", "every rain ", "item", true],
  ] as const)(
    "as a whole paragraph is taken only if its stored text %p holds the blanks at the ends of %p: in a %s, %p",
    (markdown, text, seat, same) => {
      const words = text.replace("\n", "");
      const content = [
        { type: "text", text: words },
        ...(words === text ? [] : [{ type: "hardbreak", attrs: { isInline: false } }]),
      ];
      const block = { type: "paragraph", content } as DocumentJSON;
      const own = inside({ starts: true, ends: true, nested: true, seat, markdown, block });
      const at = words.indexOf("rain") + 1;
      const changes = [{ from: at, to: at, with: "the " }];
      const next = markdown.replace("rain", "the rain");
      for (const got of [
        answer({ op: "upload", parts: [{ markdown: next, inside: own }] }),
        answer({ op: "edit blocks", blocks: [{ block, changes, inside: own }] }),
      ]) {
        expect(got.same).toBe(same);
        if (same) expect(got.markdown).toBe(next);
      }
    }
  );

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

  test.each([[" one** two "], [" one **two "], [" one_ two "], [" one.**two** "]])(
    "is not taken if it may end the run that it begins in: %s",
    (markdown) => {
      const content = [{ type: "text", text: " one ", marks: [{ type: "strong" }] }];
      const own = inside({ block: { type: "paragraph", content } as DocumentJSON });
      expect(answer({ op: "upload", parts: [{ markdown, inside: own }] }).same).toBe(false);
    }
  );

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
      const own = inside({ markdown, block });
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
    const own = inside({ starts: true, markdown: "one ", block: paragraphOf("one ") });
    expect(answer({ op: "upload", parts: [{ markdown: " one ", inside: own }] }).same).toBe(false);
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
    const own = inside({ ...open, seat: "cell", markdown: old, block: paragraphOf(old) });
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
      const texts = ["road ", "# road ", "a **gate** ", "```", "- road ", "", "[a]: b ", "<!-- "];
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
    for (let round = 0; round < 60; round++) {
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

describe("a whole paragraph", () => {
  const typed = ':::callout{kind="note" title="T"}\none road\n:::';

  test.each([
    ["- one road\n\n  - gate", "one river", true],
    ["- one road\n\n  - gate", "one river\\", true],
    ["- one road\n\n  - gate", "one river  ", true],
    ["- one road\n\n  - gate", "1. one", false],
    ["- one road\n\n  - gate", " one", false],
    ["- one road\n\n  - gate", "", false],
    ["- one road\n\n  gate", "one\n\n  river", false],
    ["- gate\n\n  one road", "one river\\", true],
    ["- gate\n\n  one road", "one river  ", true],
    ["- gate\n\n  one road", "", false],
    ["- gate\n\n  one road", "[x]: https://example.test", false],
    ["- [ ] one road\n- [x] gate", "one [x] river", true],
    ["- [ ] one road\n- [x] gate", "[x] river", true],
    ["- one road\n- [x] gate", "[x] river", false],
    ["- one road\n  - gate", "**river** one", true],
    ["- one road\n  - gate", "2. river", false],
    ["1. one road\n2. gate", "(1) river", true],
    ["> gate\n>\n> one road", "+1 river", true],
    [typed, "`river` one", true],
    [typed, "::river", false],
    ["- [x] one road\n\n  - gate", "one river\\", true],
    ["- [x] one road\n\n  - gate", "", false],
    ["> gate\n>\n> one road", "one river\\", true],
    ["> gate\n>\n> one road", "one\n> ***", false],
    ["> gate\n>\n> one road", "***", false],
    [typed, "one **river** `gate`", true],
    [typed, ":::", false],
    ["| a | b |\n| --- | --- |\n| one road | gate |", "one \\| river", true],
    ["| a | b |\n| --- | --- |\n| one road | gate |", "one | river", false],
    ["| a | b |\n| --- | --- |\n| one road | gate |", "", true],
  ])("is read and written by itself as in its block: %j to %j", (text, by, taken) => {
    const on = stored(text);
    const own = wholeOf(on, "one road") as Stretch;
    const changes = [{ ...own.written, with: by }];
    const cut = changeInside("upload", on, own, changes);
    expect(cut !== undefined).toBe(taken);
    if (cut === undefined) return;
    const whole = changeWhole("upload", on, changes);
    expect(cut.markdown).toBe(whole?.markdown as string);
    expect(whole !== undefined && sameTree(cut.block, whole.block)).toBe(true);
  });

  test.each([
    ["a blank before it", " one road"],
    ["a blank behind it", "one road "],
    ["another paragraph's text", "one gate"],
    ["the sign of its item", "- one road"],
    ["a mark", "**one road**"],
  ])("is not taken if its place holds %s", (_, markdown) => {
    const block = paragraphOf("one road");
    const changes = [{ from: 4, to: 4, with: " river" }];
    for (const seat of ["line", "item", "open task", "cell"] as const) {
      const own = inside({ starts: true, ends: true, seat, markdown, block });
      expect(answer({ op: "upload", parts: [{ markdown: "one river", inside: own }] }).same).toBe(
        false
      );
      expect(answer({ op: "edit blocks", blocks: [{ block, changes, inside: own }] }).same).toBe(
        false
      );
    }
  });

  test.each(["> gate\n>\n> one road", "- gate\n\n  one road", "- one road"])(
    "does not begin with the sign that opens a document: %j",
    (text) => {
      const on = stored(text);
      const own = wholeOf(on, "one road") as Stretch;
      const changes = [{ from: own.start, to: own.start + 3, with: "\uFEFFone" }];
      const cut = changeInside("edit blocks", on, own, changes);
      const whole = changeWhole("edit blocks", on, changes);
      expect(whole?.markdown).toContain("one road");
      if (cut !== undefined) expect(cut.markdown).toBe(whole?.markdown as string);
    }
  );

  test.each(["  ", "\t", " "])(
    "keeps blanks that an edit puts in front of it as its block does: %j",
    (blanks) => {
      const on = stored("- one road\n- a gate\n\n  1. river");
      const own = wholeOf(on, "a gate") as Stretch;
      const changes = [{ from: own.start, to: own.start, with: `${blanks}the` }];
      const whole = changeWhole("edit blocks", on, changes);
      const cut = changeInside("edit blocks", on, own, changes);
      expect(cut?.markdown ?? whole?.markdown).toBe(whole?.markdown as string);
      expect(cut === undefined || sameTree(cut.block, (whole as Written).block)).toBe(true);
    }
  );

  test("may call a footnote that is defined outside", () => {
    const block = paragraphOf("one road");
    const own = inside({ starts: true, ends: true, seat: "item", markdown: "one road", block });
    for (const footnotes of [["note"], []]) {
      const parts = [{ markdown: "one_a road[^note]", footnotes, inside: own }];
      const got = answer({ op: "upload", parts });
      const known = footnotes.length > 0;
      expect(got.markdown).toMatch(known ? / road\[\^note]$/ : / road\\?\[\^note]$/);
      expect(nodesOf(got.content).child(0).childCount).toBe(known ? 2 : 1);
    }
  });

  test("gives the same block as the whole one, wherever the changes stand", () => {
    const random = generator(20270103);
    const pick: Pick = (items) =>
      items[Math.floor(random() * items.length)] as (typeof items)[number];
    let marks = 0;
    const mark = () => `m${++marks}`;
    const taken: Record<string, number> = {};
    for (let round = 0; round < 90; round++) {
      marks = 0;
      const on = stored(blockOf(pick, mark));
      const own = wholeOf(on, `m${Math.floor(random() * (marks / 6)) * 6 + 1} `);
      if (own === undefined) continue;
      const { start, line, written } = own;
      for (const [op, within] of [
        ["edit blocks", { from: start, to: start + line.content.size }],
        ["upload", written],
      ] as const) {
        for (let turn = 0; turn < 3; turn++) {
          const changes = changesIn(within, pick([1, 1, 2, 3]), pick, random);
          const cut = changeInside(op, on, own, changes);
          if (cut === undefined) continue;
          const name = `${op}, ${own.inside.seat}`;
          taken[name] = (taken[name] ?? 0) + 1;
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
    expect(Object.keys(taken)).toHaveLength(10);
    expect(Math.min(...Object.values(taken))).toBeGreaterThan(4);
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

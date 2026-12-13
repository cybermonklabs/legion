import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createEngineHost } from "../src/engine-host.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

interface SlashTree {
  name: string;
  seed: string;
  input: unknown;
}

const treeSets = JSON.parse(
  readFileSync(new URL("./fixtures/html-unquoted-slash-trees.json", import.meta.url), "utf8")
) as { htmlNodeTrees: SlashTree[]; literalTextTrees: SlashTree[] };

const values = [
  ["<div class=a/b>", true],
  ["<DIV CLASS=A/B>", true],
  ["<a href=/docs/x>", false],
  ["<img src=img/a.png>", false],
  ["<link href=/css/a.css>", true],
  ["<iframe src=//x.test/e>", true],
  ["<kbd a=//b>", false],
] as const;
const slashFirst = [
  "<a href=/about>",
  "<img src=/logo.png>",
  "<kbd a=/b>",
  "<a href=/docs/x>",
  "<kbd a=//b>",
];
const quoted = ['<kbd a="b/c">', "<kbd a='b/c'>", '<a href="/docs/x">', "<kbd a='//b'>"];

function outline(node: ProseMirrorNode): string {
  if (node.isText)
    return (
      JSON.stringify(node.text) +
      (node.marks.length ? `<${node.marks.map((mark) => mark.type.name).join("+")}>` : "")
    );
  if (node.type.name === "html") return `html(${JSON.stringify(node.attrs.value)})`;
  const children: string[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return `${node.type.name}[${children.join(", ")}]`;
}
const text = JSON.stringify;
const html = (value: string) => `html(${JSON.stringify(value)})`;
const paragraph = (...children: string[]) => `paragraph[${children.join(", ")}]`;
const doc = (...children: string[]) => `doc[${children.join(", ")}]`;
const list = 'bullet_list[list_item[paragraph["item"]]]';
const after = paragraph(text("After"));
type Row = { name: string; source: string; want: string; block?: boolean };

function rows(soft: "space" | "line" | "inline"): Row[] {
  const result: Row[] = [];
  for (const [tag, basic] of values) {
    result.push(
      {
        name: `reader mid-line ${tag}`,
        source: `before ${tag} tail`,
        want: doc(paragraph(text("before "), html(tag), text(" tail"))),
      },
      {
        name: `reader guarded ${tag}`,
        source: `[]()${tag} tail`,
        want: doc(paragraph(html(tag), text(" tail"))),
      },
      {
        name: `reader raw-alone ${tag}`,
        source: `${tag}\n\nAfter`,
        want: doc(paragraph(html(tag)), after),
        block: basic,
      },
      {
        name: `reader raw-tail ${tag}`,
        source: `${tag} tail\n\nAfter`,
        want: basic
          ? doc(paragraph(html(`${tag} tail`)), after)
          : doc(paragraph(html(tag), text(" tail")), after),
        block: basic,
      }
    );
    for (const hard of [false, true]) {
      const prefix = hard
        ? [text("before"), "hardbreak[]"]
        : soft === "space"
          ? [text("before ")]
          : [text("before"), "hardbreak[]"];
      result.push({
        name: `reader later-${hard ? "hard" : "soft"} ${tag}`,
        source: `before${hard ? "\\\n" : "\n"}${tag} tail`,
        want: basic
          ? doc(paragraph(text(hard ? "before\\" : "before")), paragraph(html(`${tag} tail`)))
          : doc(paragraph(...prefix, html(tag), text(" tail"))),
        block: basic,
      });
    }
  }
  for (const suffix of ["\ntail", "\n- item"]) {
    result.push({
      name: `block-path later-slash absorbs ${JSON.stringify(suffix)}`,
      source: `<img src=img/a.png>${suffix}`,
      want: doc(paragraph(html(`<img src=img/a.png>${suffix}`))),
      block: true,
    });
    for (const tag of slashFirst) {
      result.push({
        name: `block-path slash-first paragraph ${tag} ${JSON.stringify(suffix)}`,
        source: `${tag}${suffix}`,
        want:
          suffix === "\ntail"
            ? doc(
                paragraph(
                  html(tag),
                  ...(soft === "space" ? [text(" tail")] : ["hardbreak[]", text("tail")])
                )
              )
            : doc(paragraph(html(tag)), list),
      });
    }
    for (const tag of ["<kbd a=/>", ...quoted]) {
      result.push({
        name: `control ${tag === "<kbd a=/>" ? "slash-only self-closing" : "quoted"} ${tag} ${JSON.stringify(suffix)}`,
        source: `${tag}${suffix}`,
        want: doc(paragraph(html(`${tag}${suffix}`))),
        block: true,
      });
    }
  }
  for (const tag of [...slashFirst.slice(0, 3), "<kbd a=/>", ...quoted]) {
    result.push({
      name: `control mid-line ${tag}`,
      source: `before ${tag} tail`,
      want: doc(paragraph(text("before "), html(tag), text(" tail"))),
    });
  }
  for (const invalid of ["<kbd a=>", '<kbd a=b"c>', "<kbd a=b`c>", "<kbd a==b>", "<1kbd a=b>"]) {
    result.push({
      name: `control invalid ${invalid}`,
      source: `before ${invalid} tail`,
      want: doc(paragraph(text(`before ${invalid} tail`))),
    });
  }
  return result;
}

for (const mode of ["default", "live", "readOnly"] as const) {
  describe(`unquoted slash ${mode}`, () => {
    const engine = createHeadlessProof({
      blockId: null,
      blockSchema: serverBlockSchema,
      typedBlocks: mode === "live" ? "live" : undefined,
      readOnly: mode === "readOnly",
    });
    for (const soft of ["space", "line", "inline"] as const) {
      for (const raw of ["refuse", "text"] as const) {
        for (const row of rows(soft)) {
          test(`${row.name} ${soft}/${raw}`, async () => {
            expect(outline((await engine).parseMarkdown(row.source, soft, raw))).toBe(row.want);
          });
        }
        test(`control unsupported typed block ${soft}/${raw}`, async () => {
          const proof = await engine;
          const source = ":::unsupported{}\nbody\n:::";
          if (mode === "default") expect(() => proof.parseMarkdown(source, soft, raw)).toThrow();
          else expect(proof.parseMarkdown(source, soft, raw).textContent).toContain("body");
        });
      }
    }
  });
}

const host = createEngineHost(serverBlockSchema);
const strict = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "strict",
  mintIds: false,
} as const;
for (const row of rows("space")) {
  test(`adapter strict ${row.name}`, async () => {
    await host.ready;
    const answer = host.call({ op: "read", markdown: row.source, policy: strict });
    if (row.block) expect(answer).toMatchObject({ refusal: { kind: "blockHtml" } });
    else {
      expect("doc" in answer).toBe(true);
      if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
      const proof = await createHeadlessProof({ blockId: null });
      expect(outline(proof.schema.nodeFromJSON(answer.doc))).toBe(row.want);
    }
  });
}

for (const [tag, basic] of values) {
  for (const literal of [false, true]) {
    for (const position of ["mid-line", "first-line"] as const) {
      test(`writer ${literal ? "literal" : "HTML"} ${position} ${tag}`, async () => {
        await host.ready;
        const proof = await createHeadlessProof({ blockId: null, blockSchema: serverBlockSchema });
        const { schema } = proof;
        const leaf = literal ? schema.text(tag) : schema.nodes.html.create({ value: tag });
        const member =
          position === "mid-line"
            ? (literal ? treeSets.literalTextTrees : treeSets.htmlNodeTrees).find(
                (tree) => tree.name === `${literal ? "literal text" : "html node"} mid-line ${tag}`
              )
            : undefined;
        let authored: ProseMirrorNode;
        if (position === "mid-line") {
          if (member === undefined)
            throw new Error(`no shared tree for ${tag}, literal=${literal}`);
          authored = schema.nodeFromJSON(member.input);
        } else {
          authored = schema.nodes.doc.create(
            null,
            schema.nodes.paragraph.create(null, [
              leaf,
              schema.nodes.hardbreak.create(),
              schema.text("tail"),
            ])
          );
        }
        const excluded = position === "first-line" && !literal && basic;
        let current = authored;
        let adapterCurrent = authored.toJSON();
        const writes: string[] = [];
        const adapterWrites: string[] = [];
        for (let turn = 1; turn <= 3; turn++) {
          const markdown = proof.serializeMarkdown(current);
          writes.push(markdown);
          if (member !== undefined && turn === 1) expect(markdown).toBe(member.seed);
          current = proof.parseMarkdown(markdown);
          console.log(
            JSON.stringify({
              surface: "headless",
              tag,
              literal,
              position,
              turn,
              markdown,
              reading: outline(current),
              excluded,
            })
          );
          if (!excluded) expect(outline(current)).toBe(outline(authored));
          const written = host.call({ op: "write", doc: adapterCurrent });
          if (!("markdown" in written)) throw new Error(JSON.stringify(written));
          adapterWrites.push(written.markdown);
          const back = host.call({ op: "read", markdown: written.markdown, policy: strict });
          console.log(
            JSON.stringify({
              surface: "adapter",
              tag,
              literal,
              position,
              turn,
              markdown: written.markdown,
              reading: back,
              excluded,
            })
          );
          if (excluded) {
            expect(back).toMatchObject({ refusal: { kind: "blockHtml" } });
          } else {
            if (!("doc" in back)) throw new Error(JSON.stringify(back));
            expect(outline(schema.nodeFromJSON(back.doc))).toBe(outline(authored));
            adapterCurrent = back.doc;
          }
        }
        expect(writes[1]).toBe(writes[0]);
        expect(writes[2]).toBe(writes[1]);
        expect(adapterWrites).toEqual(writes);
      });
    }
  }
}

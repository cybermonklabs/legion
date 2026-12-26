import { expect, test } from "bun:test";
import { DOMParser, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { SerializerState } from "@milkdown/kit/transformer";
import { defaultHandlers, type Handle } from "mdast-util-to-markdown";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import { createHeadlessProof } from "../src/lib-headless.js";
import { applySerializerRemarkPlugins } from "../src/remark-plugins.js";
import { withDomWindow } from "./dom-window";
import { withHTMLElementGlobal } from "./paste";

type MarkdownNode = {
  type: string;
  children?: MarkdownNode[];
  value?: string;
  url?: string;
  alt?: string;
  title?: string;
  depth?: number;
  ordered?: boolean;
  spread?: boolean;
};

type Shape = "paragraph" | "heading" | "quote" | "list" | "table";

function around(shape: Shape, node: MarkdownNode): MarkdownNode {
  const paragraph = { type: "paragraph", children: [node] };
  let block: MarkdownNode = paragraph;
  if (shape === "heading") block = { type: "heading", depth: 3, children: [node] };
  if (shape === "quote") block = { type: "blockquote", children: [paragraph] };
  if (shape === "list") {
    block = {
      type: "list",
      ordered: false,
      spread: false,
      children: [{ type: "listItem", spread: false, children: [paragraph] }],
    };
  }
  if (shape === "table") {
    block = {
      type: "table",
      children: [
        {
          type: "tableRow",
          children: [
            { type: "tableCell", children: [node] },
            { type: "tableCell", children: [{ type: "text", value: "after" }] },
          ],
        },
        {
          type: "tableRow",
          children: [
            { type: "tableCell", children: [{ type: "text", value: "body" }] },
            { type: "tableCell", children: [{ type: "text", value: "end" }] },
          ],
        },
      ],
    };
  }
  return { type: "root", children: [block] };
}

function titledLink(title: string): MarkdownNode {
  return {
    type: "link",
    url: "https://u.com/p(a)?x=1&y=2",
    title,
    children: [
      { type: "image", url: "i file.png", alt: 'a [badge] & "q"', title: 'image "title"' },
    ],
  };
}

const TITLE_FRAGMENTS = [
  "",
  "plain",
  " ",
  "\t",
  '"',
  "'",
  "\\",
  "\\\\",
  "\\&",
  "&#10;",
  "&#13;",
  "&amp;",
  "&name",
  "# heading",
  "1. item",
  ":::note",
  ":note",
  "a:note",
  "[x](y)",
  "![x]",
  "<tag>",
  "|:-|",
  "*_`~",
  "!?$%()+,-./;<=>@[]^{}",
  "© 雪 😀",
] as const;
const LINE_ENDINGS = ["\n", "\r", "\r\n", "\n\n"] as const;
const TITLES = [
  ...LINE_ENDINGS,
  ...TITLE_FRAGMENTS.flatMap((fragment) => [`${fragment}\n`, `\r${fragment}`]),
  ...Array.from({ length: 128 }, (_, index) => {
    const left = TITLE_FRAGMENTS[index % TITLE_FRAGMENTS.length];
    const middle = TITLE_FRAGMENTS[(index * 7 + 3) % TITLE_FRAGMENTS.length];
    const right = TITLE_FRAGMENTS[(index * 11 + 5) % TITLE_FRAGMENTS.length];
    return `${left}${LINE_ENDINGS[index % 4]}${middle}${LINE_ENDINGS[(index + 1) % 4]}${right}`;
  }),
];

for (const quote of ['"', "'"] as const) {
  for (const shape of ["paragraph", "heading", "quote", "list", "table"] as const) {
    test(`multiline image link titles match upstream escaping in a ${shape} with ${quote} delimiters`, async () => {
      const { parseMarkdown } = await createHeadlessProof();
      const writer = applySerializerRemarkPlugins(unified()).use(remarkStringify, { quote });
      for (const title of TITLES) {
        const actual = writer.stringify(
          around(shape, { type: "linkedImageLink", children: [titledLink(title)] }) as never
        );
        const protectedTitle = title.replaceAll("\n", "&\uE00010;").replaceAll("\r", "&\uE00013;");
        const expected = writer
          .stringify(around(shape, titledLink(protectedTitle)) as never)
          .replaceAll("&\uE00010;", "&#10;")
          .replaceAll("&\uE00013;", "&#13;");
        expect(actual, JSON.stringify(title)).toBe(expected);
        const images: ProseMirrorNode[] = [];
        parseMarkdown(actual).descendants((node) => {
          if (node.type.name === "image") images.push(node);
        });
        expect(
          images.map((image) => ({ ...image.attrs })),
          JSON.stringify(title)
        ).toEqual([
          {
            src: "i file.png",
            alt: 'a [badge] & "q"',
            title: 'image "title"',
            link: "https://u.com/p(a)?x=1&y=2",
            linkTitle: title,
          },
        ]);
      }
    });
  }
}

test("long CR/LF image link titles serialize with bounded escape context and round-trip", async () => {
  const { schema, parseMarkdown, serializeMarkdown } = await createHeadlessProof();
  let scanned = 0;
  let longestBefore = 0;
  const countTitleWork: Handle = (node, parent, state, info) => {
    const safe = state.safe;
    state.safe = (input, config) => {
      if (
        state.stack.includes("link") &&
        /^title(?:Quote|Apostrophe)$/.test(state.stack.at(-1) ?? "")
      ) {
        scanned += (input?.length ?? 0) + config.before.length + config.after.length;
        longestBefore = Math.max(longestBefore, config.before.length);
      }
      return safe.call(state, input, config);
    };
    try {
      return defaultHandlers.root(node, parent, state, info);
    } finally {
      state.safe = safe;
    }
  };
  const processor = applySerializerRemarkPlugins(unified()).use(remarkStringify, {
    handlers: { root: countTitleWork },
  });
  const write = SerializerState.create(schema as never, processor as never) as (
    doc: ProseMirrorNode
  ) => string;
  for (const repeats of [128, 2048]) {
    const title = 'Build "unit" green\r\n'.repeat(repeats);
    const encoded = 'Build \\"unit\\" green&#13;&#10;'.repeat(repeats);
    const image = schema.nodes.image.create({
      src: "i.png",
      alt: "x",
      title: "image",
      link: "https://u.com",
      linkTitle: title,
    });
    for (const heading of [false, true]) {
      const block = heading
        ? schema.nodes.heading.create({ level: 3 }, image)
        : schema.nodes.paragraph.create(null, image);
      const doc = schema.nodes.doc.create(null, block);
      const expected = `${heading ? "### " : ""}[![x](i.png "image")](https://u.com "${encoded}")\n`;
      scanned = 0;
      longestBefore = 0;
      expect(write(doc)).toBe(expected);
      expect(serializeMarkdown(doc)).toBe(expected);
      expect(longestBefore).toBeLessThanOrEqual(128);
      expect(scanned).toBeLessThanOrEqual(title.length * 4 + 128);
      const restored = parseMarkdown(expected).firstChild?.firstChild;
      expect(restored?.type.name).toBe("image");
      expect(restored?.attrs).toEqual(image.attrs);
    }
  }
});

test("image link titles preserve literal references and backslashes at line boundaries", async () => {
  const { schema, parseMarkdown, serializeMarkdown } = await createHeadlessProof();
  for (const [title, written] of [
    ["\n\r\n", "&#10;&#13;&#10;"],
    ['a "q"\\\n&#10;b', 'a \\"q\\"\\\\&#10;\\&#10;b'],
    ["\\\n\\\r\\", "\\\\&#10;\\\\&#13;\\\\"],
    ["\n# x\r1. x\n:note\r", "&#10;# x&#13;1. x&#10;\\:note&#13;"],
  ] as const) {
    const image = schema.nodes.image.create({
      src: "i.png",
      alt: "x",
      title: "image",
      link: "https://u.com",
      linkTitle: title,
    });
    const doc = schema.nodes.doc.create(null, schema.nodes.paragraph.create(null, image));
    const markdown = `[![x](i.png "image")](https://u.com "${written}")\n`;
    expect(serializeMarkdown(doc), JSON.stringify(title)).toBe(markdown);
    expect(parseMarkdown(markdown).firstChild?.firstChild?.attrs).toEqual(image.attrs);
  }
});

test("parsed images keep string link defaults through a schema JSON round-trip", async () => {
  const { schema, parseMarkdown, serializeMarkdown } = await createHeadlessProof();
  for (const [markdown, link, linkTitle, written] of [
    ['![x](i.png "t")\n', "", "", '![x](i.png "t")\n'],
    [
      '[![x](i.png "t")](https://u.com)\n',
      "https://u.com",
      "",
      '[![x](i.png "t")](https://u.com)\n',
    ],
    [
      '[![x](i.png "t")](https://u.com "lt")\n',
      "https://u.com",
      "lt",
      '[![x](i.png "t")](https://u.com "lt")\n',
    ],
    [
      '[![x](i.png "t")][badge]\n\n[badge]: https://u.com\n',
      "https://u.com",
      "",
      '[![x](i.png "t")](https://u.com)\n',
    ],
  ] as const) {
    const doc = parseMarkdown(markdown);
    expect(doc.firstChild?.firstChild?.attrs).toEqual({
      src: "i.png",
      alt: "x",
      title: "t",
      link,
      linkTitle,
    });
    const restored = schema.nodeFromJSON(doc.toJSON());
    expect(restored.eq(doc)).toBe(true);
    expect(serializeMarkdown(restored)).toBe(written);
  }
  for (const invalid of [{ link: 42 }, { linkTitle: null }]) {
    expect(() =>
      schema.nodeFromJSON({
        type: "image",
        attrs: { src: "i.png", alt: "x", title: "t", ...invalid },
      })
    ).toThrow();
  }
});

test("HTML image link defaults also survive a schema JSON round-trip", async () => {
  const { schema } = await createHeadlessProof();
  await withDomWindow((window) => {
    for (const [html, link, linkTitle] of [
      ['<img src="i.png" alt="x" title="t">', "", ""],
      ['<a href="https://u.com"><img src="i.png" alt="x" title="t"></a>', "https://u.com", ""],
      [
        '<a href="https://u.com" title="lt"><img src="i.png" alt="x" title="t"></a>',
        "https://u.com",
        "lt",
      ],
      ['<img src="i.png" alt="x" title="t" data-link="https://u.com">', "https://u.com", ""],
    ] as const) {
      const container = window.document.createElement("div");
      container.innerHTML = html;
      const doc = withHTMLElementGlobal(() =>
        DOMParser.fromSchema(schema).parse(container as unknown as HTMLElement)
      );
      expect(doc.firstChild?.firstChild?.attrs).toEqual({
        src: "i.png",
        alt: "x",
        title: "t",
        link,
        linkTitle,
      });
      expect(schema.nodeFromJSON(doc.toJSON()).eq(doc)).toBe(true);
    }
  });
});

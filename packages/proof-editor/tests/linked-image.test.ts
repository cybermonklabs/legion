import { expect, test } from "bun:test";
import { DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { Window as HappyWindow } from "happy-dom";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { prosemirrorToYXmlFragment, yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import { createAskMark } from "../src/dispatch-marks.js";
import type { DocumentJSON } from "../src/document-json";
import { withoutLeafMarks } from "../src/editor/schema/leaf-marks";
import { createHeadlessProof } from "../src/lib-headless.js";
import {
  blockOf,
  caretAtEndOf,
  cellIds,
  expectEachIdOnce,
  idOf,
  selectBlock,
} from "./block-id-paste-fixture";
import { imageLinksCreatedSchema, serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { typeText, withMarksEditor } from "./marks-editor";
import {
  cellHolding,
  copySelection,
  cutSelection,
  pasteEvent,
  pasteHtml,
  pastePlainText,
  placeCaret,
  selectCells,
  withHTMLElementGlobal,
} from "./paste";

const LINKED = "[![x](i.png)](https://u.com)\n";
const LINKED_WITH_TITLES = '[![x](i.png "t")](https://u.com "lt")\n';

interface ImageReading {
  readonly attrs: Record<string, unknown>;
  readonly marks: readonly string[];
}

function images(doc: ProseMirrorNode): ImageReading[] {
  const found: ImageReading[] = [];
  doc.descendants((node) => {
    if (node.type.name === "image") {
      found.push({ attrs: { ...node.attrs }, marks: node.marks.map((mark) => mark.type.name) });
    }
    return true;
  });
  return found;
}

function linkOf(image: ImageReading): string | null {
  const { link } = image.attrs;
  return typeof link === "string" && link !== "" ? link : null;
}

function inlineReading(doc: ProseMirrorNode): string[] {
  const reading: string[] = [];
  doc.descendants((node) => {
    if (!node.isInline) return true;
    const marks = node.marks.map((mark) =>
      mark.type.name === "link" ? `link(${String(mark.attrs.href)})` : mark.type.name
    );
    const shown = node.isText ? node.text : String(node.attrs.src);
    reading.push(`${node.type.name}:${shown}${marks.length > 0 ? ` [${marks.join(", ")}]` : ""}`);
    return false;
  });
  return reading;
}

function copiedDocument(view: EditorView): { html: string; text: string } {
  const slice = view.state.doc.slice(0, view.state.doc.content.size);
  const wrap = document.createElement("div");
  wrap.appendChild(
    DOMSerializer.fromSchema(view.state.schema).serializeFragment(slice.content, { document })
  );
  wrap.firstElementChild?.setAttribute("data-pm-slice", "0 0 []");
  const text = view.someProp("clipboardTextSerializer", (serialize) => serialize(slice, view));
  return { html: wrap.innerHTML, text: text ?? "" };
}

test("a linked image survives the Y.Doc", async () => {
  const { schema, parseMarkdown, serializeMarkdown } = await createHeadlessProof();
  for (const [markdown, parsed, copied] of [
    [
      LINKED,
      { src: "i.png", alt: "x", title: null, link: "https://u.com", linkTitle: null },
      { src: "i.png", alt: "x", title: "", link: "https://u.com", linkTitle: null },
    ],
    [
      LINKED_WITH_TITLES,
      { src: "i.png", alt: "x", title: "t", link: "https://u.com", linkTitle: "lt" },
      { src: "i.png", alt: "x", title: "t", link: "https://u.com", linkTitle: "lt" },
    ],
  ] as const) {
    const doc = parseMarkdown(markdown);
    expect(images(doc), markdown).toEqual([{ attrs: parsed, marks: [] }]);

    const ydoc = new Y.Doc();
    const fragment = ydoc.getXmlFragment("prosemirror");
    prosemirrorToYXmlFragment(doc, fragment);
    const copy = yXmlFragmentToProseMirrorRootNode(fragment, schema);

    expect(images(copy), markdown).toEqual([{ attrs: copied, marks: [] }]);
    expect(serializeMarkdown(copy)).toBe(markdown);
  }
});

test("only a link around one whole image is read as a linked image", async () => {
  const { parseMarkdown, serializeMarkdown } = await createHeadlessProof();
  for (const [shape, markdown, written] of [
    ["a link around one whole image", LINKED, LINKED],
    ["the same with both titles", LINKED_WITH_TITLES, LINKED_WITH_TITLES],
    ["a mark around that link", "**[![x](i.png)](https://u.com)**\n", LINKED],
  ] as const) {
    const doc = parseMarkdown(markdown);
    expect(images(doc).map(linkOf), shape).toEqual(["https://u.com"]);
    expect(
      images(doc).map(({ marks }) => marks),
      shape
    ).toEqual([[]]);
    expect(serializeMarkdown(doc), shape).toBe(written);
  }
  for (const [shape, markdown, base] of [
    [
      "a link around text and an image",
      "[a ![x](i.png) b](https://u.com)\n",
      "[a](https://u.com) ![x](i.png) [b](https://u.com)\n",
    ],
    [
      "a label with whitespace around the image",
      "[ ![x](i.png) ](https://u.com)\n",
      "[](https://u.com) ![x](i.png)[](https://u.com)&#x20;\n",
    ],
    ["a marked image inside the link", "[**![x](i.png)**](https://u.com)\n", "![x](i.png)\n"],
    ["an empty destination", "[![x](i.png)]()\n", "![x](i.png)\n"],
    ["a destination with a control character", "[![x](i.png)](<a\u0001b>)\n", "![x](i.png)\n"],
    [
      "a linked image inside another image's description",
      "![[![x](i.png)](https://u.com)](o.png)\n",
      "![x](o.png)\n",
    ],
    [
      "a label holding an image and another link",
      "[![x](i.png)<https://u.test>](https://u.com)\n",
      "![x](i.png)<https://u.test>\n",
    ],
  ] as const) {
    const doc = parseMarkdown(markdown);
    expect(images(doc).map(linkOf), shape).toEqual([null]);
    expect(
      images(doc).map(({ marks }) => marks),
      shape
    ).toEqual([[]]);
    expect(serializeMarkdown(doc), shape).toBe(base);
  }
});

test("the live editor's parsers read a link around a whole image as the headless engine does", async () => {
  const rows = [
    ["**[![x](i.png)](https://u.com)**", "https://u.com"],
    ["[![x](i.png)](a&#9;b)", "a\tb"],
    ["[![x](i.png)<https://u.test>](https://u.com)", null],
    ["[a ![x](i.png) b](https://u.com)", null],
  ] as const;
  for (const [markdown, link] of rows) {
    await withMarksEditor("", ({ handle, view }) => {
      handle.setMarkdown(markdown);
      expect(images(view.state.doc).map(linkOf), `setMarkdown ${markdown}`).toEqual([link]);
    });
    await withMarksEditor("", ({ view }) => {
      withHTMLElementGlobal(() => pastePlainText(view, markdown));
      expect(images(view.state.doc).map(linkOf), `paste ${markdown}`).toEqual([link]);
      expect(
        images(view.state.doc).map(({ marks }) => marks),
        `paste ${markdown}`
      ).toEqual([[]]);
    });
  }
});

test("a text/plain paste of a linked image gives one image that keeps its link and no link mark", async () => {
  for (const [markdown, attrs, written] of [
    [
      LINKED_WITH_TITLES,
      { src: "i.png", alt: "x", title: "t", link: "https://u.com", linkTitle: "lt" },
      LINKED_WITH_TITLES,
    ],
    [
      LINKED,
      { src: "i.png", alt: "x", title: "x", link: "https://u.com", linkTitle: null },
      '[![x](i.png "x")](https://u.com)\n',
    ],
  ] as const) {
    await withMarksEditor("", ({ handle, view }) => {
      withHTMLElementGlobal(() => pastePlainText(view, markdown));
      expect(images(view.state.doc), markdown).toEqual([{ attrs, marks: [] }]);
      expect(withoutLeafMarks(view.state.doc)).toBe(view.state.doc);
      expect(handle.getMarkdown()).toBe(written);
    });
  }
});

test("an HTML copy and paste of the editor's own linked image keeps its link and no link mark", async () => {
  for (const link of ["https://u.com", "dispatch://KEY-1", "javascript:alert(1)"]) {
    let copied = { html: "", text: "" };
    let source = "";
    await withMarksEditor(`[![x](i.png "t")](${link} "lt")`, ({ handle, view }) => {
      copied = copiedDocument(view);
      source = handle.getMarkdown();
    });
    await withMarksEditor("", ({ handle, view }) => {
      withHTMLElementGlobal(() => pasteHtml(view, copied.html, copied.text));
      expect(images(view.state.doc), copied.html).toEqual([
        { attrs: { src: "i.png", alt: "x", title: "t", link, linkTitle: "lt" }, marks: [] },
      ]);
      expect(withoutLeafMarks(view.state.doc)).toBe(view.state.doc);
      expect(handle.getMarkdown()).toBe(source);
    });
  }
});

test("a cut and pasted block that holds a linked image keeps its id, its link and its comment, and a copy of it keeps the link alone and gets a new id", async () => {
  await withMarksEditor(
    `${LINKED_WITH_TITLES.trim()}Beta\n\nEnd.\n`,
    ({ view }) => {
      const [unmarked] = images(view.state.doc);
      const { node, pos } = blockOf(view.state.doc, "Beta");
      comment(view, "Beta", "alice", "", { from: pos + 1, to: pos + node.nodeSize - 1 });
      const linked = images(view.state.doc);
      expect(linked).toEqual([{ ...unmarked, marks: ["proofComment"] }]);
      const id = idOf(view.state.doc, "Beta");
      selectBlock(view, "Beta");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      withHTMLElementGlobal(() => pasteEvent(view, cut));
      expect(idOf(view.state.doc, "Beta")).toBe(id);
      expect(images(view.state.doc)).toEqual(linked);

      selectBlock(view, "Beta");
      const copied = copySelection(view);
      caretAtEndOf(view, "End.");
      withHTMLElementGlobal(() => pasteEvent(view, copied));
      expect(idOf(view.state.doc, "Beta", 1)).toBe(id);
      expectEachIdOnce(view.state.doc);
      expect(images(view.state.doc)).toEqual([unmarked, ...linked]);
    },
    { blockSchema: imageLinksCreatedSchema }
  );
});

test("a cut table row whose cell holds a linked image, pasted into another row, keeps the paragraph's id and the image's link", async () => {
  const row = `| ${LINKED_WITH_TITLES.trim()}A1 | A2 |`;
  await withMarksEditor(
    `| H1 | H2 |\n| --- | --- |\n${row}\n| B1 | B2 |\n`,
    ({ view }) => {
      const linked = images(view.state.doc);
      const { paragraph } = cellIds(view, "A1");
      selectCells(view, cellHolding(view.state.doc, "A1"), cellHolding(view.state.doc, "A2"));
      const cut = cutSelection(view);
      selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
      withHTMLElementGlobal(() => pasteEvent(view, cut));
      expect(cellIds(view, "A1").paragraph).toBe(paragraph);
      expect(images(view.state.doc)).toEqual(linked);
      expectEachIdOnce(view.state.doc);
    },
    { blockSchema: imageLinksCreatedSchema }
  );
});

const PASTED_ANCHOR = '<a href="https://u.com" title="lt"><img src="i.png" alt="x" title="t"></a>';

for (const { creates, blockSchema } of [
  { blockSchema: serverBlockSchema, creates: false },
  { blockSchema: imageLinksCreatedSchema, creates: true },
]) {
  const stored = creates ? "keeps the link" : "stores the picture without its link";
  for (const [name, paste] of [
    ["text", (view: EditorView) => pastePlainText(view, LINKED_WITH_TITLES)],
    ["HTML", (view: EditorView) => pasteHtml(view, PASTED_ANCHOR)],
    [
      "HTML of the editor's own",
      (view: EditorView) =>
        pasteHtml(
          view,
          '<p data-pm-slice="1 1 []"><img src="i.png" alt="x" title="t" data-link="javascript:alert(1)" data-link-title="lt"></p>'
        ),
    ],
  ] as const) {
    test(`a paste of ${name} with a linked image ${stored} where the manifest ${creates ? "creates" : "does not create"} it`, async () => {
      await withMarksEditor(
        "",
        ({ view }) => {
          withHTMLElementGlobal(() => paste(view));
          const pasted = images(view.state.doc);
          expect(pasted).toHaveLength(1);
          expect(pasted[0].attrs).toMatchObject({ alt: "x", src: "i.png", title: "t" });
          expect([linkOf(pasted[0]) !== null, pasted[0].attrs.linkTitle]).toEqual([
            creates,
            creates ? "lt" : null,
          ]);
        },
        { blockSchema }
      );
    });
  }
}

test("a paste into a table cell stores a linked image without its link where the manifest does not create it", async () => {
  for (const [blockSchema, link] of [
    [serverBlockSchema, null],
    [imageLinksCreatedSchema, "https://u.com"],
  ] as const) {
    await withMarksEditor(
      "| head |\n| --- |\n| body |\n",
      ({ view }) => {
        placeCaret(view, cellHolding(view.state.doc, "body") + 2);
        withHTMLElementGlobal(() =>
          pasteHtml(view, `<table><tr><td>${PASTED_ANCHOR}</td></tr></table>`)
        );
        expect(images(view.state.doc).map(linkOf)).toEqual([link]);
      },
      { blockSchema }
    );
  }
});

test("a stored text that the page loads keeps an image's link that the manifest does not create yet, and so does the text it saves", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(LINKED_WITH_TITLES);
      expect(images(view.state.doc).map(linkOf)).toEqual(["https://u.com"]);
      expect(handle.getMarkdown()).toBe(LINKED_WITH_TITLES);
    },
    { blockSchema: serverBlockSchema }
  );
});

test("typing beside an image whose link the document holds keeps the link that the manifest does not create yet", async () => {
  await withMarksEditor(
    `Before ${LINKED_WITH_TITLES}`,
    ({ handle, view }) => {
      placeCaret(view, 1);
      typeText(view, "Typed. ");
      withHTMLElementGlobal(() => pastePlainText(view, "Pasted. "));
      expect(view.state.doc.textContent).toStartWith("Typed. Pasted.");
      expect(handle.getMarkdown()).toEndWith(`Before ${LINKED_WITH_TITLES}`);
    },
    { blockSchema: serverBlockSchema }
  );
});

test("an HTML paste of a rendered README's linked image keeps the anchor's link and no link mark", async () => {
  for (const [html, attrs, written] of [
    [
      '<a href="https://u.com" title="lt"><img src="i.png" alt="x" title="t"></a>',
      { src: "i.png", alt: "x", title: "t", link: "https://u.com", linkTitle: "lt" },
      LINKED_WITH_TITLES,
    ],
    [
      '<a href="https://u.com"><img src="i.png" alt="x"></a>',
      { src: "i.png", alt: "x", title: "x", link: "https://u.com", linkTitle: null },
      '[![x](i.png "x")](https://u.com)\n',
    ],
  ] as const) {
    await withMarksEditor("", ({ handle, view }) => {
      withHTMLElementGlobal(() => pasteHtml(view, html));
      expect(images(view.state.doc), html).toEqual([{ attrs, marks: [] }]);
      expect(withoutLeafMarks(view.state.doc)).toBe(view.state.doc);
      expect(handle.getMarkdown()).toBe(written);
    });
  }
});

test("an HTML paste of a picture whose link has no address that can be stored keeps neither link nor title", async () => {
  for (const html of [
    '<a href="" title="lt"><img src="i.png" alt="x"></a>',
    '<img src="i.png" alt="x" data-link="" data-link-title="lt">',
    '<a href="https://u.com/a\u0001b" title="lt"><img src="i.png" alt="x"></a>',
    '<img src="i.png" alt="x" data-link="javascript:a\u0001b" data-link-title="lt">',
  ]) {
    await withMarksEditor("", ({ handle, view }) => {
      withHTMLElementGlobal(() => pasteHtml(view, html));
      expect(images(view.state.doc), html).toEqual([
        { attrs: { src: "i.png", alt: "x", title: "x", link: null, linkTitle: null }, marks: [] },
      ]);
      expect(handle.getMarkdown(), html).toBe('![x](i.png "x")\n');
    });
  }
});

const SHOT = "dispatch://CORE-1/artifact/shot-png@v1";
const SHOT_IMG =
  '<img alt="shot" src="https://dispatch.example/api/v1/issues/CORE-1/artifacts/shot">';
const drawnShot = (address: string) =>
  `<span data-dispatch-picture="${address}" data-picture-title="t">${SHOT_IMG}</span>`;
const BADGE_IMG = '<img alt="badge" src="https://p.example/b.png" title="t"';

async function pasteIntoDispatch(html: string): Promise<ImageReading[]> {
  let pasted: ImageReading[] = [];
  await withMarksEditor(
    "",
    ({ view }) => {
      (window as unknown as HappyWindow).happyDOM.setURL("https://dispatch.example/issues/CORE-1");
      withHTMLElementGlobal(() => pasteHtml(view, html));
      pasted = images(view.state.doc);
    },
    {
      nativeLinkPath: (reference) =>
        reference === "dispatch://CORE-2" ? "/issues/CORE-2" : undefined,
    }
  );
  return pasted;
}

test.each([
  {
    attrs: { src: "https://p.example/b.png", alt: "badge", link: "https://u.com", linkTitle: "lt" },
    html: `<a href="https://u.com" title="lt">${BADGE_IMG} data-link="https://u.com" data-link-title="lt"></a>`,
    name: "a linked picture from another website",
  },
  {
    attrs: { src: "https://p.example/b.png", alt: "badge", link: "dispatch://CORE-2" },
    html: `<a href="https://dispatch.example/issues/CORE-2" data-dispatch-href="dispatch://CORE-2">${BADGE_IMG} data-link="dispatch://CORE-2"></a>`,
    name: "a picture from another website linked to an issue",
  },
  {
    attrs: { src: SHOT, alt: "shot", link: "https://u.com", linkTitle: "lt" },
    html: `<a href="https://u.com" title="lt">${drawnShot(SHOT)}</a>`,
    name: "a linked Dispatch picture",
  },
  {
    attrs: { src: SHOT, alt: "shot", link: "dispatch://CORE-2" },
    html: `<a href="https://dispatch.example/issues/CORE-2" data-dispatch-href="dispatch://CORE-2">${drawnShot(SHOT)}</a>`,
    name: "a Dispatch picture linked to an issue",
  },
  {
    attrs: { src: SHOT, alt: "shot" },
    html: `<a data-dispatch-picture="${SHOT}" data-picture-title="t" href="https://dispatch.example/shot">${SHOT_IMG}</a>`,
    name: "a Dispatch picture with no link",
  },
  {
    attrs: { src: SHOT, alt: "shot", link: "https://u.com", linkTitle: "lt" },
    html: `<p><a href="https://u.com" title="lt">${drawnShot(SHOT)}</a> and <a href="https://dispatch.example/issues/CORE-2" data-dispatch-ref="dispatch://CORE-2">CORE-2</a></p>`,
    name: "a linked Dispatch picture beside a reference",
  },
])(
  "an HTML paste of $name, as a comment draws it, keeps its address, its title and its link",
  async ({ attrs, html }) => {
    expect(await pasteIntoDispatch(html)).toEqual([
      { attrs: { link: null, linkTitle: null, title: "t", ...attrs }, marks: [] },
    ]);
  }
);

test.each([
  {
    html: `<a href="https://good.example" title="lt">${BADGE_IMG} data-link="https://evil.example" data-link-title="et"></a>`,
    link: "https://good.example",
    linkTitle: "lt",
    name: "an address on the picture inside another link",
  },
  {
    html: `<a href="https://good.example">${BADGE_IMG} data-link="javascript:alert(1)"></a>`,
    link: "https://good.example",
    name: "an address that cannot be followed inside another link",
  },
  {
    html: `<a href="https://good.example">see ${BADGE_IMG} data-link="https://evil.example"></a>`,
    name: "an address on a picture beside text in another link",
  },
  { html: `${BADGE_IMG} data-link="https://evil.example">`, name: "an address on a bare picture" },
  { html: `${BADGE_IMG} data-link="dispatch://CORE-2">`, name: "a reference on a bare picture" },
  {
    html: `<a href="https://good.example" data-dispatch-href="dispatch://CORE-2">${BADGE_IMG}></a>`,
    link: "https://good.example",
    name: "a reference that the link's address does not open",
  },
])("an HTML paste takes no link from $name", async ({ html, link = null, linkTitle = null }) => {
  expect(await pasteIntoDispatch(html)).toEqual([
    {
      attrs: { src: "https://p.example/b.png", alt: "badge", title: "t", link, linkTitle },
      marks: [],
    },
  ]);
});

test("an HTML paste takes no address but a dispatch:// one from an element drawn around a picture", async () => {
  const src = "https://dispatch.example/api/v1/issues/CORE-1/artifacts/shot";
  const shot = { src, alt: "shot", title: "shot", link: null, linkTitle: null };
  for (const address of ["javascript:alert(1)", "https://p.example/other.png", ""]) {
    await withMarksEditor("", ({ view }) => {
      withHTMLElementGlobal(() =>
        pasteHtml(
          view,
          `<p>${drawnShot(address)}</p><p><a data-dispatch-picture="${address}" href="https://u.com">${SHOT_IMG}</a></p>`
        )
      );
      expect(images(view.state.doc), address).toEqual([
        { attrs: shot, marks: [] },
        { attrs: { ...shot, link: "https://u.com" }, marks: [] },
      ]);
    });
  }
});

test("an HTML paste of an anchor holding an image and text keeps a link mark on the text alone", async () => {
  await withMarksEditor("", ({ view }) => {
    withHTMLElementGlobal(() =>
      pasteHtml(view, '<a href="https://u.com">see <img src="i.png" alt="x"></a>')
    );
    expect(inlineReading(view.state.doc)).toEqual([
      "text:see  [link(https://u.com)]",
      "image:i.png",
    ]);
    expect(images(view.state.doc).map(linkOf)).toEqual([null]);
    expect(withoutLeafMarks(view.state.doc)).toBe(view.state.doc);
  });
});

const missingPicture = (words: string) =>
  `<span id="alttext-container"><br class="Apple-interchange-newline"><img id="alttext-image" width="16" height="16" align="left"><span id="alttext">${words}</span></span>`;
const MISSING_BADGE = `<img alt="badge" src="https://p.example/b.png" title="t">${missingPicture("badge")}`;
const BADGE_MARKDOWN = '![badge](https://p.example/b.png "t")';

test.each([
  {
    html: `<a href="https://u.com" title="lt">${MISSING_BADGE}</a>`,
    markdown: `[${BADGE_MARKDOWN}](https://u.com "lt")\n`,
    name: "a linked picture alone",
  },
  {
    html: `<p>Build: <a href="https://u.com">${MISSING_BADGE}</a> is red</p>`,
    markdown: `Build: [${BADGE_MARKDOWN}](https://u.com) is red\n`,
    name: "a linked picture between words",
  },
  {
    html: `<a href="https://u.com"><img alt="two  spaces" src="i.png" title="t">${missingPicture("two spaces")}</a>`,
    markdown: '[![two  spaces](i.png "t")](https://u.com)\n',
    name: "a linked picture whose alternative text has more spaces than its drawing",
  },
  {
    html: `<a href="https://u.com"><img src="i.png" title="only a title">${missingPicture("only a title")}</a>`,
    markdown: '[![](i.png "only a title")](https://u.com)\n',
    name: "a linked picture drawn by its title",
  },
  {
    html: `<a href="https://u.com"><img src="i.png">${missingPicture("")}</a>`,
    markdown: "[![](i.png)](https://u.com)\n",
    name: "a linked picture with no words",
  },
  {
    html: `<p>See ${MISSING_BADGE}</p>`,
    markdown: `See ${BADGE_MARKDOWN}\n`,
    name: "a picture with no link",
  },
  {
    html: `<a href="" title="lt">${MISSING_BADGE}</a>`,
    markdown: `${BADGE_MARKDOWN}\n`,
    name: "a picture whose link has no address to follow",
  },
])(
  "an HTML paste out of Chromium of $name, which did not load, leaves out the browser's drawing of it",
  async ({ html, markdown }) => {
    await withMarksEditor("", ({ handle, view }) => {
      withHTMLElementGlobal(() => pasteHtml(view, html));
      expect(handle.getMarkdown()).toBe(markdown);
    });
  }
);

test.each([
  {
    html: `<a href="https://u.com"><img alt="x" src="i.png">${missingPicture("x").replace("<span", '<span data-proof="comment"')}</a>`,
    name: "whose drawing carries a comment's attribute is linked and has no words beside it",
    reading: "image:i.png",
  },
  {
    html: `<span data-proof="comment" data-id="c1" data-by="user:alice"><a href="https://u.com"><img alt="x" src="i.png">${missingPicture("x")}</a></span>`,
    name: "inside a comment is linked, and the copy carries no mark of the comment",
    reading: "image:i.png",
  },
])("a pasted picture that did not load $name", async ({ html, reading }) => {
  await withMarksEditor("", ({ view }) => {
    withHTMLElementGlobal(() => pasteHtml(view, html));
    expect(inlineReading(view.state.doc)).toEqual([reading]);
    expect(images(view.state.doc).map(linkOf)).toEqual(["https://u.com"]);
  });
});

const LOOKALIKES: { html: string; shown: string[] }[] = [
  { html: missingPicture("other words"), shown: ["text:other words"] },
  { html: ` ${missingPicture("x")}`, shown: ["text:x"] },
  { html: "<span>x</span>", shown: ["text:x"] },
  { html: '<b id="alttext-container"><span id="alttext">x</span></b>', shown: ["text:x"] },
  {
    html: '<span id="alttext-container"><span id="alttext">x</span><span id="alttext"></span></span>',
    shown: ["text:x"],
  },
  {
    html: '<span id="alttext-container"><a id="alttext" href="/details">x</a><img src="second.png" alt="y"></span>',
    shown: ["text:x", "image:second.png"],
  },
  {
    html: '<span id="alttext-container"><img id="alttext-image" src="second.png"><span id="alttext">x</span></span>',
    shown: ["image:second.png", "text:x"],
  },
  {
    html: '<form id="alttext-container"><input name="querySelector"><input name="id"></form>',
    shown: [],
  },
];

test.each(LOOKALIKES)(
  "an HTML paste keeps what only looks like the browser's drawing of a missing picture: $html",
  async ({ html, shown }) => {
    await withMarksEditor("", ({ view }) => {
      withHTMLElementGlobal(() =>
        pasteHtml(view, `<p><a href="https://u.com"><img alt="x" src="i.png">${html}</a></p>`)
      );
      expect(images(view.state.doc).map(linkOf)).not.toContain("https://u.com");
      const reading = inlineReading(view.state.doc)
        .map((node) => node.replace(/ \[.*\]$/, "").trim())
        .filter((node) => node !== "text:" && !node.startsWith("hardbreak"));
      expect(reading).toEqual(["image:i.png", ...shown]);
    });
  }
);

test.each([
  { attributes: "", name: "nobody commented", shown: ["text:Go now after"] },
  {
    attributes: ' data-proof="comment" data-id="c1" data-by="user:alice"',
    name: "a comment holds",
    shown: ["text:Go now after"],
  },
])(
  "an HTML paste keeps words outside the drawing's own that $name",
  async ({ attributes, shown }) => {
    await withMarksEditor("", ({ view }) => {
      withHTMLElementGlobal(() =>
        pasteHtml(
          view,
          `<p>Before <img src="i.png" title="Go now"><span id="alttext-container"${attributes}>Go <span id="alttext">now</span></span> after</p>`
        )
      );
      expect(inlineReading(view.state.doc)).toEqual(["text:Before ", "image:i.png", ...shown]);
    });
  }
);

test("setDocumentJSON of a tree holding a linked image keeps both attributes", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const tree = parseMarkdown(LINKED_WITH_TITLES).toJSON() as DocumentJSON;
  await withMarksEditor(
    "An older document.",
    ({ handle, view }) => {
      handle.setDocumentJSON(tree);
      expect(images(view.state.doc)).toEqual([
        {
          attrs: { src: "i.png", alt: "x", title: "t", link: "https://u.com", linkTitle: "lt" },
          marks: [],
        },
      ]);
      expect(withoutLeafMarks(view.state.doc)).toBe(view.state.doc);
      expect(view.dom.querySelector('a[href="https://u.com"] > img')?.getAttribute("src")).toBe(
        "i.png"
      );
    },
    { access: "read" }
  );
});

test("toDOM draws a linked image inside an anchor only for a link a text link would draw", async () => {
  const { schema } = await createHeadlessProof();
  await withDomWindow((window) => {
    const document = window.document as unknown as Document;
    const draw = (link: string | null) =>
      DOMSerializer.fromSchema(schema).serializeNode(
        schema.nodes.image.create({ src: "i.png", alt: "x", title: "t", link, linkTitle: "lt" }),
        { document }
      ) as HTMLElement;
    const pictureOf = (drawn: HTMLElement) =>
      (drawn.nodeName === "IMG" ? drawn : drawn.querySelector("img")) as HTMLElement;
    const noBareAttributes = (drawn: HTMLElement) =>
      ["link", "linktitle"].filter((name) => pictureOf(drawn).hasAttribute(name));

    const external = draw("https://u.com");
    expect(external.nodeName).toBe("A");
    expect(external.getAttribute("href")).toBe("https://u.com");
    expect(external.getAttribute("title")).toBe("lt");
    expect(external.hasAttribute("data-dispatch-href")).toBe(false);
    expect(external.childNodes.length).toBe(1);
    expect(pictureOf(external).getAttribute("src")).toBe("i.png");
    expect(pictureOf(external).getAttribute("title")).toBe("t");
    expect(pictureOf(external).getAttribute("data-link")).toBe("https://u.com");
    expect(pictureOf(external).getAttribute("data-link-title")).toBe("lt");
    expect(noBareAttributes(external)).toEqual([]);

    const unsafe = draw("javascript:alert(1)");
    expect(unsafe.nodeName).toBe("IMG");
    expect(unsafe.getAttribute("data-link")).toBe("javascript:alert(1)");
    expect(noBareAttributes(unsafe)).toEqual([]);

    const dispatch = draw("dispatch://KEY-1");
    expect(dispatch.nodeName).toBe("A");
    expect(dispatch.getAttribute("data-dispatch-href")).toBe("dispatch://KEY-1");
    expect(dispatch.getAttribute("href")).toBe("");
    expect(noBareAttributes(dispatch)).toEqual([]);

    const plain = draw(null);
    expect(plain.nodeName).toBe("IMG");
    expect(plain.hasAttribute("data-link")).toBe(false);
    expect(noBareAttributes(plain)).toEqual([]);
  });
});

test("an image inside an Ask span keeps its link, and the span writes it as it writes a text link", async () => {
  const ask = '<span data-dispatch="ask" data-id="a" data-by="user:a">';
  const { parseMarkdown, serializeMarkdown } = await createHeadlessProof();
  const doc = parseMarkdown(`${ask}see ${LINKED_WITH_TITLES.trim()} here</span>\n`);
  expect(images(doc).map(({ attrs }) => [attrs.link, attrs.linkTitle])).toEqual([
    ["https://u.com", "lt"],
  ]);
  expect(serializeMarkdown(doc)).toBe(
    `${ask}see</span> [![x](i.png "t")](https://u.com "lt") <span data-dispatch="ask" data-id="a" data-by="user:a">here</span>\n`
  );

  await withMarksEditor(
    `see ${LINKED_WITH_TITLES.trim()} and [a](https://v.com "vt") here`,
    ({ handle, view }) => {
      const paragraph = view.state.doc.firstChild;
      if (paragraph === null) throw new Error("the document has no paragraph");
      const marked = createAskMark(view, [{ from: 1, to: 1 + paragraph.content.size }], "user:a");
      if (marked === null) throw new Error("the ask mark was not written");
      expect(images(view.state.doc)).toEqual([
        {
          attrs: { src: "i.png", alt: "x", title: "t", link: "https://u.com", linkTitle: "lt" },
          marks: ["dispatchAsk"],
        },
      ]);
      const written = 'see [![x](i.png "t")](https://u.com "lt") and [a](https://v.com "vt") here';
      expect(handle.getMarkdown()).toBe(
        `<span data-dispatch="ask" data-id="${marked.id}" data-by="user:a">${written}</span>\n`
      );
      expect(copiedDocument(view).text).toBe(`${written}\n`);
    }
  );
});

test("a link title's line feeds and carriage returns are written as &#10; and &#13;, and read back", async () => {
  const { parseMarkdown, serializeMarkdown } = await createHeadlessProof();
  const linkTitles = (doc: ProseMirrorNode) => images(doc).map(({ attrs }) => attrs.linkTitle);
  for (const [shape, markdown, linkTitle] of [
    ["one line feed", '[![x](i.png)](https://u.com "a&#10;b")\n', "a\nb"],
    ["two line feeds in a row", '[![x](i.png)](https://u.com "a&#10;&#10;b")\n', "a\n\nb"],
    ["a carriage return", '[![x](i.png)](https://u.com "a&#13;b")\n', "a\rb"],
    ["a line feed only", '[![x](i.png)](https://u.com "&#10;")\n', "\n"],
    [
      "a quote, a backslash before a line feed, and a reference held as text",
      '[![x](i.png)](https://u.com "a \\"q\\"\\\\&#10;\\&#10;b")\n',
      'a "q"\\\n&#10;b',
    ],
    [
      "a heading",
      '## A heading [![x](i.png "t")](https://u.com "link&#10;title")\n',
      "link\ntitle",
    ],
    ["a list item", '* An item [![x](i.png)](https://u.com "a&#13;&#10;b")\n', "a\r\nb"],
    [
      "a table cell",
      '| Linked image                                     | Cell  |\n| ------------------------------------------------ | ----- |\n| [![x](i.png)](https://u.com "l \\| a&#10;&#10;b") | after |\n',
      "l | a\n\nb",
    ],
  ] as const) {
    const doc = parseMarkdown(markdown);
    expect(linkTitles(doc), shape).toEqual([linkTitle]);
    expect(serializeMarkdown(doc), shape).toBe(markdown);
  }

  const twoLineFeeds = '[![x](i.png)](https://u.com "a&#10;&#10;b")\n';
  await withMarksEditor(twoLineFeeds, ({ handle, view }) => {
    expect(linkTitles(view.state.doc)).toEqual(["a\n\nb"]);
    expect(handle.getMarkdown()).toBe(twoLineFeeds);
  });

  const otherTitles = '[text](https://u.com "a\nb") and ![x](i.png "c\nd")\n';
  expect(serializeMarkdown(parseMarkdown(otherTitles))).toBe(otherTitles);

  await withMarksEditor(`see ${twoLineFeeds.trim()} here`, ({ handle, view }) => {
    const paragraph = view.state.doc.firstChild;
    if (paragraph === null) throw new Error("the document has no paragraph");
    const marked = createAskMark(view, [{ from: 1, to: 1 + paragraph.content.size }], "user:a");
    if (marked === null) throw new Error("the ask mark was not written");
    expect(handle.getMarkdown()).toBe(
      `<span data-dispatch="ask" data-id="${marked.id}" data-by="user:a">see [![x](i.png)](https://u.com "a&#10;&#10;b") here</span>\n`
    );
  });
});

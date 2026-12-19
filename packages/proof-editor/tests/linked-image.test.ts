/**
 * A link around one whole image - a README badge, `[![x](i.png)](https://u.com)` - is an image that
 * keeps its link: the image node's `link` and `linkTitle` attributes, which
 * `src/editor/schema/linked-image.ts` reads and writes.
 *
 * A parse gives `link: null, linkTitle: null` for an image no link holds, `link: "u",
 * linkTitle: null` for a linked image with no titles, and both strings when both titles are there;
 * a Y.Doc and a DOM read of an image give the schema's default, `""`, where the image holds none.
 * Each means "no link" alike, so `linkOf` reads both as none.
 *
 * Only a link whose label is exactly one image and whose destination is not empty is read so, as
 * Go's reader reads it. Every other shape reads and writes as the headless engine reads and writes
 * it without `linked-image.ts`, which wrote the bytes each of those rows names.
 */

import { expect, test } from "bun:test";
import { DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment, yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import { createAskMark } from "../src/dispatch-marks.js";
import type { DocumentJSON } from "../src/document-json";
import { withoutLeafMarks } from "../src/editor/schema/leaf-marks";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";
import { pasteHtml, pastePlainText, withHTMLElementGlobal } from "./paste";

const LINKED = "[![x](i.png)](https://u.com)\n";
const LINKED_WITH_TITLES = '[![x](i.png "t")](https://u.com "lt")\n';

interface ImageReading {
  readonly attrs: Record<string, unknown>;
  readonly marks: readonly string[];
}

/** Every image of `doc`, in document order: its attributes and the names of the marks it holds. */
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

/** The link an image holds, or null for none: `null` and `""` both mean none. */
function linkOf(image: ImageReading): string | null {
  const { link } = image.attrs;
  return typeof link === "string" && link !== "" ? link : null;
}

/** Every inline node of `doc` as `<type>:<text or src>`, with each mark (a link as `link(<href>)`). */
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

/**
 * What a browser copy of the whole document puts on the clipboard, as prosemirror-view 1.42.3's
 * `serializeForClipboard` builds it (`dist/index.js:2811-2840`, which the module does not export):
 * the schema's DOM serialization of the slice, the first element marked with `data-pm-slice`,
 * and the text the `clipboardTextSerializer` prop writes (Milkdown's clipboard plugin).
 */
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
      // The Y.Doc keeps no attribute that holds `null`, and its reader gives the schema's default.
      { src: "i.png", alt: "x", title: "", link: "https://u.com", linkTitle: "" },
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
    // The link is kept and the strong dropped, as every mark on an image is dropped.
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
  // Each written as the headless engine writes it without `linked-image.ts`.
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
    [
      "a linked image inside another image's description",
      "![[![x](i.png)](https://u.com)](o.png)\n",
      "![x](o.png)\n",
    ],
    // The label holds an image and an autolink, so it is not a link around one whole image; the
    // nested-link hoist then splits it (src/nested-links.ts).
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
    ["[![x](i.png)<https://u.test>](https://u.com)", null],
    ["[a ![x](i.png) b](https://u.com)", null],
  ] as const;
  for (const [markdown, link] of rows) {
    // The `ParserState` `setMarkdown` builds, and the shared `parserCtx` a text/plain paste reads.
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
    // The paste reads the image back from the DOM it drew, and Milkdown's image rule reads a
    // picture with no title of its own as titled by its alt text, as it does for every image.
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

test("an HTML paste of a rendered README's linked image keeps the anchor's link and no link mark", async () => {
  for (const [html, attrs, written] of [
    [
      '<a href="https://u.com" title="lt"><img src="i.png" alt="x" title="t"></a>',
      { src: "i.png", alt: "x", title: "t", link: "https://u.com", linkTitle: "lt" },
      LINKED_WITH_TITLES,
    ],
    // Milkdown's image rule titles a picture with no title of its own by its alt text.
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

// A link title with no address is shown by no reader and written by no writer, so the editor
// takes none: a picture read from HTML keeps its link title only beside a link it keeps.
test("an HTML paste of a picture whose link has no address keeps no link title", async () => {
  for (const html of [
    '<a href="" title="lt"><img src="i.png" alt="x"></a>',
    '<img src="i.png" alt="x" data-link="" data-link-title="lt">',
  ]) {
    await withMarksEditor("", ({ handle, view }) => {
      withHTMLElementGlobal(() => pasteHtml(view, html));
      expect(images(view.state.doc), html).toEqual([
        { attrs: { src: "i.png", alt: "x", title: "x", link: "", linkTitle: "" }, marks: [] },
      ]);
      expect(handle.getMarkdown(), html).toBe('![x](i.png "x")\n');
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
    // Milkdown's own image drawing spreads every attribute onto the `<img>`; these two are not
    // attributes of an `<img>`, and are carried as `data-` attributes instead.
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

    // An unsafe address draws no anchor, so nothing is clickable; the picture still carries it.
    const unsafe = draw("javascript:alert(1)");
    expect(unsafe.nodeName).toBe("IMG");
    expect(unsafe.getAttribute("data-link")).toBe("javascript:alert(1)");
    expect(noBareAttributes(unsafe)).toEqual([]);

    // A Dispatch address is sanitized out of `href` as a text link's is, and carried for the host.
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
  // A parse leaves no mark on an image, so the ask closes around it.
  expect(serializeMarkdown(doc)).toBe(
    `${ask}see</span> [![x](i.png "t")](https://u.com "lt") <span data-dispatch="ask" data-id="a" data-by="user:a">here</span>\n`
  );

  // An ask a reader writes over a selection holds the image too, and the span's writer writes its
  // content as the document's writer does (src/proof-mark-writer.ts): the linked image and a text
  // link beside it each with their titles.
  await withMarksEditor(
    `see ${LINKED_WITH_TITLES.trim()} and [a](https://v.com "vt") here`,
    ({ view }) => {
      const paragraph = view.state.doc.firstChild;
      if (paragraph === null) throw new Error("the document has no paragraph");
      const marked = createAskMark(view, { from: 1, to: 1 + paragraph.content.size }, "user:a");
      if (marked === null) throw new Error("the ask mark was not written");
      expect(images(view.state.doc)).toEqual([
        {
          attrs: { src: "i.png", alt: "x", title: "t", link: "https://u.com", linkTitle: "lt" },
          marks: ["dispatchAsk"],
        },
      ]);
      expect(copiedDocument(view).text).toBe(
        `<span data-dispatch="ask" data-id="${marked.id}" data-by="user:a">see [![x](i.png "t")](https://u.com "lt") and [a](https://v.com "vt") here</span>\n`
      );
    }
  );
});

// The editor writes each line feed and carriage return of a linked image's link title as `&#10;`
// or `&#13;`: a raw line ending ends a heading or a table row, and two of them make a blank line
// that ends the paragraph, so the title would not read back. An `&#10;` the title holds as text is
// still escaped (`\&#10;`). A text link's title and an image's own title keep a raw line feed.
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

  // The live editor writes it the same way.
  const twoLineFeeds = '[![x](i.png)](https://u.com "a&#10;&#10;b")\n';
  await withMarksEditor(twoLineFeeds, ({ handle, view }) => {
    expect(linkTitles(view.state.doc)).toEqual(["a\n\nb"]);
    expect(handle.getMarkdown()).toBe(twoLineFeeds);
  });

  // A text link's title and an image's own title keep their raw line feed.
  const otherTitles = '[text](https://u.com "a\nb") and ![x](i.png "c\nd")\n';
  expect(serializeMarkdown(parseMarkdown(otherTitles))).toBe(otherTitles);

  // An Ask span's writer writes the link title as the document's writer does.
  await withMarksEditor(`see ${twoLineFeeds.trim()} here`, ({ view }) => {
    const paragraph = view.state.doc.firstChild;
    if (paragraph === null) throw new Error("the document has no paragraph");
    const marked = createAskMark(view, { from: 1, to: 1 + paragraph.content.size }, "user:a");
    if (marked === null) throw new Error("the ask mark was not written");
    expect(copiedDocument(view).text).toBe(
      `<span data-dispatch="ask" data-id="${marked.id}" data-by="user:a">see [![x](i.png)](https://u.com "a&#10;&#10;b") here</span>\n`
    );
  });
});

import { expect, test } from "bun:test";
import { type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { inertCells } from "../src/clipboard-html";
import { serverBlockSchema as blockSchema, blocks } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { clipboardOfCells, withMarksEditor } from "./marks-editor";
import {
  cellAlignments,
  cellHolding,
  cellPositions,
  DOM_GLOBALS,
  delimiterAlignments,
  pasteClipboard,
  pasteEvent,
  pasteHtml,
  pastePlainText,
  placeCaret,
  selectCells,
  storedAlignments,
  tableRows,
  withDomGlobals,
  withHTMLElementGlobal,
} from "./paste";

function positionAfter(view: EditorView, quote: string): number {
  let found: number | undefined;
  view.state.doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    const index = node.isText ? (node.text ?? "").indexOf(quote) : -1;
    if (index >= 0) found = pos + index + quote.length;
    return found === undefined;
  });
  if (found === undefined) throw new Error(`the document holds no ${JSON.stringify(quote)}`);
  return found;
}

test("pasting multi-paragraph text into an isolating typed block flattens it instead of splitting the block", async () => {
  await withMarksEditor(
    ':::ask{#q1 urgency="med" multiple="false"}\nWhich here?\n\n- X\n- Y\n:::\n',
    ({ handle, view }) => {
      placeCaret(view, positionAfter(view, "Which here?"));
      withHTMLElementGlobal(() => pastePlainText(view, "one\n\n- x\n- y\n"));

      expect(blocks(view.state.doc)).toEqual([["ask", "Which here?one x yXY"]]);
      const ask = view.state.doc.child(0);
      expect(ask.childCount).toBe(2);
      expect([ask.child(0).type.name, ask.child(0).textContent]).toEqual([
        "paragraph",
        "Which here?one x y",
      ]);
      expect([ask.child(1).type.name, ask.child(1).textContent]).toEqual(["bullet_list", "XY"]);
      expect(handle.getMarkdown()).toContain("Which here?one x y\n");
    },
    { blockSchema }
  );
});

function inlineOf(view: EditorView, quote: string): Array<Record<string, unknown>> {
  let paragraph: ProseMirrorNode | undefined;
  view.state.doc.descendants((node) => {
    if (paragraph !== undefined) return false;
    if (node.type.name === "paragraph" && node.textContent.includes(quote)) paragraph = node;
    return paragraph === undefined;
  });
  if (paragraph === undefined) throw new Error(`no paragraph holds ${JSON.stringify(quote)}`);
  const children: Array<Record<string, unknown>> = [];
  paragraph.forEach((child) => {
    children.push(
      child.isText
        ? { type: "text", text: child.text, marks: child.marks.length }
        : { type: child.type.name, isInline: child.attrs.isInline, marks: child.marks.length }
    );
  });
  return children;
}

test("pasting plain text with a soft line break preserves a visible hardbreak", async () => {
  await withMarksEditor("", ({ view }) => {
    pastePlainText(view, "alpha\nbeta");

    expect(inlineOf(view, "alpha")).toEqual([
      { type: "text", text: "alpha", marks: 0 },
      { type: "hardbreak", isInline: false, marks: 0 },
      { type: "text", text: "beta", marks: 0 },
    ]);
  });
});

test("a plain-text paste of an ordered list, task items among them, keeps the list numbered and each item's box", async () => {
  await withMarksEditor("", ({ view }) => {
    withHTMLElementGlobal(() => pasteHtml(view, "", "1. [ ] first\n2. [x] second\n3. third\n"));

    const items: [string | undefined, string, unknown][] = [];
    view.state.doc.descendants((node, _pos, parent) => {
      if (node.type.name === "list_item") {
        items.push([parent?.type.name, node.textContent, node.attrs.checked]);
      }
    });
    expect(items).toEqual([
      ["ordered_list", "first", false],
      ["ordered_list", "second", true],
      ["ordered_list", "third", null],
    ]);
  });
});

test("pasting TSV onto selected table cells writes each cell into the grid", async () => {
  await withMarksEditor(
    "| alpha one | beta two |\n| --- | --- |\n| gamma three | delta four |\n",
    ({ view }) => {
      const cells = cellPositions(view);
      const first = cells.at(0);
      const last = cells.at(-1);
      if (first === undefined || last === undefined) throw new Error("the table holds no cells");
      selectCells(view, first.pos, last.pos);
      withHTMLElementGlobal(() => pasteClipboard(view, { html: "", text: "a\tb\nc\td\n" }));

      expect(tableRows(view.state.doc)).toEqual([
        ["table_header:a", "table_header:b"],
        ["table_cell:c", "table_cell:d"],
      ]);
    }
  );
});

const ALIGNED_TABLE =
  "| Left | Centre | Right | None |\n| :--- | :---: | ---: | --- |\n| l | c | r | n |\n";

const ALIGNMENTS = ["left", "center", "right", "none"];

for (const [index, header] of ["Left", "Centre", "Right", "None"].entries()) {
  test(`the header cell ${header}, copied and pasted onto itself, holds ${JSON.stringify(ALIGNMENTS[index])} and its column keeps its delimiter`, async () => {
    const clipboard = await clipboardOfCells(ALIGNED_TABLE, header, header);
    await withMarksEditor(ALIGNED_TABLE, ({ handle, view }) => {
      const markdown = handle.getMarkdown();
      const rows = tableRows(view.state.doc);
      const cell = cellHolding(view.state.doc, header);
      selectCells(view, cell, cell);
      withHTMLElementGlobal(() => pasteClipboard(view, clipboard));

      expect(tableRows(view.state.doc)).toEqual(rows);
      expect(cellAlignments(view.state.doc)[0]).toEqual([ALIGNMENTS, ALIGNMENTS]);
      expect(delimiterAlignments(handle.getMarkdown())).toEqual([
        ["left", "center", "right", null],
      ]);
      expect(handle.getMarkdown()).toBe(markdown);
    });
  });
}

test("a header cell copied from another page keeps the alignment its style sets", async () => {
  await withMarksEditor("| head |\n| --- |\n| body |\n", ({ handle, view }) => {
    const cell = cellHolding(view.state.doc, "head");
    selectCells(view, cell, cell);
    withHTMLElementGlobal(() =>
      pasteClipboard(view, {
        html: '<table><tr><th style="text-align: center">A</th></tr></table>',
      })
    );

    expect(tableRows(view.state.doc)).toEqual([["table_header:A"], ["table_cell:body"]]);
    expect(cellAlignments(view.state.doc)[0]).toEqual([["center"], ["center"]]);
    expect(delimiterAlignments(handle.getMarkdown())).toEqual([["center"]]);
  });
});

test('a grid paste that adds a column writes "none" in each cell of it and leaves the other columns aligned as they were', async () => {
  await withMarksEditor(
    "| a | b |\n| :--- | ---: |\n| c | d |\n| e | f |\n",
    ({ handle, view, ydoc }) => {
      placeCaret(view, positionAfter(view, "d"));
      withHTMLElementGlobal(() =>
        pasteClipboard(view, { html: "<table><tr><td>x</td><td>y</td></tr></table>" })
      );

      expect(tableRows(view.state.doc)).toEqual([
        ["table_header:a", "table_header:b", "table_header:"],
        ["table_cell:c", "table_cell:x", "table_cell:y"],
        ["table_cell:e", "table_cell:f", "table_cell:"],
      ]);
      const aligned = [
        ["left", "right", "none"],
        ["left", "right", "none"],
        ["left", "right", "none"],
      ];
      expect(cellAlignments(view.state.doc)[0]).toEqual(aligned);
      expect(storedAlignments(ydoc)[0]).toEqual(aligned);
      expect(delimiterAlignments(handle.getMarkdown())).toEqual([["left", "right", null]]);
    }
  );
});

function cellContent(cell: ProseMirrorNode): Array<Record<string, unknown>> {
  const content: Array<Record<string, unknown>> = [];
  cell.descendants((node) => {
    if (node.isText) {
      const link = node.marks.find((mark) => mark.type.name === "link");
      content.push({ text: node.text, href: link?.attrs.href ?? null });
    } else if (node.type.name === "image") {
      content.push({ image: node.attrs.src, alt: node.attrs.alt });
    }
  });
  return content;
}

async function pastedCell(cellHtml: string): Promise<Array<Record<string, unknown>>> {
  let content: Array<Record<string, unknown>> = [];
  await withMarksEditor("| head |\n| --- |\n| body |\n", ({ view }) => {
    placeCaret(view, positionAfter(view, "body"));
    withHTMLElementGlobal(() =>
      pasteClipboard(view, { html: `<table><tr><td>${cellHtml}</td></tr></table>` })
    );
    const body = cellPositions(view).at(1);
    const cell = body === undefined ? null : view.state.doc.nodeAt(body.pos);
    if (!cell) throw new Error("the table holds no body cell");
    content = cellContent(cell);
  });
  return content;
}

for (const [href, kept] of [
  ["javascript:alert(1)", false],
  ["JaVa\tScRiPt:alert(1)", false],
  ["vbscript:msgbox(1)", false],
  ["data:text/html,<script>alert(1)</script>", false],
  ["https://example.com/a", true],
  ["dispatch://INFRA-1", true],
] as const) {
  test(`a pasted table cell's link to ${JSON.stringify(href)} ${kept ? "keeps" : "loses"} its target`, async () => {
    expect(await pastedCell(`<a href="${href}">link</a>`)).toEqual([
      { text: "link", href: kept ? href : null },
    ]);
  });
}

test("a data: image in a pasted table cell keeps its src", async () => {
  const src = "data:image/png;base64,iVBORw0KGgo=";
  expect(await pastedCell(`<img src="${src}" alt="dot">`)).toEqual([{ image: src, alt: "dot" }]);
});

for (const target of ["a caret in a table cell", "a selected table cell"] as const) {
  for (const { name, html, link, linkTitle, marks, textLinked } of [
    {
      name: "an anchor around one image",
      html: '<a href="https://image.example/page" title="picture link"><img src="https://image.example/chart.png" alt="chart" title="picture"></a>',
      link: "https://image.example/page",
      linkTitle: "picture link",
      marks: [],
      textLinked: false,
    },
    {
      name: "an anchor around one image that did not load, as Chromium copies it",
      html: '<a href="https://image.example/page" title="picture link"><img src="https://image.example/chart.png" alt="chart" title="picture"><span id="alttext-container"><br class="Apple-interchange-newline"><img id="alttext-image" width="16" height="16" align="left"><span id="alttext">chart</span></span></a>',
      link: "https://image.example/page",
      linkTitle: "picture link",
      marks: [],
      textLinked: false,
    },
    {
      name: "a marked image with its own link between marked text links",
      html: '<strong><span data-proof="comment" data-id="comment-1" data-by="user:alice"><a href="https://text.example/page" title="text link">before </a><a href="https://image.example/page" title="picture link"><img src="https://image.example/chart.png" alt="chart" title="picture" data-link="https://image.example/page" data-link-title="picture link"></a><a href="https://text.example/page" title="text link"> after</a></span></strong>',
      link: "https://image.example/page",
      linkTitle: "picture link",
      marks: ["strong"],
      textLinked: true,
    },
    {
      name: "a marked image with no link inside a text link",
      html: '<a href="https://text.example/page" title="text link"><strong><span data-proof="comment" data-id="comment-1" data-by="user:alice">before <img src="https://image.example/chart.png" alt="chart" title="picture"> after</span></strong></a>',
      link: null,
      linkTitle: null,
      marks: ["strong"],
      textLinked: true,
    },
  ]) {
    test(`${name} pasted onto ${target} keeps the image's link separate from marked text links`, async () => {
      await withMarksEditor("| head |\n| --- |\n| body |\n", ({ view }) => {
        const body = cellHolding(view.state.doc, "body");
        if (target === "a selected table cell") selectCells(view, body, body);
        else placeCaret(view, positionAfter(view, "body"));
        withHTMLElementGlobal(() =>
          pasteClipboard(view, { html: `<table><tr><td>${html}</td></tr></table>` })
        );

        const cell = view.state.doc.nodeAt(body);
        if (cell === null) throw new Error("the pasted body cell is missing");
        const images: ProseMirrorNode[] = [];
        const text: Array<{ text: string | undefined; href: unknown; marks: string[] }> = [];
        cell.descendants((node) => {
          if (node.type.name === "image") images.push(node);
          if (node.isText) {
            text.push({
              text: node.text,
              href: node.marks.find((mark) => mark.type.name === "link")?.attrs.href,
              marks: node.marks.map((mark) => mark.type.name).sort(),
            });
          }
        });
        expect(images).toHaveLength(1);
        expect(images[0].attrs).toMatchObject({
          src: "https://image.example/chart.png",
          alt: "chart",
          title: "picture",
          link,
          linkTitle,
        });
        expect(images[0].marks.map((mark) => mark.type.name).sort()).toEqual(marks);
        if (textLinked) {
          expect(text).toEqual([
            {
              text: "before ",
              href: "https://text.example/page",
              marks: ["link", "strong"],
            },
            {
              text: " after",
              href: "https://text.example/page",
              marks: ["link", "strong"],
            },
          ]);
        } else {
          expect(text).toEqual([]);
        }

        const cellDom = view.nodeDOM(body) as HTMLElement;
        expect(cellDom.querySelectorAll("a a")).toHaveLength(0);
        expect(cellDom.querySelectorAll("a img")).toHaveLength(link === null ? 0 : 1);
        const image = cellDom.querySelector("img");
        expect(image?.getAttribute("src")).toBe("https://image.example/chart.png");
        expect(image?.closest("a")?.getAttribute("href") ?? null).toBe(link);
        expect(image?.closest("a")?.getAttribute("title") ?? null).toBe(linkTitle);
        expect(
          Array.from(cellDom.querySelectorAll("a"))
            .filter((anchor) => anchor.querySelector("img") === null)
            .map((anchor) => [anchor.getAttribute("href"), anchor.textContent])
        ).toEqual(
          textLinked
            ? [
                ["https://text.example/page", "before "],
                ["https://text.example/page", " after"],
              ]
            : []
        );
        if (textLinked) {
          expect(cellDom.querySelector('[data-proof="comment"]')).toBeNull();
          expect(image?.closest("strong")).not.toBeNull();
        }
      });
    });
  }
}

test("a pasted table cell reads no iframe's fallback and no template's content", async () => {
  expect(await pastedCell("before<iframe>fallback</iframe>after")).toEqual([
    { text: "beforeafter", href: null },
  ]);
  expect(await pastedCell("before<template>secret</template>after")).toEqual([
    { text: "beforeafter", href: null },
  ]);
});

function inertCell(cellHtml: string): Element {
  const cell = inertCells(`<table><tr><td>${cellHtml}</td></tr></table>`)?.[0]?.[0];
  if (cell === undefined) throw new Error("the HTML is no copy of cells");
  return cell;
}

function elementsUnder(root: Element): string[][] {
  return Array.from(root.querySelectorAll("*"), (element) => [
    element.localName,
    ...Array.from(element.attributes, (attribute) => `${attribute.name}=${attribute.value}`),
  ]);
}

test("a pasted table cell is rebuilt without its event handlers", async () => {
  await withDomWindow(() => {
    const cell = inertCell(
      '<span onclick="alert(1)" ONMOUSEOVER="x" title="kept">hi</span><a href="https://example.com" onfocus="x">ok</a>'
    );

    expect(elementsUnder(cell)).toEqual([
      ["span", "title=kept"],
      ["a", "href=https://example.com"],
    ]);
    expect(cell.textContent).toBe("hiok");
  });
});

test("a pasted table cell's SVG link, form and button lose a URL that runs script or is data", async () => {
  await withDomWindow(() => {
    const cell = inertCell(
      '<svg><a xlink:href="javascript:alert(1)"><text>s</text></a><a xlink:href="https://example.com"><text>t</text></a></svg>' +
        '<form action="javascript:alert(1)"><button formaction="data:text/html,x">go</button></form>' +
        '<form action="https://example.com/f"><button formaction="/relative">ok</button></form>'
    );

    expect(elementsUnder(cell)).toEqual([
      ["svg"],
      ["a"],
      ["text"],
      ["a", "xlink:href=https://example.com"],
      ["text"],
      ["form"],
      ["button"],
      ["form", "action=https://example.com/f"],
      ["button", "formaction=/relative"],
    ]);
  });
});

test("a pasted table cell is rebuilt without the elements that run, frame or embed something", async () => {
  await withDomWindow(() => {
    const cell = inertCell(
      'a<script>alert(1)</script><style>b{}</style><iframe src="https://example.com">fallback</iframe><object data="x.swf">object</object><embed src="x.swf">b'
    );

    expect(elementsUnder(cell)).toEqual([]);
    expect(cell.textContent).toBe("ab");
  });
});

function refuseElementNamesHoldingLessThan(): void {
  const { implementation } = document;
  const createHTMLDocument = implementation.createHTMLDocument.bind(implementation);
  implementation.createHTMLDocument = (title) => {
    const created = createHTMLDocument(title);
    const createElement = created.createElement.bind(created);
    Object.defineProperty(created, "createElement", {
      value: (name: string) => {
        if (name.includes("<")) {
          throw new DOMException(`"${name}" is not a valid element name`, "InvalidCharacterError");
        }
        return createElement(name);
      },
    });
    return created;
  };
}

test("a name the DOM refuses in a pasted table cell drops that attribute, or that element but not its content", async () => {
  expect(await pastedCell('<a href="https://example.com" bad<attr="1" =eq="2">ok</a>')).toEqual([
    { text: "ok", href: "https://example.com" },
  ]);

  await withDomWindow(() => {
    refuseElementNamesHoldingLessThan();
    const cell = inertCell(
      '<a href="https://example.com" bad<attr="1" =eq="2">ok</a><x<y title="t">kept</x<y>'
    );

    expect(elementsUnder(cell)).toEqual([["a", "href=https://example.com"]]);
    expect(cell.textContent).toBe("okkept");
  });
});

test("a pasted table cell is rebuilt in an inert document with no window", async () => {
  await withDomWindow(() => {
    const cell = inertCell("<strong>hello</strong> world");

    expect(cell.ownerDocument).not.toBe(document);
    expect(cell.ownerDocument.defaultView).toBeNull();
    expect(elementsUnder(cell)).toEqual([["strong"]]);
    expect(cell.textContent).toBe("hello world");
  });
});

function blockIdsOf(doc: ProseMirrorNode): unknown[] {
  const ids: unknown[] = [];
  doc.descendants((node) => {
    if (node.isBlock) ids.push(node.attrs.blockId);
    return true;
  });
  return ids;
}

const FORM_CLOSED_INSIDE_MATHML = "<form><math><mtext></form><form><mglyph>";

for (const [title, html, text] of [
  [
    "a paste of HTML holding a paragraph in an xmp after a form closed inside MathML gives no pasted block an id the HTML names",
    `<p data-block-id="a">Y</p>${FORM_CLOSED_INSIDE_MATHML}<xmp></math><p data-block-id="foreign">X</p>`,
    "Alpha.YX",
  ],
  [
    "a paste of a closed paragraph beside a noscript holding a paragraph's markup as text gives the paragraph a new id, and the noscript's foreign id guards the removed serialize-and-reparse path",
    '<p data-pm-slice="0 0 []" data-block-id="a">Y</p><noscript>&lt;/noscript&gt;&lt;p data-block-id="foreign"&gt;X&lt;/p&gt;</noscript>',
    "Alpha.Y",
  ],
] as const) {
  test(title, async () => {
    await withMarksEditor("Alpha.\n", ({ view }) => {
      placeCaret(view, positionAfter(view, "Alpha."));
      withDomGlobals(DOM_GLOBALS, () => pasteEvent(view, { html, text: "Y X" }));

      expect(view.state.doc.textContent).toBe(text);
      expect(blockIdsOf(view.state.doc)).not.toContain("foreign");
      expect(blockIdsOf(view.state.doc)).not.toContain("a");
    });
  });
}

test("a paste into a table cell of cells holding a paragraph in an xmp after a form closed inside MathML gives no cell an id the HTML names", async () => {
  await withMarksEditor("| head |\n| --- |\n| body |\n", ({ view }) => {
    placeCaret(view, positionAfter(view, "body"));
    withDomGlobals(DOM_GLOBALS, () =>
      pasteEvent(view, {
        html: `<table><tr><td data-block-id="a">${FORM_CLOSED_INSIDE_MATHML}<xmp></math><p data-block-id="foreign">X</p></td></tr></table>`,
        text: "X",
      })
    );

    expect(tableRows(view.state.doc)[1]?.[0]).toContain("X");
    expect(blockIdsOf(view.state.doc)).not.toContain("foreign");
    expect(blockIdsOf(view.state.doc)).not.toContain("a");
  });
});

function vscodeCopy(mode: string, text: string): ClipboardEvent {
  const data: Record<string, string> = {
    "text/plain": text,
    "vscode-editor-data": JSON.stringify({ mode }),
  };
  return {
    clipboardData: { getData: (type: string) => data[type] ?? "" },
  } as unknown as ClipboardEvent;
}

test("pasting into a code block and pasting vscode-editor-data still delegate past the paste plugin", async () => {
  await withMarksEditor("```\nold\n```\n", ({ view }) => {
    placeCaret(view, positionAfter(view, "old"));
    withHTMLElementGlobal(() => pasteHtml(view, "", "\n**not bold**\n- x"));

    expect(blocks(view.state.doc)).toEqual([["code_block", "old\n**not bold**\n- x"]]);
  });

  await withMarksEditor("", ({ view }) => {
    const code = "const a = 1;\nconst b = 2;";
    view.someProp("handlePaste", (handlePaste) =>
      handlePaste(view, vscodeCopy("typescript", code), Slice.empty)
    );

    const nodes: Array<[string, unknown, string]> = [];
    view.state.doc.forEach((node) => {
      nodes.push([node.type.name, node.attrs.language, node.textContent]);
    });
    expect(nodes).toContainEqual(["code_block", "typescript", code]);
  });
});

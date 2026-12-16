import { expect, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { LinkPreviewDrawer } from "../src/link-previews";
import { mathBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

/** A drawer of every link under example.test: each widget names the address it was drawn for. */
function fakeDrawer(): { drawLinkPreview: LinkPreviewDrawer; drawn: string[] } {
  const drawn: string[] = [];
  const drawLinkPreview: LinkPreviewDrawer = {
    previews: (href) => href.startsWith("https://example.test/"),
    draw(href, container) {
      drawn.push(href);
      container.textContent = `preview of ${href}`;
      return () => {};
    },
  };
  return { drawLinkPreview, drawn };
}

/** Each preview widget the editor holds: the address it was drawn for, its parent's tag, and the
 *  tags of the elements just before and after it. */
interface Preview {
  readonly href: string;
  readonly parent: string;
  readonly before: string;
  readonly after: string;
}

function previews(view: EditorView): Preview[] {
  return Array.from(view.dom.querySelectorAll<HTMLElement>("[data-link-preview]"), (widget) => ({
    after: widget.nextElementSibling?.tagName ?? "",
    before: widget.previousElementSibling?.tagName ?? "",
    href: (widget.textContent ?? "").replace("preview of ", ""),
    parent: widget.parentElement?.tagName ?? "",
  }));
}

/** The editor's document as Markdown-free JSON, which a preview must leave as it was. */
const documentOf = (view: EditorView) => JSON.stringify(view.state.doc.toJSON());

test("a link alone in its paragraph gets a preview after the paragraph, and a link inside a sentence gets none", async () => {
  const { drawLinkPreview, drawn } = fakeDrawer();
  await withMarksEditor(
    "See [the parser](https://example.test/inline) inside a sentence.\n\n[the parser](https://example.test/top)\n\n[elsewhere](https://elsewhere.test/top)",
    ({ view }) => {
      expect(drawn).toEqual(["https://example.test/top"]);
      expect(previews(view)).toEqual([
        { after: "P", before: "P", href: "https://example.test/top", parent: view.dom.tagName },
      ]);
    },
    { drawLinkPreview }
  );
});

test("a link alone under emphasis gets a preview, as a rendered body draws it, and one in an emphasised sentence gets none", async () => {
  const { drawLinkPreview, drawn } = fakeDrawer();
  await withMarksEditor(
    [
      "**[strong](https://example.test/strong)**",
      "*[emphasis](https://example.test/emphasis)*",
      "~~[struck](https://example.test/struck)~~",
      "[a **bold** part](https://example.test/part)",
      "**See [the parser](https://example.test/sentence) in bold.**",
      "**[strong](https://example.test/beside)** and more",
    ].join("\n\n"),
    ({ view }) => {
      expect(drawn).toEqual([
        "https://example.test/strong",
        "https://example.test/emphasis",
        "https://example.test/struck",
        "https://example.test/part",
      ]);
      expect(previews(view).every(({ before }) => before === "P")).toBe(true);
    },
    { drawLinkPreview }
  );
});

test("a link whose words are a formula, or hold one, gets a preview, as a rendered body draws it, and a formula beside a link gets none", async () => {
  const { drawLinkPreview, drawn } = fakeDrawer();
  await withMarksEditor(
    [
      "[$x$](https://example.test/formula)",
      "[the $x$ case](https://example.test/holds)",
      "[the parser](https://example.test/beside)$x$",
      "[$x$](https://example.test/first)[$y$](https://example.test/second)",
    ].join("\n\n"),
    ({ view }) => {
      // A schema that reads no math holds each formula as text, where the row passes without the
      // formula rule.
      expect(view.dom.querySelectorAll("[data-math]")).toHaveLength(5);
      expect(view.dom.querySelectorAll("a [data-math]")).toHaveLength(4);
      expect(drawn).toEqual(["https://example.test/formula", "https://example.test/holds"]);
      expect(previews(view).every(({ before }) => before === "P")).toBe(true);
    },
    { blockSchema: mathBlockSchema, drawLinkPreview }
  );
});

test("a link alone in a tight list item's only paragraph gets a preview inside the item", async () => {
  const { drawLinkPreview, drawn } = fakeDrawer();
  await withMarksEditor(
    "- [the parser](https://example.test/tight)\n- another item",
    ({ view }) => {
      const before = documentOf(view);
      expect(drawn).toEqual(["https://example.test/tight"]);
      expect(previews(view)).toEqual([
        { after: "", before: "P", href: "https://example.test/tight", parent: "LI" },
      ]);
      expect(view.dom.querySelectorAll("li")).toHaveLength(2);
      expect(documentOf(view)).toBe(before);
    },
    { drawLinkPreview }
  );
});

test("a link alone in a tight list item's paragraph before a nested list gets a preview between them", async () => {
  const { drawLinkPreview, drawn } = fakeDrawer();
  await withMarksEditor(
    "- [the parser](https://example.test/parent)\n  - a nested item\n- another item",
    ({ view }) => {
      expect(drawn).toEqual(["https://example.test/parent"]);
      expect(previews(view)).toEqual([
        { after: "UL", before: "P", href: "https://example.test/parent", parent: "LI" },
      ]);
      expect(view.dom.querySelectorAll("li")).toHaveLength(3);
    },
    { drawLinkPreview }
  );
});

test("a link alone in a task item gets a preview inside the item, and one inside a sentence there gets none", async () => {
  const { drawLinkPreview, drawn } = fakeDrawer();
  await withMarksEditor(
    "- [ ] [the parser](https://example.test/task)\n- [x] read [the parser](https://example.test/sentence) first",
    ({ view }) => {
      expect(drawn).toEqual(["https://example.test/task"]);
      expect(previews(view).map(({ href, parent }) => [href, parent])).toEqual([
        ["https://example.test/task", "LI"],
      ]);
    },
    { drawLinkPreview }
  );
});

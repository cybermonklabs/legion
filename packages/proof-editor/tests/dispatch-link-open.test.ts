import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { Window as HappyWindow } from "happy-dom";
import { press, withMarksEditor } from "./marks-editor";
import { pasteHtml, withHTMLElementGlobal } from "./paste";

const MARKDOWN = "Read [this link](https://example.com/a) today.";

test("middle button press and release on a link are prevented before a browser can paste", async () => {
  await withMarksEditor(
    MARKDOWN,
    ({ view }) => {
      const link = view.dom.querySelector("a");
      if (link === null) throw new Error("the fixture drew no link");
      for (const type of ["mousedown", "mouseup"] as const) {
        const event = new window.MouseEvent(type, { bubbles: true, button: 1, cancelable: true });
        link.dispatchEvent(event);
        expect(event.defaultPrevented, type).toBe(true);
      }
    },
    { openLink: () => {} }
  );
});

test("Alt+Enter opens the caret's link once and leaves the editor text alone", async () => {
  const destinations: string[] = [];
  await withMarksEditor(
    MARKDOWN,
    ({ handle, view }) => {
      const before = handle.getMarkdown();
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 9)));
      expect(press(view, "Enter", { altKey: true })).toBe(true);
      expect(press(view, "Enter", { altKey: true, repeat: true })).toBe(true);
      expect(destinations).toEqual(["https://example.com/a"]);
      expect(handle.getMarkdown()).toBe(before);
    },
    { openLink: (target) => void destinations.push(target) }
  );
});

test("row-mode Enter activates the focused link without inserting text", async () => {
  const opened: string[] = [];
  await withMarksEditor(
    MARKDOWN,
    ({ view, handle }) => {
      const before = handle.getMarkdown();
      view.focus();
      press(view, "Escape", {});
      press(view, "f", {});
      const link = view.dom.querySelector("a");
      expect(view.dom.ownerDocument.activeElement).toBe(link);
      link?.dispatchEvent(
        new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })
      );
      expect(opened).toEqual(["https://example.com/a"]);
      expect(handle.getMarkdown()).toBe(before);
    },
    { outlineRows: true, openLink: (target) => void opened.push(target) }
  );
});

test("ordinary links in a read-only outline remain in the tab order", async () => {
  await withMarksEditor(
    MARKDOWN,
    ({ view, handle }) => {
      const tabIndex = () => view.dom.querySelector("a[href]")?.getAttribute("tabindex");
      expect(tabIndex()).toBeNull();
      handle.setAccess("edit");
      expect(tabIndex()).toBe("-1");
      handle.setAccess("read");
      expect(tabIndex()).toBeNull();
    },
    { outlineRows: true, access: "read" }
  );
});

test("undo from a focused link returns focus to the selected row", async () => {
  await withMarksEditor(
    `${MARKDOWN}\n\nNext row\n`,
    ({ view, handle }) => {
      const before = handle.getMarkdown();
      view.focus();
      press(view, "Escape", {});
      press(view, "ArrowDown", { altKey: true, shiftKey: true });
      expect(handle.getMarkdown()).toStartWith("Next row");
      press(view, "f", {});
      const link = view.dom.querySelector("a");
      expect(view.dom.ownerDocument.activeElement).toBe(link);
      link?.dispatchEvent(
        new window.KeyboardEvent("keydown", { key: "u", bubbles: true, cancelable: true })
      );
      expect(handle.getMarkdown()).toBe(before);
      expect(view.dom.querySelector("[data-outline-selected]")?.textContent).toBe(
        "Read this link today."
      );
      expect(view.dom.ownerDocument.activeElement).toBe(view.dom);
    },
    { outlineRows: true, undo: "shared" }
  );
});

test("a linked picture opens its link by a click, in a new tab with Ctrl or Cmd, and a picture without a usable link opens nothing", async () => {
  const opened: [string, boolean][] = [];
  await withMarksEditor(
    'See [![web](w.png)](https://u.com "t"), [![issue](i.png)](dispatch://CORE-2), ![plain](p.png) and [![script](s.png)](javascript:alert(1)).',
    ({ view }) => {
      const picture = (alt: string) => {
        const image = view.dom.querySelector(`img[alt="${alt}"]`);
        if (image === null) throw new Error(`the fixture drew no ${alt} picture`);
        return image;
      };
      for (const alt of ["web", "issue", "plain", "script"]) {
        for (const gesture of [{}, { ctrlKey: true, detail: 1 }, { detail: 1, metaKey: true }]) {
          picture(alt).dispatchEvent(
            new window.MouseEvent("click", { bubbles: true, cancelable: true, ...gesture })
          );
        }
      }
      expect(opened).toEqual([
        ["https://u.com", false],
        ["https://u.com", true],
        ["https://u.com", true],
        ["dispatch://CORE-2", false],
        ["dispatch://CORE-2", true],
        ["dispatch://CORE-2", true],
      ]);
      expect(picture("issue").closest("a")?.getAttribute("href")).toBe("/issues/CORE-2");
      expect(picture("plain").closest("a")).toBeNull();
      expect(picture("script").closest("a")).toBeNull();
    },
    {
      nativeLinkPath: (reference) =>
        reference === "dispatch://CORE-2" ? "/issues/CORE-2" : undefined,
      openLink: (target, { newTab }) => void opened.push([target, newTab]),
    }
  );
});

test("a link and a linked picture that the host draws at another address keep and open the address as written", async () => {
  const markdown = 'See [the file](/old/file) and [![shot](i.png "t")](/old/file).\n';
  const opened: string[] = [];
  await withMarksEditor(
    markdown,
    ({ handle, view }) => {
      const drawn = [...view.dom.querySelectorAll("a")];
      expect(drawn.map((link) => [link.getAttribute("href"), link.dataset.dispatchHref])).toEqual([
        ["/files/1", "/old/file"],
        ["/files/1", "/old/file"],
      ]);
      for (const target of [drawn[0], view.dom.querySelector("img")]) {
        target?.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true }));
      }
      expect(opened).toEqual(["/old/file", "/old/file"]);
      expect(handle.getMarkdown()).toBe(markdown);

      const all = TextSelection.create(view.state.doc, 1, view.state.doc.content.size - 1);
      const { dom } = view.serializeForClipboard(all.content());
      view.dispatch(view.state.tr.setSelection(all));
      withHTMLElementGlobal(() => pasteHtml(view, dom.innerHTML));
      expect(handle.getMarkdown()).toBe(markdown);
    },
    {
      nativeLinkPath: (address) => (address === "/old/file" ? "/files/1" : undefined),
      openLink: (target) => void opened.push(target),
    }
  );
});

for (const [shape, href, written, kept] of [
  ["as a comment draws it", "https://dispatch.example/files/1", "/old/file", "/old/file"],
  ["as the editor draws it", "/files/1", "/old/file", "/old/file"],
  [
    "that opens another file",
    "https://dispatch.example/files/2",
    "/old/file",
    "https://dispatch.example/files/2",
  ],
  [
    "that opens the same path on another host",
    "https://good.example/files/1",
    "/old/file",
    "https://good.example/files/1",
  ],
  [
    "whose written address the host draws nowhere",
    "https://good.example/a",
    "https://evil.example/a",
    "https://good.example/a",
  ],
] as const) {
  test(`an HTML paste of a link ${shape} stores ${kept}`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        (window as unknown as HappyWindow).happyDOM.setURL("https://dispatch.example/issues/A-1");
        withHTMLElementGlobal(() =>
          pasteHtml(
            view,
            `<p>see <a href="${href}" data-dispatch-href="${written}">the file</a></p>`
          )
        );
        expect(handle.getMarkdown()).toBe(`see [the file](${kept})\n`);
      },
      { nativeLinkPath: (address) => (address === "/old/file" ? "/files/1" : undefined) }
    );
  });
}

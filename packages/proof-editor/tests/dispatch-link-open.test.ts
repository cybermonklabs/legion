import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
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

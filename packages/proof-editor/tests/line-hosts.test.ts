import { expect, test } from "bun:test";
import type { LineHost } from "../src/lib";
import { withMarksEditor } from "./marks-editor";

const address = "dispatch://issues?label=verified";
const markdown = [
  "Before",
  address,
  `<${address}>`,
  `See ${address} here.`,
  `[Named link](${address})`,
  `**${address}**`,
  `> ${address}`,
  `\`${address}\``,
].join("\n\n");

test("standalone editor widgets preserve the query text and keep their events out of the editor", async () => {
  await withMarksEditor(markdown, ({ handle, view }) => {
    const original = view.state.doc;
    const originalMarkdown = handle.getMarkdown();
    const reported: (readonly LineHost[])[] = [];
    handle.setLineHosts({
      accepts: (source) => source === address,
      changed: (hosts) => reported.push(hosts),
    });
    expect(view.state.doc.eq(original)).toBe(true);
    expect(handle.getMarkdown()).toBe(originalMarkdown);
    const hosts = reported.at(-1) ?? [];
    expect(hosts.map(({ source }) => source)).toEqual([address, address]);
    const [first, second] = hosts;
    if (first === undefined || second === undefined)
      throw new Error("the two source paragraphs have no hosts");
    expect(first.element).not.toBe(second.element);
    expect(first.element.previousElementSibling?.textContent).toBe(address);
    expect(second.element.previousElementSibling?.textContent).toBe(address);
    expect(first.element.contentEditable).toBe("false");
    view.dispatch(view.state.tr.insertText(" edited", 7));
    expect(view.dom.querySelector("[data-line-host]")).toBe(first.element);
    expect(reported).toHaveLength(1);

    let editorKeys = 0;
    view.setProps({
      handleDOMEvents: {
        keydown: () => {
          editorKeys += 1;
          return true;
        },
      },
    });
    const button = first.element.ownerDocument.createElement("button");
    first.element.append(button);
    const key = () => new window.KeyboardEvent("keydown", { bubbles: true, key: "Enter" });
    const paragraph = view.dom.querySelector("p");
    if (paragraph === null) throw new Error("the editor has no control paragraph");
    paragraph.dispatchEvent(key());
    expect(editorKeys).toBe(1);
    button.dispatchEvent(key());
    expect(editorKeys).toBe(1);
    const edited = view.state.doc;
    handle.setLineHosts(null);
    expect(view.dom.querySelector("[data-line-host]")).toBeNull();
    expect(view.state.doc.eq(edited)).toBe(true);
  });
});

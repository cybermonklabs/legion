import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { OUTLINE_HIDDEN_ATTR } from "../src/fold-anchor";
import { toggleFold } from "../src/outliner-folds";
import { withMarksEditor } from "./marks-editor";

const address = "dispatch://issues?label=verified";
const markdown = ["Before", "# Heading", "Body", address, "# Next", address, "After"].join("\n\n");
const lineHosts = { accepts: (source: string) => source === address, changed: () => {} };

function headingIn(view: EditorView): number {
  let heading = -1;
  view.state.doc.forEach((node, pos) => {
    if (node.type.name === "heading" && node.textContent === "Heading") heading = pos;
  });
  return heading;
}

function portalHosts(view: EditorView) {
  return [...view.dom.querySelectorAll("[data-line-host]")];
}

test("a collapsed heading hides the host of a line under it, and opens it again", async () => {
  await withMarksEditor(markdown, ({ handle, view }) => {
    handle.setLineHosts(lineHosts);
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 2)));
    const heading = headingIn(view);
    const marked = () => portalHosts(view).map((host) => host.hasAttribute(OUTLINE_HIDDEN_ATTR));
    const hidden = () => portalHosts(view).map((host) => host.getAttribute("hidden"));
    const paragraphs = () =>
      [...view.dom.querySelectorAll("p")]
        .filter((line) => line.textContent === address)
        .map((line) => line.hasAttribute(OUTLINE_HIDDEN_ATTR));
    expect(paragraphs()).toEqual([false, false]);
    expect(marked()).toEqual([false, false]);
    expect(hidden()).toEqual([null, null]);
    const [inside, outside] = portalHosts(view);
    expect(toggleFold(view, heading)).toBe(true);
    expect(paragraphs()).toEqual([true, false]);
    expect(hidden()).toEqual(["", null]);
    expect(marked()).toEqual([true, false]);
    view.dispatch(view.state.tr.insertText(" has enough extra text to move the folded section", 2));
    expect(hidden()).toEqual(["", null]);
    expect(toggleFold(view, headingIn(view))).toBe(true);
    expect(marked()).toEqual([false, false]);
    expect(hidden()).toEqual([null, null]);
    const reopened = portalHosts(view);
    expect(reopened[0]).toBe(inside);
    expect(reopened[1]).toBe(outside);
  });
});

test("a host first attached inside an already collapsed heading starts hidden", async () => {
  await withMarksEditor(markdown, ({ handle, view }) => {
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 2)));
    const heading = headingIn(view);
    expect(toggleFold(view, heading)).toBe(true);
    const reported: (string | null)[][] = [];
    handle.setLineHosts({
      ...lineHosts,
      changed: (hosts) => reported.push(hosts.map(({ element }) => element.getAttribute("hidden"))),
    });
    expect(reported).toEqual([["", null]]);
    expect(toggleFold(view, heading)).toBe(true);
    expect(portalHosts(view).map((host) => host.getAttribute("hidden"))).toEqual([null, null]);
    expect(reported).toEqual([["", null]]);
  });
});

import { expect, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import { typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import { withTwoEditors } from "./two-editors";

/** Each letter of view's document with the name that it carries. */
function writers(view: EditorView): [letter: string, by: string | undefined][] {
  const found: [string, string | undefined][] = [];
  view.state.doc.descendants((node) => {
    const by = node.marks.find((mark) => mark.type.name === "proofAuthored")?.attrs.by;
    for (const letter of node.text ?? "") found.push([letter, by]);
  });
  return found;
}

test("what two people write in one line carries the name of each", async () => {
  await withTwoEditors("", ({ alice, bob, sync }) => {
    typeText(alice, "a");
    sync();
    placeCaret(bob, 2);
    typeText(bob, "b");
    sync();
    placeCaret(alice, 3);
    typeText(alice, "c");
    sync();
    for (const page of [alice, bob])
      expect(writers(page)).toEqual([
        ["a", "human:alice"],
        ["b", "human:bob"],
        ["c", "human:alice"],
      ]);
  });
});

test("one person with the document open in two windows writes under one name in both", async () => {
  await withTwoEditors(
    "",
    ({ alice, bob: secondWindow, sync }) => {
      typeText(alice, "a");
      sync();
      placeCaret(secondWindow, 2);
      typeText(secondWindow, "b");
      sync();
      for (const page of [alice, secondWindow])
        expect(writers(page)).toEqual([
          ["a", "human:alice"],
          ["b", "human:alice"],
        ]);
    },
    { observerAccess: "read", onePerson: true }
  );
});

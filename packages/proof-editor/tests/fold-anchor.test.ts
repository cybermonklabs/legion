import { expect, test } from "bun:test";
import { foldAnchor, OUTLINE_HIDDEN_ATTR } from "../src/fold-anchor";
import { withDomWindow } from "./dom-window";

/** A document as the outliner draws it with three folds closed: a list item's fold hides the
 *  items after the first, one of which holds a list hidden by its own item's fold, and a heading's
 *  fold hides its section. Each block and mark span carries an ID unique in the document. */
const DRAWN = `
  <p data-block-id="open"><span data-id="mark">Open</span></p>
  <ul data-block-id="list">
    <li data-block-id="first">First</li>
    <li data-block-id="outer" ${OUTLINE_HIDDEN_ATTR} hidden="until-found">
      <p data-block-id="inside"><span data-id="hidden-mark">Inside</span></p>
      <ul data-block-id="inner" ${OUTLINE_HIDDEN_ATTR} hidden="until-found">
        <li data-block-id="nested"><p data-block-id="nested-text">Nested</p></li>
      </ul>
    </li>
  </ul>
  <h2 data-block-id="heading">Heading</h2>
  <p data-block-id="section" ${OUTLINE_HIDDEN_ATTR} hidden="until-found">Section</p>
  <p data-block-id="after">After</p>
`;

/** The ID of the anchor of each of `ids`, read in `DRAWN` drawn in a page of its own. */
function anchorsOf(ids: readonly string[]): Promise<(string | null)[]> {
  return withDomWindow((window) => {
    const document = window.document as unknown as Document;
    const root = document.body.appendChild(document.createElement("div"));
    root.innerHTML = DRAWN;
    return ids.map((id) => {
      const element = root.querySelector(`[data-block-id="${id}"], [data-id="${id}"]`);
      if (element === null) throw new Error(`the drawn document holds no ${id}`);
      const anchor = foldAnchor(element);
      return anchor.getAttribute("data-block-id") ?? anchor.getAttribute("data-id");
    });
  });
}

test("an element outside any fold is its own anchor", async () => {
  const ids = ["open", "mark", "list", "first", "heading", "after"];
  expect(await anchorsOf(ids)).toEqual(ids);
});

test("a block inside a hidden block anchors to that hidden block", async () => {
  expect(await anchorsOf(["inside", "hidden-mark"])).toEqual(["outer", "outer"]);
});

test("a block inside a hidden block nested in another anchors to the outermost hidden block", async () => {
  expect(await anchorsOf(["inner", "nested", "nested-text"])).toEqual(["outer", "outer", "outer"]);
});

test("a hidden block that no other hidden block encloses is its own anchor", async () => {
  expect(await anchorsOf(["outer", "section"])).toEqual(["outer", "section"]);
});

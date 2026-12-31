import { expect, test } from "bun:test";

import { type Room, withTwoEditors } from "./two-editors";

test("a code word that becomes the same word in bold in one step is written as bold", async () => {
  await withTwoEditors("Say `ab` now.\n", ({ alice, bob, sync }: Room) => {
    const from = 5;
    const { inlineCode, strong } = alice.state.schema.marks;
    if (inlineCode === undefined || strong === undefined) {
      throw new Error("the schema lacks code or bold");
    }
    const marks = (view: Room["alice"]) =>
      view.state.doc.nodeAt(from)?.marks.map(({ type }) => type.name);
    expect(marks(alice)).toEqual(["inlineCode"]);

    const bold = alice.state.tr.removeMark(from, from + 2, inlineCode);
    alice.dispatch(bold.addMark(from, from + 2, strong.create()));
    sync();

    expect(marks(alice)).toEqual(["strong"]);
    expect(marks(bob)).toEqual(["strong"]);
  });
});

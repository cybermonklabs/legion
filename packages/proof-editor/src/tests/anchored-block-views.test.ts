import { expect, test } from "bun:test";
import { withMarksEditor } from "../../tests/marks-editor";
import { type AnchoredBlockHost, createAnchoredBlockViews } from "../typed-block-views";

for (const next of ["second", undefined, "missing"] as const) {
  test(`a live editor moves its anchored slot to ${next ?? "no block"} without another build`, async () => {
    await withMarksEditor("First block\n\nSecond block\n\nUnrelated block", ({ handle, view }) => {
      const first = String(view.state.doc.child(0).attrs.blockId);
      const second = String(view.state.doc.child(1).attrs.blockId);
      const current: {
        move?: (blockId: string | undefined) => void;
        host?: AnchoredBlockHost;
      } = {};
      const anchored = createAnchoredBlockViews(view, {
        blockId: first,
        onHostChange: (nextHost) => {
          current.host = nextHost;
        },
        onReady: (setBlockId) => {
          current.move = setBlockId;
        },
      });
      view.setProps({
        nodeViews: { ...view.props.nodeViews, paragraph: anchored.nodeView },
        plugins: [...(view.props.plugins ?? []), anchored.plugin],
      });
      const slot = current.host?.slot;
      const key = current.host?.key;
      if (slot === undefined || current.move === undefined) {
        throw new Error("no anchored slot or mover");
      }
      const thread = view.dom.ownerDocument.createElement("textarea");
      thread.value = "Unsent reply";
      slot.append(thread);
      const editorDOM = view.dom;
      const unrelated = view.dom.querySelectorAll("p")[2];
      expect(slot.previousElementSibling?.getAttribute("data-block-id")).toBe(first);

      current.move(next === "second" ? second : next);

      expect(handle.view).toBe(view);
      expect(view.dom).toBe(editorDOM);
      expect(view.isDestroyed).toBe(false);
      expect(view.dom.querySelectorAll("p")[2]).toBe(unrelated);
      if (next === "second") {
        expect(current.host?.slot).toBe(slot);
        expect(current.host?.key).toBe(key);
        expect(slot.previousElementSibling?.getAttribute("data-block-id")).toBe(second);
        expect(view.dom.querySelectorAll("[data-dispatch-thread-slot]")).toHaveLength(1);
        expect(slot.firstElementChild).toBe(thread);
        expect(thread.value).toBe("Unsent reply");
      } else {
        expect(current.host).toBeUndefined();
        expect(view.dom.querySelector("[data-dispatch-thread-slot]")).toBeNull();
      }
      expect(view.state.doc.textContent).toBe("First blockSecond blockUnrelated block");
    });
  });
}

// The block that gains the slot takes it as it is drawn, so the move places the slot nowhere
// again: placing it in the frame it already stands last in would change nothing on the page.
test("a live editor's move places its anchored slot in the new block's frame once", async () => {
  await withMarksEditor("First block\n\nSecond block", ({ view }) => {
    const first = String(view.state.doc.child(0).attrs.blockId);
    const second = String(view.state.doc.child(1).attrs.blockId);
    const current: {
      move?: (blockId: string | undefined) => void;
      host?: AnchoredBlockHost;
    } = {};
    const anchored = createAnchoredBlockViews(view, {
      blockId: first,
      onHostChange: (nextHost) => {
        current.host = nextHost;
      },
      onReady: (setBlockId) => {
        current.move = setBlockId;
      },
    });
    view.setProps({
      nodeViews: { ...view.props.nodeViews, paragraph: anchored.nodeView },
      plugins: [...(view.props.plugins ?? []), anchored.plugin],
    });
    const slot = current.host?.slot;
    const window = view.dom.ownerDocument.defaultView;
    if (slot === undefined || current.move === undefined || window === null) {
      throw new Error("no anchored slot, mover or window");
    }
    const watch = new window.MutationObserver(() => {});
    watch.observe(view.dom, { childList: true, subtree: true });

    current.move(second);

    const records = watch.takeRecords();
    watch.disconnect();
    expect(slot.previousElementSibling?.getAttribute("data-block-id")).toBe(second);
    expect(records.filter((record) => [...record.addedNodes].includes(slot)).length).toBe(0);
  });
});

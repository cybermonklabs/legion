import { expect, test } from "bun:test";
import { toMarkdown } from "mdast-util-to-markdown";

import { hardBreakHandlers } from "../src/hard-break-before-html";
import { createHeadlessProof } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

for (const [container, seed] of [
  ["paragraph", "Zed\n"],
  ["quote", "> Zed\n"],
  ["list item", "- Zed\n"],
] as const) {
  for (const words of ["Zed", ""]) {
    test(`a ${container} with ${JSON.stringify(words)} loses its final two breaks`, async () => {
      const engine = await createHeadlessProof();
      await withMarksEditor(
        seed,
        ({ handle, view }) => {
          let at = -1;
          view.state.doc.descendants((node, pos) => {
            if (node.isText && node.text === "Zed") at = pos;
          });
          expect(at).toBeGreaterThanOrEqual(0);
          if (words === "") view.dispatch(view.state.tr.delete(at, at + 3));
          const liveWithoutBreaks = handle.getMarkdown();
          const withoutBreaks = engine.schema.nodeFromJSON(view.state.doc.toJSON());
          const headlessWithoutBreaks = engine.serializeMarkdown(withoutBreaks);

          // An imported or collaborative document can contain this valid paragraph. Two
          // Shift+Enter key presses are not a substitute: the second press splits the paragraph.
          view.dispatch(
            view.state.tr.insert(at + words.length, [
              view.state.schema.nodes.hardbreak.create({ isInline: false }),
              view.state.schema.nodes.hardbreak.create({ isInline: false }),
            ])
          );
          let suffix: string[] = [];
          view.state.doc.descendants((node) => {
            if (node.type.name === "paragraph") {
              suffix = node.content.content.map((child) => child.type.name);
            }
          });
          expect(suffix).toEqual(
            words === "" ? ["hardbreak", "hardbreak"] : ["text", "hardbreak", "hardbreak"]
          );

          const withBreaks = engine.schema.nodeFromJSON(view.state.doc.toJSON());
          const writings = [
            [handle.getMarkdown(), liveWithoutBreaks],
            [engine.serializeMarkdown(withBreaks), headlessWithoutBreaks],
          ];
          expect(writings.map(([saved]) => engine.parseMarkdown(saved).textContent)).toEqual([
            words,
            words,
          ]);
          expect(writings.map(([saved]) => saved)).toEqual([
            liveWithoutBreaks,
            headlessWithoutBreaks,
          ]);
        },
        { proofMarks: false }
      );
    });
  }
}

for (const type of ["paragraph", "heading"] as const) {
  test(`a ${type}'s final break run is read once before writing`, async () => {
    const engine = await createHeadlessProof();
    const handlers = hardBreakHandlers((markdown) =>
      engine.parseSyntax(markdown, "space", "refuse", "none")
    );
    const count = 2_000;
    let reads = 0;
    const children = [
      { type: "text" as const, value: "Zed" },
      ...Array.from({ length: count }, () => ({
        get type() {
          reads++;
          return "break" as const;
        },
      })),
    ];
    const block = type === "paragraph" ? { type, children } : { type, depth: 2 as const, children };
    expect(toMarkdown({ type: "root", children: [block] }, { handlers })).toBe(
      type === "paragraph" ? "Zed\n" : "## Zed\n"
    );
    expect(reads).toBe(count);
  });
}

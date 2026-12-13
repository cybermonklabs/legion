import { expect, test } from "bun:test";
import remarkGfm from "remark-gfm";
import remarkInlineLinks from "remark-inline-links";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { remarkInlineLinksWithSource } from "../src/reference-source.js";

type Node = {
  type: string;
  children?: Node[];
  position?: object;
  data?: object;
};

function nodes(tree: Node): Node[] {
  const found: Node[] = [];
  const walk = (node: Node) => {
    found.push(node);
    for (const child of node.children ?? []) walk(child);
  };
  walk(tree);
  return found;
}

for (const row of [
  {
    name: "a link inside image alt",
    source: "![a [nested][inner]][outer]\n\n[inner]: https://inner.test\n[outer]: pic.png\n",
    count: 1,
  },
  {
    name: "an image reference inside a reference link",
    source: "[![alt][pic]][link]\n\n[pic]: pic.png\n[link]: https://target.test\n",
    count: 2,
  },
  {
    name: "references inside a table cell",
    source: "| head |\n| - |\n| [same][r] and [same][r] |\n\n[r]: https://first.test\n",
    count: 2,
  },
  {
    name: "a reference inside a footnote definition",
    source: "[^n]: [same][r]\n\nCall[^n].\n\n[r]: https://first.test\n",
    count: 1,
  },
  {
    name: "duplicate definitions and repeated identical siblings",
    source: "[same][r] [same][r] ![same][r]\n\n[r]: https://first.test\n[r]: https://second.test\n",
    count: 3,
  },
]) {
  test(`reference metadata survives ${row.name}`, () => {
    const tree = unified().use(remarkParse).use(remarkGfm).parse(row.source);
    const originals = nodes(tree).filter(
      (node) => node.type === "linkReference" || node.type === "imageReference"
    );
    expect(originals.length).toBe(row.count);
    for (const [index, node] of originals.entries()) node.data = { sourceTag: index };
    const expected = structuredClone(tree);
    remarkInlineLinks()(expected);
    remarkInlineLinksWithSource()(tree);
    const replaced = nodes(tree).filter((node) => node.type === "link" || node.type === "image");
    const ordinary = nodes(expected).filter(
      (node) => node.type === "link" || node.type === "image"
    );
    expect(replaced.length).toBe(originals.length);
    for (const [index, node] of replaced.entries()) {
      const source = originals[index];
      expect(node.position).toBe(source.position);
      expect(node.data).toBe(source.data);
      ordinary[index].position = source.position;
      ordinary[index].data = source.data;
    }
    expect(tree).toEqual(expected);
  });
}

test("a reference with no definition stays the same node with its own metadata", () => {
  const reference = {
    type: "linkReference" as const,
    identifier: "missing",
    label: "missing",
    referenceType: "full" as const,
    children: [{ type: "text" as const, value: "same" }],
    position: {
      start: { line: 1, column: 1, offset: 0 },
      end: { line: 1, column: 16, offset: 15 },
    },
    data: { sourceTag: "unresolved" },
  };
  const tree = {
    type: "root" as const,
    children: [{ type: "paragraph" as const, children: [reference] }],
  };
  const expected = structuredClone(tree);
  remarkInlineLinksWithSource()(tree);
  expect(tree).toEqual(expected);
  expect(nodes(tree).find((node) => node.type === "linkReference")).toBe(reference);
});

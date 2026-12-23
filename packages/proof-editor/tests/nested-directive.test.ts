import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { BlockSchema } from "../src/block-schema.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import {
  type CostShape,
  measuredRowCeilingMs,
  parsedWithinCostBounds,
  refusalWithinCostBounds,
} from "./cpu-time";

const serverBlockSchema: BlockSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);

const maxNesting = 32;

type DirectiveBody = CostShape & {
  expectDoc: (doc: ProseMirrorNode) => void;
  refusedInDefaultMode: RegExp;
};

const lineCharsPerOpener = 21_000 / 2_000;

const bodies: DirectiveBody[] = [
  {
    name: "2,000 nested unclosed openers then a long line",
    grow: (size) => ":::a\n".repeat(size) + "x".repeat(Math.round(size * lineCharsPerOpener)),
    full: 2_000,
    expectDoc: (doc) => {
      expect(doc.childCount).toBe(33);
      expect(doc.textContent.length).toBe(30_968);
    },
    refusedInDefaultMode: /line 33\b/,
  },
  {
    name: "1,000 nested openers then 1,000 closing lines",
    grow: (size) => ":::a\n".repeat(size) + ":::\n".repeat(size),
    full: 1_000,
    expectDoc: (doc) => {
      expect(doc.childCount).toBe(35);
      expect(doc.textContent.length).toBe(8_965);
    },
    refusedInDefaultMode: /line 33\b/,
  },
];

function nestedCallouts(depth: number): string {
  const lines: string[] = [];
  for (let level = 1; level <= depth; level++) {
    lines.push(`${":".repeat(3 + depth - level)}callout{}`);
  }
  lines.push("a");
  for (let level = depth; level >= 1; level--) lines.push(":".repeat(3 + depth - level));
  return `${lines.join("\n")}\n`;
}

function calloutDepth(node: ProseMirrorNode): number {
  let deepest = 0;
  node.forEach((child) => {
    deepest = Math.max(deepest, calloutDepth(child));
  });
  return node.type.name === "callout" ? deepest + 1 : deepest;
}

function innermostCallout(node: ProseMirrorNode): ProseMirrorNode | undefined {
  let found: ProseMirrorNode | undefined;
  node.forEach((child) => {
    if (found === undefined && child.type.name === "callout") {
      found = innermostCallout(child) ?? child;
    }
  });
  return found;
}

async function readOnlyProof() {
  return createHeadlessProof({ blockSchema: serverBlockSchema, readOnly: true });
}

async function defaultProof() {
  return createHeadlessProof({ blockSchema: serverBlockSchema });
}

test("read-only draws the 33rd nested opener and every line after it as text", async () => {
  const lines: string[] = [];
  for (let level = 1; level <= maxNesting + 1; level++) {
    lines.push(":::callout{}", `level ${level} words`, "");
  }
  lines.push("after the openers", "", "the last line");
  const doc = (await readOnlyProof()).parseMarkdown(lines.join("\n"));

  expect(calloutDepth(doc)).toBe(maxNesting);
  const innermost = innermostCallout(doc);
  expect(innermost).toBeDefined();
  innermost?.forEach((child) => {
    expect(child.type.name).toBe("paragraph");
  });
  for (const line of lines.slice(maxNesting * 3).filter((line) => line !== "")) {
    expect(innermost?.textContent).toContain(line);
  }
  for (let level = 1; level <= maxNesting + 1; level++) {
    expect(doc.textContent).toContain(`level ${level} words`);
  }
});

test("read-only nests 32 callouts as 32 typed blocks", async () => {
  const doc = (await readOnlyProof()).parseMarkdown(nestedCallouts(maxNesting));
  expect(calloutDepth(doc)).toBe(maxNesting);
  expect(innermostCallout(doc)?.textContent).toBe("a");
  expect(doc.textContent).not.toContain(":::");
});

test("the default mode nests 32 callouts as 32 typed blocks", async () => {
  const doc = (await defaultProof()).parseMarkdown(nestedCallouts(maxNesting));
  expect(calloutDepth(doc)).toBe(maxNesting);
  expect(innermostCallout(doc)?.textContent).toBe("a");
  expect(doc.textContent).not.toContain(":::");
});

test("the default mode refuses a 33rd nested callout, naming its line", async () => {
  const proof = await defaultProof();
  const markdown = nestedCallouts(maxNesting + 1);
  const parse = () => {
    proof.parseMarkdown(markdown);
  };
  expect(parse).toThrow(/line 33\b/);
  expect(parse).toThrow(/32/);
});

for (const body of bodies) {
  test(
    `read-only parses ${body.name} at a cost proportional to its length`,
    async () => {
      const proof = await readOnlyProof();
      const doc = parsedWithinCostBounds(
        `the read-only engine's parse of ${body.name}`,
        body,
        (input) => proof.parseMarkdown(input)
      );
      body.expectDoc(doc);
    },
    measuredRowCeilingMs
  );

  test(
    `the default mode refuses ${body.name} at a cost proportional to its length`,
    async () => {
      const proof = await defaultProof();
      refusalWithinCostBounds(
        `the default mode's refusal of ${body.name}`,
        body,
        (input) => proof.parseMarkdown(input),
        body.refusedInDefaultMode
      );
    },
    measuredRowCeilingMs
  );
}

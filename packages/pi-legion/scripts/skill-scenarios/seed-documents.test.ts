import { expect, test } from "bun:test";
import { capturedSeedDocuments } from "./seed-documents";

const node = "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10";

function captured(plan: string) {
  return capturedSeedDocuments({
    project: { key: "DEMO", name: "Demo" },
    issues: [
      {
        key: "DEMO-1",
        title: "Plan the work",
        status: "open",
        spec: ":::requirement{#r1}\nA requirement.\n:::\n",
        documents: [{ name: "plan.md", markdown: plan }],
        handoffs: [],
      },
    ],
    comments: [],
  });
}

test("a captured plan task's serves names a requirement of a conversation tree beside a requirement block, and only the block is a document's pointer", () => {
  const documents = captured(
    `:::plan_task{#t1 serves="dispatch://DEMO-1/spec#b-r1 ${node}"}\nDo the work.\n:::\n`
  );
  expect(documents.get("DEMO-1/plan-md")?.pointers.map((pointer) => pointer.ref)).toEqual([
    "dispatch://DEMO-1/spec#b-r1",
  ]);
});

test("a captured check's serves that names a requirement of a conversation tree is one Dispatch refuses", () => {
  expect(() => captured(`:::check{#c1 serves="${node}"}\nIt holds.\n:::\n`)).toThrow(node);
});

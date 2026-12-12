import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import type { JSONNode } from "./engine.ts";

const tree: JSONNode = {
  type: "doc",
  content: [
    {
      type: "bullet_list",
      content: [
        {
          type: "list_item",
          content: [{ type: "paragraph", content: [{ type: "text", text: "a" }] }],
        },
      ],
    },
  ],
};
const block = (ID: string, Type: string, From: number, To: number) => ({ ID, Type, From, To });
const pmdoc = (offsets: unknown[] | null) => ({ value: { offsets, same_markdown: true } });

/** Each case: the base's and the engine's writing and offsets. */
const CASES: Record<string, { base: [string, unknown]; engine: [string, unknown] }> = {
  // Each side's offsets index its own bytes, which differ: not comparable.
  "differing-writings": {
    base: ["- a\n", pmdoc([block("parity-minted-000001", "bullet_list", 0, 4)])],
    engine: [
      "* a\n",
      {
        value: [
          block("engine-minted-000001", "bullet_list", 0, 3),
          block("engine-minted-000002", "list_item", 0, 3),
        ],
      },
    ],
  },
  // The same bytes, and the engine ends the paragraph a byte early: a difference.
  "same-writing-moved": {
    base: [
      "- a\n",
      pmdoc([
        block("parity-minted-000001", "bullet_list", 0, 4),
        block("parity-minted-000003", "paragraph", 2, 4),
      ]),
    ],
    engine: [
      "- a\n",
      {
        value: [
          block("engine-minted-000001", "bullet_list", 0, 4),
          block("engine-minted-000002", "list_item", 0, 4),
          block("engine-minted-000003", "paragraph", 2, 3),
        ],
      },
    ],
  },
  // The same bytes and spans; the engine also identifies the list item, which pmdoc never does.
  "same-writing-list-item": {
    base: [
      "- a\n",
      pmdoc([
        block("parity-minted-000001", "bullet_list", 0, 4),
        block("parity-minted-000003", "paragraph", 2, 4),
      ]),
    ],
    engine: [
      "- a\n",
      {
        value: [
          block("engine-minted-000001", "bullet_list", 0, 4),
          block("engine-minted-000002", "list_item", 0, 4),
          block("engine-minted-000003", "paragraph", 2, 4),
        ],
      },
    ],
  },
  // pmdoc answers null for a writing that identifies no block, the engine an empty list.
  "no-identified-block": { base: ["- a\n", pmdoc(null)], engine: ["- a\n", { value: [] }] },
};

test("stage 1 counts an offset difference only between identical writings", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-write-offsets."));
  try {
    const source = "fixture:write-offsets";
    const rows: Record<string, unknown[]> = { inputs: [], reference: [], candidate: [] };
    for (const [id, { base, engine }] of Object.entries(CASES)) {
      rows.inputs.push({ id, source, tree });
      for (const [name, [markdown, offsets]] of [
        ["reference", base],
        ["candidate", engine],
      ] as const) {
        rows[name].push({
          id,
          source,
          write: { markdown, facts: { offsets }, read_back: { tree }, rewrites_same: true },
        });
      }
    }
    for (const [name, records] of Object.entries(rows)) {
      writeFileSync(
        join(scratch, `${name}.jsonl`),
        records.map((row) => JSON.stringify(row)).join("\n")
      );
    }
    const report = join(scratch, "report.jsonl");
    const run = Bun.spawnSync(
      [
        "bun",
        join(import.meta.dir, "compare.ts"),
        "--stage",
        "1",
        "--root",
        resolve(import.meta.dir, "../.."),
        "--inputs",
        join(scratch, "inputs.jsonl"),
        "--reference",
        join(scratch, "reference.jsonl"),
        "--candidate",
        join(scratch, "candidate.jsonl"),
        "--report",
        report,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    expect(run.exitCode).toBe(0);
    const offsets = readFileSync(report, "utf8")
      .split("\n")
      .filter((line) => line.trim() !== "")
      .map((line) => JSON.parse(line))
      .filter((row) => row.field === "write:offsets");
    expect(offsets.map((row) => [row.id, row.kind])).toEqual([["same-writing-moved", "c"]]);
    expect(run.stdout.toString()).toContain("fixture:write-offsets\twrite:offsets\t0\t0\t1\t0\t1");
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});

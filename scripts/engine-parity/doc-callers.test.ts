import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { closedField } from "./closed.ts";

const root = resolve(import.meta.dir, "../..");
const scratch = temporaryDirectory("parity-doc-callers");
const tree = (text: string) => ({ type: "doc", content: [{ type: "paragraph", content: [{ type: "text", text }] }] });
const scenarios = ["rebuild_tree", "rebuild_markdown", "approval_carry"] as const;

test("each controlled caller compares both builds and counts each literal family separately", () => {
  const jsonl = (name: string, rows: unknown[]) => {
    const path = join(scratch, name);
    writeFileSync(path, rows.map((row) => JSON.stringify(row)).join("\n") + "\n");
    return path;
  };
  const inputs = ["proof", "dispatch"].map((family) => ({
    id: `private-${family}`, source: "production:comment",
    md: `Before <span data-${family}="${family === "proof" ? "authored" : "ask"}">Secretquokka</span> after.\n`,
  }));
  const records = inputs.map((input) => ({ id: input.id, reads: { parse: { tree: {
    type: "doc", content: [{ type: "paragraph", content: [
      { type: "html", attrs: { value: `<span data-${input.id.endsWith("proof") ? 'proof="authored"' : 'dispatch="ask"'}>` } },
      { type: "text", text: "Secretquokka" }, { type: "html", attrs: { value: "</span>" } },
    ] }],
  } } } }));
  const base = inputs.map(({ id }) => ({ id,
    rebuild_tree: { tree: tree("Secretquokka") },
    rebuild_markdown: { value: "Secretquokka\n" },
    approval_carry: { value: { carried: true, state: "approved", kind: "person", origin: 1 } },
  }));
  for (const changed of [undefined, ...scenarios]) {
    const head = structuredClone(base);
    if (changed === "rebuild_tree") for (const row of head) row.rebuild_tree.tree = tree("Changedquokka");
    if (changed === "rebuild_markdown") for (const row of head) row.rebuild_markdown.value = "Changedquokka\n";
    if (changed === "approval_carry") for (const row of head) row.approval_carry.value.carried = false;
    const run = Bun.spawnSync(["bun", process.env.ENGINE_PARITY_COMPARE ?? join(import.meta.dir, "compare.ts"),
      "--stage", "2", "--root", root, "--counts-only",
      "--inputs", jsonl("inputs.jsonl", inputs), "--reference", jsonl("base.jsonl", records),
      "--candidate", jsonl("head.jsonl", records), "--browser", jsonl("browser.jsonl", records),
      "--docs-reference", jsonl("base-docs.jsonl", base), "--docs-candidate", jsonl("head-docs.jsonl", head),
    ], { stdout: "pipe", stderr: "pipe" });
    expect(run.exitCode, run.stderr.toString()).toBe(0);
    const output = run.stdout.toString();
    for (const family of ["data-proof-literal", "data-dispatch-literal"]) {
      const section = output.split(`${family}: controlled-scenario caller outcomes`)[1]?.split("\n\n")[0];
      expect(section).toBeDefined();
      for (const field of scenarios) expect(section).toContain(`production:comment\tcontrolled:${field}\t${changed === field ? "c" : "equal"}\t1`);
    }
    for (const secret of ["Secretquokka", "Changedquokka", "private-proof", "private-dispatch"]) expect(output).not.toContain(secret);
  }
});

test("controlled caller fields refuse names outside their fixed vocabulary", () => {
  for (const field of scenarios) expect(closedField(`controlled:${field}`)).toBe(`controlled:${field}`);
  expect(closedField("controlled:secretquokka")).toBe("other");
});

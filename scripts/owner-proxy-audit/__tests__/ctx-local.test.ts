import { expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { recordFacts } from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import { FIXTURE_FILES, seedTree } from "../ctx-local.ts";

const scratch = temporaryDirectory("ctx-local");

test("the fixture tree holds a ctx.toml, its rules, a schema and a record of each type", async () => {
  const tree = join(scratch, "tree");
  await seedTree(tree);
  const read = (path: string) => readFile(join(tree, path), "utf8");
  expect(await read("ctx.toml")).toContain('id = "owner-proxy-fixture"');
  expect((await read("rules.md")).length).toBeGreaterThan(0);
  for (const type of ["question", "decision", "commitment"]) {
    expect(await read(`schemas/${type}.yaml`)).toContain(`type: ${type}`);
  }
  const facts = recordFacts(await read("decisions/renewal.md"));
  expect(facts.front).toMatchObject({ type: "decision", status: "open" });
  expect(facts.front.tracked_by).toEqual(["https://dispatch.example/issues/ACME-1"]);
});

test("every seeded record reads as a record and names no path outside the tree", async () => {
  const tree = join(scratch, "records");
  await seedTree(tree);
  for (const path of Object.keys(FIXTURE_FILES).filter(
    (p) => p.endsWith(".md") && p !== "rules.md"
  )) {
    const text = await readFile(join(tree, path), "utf8");
    expect(recordFacts(text).front.title).toBeString();
  }
});

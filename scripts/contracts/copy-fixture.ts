import { expect } from "bun:test";
import { rmSync } from "node:fs";
import { bun, command, type FixtureSuite, type Ran, write } from "./fixture";

export const DOCUMENT = "schemas/widget.schema.json";
export const ENTRY = "contracts/register/fixture-schema.yaml";
export const COPIED = "planted/copy.ts";
export const KEPT_NAME = "planted/askgate-core.ts";
export const KEPT_MATCH = "planted/release_names.go";
export const COMMIT = "1234567890abcdef1234567890abcdef12345678";

export const widget = {
  type: "object",
  properties: { wa: { type: "string" }, wb: { $ref: "#/$defs/Scalar" }, wc: { type: "string" } },
  required: ["wa"],
};
export const gadget = {
  type: "object",
  properties: { kind: { type: "string" }, name: { type: "string" }, value: { type: "string" } },
};
export const novel = {
  type: "object",
  properties: { na: { type: "string" }, nb: { type: "string" }, nc: { type: "string" } },
  required: ["na"],
};
export type Schemas = Record<string, unknown>;
export function documentAt(root: string, defs: Schemas, path = DOCUMENT) {
  write(
    root,
    path,
    `${JSON.stringify({ $schema: "https://json-schema.org/draft/2020-12/schema", $defs: { Scalar: { type: "string" }, ...defs } }, null, 2)}\n`
  );
}
export function registerAt(
  root: string,
  lists = "copies: []\n",
  id = "fixture-schema",
  document = DOCUMENT
) {
  write(
    root,
    `contracts/register/${id}.yaml`,
    `id: ${id}
family: fixture
owner: fixture
release: [fixture-v]
baseline_path: {none: "a test fixture"}
source: {symbol: ${document}#CopyFixtureDocument, paths: [${document}]}
writers: [{path: ${document}, releases: [fixture-v]}]
readers: [{path: ${document}, releases: [fixture-v]}]
compatibility: {none: "a test fixture"}
${lists}`
  );
}
export const copy = (path = COPIED, symbol = "Copied", schema = "Widget", at?: string) =>
  `{path: ${JSON.stringify(path)}, symbol: ${JSON.stringify(symbol)}, schema: ${schema}, child: fixture-cut${at === undefined ? "" : `, at: ${JSON.stringify(at)}`}}`;
export const copied =
  'import { z } from "zod";\nexport const Copied = z.object({ wa: z.string() });\n';
export const released =
  'package planted\n\ntype ReleasedName struct {\n Kind string `json:"kind"`\n Name string `json:"name"`\n Value string `json:"value"`\n}\n';
export const fullLists = `copies:\n  - ${copy()}\nkept_names:\n  - {path: ${KEPT_NAME}, symbol: Widget, reason: another concept}\nkept_matches:\n  - {path: ${KEPT_MATCH}, symbol: ReleasedName, schema: Gadget, reason: another contract, frozen_reader: {release: fixture-v1, provenance: {commit: ${COMMIT}}}}\n`;

/** A generated tree with a real Git base; each row changes its own copy. */
export function treeWith(
  suite: FixtureSuite,
  lists = "copies: []\n",
  files: Record<string, string> = {},
  defs: Schemas = { Widget: widget, Gadget: gadget }
): string {
  const root = suite.copy();
  documentAt(root, defs);
  registerAt(root, lists);
  for (const [path, text] of Object.entries(files)) write(root, path, text);
  return root;
}
export function baseAt(suite: FixtureSuite, root: string) {
  // The base runs its own package script in the detached tree, not the issue tree's generators.
  write(
    root,
    "package.json",
    `${JSON.stringify({ name: "copy-fixture", private: true, scripts: { contracts: `${bun} ${command} --root .` } })}\n`
  );
  suite.git(root, "add", "-A");
  suite.git(root, "commit", "-qm", "base inventory");
  suite.git(root, "update-ref", "refs/remotes/origin/main", "HEAD");
}
export function without(root: string, path: string) {
  rmSync(`${root}/${path}`);
}
export function passes(done: Ran, label: string) {
  console.log(
    `CONTROL ${label}: exit ${done.exitCode}\n${done.stderr}${done.stdout
      .split("\n")
      .filter((line) => line.startsWith("copy lists:"))
      .join("\n")}`
  );
  expect(done.stderr).toBe("");
  expect(done.exitCode).toBe(0);
  expect(done.stdout).toContain("copy lists:");
}
export function refuses(done: Ran, label: string, ...named: string[]) {
  console.log(`CONTROL ${label}: exit ${done.exitCode}\n${done.stderr}`);
  expect(done.exitCode).not.toBe(0);
  for (const text of named) expect(done.stderr).toContain(text);
}

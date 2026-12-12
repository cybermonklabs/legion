import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { baseAt, copy, documentAt, refuses, registerAt, treeWith } from "./copy-fixture";
import { fixtureSuite, write } from "./fixture";

const suite = fixtureSuite("contracts-base-workspace");
const ENTRY = "contracts/register/fixture-doc.yaml";
const LEGACY = "legacy/reader.ts";
const document = (name: string, member: string) => ({
  $schema: "https://json-schema.org/draft/2020-12/schema",
  sign: "A",
  $defs: {
    [name]: {
      type: "object",
      properties: {
        [member]: { type: "string" },
        other: { type: "string" },
        third: { type: "string" },
      },
      required: [member],
    },
  },
});
const baseDocument = document("BaseWidget", "wa");
const offDocument = document("OffWidget", "off");
function library(value: unknown) {
  return `package lib
import "encoding/json"
func Document(sign, pages string) ([]byte, error) { return []byte(${JSON.stringify(JSON.stringify(value))}), nil }
func Sign(document []byte) (string, error) { var v struct { Sign string }; err := json.Unmarshal(document, &v); return v.Sign, err }
`;
}

function workspaceTree(explicitOff = false) {
  const root = treeWith(
    suite,
    "copies: []\n",
    {
      [LEGACY]:
        'import { z } from "zod";\nconst Legacy = z.object({ wa: z.string(), off: z.string() });\n',
    },
    {}
  );
  write(root, "gomod/lib/lib.go", library(offDocument));
  write(root, "gomod/workspace-lib/go.mod", "module fixturelib\n\ngo 1.22\n");
  write(root, "gomod/workspace-lib/lib.go", library(baseDocument));
  write(root, "go.work", "go 1.22\nuse ./gomod\nreplace fixturelib => ./gomod/workspace-lib\n");
  const schema = explicitOff ? "OffWidget" : "BaseWidget";
  const original = readFileSync(`${root}/${ENTRY}`, "utf8");
  write(
    root,
    ENTRY,
    `${original}copies: []\nkept_matches:\n  - {path: ${LEGACY}, symbol: Legacy, schema: ${schema}, reason: another contract}\n`
  );
  const baseEnv = { ...suite.environment, GOWORK: explicitOff ? "off" : `${root}/go.work` };
  const generated = suite.run(root, [], baseEnv);
  expect(generated.exitCode).toBe(0);
  expect(JSON.parse(readFileSync(`${root}/doc/emitted.json`, "utf8"))).toEqual(
    explicitOff ? offDocument : baseDocument
  );
  baseAt(suite, root);
  if (explicitOff) {
    const pkg = JSON.parse(readFileSync(`${root}/package.json`, "utf8"));
    pkg.scripts.contracts = `GOWORK=off ${pkg.scripts.contracts}`;
    write(root, "package.json", JSON.stringify(pkg));
    suite.git(root, "add", "package.json");
    suite.git(root, "commit", "-qm", "base command selects module mode");
    suite.git(root, "update-ref", "refs/remotes/origin/main", "HEAD");
  }
  write(
    root,
    ENTRY,
    `${original}copies: []\nkept_matches:\n  - {path: ${LEGACY}, symbol: Legacy, schema: ${explicitOff ? "BaseWidget" : "OffWidget"}, reason: another contract}\n`
  );
  documentAt(
    root,
    explicitOff
      ? { OffWidget: offDocument.$defs.OffWidget }
      : { BaseWidget: baseDocument.$defs.BaseWidget },
    "schemas/new.json"
  );
  registerAt(
    root,
    `copies:\n  - ${copy(LEGACY, "Legacy", schema)}\n`,
    "fixture-new",
    "schemas/new.json"
  );
  return root;
}

test("base documents select their own workspace instead of the head GOWORK", () => {
  const root = workspaceTree();
  const env = { ...suite.environment, GOWORK: "off" };
  const generated = suite.run(root, [], env);
  expect(generated.exitCode).toBe(0);
  expect(JSON.parse(readFileSync(`${root}/doc/emitted.json`, "utf8"))).toEqual(offDocument);
  const done = suite.run(root, ["--check"], env);
  refuses(
    done,
    "base workspace differs from head module mode",
    `${LEGACY}#Legacy`,
    "only shrink",
    "fixture-doc#BaseWidget"
  );
  expect(done.stderr).not.toContain("copy inventory cannot be compared");
}, 180_000);

test("an explicit GOWORK=off inside the base contracts command stays effective", () => {
  const root = workspaceTree(true);
  const env = { ...suite.environment, GOWORK: `${root}/go.work` };
  const generated = suite.run(root, [], env);
  expect(generated.exitCode).toBe(0);
  expect(JSON.parse(readFileSync(`${root}/doc/emitted.json`, "utf8"))).toEqual(baseDocument);
  const done = suite.run(root, ["--check"], env);
  refuses(
    done,
    "base command deliberately selects off",
    `${LEGACY}#Legacy`,
    "only shrink",
    "fixture-doc#OffWidget"
  );
  expect(done.stderr).not.toContain("copy inventory cannot be compared");
}, 180_000);

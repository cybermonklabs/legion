import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  baseAt,
  COPIED,
  copied,
  copy,
  documentAt,
  gadget,
  passes,
  refuses,
  registerAt,
  treeWith,
  widget,
} from "./copy-fixture";
import { fixtureSuite, write } from "./fixture";

const suite = fixtureSuite("contracts-independent-history");
const EXTRA = "planted/extra.ts";
const kept = `kept_matches:\n  - {path: ${EXTRA}, symbol: Extra, schema: Widget, reason: another contract}\n`;
const listed = `copies:\n  - ${copy()}\n${kept}`;
function established(twin = false) {
  const root = treeWith(suite, listed, {
    [COPIED]: copied,
    [EXTRA]: copied.replaceAll("Copied", "Extra"),
  });
  if (twin) {
    documentAt(root, { Widget: widget }, "schemas/twin.json");
    registerAt(root, listed, "fixture-twin", "schemas/twin.json");
  }
  baseAt(suite, root);
  return root;
}

test("a row planted after relocating an established schema fails independently", () => {
  const root = established();
  documentAt(root, { Gadget: gadget });
  registerAt(root, "copies: []\n");
  documentAt(root, { Widget: widget }, "schemas/moved.json");
  registerAt(
    root,
    `copies:\n  - ${copy()}\n  - ${copy(EXTRA, "Extra")}\n`,
    "fixture-moved",
    "schemas/moved.json"
  );
  refuses(
    suite.run(root, ["--check"]),
    "relocated schema planted row",
    `${EXTRA}#Extra`,
    "only shrink",
    "fixture-schema#Widget"
  );
}, 180_000);

test("a row planted after renaming a schema inside its entry fails independently", () => {
  const root = established();
  documentAt(root, { Renamed: widget, Gadget: gadget });
  registerAt(
    root,
    `copies:\n  - ${copy(COPIED, "Copied", "Renamed")}\n  - ${copy(EXTRA, "Extra", "Renamed")}\n`
  );
  refuses(
    suite.run(root, ["--check"]),
    "renamed schema planted row",
    `${EXTRA}#Extra`,
    "schema Renamed",
    "only shrink"
  );
}, 180_000);

test("an ambiguous global shape with no copies rows passes independently", () => {
  const root = established(true);
  documentAt(root, { Widget: widget }, "schemas/third.json");
  registerAt(
    root,
    `copies: []\nkept_matches:\n  - {path: ${COPIED}, symbol: Copied, schema: Widget, reason: another contract}\n  - {path: ${EXTRA}, symbol: Extra, schema: Widget, reason: another contract}\n`,
    "fixture-third",
    "schemas/third.json"
  );
  passes(suite.run(root, ["--check"]), "ambiguous shape with no rows independent");
}, 180_000);

test("same-entry shape identity precedes identical shapes in other entries independently", () => {
  const root = established(true);
  documentAt(root, { Renamed: widget, Gadget: gadget });
  registerAt(root, listed.replaceAll("schema: Widget", "schema: Renamed"));
  passes(suite.run(root, ["--check"]), "same-entry precedence independent");
}, 180_000);

test("listing both pasted twins exceeds unchanged base multiplicity independently", () => {
  const root = established();
  const first = "export const Copied = z.object({ wa: z.string() });#1";
  const second = "export const Copied = z.object({ wa: z.string() });#2";
  write(root, COPIED, `${copied}${copied.split("\n")[1]}\n`);
  registerAt(
    root,
    `copies:\n  - ${copy(COPIED, "Copied", "Widget", first)}\n  - ${copy(COPIED, "Copied", "Widget", second)}\n${kept}`
  );
  documentAt(
    root,
    { Additional: { ...widget, properties: { ...widget.properties, extra: { type: "string" } } } },
    "schemas/additional.json"
  );
  registerAt(
    root,
    `copies:\n  - ${copy(COPIED, "Copied", "Additional", first)}\n  - ${copy(COPIED, "Copied", "Additional", second)}\nkept_matches:\n  - {path: ${EXTRA}, symbol: Extra, schema: Additional, reason: another contract}\n`,
    "fixture-new",
    "schemas/additional.json"
  );
  refuses(
    suite.run(root, ["--check"]),
    "both pasted twins independent",
    "schema Additional",
    "unchanged",
    "occurrence",
    "#2"
  );
}, 180_000);

test("two unchanged Go occurrences of one symbol can seed under one schema", () => {
  const path = "legacy/types.go";
  const declaration = 'type Copied struct { A string `json:"wa"` }';
  const root = treeWith(suite, "", {
    [path]: `package legacy\nfunc a() {\n ${declaration}\n}\nfunc b() {\n ${declaration}\n}\n`,
  });
  baseAt(suite, root);
  registerAt(
    root,
    `copies:\n  - ${copy(path, "Copied", "Widget", `${declaration}#1`)}\n  - ${copy(path, "Copied", "Widget", `${declaration}#2`)}\n`
  );
  const done = suite.run(root, ["--check"]);
  passes(done, "two physical Go occurrences");
  expect(done.stdout).toContain("2 copy associations, 2 physical declaration occurrences");
}, 120_000);

test("unchanged entry and schema names retain history without a base build after shape edits", () => {
  const root = established();
  const pkg = JSON.parse(readFileSync(`${root}/package.json`, "utf8"));
  pkg.scripts.contracts = "bun -e 'process.exit(29)'";
  write(root, "package.json", JSON.stringify(pkg));
  suite.git(root, "add", "package.json");
  suite.git(root, "commit", "-qm", "base command must not be needed");
  suite.git(root, "update-ref", "refs/remotes/origin/main", "HEAD");
  documentAt(root, {
    Widget: { ...widget, properties: { ...widget.properties, wa: { type: "number" } } },
    Gadget: gadget,
  });
  passes(suite.run(root, ["--check"]), "id and name survive shape edits without a build");
}, 120_000);

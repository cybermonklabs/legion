// Writes the keys of the Bun list that one package holds: those under its directory and under none
// of its subpackages, one a line, sorted. sleep_rule.bzl's sleep_rule_listed runs it as a cached
// action, and the package's sleep_rule test reads its output in place of the list, so an edit to
// the list reruns only the tests of the packages whose keys it changes. A list it cannot read fails
// the action, naming why; the policy test names each problem of the list's form.
//
// Usage: bun listed.ts <list> <output> <package> [<subpackage>...], each subpackage from the
// package's directory, as native.subpackages gives it.
import { readFileSync, writeFileSync } from "node:fs";

const [list, output, directory, ...subpackages] = process.argv.slice(2);
if (list === undefined || output === undefined || directory === undefined) {
  console.error("listed.ts: usage: bun listed.ts <list> <output> <package> [<subpackage>...]");
  process.exit(2);
}
let parsed: unknown;
try {
  parsed = JSON.parse(readFileSync(list, "utf8"));
} catch (error) {
  console.error(
    `listed.ts: ${list} is not JSON (${error instanceof Error ? error.message : error})`
  );
  process.exit(2);
}
const entries =
  typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)
    ? (parsed as Record<string, unknown>)["entries"]
    : undefined;
if (typeof entries !== "object" || entries === null || Array.isArray(entries)) {
  console.error(`listed.ts: ${list} holds no "entries" object`);
  process.exit(2);
}
const prefix = directory === "" ? "" : `${directory}/`;
const below = subpackages.map((subpackage) => `${prefix}${subpackage}/`);
const keys = Object.keys(entries)
  .filter((key) => key.startsWith(prefix) && !below.some((dir) => key.startsWith(dir)))
  .sort();
writeFileSync(output, keys.map((key) => `${key}\n`).join(""));

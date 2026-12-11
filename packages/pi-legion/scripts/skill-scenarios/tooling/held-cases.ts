#!/usr/bin/env bun
/** held-cases.ts <held-bundles.jsonl>: newest unreleased hold of each case, by world then URI.
 * Columns: world, case, held URI, generation, md5. Non-JSON header lines are skipped. A successful
 * release applies only on a later line, at the same generation (or with no generation recorded).
 * Required before reading the list: SKILL_REBUILD_STAGING_PREFIX (README.md, "Inputs"). */
import { readFileSync } from "node:fs";

interface Hold {
  at: string;
  line: number;
  world: string;
  case: string;
  uri: string;
  generation: string;
  md5: string;
}

function refuse(message: string): never {
  console.error(`held-cases.ts: ${message}`);
  process.exit(2);
}

function isObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function isText(value: unknown): value is string {
  return typeof value === "string" && value.length > 0;
}

const args = process.argv.slice(2);
if (args.length !== 1) refuse("usage: held-cases.ts <held-bundles.jsonl>");
const [file] = args;
const prefix = process.env.SKILL_REBUILD_STAGING_PREFIX ?? "";
if (!prefix) {
  refuse(
    "SKILL_REBUILD_STAGING_PREFIX is unset: " +
      'it is a required input (tooling/README.md, "Inputs")'
  );
}
if (
  !/^gs:\/\/[a-z0-9][a-z0-9._-]*[a-z0-9]\/([A-Za-z0-9._-]+\/)*$/.test(prefix) ||
  prefix.includes("..")
) {
  refuse(`SKILL_REBUILD_STAGING_PREFIX '${prefix}' is no gs://<bucket>/<path>/ prefix ending in /`);
}
let input: string;
try {
  input = readFileSync(file, "utf8");
} catch (error) {
  refuse(`cannot read ${file}: ${error instanceof Error ? error.message : String(error)}`);
}
const newest = new Map<string, Hold>();
const releases: { line: number; uri: unknown; generation: string | null }[] = [];
for (const [index, line] of input.split(/\r\n?|\n/).entries()) {
  const n = index + 1;
  if (!line.startsWith("{")) continue;
  let row: unknown;
  try {
    row = JSON.parse(line);
  } catch {
    refuse(`${file}: line ${n} does not parse as JSON`);
  }
  if (!isObject(row)) refuse(`line ${n} is no JSON object`);
  if ("held" in row) {
    const held: Record<string, unknown> = isObject(row.held) ? row.held : {};
    const { world, case: caseId, at } = row;
    const { uri, md5 } = held;
    const generation = held.generation === undefined ? "" : String(held.generation);
    if (
      !isText(world) ||
      !isText(caseId) ||
      !isText(at) ||
      !isText(uri) ||
      !isText(md5) ||
      !generation
    ) {
      refuse(`line ${n} lacks world, case, at or a held uri, generation and md5`);
    }
    if (
      !/^W[0-9]+$/.test(world) ||
      !uri.startsWith(prefix) ||
      uri.includes("..") ||
      !/^[A-Za-z0-9._/-]+\.json$/.test(uri.slice(prefix.length))
    ) {
      refuse(`line ${n}: world '${world}' or URI '${uri}' is not one job.sh takes`);
    }
    if (!/^[0-9]+$/.test(generation)) {
      refuse(`line ${n}: generation '${generation}' is not a whole number`);
    }
    const previous = newest.get(caseId);
    if (!previous || at >= previous.at) {
      newest.set(caseId, { at, line: n, world, case: caseId, uri, generation, md5 });
    }
  } else if ("released" in row) {
    if (row.status === 200 || row.status === 204) {
      releases.push({
        line: n,
        uri: row.released,
        generation: row.generation == null ? null : String(row.generation),
      });
    }
  } else if (!("listed" in row)) {
    refuse(`line ${n} is no hold, release or observation row`);
  }
}
const rows = [...newest.values()].filter(
  (hold) =>
    !releases.some(
      (release) =>
        release.line > hold.line &&
        release.uri === hold.uri &&
        (release.generation === null || release.generation === hold.generation)
    )
);
rows.sort(
  (a, b) =>
    Number(a.world.slice(1)) - Number(b.world.slice(1)) ||
    (a.uri < b.uri ? -1 : a.uri > b.uri ? 1 : 0)
);
for (const row of rows) {
  console.log([row.world, row.case, row.uri, row.generation, row.md5].join("\t"));
}

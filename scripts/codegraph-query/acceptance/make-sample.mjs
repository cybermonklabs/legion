// Chooses the fixture of one commit mechanically, inside the oracle Job, from the commit's first-parent
// diff and the oracle's own fresh index (verification v21 c-r36). It writes the chosen CodeGraph argv
// list so that the hosted service is asked the same list.
//
// The sample: up to --max-symbols functions and methods defined in files that differ between the
// commit and its first parent, ranked so that symbols whose lines the diff touches come first, then
// symbols with callers, then names that few definitions share. For each: `node` and `callers`. For
// the first: `query`, `explore`, `callees`, `impact`, and `node` of one of its callers. Then `files`
// of the first changed file's directory, and `node` of a symbol the index does not hold. So every
// read action runs at least once per commit. With no function or method in a changed file, the
// sample's state is UNKNOWN (c-r36: that control cannot fail) and the action commands use the
// index's most-called function instead, so each action still runs once.
//
// node make-sample.mjs --tree <checkout at the commit, with .codegraph/codegraph.db> --commit <sha>
//                      --repo <owner/name> --out <fixture.json> [--public-out <file>] [--max-symbols N]
//
// --out gets the whole fixture (argv in bytes). --public-out gets a copy that holds no path, symbol
// or source: each value taken from the repository is replaced by a placeholder ({s1}, {c1}, {d1})
// and given as its SHA-256 and byte count, with each argv's SHA-256; resolve-sample.mjs turns it
// back into argv where the repository can be read. A private repository's Job writes only that copy
// to its output.
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { DatabaseSync } from "node:sqlite";
import { parseArgs } from "node:util";

export const MISSING_SYMBOL = "Infra6812NoSuchSymbolQz7";
const IDENTIFIER = /^[A-Za-z_$][A-Za-z0-9_$]*$/;

const { values } = parseArgs({
  options: {
    tree: { type: "string" },
    commit: { type: "string" },
    repo: { type: "string" },
    out: { type: "string" },
    "public-out": { type: "string" },
    "max-symbols": { type: "string", default: "4" },
  },
});
for (const name of ["tree", "commit", "repo", "out"]) {
  if (!values[name]) throw new Error(`--${name} is required`);
}
if (!/^[0-9a-f]{40}$/.test(values.commit)) throw new Error("--commit must be 40 hex");
const maxSymbols = Number(values["max-symbols"]);
if (!Number.isInteger(maxSymbols) || maxSymbols < 1)
  throw new Error("--max-symbols must be a positive integer");

const sha256 = (text) => createHash("sha256").update(text).digest("hex");
const git = (...args) =>
  execFileSync("git", ["-C", values.tree, ...args], { maxBuffer: 256 * 1024 * 1024 });

let parent = null;
try {
  parent = git("rev-parse", "--verify", "--quiet", `${values.commit}^1`).toString().trim();
} catch {
  parent = null;
}
const changed = parent
  ? git("diff", "--no-renames", "--name-only", "-z", parent, values.commit)
      .toString()
      .split("\0")
      .filter(Boolean)
  : [];
const changedSet = new Set(changed);

// Lines of the commit's side that the diff adds or changes, per file (a deletion marks the line after it).
const touched = new Map();
if (parent) {
  let file = null;
  for (const line of git("diff", "--no-renames", "-U0", "--no-color", parent, values.commit)
    .toString()
    .split("\n")) {
    if (line.startsWith("+++ ")) {
      file = line === "+++ /dev/null" ? null : line.slice(6);
      if (file && !touched.has(file)) touched.set(file, []);
    } else if (file && line.startsWith("@@")) {
      const m = /^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@/.exec(line);
      if (m) {
        const start = Number(m[1]);
        const count = m[2] === undefined ? 1 : Number(m[2]);
        touched.get(file).push([start, start + Math.max(count, 1) - 1]);
      }
    }
  }
}
const overlaps = (node) =>
  (touched.get(node.file_path) ?? []).some(([a, b]) => a <= node.end_line && b >= node.start_line);

const db = new DatabaseSync(join(values.tree, ".codegraph", "codegraph.db"), { readOnly: true });
const callersOf = db.prepare(
  "SELECT n.* FROM edges e JOIN nodes n ON n.id = e.source WHERE e.target = ? AND e.kind = 'calls' AND n.kind IN ('function','method') ORDER BY n.file_path, n.start_line, n.name"
);
const callerCount = db.prepare(
  "SELECT count(*) AS n FROM edges WHERE target = ? AND kind = 'calls'"
);
const nameCount = db.prepare("SELECT count(*) AS n FROM nodes WHERE name = ?");
const inFile = db.prepare(
  "SELECT * FROM nodes WHERE file_path = ? AND kind IN ('function','method') ORDER BY start_line, name"
);
const indexedFiles = new Set(
  db
    .prepare("SELECT path FROM files")
    .all()
    .map((row) => row.path)
);

const candidates = [];
for (const path of [...changedSet].sort()) {
  for (const node of inFile.all(path)) {
    if (!IDENTIFIER.test(node.name) || node.name.length < 3) continue;
    candidates.push({
      node,
      touched: overlaps(node),
      callers: callerCount.get(node.id).n,
      sharedName: nameCount.get(node.name).n,
    });
  }
}
candidates.sort(
  (x, y) =>
    Number(y.touched) - Number(x.touched) ||
    Number(y.callers > 0) - Number(x.callers > 0) ||
    x.sharedName - y.sharedName ||
    y.callers - x.callers ||
    (x.node.file_path < y.node.file_path ? -1 : x.node.file_path > y.node.file_path ? 1 : 0) ||
    x.node.start_line - y.node.start_line
);
const chosen = [];
for (const candidate of candidates) {
  if (chosen.length >= maxSymbols) break;
  if (chosen.some((c) => c.node.name === candidate.node.name)) continue;
  chosen.push(candidate);
}

const state = chosen.length > 0 ? "OK" : "UNKNOWN";
let reason = null;
let anchor = chosen[0]?.node ?? null;
if (!parent) reason = "the commit has no parent";
else if (state === "UNKNOWN")
  reason = "no function or method with an identifier name is defined in a changed file";
if (!anchor) {
  anchor =
    db
      .prepare(
        "SELECT n.*, (SELECT count(*) FROM edges e WHERE e.target = n.id AND e.kind = 'calls') AS calls FROM nodes n WHERE n.kind IN ('function','method') ORDER BY calls DESC, n.name, n.file_path, n.start_line LIMIT 50"
      )
      .all()
      .find((node) => IDENTIFIER.test(node.name) && node.name.length >= 3) ?? null;
}
if (nameCount.get(MISSING_SYMBOL).n !== 0) throw new Error(`the index holds ${MISSING_SYMBOL}`);

const caller = anchor
  ? (callersOf
      .all(anchor.id)
      .find((node) => IDENTIFIER.test(node.name) && node.name !== anchor.name) ?? null)
  : null;
const changedIndexed = [...changedSet].filter((path) => indexedFiles.has(path)).sort();
const filesDir = (() => {
  const first = chosen[0]?.node.file_path ?? changedIndexed[0] ?? null;
  if (!first?.includes("/")) return null;
  return first.slice(0, first.lastIndexOf("/"));
})();

// Placeholders: each value taken from the repository appears in argv as one whole argument.
const values_ = new Map();
const place = (key, value) => {
  values_.set(key, value);
  return `{${key}}`;
};
const commands = [];
const add = (name, tool, template) => commands.push({ name, tool, template });
chosen.forEach((c, i) => {
  const s = place(`s${i + 1}`, c.node.name);
  add(`s${i + 1}-node`, { action: "node", symbol: s }, ["node", s]);
  add(`s${i + 1}-callers`, { action: "callers", symbol: s, limit: 50 }, [
    "callers",
    s,
    "--limit",
    "50",
  ]);
});
if (anchor) {
  const a = chosen.length > 0 ? "{s1}" : place("f1", anchor.name);
  if (caller)
    add("c1-node", { action: "node", symbol: place("c1", caller.name) }, ["node", "{c1}"]);
  add("query", { action: "search", query: a, limit: 10 }, ["query", a, "--limit", "10"]);
  add("explore", { action: "explore", query: a, max_files: 3 }, ["explore", a, "--max-files", "3"]);
  add("callees", { action: "callees", symbol: a, limit: 50 }, ["callees", a, "--limit", "50"]);
  add("impact", { action: "impact", symbol: a, depth: 2 }, ["impact", a, "--depth", "2"]);
}
if (filesDir) {
  const d = place("d1", filesDir);
  add("files", { action: "files", filter: d, format: "flat" }, [
    "files",
    "--filter",
    d,
    "--format",
    "flat",
  ]);
} else {
  add("files", { action: "files", max_depth: 1 }, ["files", "--max-depth", "1"]);
}
add("missing-node", { action: "node", symbol: MISSING_SYMBOL }, ["node", MISSING_SYMBOL]);

const fill = (text) => text.replace(/^\{([a-z]\d+)\}$/, (_, key) => values_.get(key));
const fillTool = (tool) =>
  Object.fromEntries(
    Object.entries(tool).map(([k, v]) => [k, typeof v === "string" ? fill(v) : v])
  );
const full = commands.map((c) => ({
  name: c.name,
  tool: fillTool(c.tool),
  argv: c.template.map(fill),
}));

const sample = {
  state,
  reason,
  parent,
  changedFiles: changed.length,
  changedFilesSha256: sha256(changed.join("\0")),
  changedIndexedFiles: changedIndexed.length,
  candidates: candidates.length,
  touchedCandidates: candidates.filter((c) => c.touched).length,
  symbols: chosen.length,
};
const fixture = {
  repo: `github.com/${values.repo}`,
  commit: values.commit,
  generator: "make-sample.mjs",
  sample: {
    ...sample,
    chosen: chosen.map((c, i) => ({
      key: `s${i + 1}`,
      name: c.node.name,
      kind: c.node.kind,
      file: c.node.file_path,
      line: c.node.start_line,
      touched: c.touched,
      callers: c.callers,
      sharedName: c.sharedName,
    })),
    anchor: anchor ? { name: anchor.name, file: anchor.file_path, line: anchor.start_line } : null,
    caller: caller ? { name: caller.name, file: caller.file_path, line: caller.start_line } : null,
    filesDir,
  },
  commands: full,
};
writeFileSync(values.out, `${JSON.stringify(fixture, null, 2)}\n`);

if (values["public-out"]) {
  const publicFixture = {
    repo: `github.com/${values.repo}`,
    commit: values.commit,
    generator: "make-sample.mjs",
    sample: {
      ...sample,
      chosen: chosen.map((c, i) => ({
        key: `s${i + 1}`,
        kind: c.node.kind,
        touched: c.touched,
        callers: c.callers,
        sharedName: c.sharedName,
      })),
    },
    values: Object.fromEntries(
      [...values_].map(([key, value]) => [
        key,
        { sha256: sha256(value), bytes: Buffer.byteLength(value) },
      ])
    ),
    commands: commands.map((c, i) => ({
      name: c.name,
      tool: c.tool,
      template: c.template,
      argvSha256: sha256(JSON.stringify(full[i].argv)),
    })),
  };
  writeFileSync(values["public-out"], `${JSON.stringify(publicFixture, null, 2)}\n`);
}
console.log(
  `sample: state ${state} changed files ${changed.length} (indexed ${changedIndexed.length}) candidates ${candidates.length} (touched ${sample.touchedCandidates}) symbols ${chosen.length} commands ${commands.length}`
);

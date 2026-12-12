// For each CPU profile of one remote character, the main-thread time of the margin's placement
// work: every sample whose stack holds a frame that maps, through the dashboard's source maps, into
// a placement region, counted once. A commit holds one of two readers of the placements, and each
// reader's regions are repository paths, each a whole file or the bodies of named functions:
//   block-places, the margin measuring the blocks itself (`watchBlockPlaces`):
//     packages/dispatch/web/src/features/doc/block-places.ts      the whole file
//     packages/dispatch/web/src/features/margin/card-stack.ts     the whole file (the card stacks)
//     packages/dispatch/web/src/features/doc/marks.ts             markPlacements, blockOffsets,
//                                                                 blockPlacements
//     packages/dispatch/web/src/features/doc/ProofDocument.tsx    publish, publishPlacements
//   editor-placements, the editor reading them (`createPlacementReader`):
//     packages/proof-editor/src/editor-placements.ts              the whole file
//     packages/dispatch/web/src/features/margin/card-stack.ts     the whole file (the card stacks)
//     packages/proof-editor/src/lib.ts                            readPlacements, readPlacementsAfresh
//     packages/dispatch/web/src/features/doc/LiveDocumentBody.tsx publishPlacements
//     packages/dispatch/web/src/features/margin/margin-context.tsx publishBlockPlacements,
//                                                                 publishMarkPlacements,
//                                                                 placementsRead, samePlacements
// A reader counts when every file and every function of it is in the commit; the regions are those
// of each reader that counts. The dashboard's maps carry no source text, so the bodies are read from
// <sources>, the build Job's copy of `packages/dispatch/web/src` and `packages/proof-editor/src`
// from the commit the dashboard was built from, at their repository paths. A frame's position is
// where its function starts, so a region holds a function's own frames and those of each closure
// written inside it. The answer also names the outermost placement function of each such sample
// with the source line it maps to, and apart from that the card-stack time: every sample with a
// card-stack.ts frame, by its innermost card-stack function, and whether it ran under another
// region (the report's pass) or on its own (the commit's pass, the stack's ResizeObserver).
// It prints one JSON object, with `readers` (the readers that count), the regions they give,
// `missingRegions` (when no reader counts, each file and function of each reader that is not in the
// commit), `mappedFrames` (the distinct script frames a map placed in a source) and
// `unmappedScripts` (the scripts with no map). analyze.mjs decides whether a profiled verdict
// stands from `profiles`, `functions`, `missingRegions`, `mappedFrames` and `unmappedScripts`.
//   T=<run directory> bun placement-profile.mjs <dist> <sources> <profile>...
// It reads @jridgewell/trace-mapping from the install under $T/src.
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";
import { median } from "./stats.mjs";

const [dist, sources, ...profiles] = process.argv.slice(2);
if (!dist || !sources || profiles.length === 0)
  throw new Error("usage: placement-profile.mjs <dist> <sources> <profile>...");
const store = `${process.env.T}/src/node_modules/.bun`;
const traceDir = readdirSync(store)
  .filter((name) => name.startsWith("@jridgewell+trace-mapping@"))
  .sort()
  .at(-1);
if (traceDir === undefined) throw new Error(`no @jridgewell/trace-mapping under ${store}`);
const { TraceMap, originalPositionFor } = await import(
  `${store}/${traceDir}/node_modules/@jridgewell/trace-mapping/dist/trace-mapping.mjs`
);

const WEB = "packages/dispatch/web/src/features";
const CARD_STACK = [`${WEB}/margin/card-stack.ts`, "whole"];
const READERS = {
  "block-places": [
    [`${WEB}/doc/block-places.ts`, "whole"],
    CARD_STACK,
    [`${WEB}/doc/marks.ts`, ["markPlacements", "blockOffsets", "blockPlacements"]],
    [`${WEB}/doc/ProofDocument.tsx`, ["publish", "publishPlacements"]],
  ],
  "editor-placements": [
    ["packages/proof-editor/src/editor-placements.ts", "whole"],
    CARD_STACK,
    ["packages/proof-editor/src/lib.ts", ["readPlacements", "readPlacementsAfresh"]],
    [`${WEB}/doc/LiveDocumentBody.tsx`, ["publishPlacements"]],
    [
      `${WEB}/margin/margin-context.tsx`,
      ["publishBlockPlacements", "publishMarkPlacements", "placementsRead", "samePlacements"],
    ],
  ],
};

/** The line after which the braces of the declaration starting at column `column` of line `from`
 *  close, 1-based: braces count only outside parentheses, strings, template text and comments, so a
 *  parameter's object type does not end it. */
function bodyEnd(lines, from, column) {
  const text = lines
    .slice(from - 1)
    .join("\n")
    .slice(column);
  let braces = 0;
  let parens = 0;
  let opened = false;
  let line = from;
  const templates = [];
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    const next = text[i + 1];
    if (c === "\n") {
      line += 1;
      continue;
    }
    if (c === "/" && next === "/") {
      i = text.indexOf("\n", i) - 1;
      if (i < 0) break;
      continue;
    }
    if (c === "/" && next === "*") {
      const end = text.indexOf("*/", i + 2);
      line += text.slice(i, end).split("\n").length - 1;
      i = end + 1;
      continue;
    }
    if (c === '"' || c === "'") {
      for (i += 1; i < text.length && text[i] !== c; i++) if (text[i] === "\\") i++;
      continue;
    }
    if (c === "`" || (c === "}" && templates.at(-1) === braces)) {
      if (c === "}") templates.pop();
      for (i += 1; i < text.length && text[i] !== "`"; i++) {
        if (text[i] === "\\") i++;
        else if (text[i] === "\n") line += 1;
        else if (text[i] === "$" && text[i + 1] === "{") {
          templates.push(braces);
          i += 1;
          break;
        }
      }
      continue;
    }
    if (c === "(") parens += 1;
    else if (c === ")") parens -= 1;
    else if (parens === 0 && c === "{") {
      braces += 1;
      opened = true;
    } else if (parens === 0 && c === "}") {
      braces -= 1;
      if (opened && braces === 0) return line;
    }
  }
  throw new Error(`the declaration at line ${from} has no closing brace`);
}

/** Each named function's lines in a source: [name, first line, last line]. A function is a
 *  `function` declaration, a `const` or `let` that holds an arrow, a function or a `useCallback` of
 *  one (whose body is read from inside the call), or a method whose line opens its body. */
function functionRegions(content, names) {
  const lines = content.split("\n");
  const regions = [];
  for (const name of names) {
    const declarations = [
      new RegExp(`^\\s*(export\\s+)?(async\\s+)?function\\s+${name}\\s*[(<]`),
      new RegExp(`^\\s*(export\\s+)?(const|let)\\s+${name}\\s*=\\s*useCallback\\(`),
      new RegExp(`^\\s*(export\\s+)?(const|let)\\s+${name}\\s*=\\s*(async\\s*)?(\\(|function\\b)`),
      new RegExp(`^\\s*(async\\s+)?${name}\\s*\\([^;]*\\)\\s*(:\\s*[^;={]+)?\\{\\s*$`),
    ];
    lines.forEach((text, index) => {
      const match = declarations.map((pattern) => pattern.exec(text)).find(Boolean);
      if (!match) return;
      // A `useCallback` declaration's body is the function inside the call.
      const column = match[0].endsWith("useCallback(") ? match[0].length : 0;
      regions.push([name, index + 1, bodyEnd(lines, index + 1, column)]);
    });
  }
  return regions;
}

/** One reader's regions, by repository path ("whole", or a list of [name, first line, last line]),
 *  and each of its files and functions that the commit lacks. */
function readerRegions(reader) {
  const found = new Map();
  const missing = [];
  for (const [path, names] of reader) {
    const file = join(sources, path);
    if (!existsSync(file)) {
      missing.push(`${path} (the file)`);
      continue;
    }
    if (names === "whole") {
      found.set(path, "whole");
      continue;
    }
    const regions = functionRegions(readFileSync(file, "utf8"), names);
    for (const name of names)
      if (!regions.some(([n]) => n === name)) missing.push(`${path} ${name}`);
    found.set(path, regions);
  }
  return { found, missing };
}

/** The regions of every reader that counts, a whole file winning over a function list of the same
 *  path. With no reader that counts, `missingRegions` names what each one lacks. */
const regions = new Map();
const readers = [];
const missingRegions = [];
const lacks = [];
for (const [name, reader] of Object.entries(READERS)) {
  const { found, missing } = readerRegions(reader);
  if (missing.length > 0) {
    for (const item of missing) lacks.push(`${name}: ${item}`);
    continue;
  }
  readers.push(name);
  for (const [path, held] of found) {
    const before = regions.get(path);
    if (before === "whole" || held === "whole") regions.set(path, "whole");
    else regions.set(path, [...(before ?? []), ...held]);
  }
}
if (readers.length === 0) missingRegions.push(...lacks);
/** The regions of one mapped source, which a map names by its repository path, or null. */
function regionsOf(source) {
  if (source.includes("node_modules")) return null;
  for (const [path, found] of regions)
    if (source === path || source.endsWith(`/${path}`)) return found;
  return null;
}

const maps = new Map();
function mapFor(url) {
  const file = basename(new URL(url).pathname);
  if (maps.has(file)) return maps.get(file);
  let map = null;
  for (const dir of ["source-maps", "assets"]) {
    const path = join(dist, dir, `${file}.map`);
    if (existsSync(path)) {
      map = new TraceMap(readFileSync(path, "utf8"));
      break;
    }
  }
  maps.set(file, map);
  return map;
}
const frameCache = new Map();
const mappedFrames = new Set();
const unmappedScripts = new Set();
function placementOf(frame) {
  const key = `${frame.url}:${frame.lineNumber}:${frame.columnNumber}:${frame.functionName}`;
  if (frameCache.has(key)) return frameCache.get(key);
  let answer = null;
  const script = frame.url?.startsWith("http") ? frame.url : null;
  const map = script ? mapFor(script) : null;
  if (script && map === null) unmappedScripts.add(basename(new URL(script).pathname));
  const pos = map
    ? originalPositionFor(map, { line: frame.lineNumber + 1, column: frame.columnNumber })
    : null;
  if (pos?.source) {
    mappedFrames.add(key);
    const found = regionsOf(pos.source);
    const inside =
      found === "whole" ||
      (Array.isArray(found) && found.some(([, from, to]) => pos.line >= from && pos.line <= to));
    if (inside)
      answer = `${pos.source.split("/").pop()}:${pos.line} ${pos.name ?? frame.functionName ?? "?"}`;
  }
  frameCache.set(key, answer);
  return answer;
}

const rows = [];
for (const path of profiles) {
  const profile = JSON.parse(readFileSync(path, "utf8"));
  const byId = new Map(profile.nodes.map((node) => [node.id, node]));
  const parent = new Map();
  for (const node of profile.nodes)
    for (const child of node.children ?? []) parent.set(child, node.id);
  let total = 0;
  let placement = 0;
  let cardMs = 0;
  const outer = new Map();
  const card = new Map();
  for (let i = 0; i < profile.samples.length; i++) {
    const us = profile.timeDeltas[i + 1] ?? 0; // a sample's time is the delta to the next sample
    const leaf = byId.get(profile.samples[i]);
    if (leaf.callFrame.functionName === "(idle)") continue;
    total += us;
    let outermost = null;
    let innerCard = null;
    for (let id = leaf.id; id !== undefined; id = parent.get(id)) {
      const hit = placementOf(byId.get(id).callFrame);
      if (hit) outermost = hit;
      if (hit && innerCard === null && hit.startsWith("card-stack.ts:")) innerCard = hit;
    }
    if (outermost) {
      placement += us;
      outer.set(outermost, (outer.get(outermost) ?? 0) + us);
    }
    if (innerCard) {
      const where = outermost.startsWith("card-stack.ts:")
        ? "own"
        : `under ${outermost.split(" ")[0]}`;
      cardMs += us;
      card.set(`${innerCard} (${where})`, (card.get(`${innerCard} (${where})`) ?? 0) + us);
    }
  }
  rows.push({
    profile: basename(path),
    busyMs: total / 1000,
    placementMs: placement / 1000,
    cardStackMs: cardMs / 1000,
    outermost: Object.fromEntries([...outer].map(([k, v]) => [k, v / 1000])),
    card: Object.fromEntries([...card].map(([k, v]) => [k, v / 1000])),
  });
}
const sum = (pick) => {
  const out = {};
  for (const r of rows) for (const [k, v] of Object.entries(pick(r))) out[k] = (out[k] ?? 0) + v;
  return out;
};
const placements = rows.map((r) => r.placementMs);
console.log(
  JSON.stringify(
    {
      profiles: rows.length,
      placementMedianMs: median(placements),
      placementMaxMs: Math.max(...placements),
      placementMeanMs: placements.reduce((a, b) => a + b, 0) / placements.length,
      functions: sum((r) => r.outermost),
      cardStackMedianMs: median(rows.map((r) => r.cardStackMs)),
      cardStackFunctions: sum((r) => r.card),
      readers,
      regions: Object.fromEntries(regions),
      missingRegions,
      mappedFrames: mappedFrames.size,
      unmappedScripts: [...unmappedScripts].sort(),
      rows: rows.map(({ profile, busyMs, placementMs, cardStackMs }) => ({
        profile,
        busyMs,
        placementMs,
        cardStackMs,
      })),
    },
    null,
    1
  )
);

// For each CPU profile of one remote character, the main-thread time of the margin's placement
// work: every sample whose stack holds a frame that maps, through the dashboard's source maps, into
// a placement region, counted once. The regions:
//   web/src/features/doc/block-places.ts       the whole file
//   web/src/features/margin/card-stack.ts      the whole file (the card stacks' passes)
//   web/src/features/doc/marks.ts              the bodies of markPlacements, blockOffsets and
//                                              blockPlacements
//   web/src/features/doc/ProofDocument.tsx     the bodies of publish and publishPlacements
// The dashboard's maps carry no source text, so the bodies are read from <sources>, the build
// Job's copy of those two files from the commit the dashboard was built from. A frame's position is
// where its function starts, so a region holds a function's own frames and those of each closure
// written inside it. The answer also names the outermost placement function of each such sample
// with the source line it maps to, and apart from that the card-stack time: every sample with a
// card-stack.ts frame, by its innermost card-stack function, and whether it ran under another
// region (the report's pass) or on its own (the commit's pass, the stack's ResizeObserver). It
// prints one JSON object, with the regions it found.
//   T=<run directory> bun placement-profile.mjs <dist> <sources> <profile>...
// It reads @jridgewell/trace-mapping from the install under $T/src.
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";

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

const WHOLE = [/features\/doc\/block-places\.ts$/, /features\/margin\/card-stack\.ts$/];
const FUNCTIONS = [
  [/features\/doc\/marks\.ts$/, ["markPlacements", "blockOffsets", "blockPlacements"]],
  [/features\/doc\/ProofDocument\.tsx$/, ["publish", "publishPlacements"]],
];

/** The line after which the braces of the declaration starting at `from` close, 1-based: braces
 *  count only outside parentheses, strings, template text and comments, so a parameter's object
 *  type does not end it. */
function bodyEnd(lines, from) {
  const text = lines.slice(from - 1).join("\n");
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

/** Each named function's lines in a source: [name, first line, last line]. */
function functionRegions(content, names) {
  const lines = content.split("\n");
  const regions = [];
  for (const name of names) {
    const declaration = new RegExp(
      `^\\s*(export\\s+)?(function\\s+${name}\\s*[(<]|const\\s+${name}\\s*=\\s*(async\\s*)?\\()`
    );
    lines.forEach((text, index) => {
      if (declaration.test(text)) regions.push([name, index + 1, bodyEnd(lines, index + 1)]);
    });
  }
  return regions;
}

const maps = new Map();
const regionsBySource = new Map();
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
/** The regions of one mapped source: "whole", a list of [name, first, last], or null. */
function regionsOf(source) {
  if (regionsBySource.has(source)) return regionsBySource.get(source);
  let answer = null;
  if (WHOLE.some((pattern) => pattern.test(source))) answer = "whole";
  for (const [pattern, names] of FUNCTIONS) {
    if (!pattern.test(source)) continue;
    const path = join(sources, source.slice(Math.max(0, source.indexOf("packages/dispatch/"))));
    if (!existsSync(path)) throw new Error(`${sources} holds no copy of ${source}`);
    answer = functionRegions(readFileSync(path, "utf8"), names);
  }
  regionsBySource.set(source, answer);
  return answer;
}
const frameCache = new Map();
function placementOf(frame) {
  const key = `${frame.url}:${frame.lineNumber}:${frame.columnNumber}:${frame.functionName}`;
  if (frameCache.has(key)) return frameCache.get(key);
  let answer = null;
  const map = frame.url?.startsWith("http") ? mapFor(frame.url) : null;
  const pos = map
    ? originalPositionFor(map, { line: frame.lineNumber + 1, column: frame.columnNumber })
    : null;
  if (pos?.source) {
    const regions = regionsOf(pos.source);
    const inside =
      regions === "whole" ||
      (Array.isArray(regions) &&
        regions.some(([, from, to]) => pos.line >= from && pos.line <= to));
    if (inside)
      answer = `${pos.source.split("/").pop()}:${pos.line} ${pos.name ?? frame.functionName ?? "?"}`;
  }
  frameCache.set(key, answer);
  return answer;
}

const median = (xs) => {
  const s = [...xs].sort((a, b) => a - b);
  return s.length % 2 ? s[(s.length - 1) / 2] : (s[s.length / 2 - 1] + s[s.length / 2]) / 2;
};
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
      regions: Object.fromEntries([...regionsBySource].filter(([, regions]) => regions !== null)),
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

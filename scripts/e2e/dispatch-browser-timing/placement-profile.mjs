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

function functionRegions(content, names) {
  const lines = content.split("\n");
  const regions = [];
  for (const name of names) {
    const declarations = [
      new RegExp(`^\\s*(export\\s+)?(async\\s+)?function\\s+${name}\\s*[(<]`),
      new RegExp(`^\\s*(export\\s+)?(const|let)\\s+${name}\\s*=\\s*useCallback\\(`),
      new RegExp(`^\\s*(export\\s+)?(const|let)\\s+${name}\\s*=\\s*(async\\s*)?(\\(|function\\b)`),
      new RegExp(`^\\s*(async\\s+)?${name}\\s*\\([^;]*\\)\\s*(:\\s*[^\\s;={][^;={]*)?\\{\\s*$`),
    ];
    lines.forEach((text, index) => {
      const match = declarations.map((pattern) => pattern.exec(text)).find(Boolean);
      if (!match) return;
      const column = match[0].endsWith("useCallback(") ? match[0].length : 0;
      regions.push([name, index + 1, bodyEnd(lines, index + 1, column)]);
    });
  }
  return regions;
}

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
    const us = profile.timeDeltas[i + 1] ?? 0;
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

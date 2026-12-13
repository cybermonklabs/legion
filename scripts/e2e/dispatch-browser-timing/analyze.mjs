// Reads one run of the browser Job (the directory its cases-final.tar.gz unpacks to), prints each
// reading and verdict of the two timings, and writes them to summary.json in that directory.
//
// Selection cost, with another reader typing 20 characters in the 1804-block document:
//   audit   with Mod+A, the fixed build's in-view test reads no range wider than the focus's own
//           node on any remote change (its row passes and its `beyond` count is 0);
//   timing  over 12 alternating pairs, the fixed build's median busy time per remote character
//           with Mod+A is at most the base build's median with a caret, in the same pairs, plus
//           20 ms.
// Block places, the margin's placement work per remote character:
//   profile the fixed build's sampled placement work, from the 20 profiles of each mode, has a
//           median of at most 5 ms with a caret and with Mod+A;
//   timed   every placement callback timed on the fixed build's timed dashboard, both card-stack
//           passes counted, has a median of at most 5 ms with a caret and with Mod+A.
// The base build's audit and timed readings are printed beside them.
//
// Exit 3 when a verdict that has its readings fails, 1 when none fails but a reading is missing (so
// no pass stands), and 0 when every verdict passes.
//   node analyze.mjs <run directory>
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { spread } from "./stats.mjs";

const run = process.argv[2];
if (!run) {
  console.error("usage: node analyze.mjs <run directory>");
  process.exit(2);
}
const BAR_MS = 20;
const PLACEMENT_MS = 5;
const PAIRS = 12;
const missing = [];
const read = (name) => {
  const path = join(run, name);
  if (!existsSync(path)) {
    missing.push(`${name} is missing`);
    return [];
  }
  return JSON.parse(readFileSync(path, "utf8"));
};
/** The JSON of a row's one `OBS <key> <json>` line whose key matches, or undefined. */
function obs(row, pattern) {
  const found = (row?.obs ?? [])
    .map((line) => /^OBS (\S+) (.*)$/.exec(line))
    .filter((m) => m && pattern.test(m[1]));
  return found.length === 1 ? JSON.parse(found[0][2]) : undefined;
}
const row = (rows, side, grep) => {
  const found = rows.filter((r) => r.side === side && r.grep === grep);
  if (found.length !== 1) missing.push(`${found.length} rows of ${side} ${JSON.stringify(grep)}`);
  return found[0];
};

// Selection cost.
const first = read("first.json");
const AUDIT = "in-view boxes of S select-all 1804";
const auditKey = /^S\.select-all\.\d+\.audit$/;
const fixedAuditRow = row(first, "fixed", AUDIT);
const fixedAudit = obs(fixedAuditRow, auditKey);
const baseAudit = obs(row(first, "base", AUDIT), auditKey);
if (fixedAuditRow && fixedAudit === undefined) missing.push("the fixed audit row printed no audit");
const readings = {};
const pairs = [];
for (let p = 0; p < PAIRS; p++) {
  const cases = read(`pairs-${p}.json`);
  const pair = { pair: p };
  for (const c of cases) {
    const mode = c.grep.includes("select-all") ? "select-all" : "caret";
    const timing = obs(c, /^S\.(select-all|caret)\.\d+\.timing$/);
    if (c.exit !== 0 || timing === undefined) {
      missing.push(
        `pair ${p} ${c.side} ${mode} exited ${c.exit} with ${timing ? "a" : "no"} reading`
      );
      continue;
    }
    pair[`${c.side} ${mode}`] = timing.busyPerChar;
    pair.at ??= c.at;
  }
  for (const key of ["base select-all", "fixed select-all", "base caret", "fixed caret"]) {
    if (pair[key] === undefined) missing.push(`pair ${p} has no ${key} reading`);
    else readings[key] = [...(readings[key] ?? []), pair[key]];
  }
  pairs.push(pair);
}
const selection = { audit: { fixed: fixedAudit, base: baseAudit }, pairs };
if (
  Object.values(readings).every((xs) => xs.length === PAIRS) &&
  Object.keys(readings).length === 4
) {
  selection.spreads = Object.fromEntries(
    Object.entries(readings).map(([k, xs]) => [k, spread(xs)])
  );
  selection.barMs = selection.spreads["base caret"].median + BAR_MS;
  selection.timingPasses = selection.spreads["fixed select-all"].median <= selection.barMs;
  selection.fixedSelectAllAboveBar = pairs
    .filter((p) => p["fixed select-all"] > selection.barMs)
    .map((p) => p.pair);
}
selection.auditPasses =
  fixedAudit === undefined ? undefined : fixedAuditRow.exit === 0 && fixedAudit.beyond === 0;

// Block places.
const places = read("places.json");
const blockPlaces = { profile: {}, timed: {} };
for (const mode of ["caret", "select-all"]) {
  const profiled = row(places, "fixed", `placement cost ${mode} 1804$`);
  const attribution =
    profiled && join(run, "results", profiled.results, "placement-attribution.json");
  const attributed = Boolean(attribution) && existsSync(attribution);
  if (profiled?.exit !== 0 || !attributed) {
    missing.push(
      `the fixed build's ${mode} profile row exited ${profiled?.exit}, ${attributed ? "with" : "with no"} placement-attribution.json`
    );
  } else {
    const a = JSON.parse(readFileSync(attribution, "utf8"));
    const unattributed = [
      a.profiles !== 20 && `has ${a.profiles} profiles, not 20`,
      a.missingRegions.length > 0 && `misses the regions ${a.missingRegions.join(", ")}`,
      a.mappedFrames === 0 && "had no frame that a source map placed",
      a.unmappedScripts.length > 0 && `had scripts no map placed: ${a.unmappedScripts.join(", ")}`,
      // Both readers list card-stack.ts whole, so its samples alone show no reader was found.
      !Object.keys(a.functions).some((key) => !key.startsWith("card-stack.ts:")) &&
        "had no sample in a placement region outside card-stack.ts",
    ].filter(Boolean);
    for (const why of unattributed) missing.push(`the fixed build's ${mode} profile row ${why}`);
    blockPlaces.profile[mode] = {
      medianMs: a.placementMedianMs,
      meanMs: a.placementMeanMs,
      maxMs: a.placementMaxMs,
      profiles: a.profiles,
      functions: a.functions,
      cardStackMedianMs: a.cardStackMedianMs,
      readers: a.readers,
      regions: a.regions,
      mappedFrames: a.mappedFrames,
      unmappedScripts: a.unmappedScripts,
      passes: unattributed.length > 0 ? undefined : a.placementMedianMs <= PLACEMENT_MS,
    };
  }
  for (const side of ["fixed-timed", "base-timed"]) {
    const timedRow = row(places, side, `timed ${mode}$`);
    const timed = obs(timedRow, new RegExp(`^timed\\.${mode}$`));
    if (timedRow?.exit !== 0 || timed === undefined) {
      missing.push(`${side} ${mode} exited ${timedRow?.exit} with ${timed ? "a" : "no"} reading`);
      continue;
    }
    const { medianMs, maxMs, meanMs } = timed;
    blockPlaces.timed[`${side} ${mode}`] = {
      medianMs,
      maxMs,
      meanMs,
      passes: medianMs <= PLACEMENT_MS,
    };
  }
}

const verdicts = {
  "selection cost: audit": selection.auditPasses,
  "selection cost: timing": selection.timingPasses,
  "block places: profile caret": blockPlaces.profile.caret?.passes,
  "block places: profile select-all": blockPlaces.profile["select-all"]?.passes,
  "block places: timed caret": blockPlaces.timed["fixed-timed caret"]?.passes,
  "block places: timed select-all": blockPlaces.timed["fixed-timed select-all"]?.passes,
};
// The failed attempts seq.sh and pairs.sh kept before the attempt each reading comes from.
const listed = (dir, pattern) =>
  existsSync(dir)
    ? readdirSync(dir)
        .filter((name) => pattern.test(name))
        .sort()
    : [];
const retries = {
  cases: listed(join(run, "attempts"), /-case\d+-attempt\d+\.json$/),
  pairs: listed(run, /^pairs-\d+\.attempt\d+\.json$/),
};
const summary = { selection, blockPlaces, verdicts, missing, retries };
writeFileSync(join(run, "summary.json"), `${JSON.stringify(summary, null, 1)}\n`);

const f = (x) => (typeof x === "number" ? Number(x.toFixed(2)) : x);
console.log(`audit, Mod+A: fixed ${JSON.stringify(fixedAudit)}`);
console.log(`audit, Mod+A: base ${JSON.stringify(baseAudit)}`);
for (const [key, s] of Object.entries(selection.spreads ?? {}))
  console.log(`timing ${key}: ${JSON.stringify(s)}`);
console.log(`timing bar: base caret median + ${BAR_MS} = ${selection.barMs} ms`);
console.log("pair | base Mod+A | fixed Mod+A | base caret | fixed caret");
for (const p of pairs) {
  console.log(
    [p.pair, p["base select-all"], p["fixed select-all"], p["base caret"], p["fixed caret"]].join(
      " | "
    )
  );
}
for (const [mode, p] of Object.entries(blockPlaces.profile)) {
  console.log(
    `profile ${mode}: median ${f(p.medianMs)} ms, mean ${f(p.meanMs)}, max ${f(p.maxMs)}, readers ${JSON.stringify(p.readers)}, functions ${JSON.stringify(p.functions)}`
  );
}
for (const [key, t] of Object.entries(blockPlaces.timed)) {
  console.log(`timed ${key}: median ${f(t.medianMs)} ms, mean ${f(t.meanMs)}, max ${f(t.maxMs)}`);
}
console.log(
  `retries: ${retries.cases.length} failed case attempts ${JSON.stringify(retries.cases)}, ${retries.pairs.length} failed pair attempts ${JSON.stringify(retries.pairs)}`
);
for (const line of missing) console.log(`MISSING ${line}`);
for (const [name, passes] of Object.entries(verdicts)) {
  console.log(`VERDICT ${name}: ${passes === undefined ? "no reading" : passes ? "pass" : "fail"}`);
}
const failed = Object.values(verdicts).some((passes) => passes === false);
process.exit(failed ? 3 : missing.length > 0 ? 1 : 0);

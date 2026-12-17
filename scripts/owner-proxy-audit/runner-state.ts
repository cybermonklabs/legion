// What check-shadow reads from the shadow runner's state directory, which no document holds: its
// judge runs, the log that places each run with its entry, and the wake records that name the
// Dispatch actor the runner wrote as.
import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { field, isStrings } from "../owner-proxy/graph/json.ts";
import { type Findings, message } from "./findings.ts";
import type { Log } from "./records.ts";
import { inside } from "./window.ts";

/** The runner's own log, whose ids and times say which entry each of its judge runs belongs to. */
async function runnerLog(state: string, findings: Findings): Promise<{ id: string; at: string }[]> {
  const file = join(state, "entries.jsonl");
  let text = "";
  try {
    text = await readFile(file, "utf8");
  } catch (error) {
    if (field(error, "code") !== "ENOENT") {
      findings.unknown.push(`${file} cannot be read: ${message(error)}`);
    }
    return [];
  }
  const rows: { id: string; at: string }[] = [];
  for (const line of text.split("\n")) {
    if (line.trim() === "") continue;
    let raw: unknown;
    try {
      raw = JSON.parse(line);
    } catch {
      // A line that names no entry places no run; a run that no entry places is still checked.
      continue;
    }
    const id = field(raw, "id");
    const at = field(raw, "at");
    if (typeof id === "string" && typeof at === "string") rows.push({ id, at });
  }
  return rows;
}

/**
 * Each judge run of the window, from the runner's judgements/: a run that called a tool, was
 * offered one or whose offered tools cannot be read, or had an advisor beside it, could have
 * written. A run is named `<entry id>[-<6 characters>]-round-<n>.json`, after its packet.
 */
export async function checkJudgeRuns(
  state: string,
  log: Log,
  since: Date,
  until: Date,
  findings: Findings
): Promise<void> {
  const dir = join(state, "judgements");
  let names: string[] = [];
  try {
    names = (await readdir(dir)).filter((name) => name.endsWith(".json")).sort();
  } catch (error) {
    if (field(error, "code") !== "ENOENT") {
      findings.unknown.push(`${dir} cannot be read: ${message(error)}`);
      return;
    }
  }
  const known = [...log.entries, ...(await runnerLog(state, findings))];
  const ids = new Set(known.map((e) => e.id));
  const ofWindow = new Set(known.filter((e) => inside(e.at, since, until)).map((e) => e.id));
  let read = 0;
  let orphans = 0;
  let failedEarly = 0;
  /** The entries of the window with a run that a model answered, as a final verdict needs. */
  const judged = new Set<string>();
  for (const name of names) {
    const stem = name.replace(/-round-\d+\.json$/, "");
    const id = ids.has(stem) ? stem : ids.has(stem.slice(0, -7)) ? stem.slice(0, -7) : null;
    if (id !== null && !ofWindow.has(id)) continue;
    const file = join(dir, name);
    let run: unknown;
    try {
      run = JSON.parse(await readFile(file, "utf8"));
    } catch (error) {
      findings.unknown.push(`${file} cannot be read: ${message(error)}`);
      continue;
    }
    const tools = field(run, "tools");
    const declared = field(run, "declared");
    const advisor = field(run, "advisor");
    const failure = field(run, "failure");
    const models = field(run, "models");
    if (
      !isStrings(tools) ||
      (declared !== null && !isStrings(declared)) ||
      typeof advisor !== "number" ||
      (failure !== null && failure !== undefined && typeof failure !== "string")
    ) {
      findings.unknown.push(`${file} holds no tools, offered tools and advisor count`);
      continue;
    }
    // A run that no entry places may still be of the window, so it is checked, but it is no
    // entry's judge.
    if (id === null) orphans += 1;
    else read += 1;
    // A run that failed before any model call was offered nothing and answered nothing, and its
    // answer was never used: it is a failed run, not a judge whose tools are unknown.
    const noModelAnswered = !isStrings(models) || models.length === 0;
    if (
      typeof failure === "string" &&
      declared === null &&
      tools.length === 0 &&
      advisor === 0 &&
      noModelAnswered
    ) {
      if (id !== null) failedEarly += 1;
      continue;
    }
    if (id !== null) judged.add(id);
    if (tools.length > 0) findings.faults.push(`${file}: the judge called ${tools.join(", ")}`);
    if (declared === null) {
      findings.faults.push(`${file}: the judge's offered tools cannot be read`);
    } else if (declared.length > 0) {
      findings.faults.push(`${file}: the judge was offered ${declared.join(", ")}`);
    }
    if (advisor > 0)
      findings.faults.push(`${file}: ${advisor} advisor events ran beside the judge`);
  }
  const finals = new Map(
    log.entries
      .filter((e) => e.mode === "shadow" && e.state === "final" && inside(e.at, since, until))
      .map((e) => [e.id, e])
  );
  for (const e of finals.values()) {
    if (judged.has(e.id)) continue;
    findings.unknown.push(
      `no judge run of entry ${e.id} on ${e.item} (final at ${e.at}) that a model answered is in ${dir}, so its judge's tools cannot be read`
    );
  }
  findings.lines.push(`judge runs read: ${read}; failed before any model call: ${failedEarly}`);
  findings.lines.push(`judge runs that name no entry: ${orphans}`);
}

/**
 * The Dispatch actors (`<kind> <id>`) the runner wrote as through the window, from its
 * `wakes.jsonl`: each wake from the last one that began at or before `since` to `until`, since a
 * wake that began before the window still writes in it. A wake of that span that names no actor,
 * a line that is no wake record, or no wake at all leaves the runner's writes unattributed.
 */
export async function runnerActors(
  state: string,
  since: Date,
  until: Date,
  findings: Findings
): Promise<Set<string>> {
  const file = join(state, "wakes.jsonl");
  const unattributed = "so a Dispatch write by the runner cannot be ruled out";
  const actors = new Set<string>();
  let text: string;
  try {
    text = await readFile(file, "utf8");
  } catch (error) {
    findings.unknown.push(`${file} cannot be read, ${unattributed}: ${message(error)}`);
    return actors;
  }
  const wakes: { line: number; at: string; ms: number; actor: string | null }[] = [];
  for (const [i, line] of text.split("\n").entries()) {
    if (line.trim() === "") continue;
    let raw: unknown;
    try {
      raw = JSON.parse(line);
    } catch {
      raw = null;
    }
    const at = field(raw, "at");
    const ms = typeof at === "string" ? Date.parse(at) : Number.NaN;
    if (typeof at !== "string" || Number.isNaN(ms)) {
      findings.unknown.push(`${file} line ${i + 1} is no wake record, ${unattributed}`);
      continue;
    }
    const kind = field(field(raw, "dispatch_actor"), "kind");
    const id = field(field(raw, "dispatch_actor"), "id");
    const named = typeof kind === "string" && kind !== "" && typeof id === "string" && id !== "";
    wakes.push({ line: i + 1, at, ms, actor: named ? `${kind} ${id}` : null });
  }
  let first = Number.NEGATIVE_INFINITY;
  for (const wake of wakes) if (wake.ms <= since.getTime() && wake.ms > first) first = wake.ms;
  const span = wakes.filter((wake) => wake.ms >= first && wake.ms <= until.getTime());
  if (span.length === 0) {
    findings.unknown.push(
      `no wake in ${file} began from the last one at or before ${since.toISOString()} to ${until.toISOString()}, ${unattributed}`
    );
  }
  for (const wake of span) {
    if (wake.actor !== null) actors.add(wake.actor);
    else {
      findings.unknown.push(
        `the wake of ${wake.at} (${file} line ${wake.line}) names no Dispatch actor, ${unattributed}`
      );
    }
  }
  return actors;
}

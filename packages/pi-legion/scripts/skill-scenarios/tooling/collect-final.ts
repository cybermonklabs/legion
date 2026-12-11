#!/usr/bin/env bun
/** collect-final.ts <batch tsv> <jobs.json>: one collection pass for collect-final.sh.
 * Save each ended Job's pod logs, hash-checked store and run evidence, then jobs/<job>.json,
 * to-delete and report.md. Exit 0 when all Jobs are collected without faults, 1 on faults,
 * 3 while collection is pending, and 2 on a missing input or a batch's Job name or store key that
 * is not one path segment (path-segment.ts). Check inputs before any call or write. A pod name
 * from Cloud Logging that is not one path segment ends the pass (exit 1) before its log is written.
 * Packs go through GNU tar with argv, never a shell or filesystem extraction. README.md lists
 * the required inputs and compression programs. */
import { createHash } from "node:crypto";
import {
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import { segmentRefusal } from "./path-segment";

type JsonObject = Record<string, unknown>;
interface Attempt {
  bundle: string;
  run: string;
  end: string | null;
  stop: string | null;
}
interface Run {
  run: string;
  case: unknown;
  walk_steps: number | null;
  walk_phase: unknown;
  phase_changes: number;
  ready: boolean;
  first_turn: unknown;
  end: string | null;
  outcome: unknown;
  pass: unknown;
  smoke_status: unknown;
  stages: unknown;
  clauses: string;
  model: string[];
  causes: string[];
  collected?: boolean;
}
/** A request answered other than 2xx: by the API it asked, or, with `token`, by the metadata server
 * asked for the token of that request. */
class HTTPError extends Error {
  constructor(
    readonly code: number,
    readonly token = false
  ) {
    super(`HTTP ${code}`);
  }
  /** `<what> answered <status>`; for a token request, the metadata server's answer to it. */
  answered(what: string, status = String(this.code)): string {
    return this.token
      ? `the metadata server answered ${status} to the token request for ${what}`
      : `${what} answered ${status}`;
  }
}
function isJsonObject(value: unknown): value is JsonObject {
  return !!value && typeof value === "object" && !Array.isArray(value);
}
function object(value: unknown, source: string): JsonObject {
  if (!isJsonObject(value)) throw new Error(`${source} is no JSON object`);
  return value;
}
function objects(value: unknown, source: string): JsonObject[] {
  if (!Array.isArray(value)) throw new Error(`${source} is no array`);
  return value.map((entry) => object(entry, source));
}
function strings(value: unknown, source: string): string[] {
  if (!Array.isArray(value) || !value.every((entry) => typeof entry === "string")) {
    throw new Error(`${source} is no array of strings`);
  }
  return value;
}
function parseJson(text: string, source: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    throw new Error(`${source} does not parse as JSON`);
  }
}
function readJson(file: string): unknown {
  return parseJson(readFileSync(file, "utf8"), file);
}
function lines(text: string): string[] {
  return text ? text.replace(/\r\n?/g, "\n").replace(/\n$/, "").split("\n") : [];
}
function oneLine(error: unknown): string {
  return (error instanceof Error ? error.message : String(error)).replace(/\r?\n/g, " ");
}
function refuse(message: string): never {
  console.error(`collect-final.ts: ${message}`);
  process.exit(2);
}
function required(name: string, pattern: RegExp, what: string): string {
  const value = process.env[name] ?? "";
  if (!value) {
    refuse(`${name} is unset: it is a required input (tooling/README.md, "Inputs")`);
  }
  if (!pattern.test(value) || value.includes("..")) refuse(`${name} '${value}' is no ${what}`);
  return value;
}
function sha(bytes: Uint8Array): string {
  return createHash("sha256").update(bytes).digest("hex");
}
function parseTime(value: unknown): number {
  if (typeof value !== "string" || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/.test(value)) {
    throw new Error(`invalid UTC timestamp: ${String(value)}`);
  }
  const at = Date.parse(value);
  if (!Number.isFinite(at) || new Date(at).toISOString().replace(".000Z", "Z") !== value) {
    throw new Error(`invalid UTC timestamp: ${value}`);
  }
  return at;
}
function keySince(key: string): string {
  const m = /^(\d{4})(\d{2})(\d{2})t(\d{2})(\d{2})(\d{2})z/.exec(key);
  if (!m) throw new Error(`invalid timestamp in store key ${key}`);
  const stamp = `${m[1]}-${m[2]}-${m[3]}T${m[4]}:${m[5]}:${m[6]}Z`;
  return new Date(parseTime(stamp) - 3_600_000).toISOString().replace(".000Z", "Z");
}
/** A fresh access token from the metadata server. Its HTTP failure is an HTTPError of the token,
 * which the caller's next call retries; every other failure names the metadata server too. */
async function metadataToken(): Promise<string> {
  const metadata = process.env.SKILL_TOOL_METADATA_ENDPOINT || "http://metadata.google.internal";
  const url = `${metadata}/computeMetadata/v1/instance/service-accounts/default/token`;
  const init = { headers: { "Metadata-Flavor": "Google" }, signal: AbortSignal.timeout(30_000) };
  const failed = (error: unknown): never => {
    throw new Error(`the metadata server's token request failed: ${oneLine(error)}`);
  };
  const response = await fetch(url, init).catch(failed);
  if (!response.ok) throw new HTTPError(response.status, true);
  const token = object(await response.json().catch(failed), "metadata answer").access_token;
  if (typeof token !== "string") throw new Error("metadata answer has no access_token");
  return token;
}
async function request(url: string, data?: object): Promise<Buffer> {
  const token = await metadataToken();
  const answer = await fetch(url, {
    method: data === undefined ? "GET" : "POST",
    headers: {
      Authorization: `Bearer ${token}`,
      "Accept-Encoding": "identity",
      ...(data === undefined ? {} : { "Content-Type": "application/json" }),
    },
    body: data === undefined ? undefined : JSON.stringify(data),
    decompress: false,
    signal: AbortSignal.timeout(300_000),
  });
  if (!answer.ok) throw new HTTPError(answer.status);
  return Buffer.from(await answer.arrayBuffer());
}
const NAME =
  "(?:runs/[A-Za-z0-9_-]+\\.(?:tar\\.gz|row\\.json)|" +
  "smoke/[A-Za-z0-9_-]+\\.(?:tar\\.gz|smoke\\.json))";
const NAME_RE = new RegExp(`^${NAME}$`);
const STORE_RE = new RegExp(`^(stored|got) (${NAME}) sha256 ([0-9a-f]{64})$`);
const CAUSE_MESSAGE = new RegExp(
  "(outbox start waits|admission: an issue waits|" +
    "legion daemon stopp|supervise: (restoring|launching again|launched)|refus|fail)"
);
const RUN_COUNTS =
  "runs: stored / walk / ready / first turn / end / collected / scored / " + "smoke-complete";
const SCORE_COLUMN = "score diagnostics (smoke is unscored)";
const GONE_WITHOUT_END =
  "the Job is gone from the manager, and its newest log has no " +
  "`job: end:` line: its end is unknown";
const ARCHIVE_OPTIONS = ["TAR_OPTIONS", "GZIP", "BZIP", "BZIP2", "XZ_OPT", "XZ_DEFAULTS"];
const PEAK_MEMORY = /peak (\d+ MiB)/;
async function tar(args: string[]): Promise<Buffer> {
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([name]) => !ARCHIVE_OPTIONS.includes(name))
  );
  const child = Bun.spawn(["tar", ...args], {
    env: { ...env, LC_ALL: "C", LANGUAGE: "C" },
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, out, err] = await Promise.all([
    child.exited,
    new Response(child.stdout).arrayBuffer(),
    child.stderr.text(),
  ]);
  if (code !== 0) throw new Error(oneLine(err.trim()) || `tar exited ${code}`);
  return Buffer.from(out);
}
const TAR_ESCAPES: Record<string, string> = {
  a: "\x07",
  b: "\b",
  f: "\f",
  n: "\n",
  r: "\r",
  t: "\t",
  v: "\v",
  "\\": "\\",
};
function memberName(escaped: string): string {
  const bytes = escaped.replace(/\\([0-7]{3}|[abfnrtv\\])/g, (_match, code: string) =>
    code.length === 3 ? String.fromCharCode(Number.parseInt(code, 8)) : TAR_ESCAPES[code]
  );
  return Buffer.from(bytes, "latin1").toString("utf8");
}
async function packReader(file: string, run: string) {
  const args = ["--absolute-names", "--quoting-style=escape", "--file", file];
  const names = lines((await tar(["--list", ...args])).toString("utf8")).map(memberName);
  const types = lines((await tar(["--list", "--verbose", ...args])).toString("utf8"));
  if (names.length !== types.length) throw new Error(`${file}: inconsistent member listings`);
  const members = new Map<string, string>();
  for (const [i, original] of names.entries()) {
    const type = types[i]?.[0];
    const name = original.replace(/\/+$/, "");
    const unsafe = name.split("/").some((part) => !part || part === "." || part === "..");
    if (
      (type !== "-" && type !== "d") ||
      !(name === run || name.startsWith(`${run}/`)) ||
      unsafe ||
      members.has(name)
    ) {
      throw new Error(`unsafe or repeated archive member ${original}`);
    }
    members.set(name, type);
  }
  return async (name: string): Promise<string | null> => {
    const member = `${run}/${name}`;
    const type = members.get(member);
    if (type === undefined || type === "d") return null;
    const bytes = await tar([
      "--extract",
      "--to-stdout",
      "--occurrence=1",
      "--no-recursion",
      "--no-wildcards",
      "--no-unquote",
      ...args,
      "--",
      member,
    ]);
    return bytes.toString("utf8");
  };
}
function attemptsFromLog(log: string[]): Attempt[] {
  const attempts: Attempt[] = [];
  let current: Attempt | null = null;
  for (const line of log) {
    const match = /^skill-scenarios: case (\S+) on (\w+): (\S+)$/.exec(line);
    if (match) {
      if (current) attempts.push(current);
      current = { bundle: match[1], run: match[3], end: null, stop: null };
    } else if (current) {
      const prefix = `${current.run} (`;
      if (line.startsWith(prefix) && /^\w+\): exit=/.test(line.slice(prefix.length))) {
        current.end = line.slice(line.indexOf(": ") + 2);
      } else if (
        line.startsWith("skill-scenarios: ") &&
        !line.startsWith("skill-scenarios: case ")
      ) {
        current.stop = line.slice("skill-scenarios: ".length, "skill-scenarios: ".length + 300);
      } else continue;
      attempts.push(current);
      current = null;
    }
  }
  if (current) attempts.push(current);
  return attempts;
}
async function readPack(file: string, run: string, artifact: string, metadata: JsonObject) {
  const read = await packReader(file, run);
  const normal = await read("row.json");
  const smoke = await read("smoke.json");
  const isSmoke = artifact === "smoke.json";
  if (
    (isSmoke && (normal !== null || (await read("forward.json")) !== null)) ||
    (!isSmoke && (smoke !== null || (await read("smoke-mode")) !== null))
  ) {
    throw new Error("mixed scored and smoke evidence");
  }
  const raw = isSmoke ? smoke : normal;
  if (raw === null) throw new Error(`${artifact} is missing from ${file}`);
  const row = object(parseJson(raw, `${file}/${run}/${artifact}`), artifact);
  const expected = Object.fromEntries(Object.entries(metadata).filter(([key]) => key !== "pack"));
  if (!isDeepStrictEqual(row, expected)) {
    throw new Error(`${artifact} differs between the pack and its stored artifact`);
  }
  if (row.run !== run) throw new Error(`${artifact} names another run`);
  if (
    isSmoke
      ? row.outcome !== "unscored-smoke" ||
        (row.status !== "complete" && row.status !== "rig-error")
      : row.outcome !== "scored" && row.outcome !== "rig-error"
  ) {
    throw new Error(isSmoke ? "invalid unscored smoke artifact" : "invalid normal run outcome");
  }
  const rawRecord = parseJson((await read("record.json")) || "null", `${file}/${run}/record.json`);
  const record = rawRecord === null ? null : object(rawRecord, "record.json");
  const steps = record?.steps ?? [];
  if (!Array.isArray(steps)) throw new Error("record.json steps is no array");
  let firstTurn: unknown = null;
  for (const line of lines((await read("model-standin.jsonl")) || "")) {
    let value: unknown;
    try {
      value = JSON.parse(line);
    } catch {
      continue;
    }
    const entry = object(value, "model-standin.jsonl entry");
    if (entry.answered != null) {
      firstTurn = entry.at ?? null;
      break;
    }
  }
  const out = lines(((await read("out.txt")) || "").trim());
  const diagnostics = isSmoke ? object(row.diagnostics ?? {}, "smoke diagnostics") : row;
  const clauses = objects(diagnostics.clauses || [], "clauses");
  const diagnosticRow = isSmoke ? object(diagnostics.row ?? {}, "smoke diagnostic row") : row;
  const r: Run = {
    run,
    case: row.case ?? null,
    walk_steps: record ? steps.length : null,
    walk_phase: record?.phase ?? null,
    phase_changes:
      ((await read("panes/daemon.log")) || "").split('"msg":"workflow: phase changed"').length - 1,
    ready: (await read("ready.json")) !== null,
    first_turn: firstTurn,
    end: out.at(-1) ?? null,
    outcome: row.outcome,
    pass: diagnosticRow.pass ?? null,
    smoke_status: isSmoke ? row.status : null,
    stages: isSmoke && row.stages !== undefined ? row.stages : {},
    clauses:
      `${clauses.filter((c) => c.pass === true).length} pass, ` +
      `${clauses.filter((c) => c.pass === false).length} fail of ${clauses.length}`,
    model: lines((await read("built-from")) || "").filter((line) => line.startsWith("model ")),
    causes: [],
  };
  if (isSmoke && row.status === "complete") {
    const stages = object(r.stages, "smoke stages");
    const stageNames = ["world", "seed", "walk", "ready", "firstTurn", "end", "score"];
    if (!stageNames.every((stage) => stages[stage] === true)) {
      throw new Error("complete smoke lacks a required stage");
    }
    if (!r.ready || !r.first_turn || !["exit=0", "exit=bound"].includes(r.end || "") || !record) {
      throw new Error("complete smoke lacks its ready, first turn, end or record evidence");
    }
    if (
      !isDeepStrictEqual(r.model, ["model standin/standin-model"]) ||
      !diagnostics.row ||
      !clauses.length
    ) {
      throw new Error("complete smoke lacks plain stand-in provenance or score diagnostics");
    }
  } else if (isSmoke) {
    const error =
      typeof row.error === "string" ? row.error : JSON.stringify(row.error ?? "no reason");
    r.causes.push(`smoke rig failure: ${error.slice(0, 300)}`);
  }
  if (
    (r.outcome !== "scored" && r.smoke_status !== "complete") ||
    !(r.end || "").startsWith("exit=")
  ) {
    const err = await read("rig-error.txt");
    if (err)
      r.causes.push(
        ...lines(err.trim())
          .slice(0, 2)
          .map((line) => `rig-error.txt: ${line.slice(0, 300)}`)
      );
    const counts = new Map<string, { message: string; keep: string; count: number }>();
    for (const line of lines((await read("logs/entry.log")) || "")) {
      const s = line.trim();
      if (
        /^(--- FAIL|label-texts:)/.test(s) ||
        /_test\.go:\d+: (timed out|.*(refus|fail))/.test(s)
      ) {
        r.causes.push(`entry.log: ${s.slice(0, 300)}`);
      } else if (s.startsWith("{")) {
        let value: unknown;
        try {
          value = JSON.parse(s);
        } catch {
          continue;
        }
        const entry = object(value, "entry.log entry");
        const msg = entry.msg ?? "";
        if (typeof msg !== "string") throw new Error("entry.log msg is no string");
        if (CAUSE_MESSAGE.test(msg) && !msg.includes("leak check")) {
          const keep = JSON.stringify(
            Object.fromEntries(
              ["issue", "tree", "step", "state", "claim", "children", "cause"]
                .filter((key) => key in entry)
                .map((key) => [key, entry[key]])
            )
          );
          const message = msg.slice(0, 160);
          const key = JSON.stringify([message, keep]);
          counts.set(key, { message, keep, count: (counts.get(key)?.count ?? 0) + 1 });
        }
      }
    }
    for (const entry of [...counts.values()].sort((a, b) => b.count - a.count).slice(0, 6)) {
      r.causes.push(`entry.log x${entry.count}: ${entry.message} ${entry.keep}`);
    }
    r.causes.push(
      ...lines((await read("fixture.log")) || "")
        .filter((line) =>
          /INVALID_|HTTP [45]\d\d|\b[45]\d\d \{|no document holds|[Ee]rror:/.test(line)
        )
        .slice(0, 2)
        .map((line) => `fixture.log: ${line.trim().slice(0, 300)}`)
    );
  }
  return r;
}
// Only report columns retain the former scalar spelling; JSON remains native JSON.
function reportValue(value: unknown): string {
  if (value === true) return "True";
  if (value === false) return "False";
  return value == null ? "None" : String(value);
}
function tableRow(values: unknown[]): string {
  return `| ${values.map(reportValue).join(" | ")} |`;
}
function report(batch: string, rows: string[][], col: string, faultsNow: number): number {
  const collected = rows
    .map(([, job]) => path.join(col, "jobs", `${job}.json`))
    .filter(existsSync)
    .map((file) => object(readJson(file), file));
  const output = [
    `# Smoke batch ${batch}: ${collected.length} of ${rows.length} Jobs collected`,
    "",
    tableRow([
      "World",
      "Job",
      "conditions",
      "job end",
      "peak memory",
      "log sha256 (lines)",
      "the model",
      RUN_COUNTS,
      "store objects matched",
      "faults",
    ]),
    "|---|---|---|---|---|---|---|---|---|---|",
  ];
  for (const job of collected) {
    const endLines = strings(job.end_lines, "end_lines");
    const end = endLines.find((line) => line.startsWith("job: end:"));
    const memory = endLines.find((line) => line.startsWith("job: memory:"));
    // A memory line with no peak is a fault of its Job (main); its column reads "?".
    const peak = memory === undefined ? null : PEAK_MEMORY.exec(memory);
    const runs = objects(job.runs, "runs");
    const counts = [
      runs.length,
      runs.filter((r) => r.walk_steps).length,
      runs.filter((r) => r.ready).length,
      runs.filter((r) => r.first_turn).length,
      runs.filter((r) => typeof r.end === "string" && r.end.startsWith("exit=")).length,
      runs.filter((r) => r.collected).length,
      runs.filter((r) => r.outcome === "scored").length,
      runs.filter((r) => r.smoke_status === "complete").length,
    ].join(" / ");
    const logs = objects(job.pods, "pods")
      .map((p) => `${p.pod} \`${p.sha256}\` (${p.lines})`)
      .join("; ");
    const model =
      strings(job.model_lines, "model_lines")
        .filter((line) => line.startsWith("scored-job: the model:"))
        .map((line) => line.slice(line.indexOf(": ") + 2))
        .join("; ") || "none";
    output.push(
      tableRow([
        job.world,
        job.job,
        job.conditions,
        end === undefined ? "no end line" : end.slice("job: end:".length).trimStart(),
        peak?.[1] ?? "?",
        logs,
        model,
        counts,
        `${job.store_matched} of ${job.store_objects}`,
        strings(job.faults, "faults").length,
      ])
    );
  }
  output.push(
    "",
    tableRow([
      "World",
      "Run",
      "Case",
      "walk (steps, phase; phase changes)",
      "ready.json",
      "first stand-in turn",
      "end",
      "collected",
      SCORE_COLUMN,
    ]),
    "|---|---|---|---|---|---|---|---|---|"
  );
  for (const job of collected)
    for (const r of objects(job.runs, "runs")) {
      const walk = r.walk_steps
        ? `${r.walk_steps}, ${reportValue(r.walk_phase)}; ${r.phase_changes}`
        : "no record.json";
      let score =
        r.outcome === "scored"
          ? `${r.outcome}, pass ${reportValue(r.pass)}, ${r.clauses}`
          : reportValue(r.outcome);
      if (r.smoke_status) {
        score =
          `unscored-smoke, ${r.smoke_status}, diagnostic pass ${reportValue(r.pass)}, ` +
          String(r.clauses);
        // Stages that are no JSON object are a fault of the Job (main).
        const stageText = isJsonObject(r.stages)
          ? Object.entries(r.stages).map(([k, v]) => `${k}=${reportValue(v)}`)
          : ["no JSON object"];
        score += `, stages ${stageText.join(", ")}`;
      }
      output.push(
        tableRow([
          job.world,
          r.run,
          r.case,
          walk,
          r.ready ? "yes" : "no",
          r.first_turn || "none",
          r.end || "none",
          r.collected ? "yes" : "no",
          score,
        ])
      );
    }
  output.push("", "## Every stop before the end");
  for (const job of collected) {
    const runs = new Map(objects(job.runs, "runs").map((r) => [r.run, r]));
    for (const attempt of objects(job.attempts, "attempts")) {
      if (attempt.end) continue;
      output.push(
        `- ${job.world} ${attempt.run} (${attempt.bundle}): ` +
          (attempt.stop ? `\`${attempt.stop}\`` : "no end line: the log ends while it runs")
      );
      const run = runs.get(attempt.run);
      for (const cause of run ? strings(run.causes, "causes") : []) output.push(`  - \`${cause}\``);
      if (!run) output.push("  - not in the store");
    }
  }
  output.push("", "## Job lines and faults");
  for (const job of collected) {
    output.push(
      `- ${job.world} ${job.job}: ` +
        strings(job.end_lines, "end_lines")
          .map((line) => `\`${line.slice(0, 200)}\``)
          .join("; ") +
        (job.discarded ? `; ${job.discarded} runs discarded by the cell` : "")
    );
    for (const fault of strings(job.faults, "faults")) output.push(`  - FAULT ${fault}`);
  }
  const file = path.join(col, "report.md");
  writeFileSync(file, `${output.join("\n")}\n`);
  const total = collected.reduce((sum, j) => sum + strings(j.faults, "faults").length, 0);
  console.log(
    `collect-final: ${collected.length} of ${rows.length} Jobs collected; ` +
      `report ${file}; ` +
      `${faultsNow} faults in this call, ${total} total`
  );
  return total ? 1 : collected.length !== rows.length ? 3 : 0;
}
async function main(): Promise<number> {
  if (process.argv.length !== 4) refuse("usage: collect-final.ts <batch tsv> <jobs.json>");
  const [tsv, jobsFile] = process.argv.slice(2);
  let work = path.resolve(required("SKILL_TOOL_WORK", /^[^\n]+$/, "directory"));
  try {
    work = realpathSync(work);
    if (!statSync(work).isDirectory()) refuse(`SKILL_TOOL_WORK '${work}' is no directory`);
  } catch {
    refuse(`SKILL_TOOL_WORK '${work}' is no directory`);
  }
  for (let dir = work; ; dir = path.dirname(dir)) {
    if (existsSync(path.join(dir, ".git")) || existsSync(path.join(dir, ".jj"))) {
      refuse(
        `SKILL_TOOL_WORK '${work}' is inside the checkout ${dir}: ` +
          "name a directory outside every checkout"
      );
    }
    if (path.dirname(dir) === dir) break;
  }
  const namespace = required(
    "SKILL_TOOL_NAMESPACE",
    /^[a-z0-9]([-a-z0-9.]{0,61}[a-z0-9])?$/,
    "namespace name"
  );
  const storePrefix = required(
    "SKILL_TOOL_STORE_PREFIX",
    /^gs:\/\/[a-z0-9][a-z0-9._-]*[a-z0-9]\/([A-Za-z0-9._-]+\/)*$/,
    "gs://<bucket>/<path>/ prefix ending in /"
  );
  const project = required(
    "SKILL_TOOL_LOG_PROJECT",
    /^[a-z][a-z0-9-]{4,28}[a-z0-9]$/,
    "cloud project id"
  );
  const slash = storePrefix.indexOf("/", 5);
  const bucket = storePrefix.slice(5, slash);
  const storePath = storePrefix.slice(slash + 1);
  const storage = process.env.SKILL_TOOL_STORAGE_ENDPOINT || "https://storage.googleapis.com";
  const logging = process.env.SKILL_TOOL_LOGGING_ENDPOINT || "https://logging.googleapis.com";
  const api = `${storage}/storage/v1/b/${bucket}/o`;
  const batch = path.basename(tsv).slice(0, -4);
  const col = path.join(work, "collect", batch);
  const logsDir = path.join(work, "logs");
  const storeDir = path.join(work, "store");
  const rows = lines(readFileSync(tsv, "utf8"))
    .slice(1)
    .map((line) => line.split("\t"));
  // A row's Job names jobs/<job>.json, and its key store/<key>, which a collection deletes and
  // fills: every name is checked first, and the refusal names each bad one.
  const refusals: string[] = [];
  for (const row of rows) {
    if (row.length !== 3) throw new Error(`${tsv}: expected cell, Job and key`);
    for (const [what, name] of [
      ["Job", row[1]],
      ["store key", row[2]],
    ]) {
      const refusal = segmentRefusal(`${tsv} names the ${what}`, name);
      if (refusal) refusals.push(refusal);
    }
  }
  if (refusals.length > 0) refuse(refusals.join("; "));
  mkdirSync(path.join(col, "jobs"), { recursive: true });
  mkdirSync(logsDir, { recursive: true });
  const worldsFile = readFileSync(path.join(import.meta.dir, "worlds.tsv"), "utf8");
  const worlds = new Map(
    lines(worldsFile).map((line): [string, string] => {
      const [world, scenario, kind] = line.split(/\s+/);
      return [`${scenario}:head:${kind}`, world];
    })
  );
  const answer = readFileSync(jobsFile, "utf8").trim();
  const doc = object(answer ? parseJson(answer, jobsFile) : { items: [] }, jobsFile);
  const items =
    doc.kind === "List" ? objects(doc.items ?? [], "Jobs") : doc.kind === "Job" ? [doc] : [];
  const states = new Map<string, { conditions: string; endedAt: unknown }>();
  for (const job of items) {
    const status = object(job.status ?? {}, "Job status");
    const conditions = objects(status.conditions ?? [], "Job conditions").filter(
      (c) => c.status === "True"
    );
    const ended = conditions.find((c) => c.type === "Complete" || c.type === "Failed");
    const name = object(job.metadata, "Job metadata").name;
    if (typeof name !== "string") throw new Error("Job has no name");
    states.set(name, {
      conditions: conditions.map((c) => c.type).join(" "),
      endedAt: ended?.lastTransitionTime,
    });
  }
  async function fromLogging(job: string, since: string) {
    const pods = new Map<string, string[]>();
    let page = "";
    do {
      const filter =
        'resource.type="k8s_container" ' +
        `resource.labels.namespace_name="${namespace}" ` +
        `labels."k8s-pod/job-name"="${job}" timestamp>="${since}"`;
      const body = await request(`${logging}/v2/entries:list`, {
        resourceNames: [`projects/${project}`],
        filter,
        orderBy: "timestamp asc",
        pageSize: 1000,
        ...(page ? { pageToken: page } : {}),
      });
      const result = object(parseJson(body.toString("utf8"), "Cloud Logging answer"), "log answer");
      for (const entry of objects(result.entries ?? [], "log entries")) {
        const labels = object(object(entry.resource, "log resource").labels, "log labels");
        const name = labels.pod_name;
        if (typeof name !== "string") throw new Error("log entry has no pod_name");
        const refusal = segmentRefusal("Cloud Logging names the pod", name);
        if (refusal) throw new Error(refusal);
        const text = entry.textPayload ?? JSON.stringify(entry.jsonPayload ?? {});
        if (typeof text !== "string") throw new Error("log text is no string");
        if (!pods.has(name)) pods.set(name, []);
        pods.get(name)?.push(text.replace(/\n+$/, ""));
      }
      page = typeof result.nextPageToken === "string" ? result.nextPageToken : "";
    } while (page);
    return pods;
  }
  const now = Date.now();
  let faultsNow = 0;
  const toDelete: string[] = [];
  for (const row of rows) {
    const [cell, job, key] = row;
    const done = path.join(col, "jobs", `${job}.json`);
    if (existsSync(done)) {
      console.log(`${job}: collected by an earlier call`);
      continue;
    }
    const state = states.get(job);
    if (state && !state.endedAt) {
      console.log(`${job}: running (${state.conditions || "no condition"})`);
      continue;
    }
    let pods: Map<string, string[]>;
    try {
      pods = await fromLogging(job, keySince(key));
    } catch (error) {
      if (!(error instanceof HTTPError)) throw error;
      console.log(`${job}: ended; ${error.answered("Cloud Logging")}; the next call tries again`);
      continue;
    }
    if (!pods.size) {
      console.log(
        `${job}: ${state ? "ended" : "gone"}; Cloud Logging holds no line of it yet; ` +
          "the next call tries again"
      );
      continue;
    }
    const newest = [...pods.values()].at(-1) ?? [];
    const hasEnd = newest.some((line) => line.startsWith("job: end:"));
    if (!hasEnd && state) {
      const age = now - parseTime(state.endedAt);
      if (age < 600_000) {
        console.log(
          `${job}: ended ${Math.trunc(age / 1000)} s ago; its log has no ` +
            "`job: end:` line in Cloud Logging yet; the next call tries again"
        );
        continue;
      }
    }
    const faults: string[] = [];
    if (!hasEnd)
      faults.push(
        state
          ? "its newest log has no `job: end:` line 10 minutes after the Job ended"
          : GONE_WITHOUT_END
      );
    if (state?.conditions.split(" ").includes("Failed")) {
      faults.push(`the manager reads the Job as ${state.conditions}`);
    }
    const logged = new Map<string, string>();
    const podLogs = [...pods].map(([pod, log]) => {
      const file = path.resolve(logsDir, `${pod}.log`);
      const data = Buffer.from(`${log.join("\n")}\n`);
      writeFileSync(file, data);
      for (const line of log) {
        const match = STORE_RE.exec(line);
        if (match) logged.set(match[2], match[3]);
      }
      return { pod, log: file, sha256: sha(data), lines: log.length };
    });
    const modelLines = [
      ...new Set(
        newest.filter(
          (line) =>
            line.startsWith("scored-job: the model:") || line.startsWith("job: the model stand-in:")
        )
      ),
    ].sort();
    const endLines = newest.filter((line) =>
      [
        "job: end:",
        "job: memory:",
        "job: scored-job.sh exited",
        "job: refused",
        "UNKNOWN",
        "WORLD ",
        "scored-job: rig error",
      ].some((prefix) => line.startsWith(prefix))
    );
    const memory = endLines.find((line) => line.startsWith("job: memory:"));
    if (memory !== undefined && !PEAK_MEMORY.test(memory)) {
      faults.push("its `job: memory:` line has no `peak <n> MiB`");
    }
    const kdir = path.resolve(storeDir, key);
    try {
      if (lstatSync(kdir).isDirectory()) rmSync(kdir, { recursive: true, force: true });
    } catch {
      /* The old rmtree ignored errors. */
    }
    mkdirSync(kdir, { recursive: true });
    mkdirSync(path.join(kdir, "runs"));
    mkdirSync(path.join(kdir, "smoke"));
    const prefix = `${storePath}${key}/`;
    const names: string[] = [];
    let page = "";
    try {
      do {
        const query =
          `?prefix=${encodeURIComponent(prefix)}&fields=items(name),nextPageToken` +
          (page ? `&pageToken=${encodeURIComponent(page)}` : "");
        const result = object(
          parseJson((await request(api + query)).toString("utf8"), "store listing"),
          "store listing"
        );
        for (const item of objects(result.items ?? [], "store objects")) {
          if (typeof item.name !== "string") throw new Error("store object has no name");
          names.push(item.name);
        }
        page = typeof result.nextPageToken === "string" ? result.nextPageToken : "";
      } while (page);
    } catch (error) {
      if (!(error instanceof HTTPError)) throw error;
      console.log(
        `${job}: ${error.answered("the list of its store")}; ` + "the next call tries again"
      );
      continue;
    }
    const matched = new Set<string>();
    for (const name of names) {
      const relative = name.slice(prefix.length);
      if (!NAME_RE.test(relative)) {
        faults.push(`the store holds ${name}, which is no run's object; not downloaded`);
        continue;
      }
      let data: Buffer;
      try {
        data = await request(`${api}/${encodeURIComponent(name)}?alt=media`);
      } catch (error) {
        if (!(error instanceof HTTPError)) throw error;
        faults.push(error.answered(`the get of ${name}`, `HTTP ${error.code}`));
        continue;
      }
      writeFileSync(path.join(kdir, relative), data);
      const hash = sha(data);
      if (!logged.has(relative)) {
        faults.push(`${relative} is in the store and no stored line of the Job's logs names it`);
      } else if (logged.get(relative) !== hash) {
        faults.push(
          `${relative} is ${hash}, and the Job's log stored ${logged.get(relative)}: ` +
            "the object is not the one the Job stored"
        );
      } else matched.add(relative);
    }
    for (const name of logged.keys())
      if (!existsSync(path.join(kdir, name))) {
        faults.push(`the Job's log stored ${name}, and the store does not hold it`);
      }
    const runs: Run[] = [];
    const smokeJob = /-standin-smoke-[0-9a-f]{6}$/.test(key);
    const normalNames = readdirSync(path.join(kdir, "runs"));
    const smokeNames = new Set(readdirSync(path.join(kdir, "smoke")));
    const mixed = new Set(normalNames.filter((name) => smokeNames.has(name)));
    for (const [folder, artifact] of [
      ["runs", "row.json"],
      ["smoke", "smoke.json"],
    ]) {
      if (smokeJob && folder === "runs" && normalNames.length) {
        faults.push("a smoke Job contains normal run objects; none is admitted");
        continue;
      }
      const packs = readdirSync(path.join(kdir, folder)).filter((name) => name.endsWith(".tar.gz"));
      const number = (name: string) => Number(/-(\d+)\.tar\.gz$/.exec(name)?.[1] ?? -1);
      packs.sort((a, b) => number(a) - number(b));
      for (const pack of packs) {
        const run = pack.slice(0, -7);
        if (mixed.has(pack)) {
          faults.push(`${run} has both normal and smoke packs; neither is admitted`);
          continue;
        }
        try {
          const rowFile = path.join(kdir, folder, `${run}.${artifact}`);
          const packFile = path.join(kdir, folder, pack);
          const metadata = object(readJson(rowFile), rowFile);
          if (metadata.pack !== sha(readFileSync(packFile))) {
            throw new Error(`${folder}/${run}.${artifact} names another pack`);
          }
          const r = await readPack(packFile, run, artifact, metadata);
          r.collected =
            matched.has(`${folder}/${pack}`) && matched.has(`${folder}/${run}.${artifact}`);
          if (!r.collected) throw new Error("pack or artifact has no matching stored hash");
          if (r.smoke_status === "rig-error") faults.push(`${run}: ${r.causes.join("; ")}`);
          // readPack checks a complete smoke's stages; a rig-error smoke keeps what it wrote.
          if (!isJsonObject(r.stages)) {
            faults.push(`${folder}/${run}: smoke stages is no JSON object`);
          }
          runs.push(r);
        } catch (error) {
          faults.push(`${folder}/${run}: ${oneLine(error)}`);
        }
      }
    }
    if (smokeJob && runs.length !== 1) {
      faults.push(`one unscored smoke artifact required; found ${runs.length}`);
    }
    const record = {
      cell,
      world: worlds.get(cell) ?? "?",
      job,
      key,
      conditions: state ? state.conditions : "gone",
      pods: podLogs,
      faults,
      has_end_line: hasEnd,
      model_lines: modelLines,
      end_lines: endLines,
      discarded: newest.filter((line) => line.startsWith("discarded ")).length,
      attempts: attemptsFromLog(newest),
      runs,
      store_objects: names.length,
      store_matched: matched.size,
    };
    writeFileSync(done, JSON.stringify(record, null, 1));
    toDelete.push(job);
    faultsNow += faults.length;
    console.log(
      `${job}: collected: ${podLogs.length} pod log(s), ${names.length} store objects, ` +
        `${matched.size} matched, ${faults.length} faults, ${runs.length} stored runs`
    );
    for (const fault of faults) console.log(`FAULT ${job}: ${fault}`);
  }
  writeFileSync(path.join(col, "to-delete"), toDelete.map((job) => `${job}\n`).join(""));
  return report(batch, rows, col, faultsNow);
}
try {
  process.exitCode = await main();
} catch (error) {
  console.error(`collect-final.ts: ${oneLine(error)}`);
  process.exitCode = 1;
}

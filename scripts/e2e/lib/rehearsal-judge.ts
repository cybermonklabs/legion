// scripts/e2e/lib/rehearsal-judge.ts: the judge of a rehearsal drive's record, which
// dispatch-identifier-refusals-recovery.sh's rehearse runs in the harness container from the head's
// tree once the image's container has written the record. The record must bind the run's image,
// pod and history, pass every reachable refusal row of the inventory, carry a kept-code census with
// the proof that its search ran, name no problem, and show that each Dispatch process it started
// was the image's own executable.
//
//   bun scripts/e2e/lib/rehearsal-judge.ts <drive evidence directory> <identifier-inventory.json>
//     with RECOVERY_IMAGE, RECOVERY_INDEX_DIGEST, RECOVERY_COMMIT, BASE_COMMIT, ENFORCEMENT_COMMIT
//     and POD_UID set as the launcher sets them; it exits 0, or throws naming each problem.

export type RehearsalRun = {
  recoveryImage: string;
  recoveryIndexDigest: string;
  recoveryCommit: string;
  baseCommit: string;
  enforcementCommit: string;
  podUID: string;
};

export type RehearsalProcess = { name: string; record: Record<string, unknown> };

type Fields = Record<string, unknown>;

const imageExecutable = "/usr/local/bin/envoy-dispatch";

function fields(value: unknown): Fields {
  return value !== null && typeof value === "object" && !Array.isArray(value) ? (value as Fields) : {};
}

// censusProblems tells a census that ran and found no kept call, as B's own image standing in
// finds none, from one that never ran: only the first names the commits it searched, the search
// it ran and how many files of each tree it read.
function censusProblems(value: unknown, run: RehearsalRun): string[] {
  const census = fields(value);
  if (!Array.isArray(census.kept_code) || !Array.isArray(census.later_writes)) {
    return ["the kept-code record is missing"];
  }
  const missing: string[] = [];
  for (const [field, want] of [
    ["b_commit", run.baseCommit],
    ["h_commit", run.enforcementCommit],
    ["image_commit", run.recoveryCommit],
  ] as const) {
    if (census[field] !== want) missing.push(`${field} is ${JSON.stringify(census[field] ?? null)}, not ${want}`);
  }
  if (typeof census.search !== "string" || census.search === "") missing.push("it names no search");
  const read = fields(census.files_read);
  for (const tree of ["b", "h", "image"]) {
    const files = read[tree];
    if (typeof files !== "number" || !Number.isInteger(files) || files < 1) missing.push(`it read no file of ${tree}`);
  }
  return missing.length ? [`the kept-code census holds no proof that it ran: ${missing.join("; ")}`] : [];
}

export function rehearsalProblems(
  reportValue: unknown,
  inventoryValue: unknown,
  processes: RehearsalProcess[],
  run: RehearsalRun,
): string[] {
  const report = fields(reportValue);
  const inventory = fields(inventoryValue);
  const entries = Array.isArray(inventory.entries) ? inventory.entries.map(fields) : [];
  const rows = entries.filter((entry) => entry.class === "refuses" && !entry.unreachable);
  const image = fields(report.image);
  const history = fields(report.history);
  const problems: string[] = [];
  if (report.passed !== true || report.source_only !== false || report.role !== "Rehearsal") {
    problems.push("the report did not pass as the image role");
  }
  if (
    image.image !== run.recoveryImage ||
    image.platform_digest !== run.recoveryImage.split("@")[1] ||
    image.index_digest !== run.recoveryIndexDigest ||
    image.source_commit !== run.recoveryCommit ||
    image.container !== "rehearsal" ||
    image.pod_uid !== run.podUID
  ) {
    problems.push("the image binding does not name this run");
  }
  if (history.b_commit !== run.baseCommit || history.image_commit !== run.recoveryCommit) {
    problems.push("the history does not name this run");
  }
  const reported = Array.isArray(report.rows) ? report.rows.map(fields) : undefined;
  if (reported?.length !== rows.length || reported.some((row) => row.verdict !== "pass")) {
    problems.push("a refusal row did not run or pass");
  }
  problems.push(...censusProblems(report.kept_code, run));
  if (Array.isArray(report.problems) && report.problems.length !== 0) problems.push("the report names problems");
  for (const { name, record: written } of processes) {
    if (written.executable !== imageExecutable || !/^[0-9a-f]{64}$/.test(String(written.executable_sha256))) {
      problems.push(`${name} ran another executable`);
    }
  }
  if (processes.length === 0) problems.push("no image process was recorded");
  return problems;
}

if (import.meta.main) {
  const [dir, inventoryPath] = process.argv.slice(2);
  if (!dir || !inventoryPath) {
    throw new Error("usage: bun rehearsal-judge.ts <drive evidence directory> <identifier-inventory.json>");
  }
  const required = (name: string): string => {
    const value = process.env[name];
    if (!value) throw new Error(`${name} is required`);
    return value;
  };
  const run: RehearsalRun = {
    recoveryImage: required("RECOVERY_IMAGE"),
    recoveryIndexDigest: process.env.RECOVERY_INDEX_DIGEST ?? "",
    recoveryCommit: required("RECOVERY_COMMIT"),
    baseCommit: required("BASE_COMMIT"),
    enforcementCommit: required("ENFORCEMENT_COMMIT"),
    podUID: required("POD_UID"),
  };
  const processes: RehearsalProcess[] = [];
  for await (const name of new Bun.Glob("processes/*.json").scan(dir)) {
    processes.push({ name, record: fields(await Bun.file(`${dir}/${name}`).json()) });
  }
  const problems = rehearsalProblems(
    await Bun.file(`${dir}/rehearsal-report.json`).json(),
    await Bun.file(inventoryPath).json(),
    processes,
    run,
  );
  if (problems.length) throw new Error(problems.join("; "));
}

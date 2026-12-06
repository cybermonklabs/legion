import { execFileSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import {
  appendFileSync, closeSync, existsSync, lstatSync, mkdirSync, openSync,
  readFileSync, realpathSync, writeFileSync,
} from "node:fs";
import { join, resolve } from "node:path";
import { Ledger, retainedStatus, scanEvidence, writeEvidence } from "./ledger";
import type { ControlDefinition } from "./ledger";
import { checks, validateControls, validateRegistry } from "./registry";
import type { PrivacyCheck } from "./registry";
import { parseOptions, requireOutside, selectedCheck, sourceProvenance } from "./inputs";
import type { Options } from "./inputs";

export const usage = `Usage: bash scripts/e2e/project-privacy.sh --check CHECK --head FULL_SHA --base FULL_SHA
  --evidence-dir DIRECTORY --required-cases 'COMPLETE CANONICAL CASE SET'
  [--private-watch-image IMMUTABLE_IMAGE --private-watch-revision FULL_SHA]

The image/revision flags apply only to c-return-destination-integration.
It also requires the consumer-prepared private PRIVACY_E2E_SCENE_DIR.
Standalone executor: builds; launcher executor: grade; actual-watch executor: paired CI.
No named unit test, printed PASS line, missing client or successful empty binary is a result.
Checks:
${checks.map((check) => `  ${check.id} (${check.executor})`).join("\n")}
`;

type State = {
  schema_version: 1; options: Options; check: PrivacyCheck; attempt: string;
  evidence: string; work: string; source: Record<string, unknown>; command: string[];
  setup_error?: string;
};
type Event = Record<string, unknown>;
const digest = (contents: string | Buffer) => createHash("sha256").update(contents).digest("hex");
const loadState = (work: string): State => JSON.parse(readFileSync(join(work, "run.json"), "utf8"));
const armDirectory = (state: State, arm: string) => join(state.evidence, arm === "positive" ? "positive" : "controls", ...(arm === "positive" ? [] : [arm]));

export function prepare(root: string, work: string, argv: string[]): string {
  validateRegistry();
  const options = parseOptions(argv);
  const check = selectedCheck(options.check);
  requireOutside(root, work);
  const evidenceRoot = requireOutside(root, options.evidenceDir);
  if (check.executor === "paired-ci") {
    const scene = process.env.PRIVACY_E2E_SCENE_DIR;
    if (!scene) throw new Error("absent prepared-scene connection: PRIVACY_E2E_SCENE_DIR");
    requireOutside(root, scene);
    if (resolve(scene) === evidenceRoot || resolve(scene).startsWith(`${evidenceRoot}/`)) throw new Error("private scene must be outside evidence");
  }
  const source = sourceProvenance(root, options, work);
  const attempt = randomUUID();
  const evidence = join(evidenceRoot, `attempt-${attempt}`);
  mkdirSync(evidence, { recursive: true, mode: 0o700 });
  mkdirSync(join(evidence, "logs"));
  mkdirSync(join(work, "private"), { recursive: true, mode: 0o700 });
  writeFileSync(join(work, "private", "credentials.json"), "[]\n", { flag: "wx", mode: 0o600 });
  const state: State = { schema_version: 1, options, check, attempt, evidence, work, source, command: ["bash", "scripts/e2e/project-privacy.sh", ...argv] };
  writeFileSync(join(work, "run.json"), JSON.stringify(state), { flag: "wx", mode: 0o600 });
  return evidence;
}

function nonemptyRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value) && Object.keys(value).length > 0;
}

/** A client can report observations; only this driver calculates its evidence verdict. */
export function consumeEvent(ledger: Ledger, event: Event, ready: boolean): void {
  if (!ready) throw new Error("behavior assertion arrived before successful process startup/authentication");
  if (event.type === "assertion") {
    ledger.recordAssertion(event as Parameters<Ledger["recordAssertion"]>[0]);
  } else if (event.type === "terminal") {
    if (typeof event.case !== "string") throw new Error("terminal result has no case identity");
    // The client cannot supply a terminal verdict. It is derived from completed assertions.
    if ("outcome" in event || "status" in event) throw new Error("client-authored terminal verdict is not an observation");
    ledger.completeCase(event.case);
  } else {
    throw new Error(`unknown process-client event: ${String(event.type)}`);
  }
}

function validateReady(root: string, state: State, event: Event, control?: ControlDefinition): void {
  if (!Array.isArray(event.processes) || !event.processes.length || !Array.isArray(event.binaries) || !event.binaries.length) {
    throw new Error("ready record lacks process identities or binaries");
  }
  if (!nonemptyRecord(event.authentication) || !nonemptyRecord(event.configuration) || !Array.isArray(event.time_bounds)) {
    throw new Error("ready record lacks authentication observations, fixture configuration or time bounds");
  }
  for (const item of event.processes) {
    if (!nonemptyRecord(item) || !Number.isSafeInteger(item.pid) || (item.pid as number) <= 1 || typeof item.name !== "string" || typeof item.start_time !== "string" || typeof item.address !== "string") {
      throw new Error("invalid process identity/address record");
    }
    const stat = readFileSync(`/proc/${item.pid}/stat`, "utf8");
    if (stat.slice(stat.lastIndexOf(") ") + 2).split(/\s+/)[19] !== item.start_time) throw new Error("process identity changed before readiness was recorded");
  }
  for (const item of event.binaries) {
    if (!nonemptyRecord(item) || typeof item.path !== "string" || typeof item.source_root !== "string" || typeof item.sha256 !== "string") throw new Error("invalid binary provenance record");
    requireOutside(root, item.path);
    if (digest(readFileSync(item.path)) !== item.sha256) throw new Error("binary hash differs from the actual executable");
    const source = realpathSync(item.source_root);
    const revision = execFileSync("git", ["-C", source, "rev-parse", "HEAD"], { encoding: "utf8" }).trim();
    if (revision !== state.options.head && !(state.check.id === "c-all-public" && revision === state.options.base)) throw new Error("binary source is neither the supplied head nor its comparison base");
    if (control && item.name === control.binary) {
      if (typeof item.overlay_file !== "string" || typeof item.overlay_sha256 !== "string" || !/^[0-9a-f]{64}$/.test(item.overlay_sha256)) throw new Error("control binary lacks its overlay file/hash");
      requireOutside(root, item.overlay_file);
      if (digest(readFileSync(item.overlay_file)) !== item.overlay_sha256) throw new Error("control overlay file differs from its recorded hash");
      const overlay = JSON.parse(readFileSync(item.overlay_file, "utf8"));
      if (!nonemptyRecord(overlay.Replace)) throw new Error("control overlay has no concrete source replacements");
      const replacements: Record<string, string> = {};
      for (const [original, replacement] of Object.entries(overlay.Replace)) {
        if (typeof replacement !== "string" || !replacement) throw new Error("invalid control overlay replacement");
        requireOutside(root, replacement);
        replacements[original] = digest(readFileSync(replacement));
      }
      item.replacement_sha256 = replacements;
    } else if (item.overlay_file !== undefined || item.overlay_sha256 !== undefined) {
      throw new Error("a control changed a binary outside its declared protection");
    }
    execFileSync("bash", [join(root, "scripts/e2e/lib/built-from.sh"), source, item.path], { stdio: ["ignore", "pipe", "pipe"] });
  }
}

function manifest(state: State, arm: string, control?: ControlDefinition): Record<string, unknown> {
  return {
    schema_version: 1, check: state.check.id, attempt: state.attempt, arm,
    head: state.options.head, comparison_base: state.options.base, source_inputs: state.source,
    executor: state.check.executor, required_cases: state.check.requiredCases,
    command: state.command,
    registry_sha256: digest(JSON.stringify(state.check)),
    toolchain: { bun: Bun.version, node: process.versions.node, platform: process.platform, arch: process.arch },
    ...(control ? { control } : {}),
    ...(state.options.privateWatchImage ? { private_watch_image: state.options.privateWatchImage, private_watch_revision: state.options.privateWatchRevision } : {}),
  };
}

function clientEnvironment(state: State): Record<string, string> {
  const env: Record<string, string> = {
    PATH: process.env.PATH ?? "", HOME: join(state.work, "home"), TMPDIR: join(state.work, "tmp"),
    LEGION_E2E_RUN: state.work, LANG: "C.UTF-8", GIT_TERMINAL_PROMPT: "0",
  };
  // Values are explicit public source/CI inputs or private run-owned file references.
  for (const name of ["PRIVACY_E2E_SCENE_DIR", "GITHUB_ACTIONS", "GITHUB_RUN_ID", "GITHUB_JOB", "GITHUB_SHA", "GITHUB_REF"]) {
    if (process.env[name] !== undefined) env[name] = process.env[name]!;
  }
  return env;
}

async function executeArm(root: string, state: State, control?: ControlDefinition): Promise<boolean> {
  const arm = control?.id ?? "positive";
  const directory = armDirectory(state, arm);
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const ledger = new Ledger(state.check, state.attempt, arm, control);
  const record = manifest(state, arm, control);
  const journal = join(state.work, `${arm}.jsonl`);
  const client = join(root, "scripts/e2e/lib/project-privacy", state.check.client);
  let processStatus = 1;
  let ready = false;
  let failure: string | undefined;
  try {
    if (state.setup_error) throw new Error(state.setup_error);
    if (!existsSync(client) || !lstatSync(client).isFile()) throw new Error(`unavailable process client: ${client.slice(root.length + 1)}`);
    const armWork = join(state.work, arm);
    mkdirSync(armWork, { recursive: true, mode: 0o700 });
    const runFile = join(armWork, "client.json");
    writeFileSync(runFile, JSON.stringify({ ...state, arm, control: control ?? null, arm_work: armWork, arm_evidence: directory, credentials_file: join(state.work, "private", "credentials.json") }), { flag: "wx", mode: 0o600 });
    const log = openSync(join(directory, "client.log"), "wx", 0o600);
    try {
      const child = Bun.spawn(["bash", client, "--run-file", runFile], {
        cwd: root, env: clientEnvironment(state), stdin: "ignore", stdout: "pipe", stderr: log,
      });
      // Keep consuming after a malformed event so a failing client cannot block on a full pipe.
      const reader = child.stdout.getReader();
      const decoder = new TextDecoder("utf-8", { fatal: true });
      let pending = "";
      let journaled = 0;
      const accept = (line: string) => {
        if (failure) return;
        try {
          const event = JSON.parse(line) as Event;
          if (!nonemptyRecord(event)) throw new Error("invalid process event object");
          if (event.type === "ready") {
            if (ready) throw new Error("duplicate process ready record");
            validateReady(root, state, event, control);
            ready = true;
            record.processes = event.processes; record.binaries = event.binaries;
            record.addresses = event.processes; record.fixture_configuration = event.configuration;
            record.authentication = event.authentication; record.observed_time_bounds = event.time_bounds;
          } else if (event.type === "checkpoint") {
            if (!ready || typeof event.id !== "string" || !event.id) throw new Error("checkpoint arrived before ready or has no identity");
            validateReady(root, state, event, control);
            const checkpoints = (record.checkpoints ??= []) as Event[];
            if (checkpoints.some((entry) => entry.id === event.id)) throw new Error("duplicate process checkpoint");
            checkpoints.push(event);
          } else consumeEvent(ledger, event, ready);
          const completed = ledger.events;
          for (const completedEvent of completed.slice(journaled)) {
            appendFileSync(journal, `${JSON.stringify(completedEvent)}\n`, { mode: 0o600 });
          }
          journaled = completed.length;
        } catch (error) { failure = error instanceof Error ? error.message : String(error); }
      };
      for (;;) {
        const chunk = await reader.read();
        if (chunk.done) break;
        pending += decoder.decode(chunk.value, { stream: true });
        let end: number;
        while ((end = pending.indexOf("\n")) !== -1) {
          accept(pending.slice(0, end)); pending = pending.slice(end + 1);
        }
        if (pending.length > 1024 * 1024) { failure = "process event exceeds one MiB"; pending = ""; }
      }
      pending += decoder.decode();
      if (pending) failure ??= "unterminated process event";
      processStatus = await child.exited;
    } finally { closeSync(log); }
    if (!ready) failure ??= "client never completed startup and authentication";
    if (processStatus !== 0) failure ??= `process client exited ${processStatus}; an exit is not a behavior counterexample`;
  } catch (error) { failure = error instanceof Error ? error.message : String(error); }
  record.process_exit_status = processStatus;
  if (failure) {
    record.infrastructure_error = failure;
    ledger.fail(failure);
    console.error(`project-privacy: ${arm}: ${failure}`);
  }
  writeEvidence(directory, record, ledger);
  return !failure && ledger.finish().ok;
}

export async function execute(root: string, work: string): Promise<number> {
  const state = loadState(work);
  mkdirSync(join(work, "home")); mkdirSync(join(work, "tmp"));
  const client = join(root, "scripts/e2e/lib/project-privacy", state.check.client);
  try {
    if (!existsSync(client) || !lstatSync(client).isFile()) throw new Error(`unavailable process client: ${client.slice(root.length + 1)}`);
    const matrix = execFileSync("bash", [client, "--controls", "--check", state.check.id], {
      cwd: root, env: clientEnvironment(state), encoding: "utf8", timeout: 30_000,
      stdio: ["ignore", "pipe", "pipe"],
    });
    state.check.controls = validateControls(state.check, JSON.parse(matrix));
  } catch (error) {
    state.setup_error = error instanceof Error ? error.message : String(error);
    state.check.controls = [];
  }
  writeFileSync(join(work, "run.json"), JSON.stringify(state), { mode: 0o600 });
  let ok = await executeArm(root, state);
  for (const control of state.check.controls) {
    if (!await executeArm(root, state, control)) ok = false;
  }
  return ok ? 0 : 1;
}

export function finish(work: string, originalStatus: number): number {
  const state = loadState(work);
  const arms = ["positive", ...state.check.controls.map((control) => control.id)];
  const summaries: Record<string, unknown>[] = [];
  let evidenceStatus = 0;
  for (const arm of arms) {
    const path = join(armDirectory(state, arm), "summary.json");
    if (!existsSync(path)) {
      const control = state.check.controls.find((candidate) => candidate.id === arm);
      const ledger = new Ledger(state.check, state.attempt, arm, control);
      const journal = join(work, `${arm}.jsonl`);
      if (existsSync(journal)) {
        for (const line of readFileSync(journal, "utf8").split("\n").filter(Boolean)) {
          try {
            const event = JSON.parse(line);
            if (event.check !== state.check.id || event.attempt !== state.attempt || event.arm !== arm) throw new Error("journal belongs to another check, attempt or arm");
            if (event.type === "assertion") ledger.recordAssertion(event);
            else if (event.type === "terminal") ledger.completeCase(event.case);
            else throw new Error("unknown journal event");
          } catch {
            ledger.fail("interrupted arm has a malformed observation journal");
            break;
          }
        }
      }
      ledger.fail("arm did not finish");
      writeEvidence(armDirectory(state, arm), { ...manifest(state, arm, control), infrastructure_error: "arm did not finish" }, ledger);
    }
    const summary = JSON.parse(readFileSync(path, "utf8"));
    summaries.push({ arm, ...summary });
    if (!summary.ok) evidenceStatus = 1;
  }
  const counts = summaries.reduce((result, entry) => {
    for (const name of ["passed", "failed", "skipped", "missing"] as const) result[name] += Number(entry[name] ?? 0);
    return result;
  }, { passed: 0, failed: 0, skipped: 0, missing: 0 });
  let credentialScanError: string | undefined;
  const publication = join(work, "publication");
  mkdirSync(publication, { mode: 0o700 });
  const attemptManifest = { ...manifest(state, "attempt"), arm_directories: arms.map((arm) => ({ arm, path: arm === "positive" ? "positive" : `controls/${arm}` })) };
  const attemptSummary = { schema_version: 1, check: state.check.id, attempt: state.attempt, ...counts, ok: false, exit_status: retainedStatus(originalStatus, 0, evidenceStatus), arms: summaries };
  try {
    const credentials: unknown = JSON.parse(readFileSync(join(work, "private", "credentials.json"), "utf8"));
    if (!Array.isArray(credentials) || !credentials.every((value) => typeof value === "string" && value.length > 0) || (!credentials.length && originalStatus === 0 && evidenceStatus === 0)) throw new Error("invalid or empty run-generated credential inventory");
    writeFileSync(join(publication, "manifest.json"), JSON.stringify(attemptManifest), { flag: "wx", mode: 0o600 });
    writeFileSync(join(publication, "summary.json"), JSON.stringify(attemptSummary), { flag: "wx", mode: 0o600 });
    scanEvidence(publication, credentials);
    scanEvidence(state.evidence, credentials);
  } catch (error) {
    evidenceStatus = 1;
    credentialScanError = error instanceof Error ? error.message : "credential scan failed";
  }
  const status = retainedStatus(originalStatus, 0, evidenceStatus);
  attemptSummary.ok = status === 0;
  attemptSummary.exit_status = status;
  writeFileSync(join(state.evidence, "summary.json"), `${JSON.stringify({ ...attemptSummary, credential_scan_passed: !credentialScanError, ...(credentialScanError ? { credential_scan_error: credentialScanError } : {}) }, null, 2)}\n`, { flag: "wx", mode: 0o600 });
  writeFileSync(join(state.evidence, "manifest.json"), `${JSON.stringify(attemptManifest, null, 2)}\n`, { flag: "wx", mode: 0o600 });
  return status;
}

if (import.meta.main) {
  try {
    const [mode, root, work, ...rest] = process.argv.slice(2);
    if (mode === "help") {
      process.stdout.write(usage);
    } else if (mode === "prepare") {
      process.stdout.write(`${prepare(root!, work!, rest)}\n`);
    } else if (mode === "execute") {
      process.exitCode = await execute(root!, work!);
    } else if (mode === "finish") {
      process.exitCode = finish(work!, Number(rest[0]));
    } else throw new Error("unknown runner operation");
  } catch (error) {
    console.error(`project-privacy: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 1;
  }
}

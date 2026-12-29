import { randomUUID } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join, resolve } from "node:path";
import { effectiveMode, loadConfig, type ProxyConfig } from "./config.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { prepareJudgePacket } from "./judge-files.ts";
import { type JudgeJob, judgeFields, matchesWork, readWork, stopIsCurrent } from "./judge-work.ts";
import { LedgerConflictError, openLedger } from "./ledger.ts";
import {
  ledgerRef,
  readLedgerLocation,
  requireCurrentLedger,
  withLedgerLocationLock,
} from "./lifecycle-location.ts";

export interface RunningJudge {
  session: string;
  pid: number;
  completion: Promise<{ exitCode: number; finished: string }>;
}

type PreparePackets = () => Promise<string | undefined>;

export function judgeDirectory(session: string): string {
  if (!/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(session)) {
    throw new Error("A judge session must be a UUID");
  }
  const root = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  return join(root, "legion", "owner-proxy", "judges", session);
}

async function storeJob(job: JudgeJob): Promise<void> {
  const directory = judgeDirectory(job.session);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  await writeFile(join(directory, "job.json"), JSON.stringify(job), { mode: 0o600 });
}

export async function loadJudgeJob(session: string): Promise<JudgeJob> {
  const job: JudgeJob = JSON.parse(
    await readFile(join(judgeDirectory(session), "job.json"), "utf8")
  );
  if (job.session !== session) throw new Error("The judge's saved work has a different session");
  return { ...job, work: readWork(job.work) };
}

export async function withJudgeLedger(session: string, run: (job: JudgeJob) => Promise<void>) {
  const job = await loadJudgeJob(session);
  await withLedgerLocationLock(job.configPath, false, () => {
    if (!job.standalone) job.ledger = readLedgerLocation(job.configPath) ?? job.ledger;
    return run(job);
  });
}

function launch(session: string, background = true): RunningJudge {
  const child = Bun.spawn(
    [
      "flock",
      "-n",
      "-F",
      join(judgeDirectory(session), "process.lock"),
      process.execPath,
      join(import.meta.dir, "judge-run.ts"),
      session,
    ],
    { env: { ...process.env }, stdout: "ignore", stderr: "inherit", stdin: "ignore" }
  );
  const completion = child.exited.then((exitCode) => ({
    exitCode,
    finished: new Date().toISOString(),
  }));
  if (background) child.unref();
  return { session, pid: child.pid, completion };
}

export async function startJudge(
  input: unknown,
  config: ProxyConfig,
  preparePackets?: PreparePackets
): Promise<RunningJudge> {
  const work = readWork(input);
  const standalone = work.entry_id === null;
  if (
    (work.kind === "approvals" || work.kind === "questions") &&
    work.project !== dispatchAskTarget(work.item).project
  ) {
    throw new Error("The work project does not match the ask reference");
  }
  const ref = standalone ? ledgerRef(config.ledger) : requireCurrentLedger(config);
  const ledger = openLedger(ref);
  const records = await ledger.readDays();
  const history = records.filter((entry) => matchesWork(entry, work));
  const latest = history.at(-1);
  const mode = effectiveMode(config, records, work.kind, work.project);
  if (mode === "off" || stopIsCurrent(records))
    throw new Error("This item is outside the running proxy's scope");
  if (
    latest &&
    !["found", "slot_free", "retry", "stale_caught", "cancelled"].includes(latest.type)
  ) {
    throw new LedgerConflictError(`Item already has a judge or verdict: ${work.item}`);
  }
  if (
    work.entry_id !== (latest?.id ?? null) &&
    !(latest?.type === "slot_free" && history.at(-2)?.id === work.entry_id)
  ) {
    throw new LedgerConflictError(`The work item is no longer current: ${work.item}`);
  }
  const packetDir = work.packetDir ?? (await preparePackets?.());
  const job: JudgeJob = {
    work: {
      ...work,
      mode: standalone || work.mode === "shadow" ? "shadow" : mode,
      ...(packetDir ? { packetDir: resolve(packetDir) } : {}),
    },
    session: randomUUID(),
    configPath: config.path,
    checkout: process.cwd(),
    standalone,
    ledger: ref,
    started: new Date().toISOString(),
  };
  await prepareJudgePacket(job, config.owner.email, judgeDirectory(job.session));
  job.started = new Date().toISOString();
  await storeJob(job);
  const claim = await ledger.append(
    newEntry({ ...judgeFields(job), type: "judging", state: "judging", standalone }),
    {
      ifLatest: latest?.id ?? null,
    }
  );
  try {
    return launch(job.session, !standalone);
  } catch (error) {
    await ledger.append(
      newEntry({
        ...judgeFields(job),
        type: "retry",
        state: "retry",
        finished: new Date().toISOString(),
        reason: "The judgement process could not start",
        error: error instanceof Error ? error.message : String(error),
      }),
      { ifLatest: claim.id }
    );
    throw error;
  }
}

function restoredJob(session: string, config: ProxyConfig, claim: ProxyEntry): JudgeJob {
  return {
    work: readWork({ ...claim, entry_id: null, free_at: claim.free_at ?? null }),
    session,
    configPath: config.path,
    ledger: config.ledger,
    checkout: process.cwd(),
    started: typeof claim.started === "string" ? claim.started : claim.at,
    standalone: claim.standalone === true,
  };
}

export async function resumeJudge(
  session: string,
  config?: ProxyConfig,
  preparePackets?: PreparePackets
): Promise<RunningJudge> {
  let job: JudgeJob;
  try {
    job = await loadJudgeJob(session);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    const current = config ?? loadConfig();
    const claim = (await openLedger(requireCurrentLedger(current)).readDays()).findLast(
      (entry) =>
        ["judging", "verdict_before"].includes(entry.type) && entry.judge_session === session
    );
    if (!claim) throw new Error(`No judgement is recorded for session ${session}`);
    job = restoredJob(session, current, claim);
  }
  const current = loadConfig(job.configPath);
  const ref = job.standalone ? job.ledger : requireCurrentLedger(current);
  let save = job.ledger !== ref;
  job.ledger = ref;
  const records = await openLedger(ref).readDays();
  const latest = records.findLast((entry) => matchesWork(entry, job.work));
  if (
    !latest ||
    latest.judge_session !== session ||
    !["judging", "verdict_before"].includes(latest.type)
  ) {
    throw new LedgerConflictError(`Session ${session} does not hold the current judgement claim`);
  }
  if (
    !stopIsCurrent(records) &&
    effectiveMode(current, records, job.work.kind, job.work.project) !== "off"
  ) {
    const path = job.work.packetDir;
    if (
      !path ||
      !(await Bun.file(join(path, "facts.json")).exists()) ||
      !(await Bun.file(join(path, "argument.json")).exists())
    ) {
      job.work.packetDir = await preparePackets?.();
      await prepareJudgePacket(job, current.owner.email, judgeDirectory(session));
      save = true;
    }
  } else if (!job.work.packetDir) {
    save = true;
  }
  if (save) await storeJob(job);
  return launch(session);
}

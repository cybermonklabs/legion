import { constants } from "node:fs";
import { lstat, open } from "node:fs/promises";
import { parseArgs } from "node:util";
import { effectiveMode, loadConfig, type ProxyConfig } from "./config.ts";
import { asObject, field, stringField } from "./json.ts";
import { DispatchRevisionMoved, readJudgeFacts } from "./judge-files.ts";
import { principlesApprovalReason } from "./judge-instructions.ts";
import { judgeKindPolicy } from "./judge-kind-policy.ts";
import { describeDispatchItem, dispatchAskTarget } from "./judge-packet.ts";
import { preloadJudgePolicies } from "./judge-policy-preload.ts";
import {
  type JudgeLaunchResult,
  type JudgePrelaunch,
  resumeJudge,
  startJudge,
} from "./judge-runtime.ts";
import type { JudgeReplayGuidance, JudgeSpecReplayPin } from "./judge-spec-guidance.ts";
import { type JudgeWork, matchesWork, readWork } from "./judge-work.ts";
import { openLedger } from "./ledger.ts";
import { timestampMicros } from "./timestamp.ts";

export { resumeJudge, startJudge } from "./judge-runtime.ts";

interface JudgeCommandDependencies<WorkItem> {
  preparePackets?: (work: WorkItem, config: ProxyConfig) => Promise<string>;
}

function replaySpecPin(value: unknown): JudgeSpecReplayPin {
  const ref = stringField(value, "ref");
  const artifact = stringField(value, "artifact");
  const { nativeVersion, version, approvedAt } = asObject(value) ?? {};
  if (
    !ref ||
    !artifact ||
    typeof nativeVersion !== "number" ||
    !Number.isSafeInteger(nativeVersion) ||
    nativeVersion < 1 ||
    typeof version !== "number" ||
    !Number.isSafeInteger(version) ||
    version < nativeVersion ||
    typeof approvedAt !== "string" ||
    timestampMicros(approvedAt) === undefined
  )
    throw new Error("A replay Spec pin needs an exact reference, version and approval time");
  return { ref, artifact, nativeVersion, version, approvedAt };
}

async function readReplayGuidance(
  work: JudgeWork,
  config: ProxyConfig
): Promise<JudgeReplayGuidance | undefined> {
  const guidanceAt = process.env.OWNER_PROXY_REPLAY_GUIDANCE_AT;
  const socket = process.env.OWNER_PROXY_REPLAY_SOCKET;
  if (
    !socket ||
    work.mode !== "shadow" ||
    work.entry_id !== null ||
    !work.packetDir ||
    config.ledger.startsWith("dispatch://")
  )
    return;
  if (!(await lstat(socket)).isSocket()) throw new Error("Shadow replay needs a private socket");

  const path = process.env.OWNER_PROXY_REPLAY_SPEC_PINS;
  if (guidanceAt !== undefined && timestampMicros(guidanceAt) === undefined)
    throw new Error("Shadow replay needs a valid guidance cutoff");
  if (!path) return guidanceAt ? { guidanceAt } : {};
  if (!guidanceAt) throw new Error("Replay Spec pins need a guidance cutoff");
  const file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  try {
    const info = await file.stat();
    if (!info.isFile() || (info.mode & 0o777) !== 0o600 || info.uid !== process.getuid?.())
      throw new Error("The replay Spec pins must be a private file owned by the judge user");
    const manifest = asObject(JSON.parse(await file.readFile("utf8")));
    if (manifest?.project !== work.project || manifest.at !== guidanceAt)
      throw new Error("The replay pin project or cutoff does not match the work");
    if (!Array.isArray(manifest.documents))
      throw new Error("The replay Spec pins need a document list");
    return { guidanceAt, replayPins: manifest.documents.map(replaySpecPin) };
  } finally {
    await file.close();
  }
}

const holdPrinciplesApproval: JudgePrelaunch = async (job, config) => {
  if (job.work.kind !== "approvals") return undefined;
  const { item } = await readJudgeFacts(job);
  if (item.kind !== "approvals") return undefined;
  return principlesApprovalReason(
    config,
    job.work,
    item.documents.map(({ artifact_id }) => artifact_id),
    job.replayGuidance?.guidanceAt
  );
};

function launchResult(result: JudgeLaunchResult) {
  return "ownerWait" in result
    ? { entry: result.ownerWait }
    : { session: result.session, pid: result.pid };
}

async function startStandaloneJudge(ref: string, config: ProxyConfig, ledger: string) {
  const started = new Date().toISOString();
  for (let attempt = 1; ; attempt++) {
    const item = await describeDispatchItem(ref);
    try {
      return await startJudge(
        { ...item, entry_id: null, free_at: null, mode: "shadow" },
        config,
        undefined,
        ledger,
        started,
        undefined,
        holdPrinciplesApproval
      );
    } catch (error) {
      if (!(error instanceof DispatchRevisionMoved) || attempt === 3) throw error;
    }
  }
}

export async function judgeCommand<WorkItem>(
  args: string[],
  configPath?: string,
  deps: JudgeCommandDependencies<WorkItem> = {}
) {
  const { values } = parseArgs({
    args,
    options: {
      item: { type: "string" },
      ledger: { type: "string" },
      "work-json": { type: "string" },
    },
  });
  if (
    values["work-json"] !== undefined &&
    (values["work-json"] !== "-" || values.item || values.ledger)
  ) {
    throw new Error("Use --work-json - or --item with --ledger");
  }
  const config = loadConfig(configPath);
  if (values["work-json"] === "-") {
    const raw: unknown = JSON.parse(await Bun.stdin.text());
    await preloadJudgePolicies();
    const kind = stringField(raw, "kind");
    const registeredJudge = judgeKindPolicy(kind).judgeCommand;
    if (registeredJudge) {
      const socket = process.env.OWNER_PROXY_REPLAY_SOCKET;
      const localGitHubReplay =
        (kind === "code_owner_reviews" || kind === "deployments") &&
        field(raw, "reason") !== "resume" &&
        field(raw, "entry_id") === null &&
        stringField(raw, "packetDir") &&
        !config.ledger.startsWith("dispatch://") &&
        socket &&
        (await lstat(socket)).isSocket();
      if (!localGitHubReplay) return registeredJudge(raw, config);
    }
    const work = readWork(raw);
    const prepare = () =>
      deps.preparePackets?.(raw as WorkItem, config) ?? Promise.resolve(undefined);
    if (field(raw, "reason") === "resume") {
      const latest = (await openLedger(config.ledger).readDays()).findLast((entry) =>
        matchesWork(entry, work)
      );
      if (
        latest &&
        (latest.type === "judging" || latest.type === "verdict_before") &&
        typeof latest.judge_session === "string"
      ) {
        return launchResult(
          await resumeJudge(latest.judge_session, config, prepare, holdPrinciplesApproval)
        );
      }
    }
    const replayGuidance =
      field(raw, "reason") === "resume" ? undefined : await readReplayGuidance(work, config);
    return launchResult(
      await startJudge(
        work,
        config,
        prepare,
        undefined,
        undefined,
        replayGuidance,
        holdPrinciplesApproval
      )
    );
  }
  if (!values.item || !values.ledger) throw new Error("Use --work-json - or --item with --ledger");
  const { project } = dispatchAskTarget(values.item);
  if (
    effectiveMode(config, [], "approvals", project) === "off" &&
    effectiveMode(config, [], "questions", project) === "off"
  ) {
    throw new Error("This project has no live Dispatch kind");
  }
  const ref = values.ledger;
  const result = await startStandaloneJudge(values.item, config, ref);
  if ("ownerWait" in result) return { entry: result.ownerWait };
  await result.completion;
  const entry = (await openLedger(ref).readDays()).findLast(
    (record) => record.judge_session === result.session
  );
  if (entry?.type !== "verdict")
    throw new Error(String(entry?.reason ?? "The judge did not record a final verdict"));
  return { entry };
}

import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { isAbsolute } from "node:path";

const script = "scripts/e2e/answer-loop.sh";
const workflow = ".github/workflows/answer-loop-proof.yaml";
const sha = /^[0-9a-f]{40}$/;
const digest = /^sha256:[0-9a-f]{64}$/;

function requireRead(condition: unknown, why: string): asserts condition {
  if (!condition) throw new Error(why);
}

function time(value: string): number {
  const parsed = Date.parse(value);
  requireRead(Number.isFinite(parsed), "missing or invalid evidence timestamp");
  return parsed;
}

function treeFile(repo: string, revision: string, path: string): boolean {
  requireRead(
    isAbsolute(repo) && sha.test(revision),
    "expected absolute repository and full tree revision"
  );
  return (
    execFileSync("git", ["-C", repo, "ls-tree", "--full-tree", revision, "--", path], {
      encoding: "utf8",
    }).length > 0
  );
}

type Merge = { number: number; state: string; mergedAt: string; mergeCommit: { oid: string } };
export type Retirement = {
  legion: string;
  deployment: string;
  reviewedLegionRevision: string;
  run: {
    id: number;
    path: string;
    head_sha: string;
    created_at: string;
    updated_at: string;
    conclusion: string;
    resolvedLegionRevision: string;
    storeRevisions: { files: string; postgres: string };
  };
  scriptDeletion: Merge;
  workflowDeletion: Merge;
};

export function readAnswerProofRetirement({
  legion,
  deployment,
  reviewedLegionRevision,
  run,
  scriptDeletion,
  workflowDeletion,
}: Retirement): void {
  requireRead(
    Number.isSafeInteger(run.id) &&
      run.id > 0 &&
      run.conclusion === "success" &&
      run.path.split("@")[0] === workflow &&
      run.resolvedLegionRevision === reviewedLegionRevision &&
      run.storeRevisions.files === reviewedLegionRevision &&
      run.storeRevisions.postgres === reviewedLegionRevision,
    "hosted proof is not a successful run of the workflow at the reviewed Legion revision"
  );
  requireRead(
    treeFile(legion, run.resolvedLegionRevision, script),
    "hosted Legion revision lacks the script"
  );
  requireRead(
    treeFile(deployment, run.head_sha, workflow),
    "hosted deployment revision lacks the workflow"
  );
  requireRead(
    scriptDeletion.number === 6665 &&
      scriptDeletion.state === "MERGED" &&
      workflowDeletion.number === 13636 &&
      workflowDeletion.state === "MERGED",
    "expected both retirement merge receipts"
  );
  requireRead(
    !treeFile(legion, scriptDeletion.mergeCommit.oid, script),
    "old Legion script is still present in the merged tree"
  );
  requireRead(
    !treeFile(deployment, workflowDeletion.mergeCommit.oid, workflow),
    "old deployment workflow is still present in the merged tree"
  );
  requireRead(
    time(run.created_at) <= time(run.updated_at) &&
      time(run.updated_at) < time(scriptDeletion.mergedAt) &&
      time(scriptDeletion.mergedAt) < time(workflowDeletion.mergedAt),
    "retirement order must be hosted proof, Legion script deletion, then workflow deletion"
  );
}

// The second of each runtime change and the pause-only change tests the runtimes in that tree.
export function readA25CombinedHead(
  first: "answer" | "pause-only",
  answerRuntime: string,
  heads: { revision: string; runtimes: string[]; combined: string[] }[]
): void {
  requireRead(
    heads.length === 2 && heads[0].revision !== heads[1].revision,
    "expected two distinct merge heads"
  );
  for (const head of heads)
    requireRead(sha.test(head.revision), "expected an exact merge-head revision");
  requireRead(
    heads[0].combined.length === 0 &&
      heads[0].runtimes.includes(answerRuntime) === (first === "answer"),
    "first change cannot report the combined A25 result"
  );
  const [, second] = heads;
  requireRead(
    second.runtimes.includes(answerRuntime) &&
      second.combined.length === second.runtimes.length &&
      new Set(second.runtimes).size === second.runtimes.length &&
      new Set(second.combined).size === second.combined.length &&
      second.runtimes.every((runtime) => second.combined.includes(runtime)),
    "second change must test every runtime in the combined tree"
  );
}

export function readLegacyAccountTrade(input: {
  session: string;
  ranAt: string;
  holding: { session: string; account: string };
  trade: { subject: string; heldBy: string; requestedBy: string; outcome: string };
}): void {
  const { session, ranAt, holding, trade } = input;
  requireRead(
    session &&
      time(ranAt) < Date.UTC(2026, 10, 1) &&
      holding.session === session &&
      holding.account === "legion-worker",
    "subject must actually be held by legion-worker, not merely old"
  );
  requireRead(
    trade.subject === session &&
      trade.heldBy === holding.account &&
      trade.requestedBy === "legion-infra-worker" &&
      trade.outcome === "success",
    "missing successful trade through the configured legacy account pair"
  );
}

type WorkloadObject = {
  kind: string;
  metadata: { uid: string; name: string; resourceVersion: string };
};
export function readNoNewAnswerWorker(input: {
  anchorUID: string;
  deliveryAt: string;
  replyAt: string;
  watches: {
    kind: "Pod" | "Sandbox";
    from: string;
    through: string;
    startResourceVersion: string;
    events: { type: string; object: WorkloadObject }[];
  }[];
}): void {
  const { anchorUID, watches, deliveryAt, replyAt } = input;
  requireRead(
    anchorUID && time(deliveryAt) < time(replyAt) && watches.length === 2,
    "missing delivery interval or watch"
  );
  for (const kind of ["Pod", "Sandbox"]) {
    const [watch, ...duplicates] = watches.filter((entry) => entry.kind === kind);
    requireRead(
      watch &&
        duplicates.length === 0 &&
        watch.startResourceVersion &&
        time(watch.from) <= time(deliveryAt) &&
        time(watch.through) >= time(replyAt),
      `missing full ${kind} watch`
    );
    for (const event of watch.events) {
      requireRead(event.type !== "ERROR", `${kind} watch lost continuity`);
      if (event.type === "BOOKMARK") continue;
      requireRead(
        event.object.kind === kind && event.object.metadata.uid,
        `malformed ${kind} watch event`
      );
      requireRead(
        event.type !== "ADDED",
        `new ${kind} observed during the answer: ${event.object.metadata.name}`
      );
      requireRead(
        event.type !== "DELETED" || event.object.metadata.uid !== anchorUID,
        "evidence anchor was deleted"
      );
    }
  }
}

export function readAnswerAuthorization(input: {
  pod: Record<string, string>;
  sandbox: { ownPodRunning: boolean; foreign: string; shared: string };
  fenceMessage: string;
}): void {
  for (const verb of ["create", "delete", "update", "patch"]) {
    requireRead(
      input.pod[verb]?.trim() === "no",
      `daemon's effective Pod ${verb} permission was not denied`
    );
  }
  requireRead(input.sandbox.ownPodRunning, "own-account Sandbox did not start its pod");
  requireRead(
    input.fenceMessage && input.sandbox.foreign.includes(input.fenceMessage),
    "foreign account was not denied by the Sandbox fence"
  );
  requireRead(
    input.sandbox.shared.includes(input.fenceMessage),
    "legion-worker was not denied by the Sandbox fence"
  );
}

export type Activation = {
  repo: string;
  requiredMerges: string[];
  expected: { revision: string; imageID: string; deployment: string };
  installed: { revision: string; imageID: string; deployment: string };
  compatibleServices: {
    service: "broker" | "dispatch" | "listener";
    expected: { revision: string; imageID: string };
    installed: { revision: string; imageID: string };
    requiredMerges: string[];
  }[];
  registration: { revision: string; conclusion: string };
  anchor: { deployment: string; conclusion: string };
  fence: { deployment: string; conclusion: string };
  configCheck: { imageID: string; deployment: string; status: number; output: string };
};

export function readAnswerActivation(input: Activation): void {
  const { expected, installed, registration, anchor, fence, configCheck } = input;
  requireRead(
    sha.test(installed.revision) &&
      digest.test(installed.imageID) &&
      sha.test(installed.deployment) &&
      installed.revision === expected.revision &&
      installed.imageID === expected.imageID &&
      installed.deployment === expected.deployment,
    "installed source, image or deployment does not match the pins"
  );
  requireRead(
    isAbsolute(input.repo) && input.requiredMerges.length > 0,
    "missing release ancestry evidence"
  );
  for (const merge of input.requiredMerges) {
    requireRead(sha.test(merge), "a required merge is not an exact revision");
    execFileSync("git", [
      "-C",
      input.repo,
      "merge-base",
      "--is-ancestor",
      merge,
      installed.revision,
    ]);
  }
  for (const name of ["broker", "dispatch", "listener"]) {
    const [service, ...duplicates] = input.compatibleServices.filter(
      (entry) => entry.service === name
    );
    requireRead(
      service &&
        duplicates.length === 0 &&
        sha.test(service.installed.revision) &&
        digest.test(service.installed.imageID) &&
        service.installed.revision === service.expected.revision &&
        service.installed.imageID === service.expected.imageID &&
        service.requiredMerges.length > 0,
      `missing revision, image or required merges for installed ${name}`
    );
    for (const merge of service.requiredMerges) {
      requireRead(sha.test(merge), `a required ${name} merge is not an exact revision`);
      execFileSync("git", [
        "-C",
        input.repo,
        "merge-base",
        "--is-ancestor",
        merge,
        service.installed.revision,
      ]);
    }
  }
  requireRead(
    registration.revision === installed.revision && registration.conclusion === "success",
    "missing cure evidence for installed daemon source"
  );
  requireRead(
    anchor.deployment === installed.deployment && anchor.conclusion === "success",
    "missing anchor evidence for applied deployment"
  );
  requireRead(
    fence.deployment === installed.deployment && fence.conclusion === "success",
    "missing fence evidence for applied deployment"
  );
  requireRead(
    configCheck.status === 0 &&
      configCheck.imageID === installed.imageID &&
      configCheck.deployment === installed.deployment &&
      /^answers: tools \[[^\]]*\bdispatch\b[^\]]*\]/m.test(configCheck.output) &&
      !/^answers: (?:off|disabled|unavailable)\b/m.test(configCheck.output),
    "stock config check does not show answers on for the installed image and rendered configuration"
  );
}

type RegistrationRequest = { method: string; path: string };
export function readRejectedAnswerRegistration(input: {
  session: string;
  attempt: {
    completed: boolean;
    subject: string;
    reason: "unknown" | "foreign" | "missing-anchor" | "invalid-anchor";
  };
  positive: { kubernetes: RegistrationRequest[]; broker: RegistrationRequest[] };
  rejected: { kubernetes: RegistrationRequest[]; broker: RegistrationRequest[] };
}): void {
  const { attempt, positive, rejected } = input;
  requireRead(
    input.session && attempt.subject === input.session && attempt.completed,
    "missing terminal cure attempt for requested subject"
  );
  const tokenRequest = ({ method, path }: RegistrationRequest) =>
    method === "POST" && /^\/api\/v1\/namespaces\/[^/]+\/serviceaccounts\/[^/]+\/token$/.test(path);
  const registration = ({ method, path }: RegistrationRequest) =>
    method === "POST" && path === "/v1/oauth/exchange/pod-sessions";
  requireRead(
    positive.kubernetes.some(tokenRequest) && positive.broker.some(registration),
    "the fixture request observers never saw a normal TokenRequest and registration"
  );
  requireRead(
    !rejected.kubernetes.some(tokenRequest),
    `${attempt.reason}: unexpected TokenRequest`
  );
  requireRead(!rejected.broker.some(registration), `${attempt.reason}: unexpected registration`);
}

if (import.meta.main) {
  const [mode, record] = process.argv.slice(2);
  requireRead(
    record && isAbsolute(record),
    "usage: bun answer-rollout-audit.ts retirement|authorization|legacy|workload|activation|registration /absolute/evidence.json"
  );
  const input = JSON.parse(readFileSync(record, "utf8"));
  switch (mode) {
    case "retirement":
      readAnswerProofRetirement(input);
      break;
    case "authorization":
      readAnswerAuthorization(input);
      break;
    case "legacy":
      readLegacyAccountTrade(input);
      break;
    case "workload":
      readNoNewAnswerWorker(input);
      break;
    case "activation":
      readAnswerActivation(input);
      break;
    case "registration":
      readRejectedAnswerRegistration(input);
      break;
    default:
      throw new Error(`unknown audit reader: ${mode}`);
  }
  console.log(`${mode}: evidence accepted`);
}

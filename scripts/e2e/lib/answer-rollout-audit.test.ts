import { expect, test } from "bun:test";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import {
  type Activation,
  type Retirement,
  readA25CombinedHead,
  readAnswerActivation,
  readAnswerAuthorization,
  readAnswerProofRetirement,
  readLegacyAccountTrade,
  readNoNewAnswerWorker,
  readRejectedAnswerRegistration,
} from "./answer-rollout-audit";

const stamp = Date.now();
const at = (offset: number) => new Date(stamp + offset * 1000).toISOString();

function repoWithTwoTrees(entry: string): { dir: string; present: string; absent: string } {
  const dir = mkdtempSync(join(tmpdir(), "legion-answer-audit-"));
  const git = (...args: string[]) =>
    execFileSync("git", ["-C", dir, ...args], { encoding: "utf8" }).trim();
  git("init", "--quiet");
  git("config", "user.name", "Private audit fixture");
  git("config", "user.email", "audit-fixture@example.invalid");
  git("config", "core.hooksPath", "/dev/null");
  const file = join(dir, entry);
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(file, "fixture entry point\n", { mode: 0o600 });
  git("add", "--", entry);
  git("commit", "--quiet", "--no-gpg-sign", "-m", "Fixture entry point present");
  const present = git("rev-parse", "HEAD");
  // Change only the fixture's index; preserve the file and the repository for evidence.
  git("rm", "--quiet", "--cached", "--", entry);
  git("commit", "--quiet", "--no-gpg-sign", "-m", "Fixture entry point absent from committed tree");
  return { dir, present, absent: git("rev-parse", "HEAD") };
}

test("retires the hosted proof in order and rejects each surviving entry point independently", () => {
  const legion = repoWithTwoTrees("scripts/e2e/answer-loop.sh");
  const deploy = repoWithTwoTrees(".github/workflows/answer-loop-proof.yaml");
  const record: Retirement = {
    legion: legion.dir,
    deployment: deploy.dir,
    reviewedLegionRevision: legion.present,
    run: {
      id: 17,
      storeRevisions: { files: legion.present, postgres: legion.present },
      path: ".github/workflows/answer-loop-proof.yaml@refs/heads/main",
      head_sha: deploy.present,
      created_at: at(0),
      updated_at: at(1),
      conclusion: "success",
      resolvedLegionRevision: legion.present,
    },
    scriptDeletion: {
      number: 6665,
      state: "MERGED",
      mergedAt: at(2),
      mergeCommit: { oid: legion.absent },
    },
    workflowDeletion: {
      number: 13636,
      state: "MERGED",
      mergedAt: at(3),
      mergeCommit: { oid: deploy.absent },
    },
  };
  expect(() =>
    readAnswerProofRetirement({
      ...record,
      scriptDeletion: {
        ...record.scriptDeletion,
        mergeCommit: { oid: legion.present },
      },
    })
  ).toThrow("old Legion script is still present");
  expect(() =>
    readAnswerProofRetirement({
      ...record,
      workflowDeletion: {
        ...record.workflowDeletion,
        mergeCommit: { oid: deploy.present },
      },
    })
  ).toThrow("old deployment workflow is still present");
  expect(() =>
    readAnswerProofRetirement({
      ...record,
      workflowDeletion: {
        ...record.workflowDeletion,
        mergedAt: at(1.5),
      },
    })
  ).toThrow("retirement order");
  expect(() =>
    readAnswerProofRetirement({
      ...record,
      run: {
        ...record.run,
        resolvedLegionRevision: legion.absent,
      },
    })
  ).toThrow("at the reviewed Legion revision");
  expect(() => readAnswerProofRetirement(record)).not.toThrow();
});

for (const first of ["answer", "pause-only"] as const) {
  test(`A25 checks every combined runtime when ${first} merges first, not at the first head`, () => {
    const a = {
      revision: "a".repeat(40),
      runtimes: first === "answer" ? ["Oh My Pi", "harness"] : ["harness"],
      combined: [],
    };
    const b = {
      revision: "b".repeat(40),
      runtimes: ["Oh My Pi", "harness"],
      combined: ["Oh My Pi", "harness"],
    };
    expect(() =>
      readA25CombinedHead(first, "Oh My Pi", [{ ...a, combined: b.combined }, b])
    ).toThrow("first change");
    expect(() =>
      readA25CombinedHead(first, "Oh My Pi", [a, { ...b, combined: ["Oh My Pi"] }])
    ).toThrow("every runtime");
    expect(() => readA25CombinedHead(first, "Oh My Pi", [a, b])).not.toThrow();
  });
}

test("legacy registration rejects an equally old subject already held by the current account", () => {
  const session = "stopped-fixture";
  const record = {
    session,
    ranAt: new Date(Date.UTC(2026, 9, 31)).toISOString(),
    holding: { session, account: "legion-worker" },
    trade: {
      subject: session,
      heldBy: "legion-worker",
      requestedBy: "legion-infra-worker",
      outcome: "success",
    },
  };
  expect(() =>
    readLegacyAccountTrade({ ...record, holding: { session, account: "legion-infra-worker" } })
  ).toThrow("actually be held");
  expect(() =>
    readLegacyAccountTrade({ ...record, trade: { ...record.trade, subject: "other-fixture" } })
  ).toThrow("configured legacy account pair");
  expect(() => readLegacyAccountTrade(record)).not.toThrow();
});

test("detects a worker Pod created and removed between identical inventory snapshots", () => {
  const pod = {
    kind: "Pod",
    metadata: { uid: "transient", name: "short-lived-worker", resourceVersion: "8" },
  };
  const watch = { from: at(0), through: at(3), startResourceVersion: "7" };
  const record = {
    anchorUID: "anchor",
    deliveryAt: at(1),
    replyAt: at(2),
    watches: [
      { ...watch, kind: "Pod" as const, events: [] },
      { ...watch, kind: "Sandbox" as const, events: [] },
    ],
  };
  expect(() =>
    readNoNewAnswerWorker({
      ...record,
      watches: [
        {
          ...record.watches[0],
          events: [
            { type: "ADDED", object: pod },
            {
              type: "DELETED",
              object: { ...pod, metadata: { ...pod.metadata, resourceVersion: "9" } },
            },
          ],
        },
        record.watches[1],
      ],
    })
  ).toThrow("new Pod observed");
  expect(() => readNoNewAnswerWorker(record)).not.toThrow();
});

test("rejects effective Pod update and patch grants, and a Sandbox admitted as legion-worker", () => {
  const fenceMessage = "the project daemon cannot use this worker account";
  const record = {
    pod: { create: "no", delete: "no", update: "no", patch: "no" },
    sandbox: { ownPodRunning: true, foreign: fenceMessage, shared: fenceMessage },
    fenceMessage,
  };
  for (const verb of ["update", "patch"]) {
    expect(() =>
      readAnswerAuthorization({ ...record, pod: { ...record.pod, [verb]: "yes" } })
    ).toThrow(`effective Pod ${verb}`);
  }
  expect(() =>
    readAnswerAuthorization({
      ...record,
      sandbox: { ...record.sandbox, shared: "created (server dry run)" },
    })
  ).toThrow("legion-worker");
  expect(() => readAnswerAuthorization(record)).not.toThrow();
});

test("activation rejects an unrelated installed image and rendered answers-off despite green earlier evidence", () => {
  const legion = repoWithTwoTrees("fixture.txt");
  const installed = {
    revision: legion.absent,
    imageID: `sha256:${"c".repeat(64)}`,
    deployment: "b".repeat(40),
  };
  const record: Activation = {
    repo: legion.dir,
    requiredMerges: [legion.present],
    expected: installed,
    installed,
    compatibleServices: (["broker", "dispatch", "listener"] as const).map((service) => ({
      service,
      expected: installed,
      installed,
      requiredMerges: [legion.present],
    })),
    registration: { revision: installed.revision, conclusion: "success" },
    anchor: { deployment: installed.deployment, conclusion: "success" },
    fence: { deployment: installed.deployment, conclusion: "success" },
    configCheck: {
      imageID: installed.imageID,
      deployment: installed.deployment,
      status: 0,
      output: "Config OK: project=INFRA\nanswers: tools [gh dispatch web_search]\n",
    },
  };
  expect(() =>
    readAnswerActivation({
      ...record,
      installed: { ...installed, imageID: `sha256:${"d".repeat(64)}` },
    })
  ).toThrow("does not match the pins");
  expect(() =>
    readAnswerActivation({
      ...record,
      configCheck: { ...record.configCheck, output: "Config OK\nanswers: off\n" },
    })
  ).toThrow("does not show answers on");
  expect(() => readAnswerActivation(record)).not.toThrow();
});

for (const reason of ["unknown", "foreign", "missing-anchor", "invalid-anchor"] as const) {
  test(`registration observer detects an independent cure bypass for ${reason}`, () => {
    const kubernetes = [
      { method: "POST", path: "/api/v1/namespaces/legion/serviceaccounts/fixture-worker/token" },
    ];
    const broker = [{ method: "POST", path: "/v1/oauth/exchange/pod-sessions" }];
    const subject = `${reason}-session`;
    const observation = {
      session: subject,
      attempt: { completed: true, subject, reason },
      positive: { kubernetes, broker },
      rejected: { kubernetes: [], broker: [] },
    };
    expect(() =>
      readRejectedAnswerRegistration({ ...observation, rejected: { kubernetes, broker: [] } })
    ).toThrow(`${reason}: unexpected TokenRequest`);
    expect(() =>
      readRejectedAnswerRegistration({ ...observation, rejected: { kubernetes: [], broker } })
    ).toThrow(`${reason}: unexpected registration`);
    expect(() => readRejectedAnswerRegistration(observation)).not.toThrow();
  });
}

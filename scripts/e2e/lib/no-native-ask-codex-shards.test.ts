import { expect, test } from "bun:test";
import {
  aggregateCodexShards,
  type CodexShardReport,
  codexShardPlan,
} from "./no-native-ask-codex-shards";

const commit = "6a73a5988429f215fe28e9caecb104309142d820";
const open = "codex-requirements-catalog";
const dispositions = ["codex-plain-resume-after-release", "codex-plain-resume-after-sigkill"];

function fixture(): CodexShardReport[] {
  return codexShardPlan().map(({ shard, names }, i) => ({
    shard,
    commit,
    job: `legion-rt-job-${i}`,
    pod: `legion-rt-pod-${i}`,
    podUid: `pod-uid-${i}`,
    outcomes: [
      ...names.map((name) => ({
        name,
        status: name === open ? ("OPEN" as const) : ("PASS" as const),
        detail: "fixture outcome",
      })),
      ...(shard === "unmanaged"
        ? dispositions.map((name) => ({
            name,
            status: "BLOCKED" as const,
            detail: "on INFRA-10057 https://dispatch.tail12ec1c.ts.net/issues/INFRA-10057 fixture",
          }))
        : []),
    ],
    live: { aborts: 0, wires: 1, panes: 0, execLogs: 0 },
    archive: { aborts: 0, wires: 1, panes: 0, execLogs: 0 },
  }));
}

function control(reports: CodexShardReport[]) {
  const caseName = "codex-control-side-managed-catalog";
  const report = reports.find(({ shard }) => shard === caseName);
  if (!report) throw new Error(`Missing fixture for ${caseName}`);
  return report;
}

test("rejects an absent pod report and names the absent case", () => {
  const reports = fixture();
  const report = control(reports);
  expect(() =>
    aggregateCodexShards(
      commit,
      reports.filter((item) => item !== report)
    )
  ).toThrow(/missing.*codex-control-side-managed-catalog/iu);
});

test("rejects a pod report that drops or repeats its assigned outcome", () => {
  const reports = fixture();
  const report = control(reports);
  const kept = report.outcomes.splice(0);
  expect(() => aggregateCodexShards(commit, reports)).toThrow(
    /missing.*codex-control-side-managed-catalog/iu
  );
  report.outcomes.push(...kept, ...kept);
  expect(() => aggregateCodexShards(commit, reports)).toThrow(
    /duplicate.*codex-control-side-managed-catalog/iu
  );
});

test("rejects reuse of one pod's identity for two reports", () => {
  const reports = fixture();
  const [first] = reports;
  if (!first) throw new Error("Missing fixture");
  control(reports).podUid = first.podUid;
  expect(() => aggregateCodexShards(commit, reports)).toThrow(/duplicate.*pod/iu);
});

test("rejects uninspected hooks and an abort from either check", () => {
  const reports = fixture();
  const report = control(reports);
  report.archive.wires = 0;
  expect(() => aggregateCodexShards(commit, reports)).toThrow(/archive.*no.*inspection/iu);
  report.archive.wires = 1;
  report.archive.aborts = 1;
  expect(() => aggregateCodexShards(commit, reports)).toThrow(/archive.*1 hook abort/iu);
  report.archive.aborts = 0;
  report.live.aborts = 1;
  expect(() => aggregateCodexShards(commit, reports)).toThrow(/live.*1 hook abort/iu);
});

test("requires the Dispatch-managed restart scenario in a mounted pod", () => {
  const name = "codex-dispatch-resume-queued-send";
  expect(codexShardPlan().filter(({ names }) => names.includes(name))).toEqual([
    { shard: name, names: [name] },
  ]);
});

test("retains 76 case outcomes, two linked dispositions, and live coverage from 23 pods", () => {
  const reports = fixture();
  const aggregate = aggregateCodexShards(commit, reports);
  expect(reports).toHaveLength(23);
  expect(reports.find(({ shard }) => shard === "unmanaged")?.outcomes).toHaveLength(56);
  expect(aggregate.outcomes).toHaveLength(78);
  expect(new Set(aggregate.outcomes.map(({ name }) => name)).size).toBe(78);
  expect(
    aggregate.outcomes.find(({ name }) => name === "codex-managed-policy-during-admission")?.status
  ).toBe("PASS");
  expect(
    aggregate.outcomes.filter(({ status }) => status === "OPEN").map(({ name }) => name)
  ).toEqual([open]);
  expect(
    aggregate.outcomes.filter(({ status }) => status === "BLOCKED").map(({ name }) => name)
  ).toEqual(dispositions);
  expect(aggregate.live).toEqual({ aborts: 0, wires: 23, panes: 0, execLogs: 0 });
});

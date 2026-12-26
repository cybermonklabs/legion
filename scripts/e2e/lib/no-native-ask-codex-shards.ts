import { accessSync, constants, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { requireCase } from "./no-native-ask-common";

const expectedCaseCount = 76;
const expectedPodCount = 23;
const expectedResultCount = 78;

export const expectedCaseNames = [
  "codex-startup",
  "codex-first-turn-untrusted",
  "codex-start-plan",
  "codex-start-top-level-tools",
  "codex-start-async",
  "codex-start-async-message",
  "codex-resume",
  "codex-fork",
  "codex-new",
  "codex-subagent",
  "codex-plugin-update",
  "codex-signed-out",
  "codex-full-model-catalog",
  "codex-control-catalog-one-model-omitted",
  "codex-blocks-account-change",
  "codex-control-account-change",
  "codex-requirements-catalog",
  "codex-control-requirements-catalog",
  "codex-managed-question",
  "codex-control-managed-question",
  "codex-managed-message-feature",
  "codex-control-managed-message-feature",
  "codex-system-default-question",
  "codex-cloud-policy-refresh",
  "codex-control-cloud-policy-refresh",
  "codex-refused-mark-after-managed-file-cleared",
  "codex-control-refused-mark",
  "codex-requirements-sqlite-home",
  "codex-control-question-plan",
  "codex-control-question-async",
  "codex-control-catalog",
  "codex-control-message-feature",
  "codex-protected-question-dotted",
  "codex-control-protected-question-dotted",
  "codex-protected-question-nested",
  "codex-control-protected-question-nested",
  "codex-protected-feature-dotted",
  "codex-control-protected-feature-dotted",
  "codex-protected-feature-nested",
  "codex-control-protected-feature-nested",
  "codex-protected-catalog",
  "codex-control-protected-catalog",
  "codex-protected-sqlite-home",
  "codex-control-protected-sqlite-home",
  "codex-standalone-command-exec",
  "codex-plain-shared",
  "codex-nested-shared",
  "codex-nested-no-daemon",
  "codex-plain-receiver-delivery-refusal",
  "codex-control-recognition-delivery",
  "codex-control-recognition-mcp",
  "codex-control-recognition-cli",
  "codex-plain-session-start-open-ask",
  "codex-control-recognition-session-start",
  "codex-exec-matches-dispatch-off",
  "codex-plain-resume-writer-lock",
  "codex-plain-resume-after-release-native",
  "codex-plain-resume-after-sigkill-native",
  "codex-control-post-tool-use-admission",
  "codex-successful-send-one-connection",
  "codex-dispatch-resume-queued-send",
  "codex-control-queue-second-client",
  "codex-managed-policy-during-admission",
  "codex-cold-resume-takes-back-queue",
  "codex-control-cold-resume-keeps-queue",
  "codex-control-private-sqlite",
  "codex-control-sqlite-requirement",
  "codex-host-holds-queue-for-refused-thread",
  "codex-control-host-queue-for-refused-thread",
  "codex-delivery-standby-admission",
  "codex-control-standby-admission",
  "codex-side-question",
  "codex-control-side-catalog",
  "codex-side-question-managed-catalog",
  "codex-control-side-managed-catalog",
  "codex-dispatch-ask-outside-codex",
];

export const expectedBlockedNames = [
  "codex-plain-resume-after-release",
  "codex-plain-resume-after-sigkill",
];

const managedCaseNames = new Set([
  "codex-requirements-catalog",
  "codex-control-requirements-catalog",
  "codex-managed-question",
  "codex-control-managed-question",
  "codex-managed-message-feature",
  "codex-control-managed-message-feature",
  "codex-system-default-question",
  "codex-cloud-policy-refresh",
  "codex-control-cloud-policy-refresh",
  "codex-refused-mark-after-managed-file-cleared",
  "codex-control-refused-mark",
  "codex-requirements-sqlite-home",
  "codex-managed-policy-during-admission",
  "codex-dispatch-resume-queued-send",
  "codex-cold-resume-takes-back-queue",
  "codex-control-cold-resume-keeps-queue",
  "codex-control-private-sqlite",
  "codex-control-sqlite-requirement",
  "codex-host-holds-queue-for-refused-thread",
  "codex-control-host-queue-for-refused-thread",
  "codex-side-question-managed-catalog",
  "codex-control-side-managed-catalog",
]);

export function codexShardPlan() {
  requireCase(
    expectedCaseNames.length === expectedCaseCount &&
      new Set(expectedCaseNames).size === expectedCaseCount &&
      managedCaseNames.size + 1 === expectedPodCount &&
      [...managedCaseNames].every((name) => expectedCaseNames.includes(name)),
    "Unexpected inventory for the Pod-mounted Codex matrix"
  );
  return [
    { shard: "unmanaged", names: expectedCaseNames.filter((name) => !managedCaseNames.has(name)) },
    ...[...managedCaseNames].map((name) => ({ shard: name, names: [name] })),
  ];
}

export function codexShardNames(shard: string) {
  const plan = codexShardPlan().find((entry) => entry.shard === shard);
  requireCase(plan, `Unknown Codex shard ${shard}`);
  return new Set(plan.names);
}

export const managedMount = "/etc/codex";

export function assertCodexShardMount(shard: string) {
  const isMounted = readFileSync("/proc/self/mountinfo", "utf8")
    .split("\n")
    .some((line) => line.split(" ")[4] === managedMount);
  requireCase(
    isMounted === managedCaseNames.has(shard),
    `Wrong ${managedMount} mount for ${shard}`
  );
  if (isMounted) {
    accessSync(managedMount, constants.W_OK | constants.X_OK);
    requireCase(
      readdirSync(managedMount).length === 0,
      `Expected an empty ${managedMount} mount for ${shard}`
    );
  }
}

export type CodexOutcome = {
  name: string;
  status: "PASS" | "OPEN" | "BLOCKED" | "FAIL";
  detail: string;
};

export type CodexHookCounts = { aborts: number; wires: number; panes: number; execLogs: number };

export function emptyHookCounts(): CodexHookCounts {
  return { aborts: 0, wires: 0, panes: 0, execLogs: 0 };
}

export type CodexShardReport = {
  shard: string;
  commit: string;
  job: string;
  pod: string;
  podUid: string;
  outcomes: CodexOutcome[];
  live: CodexHookCounts;
  archive: CodexHookCounts;
};

export const shardReportPrefix = "CODEX SHARD ";

function inspectCounts(shard: string, source: string, counts: CodexHookCounts) {
  const { aborts, wires, panes, execLogs } = counts;
  requireCase(
    [aborts, wires, panes, execLogs].every((count) => Number.isSafeInteger(count) && count >= 0),
    `${shard} ${source} hook inspection has invalid counts`
  );
  requireCase(wires + panes + execLogs > 0, `${shard} ${source} has no hook inspection`);
  requireCase(aborts === 0, `${shard} ${source} reported ${aborts} hook aborts`);
}

export function aggregateCodexShards(commit: string, reports: readonly CodexShardReport[]) {
  const pending = new Map(codexShardPlan().map(({ shard, names }) => [shard, names]));
  const pods = new Set<string>();
  const podUids = new Set<string>();
  const jobs = new Set<string>();
  const outcomes = new Map<string, CodexOutcome>();
  const live = emptyHookCounts();
  for (const report of reports) {
    const { shard, pod, podUid, job } = report;
    const names = pending.get(shard);
    requireCase(
      names && pending.delete(shard),
      `Unexpected or duplicate Codex pod report: ${shard}`
    );
    requireCase(
      report.commit === commit,
      `${shard} ran commit ${report.commit}, expected ${commit}`
    );
    requireCase(
      pod && podUid && job && !pods.has(pod) && !podUids.has(podUid) && !jobs.has(job),
      `${shard} has a missing or duplicate pod or job identity`
    );
    pods.add(pod);
    podUids.add(podUid);
    jobs.add(job);
    inspectCounts(shard, "live", report.live);
    inspectCounts(shard, "archive", report.archive);
    for (const source of ["wires", "panes", "execLogs"] as const) {
      requireCase(
        report.live[source] === report.archive[source],
        `${shard} hook checks disagree on ${source}`
      );
      live[source] += report.live[source];
    }
    const missing = new Set(shard === "unmanaged" ? [...names, ...expectedBlockedNames] : names);
    for (const outcome of report.outcomes) {
      const { name, status, detail } = outcome;
      requireCase(
        missing.delete(name) && !outcomes.has(name),
        `Unexpected or duplicate Codex outcome: ${name} in ${shard}`
      );
      const expected = expectedBlockedNames.includes(name)
        ? "BLOCKED"
        : name === "codex-requirements-catalog"
          ? "OPEN"
          : "PASS";
      requireCase(
        status === expected || (expected !== "BLOCKED" && status === "FAIL"),
        `${name} has invalid status ${status}`
      );
      requireCase(
        typeof detail === "string" && detail.length > 0,
        `${name} has no outcome evidence`
      );
      if (status === "BLOCKED") {
        requireCase(
          detail.startsWith(
            "on INFRA-10057 https://dispatch.tail12ec1c.ts.net/issues/INFRA-10057 "
          ),
          `${name} is missing its linked disposition`
        );
      }
      outcomes.set(name, outcome);
    }
    requireCase(
      missing.size === 0,
      `${shard} report missing Codex outcomes: ${[...missing].join(", ")}`
    );
  }
  requireCase(pending.size === 0, `Missing Codex pod reports: ${[...pending.keys()].join(", ")}`);
  const results = [...outcomes.values()];
  const caseCount = results.filter(({ status }) => status !== "BLOCKED").length;
  requireCase(
    caseCount === expectedCaseCount &&
      results.length === expectedResultCount &&
      reports.length === expectedPodCount,
    `Unexpected Codex matrix counts: ${caseCount} cases, ${results.length} results, ${reports.length} pod reports`
  );
  return { outcomes: results, caseCount, podCount: reports.length, live };
}

export function hookCountsText({ aborts, wires, panes, execLogs }: CodexHookCounts) {
  return `${wires + panes + execLogs ? aborts : "unknown"} hook aborts (${wires} backend wire files, ${panes} untapped pane transcripts, ${execLogs} exec logs)`;
}

if (import.meta.main) {
  const [, , command, commit, directory] = process.argv;
  if (command === "list" && !commit) {
    console.log(JSON.stringify(codexShardPlan()));
  } else {
    requireCase(
      command === "aggregate" && /^[0-9a-f]{40}$/u.test(commit ?? "") && directory,
      "Usage: no-native-ask-codex-shards.ts list | aggregate <commit> <pod-log-directory>"
    );
    const receipts: CodexShardReport[] = [];
    const suffix = ".pod.log";
    const expectedShards = new Set(codexShardPlan().map(({ shard }) => shard));
    for (const file of readdirSync(directory).filter((name) => name.endsWith(suffix))) {
      const shard = file.slice(0, -suffix.length);
      requireCase(expectedShards.has(shard), `Unexpected Codex pod log: ${file}`);
      const log = Bun.file(join(directory, file));
      const transcript = (await log.text()).split("\n");
      const lines = transcript.filter((line) => line.startsWith(shardReportPrefix));
      const [line] = lines;
      requireCase(
        line && lines.length === 1,
        `Expected one Codex pod report in ${log.name}, found ${lines.length}`
      );
      const receipt = JSON.parse(line.slice(shardReportPrefix.length)) as CodexShardReport;
      requireCase(receipt.shard === shard, `${log.name} contains the report for ${receipt.shard}`);
      const exits = transcript.filter((line) => /^LEGION_REMOTE_TEST_EXIT=[0-9]+$/u.test(line));
      requireCase(exits.length === 1, `${log.name} has no unique build service exit marker`);
      requireCase(
        exits[0] === "LEGION_REMOTE_TEST_EXIT=0" ||
          receipt.outcomes.some(({ status }) => status === "FAIL"),
        `${log.name} failed after the Codex report: ${exits[0]}`
      );
      receipts.push(receipt);
    }
    const { outcomes, caseCount, podCount, live } = aggregateCodexShards(commit, receipts);
    for (const { shard, job, pod, live } of receipts) {
      console.log(
        `${shard} ${job}/${pod} both hook checks inspected ${live.wires} backend wire files, ${live.panes} untapped pane transcripts and ${live.execLogs} exec logs`
      );
    }
    for (const { status, name, detail } of outcomes) console.log(`${status} ${name} ${detail}`);
    const counts = ["PASS", "BLOCKED", "OPEN", "FAIL"].map(
      (status) => outcomes.filter((outcome) => outcome.status === status).length
    );
    const [passed, blocked, open, failed] = counts;
    console.log(
      `${outcomes.length} results from the ${caseCount}-case Codex matrix across ${podCount} pods: ${passed} pass, ${blocked} blocked on INFRA-10057, ${open} open, ${failed} fail, ${hookCountsText(live)}`
    );
    if (failed) process.exitCode = 1;
  }
}

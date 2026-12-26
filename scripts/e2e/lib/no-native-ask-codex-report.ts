import { readFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { waitFor } from "./live-conversation-runtime";
import { claudeCases } from "./no-native-ask-claude";
import { type CodexCase, codexCases, KnownCatalogShellCrash } from "./no-native-ask-codex";
import { type Rig, report, requireCase, type Stack } from "./no-native-ask-common";
import { piCases } from "./no-native-ask-pi";

const expectedCaseNames = [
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
  "codex-control-queue-second-client",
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

const expectedBlockedNames = [
  "codex-plain-resume-after-release",
  "codex-plain-resume-after-sigkill",
];

export async function reportCodex(cases: CodexCase[]) {
  const missingCases = new Set(expectedCaseNames);
  const missingBlocks = new Set(expectedBlockedNames);
  for (const { name, open, blockedDisposition } of cases) {
    requireCase(missingCases.delete(name), `Unexpected or duplicate Codex case: ${name}`);
    requireCase(
      Boolean(open) === (name === "codex-requirements-catalog"),
      `Unexpected open status for ${name}`
    );
    if (blockedDisposition) {
      const blocked = blockedDisposition.name;
      requireCase(
        name === `${blocked}-native` && missingBlocks.delete(blocked),
        `Unexpected or duplicate blocked Codex result: ${blocked} for ${name}`
      );
    }
  }
  const missing = [...missingCases, ...missingBlocks];
  requireCase(missing.length === 0, `Missing Codex results: ${missing.join(", ")}`);
  let passed = 0;
  let failed = 0;
  let openCount = 0;
  let blockedCount = 0;
  let hookAbortCount = 0;
  let wiresRead = 0;
  let panesRead = 0;
  let execLogsRead = 0;
  const blockersByIssue = new Map<string, number>();
  for (const { name, run, open, blockedDisposition, hookAudit } of cases) {
    const hookAborts = hookAudit?.aborts ?? [];
    try {
      const result = await run();
      requireCase(hookAborts.length === 0, "A Codex hook exited without a status code");
      if (open) {
        openCount++;
        console.log(`OPEN ${name} ${open} This run passed. ${result}`);
      } else {
        passed++;
        console.log(`PASS ${name} ${result}`);
      }
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      if (open && error instanceof KnownCatalogShellCrash && hookAborts.length === 0) {
        openCount++;
        console.log(`OPEN ${name} ${open} ${message}`);
      } else {
        failed++;
        console.error(`FAIL ${name} ${message.replaceAll(/\s+/gu, " ")}`);
      }
    }
    hookAbortCount += hookAborts.length;
    wiresRead += hookAudit?.wires.size ?? 0;
    panesRead += hookAudit?.panes.size ?? 0;
    execLogsRead += hookAudit?.execLogs.size ?? 0;
    for (const { thread, hook } of hookAborts) {
      console.error(
        `HOOK ABORT ${name} thread=${thread} hook=${hook} exited without a status code`
      );
    }
    if (blockedDisposition) {
      const { name: blocked, issue, url, reason } = blockedDisposition;
      blockedCount++;
      blockersByIssue.set(issue, (blockersByIssue.get(issue) ?? 0) + 1);
      console.log(`BLOCKED ${blocked} on ${issue} ${url} ${reason}`);
    }
  }
  const counts = [
    `${passed} pass`,
    ...Array.from(blockersByIssue, ([issue, count]) => `${count} blocked on ${issue}`),
    `${openCount} open`,
  ];
  if (failed) {
    counts.push(`${failed} fail`);
    process.exitCode = 1;
  }
  const inspected = wiresRead + panesRead + execLogsRead;
  if (!inspected) {
    console.error("FAIL Codex hook inspection found no backend wire files, panes or exec logs");
    process.exitCode = 1;
  }
  console.log(
    `${cases.length + blockedCount} results from the ${cases.length}-case Codex matrix: ${counts.join(", ")}, ${inspected ? hookAbortCount : "unknown"} hook aborts (${wiresRead} backend wire files, ${panesRead} panes, ${execLogsRead} exec logs)`
  );
}

if (import.meta.main) {
  const [, , work, pid, runtime] = process.argv;
  requireCase(
    work && pid && (!runtime || runtime === "codex"),
    "Start this driver with no-native-ask.sh"
  );
  const manifest = join(work, "stack/services.json");
  const stack = await waitFor(
    "the local Dispatch stack",
    async () => {
      let contents: string;
      try {
        contents = await readFile(manifest, "utf8");
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
        process.kill(Number(pid), 0);
        return undefined;
      }
      try {
        return JSON.parse(contents) as Stack;
      } catch (error) {
        throw new Error(`Cannot parse ${manifest}`, { cause: error });
      }
    },
    120_000
  );
  const rig: Rig = {
    root: resolve(import.meta.dir, "../../.."),
    work,
    stack,
    path: `${join(work, "bin")}:${process.env.PATH ?? "/usr/bin:/bin"}`,
  };
  if (!runtime) {
    await report([...(await piCases(rig)), ...(await claudeCases(rig))]);
  }
  await reportCodex(await codexCases(rig));
}

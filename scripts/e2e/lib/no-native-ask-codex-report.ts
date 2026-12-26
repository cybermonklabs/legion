import { readFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { waitFor } from "./live-conversation-runtime";
import { claudeCases } from "./no-native-ask-claude";
import { type CodexCase, codexCases, KnownCatalogShellCrash } from "./no-native-ask-codex";
import { inspectCodexHookEvidence } from "./no-native-ask-codex-hook-evidence";
import {
  assertCodexShardMount,
  type CodexOutcome,
  type CodexShardReport,
  codexShardNames,
  expectedBlockedNames,
  expectedCaseNames,
  hookCountsText,
  shardReportPrefix,
} from "./no-native-ask-codex-shards";
import { envValue, type Rig, report, requireCase, type Stack } from "./no-native-ask-common";
import { piCases } from "./no-native-ask-pi";

export async function reportCodex(cases: CodexCase[], shard?: string) {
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
  const selected = shard && codexShardNames(shard);
  const planned = selected ? cases.filter(({ name }) => selected.has(name)) : cases;
  const outcomes: CodexOutcome[] = [];
  function emit(status: CodexOutcome["status"], name: string, detail: string) {
    outcomes.push({ status, name, detail });
    const line = `${status} ${name} ${detail}`;
    if (status === "FAIL") console.error(line);
    else console.log(line);
  }
  let passed = 0;
  let failed = 0;
  let openCount = 0;
  let hookAbortCount = 0;
  let wiresRead = 0;
  let panesRead = 0;
  let execLogsRead = 0;
  const blockersByIssue = new Map<string, number>();
  for (const { name, run, open, blockedDisposition, hookAudit } of planned) {
    const hookAborts = hookAudit?.aborts ?? [];
    try {
      const result = await run();
      requireCase(hookAborts.length === 0, "A Codex hook exited without a status code");
      if (open) {
        openCount++;
        emit("OPEN", name, `${open} This run passed. ${result}`);
      } else {
        passed++;
        emit("PASS", name, result);
      }
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      if (open && error instanceof KnownCatalogShellCrash && hookAborts.length === 0) {
        openCount++;
        emit("OPEN", name, `${open} ${message}`);
      } else {
        failed++;
        emit("FAIL", name, message.replaceAll(/\s+/gu, " "));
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
      blockersByIssue.set(issue, (blockersByIssue.get(issue) ?? 0) + 1);
      emit("BLOCKED", blocked, `on ${issue} ${url} ${reason}`);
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
  const live = {
    aborts: hookAbortCount,
    wires: wiresRead,
    panes: panesRead,
    execLogs: execLogsRead,
  };
  console.log(
    `${outcomes.length} results from ${shard ? `Codex shard ${shard}` : `the ${planned.length}-case Codex matrix`}: ${counts.join(", ")}, ${hookCountsText(live)}`
  );
  return { outcomes, live };
}

if (import.meta.main) {
  const [, , work, pid, runtime] = process.argv;
  requireCase(
    work && pid && (!runtime || runtime === "codex"),
    "Start this driver with no-native-ask.sh"
  );
  const shard = process.env.NO_NATIVE_ASK_CODEX_SHARD;
  if (shard) {
    requireCase(runtime === "codex", "Select only Codex when running a matrix shard");
    codexShardNames(shard);
    assertCodexShardMount(shard);
  }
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
  const observed = await reportCodex(await codexCases(rig, shard), shard);
  if (shard) {
    const archive = inspectCodexHookEvidence(work);
    const job = envValue("PROOF_JOB_NAME");
    const pod = envValue("PROOF_POD_NAME");
    const podUid = envValue("PROOF_POD_UID");
    const revision = Bun.spawnSync(["git", "rev-parse", "HEAD"], { cwd: rig.root });
    requireCase(revision.exitCode === 0, revision.stderr.toString());
    const receipt: CodexShardReport = {
      shard,
      commit: revision.stdout.toString().trim(),
      job,
      pod,
      podUid,
      ...observed,
      archive,
    };
    console.log(`${shardReportPrefix}${JSON.stringify(receipt)}`);
    if (
      archive.aborts ||
      (["wires", "panes", "execLogs"] as const).some(
        (source) => archive[source] !== observed.live[source]
      )
    ) {
      console.error(`FAIL Codex archive hook inspection for ${shard}: ${hookCountsText(archive)}`);
      process.exitCode = 1;
    }
  }
}

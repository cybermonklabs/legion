import { readFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { waitFor } from "./live-conversation-runtime";
import { claudeCases } from "./no-native-ask-claude";
import { type CodexCase, codexCases, KnownCatalogShellCrash } from "./no-native-ask-codex";
import { type Rig, report, requireCase, type Stack } from "./no-native-ask-common";
import { piCases } from "./no-native-ask-pi";

export async function reportCodex(cases: CodexCase[]) {
  requireCase(cases.length, "No Codex cases were selected");
  let passed = 0;
  let failed = 0;
  let openCount = 0;
  let blockedCount = 0;
  const blockersByIssue = new Map<string, number>();
  for (const { name, run, open, blockedDisposition } of cases) {
    try {
      const result = await run();
      if (open) {
        openCount++;
        console.log(`OPEN ${name} ${open} This run passed. ${result}`);
      } else {
        passed++;
        console.log(`PASS ${name} ${result}`);
      }
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      if (open && error instanceof KnownCatalogShellCrash) {
        openCount++;
        console.log(`OPEN ${name} ${open} ${message}`);
      } else {
        failed++;
        console.error(`FAIL ${name} ${message.replaceAll(/\s+/gu, " ")}`);
      }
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
  console.log(
    `${cases.length + blockedCount} results from the ${cases.length}-case Codex matrix: ${counts.join(", ")}`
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

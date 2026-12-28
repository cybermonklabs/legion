import { expect, spyOn, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { codexCases } from "./no-native-ask-codex";
import { inspectCodexHookEvidence } from "./no-native-ask-codex-hook-evidence";
import { renderedHookAborts } from "./no-native-ask-codex-hooks";
import { reportCodex } from "./no-native-ask-codex-report";
import { requireCase } from "./no-native-ask-common";

const name = "codex-control-private-sqlite";

test("fails the named case for a hook abort in the transcript after it disappears from the screen", async () => {
  const work = mkdtempSync(join(tmpdir(), "codex-hook-transcript-"));
  const diagnostics = spyOn(console, "error").mockImplementation(() => {});
  const output = spyOn(console, "log").mockImplementation(() => {});
  const previousExit = process.exitCode;
  try {
    const evidence = join(work, name);
    mkdirSync(evidence);
    writeFileSync(join(evidence, "plain.screen.txt"), "› Ready for the next turn\n");
    const transcript =
      "\x1b[31m⚠ SessionStart hook exited\x1b[0m without a status code\r\n\x1b[2J› Ready for the next turn\n";
    const path = join(evidence, "plain.untapped.tty");
    writeFileSync(path, transcript);
    expect(inspectCodexHookEvidence(work)).toEqual({ aborts: 1, wires: 0, panes: 1, execLogs: 0 });
    expect(diagnostics).toHaveBeenCalledWith(expect.stringContaining(name));
    const cases = await codexCases({
      root: process.cwd(),
      work,
      path: "",
      stack: { url: "", listener: "", nats: "", person: "", issue: "", tokenFile: "" },
    });
    const target = cases.find((entry) => entry.name === name);
    const audit = target?.hookAudit;
    requireCase(target && audit, "Missing the named managed case or its live hook audit");
    target.run = async () => {
      audit.panes.add(path);
      audit.aborts.push(...renderedHookAborts(transcript, []));
      return "the native turn completed";
    };
    await reportCodex(cases, name);
    expect(process.exitCode).toBe(1);
    expect(diagnostics).toHaveBeenCalledWith(expect.stringContaining(`FAIL ${name}`));
  } finally {
    diagnostics.mockRestore();
    output.mockRestore();
    process.exitCode = previousExit ?? 0;
    rmSync(work, { recursive: true, force: true });
  }
});

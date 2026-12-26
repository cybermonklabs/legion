import { existsSync } from "node:fs";
import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { CodexThread } from "./live-conversation-codex-stage-thread";
import { blocks, type Fields, readObject, text, waitFor } from "./live-conversation-runtime";

export function installedPluginProblem(record: Fields, stage: number): string | undefined {
  const stages = blocks(record.stages);
  const expected = stages[stage];
  if (expected === undefined) {
    return `the stack built ${stages.length} plugins, no plugin ${stage + 1}`;
  }
  const commit = text(expected.commit);
  if (commit === "") return `the stack recorded no commit of plugin ${stage + 1}`;
  const installed = text(record.installed);
  const problem = text(record.problem);
  if (installed !== commit) {
    const copy =
      installed === "" ? "a copy of no stage's build" : `the plugin built from ${installed}`;
    const failed = problem === "" ? "" : `: ${problem}`;
    return `${copy} is installed, not the one built from ${commit} (${text(expected.label)})${failed}`;
  }
  return problem === ""
    ? undefined
    : `the plugin built from ${commit} is installed, but its install failed: ${problem}`;
}

export async function nextPlugin(thread: CodexThread, label: string, stage: number): Promise<void> {
  const { stack, signal, log, pane } = thread;
  for (const file of ["codex-next", "codex-resume"]) {
    await writeFile(join(stack.work, file), "");
    await waitFor(
      `the stack to take ${file}`,
      async () => (existsSync(join(stack.work, file)) ? undefined : true),
      600_000,
      signal
    );
  }
  const record = readObject(await readFile(join(stack.work, "codex-plugins.json"), "utf8"));
  await log("plugin installed", { to: label, record });
  const problem = installedPluginProblem(record, stage);
  if (problem !== undefined) throw new Error(problem);
  await waitFor(
    "Codex's terminal to take a prompt again",
    async () => {
      const screen = await pane.capture().catch(() => "");
      return screen.includes("Ask Codex to do anything") ? true : undefined;
    },
    300_000,
    signal
  );
  await log("plugin moved", { to: label });
}

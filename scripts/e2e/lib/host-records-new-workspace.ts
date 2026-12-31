import assert from "node:assert/strict";
import { mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import { type Json, matching, record } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const LATE_SAVE_MS = 8_000;
const TOLD = "LEGION_WORKSPACE_RECREATED=";

/** What the processes of one run were told about their workspace. */
function toldTo(run: string): string[] {
  const told = readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .flatMap((name) => {
      try {
        const environment = readFileSync(`/proc/${name}/environ`, "utf8").split("\0");
        return environment.includes(`HOST_RECORDS_RUN=${run}`)
          ? environment.filter((each) => each.startsWith(TOLD)).map((each) => each.slice(TOLD.length))
          : [];
      } catch (error) {
        if (
          ["ENOENT", "ESRCH", "EACCES", "EPERM"].includes(
            (error as NodeJS.ErrnoException).code ?? ""
          )
        )
          return [];
        throw error;
      }
    });
  return [...new Set(told)];
}

/** An agent whose disk and workspace are new hears it, also where earlier starts failed after they had put the conversation back. */
export async function newWorkspace(scenarios: Scenarios, dir: string): Promise<void> {
  const seen: Json[] = [];
  for (const failed of [0, 1, 2]) {
    const host = scenarios.host(join(dir, `after-${failed}-failed-starts`));
    host.localKeeper = true;
    await host.start(false);
    const words = tag(`before-the-new-disk-${failed}`);
    await scenarios.relay.publish(host.id, words);
    const delivery = await scenarios.relay.delivery(host.id, words);
    await scenarios.shown(host, words);
    await scenarios.relay.done(delivery);
    await Bun.sleep(LATE_SAVE_MS);
    await host.kill();

    rmSync(join(host.root, "config", "projects"), { recursive: true, force: true });
    const workspace = join(host.root, "workspace");
    mkdirSync(join(workspace, ".jj"), { recursive: true, mode: 0o700 });
    writeFileSync(join(workspace, ".jj", "legion-created"), `${new Date().toISOString()}\n`);
    host.launcherEnvironment = { LEGION_WORKSPACE: workspace };
    host.startsThatFail = failed;
    await host.start(true);
    const result = {
      failed,
      refusals: host.refusals,
      told: toldTo(host.run),
      rows: matching(await host.stored("transcript"), host.id, words).length,
    };
    seen.push(result);
    record(join(dir, "new-workspace.jsonl"), result);
    console.log(`LIST new-workspace ${JSON.stringify(result)}`);
    await host.capture("started");
    await host.kill();
  }
  assert.deepEqual(
    seen.map(({ failed, told, rows }) => ({ failed, told, rows })),
    [0, 1, 2].map((failed) => ({ failed, told: ["true"], rows: 1 })),
    "An agent with a new workspace was not told so"
  );
}

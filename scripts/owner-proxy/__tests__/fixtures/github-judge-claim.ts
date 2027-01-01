import { rm } from "node:fs/promises";
import { join } from "node:path";
import { writeGitHubPackets } from "../../../../skills/owner-proxy/scripts/kinds/github/packets.ts";
import type { WorkItem } from "../../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  judgeDirectory,
  startJudge,
} from "../../../../skills/owner-proxy/scripts/lib/judge-runtime.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";

const [configPath, input] = Bun.argv.slice(2);
if (!configPath || !input) throw new Error("The claim fixture needs its config and queued item");
const item: WorkItem = JSON.parse(input);
const config = loadConfig(configPath);
const ledger = openLedger(config.ledger);
const session = "00000000-0000-0000-0000-000000000001";
const found = await ledger.append(newEntry({ ...item, type: "found", actor: session, session }));
const work = { ...item, entry_id: found.id };
const judgeWorker = new URL(
  "../../../../skills/owner-proxy/scripts/lib/judge-run.ts",
  import.meta.url
).pathname;
const spawn = Bun.spawn;
Bun.spawn = ((...args: unknown[]) => {
  const [command, options] = args;
  if (Array.isArray(command) && command[1] === judgeWorker) {
    return Reflect.apply(spawn, Bun, [["/bin/true"], options]);
  }
  return Reflect.apply(spawn, Bun, args);
}) as typeof Bun.spawn;
let packet: string | undefined;
try {
  const running = await startJudge(work, config, async () => {
    packet = await writeGitHubPackets(work, { evidence: [] }, []);
    return packet;
  });
  const { exitCode } = await running.completion;
  const claims = (await ledger.readDays()).filter(({ type }) => type === "judging");
  const sealed = join(judgeDirectory(running.session), "packet");
  const facts = await Bun.file(join(sealed, "facts.json")).json();
  const argument = await Bun.file(join(sealed, "argument.json")).json();
  console.log(JSON.stringify({ exitCode, claims, session: running.session, facts, argument }));
} finally {
  Bun.spawn = spawn;
  if (packet) await rm(packet, { recursive: true, force: true });
}

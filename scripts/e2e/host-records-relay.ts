import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { Model } from "./lib/host-records-model";
import { Refusal, select, selectedSchedules } from "./lib/host-records-options";
import { Relay } from "./lib/host-records-relay-wire";
import { Scenarios } from "./lib/host-records-scenarios";
import { cleanEnvironment, command, present, Process, record, until, type Json } from "./lib/host-records-runtime";
import type { Rig } from "./lib/host-records-host";

async function main(): Promise<void> {
  const placement = process.env.HOST_RECORDS_PLACEMENT === "pod" ? "pod" : "local";
  const selection = select(process.argv.slice(2), placement);
  if (process.env.HOST_RECORDS_VALIDATE_ONLY === "1") return;
  const root = resolve(import.meta.dir, "../..");
  const inside = relative(root, selection.evidence);
  if (inside === "" || !inside.startsWith("..")) throw new Refusal("--evidence-dir must be outside the checkout");
  if (placement === "local" && existsSync(selection.evidence) && readdirSync(selection.evidence).length > 0) throw new Refusal("--evidence-dir must be new or empty");
  mkdirSync(selection.evidence, { recursive: true, mode: 0o700 });
  const evidence = selection.evidence;
  writeFileSync(join(evidence, "invocation.json"), JSON.stringify({ argv: process.argv, selection, startedAt: Date.now() }, null, 2));
  const sha = (await command(["git", "-C", root, "rev-parse", "HEAD"])).trim();
  const diff = await command(["git", "-C", root, "diff", "HEAD", "--binary"]);
  writeFileSync(join(evidence, "source.patch"), diff, { mode: 0o600 });
  writeFileSync(join(evidence, "source.json"), JSON.stringify({ commit: sha, workingCopyPatch: "source.patch", patchSHA256: new Bun.CryptoHasher("sha256").update(diff).digest("hex"), claude: "2.1.311", bun: Bun.version, image: process.env.HOST_RECORDS_IMAGE }, null, 2));
  const stack = new Process(["bash", join(root, "scripts/e2e/lib/host-records-stack.sh"), join(evidence, "stack")], join(evidence, "stack-process"), cleanEnvironment({
    LEGION_TEST_PG_DSN: process.env.LEGION_TEST_PG_DSN,
    HOST_RECORDS_PREBUILT_DIR: process.env.HOST_RECORDS_PREBUILT_DIR,
    HOST_RECORDS_BASE: selection.base,
    HOST_RECORDS_PLACEMENT: placement,
    HOST_RECORDS_BIND_HOST: placement === "pod" ? "0.0.0.0" : "127.0.0.1",
    HOST_RECORDS_ADVERTISE_HOST: placement === "pod" ? process.env.HOST_RECORDS_ADVERTISE_HOST : "127.0.0.1",
    TMPDIR: process.env.TMPDIR,
  }));
  let model: Model | undefined;
  let relay: Relay | undefined;
  let scenarios: Scenarios | undefined;
  const results: Json[] = [];
  let failed = false, refused = false;
  try {
    const rigFile = join(evidence, "stack", "rig.json");
    const rig = await until("the isolated NATS/listener/Dispatch stack and packed plugin", () => {
      if (stack.child.exitCode !== null) throw new Error(`The isolated stack exited ${stack.child.exitCode}; see ${stack.dir}`);
      const raw = present(rigFile); return raw ? JSON.parse(raw) as Rig : undefined;
    }, 1_800_000);
    model = new Model(join(evidence, "model-requests.jsonl"), placement === "pod" ? "0.0.0.0" : "127.0.0.1", placement === "pod" ? process.env.HOST_RECORDS_ADVERTISE_HOST : "127.0.0.1");
    relay = await Relay.open(rig, join(evidence, "relay.jsonl"));
    scenarios = new Scenarios(rig, model, relay, selection, async (operation) => {
      const id = crypto.randomUUID();
      stack.write({ id, operation });
      await until(`stack operation ${operation}`, () => {
        if (stack.child.exitCode !== null) throw new Error(`The isolated stack exited ${stack.child.exitCode}`);
        const raw = present(join(rig.work, `command-${id}.json`));
        return raw && JSON.parse(raw).ok === true ? true : undefined;
      }, 180_000);
    });
    const selected = selectedSchedules(selection);
    for (const schedule of selected) {
      const startedAt = Date.now();
      const dir = join(evidence, schedule.case, schedule.name);
      mkdirSync(dir, { recursive: true });
      try {
        await scenarios.run(schedule, dir);
        const result = { host: "claude", placement, ...schedule, startedAt, endedAt: Date.now(), verdict: "pass" };
        results.push(result); record(join(evidence, "verdicts.jsonl"), result);
        console.log(`PASS claude/${placement}/${schedule.case}/${schedule.name}`);
      } catch (error) {
        const refusal = error instanceof Refusal;
        refused ||= refusal; failed ||= !refusal;
        const result = { host: "claude", placement, ...schedule, startedAt, endedAt: Date.now(), verdict: refusal ? "refused" : "fail", reason: error instanceof Error ? error.stack : String(error) };
        results.push(result); record(join(evidence, "verdicts.jsonl"), result);
        console.error(`${refusal ? "REFUSED" : "FAIL"} claude/${placement}/${schedule.case}/${schedule.name}: ${error instanceof Error ? error.message : error}`);
      } finally { await scenarios.close(); }
    }
  } finally {
    await scenarios?.close();
    await relay?.close();
    model?.stop();
    stack.child.stdin.end("stop\n");
    const status = await stack.exited;
    if (status !== 0) failed = true;
    writeFileSync(join(evidence, "report.json"), JSON.stringify({ selection, testedCommit: sha, hostPins: { claude: "2.1.311", bun: Bun.version }, results, stackExit: status, verdict: failed ? "fail" : refused ? "refused" : "pass" }, null, 2));
  }
  process.exitCode = failed ? 1 : refused ? 2 : 0;
  console.log(`Evidence: ${evidence}`);
}

try { await main(); }
catch (error) {
  console.error(`host-records-relay: ${error instanceof Error ? error.stack : error}`);
  process.exitCode = error instanceof Refusal ? 2 : 1;
}

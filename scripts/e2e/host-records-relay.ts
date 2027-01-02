import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { scopedAccess } from "./lib/host-records-access";
import { claudeInstall } from "./lib/host-records-claude-version";
import { type CodexScenarios, openCodexScenarios } from "./lib/host-records-codex-scenarios";
import { type Rig, StartupFailure } from "./lib/host-records-host";
import { Model } from "./lib/host-records-model";
import { type Host, select, selectedSchedules } from "./lib/host-records-options";
import { openPiScenarios } from "./lib/host-records-pi-scenarios";
import { Relay } from "./lib/host-records-relay-wire";
import {
  cleanEnvironment,
  command,
  driverAddress,
  type Json,
  Process,
  present,
  Refusal,
  record,
  until,
} from "./lib/host-records-runtime";
import { Scenarios } from "./lib/host-records-scenarios";
import {
  checkHalf,
  endsAtTheUpgrade,
  halves,
  requireFirstHalf,
} from "./lib/host-records-upgrade-boundary";

/** The lines of the product that the checkout changes on top of its commit, as `file:first-last`. */
async function changedLines(root: string): Promise<string[]> {
  const diff = await command(["git", "-C", root, "diff", "HEAD", "--unified=0", "--", "packages"]);
  let file = "";
  return diff.split("\n").flatMap((line) => {
    if (line.startsWith("+++ ")) file = line.slice("+++ b/".length);
    const hunk = /^@@ -\S+ \+(\d+)(?:,(\d+))? @@/.exec(line);
    if (hunk === null) return [];
    const first = Number(hunk[1]);
    return [`${file}:${first}-${first + Math.max(Number(hunk[2] ?? 1), 1) - 1}`];
  });
}
async function main(): Promise<void> {
  const placement = process.env.HOST_RECORDS_PLACEMENT === "pod" ? "pod" : "local";
  const selection = await select(process.argv.slice(2), placement);
  const selected = await selectedSchedules(selection);
  checkHalf(selection, selected);
  if (process.env.HOST_RECORDS_VALIDATE_ONLY === "1") {
    console.log(JSON.stringify({ selection, schedules: selected }));
    return;
  }
  const address = driverAddress(placement);
  const root = resolve(import.meta.dir, "../..");
  const inside = relative(root, selection.evidence);
  if (inside === "" || !inside.startsWith(".."))
    throw new Refusal("--evidence-dir must be outside the checkout");
  if (
    placement === "local" &&
    existsSync(selection.evidence) &&
    readdirSync(selection.evidence).length > 0
  )
    throw new Refusal("--evidence-dir must be new or empty");
  mkdirSync(selection.evidence, { recursive: true, mode: 0o700 });
  const evidence = selection.evidence;
  const hosts = [...new Set(selected.map((schedule) => schedule.host))];
  writeFileSync(
    join(evidence, "invocation.json"),
    JSON.stringify(
      { argv: process.argv, selection, schedules: selected, startedAt: Date.now() },
      null,
      2
    )
  );
  const sha = (await command(["git", "-C", root, "rev-parse", "HEAD"])).trim();
  const diff = await command(["git", "-C", root, "diff", "HEAD", "--binary"]);
  const patchedLines = await changedLines(root);
  const hostPins: Json = { bun: Bun.version };
  writeFileSync(join(evidence, "source.patch"), diff, { mode: 0o600 });
  writeFileSync(
    join(evidence, "source.json"),
    JSON.stringify(
      {
        commit: sha,
        workingCopyPatch: "source.patch",
        patchSHA256: new Bun.CryptoHasher("sha256").update(diff).digest("hex"),
        hosts,
        bun: Bun.version,
        image: process.env.HOST_RECORDS_IMAGE,
      },
      null,
      2
    )
  );
  const stack = new Process(
    ["bash", join(root, "scripts/e2e/lib/host-records-stack.sh"), join(evidence, "stack")],
    join(evidence, "stack-process"),
    cleanEnvironment({
      LEGION_TEST_PG_DSN: process.env.LEGION_TEST_PG_DSN,
      HOST_RECORDS_PREBUILT_DIR: process.env.HOST_RECORDS_PREBUILT_DIR,
      HOST_RECORDS_BASE: selection.base,
      HOST_RECORDS_HOSTS: hosts.join(","),
      HOST_RECORDS_NATIVE_SERVERS: process.env.HOST_RECORDS_NATIVE_SERVERS,
      HOST_RECORDS_REAL_SERVICES: process.env.HOST_RECORDS_REAL_SERVICES,
      HOST_RECORDS_SESSION_DELIVERY: process.env.HOST_RECORDS_SESSION_DELIVERY,
      HOST_RECORDS_SERVER_SETS: process.env.HOST_RECORDS_SERVER_SETS,
      HOST_RECORDS_NEW_SESSION_PATH: process.env.HOST_RECORDS_NEW_SESSION_PATH,
      HOST_RECORDS_AGENT_PROJECTS: process.env.HOST_RECORDS_AGENT_PROJECTS,
      HOST_RECORDS_PLACEMENT: placement,
      HOST_RECORDS_ADVERTISE_HOST: address,
      HOST_RECORDS_CLAUDE_VERSION: selection.claude,
      HOST_RECORDS_CLAUDE_PACKAGE: claudeInstall(selection.claude).packageFiles,
      TMPDIR: process.env.TMPDIR,
    })
  );
  let model: Model | undefined;
  let relay: Relay | undefined;
  const runners = new Map<Host, Scenarios | CodexScenarios>();
  const results: Json[] = [];
  let failed = false,
    refused = false;
  let startupGate: Json | undefined;
  const failure = (error: unknown): { reason: string; verdict: "refused" | "fail" } => ({
    reason: error instanceof Error ? (error.stack ?? error.message) : String(error),
    verdict: error instanceof Refusal ? "refused" : "fail",
  });
  try {
    const rigFile = join(evidence, "stack", "rig.json");
    const rig = await until(
      "the isolated NATS/listener/Dispatch stack and packed plugins",
      () => {
        if (stack.child.exitCode !== null)
          throw new Error(`The isolated stack exited ${stack.child.exitCode}; see ${stack.dir}`);
        const raw = present(rigFile);
        return raw ? (JSON.parse(raw) as Rig) : undefined;
      },
      1_800_000
    );
    const stackCommand = async (operation: string): Promise<void> => {
      const id = crypto.randomUUID();
      stack.write({ id, operation });
      await until(
        `stack operation ${operation}`,
        () => {
          if (stack.child.exitCode !== null)
            throw new Error(`The isolated stack exited ${stack.child.exitCode}`);
          const raw = present(join(rig.work, `command-${id}.json`));
          return raw && JSON.parse(raw).ok === true ? true : undefined;
        },
        180_000
      );
    };
    if (hosts.some((host) => host !== "codex"))
      model = new Model(join(evidence, "model-requests.jsonl"), address);
    relay = await Relay.open(rig, join(evidence, "relay.jsonl"));
    for (const host of hosts) {
      const hostEvidence = join(evidence, host);
      mkdirSync(hostEvidence, { recursive: true });
      const hostSelection = { ...selection, host, evidence: hostEvidence };
      if (host === "pi") {
        const scenarios = await openPiScenarios({
          rig,
          model: model!,
          relay,
          selection: hostSelection,
          stackCommand,
          access: scopedAccess(rig, relay),
        });
        runners.set(host, scenarios);
        hostPins.pi = {
          omp: scenarios.rig.ompPin,
          sourcePin: readFileSync(join(root, ".omp-pin"), "utf8").trim(),
        };
      } else if (host === "codex") {
        const scenarios = await openCodexScenarios({
          rig,
          relay,
          selection: hostSelection,
          evidence: hostEvidence,
          stackCommand,
        });
        runners.set(host, scenarios);
        hostPins.codex = scenarios.install;
      } else {
        runners.set(host, new Scenarios(rig, model!, relay, hostSelection, stackCommand));
        hostPins.claude = { version: rig.claudeVersion };
      }
    }
    for (const schedule of selected) {
      const startedAt = Date.now();
      const dir = join(evidence, schedule.host, schedule.case, schedule.name);
      const scenarios = runners.get(schedule.host)!;
      mkdirSync(dir, { recursive: true });
      let problem: unknown;
      try {
        await scenarios.run(schedule, dir);
        requireFirstHalf(schedule, dir);
      } catch (error) {
        problem = error;
      } finally {
        try {
          await scenarios.close();
        } catch (error) {
          problem ??= error;
        }
      }
      const outcome: { verdict: "pass" | "first-half" | "refused" | "fail"; reason?: string } =
        problem === undefined
          ? { verdict: endsAtTheUpgrade() ? "first-half" : "pass" }
          : failure(problem);
      const half = halves(schedule, dir);
      const result = {
        ...schedule,
        placement,
        startedAt,
        endedAt: Date.now(),
        hostPins: hostPins[schedule.host],
        ...outcome,
        ...half,
        ...(problem instanceof StartupFailure
          ? { startupFailure: problem.reason, ...(problem.log ? { startupLog: problem.log } : {}) }
          : {}),
      };
      refused ||= result.verdict === "refused";
      failed ||= result.verdict === "fail";
      results.push(result);
      record(join(evidence, "verdicts.jsonl"), result);
      writeFileSync(join(dir, "verdict.json"), JSON.stringify(result, null, 2));
      const line = `${result.verdict.toUpperCase()} ${schedule.host}/${placement}/${schedule.case}/${schedule.name}${half.firstHalf === undefined ? "" : ` (first half ${half.firstHalf})`}`;
      if (problem === undefined) console.log(line);
      else console.error(`${line}: ${problem instanceof Error ? problem.message : problem}`);
      if (
        placement === "pod" &&
        problem instanceof StartupFailure &&
        scenarios instanceof Scenarios &&
        !scenarios.hosts.some((host) => host.opened)
      ) {
        startupGate = {
          host: schedule.host,
          case: schedule.case,
          schedule: schedule.name,
          reason: problem.reason,
          log: problem.log,
        };
        console.error(
          `The first ${schedule.host} pod never opened its control endpoint (${problem.reason}), so the run ends here. Its process log: ${problem.log ?? "not saved; see host-failures.jsonl"}`
        );
        break;
      }
    }
  } catch (error) {
    refused ||= error instanceof Refusal;
    failed ||= !(error instanceof Refusal);
    record(join(evidence, "runner-errors.jsonl"), failure(error));
    console.error(`host-records-relay: ${error instanceof Error ? error.stack : error}`);
  } finally {
    for (const scenarios of runners.values()) {
      try {
        await scenarios.close();
      } catch (error) {
        failed = true;
        record(join(evidence, "runner-errors.jsonl"), failure(error));
      } finally {
        if ("stop" in scenarios) scenarios.stop();
      }
    }
    try {
      await relay?.close();
    } catch (error) {
      failed = true;
      record(join(evidence, "runner-errors.jsonl"), failure(error));
    }
    model?.stop();
    if (stack.child.exitCode === null) stack.child.stdin.end("stop\n");
    const status = await stack.exited;
    if (status !== 0) failed = true;
    const complete = results.length === selected.length;
    if (!complete && !refused) failed = true;
    writeFileSync(
      join(evidence, "report.json"),
      JSON.stringify(
        {
          selection,
          testedCommit: sha,
          patchedLines,
          hostPins,
          schedules: selected,
          complete: complete && !endsAtTheUpgrade(),
          onlyFirstHalf: endsAtTheUpgrade(),
          results,
          startupGate,
          notRun: selected.slice(results.length),
          stackExit: status,
          verdict: failed
            ? "fail"
            : refused
              ? "refused"
              : endsAtTheUpgrade()
                ? "first-half"
                : "pass",
        },
        null,
        2
      )
    );
  }
  process.exitCode = failed ? 1 : refused ? 2 : 0;
  console.log(`Evidence: ${evidence}`);
}

try {
  await main();
} catch (error) {
  console.error(`host-records-relay: ${error instanceof Error ? error.stack : error}`);
  process.exitCode = error instanceof Refusal ? 2 : 1;
}

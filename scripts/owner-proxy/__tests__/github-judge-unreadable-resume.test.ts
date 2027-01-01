import { expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { hashVerdict, newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import type { JudgeVerdict } from "../../../skills/owner-proxy/scripts/lib/judge-stages.ts";
import type { JudgeJob } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { requestBinding } from "../../../skills/owner-proxy/scripts/lib/request-binding.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");
const repository = "example/service";
const item = `https://github.com/${repository}/actions/runs/40#environment-5`;
const judgedJob = {
  job_id: 850,
  job_name: "Deploy service",
  environment_id: 5,
  environment: "sandbox",
  workflow_file: ".github/workflows/deploy.yml",
};
const approval = {
  verdict: "act",
  action: "approve",
  act_text:
    "The owner's proxy approves this deployment. It is the newest waiting run of this job, its head is merged on the default branch, and the preview's changes match the reviewed files and lines.",
  evidence: [{ link: `https://github.com/${repository}/pull/4/files`, quote: "+reviewed" }],
  judged_job: judgedJob,
} satisfies JudgeVerdict & { judged_job: typeof judgedJob };

test.each(["facts.json", "argument.json"] as const)(
  "resuming a sealed deployment approval refuses when its saved packet is missing %s",
  async (missing) => {
    const directory = await mkdtemp(join(tmpdir(), "github-judge-resume-"));
    try {
      const session = crypto.randomUUID();
      const judgeDir = join(directory, "legion", "owner-proxy", "judges", session);
      const jobPath = join(judgeDir, "job.json");
      const packetDir = join(judgeDir, "packet");
      const replacement = join(directory, "replacement");
      const prepareMarker = join(directory, "prepare-called");
      const configPath = join(directory, "config.json");
      const ledgerPath = join(directory, "ledger.md");
      const launcher = join(directory, "omp");
      const started = new Date().toISOString();
      const work: JudgeJob["work"] = {
        kind: "deployments",
        item,
        project: "EXAMPLE",
        entry_id: null,
        revision: { run_id: 40, run_attempt: 1, head: "a".repeat(40), ...judgedJob },
        mode: "shadow",
        arrived: started,
        free_at: null,
        packetDir,
      };
      const job: JudgeJob = {
        work,
        session,
        configPath,
        ledger: ledgerPath,
        checkout: directory,
        started,
        standalone: false,
      };
      const hash = hashVerdict(approval);
      const before = newEntry({
        ...work,
        entry_id: undefined,
        packetDir: undefined,
        type: "verdict_before",
        state: "judging",
        session,
        judge_session: session,
        actor: session,
        started,
        verdict_before: approval,
        verdict_before_hash: hash,
        verdict_before_at: started,
        initial_reads: JSON.stringify({
          name: "owner_proxy_facts",
          value: { evidence: approval.evidence },
        }),
      });
      const binding = requestBinding(work);
      const facts = JSON.stringify({
        item: {
          ...binding,
          repository,
        },
        facts: { subject: "Deployment preview", evidence: approval.evidence },
        withheld: [],
      });
      const argument = JSON.stringify({ binding, argument: "", entries: [] });
      const ledger = openLedger(ledgerPath);
      await Promise.all([mkdir(packetDir, { recursive: true }), mkdir(replacement)]);
      await Promise.all([
        ledger.append(before),
        writeFile(jobPath, JSON.stringify(job)),
        writeFile(
          join(packetDir, missing === "facts.json" ? "argument.json" : "facts.json"),
          missing === "facts.json" ? argument : facts
        ),
        // If called, the preparer can supply a readable empty argument and keep the approval.
        writeFile(join(replacement, "facts.json"), facts),
        writeFile(join(replacement, "argument.json"), argument),
        writeFile(
          configPath,
          JSON.stringify({
            owner: { email: "owner@example.org", github: "example-owner" },
            model: "fixture/model",
            ledger: ledgerPath,
            report_to: "file:./notices.jsonl",
            github: { deploy_repositories: [repository] },
            kinds: {
              approvals: "off",
              questions: "off",
              code_owner_reviews: "off",
              deployments: "shadow",
            },
          })
        ),
        writeFile(
          join(directory, "dispatch"),
          `#!/bin/sh
[ "$#" = 3 ] && [ "$*" = 'api --path /api/v1/projects' ] || exit 97
printf '%s\\n' '[{"key":"EXAMPLE","default_repo":"${repository}"}]'
`,
          { mode: 0o700 }
        ),
        writeFile(
          launcher,
          `#!/bin/sh
printf '%s\\n' started > "$OWNER_PROXY_JUDGE_DIRECTORY/model-started"
cat >/dev/null
`,
          { mode: 0o700 }
        ),
      ]);

      const code = `
import { MessageChannel } from "node:worker_threads";
import { resumeJudge } from ${JSON.stringify(join(lib, "judge-runtime.ts"))};
// The background judge is unreferenced. Keep this runner alive until it exits.
const { port1, port2 } = new MessageChannel();
port1.ref();
try {
  const spawn = Bun.spawn;
  Bun.spawn = (...args) => {
    const command = Array.isArray(args[0]) ? args[0] : args[0].cmd;
    if (command[1]?.endsWith("/judge-run.ts")) throw new Error("Interrupted worker launch");
    return Reflect.apply(spawn, Bun, args);
  };
  try {
    await resumeJudge(${JSON.stringify(session)});
    throw new Error("The launch interruption did not fire");
  } catch (error) {
    if (error.message !== "Interrupted worker launch") throw error;
  } finally {
    Bun.spawn = spawn;
  }
  const running = await resumeJudge(${JSON.stringify(session)}, undefined, async () => {
    await Bun.write(${JSON.stringify(prepareMarker)}, "called");
    return ${JSON.stringify(replacement)};
  });
  console.log(JSON.stringify({ session: running.session, ...(await running.completion) }));
} finally {
  port1.close();
  port2.close();
}
`;
      const child = Bun.spawnSync([process.execPath, "--eval", code], {
        cwd: directory,
        env: {
          ...process.env,
          PATH: `${directory}:${process.env.PATH}`,
          XDG_STATE_HOME: directory,
          XDG_CONFIG_HOME: directory,
          OWNER_PROXY_OMP: launcher,
        },
        stdout: "pipe",
        stderr: "pipe",
        timeout: 4_500,
      });
      const stderr = child.stderr.toString();
      expect(child.exitCode, stderr).toBe(0);
      expect(JSON.parse(child.stdout.toString()), stderr).toMatchObject({ session, exitCode: 0 });

      const rows = await ledger.readDays();
      expect(rows.map((row) => row.type)).toEqual(["verdict_before", "verdict"]);
      const [sealed, final] = rows;
      const savedJob: JudgeJob = await Bun.file(jobPath).json();
      expect({
        verdict: final?.verdict,
        action: final?.action,
        prepareCalled: await Bun.file(prepareMarker).exists(),
        modelStarted: await Bun.file(join(judgeDir, "model-started")).exists(),
        savedPacket: savedJob.work.packetDir,
        missingFileRebuilt: await Bun.file(join(packetDir, missing)).exists(),
      }).toEqual({
        verdict: "cannot_judge",
        action: undefined,
        prepareCalled: false,
        modelStarted: false,
        savedPacket: undefined,
        missingFileRebuilt: false,
      });
      expect(sealed).toEqual(before);
      expect(final).toMatchObject({
        state: "final",
        kind: "deployments",
        item,
        project: "EXAMPLE",
        revision: work.revision,
        session,
        judge_session: session,
        actor: session,
        cannot_judge_reason: "The late argument packet could not be read",
        verdict_before: approval,
        verdict_before_at: started,
        verdict_before_hash: hash,
      });
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test("a GitHub resume seals only a replacement packet for the claimed repository", async () => {
  async function resume(packetRepository: string) {
    const directory = await mkdtemp(join(tmpdir(), "github-resume-repository-"));
    try {
      const session = crypto.randomUUID();
      const judgeDir = join(directory, "state", "legion", "owner-proxy", "judges", session);
      const packetDir = join(directory, "replacement");
      const configPath = join(directory, "config.json");
      const ledger = join(directory, "ledger.md");
      const started = new Date().toISOString();
      const work: JudgeJob["work"] = {
        kind: "code_owner_reviews",
        item: `https://github.com/${repository}/pull/24`,
        project: "EXAMPLE",
        revision: "a".repeat(40),
        arrived: started,
        mode: "shadow",
        entry_id: null,
        free_at: null,
      };
      const binding = requestBinding(work);
      const facts = JSON.stringify({
        item: { ...binding, repository: packetRepository },
        facts: { subject: "Replacement facts", evidence: [] },
        withheld: [],
      });
      const argument = JSON.stringify({ binding, argument: "", entries: [] });
      await Promise.all([mkdir(judgeDir, { recursive: true }), mkdir(packetDir)]);
      await Promise.all([
        Bun.write(
          configPath,
          JSON.stringify({
            ledger,
            owner: { email: "owner@example.test", github: "fixture" },
            report_to: "file:./notices.jsonl",
            model: "fixture",
            github: { orgs: ["example"] },
            kinds: {
              approvals: "off",
              questions: "off",
              code_owner_reviews: "shadow",
              deployments: "off",
            },
          })
        ),
        writeFile(
          join(directory, "dispatch"),
          `#!/bin/sh
[ "$*" = 'api --path /api/v1/projects' ] || exit 77
printf '%s\\n' '${JSON.stringify([{ key: work.project, default_repo: repository }])}'
`,
          { mode: 0o700 }
        ),
        writeFile(join(directory, "gh"), "#!/bin/sh\nexit 77\n", { mode: 0o700 }),
        Bun.write(
          join(judgeDir, "job.json"),
          JSON.stringify({
            work,
            session,
            ledger,
            configPath,
            checkout: directory,
            started,
            standalone: false,
          } satisfies JudgeJob)
        ),
        Bun.write(join(packetDir, "facts.json"), facts),
        Bun.write(join(packetDir, "argument.json"), argument),
        openLedger(ledger).append(
          newEntry({
            ...work,
            type: "judging",
            state: "judging",
            judge_session: session,
            session,
            actor: session,
            started,
            at: started,
          })
        ),
      ]);

      const result = await runInPrivateJudgeWorker<{ session?: string; error?: string }>(
        `import { loadConfig } from ${JSON.stringify(join(lib, "config.ts"))};
import { judgeCodeOwnerReview } from ${JSON.stringify(join(lib, "../kinds/github/register.ts"))};
// The resume handler seals the packet before launching the judge.
const spawn = Bun.spawn;
Bun.spawn = (command, options) =>
  Array.isArray(command) && command[1] === ${JSON.stringify(join(lib, "judge-run.ts"))}
    ? spawn(["/bin/true"], options)
    : Reflect.apply(spawn, Bun, [command, options]);
try {
  const { session } = await judgeCodeOwnerReview(workerData.work, loadConfig(workerData.configPath));
  parentPort.postMessage({ session });
} catch (error) {
  parentPort.postMessage({ error: error.message });
}`,
        privateJudgeEnvironment(directory),
        { configPath, work: { ...work, reason: "resume", packetDir } }
      );
      const sealedFacts = Bun.file(join(judgeDir, "packet", "facts.json"));
      const sealedArgument = Bun.file(join(judgeDir, "packet", "argument.json"));
      if (packetRepository === repository) {
        expect(result).toEqual({ session });
        expect(await sealedFacts.text()).toBe(facts);
        expect(await sealedArgument.text()).toBe(argument);
      } else {
        expect({
          session: result.session,
          sealedFacts: await sealedFacts.exists(),
          sealedArgument: await sealedArgument.exists(),
        }).toEqual({ session: undefined, sealedFacts: false, sealedArgument: false });
        expect(result.error).toContain("does not bind");
      }
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }

  await Promise.all([resume("example/other"), resume(repository)]);
});

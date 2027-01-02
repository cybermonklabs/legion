import { expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { cliDispatchListGet } from "../../../skills/owner-proxy/scripts/lib/dispatch-list-transport.ts";
import { hashVerdict, newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import type { JudgeVerdict } from "../../../skills/owner-proxy/scripts/lib/judge-stages.ts";
import type { JudgeJob } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { readProjectRepositories } from "../../../skills/owner-proxy/scripts/lib/lifecycle-projects.ts";
import { requestBinding } from "../../../skills/owner-proxy/scripts/lib/request-binding.ts";

const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");
const repository = "example/service";
const dispatchProjects = `#!/bin/sh
[ "$#" = 3 ] && [ "$*" = 'api --path /api/v2/projects?limit=200' ] || exit 97
printf '%s\\n' '{"items":[{"key":"EXAMPLE","default_repository":"${repository}"}],"next":null,"total":1}'
`;

test("the GitHub resume project fixture serves the final project list", async () => {
  const directory = await mkdtemp(join(tmpdir(), "github-judge-projects-"));
  try {
    await writeFile(join(directory, "dispatch"), dispatchProjects, { mode: 0o700 });
    const get = cliDispatchListGet({
      timeoutMs: 4_500,
      env: { ...process.env, PATH: `${directory}:${process.env.PATH}` },
    });
    expect(await readProjectRepositories(get)).toEqual({ EXAMPLE: repository });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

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
        writeFile(join(directory, "dispatch"), dispatchProjects, { mode: 0o700 }),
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

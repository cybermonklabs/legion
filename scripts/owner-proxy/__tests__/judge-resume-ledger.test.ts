import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import type { JudgeJob, JudgeWork } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const scripts = join(import.meta.dir, "../../../skills/owner-proxy/scripts");
const cli = join(scripts, "owner-proxy.ts");
const runtime = join(scripts, "lib", "judge-runtime.ts");
const configModule = join(scripts, "lib", "config.ts");

interface CommandResult {
  status: number;
  stdout: string;
  stderr: string;
}

interface SavedJudgeFixture {
  job: JudgeJob;
  jobPath: string;
  jobDir: string;
  claim: ProxyEntry;
  claimHistory: string;
  oldHistory: string;
  activeConfig: string;
  activeLedger: string;
  runCli(configPath: string): Promise<CommandResult>;
  runResume(configPath?: string): Promise<CommandResult>;
}

function writeConfig(path: string, ledger: string) {
  return writeFile(
    path,
    JSON.stringify({
      owner: { email: "owner@example.org", github: "example-owner" },
      model: "fixture/model",
      ledger,
      kinds: {
        approvals: "off",
        questions: "off",
        code_owner_reviews: "shadow",
        deployments: "off",
      },
    })
  );
}

async function savedJudge(directory: string): Promise<SavedJudgeFixture> {
  const state = join(directory, "state");
  const session = crypto.randomUUID();
  const jobDir = join(state, "legion", "owner-proxy", "judges", session);
  const jobPath = join(jobDir, "job.json");
  const packetDir = join(jobDir, "packet");
  const oldLedger = join(directory, "previous.md");
  const activeLedger = join(directory, "active.md");
  const savedConfig = join(directory, "previous.yaml");
  const activeConfig = join(directory, "active.yaml");
  // An expired claim can reach the real worker without a model or network call.
  const started = new Date(Date.now() - 60 * 60_000).toISOString();
  const day = started.slice(0, 10);
  const work: JudgeWork = {
    kind: "code_owner_reviews",
    item: "https://github.com/example/repo/pull/42",
    project: "EXAMPLE",
    entry_id: null,
    revision: "0123456789abcdef0123456789abcdef01234567",
    mode: "shadow",
    arrived: started,
    free_at: null,
    packetDir,
  };
  const claim = newEntry({
    ...work,
    packetDir: undefined,
    type: "judging",
    state: "judging",
    judge_session: session,
    session,
    actor: session,
    started,
    at: started,
  });
  const stop = newEntry({ type: "stop", kind: "proxy", session, actor: session, at: started });
  const claimHistory = insertInDay("", day, work.kind, renderEntry(claim));
  const oldHistory = insertInDay(claimHistory, day, "proxy", renderEntry(stop));
  const job: JudgeJob = {
    work,
    session,
    configPath: savedConfig,
    ledger: oldLedger,
    checkout: directory,
    started,
    standalone: false,
  };
  await mkdir(packetDir, { recursive: true });
  await Promise.all([
    writeConfig(savedConfig, oldLedger),
    writeConfig(activeConfig, "./active.md"),
    writeFile(oldLedger, oldHistory),
    writeFile(jobPath, JSON.stringify(job)),
    writeFile(join(packetDir, "facts.json"), "{}"),
    writeFile(join(packetDir, "argument.json"), "{}"),
  ]);

  async function run(args: string[], stdin?: Blob) {
    const child = Bun.spawn([process.execPath, ...args], {
      cwd: directory,
      env: { ...process.env, XDG_STATE_HOME: state, XDG_CONFIG_HOME: directory },
      stdin: stdin ?? "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
    // The spawned judge inherits this stderr pipe. EOF waits for it as well as the CLI.
    const [status, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { status, stdout, stderr };
  }

  return {
    job,
    jobPath,
    jobDir,
    claim,
    claimHistory,
    oldHistory,
    activeConfig,
    activeLedger,
    runCli: (configPath: string) =>
      run(
        [cli, "judge", "--config", configPath, "--work-json", "-"],
        new Blob([JSON.stringify({ ...work, reason: "resume" })])
      ),
    // The public CLI finds a session by claim. Call the exported resume command in
    // a subprocess when the test needs to name a session independently of the ledger.
    runResume: (configPath?: string) =>
      run([
        "--eval",
        `import { loadConfig } from ${JSON.stringify(configModule)};
import { resumeJudge } from ${JSON.stringify(runtime)};
await resumeJudge(${JSON.stringify(session)}${configPath === undefined ? "" : `, loadConfig(${JSON.stringify(configPath)})`});`,
      ]),
  };
}

async function withSavedJudge(run: (fixture: SavedJudgeFixture) => Promise<void>) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-resume-"));
  try {
    await run(await savedJudge(directory));
  } finally {
    await rm(directory, { recursive: true });
  }
}

test.each(["valid", "malformed"] as const)(
  "resume refuses a claim found only in the previous %s ledger",
  async (previous) => {
    await withSavedJudge(async (fixture) => {
      const history =
        previous === "valid"
          ? fixture.oldHistory
          : fixture.oldHistory.replace('"type":"stop"', '"type":"unexpected_fixture_type"');
      await writeFile(fixture.job.ledger, history);
      await writeFile(fixture.activeLedger, "");

      const result = await fixture.runResume(fixture.activeConfig);

      expect(result.status, result.stderr).toBe(1);
      expect(result.stderr).toContain("does not hold the current judgement claim");
      expect(await Bun.file(join(fixture.jobDir, "process.lock")).exists()).toBe(false);
      expect(await readFile(fixture.job.ledger, "utf8")).toBe(history);
      expect(await readFile(fixture.activeLedger, "utf8")).toBe("");
    });
  }
);

test("the CLI resumes the same revision on the supplied ledger with an existing packet", async () => {
  await withSavedJudge(async (fixture) => {
    await writeFile(fixture.activeLedger, fixture.claimHistory);

    const result = await fixture.runCli(fixture.activeConfig);

    expect(result.status, `${result.stdout}\n${result.stderr}`).toBe(0);
    expect(JSON.parse(result.stdout)).toMatchObject({ session: fixture.job.session });
    expect(await readFile(fixture.job.ledger, "utf8")).toBe(fixture.oldHistory);
    expect(JSON.parse(await readFile(fixture.jobPath, "utf8"))).toEqual({
      ...fixture.job,
      configPath: fixture.activeConfig,
      ledger: fixture.activeLedger,
    });
    expect(await openLedger(fixture.activeLedger).readDays()).toEqual([
      fixture.claim,
      expect.objectContaining({ type: "retry", judge_session: fixture.job.session }),
    ]);
  });
});

test("resume without a supplied config uses the ledger in the saved config file now", async () => {
  await withSavedJudge(async (fixture) => {
    await writeConfig(fixture.job.configPath, "./active.md");
    await writeFile(fixture.activeLedger, fixture.claimHistory);

    const result = await fixture.runResume();

    expect(result.status, result.stderr).toBe(0);
    expect(await readFile(fixture.job.ledger, "utf8")).toBe(fixture.oldHistory);
    expect(await openLedger(fixture.activeLedger).readDays()).toEqual([
      fixture.claim,
      expect.objectContaining({ type: "retry", judge_session: fixture.job.session }),
    ]);
  });
});

test("the CLI can still resume a claim on its original stopped ledger", async () => {
  await withSavedJudge(async (fixture) => {
    const result = await fixture.runCli(fixture.job.configPath);

    expect(result.status, `${result.stdout}\n${result.stderr}`).toBe(0);
    expect(JSON.parse(result.stdout)).toMatchObject({ session: fixture.job.session });
    const records = await openLedger(fixture.job.ledger).readDays();
    expect(records.at(-1)).toMatchObject({ type: "cancelled", judge_session: fixture.job.session });
  });
});

import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  hashVerdict,
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { prepareJudgePacket } from "../../../skills/owner-proxy/scripts/lib/judge-files.ts";
import {
  type JudgeJob,
  type JudgeWork,
  readWork,
} from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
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
  runResume(configPath?: string, cwd?: string, launcher?: string): Promise<CommandResult>;
}

function writeConfig(
  path: string,
  ledger: string,
  kind: "questions" | "code_owner_reviews" = "code_owner_reviews"
) {
  return writeFile(
    path,
    JSON.stringify({
      owner: { email: "owner@example.org", github: "example-owner" },
      model: "fixture/model",
      ledger,
      kinds: {
        approvals: "off",
        questions: kind === "questions" ? "shadow" : "off",
        code_owner_reviews: kind === "code_owner_reviews" ? "shadow" : "off",
        deployments: "off",
      },
    })
  );
}

async function savedJudge(
  directory: string,
  kind: "questions" | "code_owner_reviews"
): Promise<SavedJudgeFixture> {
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
    kind,
    item:
      kind === "questions"
        ? "dispatch://EXAMPLE-42/ask/843b4aec-2804-42a5-9459-c60603000001"
        : "https://github.com/example/repo/pull/42",
    project: "EXAMPLE",
    entry_id: null,
    revision: kind === "questions" ? null : "0123456789abcdef0123456789abcdef01234567",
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
    writeConfig(savedConfig, oldLedger, kind),
    writeConfig(activeConfig, "./active.md", kind),
    writeFile(oldLedger, oldHistory),
    writeFile(jobPath, JSON.stringify(job)),
    writeFile(join(packetDir, "facts.json"), "{}"),
    writeFile(join(packetDir, "argument.json"), "{}"),
  ]);

  async function run(args: string[], stdin?: Blob, cwd = directory, launcher = "/bin/true") {
    const child = Bun.spawn([process.execPath, ...args], {
      cwd,
      env: {
        ...process.env,
        XDG_STATE_HOME: state,
        XDG_CONFIG_HOME: directory,
        OWNER_PROXY_OMP: launcher,
      },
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
    runResume: (configPath?: string, cwd?: string, launcher?: string) =>
      run(
        [
          "--eval",
          `import { loadConfig } from ${JSON.stringify(configModule)};
import { resumeJudge } from ${JSON.stringify(runtime)};
await resumeJudge(${JSON.stringify(session)}${configPath === undefined ? "" : `, loadConfig(${JSON.stringify(configPath)})`});`,
        ],
        undefined,
        cwd,
        launcher
      ),
  };
}

async function withSavedJudge(
  run: (fixture: SavedJudgeFixture) => Promise<void>,
  kind: "questions" | "code_owner_reviews" = "code_owner_reviews"
) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-resume-"));
  try {
    await run(await savedJudge(directory, kind));
  } finally {
    await rm(directory, { recursive: true });
  }
}

test("an approval resume binds a replacement packet to the saved request instance", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-resume-packet-"));
  try {
    const supplied = join(directory, "supplied");
    const destination = join(directory, "resume");
    await mkdir(supplied);
    const arrived = "2026-04-01T01:00:00.123456Z";
    const queuedAt = "2026-04-01T00:45:00Z";
    const documents = [{ artifact_id: "843b4aec-2804-42a5-9459-c60603000003", version: 6 }];
    const work = readWork({
      kind: "approvals",
      item: "dispatch://EXAMPLE-42/ask/843b4aec-2804-42a5-9459-c60603000001",
      project: "EXAMPLE",
      entry_id: null,
      revision: { documents },
      arrived: queuedAt,
      revision_arrived: arrived,
      request_seq: 42,
      free_at: null,
      mode: "shadow",
      packetDir: supplied,
    });
    expect(work.request_seq).toBe(42);
    expect(() => readWork({ ...work, request_seq: "42" })).toThrow("invalid identity");
    const job: JudgeJob = {
      work,
      session: "fixture-session",
      configPath: join(directory, "config.yaml"),
      ledger: join(directory, "ledger.md"),
      checkout: directory,
      started: arrived,
      standalone: false,
    };
    const factsPath = join(supplied, "facts.json");
    const binding = {
      kind: work.kind,
      item: work.item,
      project: work.project,
      revision: work.revision,
      arrived,
      request_seq: work.request_seq,
    };
    const argument = { binding, argument: "Keep the queue.", entries: [] };
    await writeFile(join(supplied, "argument.json"), JSON.stringify(argument));
    const bind = () => prepareJudgePacket(job, "owner", destination, { boundArrival: true });
    const writeFacts = (item: typeof binding) =>
      writeFile(factsPath, JSON.stringify({ item, facts: { evidence: [] }, withheld: [] }));

    await writeFacts({ ...binding, request_seq: 44 });
    await expect(bind()).rejects.toThrow(
      "The replacement packet does not match the claimed arrival"
    );
    await writeFacts({ ...binding, arrived: "2026-04-01T01:00:00.123457Z" });
    await expect(bind()).rejects.toThrow(
      "The replacement packet does not match the claimed arrival"
    );
    expect(await Bun.file(join(destination, "packet/argument.json")).exists()).toBe(false);

    await writeFacts(binding);
    for (const boundArrival of [false, true]) {
      await writeFile(
        join(supplied, "argument.json"),
        JSON.stringify({
          ...argument,
          binding: { ...binding, revision: { documents: [{ ...documents[0], version: 7 }] } },
          argument: "This is the argument for version 7.",
        })
      );
      await expect(prepareJudgePacket(job, "owner", destination, { boundArrival })).rejects.toThrow(
        /argument packet.*bind/i
      );
      expect(await Bun.file(join(destination, "packet/argument.json")).exists()).toBe(false);
    }
    await writeFile(join(supplied, "argument.json"), JSON.stringify(argument));

    await writeFacts({ ...binding, arrived: "2026-04-01T01:00:00.123456+00:00" });
    await bind();
    expect(job.work.request_seq).toBe(42);
    expect(job.work.arrived).toBe(queuedAt);
    expect(job.work.revision_arrived).toBe(arrived);
    expect(await Bun.file(join(destination, "packet/argument.json")).json()).toEqual(argument);
  } finally {
    await rm(directory, { recursive: true });
  }
});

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

test.each([
  { expired: true, cold: false, packet: "a saved packet past its deadline" },
  { expired: true, cold: true, packet: "missing packets past its deadline" },
  { expired: false, cold: true, packet: "missing packets before its deadline" },
  { expired: false, cold: false, packet: "a malformed argument" },
])("a worker keeps the sealed verdict with $packet", async ({ cold, expired }) => {
  await withSavedJudge(async (fixture) => {
    const verdict = { verdict: "hold", hold_reason: "owner-only-setting", evidence: [] };
    const hash = hashVerdict(verdict);
    const started = expired ? fixture.job.started : new Date().toISOString();
    const before = newEntry({
      ...fixture.claim,
      started,
      type: "verdict_before",
      verdict_before: verdict,
      verdict_before_hash: hash,
      verdict_before_at: fixture.claim.at,
    });
    await writeFile(
      fixture.activeLedger,
      insertInDay("", before.at.slice(0, 10), before.kind, renderEntry(before))
    );
    if (cold) {
      await rm(fixture.jobPath);
      await rm(join(fixture.jobDir, "packet"), { recursive: true });
    } else if (!expired) {
      await writeFile(fixture.jobPath, JSON.stringify({ ...fixture.job, started }));
      await writeFile(
        join(fixture.jobDir, "packet", "facts.json"),
        JSON.stringify({
          item: fixture.job.work,
          facts: { subject: "Code review", evidence: [] },
          withheld: [],
        })
      );
    }

    const result = await fixture.runResume(fixture.activeConfig);
    expect(result.status, result.stderr).toBe(0);
    const rows = await openLedger(fixture.activeLedger).readDays();
    expect(rows.map((row) => row.type)).toEqual(["verdict_before", "verdict"]);
    expect(rows.at(-1)).toMatchObject({
      ...verdict,
      verdict_before_hash: hash,
      judge_session: fixture.job.session,
    });
    expect(await Bun.file(join(fixture.jobDir, "reads.jsonl")).exists()).toBe(false);
    if (cold || expired)
      expect(await Bun.file(join(fixture.jobDir, "omp.stderr")).exists()).toBe(false);
  });
});

test.each([
  {
    verdict: "act",
    action: "request_changes",
    act_text: "Revise the patch",
    evidence: [
      { link: "https://github.com/example/repo/pull/42", quote: "The patch changes the queue." },
    ],
  },
  { verdict: "cannot_judge", cannot_judge_reason: "The preview was unreadable", evidence: [] },
])("a worker finalizes $verdict safely when the late stage has expired", async (verdict) => {
  await withSavedJudge(async (fixture) => {
    const before = newEntry({
      ...fixture.claim,
      type: "verdict_before",
      verdict_before: verdict,
      verdict_before_hash: hashVerdict(verdict),
      verdict_before_at: fixture.claim.at,
    });
    await writeFile(
      fixture.activeLedger,
      insertInDay("", before.at.slice(0, 10), before.kind, renderEntry(before))
    );
    const result = await fixture.runResume(fixture.activeConfig);
    expect(result.status, result.stderr).toBe(0);
    const rows = await openLedger(fixture.activeLedger).readDays();
    expect(rows.map((row) => row.type)).toEqual(["verdict_before", "verdict"]);
    expect(rows.at(-1)).toMatchObject({
      verdict: "cannot_judge",
      cannot_judge_reason:
        verdict.cannot_judge_reason ??
        "The late argument packet could not be read before the judgement deadline",
      verdict_before: verdict,
    });
  });
});

test.each([false, true])(
  "a resumed act checks its saved argument binding (swapped: %s)",
  async (swapped) => {
    await withSavedJudge(async (fixture) => {
      const verdict = {
        verdict: "act",
        action: "approve",
        act_text: "Keep the queue. The owner's proxy wrote this.",
        evidence: [{ link: "https://github.com/example/repo/pull/42", quote: "Keep the queue" }],
      };
      const before = newEntry({
        ...fixture.claim,
        type: "verdict_before",
        verdict_before: verdict,
        verdict_before_hash: hashVerdict(verdict),
        verdict_before_at: fixture.claim.at,
      });
      const launcher = join(fixture.jobDir, "omp");
      const { kind, item, project, revision, arrived } = fixture.job.work;
      const binding = {
        kind,
        item,
        project,
        revision: swapped ? "a".repeat(40) : revision,
        arrived,
      };
      await Promise.all([
        writeFile(
          fixture.activeLedger,
          insertInDay("", before.at.slice(0, 10), before.kind, renderEntry(before))
        ),
        writeFile(
          fixture.jobPath,
          JSON.stringify({ ...fixture.job, started: new Date().toISOString() })
        ),
        writeFile(
          join(fixture.jobDir, "packet", "facts.json"),
          JSON.stringify({
            item: fixture.job.work,
            facts: { subject: "Review", evidence: [] },
            withheld: [],
          })
        ),
        writeFile(
          join(fixture.jobDir, "packet", "argument.json"),
          JSON.stringify({ binding, argument: "Leave the queue in place.", entries: [] })
        ),
        writeFile(
          launcher,
          `#!${process.execPath}
for await (const line of console) {
  const request = JSON.parse(line);
  if (!request.message.includes("Leave the queue in place.")) process.exit(1);
  console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:${JSON.stringify(JSON.stringify(verdict))}}]}}));
  console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
}
`,
          { mode: 0o700 }
        ),
      ]);
      const result = await fixture.runResume(fixture.activeConfig, undefined, launcher);
      expect(result.status, result.stderr).toBe(0);
      const [saved, final, ...extra] = await openLedger(fixture.activeLedger).readDays();
      expect(extra).toHaveLength(0);
      expect(saved).toMatchObject({ type: "verdict_before", verdict_before: verdict });
      expect(saved.verdict_before_hash).toMatch(/^[\da-f]{64}$/);
      expect(saved.verdict_before_at).toBe(fixture.claim.at);
      if (swapped) {
        expect(final).toMatchObject({
          type: "verdict",
          verdict: "cannot_judge",
          cannot_judge_reason: "The late argument packet could not be read",
          verdict_before: verdict,
          verdict_before_hash: saved.verdict_before_hash,
        });
        expect(await Bun.file(join(fixture.jobDir, "reads.jsonl")).exists()).toBe(false);
        expect(await Bun.file(join(fixture.jobDir, "omp.stderr")).exists()).toBe(false);
        return;
      }
      expect(final).toMatchObject({
        type: "verdict",
        verdict: "act",
        act_text: "Keep the queue.\n\nThe owner's proxy wrote this.",
        verdict_before: verdict,
        verdict_before_hash: saved.verdict_before_hash,
        verdict_before_at: saved.verdict_before_at,
      });
    });
  }
);

test.each([false, true])(
  "an expired saved question retries only if its facts were unsealed (%s)",
  async (sealed) => {
    await withSavedJudge(async (fixture) => {
      const verdict = {
        verdict: "act",
        action: "answer",
        act_text: "Use the existing queue.",
        evidence: [{ link: "dispatch://EXAMPLE-42", quote: "Queue selection" }],
      };
      const subject = "Answer the Dispatch question.";
      const value = sealed
        ? { subject, as_of: new Date(Date.parse(fixture.job.work.arrived) - 1).toISOString() }
        : { subject, options: ["The asker recommends the new queue."] };
      const before = newEntry({
        ...fixture.claim,
        type: "verdict_before",
        verdict_before: verdict,
        verdict_before_hash: hashVerdict(verdict),
        verdict_before_at: fixture.claim.at,
        initial_reads: JSON.stringify({ name: "owner_proxy_facts", value }) + "\n",
      });
      await writeFile(
        fixture.activeLedger,
        insertInDay("", before.at.slice(0, 10), before.kind, renderEntry(before))
      );
      const result = await fixture.runResume(fixture.activeConfig);
      expect(result.status, result.stderr).toBe(0);
      const rows = await openLedger(fixture.activeLedger).readDays();
      expect(rows.map((row) => row.type)).toEqual(["verdict_before", sealed ? "verdict" : "retry"]);
      if (!sealed) expect(rows.at(-1)?.reason).toContain("sealed question facts");
    }, "questions");
  }
);

test("a worker resumed from a different directory uses the config-relative ledger", async () => {
  await withSavedJudge(async (fixture) => {
    await writeConfig(fixture.job.configPath, "./previous.md");
    const result = await fixture.runResume(undefined, fixture.jobDir);

    expect(result.status, result.stderr).toBe(0);
    const rows = await openLedger(fixture.job.ledger).readDays();
    expect(rows.at(-1)).toMatchObject({ type: "cancelled", judge_session: fixture.job.session });
    expect(await Bun.file(join(fixture.jobDir, "previous.md")).exists()).toBe(false);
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

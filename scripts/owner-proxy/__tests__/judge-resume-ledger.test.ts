import { beforeAll, expect, test } from "bun:test";
import { watch } from "node:fs";
import {
  cp,
  mkdir,
  mkdtemp,
  open,
  readdir,
  readFile,
  rm,
  utimes,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { effectiveMode, loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  entrySection,
  hashVerdict,
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import {
  prepareJudgePacket,
  readJudgeArgument,
} from "../../../skills/owner-proxy/scripts/lib/judge-files.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { decisionEvidenceCut } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { JUDGE_FAILURE_FILE } from "../../../skills/owner-proxy/scripts/lib/judge-verdict.ts";
import {
  type JudgeJob,
  type JudgeWork,
  readWork,
} from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { privateJudgeEnvironment } from "./fixtures/private-judge-environment.ts";

const scripts = join(import.meta.dir, "../../../skills/owner-proxy/scripts");
const cli = join(scripts, "owner-proxy.ts");
const judgeWorker = join(scripts, "lib", "judge-run.ts");
const runtime = join(scripts, "lib", "judge-runtime.ts");
const configModule = join(scripts, "lib", "config.ts");
// The ledger and read history sync each write. A busy shared disk makes each sync take seconds.
const scratchRoot = memoryRoot();
const shellWord = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;

interface CommandResult {
  status: number;
  stdout: string;
  stderr: string;
}

interface SavedJudgeFixture {
  job: JudgeJob & { work: JudgeWork & { arrived: string } };
  jobPath: string;
  jobDir: string;
  claim: ProxyEntry;
  claimHistory: string;
  oldHistory: string;
  activeConfig: string;
  activeLedger: string;
  runCli(configPath: string): Promise<CommandResult>;
  runWorker(preload?: string, launcher?: string): Promise<CommandResult>;
  runResume(
    configPath?: string,
    cwd?: string,
    launcher?: string,
    readFailure?: string
  ): Promise<CommandResult>;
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
      report_to: "file:./notices.jsonl",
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
  const work: SavedJudgeFixture["job"]["work"] = {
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
  const job: SavedJudgeFixture["job"] = {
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
    writeFile(
      join(directory, "git"),
      `#!/bin/sh
case "$3:$4" in
  remote:get-url) printf '%s\\n' 'https://github.com/example/repo.git' ;;
  ls-tree:-rtz) printf '100644 blob %040d\\tREADME.md\\000' 1 ;;
  *) exit 92 ;;
esac
`,
      { mode: 0o700 }
    ),
  ]);

  async function run(args: string[], stdin?: Blob, cwd = directory, launcher = "/bin/true") {
    const child = Bun.spawn([process.execPath, ...args], {
      cwd,
      env: {
        ...process.env,
        XDG_STATE_HOME: state,
        XDG_CONFIG_HOME: directory,
        PATH: `${directory}:${process.env.PATH}`,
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
    runWorker: (preload, launcher) =>
      run(
        [
          "--preload",
          ledgerLockPreload,
          ...(preload ? ["--preload", preload] : []),
          judgeWorker,
          session,
        ],
        undefined,
        directory,
        launcher
      ),
    // The public CLI finds a session by claim. Call the exported resume command in
    // a subprocess when the test needs to name a session independently of the ledger.
    runResume: (configPath, cwd, launcher, readFailure) =>
      run(
        [
          "--preload",
          ledgerLockPreload,
          "--eval",
          `import { loadConfig } from ${JSON.stringify(configModule)};
import { resumeJudge } from ${JSON.stringify(runtime)};
const running = await resumeJudge(
  ${JSON.stringify(session)},
  ${configPath === undefined ? "undefined" : `loadConfig(${JSON.stringify(configPath)})`},
  ${readFailure === undefined ? "undefined" : `async () => { throw new Error(${JSON.stringify(readFailure)}); }`}
);
console.log(JSON.stringify({ session: running.session }));`,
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
  const directory = await mkdtemp(join(scratchRoot, "owner-proxy-resume-"));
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
    expect(() => readWork({ ...work, request_seq: "42" })).toThrow(
      "invalid Dispatch request binding"
    );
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
      writeFile(
        factsPath,
        JSON.stringify({
          item: { ...item, id: "843b4aec-2804-42a5-9459-c60603000001" },
          facts: { evidence: [] },
          withheld: [],
        })
      );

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

test("a stop during the retry append still releases the judge's claim", async () => {
  await withSavedJudge(async (fixture) => {
    const realFlock = Bun.which("flock");
    if (!realFlock) throw new Error("The file ledger fixture needs flock");
    const directory = fixture.job.checkout;
    const stopped = join(directory, "ledger-with-stop.md");
    const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;
    await Promise.all([
      writeFile(fixture.activeLedger, fixture.claimHistory),
      writeFile(stopped, fixture.oldHistory),
      writeFile(
        join(directory, "flock"),
        `#!/bin/sh
# Change the real file ledger after the retry append has read its snapshot.
if [ "$1" = --exclusive ] && [ -f ${quote(stopped)} ]; then
  mv -- ${quote(stopped)} ${quote(fixture.activeLedger)} || exit 1
fi
exec ${quote(realFlock)} "$@"
`,
        { mode: 0o700 }
      ),
    ]);

    await using lock = await open(`${fixture.activeLedger}.lock`, "a");
    expect(
      await Bun.spawn([realFlock, "--exclusive", "--nonblock", "0"], { stdin: lock.fd }).exited
    ).toBe(0);
    const stopMoved = Promise.withResolvers<void>();
    const changes = watch(directory, { persistent: false }, (event, name) => {
      if (event === "rename" && name === basename(stopped)) stopMoved.resolve();
    });
    const resume = fixture.runResume(fixture.activeConfig, undefined, "/bin/false");
    try {
      await Promise.race([
        stopMoved.promise,
        resume.then(({ stderr }) => {
          throw new Error(`The retry did not contend with the stop fixture: ${stderr}`);
        }),
      ]);
    } finally {
      changes.close();
      await lock.close();
    }
    const result = await resume;
    expect(result.status, result.stderr).toBe(0);
    expect(JSON.parse(result.stdout)).toMatchObject({ session: fixture.job.session });
    const rows = await openLedger(fixture.activeLedger).readDays();
    expect(rows.filter((row) => row.type === "stop")).toHaveLength(1);
    expect(rows.filter((row) => row.kind === fixture.claim.kind)).toEqual([
      fixture.claim,
      expect.objectContaining({
        type: expect.stringMatching(/^(retry|cancelled)$/),
        judge_session: fixture.job.session,
      }),
    ]);
  });
});

test.concurrent.each([
  { expired: true, cold: false, name: "an expired hold with a saved packet retries" },
  { expired: true, cold: true, name: "an expired hold with missing packets retries" },
  { expired: false, cold: true, name: "an in-time hold with missing packets stays valid" },
  { expired: false, cold: false, name: "an in-time hold with a malformed argument stays valid" },
  {
    expired: false,
    cold: false,
    readable: true,
    name: "an in-time hold with a complete packet stays valid without the model",
  },
  {
    expired: false,
    cold: true,
    cannotJudge: true,
    name: "an in-time cannot-judge verdict with missing packets stays valid",
  },
])("$name", async ({ cold, expired, cannotJudge, readable }) => {
  await withSavedJudge(async (fixture) => {
    const verdict = cannotJudge
      ? { verdict: "cannot_judge", cannot_judge_reason: "The preview was unreadable", evidence: [] }
      : { verdict: "hold", hold_reason: "owner-only-setting", evidence: [] };
    const hash = hashVerdict(verdict);
    const started = expired ? fixture.job.started : new Date().toISOString();
    const receipt = readable
      ? {
          missing_approved_specs: ["dispatch://EXAMPLE/artifact/queue-spec-md"],
          missing_architecture: "example/repo",
        }
      : {};
    const before = newEntry({
      ...fixture.claim,
      started,
      type: "verdict_before",
      ...receipt,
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
      if (readable) {
        const { kind, item, project, revision, arrived } = fixture.job.work;
        await Bun.write(
          join(fixture.jobDir, "packet", "argument.json"),
          JSON.stringify({
            binding: { kind, item, project, revision, arrived },
            argument: "Keep the existing queue.",
            entries: [],
          })
        );
      }
    }

    const result = await fixture.runResume(fixture.activeConfig);
    expect(result.status, result.stderr).toBe(0);
    const rows = await openLedger(fixture.activeLedger).readDays();
    expect(rows.map((row) => row.type)).toEqual(["verdict_before", expired ? "retry" : "verdict"]);
    expect(rows.at(-1)).toMatchObject({
      ...(expired ? { state: "retry", reason: expect.stringContaining("time limit") } : verdict),
      ...receipt,
      verdict_before: verdict,
      verdict_before_hash: hash,
      judge_session: fixture.job.session,
    });
    if (expired) expect(rows.at(-1)?.verdict).toBeUndefined();
    expect(await Bun.file(join(fixture.jobDir, "reads.jsonl")).exists()).toBe(false);
    expect(await Bun.file(join(fixture.jobDir, "omp.stderr")).exists()).toBe(false);
  });
});

test.concurrent.each([
  {
    verdict: "act",
    action: "request_changes",
    act_text: "Revise the patch",
    evidence: [
      { link: "https://github.com/example/repo/pull/42", quote: "The patch changes the queue." },
    ],
  },
  { verdict: "cannot_judge", cannot_judge_reason: "The preview was unreadable", evidence: [] },
])("the judgement deadline releases a sealed $verdict as a retry", async (verdict) => {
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
    const { kind, item, project, revision, arrived } = fixture.job.work;
    await Bun.write(
      join(fixture.jobDir, "packet", "argument.json"),
      JSON.stringify({
        binding: { kind, item, project, revision, arrived },
        argument: "The argument packet is readable.",
        entries: [],
      })
    );
    const result = await fixture.runResume(fixture.activeConfig);
    expect(result.status, result.stderr).toBe(0);
    const rows = await openLedger(fixture.activeLedger).readDays();
    expect(rows.map((row) => row.type)).toEqual(["verdict_before", "retry"]);
    expect(rows.at(-1)).toMatchObject({
      state: "retry",
      reason: expect.stringContaining("time limit"),
      verdict_before: verdict,
      verdict_before_hash: before.verdict_before_hash,
    });
    expect(rows.at(-1)?.verdict).toBeUndefined();
  });
});

test.concurrent.each([
  {
    verdict: "act",
    action: "approve",
    act_text: "Keep the queue.",
    evidence: [{ link: "https://github.com/example/repo/pull/42", quote: "Keep the queue" }],
  },
  { verdict: "hold", hold_reason: "owner-only-setting", evidence: [] },
  { verdict: "cannot_judge", cannot_judge_reason: "The preview was unreadable", evidence: [] },
])("a failed required source refresh releases a sealed $verdict as a retry", async (verdict) => {
  await withSavedJudge(async (fixture) => {
    const before = newEntry({
      ...fixture.claim,
      type: "verdict_before",
      verdict_before: verdict,
      verdict_before_hash: hashVerdict(verdict),
      verdict_before_at: fixture.claim.at,
    });
    await Promise.all([
      writeFile(
        fixture.activeLedger,
        insertInDay("", before.at.slice(0, 10), before.kind, renderEntry(before))
      ),
      writeFile(
        fixture.jobPath,
        JSON.stringify({
          ...fixture.job,
          started: new Date().toISOString(),
          work: { ...fixture.job.work, packetDir: undefined },
        })
      ),
    ]);
    await fixture.runResume(fixture.activeConfig, undefined, undefined, "Dispatch returned 503");
    const [first, retry, ...extra] = await openLedger(fixture.activeLedger).readDays();
    expect(extra).toHaveLength(0);
    expect(first).toEqual(before);
    expect(retry).toMatchObject({
      type: "retry",
      state: "retry",
      judge_session: fixture.job.session,
      verdict_before_hash: before.verdict_before_hash,
    });
    expect(retry.verdict).toBeUndefined();
  });
});

test("a tracked Dispatch read that fails during resume releases the sealed hold", async () => {
  await withSavedJudge(async (fixture) => {
    const started = new Date().toISOString();
    const hold = { verdict: "hold", hold_reason: "owner-only-setting", evidence: [] };
    const path = `/api/v2/asks/${fixture.job.work.item.split("/").at(-1)}`;
    const log = join(fixture.jobDir, "refresh-read");
    const cutoff = new Date(Date.parse(fixture.job.work.arrived) - 1).toISOString();
    const initialRead = {
      name: "owner_proxy_facts",
      value: { subject: "Answer the Dispatch question.", as_of: cutoff },
    };
    const before = newEntry({
      ...fixture.claim,
      started,
      type: "verdict_before",
      verdict_before: hold,
      verdict_before_hash: hashVerdict(hold),
      verdict_before_at: fixture.claim.at,
      initial_reads: `${JSON.stringify(initialRead)}\n`,
    });
    await Promise.all([
      Bun.write(
        fixture.activeLedger,
        insertInDay("", before.at.slice(0, 10), before.kind, renderEntry(before))
      ),
      Bun.write(
        fixture.jobPath,
        JSON.stringify({
          ...fixture.job,
          started,
          work: { ...fixture.job.work, packetDir: undefined },
        })
      ),
      writeFile(
        join(fixture.job.checkout, "dispatch"),
        `#!/bin/sh
printf '%s\\n' "$3" >> '${log}'
printf 'dispatch: status: 503\\n' >&2
exit 1
`,
        { mode: 0o700 }
      ),
    ]);

    const result = await fixture.runResume(fixture.activeConfig);
    expect(await Bun.file(log).text()).toBe(`${path}\n`);
    const rows = await openLedger(fixture.activeLedger).readDays();
    expect(rows.map((row) => row.type)).toEqual(["verdict_before", "retry"]);
    expect(rows.at(-1)).toMatchObject({
      state: "retry",
      reason: expect.stringContaining(path),
      verdict_before: hold,
      verdict_before_hash: before.verdict_before_hash,
    });
    expect(rows.at(-1)?.verdict).toBeUndefined();
    const history = join(fixture.job.checkout, "state", "legion", "owner-proxy", "judge-reads");
    const files = (await readdir(history)).filter((name) => name.endsWith(".json"));
    expect(files).toHaveLength(1);
    const failure = await Bun.file(join(history, files[0])).json();
    expect(failure).toMatchObject({ read: path, first_failure_at: failure.last_failure_at });
    expect(result.status, result.stderr).toBe(1);
  }, "questions");
});

test("a persistent required read failure becomes cannot-judge despite a sealed hold", async () => {
  await withSavedJudge(async (fixture) => {
    const hold = { verdict: "hold", hold_reason: "owner-only-setting", evidence: [] };
    const before = newEntry({
      ...fixture.claim,
      type: "verdict_before",
      verdict_before: hold,
      verdict_before_hash: hashVerdict(hold),
      verdict_before_at: fixture.claim.at,
    });
    const { kind, item, project, revision, arrived } = fixture.job.work;
    const reason =
      "The required read /api/v2/issues/EXAMPLE-42 has failed since 2026-01-01T00:00:00.000Z, " +
      "most recently at 2026-01-01T00:30:00.000Z.";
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
          facts: { subject: "Code review", evidence: [], cannotRead: reason },
          withheld: [],
        })
      ),
      writeFile(
        join(fixture.jobDir, "packet", "argument.json"),
        JSON.stringify({
          binding: { kind, item, project, revision, arrived },
          argument: "",
          entries: [],
        })
      ),
    ]);

    const result = await fixture.runResume(fixture.activeConfig);
    expect(result.status, result.stderr).toBe(0);
    const [first, final, ...extra] = await openLedger(fixture.activeLedger).readDays();
    expect(extra).toHaveLength(0);
    expect(first).toEqual(before);
    expect(final).toMatchObject({
      type: "verdict",
      verdict: "cannot_judge",
      cannot_judge_reason: reason,
      verdict_before: hold,
      verdict_before_hash: before.verdict_before_hash,
    });
    expect(await Bun.file(join(fixture.jobDir, "omp.stderr")).exists()).toBe(false);
  });
});

test("the judgement deadline releases a claim when it passes before the final append", async () => {
  await withSavedJudge(async (fixture) => {
    const verdict = {
      verdict: "act",
      action: "approve",
      act_text: "Keep the queue.",
      evidence: [{ link: "https://github.com/example/repo/pull/42", quote: "Keep the queue" }],
    };
    const before = newEntry({
      ...fixture.claim,
      type: "verdict_before",
      verdict_before: verdict,
      verdict_before_hash: hashVerdict(verdict),
      verdict_before_at: fixture.claim.at,
    });
    const { kind, item, project, revision, arrived } = fixture.job.work;
    const launcher = join(fixture.jobDir, "omp");
    const expired = join(fixture.jobDir, "late-model-reply");
    const clock = join(fixture.jobDir, "clock.ts");
    const started = new Date();
    const reply = JSON.stringify({
      type: "message_end",
      message: { role: "assistant", content: [{ type: "text", text: JSON.stringify(verdict) }] },
    });
    await Promise.all([
      writeFile(
        fixture.activeLedger,
        insertInDay("", before.at.slice(0, 10), before.kind, renderEntry(before))
      ),
      writeFile(
        fixture.jobPath,
        JSON.stringify({
          ...fixture.job,
          configPath: fixture.activeConfig,
          ledger: fixture.activeLedger,
          started: started.toISOString(),
        })
      ),
      writeFile(
        join(fixture.jobDir, "packet", "facts.json"),
        JSON.stringify({
          item: fixture.job.work,
          facts: { subject: "Code review", evidence: [] },
          withheld: [],
        })
      ),
      writeFile(
        join(fixture.jobDir, "packet", "argument.json"),
        JSON.stringify({
          binding: { kind, item, project, revision, arrived },
          argument: "Keep the existing queue.",
          entries: [],
        })
      ),
      writeFile(
        clock,
        `import { existsSync } from "node:fs";
const now = Date.now;
Date.now = () => existsSync(${JSON.stringify(expired)}) ? ${started.getTime() + 20 * 60_000} : now();
`
      ),
      // A shell stand-in answers the one late prompt without starting another Bun process.
      writeFile(
        launcher,
        `#!/bin/sh
IFS= read -r request || exit 1
case "$request" in *"Keep the existing queue."*) ;; *) exit 1 ;; esac
printf '%s' 'late model prompt reached' > ${shellWord(expired)} || exit 1
printf '%s\\n' ${shellWord(reply)} '{"type":"prompt_result","id":"judgement-1","status":"completed"}'
`,
        { mode: 0o700 }
      ),
    ]);

    const { status, stderr } = await fixture.runWorker(clock, launcher);
    const modelLog = Bun.file(join(fixture.jobDir, "omp.stderr"));
    const modelErrors = (await modelLog.exists()) ? await modelLog.text() : "No model launched";
    expect(await Bun.file(expired).exists(), `${status}: ${stderr}\n${modelErrors}`).toBe(true);
    const [first, retry, ...extra] = await openLedger(fixture.activeLedger).readDays();
    expect(extra).toHaveLength(0);
    expect(first).toEqual(before);
    expect(retry).toMatchObject({
      type: "retry",
      state: "retry",
      reason: expect.stringContaining("time limit"),
      verdict_before_hash: before.verdict_before_hash,
    });
    expect(retry.verdict).toBeUndefined();
    expect(status, stderr).toBe(1);
  });
});

const decisionFixture = temporaryDirectory("owner-proxy-model-fixture", { root: scratchRoot });
const decisionLauncher = join(decisionFixture, "omp");
const ledgerLockPreload = join(decisionFixture, "ledger-location.ts");
const decisionSearch = "/api/v2/search?q=Build+queue+selection&project=EXAMPLE&kind=ask&limit=20";
beforeAll(async () => {
  const model = join(decisionFixture, "judge-model.ts");
  const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;
  await Promise.all([
    writeFile(
      ledgerLockPreload,
      `import { join } from "node:path";
import { tryFixtureLedgerLocationLock } from ${JSON.stringify(
        new URL("./fixtures/fixture-ledger-location-lock.ts", import.meta.url).href
      )};

const root = process.env.XDG_CONFIG_HOME;
const fixtureLocks = root
  ? [join(root, "active.yaml.ledger-location.lock"), join(root, "previous.yaml.ledger-location.lock")]
  : [];
const spawn = Bun.spawn.bind(Bun);
Bun.spawn = (command, options) => {
  if (Array.isArray(command)) {
    if (!options?.signal && fixtureLocks.includes(command[7])) {
      const lock = tryFixtureLedgerLocationLock(command, command[7]);
      if (lock) return lock;
    }
    if (command.length === 7 && command[0] === "flock" && command[1] === "-n" &&
        command[2] === "-F" && command[3].endsWith("/process.lock") &&
        command[4] === process.execPath && command[5] === ${JSON.stringify(judgeWorker)}) {
      return spawn([...command.slice(0, 5), "--preload", import.meta.path, ...command.slice(5)], options);
    }
  }
  return spawn(command, options);
};
`
    ),
    writeFile(
      model,
      `const flags = Bun.argv.slice(2);
// Load the extension selected by the actual judge launcher.
const { default: activate } = await import(flags[flags.indexOf("--extension") + 1]);
const tools = new Map();
activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
for await (const line of console) {
  const request = JSON.parse(line);
  let reply;
  if (tools.has("decision_read_skill")) {
    for (const name of ["dispatch-decision-support", "using-dispatch"]) {
      await tools.get("decision_read_skill").execute("skill", { uri: "skill://" + name });
    }
    await tools.get("decision_dispatch_read").execute("search", {
      path: ${JSON.stringify(decisionSearch)}
    }).catch(() => {});
    reply = [];
  } else {
    try {
      for (const name of ["owner_proxy_facts", "owner_proxy_instructions", "dispatch_decision_support", "owner_proxy_thread"])
        await tools.get(name).execute();
    } catch {}
    reply = { verdict: "hold", hold_reason: "owner-only-setting", evidence: [] };
  }
  console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:JSON.stringify(reply)}]}}));
  console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
}
`
    ),
    writeFile(
      decisionLauncher,
      `#!/bin/sh
exec ${quote(process.execPath)} ${quote(model)} "$@"
`,
      { mode: 0o700 }
    ),
  ]);
});

test("a bound argument packet refuses an unsupported action list", async () => {
  await withSavedJudge(async ({ job, jobDir }) => {
    const { kind, item, project, revision, arrived } = job.work;
    await Bun.write(
      join(jobDir, "packet", "argument.json"),
      JSON.stringify({
        binding: { kind, item, project, revision, arrived },
        argument: "Keep the queue.",
        entries: [],
        allowedActions: ["merge"],
      })
    );
    await expect(readJudgeArgument(job)).rejects.toThrow(
      "The argument packet actions do not match the kind"
    );
  });
});

test.concurrent.each([
  { name: "a late empty selection releases a sealed question as a retry", selected: [] },
  {
    name: "two choices on a choose-one question release the claim as a retry",
    selected: ["Queue A", "Queue B"],
  },
])("$name", async ({ selected }) => {
  await withSavedJudge(async (fixture) => {
    const { kind, item, project, revision, arrived } = fixture.job.work;
    const evidence = [{ link: item, quote: "Queue selection" }];
    const verdict = { verdict: "act", action: "answer", act_text: "Use Queue A.", evidence };
    const cutoff = new Date(Date.parse(arrived) - 1).toISOString();
    const subject = "Answer the Dispatch question.";
    const before = newEntry({
      ...fixture.claim,
      type: "verdict_before",
      verdict_before: verdict,
      verdict_before_hash: hashVerdict(verdict),
      verdict_before_at: fixture.claim.at,
      initial_reads: `${JSON.stringify({ name: "owner_proxy_facts", value: { subject, as_of: cutoff } })}\n`,
    });
    const launcher = join(fixture.jobDir, "omp");
    const reply = JSON.stringify({
      type: "message_end",
      message: {
        role: "assistant",
        content: [{ type: "text", text: JSON.stringify({ ...verdict, selected }) }],
      },
    });
    await Promise.all([
      Bun.write(
        fixture.activeLedger,
        insertInDay("", before.at.slice(0, 10), before.kind, renderEntry(before))
      ),
      Bun.write(
        fixture.jobPath,
        JSON.stringify({
          ...fixture.job,
          started: new Date().toISOString(),
          configPath: fixture.activeConfig,
          ledger: fixture.activeLedger,
        })
      ),
      Bun.write(
        join(fixture.jobDir, "packet", "facts.json"),
        JSON.stringify({
          item: { ...fixture.job.work, evidence_at: cutoff },
          facts: { subject, evidence: [] },
          withheld: [],
        })
      ),
      Bun.write(
        join(fixture.jobDir, "packet", "argument.json"),
        JSON.stringify({
          binding: { kind, item, project, revision, arrived },
          argument: "Choose one queue.",
          entries: [],
          option_labels: ["Queue A", "Queue B"],
          multiple: false,
        })
      ),
      writeFile(
        join(fixture.job.checkout, "dispatch"),
        `#!/bin/sh
[ "$#:$1:$2:$3" = '3:api:--path:/api/v2/projects' ] || exit 92
printf '%s\\n' '${JSON.stringify({ items: [{ key: project }], total: 1, next: null })}'
`,
        { mode: 0o700 }
      ),
      writeFile(
        launcher,
        `#!/bin/sh
IFS= read -r prompt || exit 1
case "$prompt" in *"Choose one queue."*) ;; *) exit 1 ;; esac
printf '%s\\n' '${reply}' '{"type":"prompt_result","id":"judgement-1","status":"completed"}'
`,
        { mode: 0o700 }
      ),
    ]);

    const result = await fixture.runWorker(undefined, launcher);
    const rows = await openLedger(fixture.activeLedger).readDays();
    expect(rows.map((row) => row.type)).toEqual(["verdict_before", "retry"]);
    expect(rows.at(-1)).toMatchObject({
      state: "retry",
      reason: "The late judgement response was unreadable or incomplete",
      verdict_before_hash: before.verdict_before_hash,
    });
    expect(rows.at(-1)?.verdict).toBeUndefined();
    expect(result.status, result.stderr).toBe(1);
  }, "questions");
});

// Not parallel: seeding the read history uses the test's state directory.
test.each([
  {
    name: "a persistent configured principles read failure becomes cannot-judge",
    principles: true,
    persistent: true,
    recovered: false,
  },
  {
    name: "an answered deleted principles document immediately becomes cannot-judge",
    principles: true,
    persistent: true,
    recovered: false,
    deleted: true,
  },
  {
    name: "a failed decision search releases the judgement without a verdict",
    principles: false,
    persistent: false,
    recovered: false,
  },
  {
    name: "a persistent decision search failure becomes cannot-judge",
    principles: false,
    persistent: true,
    recovered: false,
  },
  {
    name: "an answered decision search clears its failure history",
    principles: false,
    persistent: true,
    recovered: true,
  },
])("$name", async ({ principles, persistent, recovered, deleted }) => {
  await withSavedJudge(async (fixture) => {
    const source = principles ? "dispatch://EXAMPLE-12/artifact/principles" : decisionSearch;
    const principleId = "01222222-1111-4222-8333-eeeeeeeeeeee";
    const metadata = "/api/v2/artifacts?issue=EXAMPLE-12&slug=principles";
    const principleText = `/api/v2/artifacts/${principleId}?include=text,blocks`;
    const read = principles
      ? `principles ${source} ${principleText}`
      : `decision support ${source}`;
    const first = new Date(Date.now() - 31 * 60_000).toISOString();
    const readLog = join(fixture.jobDir, "required-read");
    const config = await Bun.file(fixture.activeConfig).json();
    await Promise.all([
      ...(principles
        ? [
            Bun.write(
              fixture.activeConfig,
              JSON.stringify({ ...config, principles: { document: source } })
            ),
          ]
        : []),
      Bun.write(fixture.activeLedger, fixture.claimHistory),
      Bun.write(
        fixture.jobPath,
        JSON.stringify({
          ...fixture.job,
          started: new Date().toISOString(),
          configPath: fixture.activeConfig,
          ledger: fixture.activeLedger,
        })
      ),
      Bun.write(
        join(fixture.jobDir, "packet", "facts.json"),
        JSON.stringify({
          item: fixture.job.work,
          facts: { subject: "Build queue selection", evidence: [] },
          withheld: [],
        })
      ),
      writeFile(
        join(fixture.job.checkout, "dispatch"),
        `#!/bin/sh
printf '%s\\n' "$*" >> '${readLog}'
[ "$#" -eq 3 ] && [ "$1" = api ] && [ "$2" = --path ] || exit 92
${
  principles
    ? `
if [ "$3" = '${metadata}' ]; then
  printf '%s\\n' '${JSON.stringify({
    items: [
      {
        id: principleId,
        project: "EXAMPLE",
        issue_key: "EXAMPLE-12",
        slug: "principles",
        kind: "doc",
        latest_version: 1,
      },
    ],
    total: 1,
    next: null,
  })}'
  exit 0
fi
[ "$3" = '${principleText}' ] || exit 92
`
    : `
case "$3" in
  '${decisionSearch}&as_of='?*) ;;
  *) exit 92 ;;
esac
`
}
${
  recovered
    ? `cut=$(printf '%s' "\${3##*&as_of=}" | sed 's/%3A/:/g')
printf 'Left out at %s: nothing\\n' "$cut" >&2
printf '%s\\n' '{"items":[],"total":0,"next":null}'`
    : deleted
      ? `printf '%s\\n' 'warning: settings changed' 'ARTIFACT_DELETED: document deleted'\nprintf '%s\\n' 'dispatch: status: 410' >&2\nexit 1`
      : "exit 1"
}
`,
        { mode: 0o700 }
      ),
      writeFile(
        join(fixture.job.checkout, "gh"),
        `#!/bin/sh
[ "$1" = api ] && [ "$2" = --include ] || exit 2
case "$3" in
  repos/example/repo/pulls/42/reviews?*|repos/example/repo/pulls/42/comments?*)
    printf 'HTTP/2 200\\r\\n\\r\\n[]\\n' ;;
  *) exit 2 ;;
esac
`,
        { mode: 0o700 }
      ),
    ]);
    const seedResult = join(fixture.jobDir, "read-seed-result");
    const preload = persistent ? join(fixture.jobDir, "seed-read.ts") : undefined;
    if (preload) {
      await Bun.write(
        preload,
        `import { loadConfig } from ${JSON.stringify(configModule)};
import { withJudgeRead } from ${JSON.stringify(join(scripts, "lib", "judge-read-failures.ts"))};
const { configPath, work, read, first } = ${JSON.stringify({
          configPath: fixture.activeConfig,
          work: fixture.job.work,
          read,
          first,
        })};
const failure = new Error("Fixture transport error");
const result = await withJudgeRead(
  loadConfig(configPath), work, read,
  async () => { throw failure; },
  () => new Date(first),
).then(() => "resolved", error => error === failure ? "recorded" : String(error));
await Bun.write(${JSON.stringify(seedResult)}, result);
if (result !== "recorded") throw new Error(result);
`
      );
    }

    const { status, stderr } = await fixture.runWorker(preload, decisionLauncher);
    if (preload) {
      const result = await Bun.file(seedResult).text();
      expect(result).toBe("recorded");
    }
    const called = (await Bun.file(readLog).text()).trimEnd().split("\n");
    if (principles)
      expect(called).toEqual([`api --path ${metadata}`, `api --path ${principleText}`]);
    else expect(called).toEqual([expect.stringContaining(`api --path ${source}&as_of=`)]);
    const rows = await openLedger(fixture.activeLedger).readDays();
    if (!persistent) {
      expect(rows.map((row) => row.type)).toEqual(["judging", "retry"]);
      expect(rows.at(-1)).toMatchObject({ reason: expect.stringContaining(source) });
      expect(rows.at(-1)?.verdict).toBeUndefined();
      expect(status, stderr).toBe(1);
      return;
    }
    expect(rows.map((row) => row.type)).toEqual(["judging", "verdict_before", "verdict"]);
    if (recovered) {
      expect(rows.at(-1)).toMatchObject({ verdict: "hold", hold_reason: "owner-only-setting" });
      const history = join(fixture.job.checkout, "state", "legion", "owner-proxy", "judge-reads");
      expect((await readdir(history)).filter((name) => name.endsWith(".json"))).toEqual([]);
    } else if (deleted) {
      expect(rows.at(-1)).toMatchObject({
        verdict: "cannot_judge",
        cannot_judge_reason: expect.stringContaining(`Dispatch answered 410 for ${principleText}`),
        cost: 0,
      });
      const history = join(fixture.job.checkout, "state", "legion", "owner-proxy", "judge-reads");
      expect((await readdir(history)).filter((name) => name.endsWith(".json"))).toEqual([]);
    } else {
      expect(rows.at(-1)).toMatchObject({
        verdict: "cannot_judge",
        cannot_judge_reason: expect.stringContaining(
          `The required read ${read} has failed since ${first}, most recently at`
        ),
        cost: 0,
      });
    }
    if (principles) expect(await Bun.file(join(fixture.jobDir, "omp.stderr")).exists()).toBe(false);
    expect(status, stderr).toBe(0);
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
      const reply = JSON.stringify({
        type: "message_end",
        message: { role: "assistant", content: [{ type: "text", text: JSON.stringify(verdict) }] },
      });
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
        // A shell stand-in answers the one late prompt without starting another Bun process.
        writeFile(
          launcher,
          `#!/bin/sh
IFS= read -r request || exit 1
case "$request" in *"Leave the queue in place."*) ;; *) exit 1 ;; esac
printf '%s\\n' ${shellWord(reply)} '{"type":"prompt_result","id":"judgement-1","status":"completed"}'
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
        act_text:
          "Keep the queue.\n\nWritten by the owner's proxy, an agent that acts for the owner.",
        verdict_before: verdict,
        verdict_before_hash: saved.verdict_before_hash,
        verdict_before_at: saved.verdict_before_at,
      });
    });
  }
);

const queueDecisionId = "44444444-4444-4444-8444-444444444444";
const queueDecision = {
  link: `dispatch://EXAMPLE-19/ask/${queueDecisionId}`,
  quote: "Keep the queue for this rollout.",
};
const citedAct = {
  verdict: "act",
  action: "approve",
  act_text: "Keep the queue.\n\nWritten by the owner's proxy, an agent that acts for the owner.",
  evidence: [queueDecision],
};

function citedActReads(at: string) {
  const reads = [
    { name: "owner_proxy_facts" },
    { name: "owner_proxy_instructions" },
    {
      name: "dispatch_decision_support",
      value: {
        as_of: at,
        session: "first-decision-reader",
        records: [
          {
            kind: "answer",
            link: queueDecision.link,
            quotes: [queueDecision.quote],
            context: "Which queue applies to this rollout?",
            date: at,
            same_question: true,
          },
        ],
      },
    },
    { name: "owner_proxy_thread" },
  ];
  return `${reads.map((read) => JSON.stringify(read)).join("\n")}\n`;
}

async function prepareLateActWorker(fixture: SavedJudgeFixture, history = fixture.claimHistory) {
  const { kind, item, project, revision, arrived } = fixture.job.work;
  await Promise.all([
    writeFile(fixture.activeLedger, history),
    writeFile(
      fixture.jobPath,
      JSON.stringify({
        ...fixture.job,
        started: new Date().toISOString(),
        configPath: fixture.activeConfig,
        ledger: fixture.activeLedger,
      })
    ),
    writeFile(
      join(fixture.jobDir, "packet", "facts.json"),
      JSON.stringify({
        item: fixture.job.work,
        facts: { subject: "Code review", evidence: [] },
        withheld: [],
      })
    ),
    writeFile(
      join(fixture.jobDir, "packet", "argument.json"),
      JSON.stringify({
        binding: { kind, item, project, revision, arrived },
        argument: "The patch leaves the current queue in place.",
        entries: [],
      })
    ),
  ]);
}

test("the late stage retries an act when its cited decision changes", async () => {
  await withSavedJudge(async (fixture) => {
    const at = fixture.job.work.arrived;
    const launcher = join(fixture.jobDir, "omp");
    const reads = join(fixture.jobDir, "reads.jsonl");
    const decisionReads = join(fixture.jobDir, "decision-reads");
    const path = `/api/v2/asks/${queueDecisionId}`;
    const datedPath = `${path}?as_of=${encodeURIComponent(at)}`;
    const ask = {
      id: queueDecisionId,
      ref: queueDecision.link,
      issue_key: "EXAMPLE-19",
      question: "Which queue applies to this rollout?",
      answer: { user: "owner@example.org", at, text: queueDecision.quote },
    };
    const revisedAsk = {
      ...ask,
      answer: { ...ask.answer, text: "Move this rollout to the replacement queue." },
    };
    const reply = JSON.stringify({
      type: "message_end",
      message: { role: "assistant", content: [{ type: "text", text: JSON.stringify(citedAct) }] },
    });
    await Promise.all([
      prepareLateActWorker(fixture),
      writeFile(
        join(fixture.job.checkout, "dispatch"),
        `#!/bin/sh
[ "$1" = api ] && [ "$2" = --path ] || exit 2
printf '%s\\n' "$3" >> ${shellWord(decisionReads)} || exit 2
case "$3" in
  ${shellWord(datedPath)})
    printf '%s\\n' ${shellWord(`Left out at ${at}: nothing`)} >&2
    printf '%s\\n' ${shellWord(JSON.stringify(ask))} ;;
  ${shellWord(path)})
    grep -qF '"type":"verdict_before"' ${shellWord(fixture.activeLedger)} || exit 2
    printf '%s\\n' ${shellWord(JSON.stringify(revisedAsk))} ;;
  *) exit 2 ;;
esac
`,
        { mode: 0o700 }
      ),
      writeFile(
        launcher,
        `#!/bin/sh
IFS= read -r prompt || exit 1
case "$prompt" in *'"id":"judgement-1"'*) ;; *) exit 2 ;; esac
printf '%s' ${shellWord(citedActReads(at))} > ${shellWord(reads)} || exit 1
printf '%s\\n' ${shellWord(reply)} '{"type":"prompt_result","id":"judgement-1","status":"completed"}'
`,
        { mode: 0o700 }
      ),
    ]);

    const { status, stderr } = await fixture.runWorker(undefined, launcher);
    const rows = await openLedger(fixture.activeLedger).readDays();
    const [, before, retry] = rows;
    expect(
      rows.map((row) => row.type),
      stderr
    ).toEqual(["judging", "verdict_before", "retry"]);
    expect(before).toMatchObject({
      verdict_before: citedAct,
      cited_decisions: [
        { source: queueDecision.link, revision: expect.stringMatching(/^[a-f0-9]{64}$/) },
      ],
    });
    expect(retry).toMatchObject({
      state: "retry",
      reason: "The instructions changed after the first judgement",
      judge_session: fixture.job.session,
      verdict_before: citedAct,
      verdict_before_at: before.verdict_before_at,
      verdict_before_hash: before.verdict_before_hash,
    });
    expect(retry.verdict).toBeUndefined();
    expect(await Bun.file(decisionReads).text()).toBe(`${datedPath}\n${path}\n`);
    expect(status, stderr).toBe(0);
    expect(await Bun.file(join(fixture.jobDir, JUDGE_FAILURE_FILE)).exists()).toBe(false);
  });
});

test("the late stage retries a saved act without a sealed cited decision", async () => {
  await withSavedJudge(async (fixture) => {
    const { revision } = await readJudgeInstructions(
      loadConfig(fixture.activeConfig),
      fixture.job.work.project,
      []
    );
    const before = newEntry({
      ...fixture.claim,
      type: "verdict_before",
      verdict_before: citedAct,
      verdict_before_hash: hashVerdict(citedAct),
      verdict_before_at: fixture.claim.at,
      instructions_revision: revision,
      initial_reads: citedActReads(fixture.job.work.arrived),
    });
    await prepareLateActWorker(
      fixture,
      insertInDay("", before.at.slice(0, 10), before.kind, renderEntry(before))
    );

    const { status, stderr } = await fixture.runWorker();
    const [saved, retry, ...extra] = await openLedger(fixture.activeLedger).readDays();
    expect(extra).toHaveLength(0);
    expect(saved).toEqual(before);
    expect(retry, stderr).toMatchObject({
      type: "retry",
      state: "retry",
      reason: "The saved verdict did not seal its cited decision",
      judge_session: fixture.job.session,
      verdict_before: citedAct,
      verdict_before_at: before.verdict_before_at,
      verdict_before_hash: before.verdict_before_hash,
    });
    expect(retry.verdict).toBeUndefined();
    expect(await Bun.file(join(fixture.jobDir, "omp.stderr")).exists()).toBe(false);
    expect(status, stderr).toBe(0);
    expect(await Bun.file(join(fixture.jobDir, JUDGE_FAILURE_FILE)).exists()).toBe(false);
  });
});

test.each([false, true])(
  "a saved question retries with its original seal when expired or exposed to unsealed facts (expired: %s)",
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
        initial_reads: `${JSON.stringify({ name: "owner_proxy_facts", value })}\n`,
      });
      await writeFile(
        fixture.activeLedger,
        insertInDay("", before.at.slice(0, 10), before.kind, renderEntry(before))
      );
      const work = fixture.job.work;
      await writeFile(
        join(fixture.jobDir, "packet", "facts.json"),
        JSON.stringify({
          item: { ...work, evidence_at: decisionEvidenceCut(work) },
          facts: { subject, evidence: [] },
          withheld: [],
        })
      );
      if (!sealed) {
        await writeFile(
          fixture.jobPath,
          JSON.stringify({ ...fixture.job, started: new Date().toISOString() })
        );
      }
      const result = await fixture.runResume(fixture.activeConfig);
      expect(result.status, result.stderr).toBe(0);
      const rows = await openLedger(fixture.activeLedger).readDays();
      expect(rows.map((row) => row.type)).toEqual(["verdict_before", "retry"]);
      expect(rows.at(-1)).toMatchObject({
        state: "retry",
        verdict_before_hash: before.verdict_before_hash,
        reason: expect.stringContaining(sealed ? "time limit" : "sealed question facts"),
      });
      expect(rows.at(-1)?.verdict).toBeUndefined();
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

const policyScratch = temporaryDirectory("owner-proxy-policy", { root: scratchRoot, real: true });
const policySubject = "Fixture code-owner review";
const policyFirstPrompt = "Judge the fixture review under its kind policy.";
const policyRevisionPrompt = "Revise the fixture review under its kind policy.";
const policyUnreadableReason = "Fixture facts unreadable";

async function policyJudge({
  argument = "",
  cannotRead,
  mode = "shadow",
}: {
  argument?: string;
  cannotRead?: string;
  mode?: "shadow" | "decide";
} = {}) {
  const directory = await mkdtemp(join(policyScratch, "worker-"));
  const fixture = await savedJudge(directory, "code_owner_reviews");
  const job = {
    ...fixture.job,
    work: { ...fixture.job.work, mode },
    started: new Date().toISOString(),
    configPath: fixture.activeConfig,
    ledger: fixture.activeLedger,
  };
  const skill = join(directory, "skill");
  const workerScripts = join(skill, "scripts");
  const policies = join(workerScripts, "judge-policies");
  await mkdir(policies, { recursive: true });
  const { kind, item, project, revision, arrived } = job.work;
  const evidence = [{ link: item, text: "The queue passed review." }];
  const binding = { kind, item, project, revision, arrived };
  const copy = { dereference: true, recursive: true };
  await Promise.all([
    cp(join(scripts, "lib"), join(workerScripts, "lib"), copy),
    cp(join(scripts, "kinds"), join(workerScripts, "kinds"), copy),
    cp(join(scripts, "../references"), join(skill, "references"), copy),
    cp(join(scripts, "../SKILL.md"), join(skill, "SKILL.md"), copy),
    writeFile(fixture.jobPath, JSON.stringify(job)),
    writeFile(fixture.activeLedger, fixture.claimHistory),
    writeFile(
      join(fixture.jobDir, "packet", "facts.json"),
      JSON.stringify({
        item: { ...binding, evidence_at: decisionEvidenceCut(job.work) },
        facts: { subject: policySubject, evidence, cannotRead },
        withheld: [],
      })
    ),
    writeFile(
      join(fixture.jobDir, "packet", "argument.json"),
      JSON.stringify({ binding, argument, entries: [] })
    ),
    ...["dispatch", "gh", "envoy"].map((name) =>
      writeFile(
        join(directory, name),
        `#!/bin/sh\nprintf '%s\\n' 'Unexpected ${name} call in the policy fixture' >&2\nexit 92\n`,
        { flag: "wx", mode: 0o700 }
      )
    ),
  ]);

  function writePolicy(name: string, source: string, outside = false) {
    if (!/^\d{2}-[a-z-]+\.ts$/.test(name)) throw new Error(`Invalid fixture policy name: ${name}`);
    const registration = outside ? "./lib" : "../lib";
    return writeFile(
      join(outside ? workerScripts : policies, name),
      `import { registerJudgeKindPolicy } from "${registration}/judge-kind-policy.ts";\n${source}`,
      { flag: "wx" }
    );
  }

  async function runWorker(launcher?: string): Promise<CommandResult> {
    const child = Bun.spawn(
      [process.execPath, join(workerScripts, "lib", "judge-run.ts"), job.session],
      {
        cwd: directory,
        env: privateJudgeEnvironment(directory, {
          XDG_CONFIG_HOME: directory,
          DISPATCH_URL: "http://127.0.0.1:1",
          OWNER_PROXY_REPLAY_SOCKET: undefined,
          ...(launcher === undefined ? {} : { OWNER_PROXY_OMP: launcher }),
        }),
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [status, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { status, stdout, stderr };
  }

  return { ...fixture, directory, job, runWorker, workerScripts, writePolicy };
}

test("judge --work-json uses the installed kind policy command", async () => {
  const fixture = await policyJudge();
  const command = join(fixture.workerScripts, "owner-proxy.ts");
  const work = { kind: "code_owner_reviews", fixture: "registered command input" };
  const result = { session: fixture.job.session, pid: 42 };
  await Promise.all([
    cp(cli, command),
    fixture.writePolicy(
      "00-command.ts",
      `import { deepStrictEqual, equal } from "node:assert/strict";
registerJudgeKindPolicy("code_owner_reviews", {
  async judgeCommand(work, config) {
    deepStrictEqual(work, ${JSON.stringify(work)});
    equal(config.path, ${JSON.stringify(fixture.activeConfig)});
    return ${JSON.stringify(result)};
  },
});`
    ),
  ]);
  const child = Bun.spawn(
    [process.execPath, command, "judge", "--config", fixture.activeConfig, "--work-json", "-"],
    {
      cwd: fixture.directory,
      env: privateJudgeEnvironment(fixture.directory),
      stdin: new Blob([JSON.stringify(work)]),
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [status, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect(status, stderr).toBe(0);
  expect(JSON.parse(stdout)).toEqual(result);
  expect(await readFile(fixture.activeLedger, "utf8")).toBe(fixture.claimHistory);
});

const jsonLines = (rows: readonly unknown[]) =>
  rows.map((row) => `${JSON.stringify(row)}\n`).join("");

async function policyLog(path: string) {
  return (await readFile(path, "utf8"))
    .trimEnd()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
}

function policyDecisionRead(asOf: string, session: string) {
  return { name: "dispatch_decision_support", value: { records: [], as_of: asOf, session } };
}

async function policyModel(
  jobDir: string,
  message: string,
  output: object,
  reads: readonly object[]
) {
  const launcher = join(jobDir, "fixture-omp");
  const requests = join(jobDir, "policy-requests.jsonl");
  const request = { type: "prompt", id: "judgement-1", message };
  const response = jsonLines([
    {
      type: "message_end",
      message: { role: "assistant", content: [{ type: "text", text: JSON.stringify(output) }] },
    },
    { type: "prompt_result", id: request.id, status: "completed" },
  ]);
  await writeFile(
    launcher,
    `#!/bin/sh
IFS= read -r request || exit 91
printf '%s\\n' "$request" >> ${shellWord(requests)} || exit 91
[ "$request" = ${shellWord(JSON.stringify(request))} ] || exit 91
printf '%s' ${shellWord(jsonLines(reads))} >> ${shellWord(join(jobDir, "reads.jsonl"))} || exit 91
printf '%s' ${shellWord(response)} || exit 91
if IFS= read -r request; then
  printf '%s\\n' "$request" >> ${shellWord(requests)}
  exit 91
fi
`,
    { mode: 0o700 }
  );
  return { launcher, requests, request };
}

function policySavedVerdict(claim: ProxyEntry, verdict: object, initialReads?: string) {
  return newEntry({
    ...claim,
    type: "verdict_before",
    verdict_before: verdict,
    verdict_before_hash: hashVerdict(verdict),
    verdict_before_at: claim.at,
    initial_reads: initialReads,
  });
}

function policyLedgerText(rows: readonly ProxyEntry[]) {
  return rows.reduce(
    (text, row) => insertInDay(text, row.at.slice(0, 10), entrySection(row), renderEntry(row)),
    ""
  );
}

test("policy worker discovers first hooks and skips a blank argument", async () => {
  const argument = " \t  ";
  const fixture = await policyJudge({ argument });
  const { job, jobDir } = fixture;
  const registrationLog = join(fixture.directory, "registrations");
  const qualification = { criterion: "fixture-qualified", passes: true };
  const output = { decision: "fixture-approve" };
  const alwaysAsk = ["Fixture owner-only decision"];
  const config = JSON.parse(await readFile(fixture.activeConfig, "utf8"));
  await writeFile(fixture.activeConfig, JSON.stringify({ ...config, always_ask: alwaysAsk }));
  const verdict = {
    verdict: "act",
    action: "approve",
    act_text: "Keep the reviewed queue.",
    reason: "The fixture policy approved the queue.",
    evidence: [{ link: job.work.item, quote: "The queue passed review." }],
  };
  await fixture.writePolicy(
    "10-qualify.ts",
    `import { deepStrictEqual, equal } from "node:assert/strict";
import { appendFileSync } from "node:fs";
registerJudgeKindPolicy("code_owner_reviews", {
  async qualify(config, records, work) {
    equal(config.path, ${JSON.stringify(fixture.activeConfig)});
    equal(config.owner.email, "owner@example.org");
    deepStrictEqual(work, ${JSON.stringify(job.work)});
    deepStrictEqual(records.map(({ id }) => id), [${JSON.stringify(fixture.claim.id)}]);
    return ${JSON.stringify(qualification)};
  },
});
appendFileSync(${JSON.stringify(registrationLog)}, "qualify\\n");`
  );
  await fixture.writePolicy(
    "00-first.ts",
    `import { deepStrictEqual, equal } from "node:assert/strict";
import { appendFileSync } from "node:fs";
registerJudgeKindPolicy("code_owner_reviews", {
  firstPrompt({ job, config, facts }) {
    equal(job.session, ${JSON.stringify(job.session)});
    equal(config.model, "fixture/model");
    equal(facts.subject, ${JSON.stringify(policySubject)});
    return ${JSON.stringify(policyFirstPrompt)};
  },
  decodeFirst(output, { job, config, facts }) {
    deepStrictEqual(output, ${JSON.stringify(output)});
    equal(job.work.revision, ${JSON.stringify(job.work.revision)});
    deepStrictEqual(config.always_ask, ${JSON.stringify(alwaysAsk)});
    equal(facts.evidence[0]?.text, "The queue passed review.");
    return ${JSON.stringify(verdict)};
  },
  skipEmptyLateArgument: true,
});
appendFileSync(${JSON.stringify(registrationLog)}, "first\\n");`
  );
  await fixture.writePolicy(
    "00-outside.ts",
    `registerJudgeKindPolicy("code_owner_reviews", {
  firstPrompt: () => "This prompt is outside the discovery directory.",
});`,
    true
  );
  const firstReads = [
    { name: "owner_proxy_facts" },
    { name: "owner_proxy_instructions" },
    policyDecisionRead(job.started, "fixture-first"),
    { name: "owner_proxy_thread" },
  ];
  const { launcher, request, requests } = await policyModel(
    jobDir,
    policyFirstPrompt,
    output,
    firstReads
  );
  const { status, stderr } = await fixture.runWorker(launcher);
  expect(status, stderr).toBe(0);
  expect(await readFile(registrationLog, "utf8")).toBe("first\nqualify\n");
  expect(await policyLog(requests)).toEqual([request]);
  expect(await policyLog(join(jobDir, "reads.jsonl"))).toEqual([
    ...firstReads,
    expect.objectContaining({
      name: "owner_proxy_argument",
      value: expect.objectContaining({ argument }),
    }),
  ]);
  expect(await Bun.file(join(jobDir, "decision-request.json")).json()).toMatchObject({
    item: { item: job.work.item, revision: job.work.revision },
    qualification,
  });
  const rows = await openLedger(fixture.activeLedger).readDays();
  expect(rows.map(({ type }) => type)).toEqual(["judging", "verdict_before", "verdict"]);
  expect(rows[1]).toMatchObject({
    verdict_before: verdict,
    verdict_before_hash: hashVerdict(verdict),
  });
  expect(rows[2]).toMatchObject({
    ...verdict,
    verdict_before_hash: rows[1]?.verdict_before_hash,
    act_text:
      "Keep the reviewed queue.\n\nWritten by the owner's proxy, an agent that acts for the owner.",
  });
});

test("policy worker decodes a saved verdict revision", async () => {
  const argument = " The replacement queue is blocked.\nKeep the old queue. ";
  const fixture = await policyJudge({ argument });
  const { job, jobDir } = fixture;
  const verdict = {
    verdict: "act",
    action: "approve",
    act_text: "Switch queues.",
    evidence: [{ link: job.work.item, quote: "The queue passed review." }],
  };
  const before = policySavedVerdict(
    fixture.claim,
    verdict,
    jsonLines([policyDecisionRead(job.started, "saved-first-decision")])
  );
  const result = {
    verdict: "cannot_judge",
    cannot_judge_reason: "The kind policy could not confirm the replacement queue.",
    evidence: [],
  };
  const output = { revised: "fixture-cannot-confirm" };
  await Promise.all([
    writeFile(fixture.activeLedger, policyLedgerText([before])),
    fixture.writePolicy(
      "00-revision.ts",
      `import { deepStrictEqual, equal } from "node:assert/strict";
function checkContext(context) {
  deepStrictEqual(context.before, ${JSON.stringify(verdict)});
  equal(context.argument, ${JSON.stringify(argument)});
  equal(context.link, ${JSON.stringify(job.work.item)});
  equal(context.replaying, true);
  equal(context.firstPrompt, ${JSON.stringify(policyFirstPrompt)});
  equal(context.optionLabels, undefined);
  equal(context.multiple, false);
}
registerJudgeKindPolicy("code_owner_reviews", {
  firstPrompt: () => ${JSON.stringify(policyFirstPrompt)},
  revisionPrompt(context) {
    checkContext(context);
    return ${JSON.stringify(policyRevisionPrompt)};
  },
  decodeRevision(output, context) {
    deepStrictEqual(output, ${JSON.stringify(output)});
    checkContext(context);
    return ${JSON.stringify(result)};
  },
});`
    ),
  ]);
  const fresh = policyDecisionRead(job.started, "fresh-revision-decision");
  const { launcher, request, requests } = await policyModel(jobDir, policyRevisionPrompt, output, [
    fresh,
  ]);
  const { status, stderr } = await fixture.runWorker(launcher);
  expect(status, stderr).toBe(0);
  expect(await policyLog(requests)).toEqual([request]);
  expect(await policyLog(join(jobDir, "reads.jsonl"))).toEqual([
    expect.objectContaining({
      name: "owner_proxy_argument",
      value: expect.objectContaining({ argument }),
    }),
    fresh,
  ]);
  const [saved, final, ...extra] = await openLedger(fixture.activeLedger).readDays();
  expect(extra).toHaveLength(0);
  expect(saved).toEqual(before);
  expect(final).toMatchObject({
    type: "verdict",
    ...result,
    verdict_before: verdict,
    verdict_before_hash: before.verdict_before_hash,
  });
});

test("policy worker handles unreadable facts without a model", async () => {
  const fixture = await policyJudge({ cannotRead: policyUnreadableReason });
  const result = {
    verdict: "cannot_judge",
    cannot_judge_reason: "The kind policy could not establish the required facts.",
    evidence: [],
  };
  await fixture.writePolicy(
    "00-unreadable.ts",
    `import { deepStrictEqual, equal } from "node:assert/strict";
registerJudgeKindPolicy("code_owner_reviews", {
  unreadableFirstVerdict(fallback, { job, facts }) {
    deepStrictEqual(fallback, {
      verdict: "cannot_judge",
      cannot_judge_reason: ${JSON.stringify(policyUnreadableReason)},
      evidence: [],
    });
    equal(job.session, ${JSON.stringify(fixture.job.session)});
    equal(facts.cannotRead, ${JSON.stringify(policyUnreadableReason)});
    return ${JSON.stringify(result)};
  },
});`
  );
  const { status, stderr } = await fixture.runWorker();
  expect(status, stderr).toBe(0);
  const rows = await openLedger(fixture.activeLedger).readDays();
  expect(rows.map(({ type }) => type)).toEqual(["judging", "verdict_before", "verdict"]);
  expect(rows[1]?.verdict_before).toEqual(result);
  expect(rows[2]).toMatchObject(result);
  expect(await Bun.file(join(fixture.jobDir, "omp.stderr")).exists()).toBe(false);
});

test("policy worker revalidates a stale final append", async () => {
  const fixture = await policyJudge({ mode: "decide" });
  const { activeConfig, activeLedger, claim, directory, job, jobDir } = fixture;
  const { kind, project } = job.work;
  const replacementConfig = join(directory, "replacement-config.json");
  const replacementLedger = join(directory, "replacement-ledger.md");
  const attemptsPath = join(directory, "append-attempts.jsonl");
  const decisionRequest = join(jobDir, "decision-request.json");
  const reason = "The fixture policy lost deciding authority.";
  const credential = "POLICY_FIXTURE_GITHUB";
  const grants = { [credential]: "fixture-grant" };
  const expiries = { [credential]: null };
  const config = {
    ...JSON.parse(await readFile(activeConfig, "utf8")),
    kinds: {
      approvals: "off",
      questions: "off",
      code_owner_reviews: "decide",
      deployments: "off",
    },
    github: { orgs: ["example"] },
    credentials: { github: credential },
  };
  const initialText = JSON.stringify({ ...config, shadow_minimum_answers: { [kind]: 10 } });
  const replacementText = JSON.stringify({ ...config, shadow_minimum_answers: { [kind]: 20 } });
  await Promise.all([
    writeFile(activeConfig, initialText),
    writeFile(replacementConfig, replacementText),
    writeFile(decisionRequest, JSON.stringify({ stale: true })),
  ]);
  const stamp = new Date(job.started);
  await Promise.all([utimes(activeConfig, stamp, stamp), utimes(replacementConfig, stamp, stamp)]);
  const initialConfig = loadConfig(activeConfig);
  const nextConfig = loadConfig(replacementConfig);
  expect(nextConfig.changed_at).toBe(initialConfig.changed_at);
  const lifecycle = { kind: "proxy", actor: "policy-fixture", session: "policy-fixture" };
  const start = newEntry({ ...lifecycle, type: "start", at: claim.at });
  const round = newEntry({
    type: "round",
    kind,
    at: claim.at,
    state: "met",
    measurement: "shadow",
    report: "policy-fixture-round",
    owner_answers: 30,
    actor: lifecycle.actor,
    session: lifecycle.session,
  });
  const report = newEntry({
    ...lifecycle,
    kind,
    type: "shadow_report",
    round_id: round.id,
    report: round.report,
    opened_at: round.at,
    answered_at: round.at,
    at: round.at,
  });
  const grant = newEntry({
    ...lifecycle,
    type: "grant_status",
    at: initialConfig.changed_at,
    start_id: start.id,
    config_at: initialConfig.changed_at,
    github_project_repositories: { [project]: "example/repo" },
    read_grants: grants,
    read_grant_expiries: expiries,
    write_grants: grants,
    write_grant_expiries: expiries,
  });
  const { revision: instructionsRevision } = await readJudgeInstructions(initialConfig, project, [
    start,
    round,
    report,
    grant,
  ]);
  const before = policySavedVerdict(
    { ...claim, mode: "decide", instructions_revision: instructionsRevision },
    {
      verdict: "cannot_judge",
      cannot_judge_reason: "Previously sealed fixture verdict.",
      evidence: [],
    }
  );
  const initialRows = [start, round, report, grant, before];
  const nextRows = [start, { ...round, owner_answers: 15 }, report, grant, before];
  expect(effectiveMode(initialConfig, initialRows, kind, project)).toBe("decide");
  expect(effectiveMode(nextConfig, initialRows, kind, project)).toBe("decide");
  expect(effectiveMode(initialConfig, nextRows, kind, project)).toBe("decide");
  expect(effectiveMode(nextConfig, nextRows, kind, project)).toBe("shadow");
  await Promise.all([
    writeFile(activeLedger, policyLedgerText(initialRows)),
    writeFile(replacementLedger, policyLedgerText(nextRows)),
    fixture.writePolicy(
      "00-append.ts",
      `import { equal } from "node:assert/strict";
import { appendFileSync, renameSync } from "node:fs";
let firstAttempt = true;
registerJudgeKindPolicy("code_owner_reviews", {
  refreshReplayGuidance({ job, config, saved }) {
    equal(job.work.mode, "decide");
    equal(config.shadow_minimum_answers[job.work.kind], 10);
    equal(saved.id, ${JSON.stringify(before.id)});
    equal(saved.instructions_revision, ${JSON.stringify(instructionsRevision)});
    return true;
  },
  async validateFinalAppend({ job, entry, seal, config, records, canDecide }) {
    equal(seal.instructions_revision, ${JSON.stringify(instructionsRevision)});
    const allowed = await canDecide();
    appendFileSync(${JSON.stringify(attemptsPath)}, JSON.stringify({
      candidate: entry.id,
      session: job.session,
      saved: records.find((row) => row.type === "verdict_before")?.id,
      minimum: config.shadow_minimum_answers[job.work.kind],
      answers: records.find((row) => row.type === "round")?.owner_answers,
      allowed,
    }) + "\\n");
    if (firstAttempt) {
      firstAttempt = false;
      renameSync(${JSON.stringify(replacementConfig)}, ${JSON.stringify(activeConfig)});
      renameSync(${JSON.stringify(replacementLedger)}, ${JSON.stringify(activeLedger)});
    } else if (!allowed) {
      return { cancel: true, reason: ${JSON.stringify(reason)} };
    }
  },
});`
    ),
  ]);
  const { status, stderr } = await fixture.runWorker();
  expect(status, stderr).toBe(0);
  expect(await Bun.file(decisionRequest).json()).toMatchObject({
    item: { item: job.work.item, revision: job.work.revision },
    owner: "owner@example.org",
  });
  const attempts = await policyLog(attemptsPath);
  expect(attempts).toEqual([
    {
      candidate: expect.any(String),
      session: job.session,
      saved: before.id,
      minimum: 10,
      answers: 30,
      allowed: true,
    },
    {
      candidate: attempts[0]?.candidate,
      session: job.session,
      saved: before.id,
      minimum: 20,
      answers: 15,
      allowed: false,
    },
  ]);
  const rows = await openLedger(activeLedger).readDays();
  expect(rows.find(({ id }) => id === round.id)?.owner_answers).toBe(15);
  expect(rows.filter(({ judge_session }) => judge_session === job.session)).toEqual([
    before,
    expect.objectContaining({ type: "cancelled", state: "final", reason }),
  ]);
  expect(rows.some(({ type }) => type === "verdict")).toBe(false);
  expect(await Bun.file(join(jobDir, "omp.stderr")).exists()).toBe(false);
});

test("policy worker rejects duplicate hooks before reading the ledger", async () => {
  const fixture = await policyJudge();
  const directoryLedger = join(fixture.directory, "ledger-directory");
  await Promise.all([
    mkdir(directoryLedger),
    writeConfig(fixture.activeConfig, directoryLedger),
    writeFile(fixture.jobPath, JSON.stringify({ ...fixture.job, ledger: directoryLedger })),
    fixture.writePolicy(
      "00-policy.ts",
      `registerJudgeKindPolicy("code_owner_reviews", { firstPrompt: () => "Fixture prompt." });`
    ),
  ]);
  const control = await fixture.runWorker();
  expect(control.status, control.stderr).toBe(1);
  expect(control.stderr).toContain("EISDIR");

  await fixture.writePolicy(
    "10-duplicate.ts",
    `registerJudgeKindPolicy("code_owner_reviews", { firstPrompt: () => "Other fixture prompt." });`
  );
  const collision = await fixture.runWorker();
  expect(collision.status, collision.stderr).toBe(1);
  expect(collision.stderr).toContain("code_owner_reviews");
  expect(collision.stderr).toContain("firstPrompt");
  expect(collision.stderr).not.toContain("EISDIR");
});

test("policy worker preserves the saved verdict context when a late read fails", async () => {
  const fixture = await policyJudge();
  const { job, jobDir, activeConfig, activeLedger, claim } = fixture;
  const evidence = [{ link: job.work.item, quote: "The queue passed review." }];
  const firstVerdict = {
    verdict: "act",
    action: "approve",
    act_text: "Keep the reviewed queue.",
    evidence,
  };
  const config = loadConfig(activeConfig);
  const { revision } = await readJudgeInstructions(config, job.work.project, [claim]);
  const before = policySavedVerdict(
    { ...claim, instructions_revision: revision },
    firstVerdict,
    jsonLines([policyDecisionRead(job.started, "saved-first-decision")])
  );
  const fallback = {
    verdict: "cannot_judge",
    cannot_judge_reason: "The late argument packet could not be read",
    evidence: [],
  };
  const result = {
    ...fallback,
    cannot_judge_reason: "The fixture policy could not read the queue replacement argument.",
  };
  await Promise.all([
    writeFile(activeLedger, policyLedgerText([before])),
    writeFile(join(jobDir, "packet", "argument.json"), "unreadable late argument"),
    fixture.writePolicy(
      "00-unreadable-late.ts",
      `import { deepStrictEqual, equal } from "node:assert/strict";
registerJudgeKindPolicy("code_owner_reviews", {
  unreadableLateVerdict(fallback, before, { job, config, facts }) {
    deepStrictEqual(fallback, ${JSON.stringify(fallback)});
    deepStrictEqual(before, ${JSON.stringify(firstVerdict)});
    equal(job.session, ${JSON.stringify(job.session)});
    equal(config.path, ${JSON.stringify(activeConfig)});
    deepStrictEqual(facts, {
      subject: ${JSON.stringify(policySubject)},
      evidence: [{ link: job.work.item, text: "The queue passed review." }],
    });
    return ${JSON.stringify(result)};
  },
});`
    ),
  ]);
  const { status, stderr } = await fixture.runWorker();
  expect(status, stderr).toBe(0);
  const [saved, final, ...extra] = await openLedger(activeLedger).readDays();
  expect(extra).toHaveLength(0);
  expect(saved).toEqual(before);
  expect(final).toMatchObject({
    type: "verdict",
    ...result,
    instructions_revision: revision,
    verdict_before: firstVerdict,
    verdict_before_hash: before.verdict_before_hash,
  });
  expect(await Bun.file(join(jobDir, "omp.stderr")).exists()).toBe(false);
});

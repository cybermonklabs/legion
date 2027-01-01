import { expect, spyOn, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { readlinkSync } from "node:fs";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { homedir, tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import {
  createLedger,
  type DispatchLedgerDeps,
  openLedger,
} from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fileBackend } from "../../../skills/owner-proxy/scripts/lib/ledger-file.ts";
import { stopLifecycle } from "../../../skills/owner-proxy/scripts/lib/lifecycle-state.ts";
import { appendVerdict } from "../../../skills/owner-proxy/scripts/lib/record.ts";
import { requestBinding } from "../../../skills/owner-proxy/scripts/lib/request-binding.ts";
import { DispatchDocuments, slugOf } from "./fixtures/dispatch-documents.ts";

const runner = new URL("../../../skills/owner-proxy/scripts/lib/judge-run.ts", import.meta.url);
const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url);

async function finishReview(
  otherMode: "decide" | "shadow" | "off",
  options: { remapOnRetry?: boolean; directRecord?: boolean; staleInstructions?: boolean } = {}
) {
  const { remapOnRetry, directRecord, staleInstructions } = options;
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-judge-scope-"));
  try {
    const session = randomUUID();
    const directory = join(dir, "legion", "owner-proxy", "judges", session);
    const packetDir = join(directory, "packet");
    const ledgerPath = join(dir, "ledger.md");
    const configPath = join(dir, "config.json");
    const principlesPath = join(dir, "principles.md");
    const item = "https://github.com/example/service/pull/5";
    const kind = "code_owner_reviews";
    const at = new Date().toISOString();
    const work = {
      kind,
      item,
      project: "FIRST",
      revision: "a".repeat(40),
      mode: "decide",
      arrived: at,
      free_at: null,
      entry_id: null,
    };
    await mkdir(packetDir, { recursive: true });
    await Bun.write(principlesPath, "Use the original principles.");
    await Bun.write(
      configPath,
      JSON.stringify({
        ledger: ledgerPath,
        report_to: "file:./notices.jsonl",
        model: "fixture",
        owner: { email: "reviewer@example.test", github: "reviewer" },
        credentials: { github: "FIXTURE_GITHUB_GRANT" },
        github: { orgs: ["example"] },
        kinds: { approvals: "off", questions: "off", deployments: "off", [kind]: "decide" },
        projects: {
          FIRST: { kinds: { [kind]: "decide" }, principles: { path: principlesPath } },
          SECOND: { kinds: { [kind]: otherMode } },
          DISABLED: { kinds: { [kind]: "off" } },
        },
      })
    );
    const config = loadConfig(configPath);
    const reportAt = new Date(Date.parse(config.changed_at) - 1000).toISOString();
    const ledger = openLedger(ledgerPath);
    const common = { kind, at, session, actor: session };
    const start = await ledger.append(newEntry({ ...common, kind: "proxy", type: "start" }));
    await ledger.append(
      newEntry({
        ...common,
        kind: "proxy",
        type: "grant_status",
        start_id: start.id,
        config_at: config.changed_at,
        read_grants: { FIXTURE_GITHUB_GRANT: "GitHub fixture read grant" },
        read_grant_expiries: { FIXTURE_GITHUB_GRANT: null },
        write_grants: { FIXTURE_GITHUB_GRANT: "GitHub fixture write grant" },
        write_grant_expiries: { FIXTURE_GITHUB_GRANT: null },
        write_holds: {},
      })
    );
    for (const project of ["FIRST", "SECOND"]) {
      const report = `dispatch://EXAMPLE/artifact/${project.toLowerCase()}-report`;
      const round = await ledger.append(
        newEntry({
          ...common,
          project,
          at: reportAt,
          type: "round",
          measurement: "shadow",
          state: "met",
          report,
          owner_answers: config.shadow_minimum_answers[kind],
        })
      );
      await ledger.append(
        newEntry({
          ...common,
          project,
          at: reportAt,
          type: "shadow_report",
          round_id: round.id,
          report,
          answered_at: reportAt,
        })
      );
    }
    if (otherMode === "decide") {
      const oldSession = randomUUID();
      const old = {
        ...work,
        ...common,
        at: new Date(Date.parse(at) - 3000).toISOString(),
        session: oldSession,
        judge_session: oldSession,
      };
      const verdict = {
        verdict: "hold",
        hold_reason: "credential",
        evidence: [{ link: item, quote: "Different instructions" }],
      };
      await ledger.append(
        newEntry({
          ...old,
          type: "verdict_before",
          state: "judging",
          verdict_before: verdict,
          verdict_before_at: old.at,
          verdict_before_hash: createHash("sha256").update(JSON.stringify(verdict)).digest("hex"),
        })
      );
      await ledger.append(
        newEntry({
          ...work,
          ...common,
          at: new Date(Date.parse(at) - 2000).toISOString(),
          project: "SECOND",
          type: "found",
          state: "waiting",
        })
      );
      await ledger.append(
        newEntry({
          ...work,
          ...common,
          at: new Date(Date.parse(at) - 1000).toISOString(),
          type: "found",
          state: "waiting",
        })
      );
    }
    const { revision: instructions_revision } = await readJudgeInstructions(
      config,
      work.project,
      await ledger.readDays()
    );
    const first = staleInstructions
      ? { verdict: "act", action: "approve", act_text: "Approve.", evidence: [] }
      : { verdict: "hold", hold_reason: "credential", evidence: [] };
    const hash = createHash("sha256").update(JSON.stringify(first)).digest("hex");
    await ledger.append(
      newEntry({
        ...work,
        ...common,
        type: "verdict_before",
        state: "judging",
        judge_session: session,
        started: at,
        verdict_before: first,
        verdict_before_at: at,
        verdict_before_hash: hash,
        instructions_revision,
        initial_reads: JSON.stringify({ name: "owner_proxy_facts", value: { evidence: [] } }),
      })
    );
    if (staleInstructions) await Bun.write(principlesPath, "Use the revised principles.");
    await Bun.write(
      join(directory, "job.json"),
      JSON.stringify({
        work: { ...work, packetDir },
        session,
        configPath,
        ledger: ledgerPath,
        checkout: process.cwd(),
        started: at,
        standalone: false,
      })
    );
    await Bun.write(
      join(packetDir, "facts.json"),
      JSON.stringify({ item: work, facts: { evidence: [] }, withheld: [] })
    );
    await Bun.write(
      join(packetDir, "argument.json"),
      JSON.stringify({
        binding: requestBinding(work),
        argument: staleInstructions ? "A late fact." : "",
        entries: [],
      })
    );
    const model = join(dir, "model");
    await writeFile(model, "#!/bin/sh\nif IFS= read -r prompt; then exit 23; fi\n", {
      mode: 0o700,
    });
    const mappings = [
      { key: "FIRST", default_repo: "example/service" },
      { key: "SECOND", default_repo: "example/service" },
    ];
    const marker = join(dir, "project-reads");
    const ledgerModule = new URL(
      "../../../skills/owner-proxy/scripts/lib/ledger.ts",
      import.meta.url
    );
    const concurrent = newEntry({ ...common, kind: "proxy", type: "wake" });
    const dispatch = remapOnRetry
      ? `#!/usr/bin/env bun
import { openLedger } from ${JSON.stringify(ledgerModule.href)};
if (process.argv.slice(2).join(" ") !== "api --path /api/v1/projects") process.exit(19);
const marker = ${JSON.stringify(marker)};
const mappings = ${JSON.stringify(mappings)};
if (await Bun.file(marker).exists()) {
  mappings.push({key:"DISABLED",default_repo:"example/service"});
  await Bun.write(marker, "2");
} else {
  await openLedger(${JSON.stringify(ledgerPath)}).append(${JSON.stringify(concurrent)});
  await Bun.write(marker, "1");
}
console.log(JSON.stringify(mappings));
`
      : `#!/bin/sh
[ "$*" = "api --path /api/v1/projects" ] || exit 19
printf '%s\\n' '${JSON.stringify(mappings)}'
`;
    await writeFile(join(dir, "dispatch"), dispatch, { mode: 0o700 });
    const command = directRecord
      ? [cli.pathname, "record", "--config", configPath, "--entry-json", "-"]
      : [runner.pathname, session];
    const final = newEntry({
      ...work,
      ...common,
      ...first,
      type: "verdict",
      state: "final",
      judge_session: session,
      verdict_before: first,
      verdict_before_at: at,
      verdict_before_hash: hash,
      instructions_revision,
    });
    const { exitCode, stderr, stdout } = Bun.spawnSync([process.execPath, ...command], {
      env: {
        ...process.env,
        PATH: `${dir}:${process.env.PATH}`,
        XDG_STATE_HOME: dir,
        OWNER_PROXY_OMP: model,
      },
      stdin: directRecord ? new Blob([JSON.stringify(final)]) : "ignore",
      stderr: "pipe",
      stdout: "pipe",
    });
    if (directRecord && (otherMode !== "decide" || staleInstructions)) {
      expect(exitCode, stdout.toString()).toBe(1);
      expect(stdout.toString()).toContain(
        staleInstructions ? "GitHub instructions changed" : "GitHub authority changed"
      );
    } else {
      expect(exitCode, stderr.toString()).toBe(0);
    }
    if (remapOnRetry) expect(await Bun.file(marker).text()).toBe("2");
    return (await ledger.readDays()).filter((entry) => entry.judge_session === session);
  } finally {
    await rm(dir, { recursive: true });
  }
}

test("a saved GitHub judgement stops when another project now controls the repository", async () => {
  const rows = await finishReview("shadow");
  expect(rows.map((row) => row.type)).toEqual(["verdict_before", "cancelled"]);
});

test("a saved GitHub judgement stops when another mapped project is off", async () => {
  const rows = await finishReview("off");
  expect(rows.map((row) => row.type)).toEqual(["verdict_before", "cancelled"]);
});

test("a saved GitHub judgement resumes its own first verdict after rebinding back to the same project", async () => {
  const rows = await finishReview("decide");
  expect(rows.map((row) => row.type)).toEqual(["verdict_before", "verdict"]);
  expect(rows[1]).toMatchObject({ mode: "decide", verdict: "hold" });
  expect(rows[1]?.verdict_before_hash).toBe(rows[0]?.verdict_before_hash);
});

test("a saved GitHub judgement with changed instructions retries without emitting a verdict", async () => {
  const rows = await finishReview("decide", { staleInstructions: true });
  expect(rows.map((row) => row.type)).toEqual(["verdict_before", "retry"]);
  expect(rows[1]).toMatchObject({
    reason: "The instructions changed after the first judgement",
    verdict_before_hash: rows[0]?.verdict_before_hash,
  });
});

test("a GitHub verdict retry reads the changed repository mappings", async () => {
  const rows = await finishReview("decide", { remapOnRetry: true });
  expect(rows.map((row) => row.type)).toEqual(["verdict_before", "cancelled"]);
});

test("record rejects a stale GitHub final verdict and accepts the current binding", async () => {
  const stale = await finishReview("shadow", { directRecord: true });
  expect(stale.map((row) => row.type)).toEqual(["verdict_before"]);
  const current = await finishReview("decide", { directRecord: true });
  expect(current.map((row) => row.type)).toEqual(["verdict_before", "verdict"]);
});

test("record refuses a deciding GitHub verdict after its principles change", async () => {
  const rows = await finishReview("decide", { directRecord: true, staleInstructions: true });
  expect(rows.map((row) => row.type)).toEqual(["verdict_before"]);
});

test("a sibling hold on the next day blocks a stale GitHub verdict retry", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-verdict-retry-"));
  try {
    const path = join(dir, "ledger.md");
    const writer = openLedger(path);
    const previousDay = "2026-01-04T23:59:00.000Z";
    const nextDay = "2026-01-05T00:01:00.000Z";
    const subject = {
      kind: "code_owner_reviews",
      item: "https://github.com/example/service/pull/5",
      revision: "a".repeat(40),
      project: "FIRST",
      mode: "decide",
      arrived: previousDay,
      actor: "fixture-judge",
      session: "fixture-judge",
      judge_session: "fixture-judge",
    };
    const first = { verdict: "act", action: "approve", act_text: "Approve.", evidence: [] };
    const persisted = {
      verdict_before: first,
      verdict_before_at: previousDay,
      verdict_before_hash: createHash("sha256").update(JSON.stringify(first)).digest("hex"),
      instructions_revision: "f".repeat(64),
    };
    await writer.append(
      newEntry({ ...subject, ...persisted, at: previousDay, type: "verdict_before" })
    );
    const hold = newEntry({
      at: nextDay,
      kind: subject.kind,
      project: "SECOND",
      actor: "fixture-owner",
      session: "fixture-owner",
      type: "mode_hold",
    });
    const backend = fileBackend(path);
    const insert = backend.insert;
    let attempts = 0;
    backend.insert = async (...args) => {
      if (++attempts === 1) await writer.append(hold);
      return insert(...args);
    };
    const ledger = createLedger(backend);
    const records = await ledger.readDays();
    const verdict = newEntry({
      ...subject,
      ...persisted,
      ...first,
      type: "verdict",
      at: nextDay,
      state: "final",
    });
    await expect(
      appendVerdict(ledger, verdict, records, (snapshot) => {
        if (snapshot.some(({ type, project }) => type === "mode_hold" && project === "SECOND")) {
          throw new Error("GitHub authority changed");
        }
      })
    ).rejects.toThrow("GitHub authority changed");
    expect(attempts).toBe(1);
    expect((await ledger.readDays()).map(({ type }) => type)).toEqual([
      "verdict_before",
      "mode_hold",
    ]);
  } finally {
    await rm(dir, { recursive: true });
  }
});

test.each(["mode_hold", "principle_line", "principle_retired"])(
  "a Dispatch verdict in an older day waits for the newer day’s %s write",
  async (type) => {
    const project = `GITHUBRACE${randomUUID().slice(0, 8).toUpperCase()}`;
    const older = "2026-01-04";
    const newer = "2026-01-05";
    const documents = new DispatchDocuments();
    const newerName = `owner-proxy-record-${newer}.md`;
    const names = [`owner-proxy-record-${older}.md`, newerName];
    for (const day of [older, newer]) {
      documents.put(project, `owner-proxy-record-${day}.md`, `# Owner proxy record ${day}\n`);
    }
    const reached = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const deps: DispatchLedgerDeps = {
      get: async (path) =>
        path === `/api/v1/projects/${project}/artifacts?unlinked=true`
          ? { status: 200, body: names.map((name) => ({ kind: "doc", name })) }
          : (documents.answer(path) ?? { status: 404, body: {} }),
      create: documents.artifact,
      async insert(edit) {
        if (edit.slug === slugOf(newerName)) {
          reached.resolve();
          await release.promise;
        }
        return documents.docEdit({ ...edit, project: edit.key });
      },
    };
    const ledger = openLedger(`dispatch://${project}`, { dispatch: deps });
    const sibling = openLedger(`dispatch://${project}`, { dispatch: deps });
    const authorship = { session: "fixture", actor: "fixture", kind: "code_owner_reviews" };
    const judgement = newEntry({
      ...authorship,
      type: "judging",
      project: "FIRST",
      item: "https://github.com/example/service/pull/5",
      revision: "a".repeat(40),
      mode: "decide",
      arrived: `${older}T23:59:00.000Z`,
      at: `${newer}T00:01:00.000Z`,
    });
    const priorLine = newEntry({
      ...authorship,
      kind: "proxy",
      type: "principle_line",
      line: "Read the complete change.",
      at: `${older}T23:57:00.000Z`,
    });
    if (type === "principle_retired") await sibling.append(priorLine);
    const authority = newEntry({
      ...authorship,
      type,
      at: `${newer}T00:00:50.000Z`,
      ...(type === "mode_hold"
        ? { project: "SECOND" }
        : type === "principle_line"
          ? { kind: "proxy", line: "Read the complete change." }
          : { kind: "proxy", principle_id: priorLine.id, reason: "owner_rejected" }),
    });
    const holding = sibling.append(authority);
    await reached.promise;
    const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
    const locks = join(state, "owner-proxy", "ledger-locks");
    await mkdir(locks, { recursive: true });
    const lockProbe = Bun.spawnSync([
      "flock",
      "--nonblock",
      join(locks, `${project}.lock`),
      "true",
    ]);
    const deciding = ledger.append(judgement, {
      validateSnapshot(rows) {
        if (rows.some(({ id }) => id === authority.id)) throw new Error("GitHub authority changed");
      },
    });
    const settled = Promise.allSettled([holding, deciding]);
    try {
      if (lockProbe.exitCode === 0) await Promise.allSettled([deciding]);
    } finally {
      release.resolve();
    }
    expect(await settled).toMatchObject([
      { status: "fulfilled", value: authority },
      {
        status: "rejected",
        reason: expect.objectContaining({ message: "GitHub authority changed" }),
      },
    ]);
    expect(lockProbe.exitCode, lockProbe.stderr.toString()).toBe(1);
    expect(await ledger.readDays(older, older)).toEqual(
      type === "principle_retired" ? [priorLine] : []
    );
  }
);

test("a stop persists after a guarded Dispatch write holds the lock past the usual wait", async () => {
  const project = `GITHUBSTOP${randomUUID().slice(0, 8).toUpperCase()}`;
  const authorship = { session: "fixture", actor: "fixture", kind: "proxy" };
  const start = newEntry({ ...authorship, type: "start", at: "2026-01-05T00:00:00.000Z" });
  const day = start.at.slice(0, 10);
  const name = `owner-proxy-record-${day}.md`;
  const documents = new DispatchDocuments();
  documents.put(project, name, `# Owner proxy record ${day}\n`);
  const deps: DispatchLedgerDeps = {
    get: async (path) =>
      path === `/api/v1/projects/${project}/artifacts?unlinked=true`
        ? { status: 200, body: [{ kind: "doc", name }] }
        : (documents.answer(path) ?? { status: 404, body: {} }),
    create: documents.artifact,
    insert: (edit) => documents.docEdit({ ...edit, project: edit.key }),
  };
  const ledger = openLedger(`dispatch://${project}`, { dispatch: deps });
  const sibling = openLedger(`dispatch://${project}`, { dispatch: deps });
  await ledger.append(start);
  const reached = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const wake = newEntry({ ...authorship, type: "wake", at: "2026-01-05T00:00:01.000Z" });
  const guarded = ledger.append(wake, {
    ifRunning: true,
    validateSnapshot() {
      reached.resolve();
      return release.promise;
    },
  });
  await Promise.race([reached.promise, guarded]);
  const attempted = Promise.withResolvers<void>();
  const spawn = Bun.spawn;
  const lock = spyOn(Bun, "spawn").mockImplementation((...args) => {
    const [command, options] = args;
    const fd =
      options && typeof options === "object" && "stdin" in options ? options.stdin : undefined;
    if (
      !Array.isArray(command) ||
      command[0] !== "flock" ||
      command.at(-1) !== "0" ||
      typeof fd !== "number" ||
      !readlinkSync(`/proc/self/fd/${fd}`).endsWith(`/${project}.lock`)
    ) {
      return Reflect.apply(spawn, Bun, args);
    }
    const wait = command.indexOf("--timeout");
    // Expire a timed acquisition while the writer still owns the real lock.
    if (wait !== -1) command[wait + 1] = "0";
    const child = Reflect.apply(spawn, Bun, args);
    if (wait === -1) attempted.resolve();
    else void child.exited.then(() => attempted.resolve());
    return child;
  });
  const stopping = stopLifecycle(
    {
      read: () => sibling.readDays(),
      append: (fields) =>
        sibling.append(newEntry({ ...authorship, ...fields, at: "2026-01-05T00:00:02.000Z" })),
    },
    "Owner requested stop"
  );
  const settled = Promise.allSettled([guarded, stopping]);
  try {
    await Promise.race([attempted.promise, stopping]);
    expect((await ledger.readDays()).map(({ type }) => type)).toEqual(["start"]);
  } finally {
    lock.mockRestore();
    release.resolve();
  }
  expect(await settled).toMatchObject([{ status: "fulfilled" }, { status: "fulfilled" }]);
  expect((await ledger.readDays()).map(({ type }) => type)).toEqual(["start", "wake", "stop"]);
});

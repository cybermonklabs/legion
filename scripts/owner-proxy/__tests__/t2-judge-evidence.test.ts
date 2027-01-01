import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { DispatchRead } from "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { writeDispatchPackets } from "../../../skills/owner-proxy/scripts/lib/dispatch-packets.ts";
import {
  prepareJudgeInputs,
  readJudgeFacts,
  requireSavedQuestionFacts,
} from "../../../skills/owner-proxy/scripts/lib/judge-files.ts";
import {
  readJudgeInstructions,
  writeJudgeInstructions,
} from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { DISPATCH_QUESTION_SUBJECT } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { readWork } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { prepareDispatchPackets } from "../../../skills/owner-proxy/scripts/lib/prepare-dispatch-packets.ts";
import { privateJudgeEnvironment } from "./fixtures/private-judge-environment.ts";

const issue = "LAB-44";
const askId = "12345678-1234-4234-8234-123456789abc";
const artifactId = "12345678-1234-4234-8234-123456789abd";
const owner = "owner@example.test";
const createdAt = "2026-04-01T01:00:00Z";
const revisedAt = "2026-04-01T01:10:00Z";
const document = { artifact_id: artifactId, name: "design.md", version: 2 };
const asker = { kind: "user", id: "writer@example.test" };
const beforeCreation = "The owner requires a rollback plan.";
const betweenRevisions = "The owner agreed to stage the rollout.";
const afterRevision = "The owner later abandoned the rollout.";
const lateArgument = "Here is the asker's later recommendation.";

function dispatchFixture(kind: "questions" | "approvals", repository: string | null = null) {
  const revision =
    kind === "questions"
      ? revisedAt
      : { documents: [{ artifact_id: artifactId, version: document.version }] };
  const work: WorkItem = {
    kind,
    item: `dispatch://${issue}/ask/${askId}`,
    revision_arrived: revisedAt,
    ...(kind === "approvals" && { request_seq: 2 }),
    project: "LAB",
    mode: "shadow",
    revision,
    arrived: createdAt,
    free_at: revisedAt,
    entry_id: "found",
    reason: "changed",
  };
  const approval = kind === "approvals";
  const row = {
    id: askId,
    issue_key: issue,
    kind: approval ? "approval" : "question",
    state: "open",
    created_at: createdAt,
    edited_at: approval ? null : revisedAt,
    asked_of_at: null,
    question: "May we ship the rollout?",
    author: asker,
    ...(approval && { approval: { documents: [document] } }),
  };
  const comments = [
    { id: "before", author: { id: owner }, at: "2026-04-01T00:59:00Z", body: beforeCreation },
    { id: "between", author: { id: owner }, at: "2026-04-01T01:05:00Z", body: betweenRevisions },
    { id: "after", author: { id: owner }, at: "2026-04-01T01:15:00Z", body: afterRevision },
    {
      id: "argument",
      ask_id: askId,
      author: asker,
      at: "2026-04-01T01:15:00Z",
      body: lateArgument,
    },
  ];
  const read: DispatchRead = async (_config, path, cut) => {
    const url = new URL(path, "http://fixture");
    if (cut !== undefined && url.searchParams.get("as_of") !== cut) {
      throw new Error(`No cutoff receipt for ${path}`);
    }
    switch (url.pathname) {
      case `/api/v1/asks/${askId}`:
        return { ask: row };
      case `/api/v2/issues/${issue}/events`:
        expect(url.searchParams.get("sort")).toBe("-seq");
        return {
          total: 3,
          items: [
            {
              type: "ask.handed_back",
              seq: 3,
              created_at: "2026-04-01T01:20:00Z",
              payload: {
                ...row,
                approval: { documents: [{ ...document, requested_version: 3, version: 3 }] },
              },
            },
            {
              type: "ask.handed_back",
              seq: 2,
              created_at: revisedAt,
              payload: { ...row, approval: { documents: [{ ...document, requested_version: 2 }] } },
            },
            {
              type: "ask.opened",
              seq: 1,
              created_at: createdAt,
              payload: {
                ...row,
                approval: { documents: [{ ...document, requested_version: 1, version: 1 }] },
              },
            },
          ],
        };
      case `/api/v1/issues/${issue}`:
        return { key: issue, title: "Rollout project", resolved_repo: repository };
      case `/api/v1/issues/${issue}/comments`:
        return comments.filter(({ at }) => cut === undefined || Date.parse(at) <= Date.parse(cut));
      case `/api/v1/artifacts/${artifactId}/versions/2`:
        if (approval && cut !== revisedAt) throw new Error("The v2 plan was not yet readable");
        return { number: 2, markdown: "The v2 rollout plan." };
      default:
        throw new Error(`Unexpected Dispatch request ${path}`);
    }
  };
  return { work, read };
}

test.each(["questions", "approvals"] as const)(
  "parent %s packet uses the judged revision to include earlier facts and exclude later ones",
  async (kind) => {
    const { work, read } = dispatchFixture(kind);
    const directory = await prepareDispatchPackets(
      work,
      { owner: { email: owner } } as ProxyConfig,
      read
    );
    try {
      const facts = await readFile(join(directory, "facts.json"), "utf8");
      const argument = await readFile(join(directory, "argument.json"), "utf8");
      expect(facts).toContain(beforeCreation);
      expect(facts).toContain(betweenRevisions);
      expect(facts).not.toContain(afterRevision);
      expect(facts).not.toContain(lateArgument);
      expect(JSON.parse(facts).item.evidence_at).toBe("2026-04-01T01:09:59.999999Z");
      expect(argument).toContain(lateArgument);
      expect(JSON.parse(facts).facts.cannotRead).toBeUndefined();
      if (kind === "approvals") expect(facts).toContain("The v2 rollout plan.");
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test("a sealed edited question packet and saved facts bind to the edit on resume", async () => {
  const root = await mkdtemp(join(tmpdir(), "owner-proxy-edited-packet-"));
  try {
    const { work } = dispatchFixture("questions");
    const item = {
      ...work,
      kind: "questions" as const,
      arrived: revisedAt,
      revision: revisedAt,
      id: askId,
      issue,
      documents: [],
      evidence_at: "2026-04-01T01:09:59.999999Z",
    };
    const facts = {
      subject: DISPATCH_QUESTION_SUBJECT,
      evidence: [{ link: `dispatch://${issue}/comment/between`, text: betweenRevisions }],
    };
    const packetDir = await writeDispatchPackets(root, item, facts, {}, []);
    const packet = await readJudgeFacts({
      work: readWork({ ...work, packetDir }),
      session: "fixture",
      configPath: join(root, "config.yaml"),
      ledger: join(root, "ledger.md"),
      checkout: root,
      started: revisedAt,
      standalone: false,
    });
    const loggedFacts = (as_of: string) =>
      JSON.stringify({ name: "owner_proxy_facts", value: { ...packet.facts, as_of } });
    expect(packet.item.evidence_at).toBe(item.evidence_at);
    expect(() =>
      requireSavedQuestionFacts(loggedFacts(item.evidence_at), item.arrived)
    ).not.toThrow();
    expect(() => requireSavedQuestionFacts(loggedFacts(revisedAt), item.arrived)).toThrow(
      "sealed question facts"
    );
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

function git(checkout: string, ...args: string[]): string {
  const result = Bun.spawnSync(["git", "-C", checkout, "-c", "core.hooksPath=/dev/null", ...args], {
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: "Fixture author",
      GIT_AUTHOR_EMAIL: "fixture@example.test",
      GIT_COMMITTER_NAME: "Fixture author",
      GIT_COMMITTER_EMAIL: "fixture@example.test",
      GIT_AUTHOR_DATE: createdAt,
      GIT_COMMITTER_DATE: createdAt,
    },
  });
  if (result.exitCode !== 0) throw new Error(result.stderr.toString());
  return result.stdout.toString().trim();
}

const architectureModules = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);

async function architectureFixture(directory: string) {
  const checkout = join(directory, "checkout");
  await mkdir(join(checkout, "worker"), { recursive: true });
  git(checkout, "init", "--quiet", "--template=", "--initial-branch=main");
  const remote = join(checkout, ".git", "refs", "remotes", "origin");
  await mkdir(remote, { recursive: true });
  const gitConfig = join(checkout, ".git", "config");
  const settings = await readFile(gitConfig, "utf8");
  await Promise.all([
    writeFile(join(remote, "HEAD"), "ref: refs/remotes/origin/main\n"),
    writeFile(
      gitConfig,
      `${settings}\n[remote "origin"]\n\turl = https://github.com/example/service.git\n`
    ),
  ]);
  const configPath = join(directory, "config.yaml");
  await writeFile(
    configPath,
    JSON.stringify({
      owner: { email: owner, github: "fixture" },
      ledger: join(directory, "ledger.md"),
      report_to: `file:${join(directory, "reports.jsonl")}`,
      model: "test-model",
      kinds: {
        approvals: "shadow",
        questions: "shadow",
        code_owner_reviews: "off",
        deployments: "off",
      },
      instructions: "Default instructions.",
      principles: { text: "Default principle." },
      projects: {
        LAB: { instructions: "Project instructions.", principles: { text: "Project principle." } },
      },
    })
  );
  const change = async (path: string, principle: string) => {
    await writeFile(join(checkout, path), `## Design principles\n\n- ${principle}\n`);
    git(checkout, "add", path);
    git(checkout, "commit", "--quiet", "-m", principle);
    const revision = git(checkout, "rev-parse", "HEAD");
    await writeFile(join(remote, "main"), `${revision}\n`);
    return revision;
  };
  return {
    change,
    config: loadConfig(configPath),
    checkout,
    repo: "example/service",
    scope: { repository: { checkout, repo: "example/service", cutoff: revisedAt } },
  };
}

async function architectureHistory(checkout: string, changedPath: string) {
  const changes = [
    ["ARCHITECTURE.md", "Keep the rollback path readable."],
    ["worker/ARCHITECTURE.md", "Drain before replacing a worker."],
    [changedPath, "Check for in-flight jobs before moving the queue."],
  ] as const;
  const at = Date.parse(createdAt) / 1_000;
  const data = (text: string) => `data ${Buffer.byteLength(text)}\n${text}\n`;
  const stream = changes
    .map(
      ([path, principle], index) =>
        `commit refs/heads/main\nmark :${index + 1}\n` +
        `committer Fixture author <fixture@example.test> ${at} +0000\n${data(principle)}` +
        `M 100644 inline ${path}\n${data(`## Design principles\n\n- ${principle}\n`)}\n`
    )
    .join("");
  const marks = join(checkout, ".git", "fixture-marks");
  const imported = Bun.spawnSync(["git", "fast-import", "--quiet", `--export-marks=${marks}`], {
    cwd: checkout,
    stdin: Buffer.from(stream),
  });
  if (imported.exitCode !== 0) throw new Error(imported.stderr.toString());
  const [rootHead, componentHead, newHead] = (await readFile(marks, "utf8"))
    .trim()
    .split("\n")
    .map((line) => line.split(" ")[1]);
  if (!rootHead || !componentHead || !newHead)
    throw new Error("Fixture history has no commit marks");
  const select = (revision: string) =>
    Promise.all([
      writeFile(join(checkout, ".git", "refs", "heads", "main"), `${revision}\n`),
      writeFile(join(checkout, ".git", "refs", "remotes", "origin", "main"), `${revision}\n`),
    ]);
  return { rootHead, componentHead, newHead, select };
}

test.each(["ARCHITECTURE.md", "worker/ARCHITECTURE.md"])(
  "editing %s changes the revision written by the judge and read by the sender",
  async (changedPath) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-architecture-"));
    try {
      const { config, scope, checkout, repo } = await architectureFixture(directory);
      const { rootHead, componentHead, newHead, select } = await architectureHistory(
        checkout,
        changedPath
      );
      await select(componentHead);
      const originalReads = [
        writeJudgeInstructions(
          directory,
          config,
          "LAB",
          [],
          undefined,
          undefined,
          undefined,
          scope
        ),
        readJudgeInstructions(config, "LAB", [], undefined, scope),
      ] as const;
      const [{ guidanceRevision: judged }, original] = await Promise.all(originalReads).finally(
        () => Promise.allSettled(originalReads)
      );
      expect(original.revision).toBe(judged);
      await select(newHead);
      const reader = new URL(
        "../../../skills/owner-proxy/scripts/lib/judge-reader-tools.ts",
        import.meta.url
      );
      const child = Bun.spawn(
        [
          process.execPath,
          "--eval",
          `
          import activate from ${JSON.stringify(reader.href)};
          const tools = new Map();
          activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
          const reply = await tools.get("decision_architecture").execute("fixture", {
            repository: ${JSON.stringify(repo)},
            path: ${JSON.stringify(changedPath)}
          });
          console.log(reply.content[0].text);
        `,
        ],
        {
          env: {
            ...process.env,
            OWNER_PROXY_READER_CHECKOUT: checkout,
            OWNER_PROXY_READER_CUT: revisedAt,
            OWNER_PROXY_READER_OWNER: owner,
            OWNER_PROXY_JUDGE_DIRECTORY: directory,
            OWNER_PROXY_READER_INSTRUCTIONS: join(directory, "instructions.json"),
          },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const revisedReads = [
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        readJudgeInstructions(config, "LAB", [], undefined, scope),
      ] as const;
      const [status, stdout, stderr, revised] = await Promise.all(revisedReads).finally(() =>
        Promise.allSettled(revisedReads)
      );
      expect(status, stderr).toBe(0);
      expect(JSON.parse(stdout)).toMatchObject({
        path: changedPath,
        revision: newHead,
        text: expect.stringContaining("Check for in-flight jobs before moving the queue."),
      });
      expect(revised.revision).not.toBe(judged);
      const report = await readFile(join(directory, "instructions.json"), "utf8");
      expect(report).toContain(rootHead);
      expect(report).toContain(componentHead);
      expect(report).toContain("Project instructions.");
      expect(report).toContain("Project principle.");
      expect(report).not.toContain("Default principle.");
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test("an absent root architecture file preserves component policy but an unreadable source refuses a revision", async () => {
  let packetDir: string | undefined;
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-architecture-"));
  try {
    const { change, config, scope, checkout, repo } = await architectureFixture(directory);
    await change("worker/ARCHITECTURE.md", "Drain before replacing a worker.");
    const available = await readJudgeInstructions(config, "LAB", [], undefined, scope);
    expect(available.instructions.architecture).toMatchObject([
      {
        path: "worker/ARCHITECTURE.md",
        text: expect.stringContaining("Drain before replacing a worker."),
      },
    ]);
    const blob = git(checkout, "rev-parse", "HEAD:worker/ARCHITECTURE.md");
    await rm(join(checkout, ".git", "objects", blob.slice(0, 2), blob.slice(2)));
    const fault = `Git could not read cat-file blob ${blob} in ${repo}`;
    await expect(readJudgeInstructions(config, "LAB", [], undefined, scope)).rejects.toThrow(fault);
    const { work, read } = dispatchFixture("questions", repo);
    packetDir = await prepareDispatchPackets(work, config, read);
    await expect(
      prepareJudgeInputs(
        directory,
        {
          work: readWork({ ...work, packetDir }),
          session: "fixture",
          configPath: config.path,
          ledger: config.ledger,
          checkout,
          started: revisedAt,
          standalone: false,
        },
        config,
        []
      )
    ).rejects.toThrow(fault);
  } finally {
    if (packetDir) await rm(packetDir, { recursive: true, force: true });
    await rm(directory, { recursive: true, force: true });
  }
});

test("live project-only judging reads the current mapping and historical judging requires a dated mapping", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-project-principles-"));
  try {
    const { change, config, scope, checkout, repo } = await architectureFixture(directory);
    const head = await change("ARCHITECTURE.md", "Keep the rollback path readable.");
    const { work } = dispatchFixture("questions");
    const item = {
      ...work,
      kind: "questions" as const,
      arrived: revisedAt,
      revision: revisedAt,
      item: `dispatch://LAB/artifact/${artifactId}/ask/${askId}`,
      artifact: artifactId,
      id: askId,
      documents: [],
      evidence_at: "2026-04-01T01:09:59.999Z",
    };
    const packetDir = await writeDispatchPackets(
      directory,
      item,
      { subject: DISPATCH_QUESTION_SUBJECT, evidence: [] },
      {},
      []
    );
    const job = {
      work: readWork({ ...work, item: item.item, packetDir }),
      session: "fixture",
      configPath: config.path,
      ledger: config.ledger,
      checkout,
      started: revisedAt,
      standalone: false,
    };
    const mappingPath = join(directory, "repository-mapping.json");
    const callPath = join(directory, "repository-reads");
    await writeFile(mappingPath, JSON.stringify([{ key: "LAB", default_repo: repo }]));
    await writeFile(
      join(directory, "dispatch"),
      `#!/bin/sh
[ "$*" = "api --path /api/v1/projects" ] || exit 88
printf '%s\\n' "$*" >> "$FIXTURE_CALLS"
cat "$FIXTURE_MAPPING"
`,
      { mode: 0o700 }
    );
    const child = Bun.spawnSync(
      [
        process.execPath,
        "--eval",
        `
const { prepareJudgeInputs } = await import(${JSON.stringify(new URL("judge-files.ts", architectureModules).href)});
const { loadConfig } = await import(${JSON.stringify(new URL("config.ts", architectureModules).href)});
const directory = ${JSON.stringify(directory)};
const job = ${JSON.stringify(job)};
const config = loadConfig(job.configPath);
const live = await prepareJudgeInputs(directory, job, config, []);
const instructions = Bun.file(${JSON.stringify(join(directory, "instructions.json"))});
const liveInstructions = await instructions.text();
await Bun.write(process.env.FIXTURE_MAPPING, JSON.stringify([{ key: "LAB", default_repo: null }]));
const noRepo = await prepareJudgeInputs(directory, job, config, []);
await Bun.write(process.env.FIXTURE_MAPPING, JSON.stringify([{ key: "LAB", default_repo: ${JSON.stringify(repo)} }]));
const replay = await prepareJudgeInputs(directory, { ...job, standalone: true, replayGuidance: {} }, config, []);
console.log(JSON.stringify({ live, liveInstructions, noRepo, replay, replayInstructions: await instructions.json() }));
`,
      ],
      {
        env: privateJudgeEnvironment(directory, {
          FIXTURE_CALLS: callPath,
          FIXTURE_MAPPING: mappingPath,
        }),
      }
    );
    expect(child.exitCode, child.stderr.toString()).toBe(0);
    const { live, liveInstructions, noRepo, replay, replayInstructions } = JSON.parse(
      child.stdout.toString()
    );
    expect(live.facts.cannotRead).toBeUndefined();
    expect(live.guidanceReceipt.guidanceRevision).toBe(
      (await readJudgeInstructions(config, "LAB", [], undefined, scope)).revision
    );
    expect(liveInstructions).toContain(head);
    expect(noRepo.facts.cannotRead).toBeUndefined();
    expect(noRepo.guidanceReceipt.guidanceRevision).toBe(
      (await readJudgeInstructions(config, "LAB", [])).revision
    );
    expect(replay.facts.cannotRead).toBeUndefined();
    expect(replay.guidanceReceipt.guidanceRevision).toBe(noRepo.guidanceReceipt.guidanceRevision);
    expect(replayInstructions.architecture).toBeUndefined();
    expect((await readFile(callPath, "utf8")).trim().split("\n")).toEqual([
      "api --path /api/v1/projects",
      "api --path /api/v1/projects",
    ]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

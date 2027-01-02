import { expect, test } from "bun:test";
import { mkdir, readdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { readRepositoryArchitecture } from "../../../skills/owner-proxy/scripts/lib/judge-architecture.ts";
import type { JudgeGuidanceReceipt } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import type { JudgeWork } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const repo = "example/repo";
const temporaryDirectory = temporaryDirectories("owner-proxy-architecture");
const revision = "a".repeat(40);
const earlier = "b".repeat(40);
const changedAt = "2026-05-14T12:00:00.000Z";
const rootPath = "ARCHITECTURE.md";
const componentPath = "packages/processor/ARCHITECTURE.md";
const rootBlob = "1".repeat(40);
const componentBlob = "2".repeat(40);
const cutoff = "2026-05-15T12:00:00.000Z";

function git(files: Record<string, string>) {
  return async (args: string[]) => {
    const command = args.join(" ");
    if (command === "remote get-url origin") return `https://github.com/${repo}.git\n`;
    if (command === resolveRevision) return `${revision}\n`;
    if (command === enumerateTree) {
      const tree = [`100644 blob ${rootBlob}\tREADME.md`];
      if (Object.hasOwn(files, rootPath)) tree.push(`100644 blob ${rootBlob}\t${rootPath}`);
      if (Object.hasOwn(files, componentPath))
        tree.push(`100644 blob ${componentBlob}\t${componentPath}`);
      return `${tree.join("\0")}\0`;
    }
    if (command === `cat-file blob ${rootBlob}`) return files[rootPath];
    if (command === `cat-file blob ${componentBlob}`) return files[componentPath];
    if (args[0] === "--literal-pathspecs" && args[1] === "log" && args[5] === revision) {
      if (args[7] === rootPath) return `${earlier} ${changedAt}\n`;
      if (args[7] === componentPath) return `${revision} ${changedAt}\n`;
    }
    throw new Error(`Unexpected repository read ${command}`);
  };
}

test("fallback architecture records each file's commit and blob at the selected snapshot", async () => {
  const checkout = temporaryDirectory();
  const root = "# Architecture\n\nKeep the production queue.\n";
  const component = "# Processor\n\nUse the rollback drill.\n";
  expect(
    await readRepositoryArchitecture(
      { repo, checkout, cutoff },
      git({
        "ARCHITECTURE.md": root,
        "packages/processor/ARCHITECTURE.md": component,
      })
    )
  ).toEqual([
    {
      path: rootPath,
      source: `https://github.com/${repo}/blob/${earlier}/${rootPath}`,
      revision: earlier,
      date: changedAt,
      blob: rootBlob,
      text: root,
    },
    {
      path: componentPath,
      source: `https://github.com/${repo}/blob/${revision}/${componentPath}`,
      revision,
      date: changedAt,
      blob: componentBlob,
      text: component,
    },
  ]);
  expect(await readRepositoryArchitecture({ repo, checkout, cutoff }, git({}))).toEqual([]);
});

test("a failed architecture enumeration stays a failed read", async () => {
  const checkout = temporaryDirectory();
  await expect(
    readRepositoryArchitecture({ repo, checkout, cutoff }, async (args) => {
      if (args[0] === "ls-tree") throw new Error("Tree unreachable");
      return git({})(args);
    })
  ).rejects.toThrow("Tree unreachable");
});

const modules = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
const owner = { email: "owner@example.test", github: "fixture-owner" };
const principles = "Keep the queue within its documented capacity.";
const spec = {
  ref: "dispatch://PILOT/artifact/spec-md",
  artifact: "11111111-1111-4111-8111-111111111111",
  version: 1,
  markdown: "Keep the staged queue until the capacity review.",
};
const work: JudgeWork = {
  kind: "questions",
  project: "PILOT",
  item: "dispatch://PILOT-1/ask/33333333-3333-4333-8333-333333333333",
  revision: null,
  arrived: "2026-05-15T10:00:00.000Z",
  entry_id: null,
  free_at: null,
  mode: "shadow",
};
const readName = `ARCHITECTURE.md in ${repo}`;
const resolveOrigin = "remote get-url origin";
const resolveRevision = `rev-list -1 --before=${cutoff} refs/remotes/origin/HEAD`;
const enumerateTree = `ls-tree -rtz --full-tree ${revision}`;

function approvedSpecRoutes() {
  const createdAt = "2026-05-13T12:00:00.000Z";
  const routes = [
    [
      "/api/v2/artifacts?project=PILOT&issue=none&slug=spec-md",
      {
        items: [
          {
            id: spec.artifact,
            kind: "doc",
            project: "PILOT",
            issue_key: null,
            slug: "spec-md",
            name: "spec.md",
            latest_version: 1,
          },
        ],
        total: 1,
        next: null,
      },
    ],
    [
      `/api/v2/events?artifact=${spec.artifact}&sort=-id&limit=100`,
      {
        items: [
          {
            id: 101,
            seq: 1,
            type: "artifact.approved",
            created_at: changedAt,
            artifact_id: spec.artifact,
            actor: { kind: "user", id: owner.email },
            payload: {
              artifact_id: spec.artifact,
              version: 1,
              actor: { kind: "user", id: owner.email },
              kind: "person",
              carries_version: null,
            },
          },
        ],
        next: null,
      },
    ],
    [
      `/api/v2/artifacts/${spec.artifact}?version=1&include=text,blocks`,
      {
        id: spec.artifact,
        kind: "doc",
        version: 1,
        selected_version: { number: 1, created_at: createdAt },
        markdown: spec.markdown,
        blocks: [],
      },
    ],
  ] as const;
  const shellQuote = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;
  return routes
    .map(([path, response]) => {
      const dated = `${path}${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cutoff)}`;
      return `${shellQuote(dated)}) printf '%s\\n' ${shellQuote(`Left out at ${cutoff}: nothing`)} >&2
    printf '%s\\n' ${shellQuote(JSON.stringify(response))} ;;`;
    })
    .join("\n");
}

async function writeFixtureInstructions(
  scenario: "failed origin" | "failed history" | "failed tree" | "empty tree" | "approved spec",
  priorFailure = false
) {
  const directory = temporaryDirectory();
  const configPath = join(directory, "config.json");
  const trace = join(directory, "git-reads");
  const history = join(directory, "state", "legion", "owner-proxy", "judge-reads");
  const approved = scenario === "approved spec";
  const tree =
    scenario === "empty tree"
      ? `printf '100644 blob ${rootBlob}\\tREADME.md\\000'`
      : `printf '100644 blob ${rootBlob}\\tARCHITECTURE.md\\000'; exit 74`;
  await mkdir(history, { recursive: true, mode: 0o700 });
  await Promise.all([
    Bun.write(trace, ""),
    Bun.write(join(directory, "gh-reads"), ""),
    Bun.write(
      configPath,
      JSON.stringify({
        owner,
        model: "fixture/model",
        ledger: "./ledger.md",
        report_to: "dispatch://REPORTS-1",
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
        principles: { text: principles },
        specs: approved ? { PILOT: [spec.ref] } : {},
      })
    ),
    writeFile(
      join(directory, "git"),
      `#!/bin/sh
printf '%s\\n' "$*" >> "$ARCHITECTURE_FIXTURE/git-reads"
[ "$1" = -C ] && [ "$2" = "$ARCHITECTURE_FIXTURE" ] || exit 93
shift 2
case "$#:$*" in
  "3:${resolveOrigin}") ${scenario === "failed origin" ? "exit 74" : `printf '%s\\n' 'https://github.com/${repo}.git'`} ;;
  "4:${resolveRevision}") ${scenario === "failed history" ? "exit 74" : `printf '%s\\n' '${revision}'`} ;;
  "4:${enumerateTree}") ${tree} ;;
  *) printf 'unexpected git read: %s\\n' "$*" >&2; exit 93 ;;
esac
`,
      { mode: 0o700 }
    ),
    writeFile(
      join(directory, "gh"),
      `#!/bin/sh
printf '%s\\n' "$*" >> "$ARCHITECTURE_FIXTURE/gh-reads"
printf 'HTTP/2.0 404 Not Found\\r\\n\\r\\n{}'
exit 1
`,
      { mode: 0o700 }
    ),
    writeFile(
      join(directory, "dispatch"),
      `#!/bin/sh
[ "$#" -eq 3 ] && [ "$1" = api ] && [ "$2" = --path ] || exit 93
case "$3" in
${approved ? approvedSpecRoutes() : ""}
  *) printf 'unexpected Dispatch read: %s\\n' "$3" >&2; exit 93 ;;
esac
`,
      { mode: 0o700 }
    ),
  ]);
  const seededAt = priorFailure ? new Date(Date.now() - 31 * 60_000).toISOString() : undefined;
  const outcome = await runInPrivateJudgeWorker<{
    receipt?: JudgeGuidanceReceipt;
    failure?: { message: string; read?: string; firstFailureAt?: string };
  }>(
    `import { loadConfig } from ${JSON.stringify(new URL("config.ts", modules).href)};
import { writeJudgeInstructions } from ${JSON.stringify(new URL("judge-instructions.ts", modules).href)};
import { PersistentJudgeReadFailure, withJudgeRead } from ${JSON.stringify(new URL("judge-read-failures.ts", modules).href)};
const { directory, configPath, work, repository, readName, seededAt } = workerData;
const config = loadConfig(configPath);
if (seededAt) {
  const prior = new Error("Fixture's earlier git failure");
  await withJudgeRead(config, work, readName, () => Promise.reject(prior), () => new Date(seededAt))
    .catch((error) => { if (error !== prior) throw error; });
}
const outcome = await writeJudgeInstructions(directory, config, work.project, [], repository.cutoff, work, undefined, { repository }).then(
  (receipt) => ({ receipt }),
  (error) => ({
    failure: {
      message: error.message,
      ...(error instanceof PersistentJudgeReadFailure
        ? { read: error.read, firstFailureAt: error.firstFailureAt }
        : {}),
    },
  })
);
parentPort.postMessage(outcome);`,
    privateJudgeEnvironment(directory, {
      ARCHITECTURE_FIXTURE: directory,
      DISPATCH_URL: "https://dispatch.example.test",
    }),
    {
      directory,
      configPath,
      work,
      repository: { repo, checkout: directory, cutoff },
      readName,
      seededAt,
    }
  );
  const histories = (await readdir(history)).filter((name) => name.endsWith(".json"));
  return {
    ...outcome,
    configPath,
    seededAt,
    packet: Bun.file(join(directory, "instructions.json")),
    gitReads: (await Bun.file(trace).text()).trimEnd(),
    githubReads: await Bun.file(join(directory, "gh-reads")).text(),
    expectedGitReads: [resolveOrigin, resolveRevision, enumerateTree]
      .slice(0, scenario === "failed origin" ? 1 : scenario === "failed history" ? 2 : 3)
      .map((command) => `-C ${directory} ${command}`)
      .join("\n"),
    histories: await Promise.all(histories.map((name) => Bun.file(join(history, name)).json())),
  };
}

test.each([
  { name: "keeps a first git failure retryable", priorFailure: false },
  { name: "names a persistent git failure after thirty minutes", priorFailure: true },
])("architecture guidance $name", async ({ priorFailure }) => {
  const result = await writeFixtureInstructions("failed tree", priorFailure);
  expect(result.failure).toBeDefined();
  expect(result.failure?.message).toContain(priorFailure ? readName : "ls-tree");
  expect(result.failure?.read).toBe(priorFailure ? readName : undefined);
  expect(result.failure?.firstFailureAt).toBe(result.seededAt);
  expect(await result.packet.exists()).toBe(false);
  expect(result.gitReads).toBe(result.expectedGitReads);
  expect(result.histories).toEqual([
    {
      read: readName,
      first_failure_at: result.seededAt ?? result.histories[0]?.last_failure_at,
      last_failure_at: expect.any(String),
    },
  ]);
});

test.each([
  { scenario: "failed origin", read: resolveOrigin },
  { scenario: "failed history", read: resolveRevision },
] as const)(
  "architecture guidance retries a $scenario without trying GitHub",
  async ({ scenario, read }) => {
    const result = await writeFixtureInstructions(scenario);
    expect(result.failure?.message).toContain(read);
    expect(await result.packet.exists()).toBe(false);
    expect(result.gitReads).toBe(result.expectedGitReads);
    expect(result.githubReads).toBe("");
    expect(result.histories).toEqual([
      { read: readName, first_failure_at: expect.any(String), last_failure_at: expect.any(String) },
    ]);
  }
);

test("architecture guidance records an empty enumeration and uses principles alone", async () => {
  const result = await writeFixtureInstructions("empty tree");
  expect(result.failure).toBeUndefined();
  expect(result.receipt).toMatchObject({ missing_architecture: repo });
  expect(result.gitReads).toBe(result.expectedGitReads);
  expect(result.histories).toEqual([]);
  const packet = await result.packet.json();
  expect(packet.guidance).toEqual([]);
  expect(packet.architecture).toBeUndefined();
  expect(packet.principles).toEqual({
    source: `${result.configPath}#principles.text`,
    text: principles,
  });
  expect(packet.missing_architecture).toBe(repo);
});

test("architecture guidance skips local git for an approved Spec", async () => {
  const result = await writeFixtureInstructions("approved spec");
  expect(result.failure).toBeUndefined();
  const packet = await result.packet.json();
  expect(packet.guidance).toEqual([spec]);
  expect(packet.architecture).toBeUndefined();
  expect(packet.principles).toBeUndefined();
  expect(packet.missing_architecture).toBeUndefined();
  expect(result.gitReads).toBe("");
  expect(result.histories).toEqual([]);
});

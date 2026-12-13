import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdir, readFile, symlink, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { temporaryDirectories } from "../../../packages/test-fixtures/src/temporary-directories";
import { versionControlEnvironment } from "../../../packages/test-fixtures/src/version-control-environment";
import { gitBinary } from "../../../packages/test-fixtures/src/version-control-tools";

const root = resolve(import.meta.dir, "../../..");
const probe = join(root, "scripts/dispatch/read-production-probe.sh");
const temporary = temporaryDirectories("read-production-probe");

async function run(
  command: string[],
  cwd: string,
  env: Record<string, string | undefined>,
  stdin?: string
) {
  const child = Bun.spawn(command, {
    cwd,
    env,
    stdin: stdin === undefined ? "ignore" : new TextEncoder().encode(stdin),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout, stderr };
}

async function isolated(directory: string) {
  const env = {
    PATH: process.env.PATH,
    TMPDIR: directory,
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    ...versionControlEnvironment(join(directory, "home")),
  };
  const git = await gitBinary(directory);
  const bin = join(directory, "bin");
  await mkdir(bin);
  await symlink(git, join(bin, "git"));
  return { ...env, PATH: `${bin}:${env.PATH}` };
}

async function history(directory: string, env: Record<string, string | undefined>) {
  const repository = join(directory, "repository");
  await mkdir(repository);
  const git = async (args: string[], stdin?: string) => {
    const result = await run(
      ["git", ...args],
      repository,
      {
        ...env,
        GIT_AUTHOR_NAME: "Probe fixture",
        GIT_AUTHOR_EMAIL: "probe@example.invalid",
        GIT_COMMITTER_NAME: "Probe fixture",
        GIT_COMMITTER_EMAIL: "probe@example.invalid",
      },
      stdin
    );
    expect(result.code, result.stderr).toBe(0);
    return result.stdout.trim();
  };
  await git(["init", "--quiet"]);
  const tree = await git(["mktree"], "");
  const before = await git(["commit-tree", tree, "-m", "before"]);
  const merge = await git(["commit-tree", tree, "-p", before, "-m", "merge"]);
  const head = await git(["commit-tree", tree, "-p", merge, "-m", "head"]);
  const other = await git(["commit-tree", tree, "-p", before, "-m", "other"]);
  await git(["update-ref", "refs/heads/main", head]);
  await git(["symbolic-ref", "HEAD", "refs/heads/main"]);
  await git(["remote", "add", "origin", join(directory, "no-such-remote")]);
  return { repository, before, merge, head, other };
}

async function fixtures(directory: string) {
  const old = "# Stored café\n\nAn exact old version.\n";
  await writeFile(join(directory, "old.md"), old);
  await writeFile(join(directory, "browser.json"), JSON.stringify({ cookies: [], origins: [] }));
  const manifest = {
    reader: "reader@example.invalid",
    browser_storage_state: "browser.json",
    issues: [
      {
        key: "INFRA-1098",
        converted: false,
        samples: [
          {
            kind: "block",
            id: "dispatch://INFRA-1098/spec#r-one",
            ref: "dispatch://INFRA-1098/spec#b-r-one",
            words: "Current first requirement",
          },
        ],
      },
      {
        key: "PROBE-1",
        converted: false,
        samples: [
          {
            kind: "block",
            id: "dispatch://PROBE-1/spec#r-two",
            ref: "dispatch://PROBE-1/spec#b-r-two",
            words: "Current second requirement",
          },
        ],
      },
    ],
    comment: {
      issue: "PROBE-1",
      id: "10000000-0000-4000-8000-000000000001",
      words: "Visible comment",
    },
    decision: {
      issue: "PROBE-1",
      kind: "block",
      id: "dispatch://PROBE-1/spec#choice",
      ref: "dispatch://PROBE-1/spec#b-choice",
      words: "Keep the exact words",
    },
    old_version: {
      issue: "INFRA-1098",
      role: "spec",
      version: 183,
      file: "old.md",
      sha256: createHash("sha256").update(old).digest("hex"),
    },
  };
  const path = join(directory, "fixtures.json");
  await writeFile(path, JSON.stringify(manifest));
  return { path, manifest };
}

// Reversing either ancestry test, treating a failed Git read as divergence, or reading an issue
// before the commit gate makes this row fail without a Dispatch server or a browser.
test("argument and ancestry gates preserve could-not-run, pending and diverged", async () => {
  const directory = temporary();
  const env = await isolated(directory);
  const invalid = await run(["bash", probe], root, env);
  expect(invalid.code, invalid.stderr).toBe(2);
  const commits = await history(directory, env);
  const fixture = await fixtures(directory);
  const reads: string[] = [];
  let commit: string | null = commits.before;
  let status = 200;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const path = new URL(request.url).pathname;
      reads.push(`${request.method} ${path}`);
      if (path === "/healthz") return Response.json({ ok: status === 200, commit }, { status });
      return Response.json(
        { error: "No issue read is allowed before the commit gate" },
        { status: 500 }
      );
    },
  });
  try {
    let ordinal = 0;
    const check = async (
      name: string,
      expected: number,
      options: { merge?: string; extra?: string[]; url?: string; fixtures?: string } = {}
    ) => {
      reads.length = 0;
      const evidence = join(directory, `evidence-${ordinal++}`);
      const answer = await run(
        [
          "bash",
          probe,
          "--url",
          options.url ?? server.url.origin,
          "--merge",
          options.merge ?? commits.merge,
          "--fixtures",
          options.fixtures ?? fixture.path,
          "--evidence",
          evidence,
          ...(options.extra ?? []),
        ],
        commits.repository,
        env
      );
      expect(answer.code, `${name}: ${answer.stdout}\n${answer.stderr}`).toBe(expected);
      expect(
        reads.every((path) => path === "GET /healthz"),
        `${name}: ${reads}`
      ).toBe(true);
      expect(answer.stdout).not.toContain("result pass");
      if (reads.length > 0) {
        const result = JSON.parse(await readFile(join(evidence, "result.json"), "utf8"));
        expect(result.exit).toBe(expected);
        expect(result.production_proof).toBe(false);
      }
      console.log(`${name}: exit=${answer.code}; issue/page reads=0; production_proof=false`);
      return { ...answer, evidence };
    };
    await check("older deployment", 3);
    commit = commits.other;
    await check("divergent deployment", 1);
    commit = null;
    await check("unstamped health", 2);
    commit = commits.head;
    status = 503;
    await check("unhealthy deployment", 2);
    status = 200;
    const contained = await check("contains merge before unavailable runtime", 2);
    expect(contained.stdout).toContain("stage=credential");
    const gated = JSON.parse(await readFile(join(contained.evidence, "result.json"), "utf8"));
    expect(gated.assertions).toContainEqual({ assertion: "deployed-commit", passed: true });
    commit = "f".repeat(40);
    await check("failed commit fetch", 2);
    const remote = join(directory, "remote");
    await mkdir(remote);
    expect((await run(["git", "init", "--bare", "--quiet", remote], directory, env)).code).toBe(0);
    await writeFile(
      join(remote, "objects/info/alternates"),
      `${commits.repository}/.git/objects\n`
    );
    const tree = await run(["git", "rev-parse", "HEAD^{tree}"], commits.repository, env);
    const future = await run(
      ["git", "commit-tree", tree.stdout.trim(), "-p", commits.head, "-m", "future"],
      remote,
      {
        ...env,
        GIT_AUTHOR_NAME: "Probe fixture",
        GIT_AUTHOR_EMAIL: "probe@example.invalid",
        GIT_COMMITTER_NAME: "Probe fixture",
        GIT_COMMITTER_EMAIL: "probe@example.invalid",
      }
    );
    expect(future.code, future.stderr).toBe(0);
    commit = future.stdout.trim();
    expect((await run(["git", "update-ref", "refs/heads/main", commit], remote, env)).code).toBe(0);
    expect(
      (await run(["git", "remote", "set-url", "origin", remote], commits.repository, env)).code
    ).toBe(0);
    const fetched = await check("fetched commit stays under evidence", 2);
    const fetchedReport = JSON.parse(await readFile(join(fetched.evidence, "result.json"), "utf8"));
    expect(fetchedReport.assertions).toContainEqual({ assertion: "deployed-commit", passed: true });
    expect(
      (await run(["git", "cat-file", "-e", `${commit}^{commit}`], commits.repository, env)).code
    ).not.toBe(0);
    commit = commits.before;
    await check("invalid merge", 2, { merge: "HEAD" });
    await check("unknown option", 2, { extra: ["--write"] });
    await check("duplicate option", 2, { extra: ["--merge", commits.merge] });
    await check("invalid URL", 2, { url: "https://user:password@example.invalid/" });
    await writeFile(join(directory, "bad.json"), "{}");
    await check("invalid fixtures", 2, { fixtures: join(directory, "bad.json") });
  } finally {
    server.stop(true);
  }
});

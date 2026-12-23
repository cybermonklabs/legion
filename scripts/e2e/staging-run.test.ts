import { afterEach, expect, test } from "bun:test";
import { chmod, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { discover, ownsBranch, requireUnusedProject } from "./staging-run";

const roots: string[] = [];
afterEach(async () => {
  await Promise.all(roots.splice(0).map((dir) => rm(dir, { recursive: true, force: true })));
}, 30_000);
const runner = join(import.meta.dir, "staging-run.ts");
const status = Bun.env.STAGING_RUN_TEST_URL;

test("a run owns its issue's branch, each task's branch, a later give and each join branch, and no other", () => {
  const run = { issue: "SN1-1" } as Parameters<typeof ownsBranch>[0];
  for (const branch of [
    "legion/SN1-1",
    "legion/SN1-1.left",
    "legion/SN1-1.combine.join",
    "legion/SN1-1.left.2",
    "legion/SN1-1.left.12.join",
  ])
    expect(ownsBranch(run, branch)).toBe(true);
  for (const branch of [
    "legion/SN1-10",
    "legion/SN1-10.left",
    "legion/OTHER-1.combine.join",
    "legion/SN1-1.combine.other",
    "legion/SN1-1.combine.join.x",
    "legion/SN1-1..join",
    "legion/SN1-1.left.1",
    "legion/SN1-1.left.01",
  ])
    expect(ownsBranch(run, branch)).toBe(false);
});

test("a discovery whose third pull request read fails records none of the reads, so no partial inventory stands", async () => {
  const target = {
    mode: "single-node",
    dispatch: "",
    project: "SN1",
    repo: "acme/smoke",
    github: "",
  };
  const run = {
    issue: "SN1-1",
    pulls: [] as number[],
    branches: [] as string[],
  } as unknown as Parameters<typeof discover>[2];
  const pull = (n: number) => ({
    number: n,
    head: { ref: `legion/SN1-1.t${n}`, repo: { full_name: "acme/smoke" } },
    base: { repo: { full_name: "acme/smoke" } },
    state: "open",
  });
  const reads = {
    dispatch: async () => ({
      tasks: [{ steps: [1, 2, 3].map((n) => ({ repo: "acme/smoke", pull_request: n })) }],
    }),
    github: async (_target: unknown, path: string) => {
      if (path.includes("matching-refs")) return [];
      if (path.endsWith("/pulls/3")) throw new Error("HTTP 502");
      const n = Number(/pulls\/(\d+)$/.exec(path)?.[1]);
      return pull(n);
    },
  };
  await expect(discover(target as never, "", run, reads as never)).rejects.toThrow("HTTP 502");
  expect(run.pulls).toEqual([]);
  expect(run.branches).toEqual([]);
});

test("single-node create refuses a project under which the repository holds a branch or a pull request", async () => {
  const target = {
    mode: "single-node",
    dispatch: "",
    project: "SN1",
    repo: "acme/smoke",
    github: "",
  } as never;
  const reads = (refs: unknown[], pages: unknown[][]) => async (path: string) => {
    if (path.includes("matching-refs/heads/legion%2FSN1-")) return refs;
    const page = Number(/[?&]page=(\d+)/.exec(path)?.[1] ?? "0");
    if (path.includes("/pulls?") && page >= 1) return pages[page - 1] ?? [];
    throw new Error(`unexpected read ${path}`);
  };
  const other = (n: number) => ({ number: n, head: { ref: `feature/${n}` } });
  const full = Array.from({ length: 100 }, (_, i) => other(i + 1));
  await expect(
    requireUnusedProject(target, reads([{ ref: "refs/heads/legion/SN1-1" }], [[]]) as never)
  ).rejects.toThrow("already holds 1 branch");
  await expect(
    requireUnusedProject(
      target,
      reads([], [full, [{ number: 101, head: { ref: "legion/SN1-3.left" } }]]) as never
    )
  ).rejects.toThrow("pull request from a branch under legion/SN1-");
  await expect(
    requireUnusedProject(target, reads([], [full, [other(101)]]) as never)
  ).resolves.toBeUndefined();
  await expect(
    requireUnusedProject(target, (async () => {
      throw new Error("HTTP 502");
    }) as never)
  ).rejects.toThrow("HTTP 502");
});

async function launch(args: string[], overrides: Record<string, string> = {}) {
  const proc = Bun.spawn([process.execPath, runner, ...args], {
    env: { ...process.env, ...overrides },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  return { code, stdout, stderr };
}

const settings = {
  STAGING_RUN_TARGET: "scratch",
  STAGING_RUN_PROJECT: "STAGERUN",
  STAGING_RUN_REPOSITORY: "example/fixture",
};

test("scratch selection refuses a non-loopback host before creating the run directory", async () => {
  const dir = await mkdtemp(join(tmpdir(), "staging-run-"));
  roots.push(dir);
  const output = join(dir, "not-created");
  const got = await launch(
    ["create", "--run-dir", output, "--case", "guard", "--spec-file", join(dir, "not-read.md")],
    {
      ...settings,
      STAGING_RUN_DISPATCH_URL: "https://example.com",
    }
  );
  expect(got.code).toBe(2);
  expect(got.stderr).toContain("scratch requires a loopback HTTP origin");
  expect(await Bun.file(join(output, "manifest.json")).exists()).toBe(false);
});

test("single-node takes the rig's loopback Dispatch with its token and any test repository", async () => {
  const dir = await mkdtemp(join(tmpdir(), "staging-run-"));
  roots.push(dir);
  const spec = join(dir, "spec.md");
  const cli = join(dir, "dispatch");
  await Bun.write(spec, "# Fixture\n");
  await Bun.write(
    cli,
    `#!/bin/sh
set -eu
test "$DISPATCH_TOKEN" = "rig-token"
test "$DISPATCH_URL" = "http://127.0.0.1:9"
test -z "\${DISPATCH_TOKEN_BROKER:-}\${DISPATCH_TOKEN_BROKER_READ:-}\${DISPATCH_TOKEN_BROKER_AS_OF:-}\${DISPATCH_RESULTS_TOKEN:-}\${AGENT_SECRETS_URL:-}" || { echo "an operator credential reached the scratch CLI" >&2; exit 9; }
test "$1" = "issue"
printf 'Created STAGERUN-1: fixture\\n'
`
  );
  await chmod(cli, 0o700);
  // gh answers the project guard's reads: no branch and no pull request under the project; it
  // refuses to answer with the rig's Dispatch token in its environment.
  const bin = join(dir, "bin");
  await Bun.write(
    join(bin, "gh"),
    `#!/bin/sh\ntest -z "\${STAGING_RUN_SCRATCH_TOKEN:-}" || { echo "the scratch token reached gh" >&2; exit 9; }\nprintf '[]'\n`
  );
  await chmod(join(bin, "gh"), 0o700);
  const target = {
    ...settings,
    STAGING_RUN_TARGET: "single-node",
    STAGING_RUN_SCRATCH_TOKEN: "rig-token",
    STAGING_RUN_DISPATCH_BIN: cli,
    PATH: `${bin}:${process.env.PATH}`,
    DISPATCH_TOKEN_BROKER: "operator-broker",
    DISPATCH_TOKEN_BROKER_READ: "operator-broker-read",
    AGENT_SECRETS_URL: "https://broker.operator.example",
  };
  const remote = await launch(
    ["create", "--run-dir", join(dir, "remote"), "--case", "guard", "--spec-file", spec],
    { ...target, STAGING_RUN_DISPATCH_URL: "https://dispatch.staging.example" }
  );
  expect(remote.code).toBe(2);
  expect(remote.stderr).toContain("scratch requires a loopback HTTP origin");
  const got = await launch(
    ["create", "--run-dir", join(dir, "run"), "--case", "single-node", "--spec-file", spec],
    { ...target, STAGING_RUN_DISPATCH_URL: "http://127.0.0.1:9" }
  );
  expect(got.code).toBe(0);
  const manifest = await Bun.file(join(dir, "run", "manifest.json")).json();
  expect(manifest.target).toEqual({
    mode: "single-node",
    dispatch: "http://127.0.0.1:9",
    project: "STAGERUN",
    repo: "example/fixture",
    github: "https://api.github.com",
  });
});

test("staging CLI keeps pod identity but does not inherit Dispatch credential files", async () => {
  const dir = await mkdtemp(join(tmpdir(), "staging-run-"));
  roots.push(dir);
  const spec = join(dir, "spec.md");
  const cli = join(dir, "dispatch");
  await Bun.write(spec, "# Fixture\n");
  await Bun.write(
    cli,
    `#!/bin/sh
set -eu
test -z "\${DISPATCH_TOKEN:-}\${DISPATCH_TOKEN_FILE:-}\${DISPATCH_BROKER_TOKEN_FILE:-}\${DISPATCH_BROKER_DPOP_KEY_FILE:-}"
test "$AGENT_SECRETS_URL" = "https://broker.staging.example"
test "$AGENT_SECRETS_MACHINE_IDENTITY" = "pod-fixture"
test "$1" = "issue"
printf 'Created STAGERUN-1: fixture\\n'
`
  );
  await chmod(cli, 0o700);
  const got = await launch(
    ["create", "--run-dir", join(dir, "run"), "--case", "credentials", "--spec-file", spec],
    {
      STAGING_RUN_TARGET: "staging",
      STAGING_RUN_DISPATCH_URL: "https://dispatch.staging.example",
      STAGING_RUN_PROJECT: "STAGERUN",
      STAGING_RUN_REPOSITORY: "example/fixture-staging-sandbox",
      STAGING_RUN_BROKER_URL: "https://broker.staging.example",
      STAGING_RUN_DISPATCH_BIN: cli,
      AGENT_SECRETS_MACHINE_IDENTITY: "pod-fixture",
      DISPATCH_TOKEN: "ignored",
      DISPATCH_TOKEN_FILE: "/ignored/token",
      DISPATCH_BROKER_TOKEN_FILE: "/ignored/broker-token",
      DISPATCH_BROKER_DPOP_KEY_FILE: "/ignored/broker-key",
    }
  );
  expect(got.code).toBe(0);
  expect(JSON.parse(got.stdout).issue).toBe("STAGERUN-1");
});

test("missing staging readers leave a diagnostic index but cannot authorize cleanup", async () => {
  const dir = await mkdtemp(join(tmpdir(), "staging-run-"));
  roots.push(dir);
  const title = "[staging-run evidence control]";
  const issue = "STAGERUN-1";
  const repo = "example/fixture-staging-sandbox";
  const manifest = {
    target: {
      mode: "staging",
      dispatch: "https://dispatch.staging.example",
      project: "STAGERUN",
      repo,
      github: "https://api.github.com",
    },
    issue,
    title,
    branches: [`legion/${issue}`],
    pulls: [7],
    captured: false,
  };
  await Bun.write(join(dir, "manifest.json"), JSON.stringify(manifest));
  const read = join(dir, "dispatch");
  await Bun.write(
    read,
    `#!/bin/sh
case "\${3:-}" in
  /api/v1/issues/STAGERUN-1) printf '%s\\n' '${JSON.stringify({ key: issue, title, project: "STAGERUN", repo, status: "backlog", last_seq: 1 })}';;
  /api/v1/issues/STAGERUN-1/steps) printf '{"issue":"STAGERUN-1","tasks":[]}\\n';;
  *) printf '[]\\n';;
esac
`
  );
  const gh = join(dir, "gh");
  const mutations = join(dir, "mutations");
  await Bun.write(
    gh,
    `#!/bin/sh
case "$*" in
  *" --method PATCH "*|*" --method DELETE "*) printf '%s\\n' "$*" >> "$GH_MUTATIONS";;
esac
case "$*" in
  *'/pulls/7') printf '%s\\n' '${JSON.stringify({ number: 7, state: "open", head: { ref: "legion/STAGERUN-1", repo: { full_name: repo } }, base: { repo: { full_name: repo } } })}';;
  *) printf '[]\\n';;
esac
`
  );
  await chmod(read, 0o700);
  await chmod(gh, 0o700);
  const setting = {
    STAGING_RUN_TARGET: "staging",
    STAGING_RUN_DISPATCH_URL: manifest.target.dispatch,
    STAGING_RUN_PROJECT: manifest.target.project,
    STAGING_RUN_REPOSITORY: repo,
    STAGING_RUN_BROKER_URL: "https://broker.staging.example",
    STAGING_RUN_DISPATCH_BIN: read,
    STAGING_RUN_TRANSCRIPT_READER: "",
    STAGING_RUN_CONTROLLER_READER: "",
    GH_MUTATIONS: mutations,
    PATH: `${dir}:${Bun.env.PATH ?? ""}`,
  };
  const capture = await launch(
    ["capture", "--run-dir", dir, "--label", "readers", "--session", "expected-session"],
    setting
  );
  expect(capture.code).toBe(1);
  const index = JSON.parse(await Bun.file(join(dir, "snapshots/readers/index.json")).text());
  expect(index.files).toContain("issue.json");
  expect(index.errors["controller-receipts.json"]).toContain("no authorized");
  expect(index.errors["sessions/expected-session.json"]).toContain("no authorized");
  const cleanup = await launch(["cleanup", "--run-dir", dir], setting);
  expect(cleanup.code).toBe(2);
  expect(await Bun.file(mutations).exists()).toBe(false);
  const tracked = JSON.parse(await Bun.file(join(dir, "manifest.json")).text());
  expect(tracked.branches).toEqual(manifest.branches);
  expect(tracked.pulls).toEqual([7]);
});

test.skipIf(!status)(
  "native scratch Dispatch and a test GitHub lifecycle: create, capture, and cleanup",
  async () => {
    const dir = await mkdtemp(join(tmpdir(), "staging-run-"));
    roots.push(dir);
    const git = (...args: string[]) =>
      Bun.spawnSync(["git", "-C", dir, ...args], {
        env: { ...process.env, GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null" },
      });
    for (const args of [
      ["init", "--initial-branch=main"],
      [
        "-c",
        "user.name=Fixture",
        "-c",
        "user.email=fixture@example.invalid",
        "commit",
        "--allow-empty",
        "-m",
        "Initial fixture",
      ],
      ["branch", "legion/OTHER-1"],
    ]) {
      expect(git(...args).exitCode).toBe(0);
    }
    let branch = "";
    let prState = "open";
    let laterState = "open";
    const external = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch(req) {
        const { pathname: path, searchParams } = new URL(req.url);
        const prefix = "/repos/example/fixture";
        if (path === prefix) return Response.json({ default_branch: "main" });
        const match = `${prefix}/git/matching-refs/heads/`;
        if (path.startsWith(match)) {
          const stem = decodeURIComponent(path.slice(match.length));
          const refs = git("for-each-ref", "--format=%(refname)", "refs/heads")
            .stdout.toString()
            .trim()
            .split("\n");
          return Response.json(
            refs.filter((ref) => ref.startsWith(`refs/heads/${stem}`)).map((ref) => ({ ref }))
          );
        }
        if (path === `${prefix}/pulls`) {
          const ref = searchParams.get("head");
          return Response.json(
            ref === `example:${branch}.later`
              ? [
                  {
                    number: 8,
                    state: laterState,
                    head: { ref: `${branch}.later`, repo: { full_name: "example/fixture" } },
                  },
                ]
              : []
          );
        }
        if (path === `${prefix}/pulls/8`) {
          if (req.method === "PATCH") laterState = "closed";
          return Response.json({
            number: 8,
            state: laterState,
            head: { ref: `${branch}.later`, repo: { full_name: "example/fixture" } },
            base: { repo: { full_name: "example/fixture" } },
          });
        }
        if (path === `${prefix}/pulls/7`) {
          if (req.method === "PATCH") prState = "closed";
          return Response.json({
            number: 7,
            state: prState,
            head: { ref: branch, repo: { full_name: "example/fixture" } },
            base: { repo: { full_name: "example/fixture" } },
          });
        }
        if ([`${prefix}/pulls/7/reviews`, `${prefix}/activity`].includes(path))
          return Response.json([]);
        const route = `${prefix}/git/${req.method === "DELETE" ? "refs" : "ref"}/heads/`;
        if (path.startsWith(route)) {
          const ref = `refs/heads/${decodeURIComponent(path.slice(route.length))}`;
          if (git("show-ref", "--verify", ref).exitCode !== 0)
            return new Response(null, { status: 404 });
          if (req.method === "DELETE")
            return new Response(null, {
              status: git("update-ref", "-d", ref).exitCode === 0 ? 204 : 500,
            });
          return Response.json({ ref });
        }
        return new Response(null, { status: 404 });
      },
    });
    try {
      const run = join(dir, "run");
      const spec = join(dir, "spec.md");
      const plan = join(dir, "plan.md");
      const verification = join(dir, "verification.md");
      await Bun.write(
        verification,
        "# Verification\n\nKeep the two input files in the joined change.\n"
      );
      await Bun.write(
        spec,
        "# Isolated lifecycle\n\nVerify setup and teardown without scoring a workflow.\n"
      );
      await Bun.write(
        plan,
        ':::plan_task{#left steps="implementer"}\nWrite the left fixture.\n:::\n\n:::plan_task{#right steps="implementer"}\nWrite the right fixture.\n:::\n\n:::plan_task{#joined needs="dispatch://{{ISSUE}}/artifact/plan-md#b-left dispatch://{{ISSUE}}/artifact/plan-md#b-right" steps="tester+reviewer acceptance:owner"}\nTest and review the combined work.\n:::\n'
      );
      const raw =
        ' { "outbox":9007199254740993, "event":{ "type" : "agent_end", "messages":[] } }\n';
      const native = join(dir, "native.json");
      await Bun.write(native, raw);
      const reader = join(dir, "read-native");
      await Bun.write(reader, `#!/bin/sh\nexec cat "$NATIVE_RECEIPT_FIXTURE"\n`);
      await chmod(reader, 0o700);
      const invoke = (command: string, ...args: string[]) =>
        launch([command, "--run-dir", run, ...args], {
          ...settings,
          STAGING_RUN_DISPATCH_URL: status ?? "",
          STAGING_RUN_CONTROLLER_READER: reader,
          STAGING_RUN_TRANSCRIPT_READER: reader,
          NATIVE_RECEIPT_FIXTURE: native,
          STAGING_RUN_GITHUB_URL: external.url.origin,
        });
      async function ok(command: string, ...args: string[]) {
        const result = await invoke(command, ...args);
        if (result.code !== 0) throw new Error(`${command}: ${result.stderr} ${result.stdout}`);
        return JSON.parse(result.stdout);
      }
      const { issue } = await ok(
        "create",
        "--case",
        "lifecycle",
        "--spec-file",
        spec,
        "--plan-file",
        plan,
        "--verification-file",
        verification
      );
      expect(issue).toMatch(/^STAGERUN-\d+$/);
      const childDir = join(dir, "child");
      const child = await launch(
        [
          "create",
          "--run-dir",
          childDir,
          "--case",
          "child",
          "--spec-file",
          spec,
          "--parent",
          issue,
        ],
        {
          ...settings,
          STAGING_RUN_DISPATCH_URL: status ?? "",
          STAGING_RUN_GITHUB_URL: external.url.origin,
        }
      );
      expect(child.code).toBe(0);
      const { issue: childKey } = JSON.parse(child.stdout);
      const actualChild = await fetch(`${status}/api/v1/issues/${childKey}`, {
        headers: { "X-Dispatch-User": "staging-run-probe" },
      });
      expect((await actualChild.json()).parent).toBe(issue);
      const cleanedChild = await launch(["cleanup", "--run-dir", childDir, "--abort"], {
        ...settings,
        STAGING_RUN_DISPATCH_URL: status ?? "",
        STAGING_RUN_GITHUB_URL: external.url.origin,
      });
      expect(cleanedChild.code).toBe(0);
      branch = `legion/${issue}`;
      expect(git("branch", branch).exitCode).toBe(0);
      expect((await invoke("track-branch", "--name", "legion/OTHER-1")).code).toBe(2);
      await ok("track-branch", "--name", branch);
      await ok("track-pr", "--number", "7");
      await ok("start");
      expect((await ok("watch", "--until", "todo", "--timeout", "2")).status).toBe("todo");
      expect((await ok("watch", "--until-event", "issue.updated", "--timeout", "2")).type).toBe(
        "issue.updated"
      );
      expect((await invoke("watch", "--until-plan", "--timeout", "1")).stderr).toContain(
        "selected plan"
      );
      expect((await invoke("cleanup")).code).toBe(2);
      const index = await ok("capture", "--label", "before", "--session", "native-fixture");
      for (const name of ["controller-receipts.json", "sessions/native-fixture.json"]) {
        expect(await Bun.file(join(run, "snapshots", "before", name)).text()).toBe(raw);
      }
      expect(index.files).toContain("steps.json");
      expect(index.files).toContain("results.txt");
      expect(index.files).toContain("results.json");
      expect(
        JSON.parse(await Bun.file(join(run, "snapshots", "before", "issue.json")).text())
          .verification_artifact_id
      ).toBeTruthy();
      expect(await Bun.file(join(run, "snapshots", "before", "plan.md")).text()).toContain(
        `dispatch://${issue}/artifact/plan-md#b-left`
      );
      expect(git("branch", `${branch}.later`).exitCode).toBe(0);
      expect(git("branch", `${branch}.later.join`).exitCode).toBe(0);
      expect((await ok("cleanup")).status).toBe("backlog");
      expect((await ok("cleanup")).status).toBe("backlog");
      expect(prState).toBe("closed");
      expect(laterState).toBe("closed");
      expect(
        git("for-each-ref", "--format=%(refname:short)", "refs/heads")
          .stdout.toString()
          .trim()
          .split("\n")
      ).toEqual(["legion/OTHER-1", "main"]);
      const stopped = await fetch(`${status}/api/v1/issues/${issue}`, {
        headers: { "X-Dispatch-User": "staging-run-probe" },
      });
      expect((await stopped.json()).status).toBe("backlog");
    } finally {
      external.stop();
    }
  },
  45_000
);

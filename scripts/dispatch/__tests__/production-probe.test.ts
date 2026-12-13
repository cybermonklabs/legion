import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync } from "node:fs";
import { chmod, copyFile, mkdir, readFile, symlink, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import { censusBun, censusChildEnvironment } from "./census-child-environment.ts";

// Every row here ends before the probe's database read: the rows that read a database run
// against a migrated one in packages/dispatch/e2e/probes/production-probe.test.ts.
const root = resolve(import.meta.dir, "../../..");
const source = join(root, "scripts/dispatch/production-probe.sh");
const makeDirectory = temporaryDirectories("production-probe");
const issue = "INFRA-8072";
const repository = "example/fixture";

type Json = Record<string, unknown>;

interface Fixture {
  readonly directory: string;
  readonly home: string;
  readonly path: string;
  readonly git: string;
  readonly remote: string;
  readonly pulls: string;
  readonly reader: string;
  readonly readerCalls: string;
  readonly script: string;
  readonly base: string;
  readonly merge: string;
  readonly fleet: string;
  readonly divergent: string;
}

async function spawn(command: string[], cwd: string, env: Record<string, string | undefined>) {
  const child = Bun.spawn(command, { cwd, env, stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout, stderr };
}

async function executable(path: string, text: string): Promise<void> {
  await writeFile(path, text);
  await chmod(path, 0o755);
}

async function fixture(): Promise<Fixture> {
  const directory = makeDirectory();
  const home = join(directory, "home");
  const vcs = versionControlEnvironment(home);
  const bin = join(directory, "bin");
  await mkdir(bin);
  const git = await gitBinary(directory);
  await symlink(git, join(bin, "git"));
  await symlink(censusBun, join(bin, "bun"));
  await executable(
    join(bin, "gh"),
    `#!/bin/sh
case "$1 $2" in
  "api repos/${repository}/pulls/"*)
    file="$GH_STUB_PULLS/\${2##*/}.json"
    if [ -f "$file" ]; then exec cat "$file"; fi
    ;;
esac
echo "gh stub: no answer for $*" >&2
exit 1
`
  );
  const remote = join(directory, "remote");
  await mkdir(remote);
  const env = { ...vcs, PATH: process.env.PATH ?? "" };
  const run = async (...args: string[]) => {
    const result = await spawn(
      [git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", ...args],
      remote,
      env
    );
    if (result.code !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.trim();
  };
  const commit = async (message: string) => {
    await run("-c", "commit.gpgsign=false", "commit", "--quiet", "--allow-empty", "-m", message);
    return await run("rev-parse", "HEAD");
  };
  await run("init", "--quiet", "--initial-branch=main");
  const base = await commit("base");
  const merge = await commit("required merge");
  const fleet = await commit("serving build");
  await run("checkout", "--quiet", "-b", "divergent", base);
  const divergent = await commit("divergent build");
  await run("checkout", "--quiet", "main");
  for (const [older, newer] of [
    [merge, divergent],
    [divergent, merge],
  ]) {
    const ancestry = await spawn([git, "merge-base", "--is-ancestor", older, newer], remote, env);
    expect(ancestry.code, "the two builds must be valid histories that neither holds").toBe(1);
  }
  const pulls = join(directory, "pulls");
  await mkdir(pulls);
  const readerCalls = join(directory, "reader-calls");
  const reader = join(directory, "reader");
  await executable(reader, `#!/bin/sh\nprintf 'called\\n' >> "${readerCalls}"\nexit 1\n`);
  await mkdir(join(directory, "tmp"));
  const script = join(directory, "production-probe.sh");
  await copyFile(source, script);
  const [copied, published] = await Promise.all(
    [script, source].map(async (path) =>
      createHash("sha256")
        .update(await readFile(path))
        .digest("hex")
    )
  );
  expect(copied).toBe(published);
  return {
    directory,
    home,
    path: `${bin}:${process.env.PATH ?? ""}`,
    git,
    remote,
    pulls,
    reader,
    readerCalls,
    script,
    base,
    merge,
    fleet,
    divergent,
  };
}

interface Dispatch {
  detail: Json;
  results: Json;
  health: Json;
}

function dispatchFor(f: Fixture): Dispatch {
  return {
    detail: {
      key: issue,
      resolved_repo: repository,
      external_links: [{ kind: "pull_request", url: `https://github.com/${repository}/pull/1` }],
    },
    results: {
      issue,
      checks: [
        {
          block_id: "c-production",
          compared_with: [{ kind: "branch", branch: "main", merge_commit: f.merge }],
        },
      ],
    },
    health: { ok: true, commit: f.fleet, fleet_commit: f.fleet, schema_version: 20261210183001 },
  };
}

async function pull(f: Fixture, number: number, answer: Json): Promise<void> {
  await writeFile(
    join(f.pulls, `${number}.json`),
    JSON.stringify({ number, base: { repo: { full_name: repository } }, ...answer })
  );
}

async function merged(f: Fixture, number: number, commit: string): Promise<void> {
  await pull(f, number, { state: "closed", merged: true, merge_commit_sha: commit });
}

async function probe(
  f: Fixture,
  dispatch: Dispatch,
  overrides: Record<string, string> = {},
  args: string[] = ["--issue", issue],
  omit: string[] = []
) {
  const routes: Record<string, () => Json> = {
    "/healthz": () => dispatch.health,
    [`/api/v1/issues/${issue}`]: () => dispatch.detail,
    [`/api/v1/issues/${issue}/results`]: () => dispatch.results,
  };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const route = routes[url.pathname];
      if (route === undefined) return Response.json({ error: "not found" }, { status: 404 });
      if (
        url.pathname !== "/healthz" &&
        request.headers.get("authorization") !== "Bearer fixture-token"
      ) {
        return Response.json({ error: "unauthenticated" }, { status: 401 });
      }
      return Response.json(route());
    },
  });
  try {
    const env = censusChildEnvironment(f.home, {
      PATH: f.path,
      TMPDIR: join(f.directory, "tmp"),
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
      DISPATCH_TOKEN: "fixture-token",
      GH_STUB_PULLS: f.pulls,
    });
    for (const name of Object.keys(env)) {
      if (name.startsWith("PRODUCTION_PROBE_")) delete env[name];
    }
    Object.assign(env, {
      PRODUCTION_PROBE_REMOTE: f.remote,
      PRODUCTION_PROBE_DB_READER: f.reader,
      PRODUCTION_PROBE_DB_USER: "fixture_reader",
      ...overrides,
    });
    for (const name of omit) delete env[name];
    const result = await spawn(["bash", f.script, ...args], root, env);
    let report: Json;
    try {
      report = JSON.parse(result.stdout);
    } catch {
      throw new Error(`the probe printed no JSON report:\n${result.stdout}\n${result.stderr}`);
    }
    return { code: result.code, report };
  } finally {
    server.stop(true);
  }
}

function codes(report: Json): string[] {
  return (report.reasons as { code: string }[]).map((item) => item.code);
}

describe("the probe's Git gate runs before any database read", () => {
  test("a fleet on a history that cannot hold the merge fails", async () => {
    const f = await fixture();
    await merged(f, 1, f.merge);
    const dispatch = dispatchFor(f);
    dispatch.health = { ...dispatch.health, commit: f.divergent, fleet_commit: f.divergent };
    const { code, report } = await probe(f, dispatch);
    expect(code).toBe(1);
    expect(report.status).toBe("fail");
    expect(report.ancestry).toEqual([
      { required: f.merge, fleet: f.divergent, relation: "divergent-history" },
    ]);
    expect(existsSync(f.readerCalls)).toBe(false);
  });

  test("a fleet older than the merge is pending", async () => {
    const f = await fixture();
    await merged(f, 1, f.merge);
    const dispatch = dispatchFor(f);
    dispatch.health = { ...dispatch.health, commit: f.base, fleet_commit: f.base };
    const { code, report } = await probe(f, dispatch);
    expect(code).toBe(3);
    expect(codes(report)).toEqual(["older-serving"]);
    expect(report.next_action).toBeString();
    expect(existsSync(f.readerCalls)).toBe(false);
  });

  test("a fetch that fails could not run", async () => {
    const f = await fixture();
    await merged(f, 1, f.merge);
    const { code, report } = await probe(f, dispatchFor(f), {
      PRODUCTION_PROBE_REMOTE: join(f.directory, "no-such-remote"),
    });
    expect(code).toBe(2);
    expect(codes(report)).toEqual(["git-fetch"]);
    expect(existsSync(f.readerCalls)).toBe(false);
  });

  test("a merge Dispatch names for the check is required beside the pull requests' merges", async () => {
    const f = await fixture();
    await merged(f, 1, f.merge);
    const dispatch = dispatchFor(f);
    dispatch.results = {
      issue,
      checks: [
        {
          block_id: "c-production",
          compared_with: [{ kind: "branch", branch: "main", merge_commit: f.divergent }],
        },
      ],
    };
    const { code, report } = await probe(f, dispatch);
    expect(code).toBe(1);
    expect(report.required_merges).toEqual([f.merge, f.divergent].sort());
    expect(codes(report)).toEqual(["divergent-history"]);
    expect(existsSync(f.readerCalls)).toBe(false);
  });

  test("an open pull request is pending, and a closed one that never merged is listed", async () => {
    const f = await fixture();
    await merged(f, 1, f.merge);
    await pull(f, 2, { state: "open", merged: false, merge_commit_sha: null });
    await pull(f, 3, { state: "closed", merged: false, merge_commit_sha: null });
    const dispatch = dispatchFor(f);
    dispatch.detail = {
      ...dispatch.detail,
      external_links: [1, 2, 3].map((number) => ({
        kind: "pull_request",
        url: `https://github.com/${repository}/pull/${number}`,
      })),
    };
    const { code, report } = await probe(f, dispatch);
    expect(code).toBe(3);
    expect(codes(report)).toEqual(["not-merged"]);
    expect(report.pull_requests).toEqual([
      { number: 1, state: "merged", merge_commit_sha: f.merge },
      { number: 2, state: "open" },
      { number: 3, state: "closed-unmerged" },
    ]);
    expect(existsSync(f.readerCalls)).toBe(false);
  });

  test("a fleet that holds every merge reaches the approved reader once", async () => {
    const f = await fixture();
    await merged(f, 1, f.merge);
    const { code, report } = await probe(f, dispatchFor(f));
    expect(code).toBe(2);
    expect(codes(report)).toEqual(["database-read"]);
    expect(report.ancestry).toEqual([{ required: f.merge, fleet: f.fleet, relation: "contains" }]);
    expect(await readFile(f.readerCalls, "utf8")).toBe("called\n");
  });
});

describe("input the probe cannot use could not run", () => {
  const rows: {
    name: string;
    code: string;
    change?: (f: Fixture, dispatch: Dispatch) => Promise<void> | void;
    args?: (f: Fixture) => string[];
    overrides?: (f: Fixture) => Record<string, string>;
    omit?: string[];
  }[] = [
    {
      name: "an argument other than --issue",
      code: "invalid-input",
      args: () => ["--issue", issue, "--boundary", "10"],
    },
    { name: "a key that is not an issue key", code: "invalid-input", args: () => ["--issue", "infra-1"] },
    {
      name: "a fleet commit that is not a full SHA",
      code: "invalid-input",
      change: (_, dispatch) => {
        dispatch.health = { ...dispatch.health, fleet_commit: "abc123" };
      },
    },
    {
      name: "an issue that links no pull request of its repository",
      code: "no-linked-pull-request",
      change: (_, dispatch) => {
        dispatch.detail = {
          ...dispatch.detail,
          external_links: [{ kind: "pull_request", url: "https://github.com/other/fixture/pull/1" }],
        };
      },
    },
    {
      name: "an issue with no repository",
      code: "no-repository",
      change: (_, dispatch) => {
        dispatch.detail = { ...dispatch.detail, resolved_repo: null };
      },
    },
    {
      name: "a Verification document with no c-production check",
      code: "no-production-check",
      change: (_, dispatch) => {
        dispatch.results = { issue, checks: [] };
      },
    },
    {
      name: "a pull request GitHub does not answer",
      code: "pull-request-read",
      change: (_, dispatch) => {
        dispatch.detail = {
          ...dispatch.detail,
          external_links: [{ kind: "pull_request", url: `https://github.com/${repository}/pull/9` }],
        };
      },
    },
    {
      name: "no remote to fetch from",
      code: "missing-configuration",
      omit: ["PRODUCTION_PROBE_REMOTE"],
    },
    {
      name: "a recorded boundary whose S0 is no sequence",
      code: "invalid-input",
      overrides: (f) => ({ PRODUCTION_PROBE_BOUNDARY: join(f.directory, "boundary.json") }),
      change: async (f) => {
        await writeFile(
          join(f.directory, "boundary.json"),
          JSON.stringify({
            issue,
            database: "dispatch",
            S0: "-1",
            observed_at: "2026-12-13T00:00:00Z",
            recorded_in: `dispatch://${issue}/boundary`,
            initial_old_processes: [],
            initial_process_census_complete: true,
          })
        );
      },
    },
    {
      name: "no approved reader",
      code: "missing-configuration",
      omit: ["PRODUCTION_PROBE_DB_READER"],
    },
  ];
  for (const row of rows) {
    test(row.name, async () => {
      const f = await fixture();
      await merged(f, 1, f.merge);
      const dispatch = dispatchFor(f);
      await row.change?.(f, dispatch);
      const { code, report } = await probe(
        f,
        dispatch,
        row.overrides?.(f) ?? {},
        row.args?.(f) ?? ["--issue", issue],
        row.omit ?? []
      );
      expect(code).toBe(2);
      expect(report.status).toBe("could-not-run");
      expect(codes(report)).toContain(row.code);
      expect(existsSync(f.readerCalls)).toBe(false);
    });
  }
});

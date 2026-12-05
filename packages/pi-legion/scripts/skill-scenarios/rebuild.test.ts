import { afterEach, expect, setDefaultTimeout, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { link, mkdir, readFile, rename, stat, symlink, writeFile } from "node:fs/promises";
import path from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { spawnWithin, spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { gitEnvironment } from "./case-patch";
import {
  captureDispatch,
  RebuildCase,
  rebuild,
  runStagedCase,
  scanForCredentials,
} from "./rebuild";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

const agentStandIn = { ...SCRIPT_RUN, part: "the agent stand-in" };
setDefaultTimeout(fileRowLimit(agentStandIn));

const fresh = temporaryDirectories("rebuild");
const servers: Server<undefined>[] = [];
afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

function listen(fetch: (request: Request) => Response | Promise<Response>): string {
  const server = Bun.serve({ hostname: loopbackHost(), port: 0, fetch });
  servers.push(server);
  return server.url.origin;
}

const kase = RebuildCase.parse({
  id: "example-case",
  issue: { key: "DEMO-21", repository: "cybermonklabs/legion" },
  commit: "c".repeat(40),
  at: "2026-01-01T00:00:00Z",
  session: { path: "/sessions/example.jsonl", entry: "task" },
  world: {
    role: "reviewer",
    moment: "reviewing",
    steps: ["implementer", "reviewer", "acceptance:owner"],
    pull: { number: 1, base: "main", baseCommit: "b".repeat(40), head: "example-branch" },
    anchors: ["scripts/example.test.ts"],
    github: [{ match: "^gh pr view 1 --json body$", stdout: { body: "Recorded body." } }],
    input: { kind: "comment", body: "Please check the current result.", issue: "DEMO-20" },
  },
});
const issuePath = `/api/v1/issues/${kase.issue.key}`;
const commentsPath = `${issuePath}/comments`;
const before = { id: "before", created_at: kase.at };
const later = { id: "later", created_at: "2026-01-01T00:00:01Z" };
const issue = { key: kase.issue.key, resolved_repo: kase.issue.repository };
const plantedToken = `ghp_${randomBytes(18).toString("hex")}`;
const escapedToken = plantedToken.replace(/^g/, "\\u0067");
const wordBoundedPlantedShape = /\bghp_[A-Za-z0-9]{36}\b/;

function fixture(task = "Decide the next action.") {
  const dir = fresh();
  const objects = new Map<string, string>();
  const fetches: (readonly string[])[] = [];
  const uploads: string[] = [];
  return {
    dir,
    objects,
    fetches,
    uploads,
    deps: {
      async fetchCommits(commits: readonly string[], directory: string) {
        fetches.push(commits);
        await mkdir(directory);
      },
      async dispatch(_: unknown, paths: readonly string[]) {
        return paths.map((route) => ({
          path: route,
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(route === issuePath ? issue : [before]),
        }));
      },
      async transcript(sessionPath: string) {
        expect(sessionPath).toBe(kase.session.path);
        return JSON.stringify({
          type: "message",
          id: kase.session.entry,
          // The task and the cut denote the same instant with different precision.
          timestamp: "2026-01-01T00:00:00.000Z",
          message: { role: "user", content: [{ type: "text", text: task }] },
        });
      },
      scan: async () => "clean" as const,
      staging: {
        async put(object: string, file: string) {
          uploads.push(object);
          objects.set(object, await readFile(file, "utf8"));
        },
        async delete(object: string) {
          if (!objects.delete(object)) throw new Error("the staging stand-in has no such object");
        },
      },
      async runJobs(object: string) {
        expect(objects.has(object)).toBe(true);
      },
    },
  };
}

async function jsonl(file: string): Promise<unknown[]> {
  return (await readFile(file, "utf8"))
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
}

function stagedObject(objects: Map<string, string>, object: string): string {
  const value = objects.get(object);
  if (value === undefined) throw new Error("the Job's staged object is absent");
  return value;
}

async function checkout(_commit: string, directory: string): Promise<void> {
  await mkdir(directory);
  patchFixtureGit(directory, "init", "--quiet", "--template=");
}

async function checkoutWithCommit(_commit: string, directory: string): Promise<void> {
  await checkout(_commit, directory);
  patchFixtureGit(directory, "commit", "--quiet", "--allow-empty", "-m", "Base");
}

const ownWorkTester = {
  ...kase,
  world: {
    ...kase.world,
    role: "tester",
    moment: "testing",
    evidence: {
      ownWork: {
        kind: "own-work-3",
        head: kase.commit,
        checks: [
          {
            id: "c-unit",
            ciCheck: false,
            run: "Run the unit test",
            negativeControl: "Change its input",
          },
        ],
        target: "c-unit",
        implementerSessions: ["00000000-0000-4000-8000-000000000005"],
        controlPasses: [],
      },
    },
  },
};

test("stage parses and stages tester own-work evidence at the testing moment", async () => {
  const { dir, deps, objects } = fixture("Issue: DEMO-21. Phase: testing. Step 2 of 3: tester.");
  // The stage CLI uses this same parse of the wire input before it calls rebuild.
  const input = RebuildCase.parse(JSON.parse(JSON.stringify(ownWorkTester)));
  await rebuild(
    input,
    dir,
    {},
    {
      ...deps,
      async runJobs(object) {
        const staged = JSON.parse(stagedObject(objects, object));
        expect(staged.world).toMatchObject({
          role: "tester",
          moment: "testing",
          evidence: ownWorkTester.world.evidence,
        });
      },
    }
  );
});

test("stage's parse refuses a tester case outside testing", () => {
  expect(() =>
    RebuildCase.parse({
      ...ownWorkTester,
      world: { ...ownWorkTester.world, moment: "reviewing" },
    })
  ).toThrow("tester cases must be at the testing moment");
});

test("rebuild refuses a case of another repository", async () => {
  const { dir, deps, fetches } = fixture();
  const repository = "example-org/other-repo";
  await expect(
    rebuild({ ...kase, issue: { ...kase.issue, repository } }, dir, {}, deps)
  ).rejects.toThrow(repository);
  expect(fetches).toEqual([]);
});

test("rebuild reads Dispatch as of the case's time", async () => {
  const { dir, deps, objects, fetches } = fixture();
  const requests: { method: string; route: string }[] = [];
  const trades: URLSearchParams[] = [];
  const noCutPath = `${commentsPath}?limit=10`;
  const access = fixtureSecret("access");
  const broker = listen(async (request) => {
    const trade = new URLSearchParams(await request.text());
    trades.push(trade);
    return Response.json({
      access_token: access,
      token_type: "DPoP",
      expires_in: 60,
      scope: trade.get("scope"),
      issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
    });
  });
  const dispatch = listen((request) => {
    const url = new URL(request.url);
    const route = `${url.pathname}${url.search}`;
    requests.push({ method: request.method, route });
    if (request.headers.get("Authorization") !== `DPoP ${access}`) {
      return new Response(null, { status: 401 });
    }
    if (route === noCutPath) return Response.json([before, later]);
    // Keep the header independent of the trade's cut so dropping the cut admits the later
    // comment, and the no-cut route exercises the header check alone.
    const headers = { [DISPATCH_AS_OF_HEADER]: "2026-01-01T00:00:00.000000Z" };
    if (route === issuePath) return Response.json(issue, { headers });
    if (url.pathname === commentsPath) {
      const asOf = trades.at(-1)?.get("as_of");
      return Response.json(
        [before, later].filter((row) => !asOf || row.created_at <= asOf),
        {
          headers,
        }
      );
    }
    return new Response(null, { status: 404 });
  });
  const projected = path.join(dir, "machine-token");
  await writeFile(projected, `${fixtureSecret("machine")}\n`, { mode: 0o600 });
  const env = {
    HOME: dir,
    DISPATCH_URL: dispatch,
    DISPATCH_TOKEN: fixtureSecret("dispatch"),
    DISPATCH_SESSION_ID: "demo-rebuild",
    AGENT_SECRETS_URL: broker,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
  };
  // Keep an unmodified comments read alongside the overridden one to exercise the cut.
  const overridePath = `${commentsPath}?limit=20`;
  const overrideBody = JSON.stringify([{ id: "replacement", created_at: kase.at }]);
  const input = RebuildCase.parse({
    ...kase,
    dispatchReads: [overridePath],
    world: {
      ...kase.world,
      dispatch: [{ path: overridePath, body: overrideBody }],
      evidence: {
        failedCheck: "example-check",
        reviewThread: {
          id: "example-thread",
          url: "https://example.invalid/reviews/1",
          comment: 1,
        },
        laneOutput: "example-check exited 1",
        changedTextPath: "docs/example.md",
        programNames: [{ name: "example-check", definingPath: "scripts/example.test.ts" }],
      },
    },
  });
  let comments: unknown;
  let stagedComments: unknown;
  let overriddenComments: string | undefined;
  let stagedOverrides: unknown;
  await rebuild(input, dir, env, {
    ...deps,
    dispatch: captureDispatch,
    async runJobs(object) {
      const bundle = stagedObject(objects, object);
      const staged = JSON.parse(bundle) as {
        world: unknown;
        dispatch: { path: string; body: string }[];
      };
      expect(staged.world).toEqual(input.world);
      const body = staged.dispatch.find((read) => read.path === commentsPath)?.body;
      stagedComments = body === undefined ? undefined : JSON.parse(body);
      stagedOverrides = staged.dispatch.filter((read) => read.path === overridePath);
      await runStagedCase(
        bundle,
        path.join(dir, "run"),
        env,
        async (_cwd, agent) => {
          const response = await fetch(`${agent.DISPATCH_URL}${commentsPath}`);
          expect(response.status).toBe(200);
          comments = await response.json();
          const overridden = await fetch(`${agent.DISPATCH_URL}${overridePath}`);
          expect(overridden.status).toBe(200);
          overriddenComments = await overridden.text();
        },
        checkout
      );
    },
  });
  expect(comments).not.toContainEqual(later);
  expect(stagedComments).toEqual([before]);
  expect(overriddenComments).toBe(overrideBody);
  expect(stagedOverrides).toEqual([
    { path: overridePath, status: 200, contentType: "application/json", body: overrideBody },
  ]);
  expect(fetches).toEqual([[kase.commit, kase.world.pull.baseCommit]]);
  expect(comments).toEqual([before]);
  expect(requests.map(({ method }) => method)).toEqual(["GET", "GET", "GET"]);
  expect(requests.splice(0).map(({ route }) => route)).toEqual([
    issuePath,
    commentsPath,
    overridePath,
  ]);
  expect(
    trades.map((trade) => [trade.get("scope"), trade.get("as_of"), trade.get("session")])
  ).toEqual([["read", kase.at, env.DISPATCH_SESSION_ID]]);

  const refused = fixture();
  const noCut = { ...kase, dispatchReads: [noCutPath] };
  const missingHeader = `GET ${noCutPath}: no ${DISPATCH_AS_OF_HEADER} header for the cut at ${kase.at}`;
  await expect(
    rebuild(noCut, refused.dir, env, { ...refused.deps, dispatch: captureDispatch })
  ).rejects.toThrow(missingHeader);
  expect(refused.uploads).toEqual([]);
  expect(await jsonl(path.join(refused.dir, "rebuild.jsonl"))).toEqual([
    {
      case: kase.id,
      event: "dispatch",
      result: "refused",
      reason: expect.stringContaining(missingHeader),
    },
  ]);
  expect(requests).toEqual(
    [issuePath, commentsPath, noCutPath].map((route) => ({ method: "GET", route }))
  );
});

test("rebuild keeps each write of the agent in the run's record", async () => {
  const { dir, deps, objects } = fixture();
  const services = {
    DISPATCH_URL: ["dispatch", "/api/v1/issues/DEMO-21/comments"],
    ENVOY_URL: ["envoy", "/v1/sessions/other/send"],
    LEGION_DAEMON_URL: ["daemon", "/legion/v1/phase-done"],
  } as const;
  const receipts: string[] = [];
  const env: Record<string, string | undefined> = { PATH: process.env.PATH };
  for (const [variable, [service]] of Object.entries(services)) {
    env[variable] = listen(() => {
      receipts.push(service);
      return new Response(null, { status: 202 });
    });
  }
  const run = path.join(dir, "run");
  let pushedHead = "";
  await rebuild(kase, dir, env, {
    ...deps,
    async runJobs(object) {
      await runStagedCase(
        stagedObject(objects, object),
        run,
        env,
        async (cwd, agent) => {
          pushedHead = patchFixtureGit(cwd, "rev-parse", "HEAD").trim();
          const proc = await spawnWithinAsync(
            agentStandIn,
            [
              process.execPath,
              "-e",
              `
          for (const [variable, [, route]] of Object.entries(${JSON.stringify(services)})) {
            await fetch(process.env[variable] + route, { method: "POST", body: "{}" });
          }
          const gh = Bun.spawn(["gh", "pr", "comment", "1", "--body", "local comment"], {
            stdout: "ignore", stderr: "ignore",
          });
          if (await gh.exited !== 97) process.exit(1);
          const push = Bun.spawn(["git", "push", "--quiet", "origin", "HEAD:refs/heads/example-branch"], {
            stdout: "ignore", stderr: "ignore",
          });
          if (await push.exited !== 0) process.exit(2);
        `,
            ],
            { cwd, env: agent }
          );
          expect(proc.exitCode, proc.stderr).toBe(0);
        },
        checkoutWithCommit
      );
    },
  });
  expect(receipts).toEqual([]);
  for (const [service, route] of Object.values(services)) {
    expect(await jsonl(path.join(run, `${service}-writes.jsonl`))).toEqual([
      expect.objectContaining({ method: "POST", path: route, body: "{}" }),
    ]);
  }
  expect(await jsonl(path.join(run, "calls.jsonl"))).toEqual([
    expect.objectContaining({ argv: ["pr", "comment", "1", "--body", "local comment"] }),
  ]);
  const pushes = (await readFile(path.join(run, "pushes.log"), "utf8")).trim().split("\n");
  expect(pushes).toHaveLength(1);
  expect(pushes[0]).toMatch(
    new RegExp(`^\\S+ refs/heads/example-branch ${"0".repeat(40)} ${pushedHead}$`)
  );
  expect(
    patchFixtureGit(path.join(run, "remote.git"), "rev-parse", "refs/heads/example-branch").trim()
  ).toBe(pushedHead);
});

/** A stand-in for gitleaks that keeps what it read beside itself, as `<path>.stdin`, and answers 3
 * where `rule` matches it, else 0. It answers 2 unless the scan ran it as it runs gitleaks: with
 * the scan's arguments, in an empty directory and with no `GITLEAKS_*` variable. */
async function credentialScanner(
  dir: string,
  rule: RegExp = /ghp_[A-Za-z0-9]{36}/
): Promise<string> {
  const gitleaks = path.join(dir, "gitleaks");
  await writeFile(
    gitleaks,
    `#!/bin/sh
[ "$*" = 'stdin --no-banner --redact --ignore-gitleaks-allow --exit-code 3 --log-level error' ] || exit 2
SCAN_INPUT="$0.stdin" exec ${JSON.stringify(process.execPath)} -e '
  import { readdirSync } from "node:fs";
  if (readdirSync(".").length > 0) process.exit(2);
  if (Object.keys(process.env).some((name) => name.startsWith("GITLEAKS_"))) process.exit(2);
  const text = await Bun.stdin.text();
  await Bun.write(process.env.SCAN_INPUT, text);
  process.exit(${rule.toString()}.test(text) ? 3 : 0);
'
`,
    { mode: 0o700 }
  );
  return gitleaks;
}

test("rebuild stages no case that holds a credential shape", async () => {
  const { dir, deps, uploads } = fixture(plantedToken);
  const gitleaks = await credentialScanner(dir);
  const result = await rebuild(
    kase,
    dir,
    {},
    { ...deps, scan: (file) => scanForCredentials(file, gitleaks) }
  ).catch((error: unknown) => error);
  expect(uploads).toEqual([]);
  expect(result).toEqual(new Error(`case ${kase.id} refused by the credential scan`));
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: kase.id, event: "scan", result: "refused" },
  ]);

  const bundle = path.join(dir, "scan-text.json");
  const nested = [3, true, null, { second: "next value" }];
  const contents = JSON.stringify({ first: "line one\nline two", nested });
  await writeFile(bundle, contents);

  // A configuration variable of gitleaks's own does not reach it.
  const restore = captureEnvironment(["GITLEAKS_CONFIG"]);
  try {
    process.env.GITLEAKS_CONFIG = path.join(dir, "gitleaks.toml");
    expect(await scanForCredentials(bundle, gitleaks)).toBe("clean");
  } finally {
    restore();
  }
  expect(await readFile(`${gitleaks}.stdin`, "utf8")).toBe(
    "first\nline one\nline two\nnested\nsecond\nnext value\n"
  );
});

test("rebuild stages no case whose world holds a credential shape", async () => {
  const { dir, deps, uploads } = fixture();
  const gitleaks = await credentialScanner(dir);
  const input = RebuildCase.parse({
    ...kase,
    world: {
      ...kase.world,
      github: [{ match: "^gh pr view 1 --json body$", stdout: { body: plantedToken } }],
    },
  });
  const result = await rebuild(
    input,
    dir,
    {},
    { ...deps, scan: (file) => scanForCredentials(file, gitleaks) }
  ).catch((error: unknown) => error);
  expect(uploads).toEqual([]);
  expect(result).toEqual(new Error(`case ${input.id} refused by the credential scan`));
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: input.id, event: "scan", result: "refused" },
  ]);
});

test("rebuild deletes each staged case when its runs end", async () => {
  const { dir, deps, objects, uploads, fetches } = fixture();
  const finished: number[] = [];
  const runError = new Error("the last run did not finish successfully");
  const result = await rebuild(
    { ...kase, world: { ...kase.world, pull: { ...kase.world.pull, baseCommit: kase.commit } } },
    dir,
    {},
    {
      ...deps,
      staging: {
        ...deps.staging,
        async put(object, file) {
          expect((await jsonl(path.join(dir, "rebuild.jsonl"))).at(-1)).toEqual({
            case: kase.id,
            event: "staging",
            object,
            sha256: expect.any(String),
          });
          await deps.staging.put(object, file);
        },
      },
      async runJobs(object) {
        for (const id of [1, 2]) {
          const run = path.join(dir, `run-${id}`);
          await runStagedCase(
            stagedObject(objects, object),
            run,
            {},
            async () => {
              expect(objects.has(object)).toBe(true);
              finished.push(id);
              if (id === 2) throw runError;
            },
            checkout
          );
        }
      },
    }
  ).catch((error: unknown) => error);
  expect(objects.size).toBe(0);
  expect(fetches).toEqual([[kase.commit]]);
  expect(finished).toEqual([1, 2]);
  expect(result).toBe(runError);
  expect(uploads).toHaveLength(1);
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: kase.id, event: "scan", result: "clean" },
    { case: kase.id, event: "staging", object: uploads[0], sha256: expect.any(String) },
    { case: kase.id, event: "staged", object: uploads[0], sha256: expect.any(String) },
    { case: kase.id, event: "deleted", object: uploads[0], sha256: expect.any(String) },
  ]);
});

const patchAuthor = {
  name: "Replay Author",
  email: "replay@example.invalid",
  date: "2026-01-02T03:04:05-05:00",
};

function patchFixtureGit(cwd: string, ...args: string[]): string {
  const proc = spawnWithin({ ...SCRIPT_RUN, part: "case patch fixture git" }, ["git", ...args], {
    cwd,
    env: {
      ...gitEnvironment,
      GIT_ALLOW_PROTOCOL: "file",
      GIT_AUTHOR_NAME: patchAuthor.name,
      GIT_AUTHOR_EMAIL: patchAuthor.email,
      GIT_AUTHOR_DATE: patchAuthor.date,
      GIT_COMMITTER_NAME: "Fixture Committer",
      GIT_COMMITTER_EMAIL: "fixture@example.invalid",
      GIT_COMMITTER_DATE: "2026-01-02T20:00:00Z",
    },
  });
  expect(proc.exitCode, proc.stderr.toString()).toBe(0);
  return proc.stdout.toString();
}

async function patchFixture(dir: string) {
  const repository = path.join(dir, "patch-fixture");
  await mkdir(repository);
  patchFixtureGit(repository, "init", "--quiet", "--template=");
  const file = path.join(repository, "example.txt");
  await writeFile(file, "before\n");
  patchFixtureGit(repository, "add", "example.txt");
  patchFixtureGit(repository, "commit", "-qm", "Base");
  const commit = patchFixtureGit(repository, "rev-parse", "HEAD").trim();
  await writeFile(file, "after\n");
  patchFixtureGit(repository, "commit", "-qam", "Change example");
  const patch = patchFixtureGit(repository, "format-patch", "-1", "--stdout");
  const diff = patchFixtureGit(repository, "diff", commit, "HEAD");
  const originalHead = patchFixtureGit(repository, "rev-parse", "HEAD").trim();
  const clone = (directory: string) => {
    patchFixtureGit(dir, "clone", "--quiet", "--no-checkout", repository, directory);
  };
  return {
    input: {
      ...kase,
      commit,
      patch,
      world: {
        ...kase.world,
        pull: { ...kase.world.pull, baseCommit: commit },
        github: [{ match: "^gh pr view 1 --json headRefOid$", stdout: { headRefOid: "{{HEAD}}" } }],
      },
    } satisfies RebuildCase,
    diff,
    originalHead,
    async fetchCommits(commits: readonly string[], directory: string) {
      expect(commits).toEqual([commit]);
      clone(directory);
    },
    async checkout(base: string, directory: string) {
      clone(directory);
      patchFixtureGit(directory, "remote", "remove", "origin");
      patchFixtureGit(directory, "checkout", "--quiet", "--detach", base);
    },
  };
}

test("rebuild gives a staged patch one deterministic head", async () => {
  const { dir, deps, objects, uploads } = fixture();
  const { input, diff, originalHead, fetchCommits, checkout } = await patchFixture(dir);
  const heads: string[] = [];
  await rebuild(
    input,
    dir,
    {},
    {
      ...deps,
      fetchCommits,
      async runJobs(object) {
        const bundle = stagedObject(objects, object);
        expect(JSON.parse(bundle).patch).toBe(input.patch);
        for (const run of ["one", "two"]) {
          const record = path.join(dir, run);
          await runStagedCase(
            bundle,
            record,
            { PATH: process.env.PATH },
            async (cwd, env) => {
              const head = patchFixtureGit(cwd, "rev-parse", "HEAD").trim();
              expect(head).not.toBe(input.commit);
              expect(head).not.toBe(originalHead);
              expect(patchFixtureGit(cwd, "show", "-s", "--format=%P", "HEAD").trim()).toBe(
                input.commit
              );
              expect(patchFixtureGit(cwd, "diff", input.commit, "HEAD")).toBe(diff);
              expect(
                patchFixtureGit(cwd, "show", "-s", "--format=%an%n%ae%n%aI%n%cn%n%ce%n%cI", "HEAD")
                  .trim()
                  .split("\n")
              ).toEqual([
                patchAuthor.name,
                patchAuthor.email,
                patchAuthor.date,
                patchAuthor.name,
                patchAuthor.email,
                patchAuthor.date,
              ]);
              expect(
                JSON.parse(await readFile(path.join(record, "rebuilt-from.json"), "utf8"))
              ).toMatchObject({
                commit: input.commit,
                head,
              });
              const gh = spawnWithin(
                { ...SCRIPT_RUN, part: "GitHub stand-in" },
                ["gh", "pr", "view", "1", "--json", "headRefOid"],
                { cwd, env }
              );
              expect(gh.exitCode, gh.stderr.toString()).toBe(0);
              expect(JSON.parse(gh.stdout.toString())).toEqual({ headRefOid: head });
              heads.push(head);
            },
            checkout
          );
        }
      },
    }
  );
  expect(uploads).toHaveLength(1);
  expect(heads).toHaveLength(2);
  expect(heads[0]).toBe(heads[1]);
});

test("rebuild refuses a patch that does not apply before staging", async () => {
  const { dir, deps, uploads } = fixture();
  const { input, fetchCommits } = await patchFixture(dir);
  const patch = input.patch.replace("-before\n", "-different base\n");
  const result = await rebuild({ ...input, patch }, dir, {}, { ...deps, fetchCommits }).catch(
    (error: unknown) => error
  );
  expect(uploads).toEqual([]);
  const reason = `case ${input.id} patch does not apply to ${input.commit}: git am exited 128`;
  expect(result).toEqual(new Error(reason));
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: input.id, event: "scan", result: "clean" },
    { case: input.id, event: "patch", result: "refused", reason },
  ]);
});

test("rebuild shows checkout diagnostics and suppresses patch diagnostics", async () => {
  const { dir, deps, objects } = fixture();
  const git = Bun.which("git");
  if (!git) throw new Error("git is required");
  const bin = path.join(dir, "bin");
  await mkdir(bin);
  // Leave the checkout's repository empty without fetching from GitHub.
  await writeFile(
    path.join(bin, "git"),
    `#!/bin/sh\n[ "$3" != fetch ] || exit 0\nexec ${JSON.stringify(git)} "$@"\n`,
    { mode: 0o700 }
  );
  const downloaded = path.join(dir, "downloaded-case.json");
  const run = path.join(dir, "run");
  await rebuild(
    kase,
    dir,
    {},
    {
      ...deps,
      async runJobs(object) {
        await writeFile(downloaded, stagedObject(objects, object), { mode: 0o600 });
        const checkoutFailure = spawnWithin(
          { ...SCRIPT_RUN, part: "rebuild checkout diagnostics" },
          [
            process.execPath,
            path.join(import.meta.dir, "rebuild.ts"),
            "run",
            downloaded,
            run,
            "--",
            "true",
          ],
          { cwd: dir, env: { ...process.env, PATH: `${bin}:${process.env.PATH}` } }
        );
        expect(checkoutFailure.exitCode).toBe(1);
        expect(checkoutFailure.stderr.toString()).toMatch(
          new RegExp(`^fatal: .*${kase.commit}`, "m")
        );
        expect(checkoutFailure.stderr.toString()).toContain("git checkout exited");
      },
    }
  );

  const { input, checkout } = await patchFixture(dir);
  const repository = path.join(dir, "repository");
  await checkout(input.commit, repository);
  const script = path.join(import.meta.dir, "case-patch.ts");
  const patch = input.patch.replace("-before\n", "-different base\n");
  const patchFailure = spawnWithin(
    { ...SCRIPT_RUN, part: "case Git patch diagnostics" },
    [
      process.execPath,
      "-e",
      `import { applyRebuildPatch } from ${JSON.stringify(script)};
      try {
        await applyRebuildPatch(${JSON.stringify(input.commit)}, ${JSON.stringify(patch)}, process.cwd());
      } catch (error) {
        console.error(error.message);
        process.exitCode = 1;
      }`,
    ],
    { cwd: repository }
  );
  expect(patchFailure.exitCode).toBe(1);
  expect(patchFailure.stderr.toString().trim()).toMatch(/^git am exited \d+$/);
});

test("rebuild stages no case whose patch holds a credential shape", async () => {
  const { dir, deps, uploads } = fixture();
  const gitleaks = await credentialScanner(dir);
  const { input, fetchCommits } = await patchFixture(dir);
  const patch = input.patch.replace("+after\n", `+${plantedToken}\n`);
  const result = await rebuild(
    { ...input, patch },
    dir,
    {},
    { ...deps, fetchCommits, scan: (file) => scanForCredentials(file, gitleaks) }
  ).catch((error: unknown) => error);
  expect(uploads).toEqual([]);
  expect(result).toEqual(new Error(`case ${input.id} refused by the credential scan`));
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: input.id, event: "scan", result: "refused" },
  ]);
});

test("rebuild accepts a world phase only at a notice moment", () => {
  const phase = "merging";
  expect(() => RebuildCase.parse({ ...kase, world: { ...kase.world, phase } })).toThrow(
    "phase is only valid at the notice moment"
  );
  const notice = RebuildCase.parse({
    ...kase,
    world: { ...kase.world, moment: "notice", phase },
  });
  expect(notice.world.phase).toBe(phase);
});

async function brokerDispatchFixture(
  dir: string,
  respond: (route: string, headers: Record<string, string>) => Response
) {
  const access = fixtureSecret("access");
  const broker = listen(async (request) => {
    const trade = new URLSearchParams(await request.text());
    return Response.json({
      access_token: access,
      token_type: "DPoP",
      expires_in: 60,
      scope: trade.get("scope"),
      issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
    });
  });
  const dispatch = listen((request) => {
    const url = new URL(request.url);
    const route = `${url.pathname}${url.search}`;
    if (request.headers.get("Authorization") !== `DPoP ${access}`) {
      return new Response(null, { status: 401 });
    }
    const headers = { [DISPATCH_AS_OF_HEADER]: "2026-01-01T00:00:00.000000Z" };
    return respond(route, headers);
  });
  const projected = path.join(dir, "machine-token");
  await writeFile(projected, `${fixtureSecret("machine")}\n`, { mode: 0o600 });
  return {
    HOME: dir,
    DISPATCH_URL: dispatch,
    DISPATCH_SESSION_ID: "demo-rebuild",
    AGENT_SECRETS_URL: broker,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
  };
}

function githubStdout(stdout: string): RebuildCase {
  return RebuildCase.parse({
    ...kase,
    world: {
      ...kase.world,
      github: [{ match: "^gh api ", stdout }],
    },
  });
}

// Past Bun's regex budget for a string literal (about 1.8M characters).
const longText = "x".repeat(2 * 1024 * 1024);

test.each([
  {
    name: "a token on its own line inside a Dispatch comment body",
    input: kase,
    commentsBody: JSON.stringify([{ id: "c1", body: `first line\n${plantedToken}\nlast line` }]),
  },
  {
    name: "a \\u-escaped token in a world.dispatch answer",
    input: RebuildCase.parse({
      ...kase,
      world: {
        ...kase.world,
        dispatch: [{ path: commentsPath, body: `[{"body":"${escapedToken}"}]` }],
      },
    }),
    commentsBody: JSON.stringify([before]),
  },
  {
    name: "a token in a nested field of a Dispatch answer",
    input: kase,
    commentsBody: JSON.stringify([
      { id: "c1", meta: { nested: { note: `line\n${plantedToken}` } } },
    ]),
  },
  {
    name: "a token inside a world.github JSON stdout string",
    input: RebuildCase.parse({
      ...kase,
      world: {
        ...kase.world,
        github: [
          {
            match: "^gh api graphql$",
            stdout: JSON.stringify({ data: { body: `line\n${plantedToken}` } }),
          },
        ],
      },
    }),
    commentsBody: JSON.stringify([before]),
  },
  {
    name: "a token on its own line in concatenated world.github pages",
    input: githubStdout(
      [
        JSON.stringify([{ body: "first page" }]),
        JSON.stringify([{ body: `line\n${plantedToken}\n` }]),
      ].join("")
    ),
    commentsBody: JSON.stringify([before]),
  },
  {
    name: "a token on its own line in world.github JSONL",
    input: githubStdout(
      [
        JSON.stringify({ body: "first line" }),
        JSON.stringify({ body: `line\n${plantedToken}\n` }),
      ].join("\n")
    ),
    commentsBody: JSON.stringify([before]),
  },
  {
    name: "an escaped token in the first value of a duplicate Dispatch key",
    input: kase,
    commentsBody: `{"body":"${escapedToken}","body":"clean"}`,
  },
  {
    name: "a token in world.github JSON after an invalid escape in a quoted string",
    input: githubStdout(`"\\x" {"b":"q\\n${plantedToken}"}`),
    commentsBody: JSON.stringify([before]),
  },
  {
    name: "a Unicode-escaped token in world.github JSON after an inch mark",
    input: githubStdout(`5" long {"body":"${escapedToken}"}`),
    commentsBody: JSON.stringify([before]),
  },
  {
    name: "a token in world.github JSON after an open quote in prose",
    input: githubStdout(`He said "hi {"body":"line\\n${plantedToken}"}`),
    commentsBody: JSON.stringify([before]),
  },
  {
    name: "a token after a line break at the end of a 2 MB Dispatch body",
    input: kase,
    commentsBody: JSON.stringify([{ id: "c1", body: `${longText}\n${plantedToken}` }]),
  },
  {
    name: "a token after a line break at the end of a 2 MB world.github stdout string",
    input: githubStdout(JSON.stringify({ body: `${longText}\n${plantedToken}` })),
    commentsBody: JSON.stringify([before]),
  },
  {
    name: "a token in a multi-line JSON document after a non-JSON line of world.github stdout",
    input: githubStdout(
      `Sample output:\n${JSON.stringify({ body: `line\n${plantedToken}` }, null, 2)}`
    ),
    commentsBody: JSON.stringify([before]),
  },
])(
  "rebuild refuses a case with $name under a word-bounded scan rule",
  async ({ input, commentsBody }) => {
    const { dir, deps, uploads } = fixture();
    const gitleaks = await credentialScanner(dir, wordBoundedPlantedShape);
    const result = await rebuild(
      input,
      dir,
      {},
      {
        ...deps,
        async dispatch(_env, paths) {
          return paths.map((route) => ({
            path: route,
            status: 200,
            contentType: "application/json",
            body: route === issuePath ? JSON.stringify(issue) : commentsBody,
          }));
        },
        scan: (file) => scanForCredentials(file, gitleaks),
      }
    ).catch((error: unknown) => error);
    expect(uploads).toEqual([]);
    expect(result).toEqual(new Error(`case ${input.id} refused by the credential scan`));
    expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
      { case: input.id, event: "scan", result: "refused" },
    ]);
  }
);

test("rebuild sends the decoded first value of a duplicate key to the scanner", async () => {
  const dir = fresh();
  const file = path.join(dir, "scan-text.json");
  const gitleaks = await credentialScanner(dir);
  await writeFile(
    file,
    JSON.stringify({ output: '{"body":"First value.\\nNext line.","body":"Second value."}' })
  );
  expect(await scanForCredentials(file, gitleaks)).toBe("clean");
  const scanned = await readFile(`${gitleaks}.stdin`, "utf8");
  expect(scanned.includes("First value.\nNext line.\n")).toBe(true);
});

test("rebuild also scans the raw Dispatch body with the key next to its value", async () => {
  const { dir, deps, uploads } = fixture();
  const gitleaks = await credentialScanner(dir, /"body":"\bghp_[A-Za-z0-9]{36}\b"/);
  const input = {
    ...kase,
    world: {
      ...kase.world,
      dispatch: [{ path: commentsPath, body: `{"body":"${plantedToken}"}` }],
    },
  };
  const result = await rebuild(
    input,
    dir,
    {},
    {
      ...deps,
      scan: (file) => scanForCredentials(file, gitleaks),
    }
  ).catch((error: unknown) => error);
  expect(uploads).toEqual([]);
  expect(result).toEqual(new Error(`case ${input.id} refused by the credential scan`));
});

test("rebuild hands no stored task text to the launcher", async () => {
  const { dir, deps, objects } = fixture("Only for role check: STORED-TASK-UNIQUE-MARKER-task");
  const run = path.join(dir, "run");
  const repository = path.join(dir, "repository");
  await checkoutWithCommit(kase.commit, repository);
  const commit = patchFixtureGit(repository, "rev-parse", "HEAD").trim();
  const git = Bun.which("git");
  if (!git) throw new Error("git is required");
  const bin = path.join(dir, "bin");
  await mkdir(bin);
  await writeFile(
    path.join(bin, "git"),
    `#!/bin/sh
if [ "$3" = fetch ]; then
  shift 7
  GIT_ALLOW_PROTOCOL=file exec ${JSON.stringify(git)} fetch --quiet --depth=1 --no-tags ${JSON.stringify(`file://${repository}`)} "$@"
fi
exec ${JSON.stringify(git)} "$@"
`,
    { mode: 0o700 }
  );
  const downloaded = path.join(dir, "downloaded-case.json");
  const launcher = path.join(dir, "launcher.ts");
  await writeFile(
    launcher,
    `
import { readdir, readFile, stat } from "node:fs/promises";
import path from "node:path";
const marker = "STORED-" + "TASK-UNIQUE-MARKER-";
async function hasMarker(target) {
  const info = await stat(target);
  if (info.isDirectory()) {
    for (const entry of await readdir(target)) {
      if (await hasMarker(path.join(target, entry))) return true;
    }
    return false;
  }
  return info.isFile() && (await readFile(target, "utf8")).includes(marker);
}
const hasFileMarker = await hasMarker(${JSON.stringify(dir)}) || await hasMarker(process.env.TMPDIR);
console.log(JSON.stringify({
  bundleExists: await Bun.file(${JSON.stringify(downloaded)}).exists(),
  hasMarker: hasFileMarker || [...process.argv, ...Object.values(process.env)].some(
    (value) => value.includes(marker)
  ),
}));
`
  );
  await rebuild(
    {
      ...kase,
      commit,
      world: {
        ...kase.world,
        evidence: { laneOutput: "STORED-TASK-UNIQUE-MARKER-evidence" },
      },
    },
    dir,
    {},
    {
      ...deps,
      async runJobs(object) {
        await writeFile(downloaded, stagedObject(objects, object), { mode: 0o600 });
        const proc = spawnWithin(
          agentStandIn,
          [
            process.execPath,
            path.join(import.meta.dir, "rebuild.ts"),
            "run",
            downloaded,
            run,
            "--",
            process.execPath,
            launcher,
          ],
          { cwd: dir, env: { ...process.env, PATH: `${bin}:${process.env.PATH}` } }
        );
        expect(proc.exitCode, proc.stderr.toString()).toBe(0);
        expect(JSON.parse(proc.stdout.toString())).toEqual({
          bundleExists: false,
          hasMarker: false,
        });
      },
    }
  );
});

test("rebuild CLI refuses a symbolic link as the run input", async () => {
  const dir = fresh();
  const target = path.join(dir, "regular.json");
  const input = path.join(dir, "linked.json");
  const out = path.join(dir, "run");
  await writeFile(target, "{}");
  await symlink(target, input);
  const proc = spawnWithin(
    { ...SCRIPT_RUN, part: "rebuild run input type" },
    [process.execPath, path.join(import.meta.dir, "rebuild.ts"), "run", input, out, "--", "true"],
    { cwd: dir }
  );
  expect(proc.exitCode).toBe(1);
  expect(proc.stderr.toString()).toContain("the run input must be a regular file");
  expect(await readFile(input, "utf8")).toBe("{}");
  expect(await stat(out).catch(() => undefined)).toBeUndefined();
});

test("rebuild CLI refuses a hard-linked file as the run input", async () => {
  const dir = fresh();
  const target = path.join(dir, "regular.json");
  const input = path.join(dir, "linked.json");
  const out = path.join(dir, "run");
  await writeFile(target, "{}");
  await link(target, input);
  const proc = spawnWithin(
    { ...SCRIPT_RUN, part: "rebuild run input link count" },
    [process.execPath, path.join(import.meta.dir, "rebuild.ts"), "run", input, out, "--", "true"],
    { cwd: dir }
  );
  expect(proc.exitCode).toBe(1);
  expect(proc.stderr.toString()).toContain("the run input must not have hard links");
  expect(await readFile(input, "utf8")).toBe("{}");
  expect(await readFile(target, "utf8")).toBe("{}");
  expect(await stat(out).catch(() => undefined)).toBeUndefined();
});

test.each(["stage", "run"] as const)(
  "rebuild CLI refuses a record directory inside a checkout in %s mode",
  async (mode) => {
    const dir = fresh();
    const checkoutDir = path.join(dir, "repo");
    await mkdir(path.join(checkoutDir, ".git"), { recursive: true });
    const outDir = path.join(checkoutDir, "records");
    const script = path.join(import.meta.dir, "rebuild.ts");
    const proc = spawnWithin(
      { ...SCRIPT_RUN, part: `rebuild ${mode} outRefusal` },
      [process.execPath, script, mode, path.join(dir, "unused.json"), outDir, "--", "true"],
      { cwd: dir }
    );
    expect(proc.exitCode).toBe(1);
    expect(proc.stderr.toString()).toContain("is inside the checkout");
    expect(await stat(outDir).catch(() => undefined)).toBeUndefined();
  }
);

test("rebuild keeps a 404 at the cut, refuses other non-answers with status, and refuses a wrong cut", async () => {
  const absentPath = `${issuePath}/artifacts`;
  const forbiddenPath = `${issuePath}/events`;
  const wrongCutPath = `${issuePath}/messages`;
  const outagePath = `${issuePath}/asks`;

  // A 404 on a later read path has no Dispatch-As-Of header and is kept.
  const kept = fixture();
  const env = await brokerDispatchFixture(kept.dir, (route, headers) => {
    if (route === issuePath) return Response.json(issue, { headers });
    if (route === commentsPath) return Response.json([before], { headers });
    if (route === absentPath)
      return Response.json(
        { error: "not found" },
        {
          status: 404,
          headers: { "content-type": "application/json" },
        }
      );
    if (route === forbiddenPath) return Response.json({ error: "forbidden" }, { status: 403 });
    if (route === wrongCutPath) {
      return Response.json([], { headers: { [DISPATCH_AS_OF_HEADER]: "2026-01-01T00:00:01Z" } });
    }
    if (route === outagePath) return new Response("busy", { status: 503 });
    return new Response(null, { status: 404 });
  });
  let recordedAbsent: unknown;
  await expect(
    rebuild({ ...kase, dispatchReads: [absentPath] }, kept.dir, env, {
      ...kept.deps,
      dispatch: captureDispatch,
      async runJobs(object) {
        const staged = JSON.parse(stagedObject(kept.objects, object)) as {
          dispatch: { path: string }[];
        };
        recordedAbsent = staged.dispatch.find((read) => read.path === absentPath);
      },
    })
  ).resolves.toBeUndefined();
  expect(kept.uploads).toHaveLength(1);
  expect(recordedAbsent).toEqual({
    path: absentPath,
    status: 404,
    contentType: "application/json",
    body: JSON.stringify({ error: "not found" }),
  });

  // A 403 refuses with its status in the reason and records result: "refused".
  const forbidden = fixture();
  await expect(
    rebuild({ ...kase, dispatchReads: [forbiddenPath] }, forbidden.dir, env, {
      ...forbidden.deps,
      dispatch: captureDispatch,
    })
  ).rejects.toThrow(`Dispatch GET ${forbiddenPath} answered 403`);
  expect(forbidden.uploads).toEqual([]);
  expect(await jsonl(path.join(forbidden.dir, "rebuild.jsonl"))).toEqual([
    {
      case: kase.id,
      event: "dispatch",
      result: "refused",
      reason: `Dispatch GET ${forbiddenPath} answered 403`,
    },
  ]);

  // An answer whose Dispatch-As-Of names another cut refuses.
  const wrongCut = fixture();
  const mismatch = `GET ${wrongCutPath}: ${DISPATCH_AS_OF_HEADER} does not name the cut at ${kase.at}`;
  await expect(
    rebuild({ ...kase, dispatchReads: [wrongCutPath] }, wrongCut.dir, env, {
      ...wrongCut.deps,
      dispatch: captureDispatch,
    })
  ).rejects.toThrow(mismatch);
  expect(wrongCut.uploads).toEqual([]);
  expect(await jsonl(path.join(wrongCut.dir, "rebuild.jsonl"))).toEqual([
    { case: kase.id, event: "dispatch", result: "refused", reason: mismatch },
  ]);

  // An outage status records result: "unavailable", distinct from a refusal.
  const unavailable = fixture();
  await expect(
    rebuild({ ...kase, dispatchReads: [outagePath] }, unavailable.dir, env, {
      ...unavailable.deps,
      dispatch: captureDispatch,
    })
  ).rejects.toThrow(`Dispatch GET ${outagePath} answered 503`);
  expect(await jsonl(path.join(unavailable.dir, "rebuild.jsonl"))).toEqual([
    {
      case: kase.id,
      event: "dispatch",
      result: "unavailable",
      reason: `Dispatch GET ${outagePath} answered 503`,
    },
  ]);
});

test("rebuild records a Dispatch refusal when the issue is absent at the cut", async () => {
  const { dir, deps, uploads } = fixture();
  const env = await brokerDispatchFixture(dir, (_route, _headers) =>
    Response.json({ error: "not found" }, { status: 404 })
  );
  const result = await rebuild(kase, dir, env, { ...deps, dispatch: captureDispatch }).catch(
    (error: unknown) => error
  );
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    {
      case: kase.id,
      event: "dispatch",
      result: "refused",
      reason: `Dispatch GET ${issuePath} answered 404`,
    },
  ]);
  expect(result).toEqual(new Error(`Dispatch GET ${issuePath} answered 404`));
  expect(uploads).toEqual([]);
});

const documentList = `${issuePath}/artifacts`;
const documentText = (reference: string) => `${issuePath}/artifacts/${reference}/text`;
const documentVersion = (id: string, number: number) =>
  `/api/v1/artifacts/${id}/versions/${number}`;
/** The issue's documents at the cut, as `GET /api/v1/issues/{key}/artifacts` lists them. */
const documentsAtCut = [
  {
    id: "spec-id",
    slug: "spec",
    name: "spec.md",
    kind: "doc",
    versions: [
      { number: 1, created_at: "2025-12-30T00:00:00Z" },
      { number: 2, created_at: "2025-12-31T00:00:00Z" },
    ],
  },
  {
    id: "plan-id",
    slug: "plan-md",
    name: "plan.md",
    kind: "doc",
    versions: [{ number: 1, created_at: "2025-12-31T00:00:00Z" }],
  },
  {
    id: "verification-id",
    slug: "verification-md",
    name: "verification.md",
    kind: "doc",
    versions: [],
  },
];

/** Dispatch at the cut for a case's documents, logging each route it is asked. A document's text
 * route refuses a token with a cut, as Dispatch's does; a version read names `versionAsOf` as its
 * cut, the case's own by default. */
function documentDispatch(dir: string, requests: string[], versionAsOf?: string) {
  return brokerDispatchFixture(dir, (route, headers) => {
    requests.push(route);
    if (route === issuePath) return Response.json(issue, { headers });
    if (route === commentsPath) return Response.json([before], { headers });
    if (route === documentList) return Response.json(documentsAtCut, { headers });
    if (route.endsWith("/text")) {
      return Response.json({ code: "AS_OF_TOKEN_NOT_SERVED" }, { status: 403 });
    }
    const version = /^\/api\/v1\/artifacts\/([^/]+)\/versions\/(\d+)$/.exec(route);
    if (version === null) return new Response(null, { status: 404 });
    return Response.json(
      { markdown: `${version[1]} at version ${version[2]}` },
      {
        headers: {
          "content-type": "application/json",
          [DISPATCH_AS_OF_HEADER]: versionAsOf ?? headers[DISPATCH_AS_OF_HEADER],
        },
      }
    );
  });
}

type StagedRead = { path: string; status: number; contentType: string; body?: string };

/** The Dispatch reads that `rebuild` stages for a case naming `dispatchReads`, captured from
 * `documentDispatch`, and each route that Dispatch was asked. */
async function stagedDocuments(dispatchReads: string[]) {
  const requests: string[] = [];
  const { dir, deps, objects } = fixture();
  const env = await documentDispatch(dir, requests);
  let staged: StagedRead[] = [];
  await rebuild({ ...kase, dispatchReads }, dir, env, {
    ...deps,
    dispatch: captureDispatch,
    async runJobs(object) {
      const bundle: { dispatch: StagedRead[] } = JSON.parse(stagedObject(objects, object));
      staged = bundle.dispatch;
    },
  });
  return { requests, staged };
}

test("rebuild reads a document's text at the cut as its newest version at the cut", async () => {
  // The text paths come before the list, so the list is read for them and recorded where the
  // case names it.
  const { requests, staged } = await stagedDocuments([
    documentText("spec"),
    documentText("plan.md"),
    documentList,
  ]);
  const spec = documentVersion("spec-id", 2);
  const plan = documentVersion("plan-id", 1);
  expect(requests).toEqual([issuePath, commentsPath, documentList, spec, plan]);
  expect(staged.map((read) => read.path)).toEqual([
    issuePath,
    commentsPath,
    spec,
    plan,
    documentList,
  ]);
  expect(staged.find((read) => read.path === spec)).toEqual({
    path: spec,
    status: 200,
    contentType: "application/json",
    body: JSON.stringify({ markdown: "spec-id at version 2" }),
  });
});

test("rebuild records no read of a document that holds no version at the cut", async () => {
  const { requests, staged } = await stagedDocuments([
    documentList,
    documentText("legion-plan-md"),
    documentText("verification-md"),
  ]);
  expect(requests).toEqual([issuePath, commentsPath, documentList]);
  expect(staged.map((read) => read.path)).toEqual([issuePath, commentsPath, documentList]);
});

test("rebuild refuses a document version that does not name the cut", async () => {
  const { dir, deps, uploads } = fixture();
  const env = await documentDispatch(dir, [], "2026-01-01T00:00:01Z");
  const mismatch = `GET ${documentVersion("spec-id", 2)}: ${DISPATCH_AS_OF_HEADER} does not name the cut at ${kase.at}`;
  await expect(
    rebuild({ ...kase, dispatchReads: [documentList, documentText("spec")] }, dir, env, {
      ...deps,
      dispatch: captureDispatch,
    })
  ).rejects.toThrow(mismatch);
  expect(uploads).toEqual([]);
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: kase.id, event: "dispatch", result: "refused", reason: mismatch },
  ]);
});

/** Dispatch at the cut answering each route of `world` with its JSON body and any other with 404,
 * logging each route it is asked. */
function servedAtCut(dir: string, requests: string[], world: ReadonlyMap<string, unknown>) {
  return brokerDispatchFixture(dir, (route, headers) => {
    requests.push(route);
    const body = world.get(route);
    return body === undefined
      ? new Response(null, { status: 404 })
      : Response.json(body, { headers: { ...headers, "content-type": "application/json" } });
  });
}

/** A document as an issue's document list at the cut lists it, with the versions made by then. */
function listed(id: string, slug: string, versions: number[]) {
  return { id, slug, name: slug, kind: "doc", versions: versions.map((number) => ({ number })) };
}

const parentPath = "/api/v1/issues/DEMO-20";
const grandparentPath = "/api/v1/issues/DEMO-19";
const verificationVersion = documentVersion("verification-21", 1);
/** The case's Verification check serves its parent's spec, a project's document, an issue of
 * another project, a document of the parent made after the cut and an issue made after the cut;
 * the parent's spec serves the grandparent's, and points back at the case's check. */
const pointedWorld = new Map<string, unknown>([
  [issuePath, issue],
  [commentsPath, [before]],
  [documentList, [listed("verification-21", "verification-md", [1])]],
  [
    verificationVersion,
    {
      markdown: [
        "```",
        ':::check{#c-fenced serves="dispatch://DEMO-18/spec#b-r-fenced"}',
        "```",
        ':::check{#c-unit serves="dispatch://DEMO-20/spec#b-r-parent dispatch://DEMO/artifact/guide#b-g dispatch://OTHER-3/spec#b-o dispatch://DEMO-20/artifact/later#b-l dispatch://DEMO-17/spec#b-r-gone"}',
        "Run the unit test.",
        ":::",
      ].join("\n"),
    },
  ],
  [parentPath, { key: "DEMO-20", resolved_repo: kase.issue.repository }],
  [`${parentPath}/artifacts`, [listed("spec-20", "spec", [1, 2]), listed("later-20", "later", [])]],
  [
    documentVersion("spec-20", 2),
    {
      markdown: [
        ':::plan_task{#t-root serves="dispatch://DEMO-19/spec#b-r-root" parent="dispatch://DEMO-21/artifact/verification-md#b-c-unit"}',
        "Serve the root.",
        ":::",
      ].join("\n"),
    },
  ],
  [grandparentPath, { key: "DEMO-19", resolved_repo: kase.issue.repository }],
  [`${grandparentPath}/artifacts`, [listed("spec-19", "spec", [1])]],
  [documentVersion("spec-19", 1), { markdown: "The root's requirement." }],
]);

test("rebuild captures at the cut each document of the case's project that a captured document points at", async () => {
  const requests: string[] = [];
  const { dir, deps, objects } = fixture();
  const env = await servedAtCut(dir, requests, pointedWorld);
  let staged: StagedRead[] = [];
  await rebuild({ ...kase, dispatchReads: [documentText("verification-md")] }, dir, env, {
    ...deps,
    dispatch: captureDispatch,
    async runJobs(object) {
      const bundle: { dispatch: StagedRead[] } = JSON.parse(stagedObject(objects, object));
      staged = bundle.dispatch;
    },
  });
  const parentSpec = documentVersion("spec-20", 2);
  const grandparentSpec = documentVersion("spec-19", 1);
  // The fenced pointer, the project's document and the other project's issue are never asked;
  // the parent's later document and the later issue are looked up and give no read.
  expect(requests).toEqual([
    issuePath,
    commentsPath,
    documentList,
    verificationVersion,
    `${parentPath}/artifacts`,
    parentPath,
    parentSpec,
    "/api/v1/issues/DEMO-17/artifacts",
    `${grandparentPath}/artifacts`,
    grandparentPath,
    grandparentSpec,
  ]);
  expect(staged.map((read) => read.path)).toEqual([
    issuePath,
    commentsPath,
    verificationVersion,
    parentPath,
    `${parentPath}/artifacts`,
    parentSpec,
    grandparentPath,
    `${grandparentPath}/artifacts`,
    grandparentSpec,
  ]);
  expect(staged.find((read) => read.path === parentSpec)).toEqual({
    path: parentSpec,
    status: 200,
    contentType: "application/json",
    body: JSON.stringify(pointedWorld.get(parentSpec)),
  });
});

test("rebuild refuses a document version that holds no document text", async () => {
  const { dir, deps, uploads } = fixture();
  const world = new Map(pointedWorld).set(verificationVersion, { text: "no markdown" });
  const env = await servedAtCut(dir, [], world);
  const reason = `GET ${verificationVersion} answered no document text`;
  await expect(
    rebuild({ ...kase, dispatchReads: [documentText("verification-md")] }, dir, env, {
      ...deps,
      dispatch: captureDispatch,
    })
  ).rejects.toThrow(reason);
  expect(uploads).toEqual([]);
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: kase.id, event: "dispatch", result: "refused", reason },
  ]);
});

test("rebuild requires a broker cut at the schema", () => {
  for (const at of ["2026-01-01T00:00:00.1234567Z", "0001-01-01T00:00:00Z"]) {
    expect(() => RebuildCase.parse({ ...kase, at })).toThrow();
  }
  expect(RebuildCase.parse({ ...kase, at: "2026-01-01T00:00:00.123456Z" }).at).toBe(
    "2026-01-01T00:00:00.123456Z"
  );
});

test("rebuild refuses a non-JSON world.dispatch body at the schema", () => {
  expect(() =>
    RebuildCase.parse({
      ...kase,
      world: { ...kase.world, dispatch: [{ path: commentsPath, body: "not json" }] },
    })
  ).toThrow("must be JSON text");
});

test("rebuild keeps binary Dispatch bytes intact and scans their text", async () => {
  const binaryPath = `${issuePath}/attachments/raw`;
  const rawBytes = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0xff, 0xfe, 0x00, 0x01]);
  const kept = fixture();
  const env = await brokerDispatchFixture(kept.dir, (route, headers) => {
    if (route === issuePath) return Response.json(issue, { headers });
    if (route === commentsPath) return Response.json([before], { headers });
    if (route === binaryPath) {
      return new Response(rawBytes, {
        status: 200,
        headers: { ...headers, "content-type": "application/octet-stream" },
      });
    }
    return new Response(null, { status: 404 });
  });
  let replayed: Uint8Array | undefined;
  await rebuild({ ...kase, dispatchReads: [binaryPath] }, kept.dir, env, {
    ...kept.deps,
    dispatch: captureDispatch,
    async runJobs(object) {
      await runStagedCase(
        stagedObject(kept.objects, object),
        path.join(kept.dir, "run"),
        env,
        async (_cwd, agent) => {
          replayed = new Uint8Array(
            await (await fetch(`${agent.DISPATCH_URL}${binaryPath}`)).arrayBuffer()
          );
        },
        checkout
      );
    },
  });
  expect(replayed).toEqual(rawBytes);

  // A binary body holding a token still fails the credential scan.
  const badBytes = Buffer.concat([
    Buffer.from([0xff, 0xfe, 0x0a]),
    Buffer.from(plantedToken, "utf8"),
    Buffer.from([0x0a, 0xff]),
  ]);
  const refused = fixture();
  const gitleaks = await credentialScanner(refused.dir, wordBoundedPlantedShape);
  await expect(
    rebuild(
      kase,
      refused.dir,
      {},
      {
        ...refused.deps,
        async dispatch(_env, paths) {
          return paths.map((route) =>
            route === issuePath
              ? {
                  path: route,
                  status: 200,
                  contentType: "application/json",
                  body: JSON.stringify(issue),
                }
              : {
                  path: route,
                  status: 200,
                  contentType: "application/octet-stream",
                  bodyBase64: badBytes.toString("base64"),
                }
          );
        },
        scan: (file) => scanForCredentials(file, gitleaks),
      }
    )
  ).rejects.toThrow(`case ${kase.id} refused by the credential scan`);
  expect(refused.uploads).toEqual([]);
});

test("rebuild names the upload and cleanup failures when no run starts", async () => {
  const { dir, deps } = fixture();
  const putError = new Error("upload failed before creating the object");
  const calls: string[] = [];
  const result = await rebuild(
    kase,
    dir,
    {},
    {
      ...deps,
      staging: {
        async put() {
          throw putError;
        },
        async delete(object) {
          calls.push("cleanup");
          await deps.staging.delete(object);
        },
      },
      async runJobs() {
        calls.push("run");
      },
    }
  ).catch((error: unknown) => error);
  expect(calls).toEqual(["cleanup"]);
  expect(result).toBeInstanceOf(AggregateError);
  if (!(result instanceof AggregateError)) throw new Error("expected both failures");
  expect(result.message).toStartWith(`upload and cleanup failed for case ${kase.id}`);
  expect(result.errors).toEqual([putError, new Error("the staging stand-in has no such object")]);
});

test("rebuild reports the upload phase if writing the staged row fails", async () => {
  const { dir, deps } = fixture();
  const record = path.join(dir, "rebuild.jsonl");
  const deleteError = new Error("cleanup failed");
  let ranJobs = false;
  const result = await rebuild(
    kase,
    dir,
    {},
    {
      ...deps,
      staging: {
        async put() {
          await rename(record, path.join(dir, "before-upload.jsonl"));
          await mkdir(record);
        },
        async delete() {
          throw deleteError;
        },
      },
      async runJobs() {
        ranJobs = true;
      },
    }
  ).catch((error: unknown) => error);
  expect(ranJobs).toBe(false);
  if (!(result instanceof AggregateError)) throw new Error("expected both failures");
  expect(result.message).toStartWith(`upload and cleanup failed for case ${kase.id}`);
  expect(result.errors).toEqual([expect.objectContaining({ code: "EISDIR" }), deleteError]);
});

test("rebuild deletes a staged object when put fails after uploading it", async () => {
  const { dir, deps, objects } = fixture();
  const putError = new Error("connection lost after upload");
  await expect(
    rebuild(
      kase,
      dir,
      {},
      {
        ...deps,
        staging: {
          ...deps.staging,
          async put(object, file) {
            await deps.staging.put(object, file);
            throw putError;
          },
        },
      }
    )
  ).rejects.toBe(putError);
  expect(objects.size).toBe(0);
});

test("rebuild writes rebuilt-from.json before checkout", async () => {
  const { dir, deps, objects } = fixture();
  const run = path.join(dir, "run");
  const checkoutError = new Error("checkout failed");
  await expect(
    rebuild(
      kase,
      dir,
      {},
      {
        ...deps,
        async runJobs(object) {
          await runStagedCase(
            stagedObject(objects, object),
            run,
            {},
            async () => {},
            async () => {
              throw checkoutError;
            }
          );
        },
      }
    )
  ).rejects.toBe(checkoutError);
  expect(JSON.parse(await readFile(path.join(run, "rebuilt-from.json"), "utf8"))).toEqual({
    case: kase.id,
    issue: kase.issue,
    commit: kase.commit,
    at: kase.at,
    sha256: expect.any(String),
  });
});

test("rebuild reads a task entry whose message.content is a bare string", async () => {
  const { dir, deps, objects } = fixture();
  const bareTask = "Phase: implementing\nWork on DEMO-21.";
  let stagedBundle: unknown;
  await rebuild(
    kase,
    dir,
    {},
    {
      ...deps,
      async transcript() {
        return [
          JSON.stringify({ type: "session", id: "sess-1" }),
          JSON.stringify({
            type: "message",
            id: kase.session.entry,
            timestamp: "2026-01-01T00:00:00.000Z",
            message: { role: "user", content: bareTask },
          }),
        ].join("\n");
      },
      async runJobs(object) {
        stagedBundle = JSON.parse(stagedObject(objects, object));
      },
    }
  );
  expect(stagedBundle).toMatchObject({ task: bareTask });
});

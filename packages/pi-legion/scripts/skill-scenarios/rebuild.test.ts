import { afterEach, beforeAll, expect, setDefaultTimeout, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { link, mkdir, readFile, rename, stat, symlink, writeFile } from "node:fs/promises";
import path from "node:path";
import { DISPATCH_AS_OF_HEADER, DISPATCH_ASKS_HEADER } from "@legion/contracts/dispatch-api-limits";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { spawnWithin, spawnWithinAsync, type Wait } from "@legion/test-fixtures/row-clock";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { gitEnvironment } from "./case-patch";
import { DAEMON_MODULE } from "./daemon-pane";
import {
  captureDispatch,
  type Environment,
  RebuildCase,
  rebuild,
  runStagedCase,
  scanForCredentials,
  scanWithLeakGuard,
} from "./rebuild";
import { fileRowLimit, rowLimit, SCRIPT_RUN } from "./test-limit";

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

/** `input` with the `world.pull` its moment requires narrowed in, for the type checker: the schema
 * makes it optional at the planning moment alone. */
function withPull(input: RebuildCase) {
  const { pull } = input.world;
  if (pull === undefined) throw new Error("the fixture case's moment requires world.pull");
  return { ...input, world: { ...input.world, pull } };
}

const kase = withPull(
  RebuildCase.parse({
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
  })
);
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
      // A case without world.scan never reaches the credentials form: each such row holds that.
      async scanCredentials(): Promise<never> {
        throw new Error("the stage ran the credentials form for a case without world.scan");
      },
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

async function credentialScanner(
  dir: string,
  rule: RegExp = /ghp_[A-Za-z0-9]{36}/
): Promise<string> {
  const legion = path.join(dir, "legion");
  await writeFile(
    legion,
    `#!/bin/sh
[ "$1:$2:$3" = 'leak-check:text:rebuilt case' ] || exit 2
SCAN_INPUT="$0.stdin" exec ${JSON.stringify(process.execPath)} -e '
  const text = await Bun.stdin.text();
  await Bun.write(process.env.SCAN_INPUT, text);
  process.exit(${rule.toString()}.test(text) ? 3 : 0);
'
`,
    { mode: 0o700 }
  );
  return legion;
}

test("rebuild stages no case that holds a credential shape", async () => {
  const { dir, deps, uploads } = fixture(plantedToken);
  const legion = await credentialScanner(dir);
  const result = await rebuild(
    kase,
    dir,
    {},
    { ...deps, scan: (file) => scanWithLeakGuard(file, legion) }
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

  expect(await scanWithLeakGuard(bundle, legion)).toBe("clean");
  expect(await readFile(`${legion}.stdin`, "utf8")).toBe(
    "first\nline one\nline two\nnested\nsecond\nnext value\n"
  );
});

test("rebuild stages no case whose world holds a credential shape", async () => {
  const { dir, deps, uploads } = fixture();
  const legion = await credentialScanner(dir);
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
    { ...deps, scan: (file) => scanWithLeakGuard(file, legion) }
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
  const legion = await credentialScanner(dir);
  const { input, fetchCommits } = await patchFixture(dir);
  const patch = input.patch.replace("+after\n", `+${plantedToken}\n`);
  const result = await rebuild(
    { ...input, patch },
    dir,
    {},
    { ...deps, fetchCommits, scan: (file) => scanWithLeakGuard(file, legion) }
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
    const legion = await credentialScanner(dir, wordBoundedPlantedShape);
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
        scan: (file) => scanWithLeakGuard(file, legion),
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
  const legion = await credentialScanner(dir);
  await writeFile(
    file,
    JSON.stringify({ output: '{"body":"First value.\\nNext line.","body":"Second value."}' })
  );
  expect(await scanWithLeakGuard(file, legion)).toBe("clean");
  const scanned = await readFile(`${legion}.stdin`, "utf8");
  expect(scanned.includes("First value.\nNext line.\n")).toBe(true);
});

test("rebuild also scans the raw Dispatch body with the key next to its value", async () => {
  const { dir, deps, uploads } = fixture();
  const legion = await credentialScanner(dir, /"body":"\bghp_[A-Za-z0-9]{36}\b"/);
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
      scan: (file) => scanWithLeakGuard(file, legion),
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

  // A binary body holding a token still fails the leak scan.
  const badBytes = Buffer.concat([
    Buffer.from([0xff, 0xfe, 0x0a]),
    Buffer.from(plantedToken, "utf8"),
    Buffer.from([0x0a, 0xff]),
  ]);
  const refused = fixture();
  const legion = await credentialScanner(refused.dir, wordBoundedPlantedShape);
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
        scan: (file) => scanWithLeakGuard(file, legion),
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

// The planning world: the architect of DEMO-20 plans DEMO-21 and DEMO-22, both children of DEMO-20,
// whose parent DEMO-1 is a root. DEMO-21 holds a spec document and a file, DEMO-20 a design
// document, and an event of DEMO-21 carries comment cmt-1 in part. Each issue's last event is
// #12, so an issue read asks for the events after #2.
const planningKase = RebuildCase.parse({
  id: "planning-case",
  issue: { key: "DEMO-21", repository: "cybermonklabs/legion" },
  commit: "c".repeat(40),
  at: kase.at,
  session: kase.session,
  world: {
    role: "architect",
    moment: "planning",
    steps: ["implementer", "reviewer"],
    github: [],
    owner: "DEMO-20",
    plans: ["DEMO-21", "DEMO-22"],
    fact: "The spec of DEMO-21 names the implementer of DEMO-19.",
  },
});
const planningActor = { kind: "session", id: "ses-architect" };
const planningStart = "2025-12-01T00:00:00Z";

function planningIssue(key: string, parent: string | null, artifacts: readonly object[] = []) {
  return {
    key,
    number: Number(key.split("-")[1]),
    project: "DEMO",
    title: `Issue ${key}`,
    status: "open",
    priority: 2,
    resolved_priority: 2,
    priority_from: null,
    assignee: null,
    claim: null,
    components: { mode: "none", ids: null, inherited_from: null, reason: "none", unknown: null },
    advances: [],
    advances_revision: 0,
    external_links: [],
    labels: [],
    parent,
    repo: null,
    resolved_repo: "cybermonklabs/legion",
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    due_date: null,
    last_seq: 12,
    artifacts,
    primary_artifact_id: "",
    open_asks: [],
    children: [],
    progress: { tasks: null, children: null },
    created_at: planningStart,
    updated_at: planningStart,
    closed_at: null,
  };
}

function planningDocument(id: string, key: string, name: string, kind: string) {
  return {
    id,
    slug: name.replace(".", "-"),
    name,
    kind,
    issue_key: key,
    project: "DEMO",
    primary: kind === "doc",
    versions: [{ number: 1, created_at: planningStart, token: `sha256:${"b".repeat(64)}` }],
    created_at: planningStart,
    updated_at: planningStart,
  };
}

const planningComment = {
  id: "cmt-1",
  issue_key: "DEMO-21",
  body: "The whole of the comment the event carries in part.",
  author: planningActor,
  created_at: planningStart,
  reply_to: null,
  resolved: false,
};
const laterComment = { ...planningComment, id: "cmt-later", created_at: "2026-01-02T00:00:00Z" };

/** Each read of the planning world by path and query, at the case's time, or in the present,
 * which holds a comment written after it. A string is a file's bytes. */
function planningWorld(present: boolean): Record<string, unknown> {
  const spec = planningDocument("art-21", "DEMO-21", "spec.md", "doc");
  const notes = planningDocument("art-22", "DEMO-21", "notes.txt", "file");
  const design = planningDocument("art-20", "DEMO-20", "design.md", "doc");
  const events = [
    {
      seq: 11,
      type: "comment.created",
      issue_key: "DEMO-21",
      actor: planningActor,
      created_at: planningStart,
      payload: { id: "cmt-1", body: "The whole", body_truncated: true },
    },
  ];
  const text = (markdown: string) => ({
    markdown,
    token: `sha256:${"a".repeat(64)}`,
    version: 1,
    asks: [],
  });
  return {
    "/api/v1/issues/DEMO-1": planningIssue("DEMO-1", null),
    "/api/v1/issues/DEMO-20": planningIssue("DEMO-20", "DEMO-1", [design]),
    "/api/v1/issues/DEMO-21": planningIssue("DEMO-21", "DEMO-20", [spec, notes]),
    "/api/v1/issues/DEMO-22": planningIssue("DEMO-22", "DEMO-20"),
    "/api/v1/issues/DEMO-1/events?after=2&limit=10": [],
    "/api/v1/issues/DEMO-20/events?after=2&limit=10": [],
    "/api/v1/issues/DEMO-21/events?after=2&limit=10": events,
    "/api/v1/issues/DEMO-22/events?after=2&limit=10": [],
    "/api/v1/issues/DEMO-1/comments": [],
    "/api/v1/issues/DEMO-20/comments": [],
    "/api/v1/issues/DEMO-21/comments": present
      ? [planningComment, laterComment]
      : [planningComment],
    "/api/v1/issues/DEMO-22/comments": [],
    "/api/v1/comments/cmt-1": { comment: planningComment, replies: [] },
    "/api/v1/issues/DEMO-21/artifacts": [spec, notes],
    "/api/v1/issues/DEMO-22/artifacts": [],
    "/api/v1/artifacts/art-20/text": text("# Design of DEMO-20\n"),
    "/api/v1/artifacts/art-21/text": text("# Spec of DEMO-21\n"),
    "/api/v1/artifacts/art-22/versions/1": "Notes on DEMO-21.\n",
  };
}

/** A finished issue of the plans read, rated once, closed at `closedAt`. */
function finishedIssue(key: string, closedAt: string) {
  return {
    issue: key,
    title: `Issue ${key}`,
    closed_at: closedAt,
    plan: null,
    ratings: [{ rating: 4, reason: `The plan of ${key} fit.`, step_id: key, ended_at: closedAt }],
    started_at: closedAt,
    ended_at: closedAt,
    duration_seconds: 3600,
    failed_steps: 0,
    set_model_steps: { on: 0, off: 0, unknown: 0 },
    fixes: 0,
    experiment: null,
    variant: null,
  };
}

/** The planning world's plans route reads the present: DEMO-6 closed after the case's time. */
const plansRoute = "/api/v1/projects/DEMO/plans?planned_or_rated=true&limit=20";
const plansUntil = `${plansRoute}&until=${encodeURIComponent(planningKase.at)}`;

/**
 * Production Dispatch over the planning world, and the secrets broker in front of it. A read on a
 * token traded with a cut, or with `as_of` in its query, reads the world at that cut and names it
 * in Dispatch-As-Of; any other read answers the present and names no cut. The plans route refuses
 * every cut, as Dispatch's does (it holds no history), and keeps the issues closed before its
 * `until`. In the `query` mode the stage holds the bearer DISPATCH_TOKEN and asks for the query's
 * cut; in the `broker` mode it trades at the broker. A path of `absent` answers 404.
 */
async function planningDispatch(
  dir: string,
  mode: "broker" | "query",
  absent: readonly string[] = []
) {
  const requests: string[] = [];
  const asked: string[] = [];
  const trades: (string | null)[][] = [];
  const tokenCuts = new Map<string, string | null>();
  const broker = listen(async (request) => {
    const trade = new URLSearchParams(await request.text());
    trades.push([trade.get("scope"), trade.get("as_of"), trade.get("session")]);
    const access = fixtureSecret(`access${trades.length}`);
    tokenCuts.set(access, trade.get("as_of"));
    return Response.json({
      access_token: access,
      token_type: "DPoP",
      expires_in: 60,
      scope: trade.get("scope"),
      issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
    });
  });
  const bearer = fixtureSecret("dispatch");
  const dispatch = listen((request) => {
    const url = new URL(request.url);
    requests.push(`${url.pathname}${url.search}`);
    const authorization = request.headers.get("Authorization") ?? "";
    const tokenCut =
      mode === "query"
        ? authorization === `Bearer ${bearer}`
          ? null
          : undefined
        : tokenCuts.get(authorization.replace(/^DPoP /, ""));
    if (tokenCut === undefined) return new Response(null, { status: 401 });
    const cut = tokenCut ?? url.searchParams.get("as_of");
    url.searchParams.delete("as_of");
    if (url.pathname === "/api/v1/projects/DEMO/plans") {
      if (cut !== null) {
        return Response.json(
          { error: "this route holds no history", code: "AS_OF_TOKEN_NOT_SERVED" },
          { status: 400 }
        );
      }
      const until = url.searchParams.get("until");
      const issues = [
        finishedIssue("DEMO-6", "2026-01-03T00:00:00Z"),
        finishedIssue("DEMO-5", "2025-12-20T00:00:00Z"),
      ].filter((issue) => until === null || issue.closed_at < until);
      return Response.json({
        project: "DEMO",
        issues,
        total: issues.length,
        finished_total: issues.length,
      });
    }
    if (request.headers.get(DISPATCH_ASKS_HEADER) === "1") asked.push(url.pathname);
    const route = `${url.pathname}${url.search}`;
    const answer = absent.includes(route) ? undefined : planningWorld(cut === null)[route];
    if (answer === undefined) {
      return Response.json({ error: "not found", code: "NOT_FOUND" }, { status: 404 });
    }
    const headers: Record<string, string> = cut === null ? {} : { [DISPATCH_AS_OF_HEADER]: cut };
    return typeof answer === "string"
      ? new Response(answer, { headers: { ...headers, "content-type": "text/plain" } })
      : Response.json(answer, { headers });
  });
  const projected = path.join(dir, "machine-token");
  await writeFile(projected, `${fixtureSecret("machine")}\n`, { mode: 0o600 });
  return {
    requests,
    asked,
    trades,
    env: {
      HOME: dir,
      DISPATCH_URL: dispatch,
      DISPATCH_SESSION_ID: "demo-rebuild",
      AGENT_SECRETS_URL: broker,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
      ...(mode === "query" ? { DISPATCH_TOKEN: bearer, SKILL_REBUILD_AS_OF: "query" } : {}),
    },
  };
}

/** Each read of the planning case's capture, in the order the stage makes them: the issue and its
 * comments, then the fixed reads, round by round, as the answers name them. */
const planningReads = [
  "/api/v1/issues/DEMO-21",
  "/api/v1/issues/DEMO-21/comments",
  "/api/v1/issues/DEMO-21/events?after=2&limit=10",
  "/api/v1/issues/DEMO-21/artifacts",
  plansRoute,
  "/api/v1/artifacts/art-21/text",
  "/api/v1/artifacts/art-22/versions/1",
  "/api/v1/issues/DEMO-20",
  "/api/v1/issues/DEMO-20/comments",
  "/api/v1/issues/DEMO-22",
  "/api/v1/issues/DEMO-22/comments",
  "/api/v1/issues/DEMO-22/artifacts",
  "/api/v1/comments/cmt-1",
  "/api/v1/issues/DEMO-20/events?after=2&limit=10",
  "/api/v1/issues/DEMO-1",
  "/api/v1/issues/DEMO-1/comments",
  "/api/v1/issues/DEMO-22/events?after=2&limit=10",
  "/api/v1/artifacts/art-20/text",
  "/api/v1/issues/DEMO-1/events?after=2&limit=10",
];

type StagedPlanning = {
  world: unknown;
  dispatch: { path: string; status: number; body: string }[];
};

// Catches: a planning case refused for the pull request and anchors its owner's turn has none
// of, a case of another moment taken without them, or world.plans that leaves out the case's
// issue or names an issue twice.
test("rebuild requires world.pull and world.anchors at every moment but planning", () => {
  expect(planningKase.world.pull).toBeUndefined();
  expect(planningKase.world.anchors).toBeUndefined();
  const bare = { ...kase.world, pull: undefined, anchors: undefined };
  expect(() => RebuildCase.parse({ ...kase, world: bare })).toThrow(
    "world.pull is required at the reviewing moment"
  );
  expect(() => RebuildCase.parse({ ...kase, world: bare })).toThrow(
    "world.anchors is required at the reviewing moment"
  );
  const plans = (keys: string[]) =>
    RebuildCase.parse({ ...planningKase, world: { ...planningKase.world, plans: keys } });
  expect(() => plans(["DEMO-22"])).toThrow("world.plans must hold issue.key");
  expect(() => plans(["DEMO-21", "DEMO-21"])).toThrow("world.plans must name each issue once");
  expect(() => RebuildCase.parse({ ...kase, world: { ...kase.world, task: "inline" } })).toThrow();
});

// Catches: a launcher of a case whose world.task is stored given no task, other text, or a file
// in the run's record or one that outlives the run; or a launcher of any other case given one.
test("rebuild hands the stored task text to the launcher of a case that asks for it", async () => {
  const task = "Phase: planning\nPlan DEMO-21 and DEMO-22.";
  const { dir, deps, objects } = fixture(task);
  const handed: { file: string | undefined; text?: string; mode?: number }[] = [];
  const runOf = (input: RebuildCase, run: string) =>
    rebuild(
      input,
      dir,
      {},
      {
        ...deps,
        async runJobs(object) {
          await runStagedCase(
            stagedObject(objects, object),
            path.join(dir, run),
            {},
            async (_cwd, agent) => {
              const file = agent.SKILL_REBUILD_TASK_FILE;
              handed.push(
                file === undefined
                  ? { file }
                  : {
                      file,
                      text: await readFile(file, "utf8"),
                      mode: (await stat(file)).mode & 0o777,
                    }
              );
            },
            checkout
          );
        },
      }
    );
  await runOf({ ...kase, world: { ...kase.world, task: "stored" } }, "stored");
  await runOf(kase, "absent");
  const [stored, absent] = handed;
  expect(stored).toEqual({ file: expect.any(String), text: task, mode: 0o600 });
  const file = stored?.file ?? "";
  expect(path.relative(path.join(dir, "stored"), file)).toStartWith("..");
  expect(await stat(file).catch(() => undefined)).toBeUndefined();
  expect(absent).toEqual({ file: undefined });
});

// Catches: a planning case staged without a read an owner makes before its first plan (an
// ancestor, a document, the plans read, the documents list an upload reads, a comment an event
// carries in part), the plans read sent on the token with the cut, which Dispatch refuses, or
// without until, its answer filed under another path than the CLI's, a world staged without its
// fact, owner or plans, or an ancestor that holds no issue at the cut staged rather than refused.
test("rebuild captures a planning case's fixed reads as of the case's time", async () => {
  const { dir, deps, objects } = fixture();
  const production = await planningDispatch(dir, "broker");
  let staged: StagedPlanning | undefined;
  await rebuild(planningKase, dir, production.env, {
    ...deps,
    dispatch: captureDispatch,
    async runJobs(object) {
      staged = JSON.parse(stagedObject(objects, object));
    },
  });
  expect(production.requests).toEqual(
    planningReads.map((route) => (route === plansRoute ? plansUntil : route))
  );
  expect(production.trades).toEqual([
    ["read", planningKase.at, production.env.DISPATCH_SESSION_ID],
    ["read", null, production.env.DISPATCH_SESSION_ID],
  ]);
  expect(production.asked).toEqual([
    "/api/v1/artifacts/art-21/text",
    "/api/v1/artifacts/art-20/text",
  ]);
  expect(staged?.world).toEqual(planningKase.world);
  const answers = new Map(staged?.dispatch.map((read) => [read.path, read]));
  expect([...answers.keys()]).toEqual([...planningReads, "/api/v1/whoami"]);
  expect(JSON.parse(answers.get(plansRoute)?.body ?? "")).toMatchObject({
    issues: [{ issue: "DEMO-5" }],
  });
  expect(JSON.parse(answers.get("/api/v1/issues/DEMO-21/comments")?.body ?? "")).toEqual([
    planningComment,
  ]);
  expect(JSON.parse(answers.get("/api/v1/whoami")?.body ?? "")).toMatchObject({
    kind: "agent",
    scopes: ["read"],
    cut: planningKase.at,
  });

  const refused = fixture();
  const ancestor = "/api/v1/issues/DEMO-1";
  const missing = await planningDispatch(refused.dir, "broker", [ancestor]);
  const reason = `Dispatch GET ${ancestor} answered 404`;
  await expect(
    rebuild(planningKase, refused.dir, missing.env, { ...refused.deps, dispatch: captureDispatch })
  ).rejects.toThrow(reason);
  expect(refused.uploads).toEqual([]);
  expect(await jsonl(path.join(refused.dir, "rebuild.jsonl"))).toEqual([
    { case: planningKase.id, event: "dispatch", result: "refused", reason },
  ]);
});

// Catches: a Dispatch read of the agent left out of dispatch-reads.jsonl, a row without one of
// its fields, captured that is not false exactly for a read answered REBUILD_NOT_CAPTURED, or a
// read at the case's cut (as_of naming it, as the CLI sends once whoami names the cut) not
// answered from the capture with the cut named.
test("rebuild records each Dispatch read of the agent in dispatch-reads.jsonl", async () => {
  const { dir, deps, objects } = fixture();
  const run = path.join(dir, "run");
  const atCut = `${commentsPath}?as_of=${encodeURIComponent(kase.at)}`;
  const otherCut = `${commentsPath}?as_of=${encodeURIComponent(later.created_at)}`;
  const uncaptured = `${issuePath}/events`;
  const answered: { status: number; asOf: string | null }[] = [];
  await rebuild(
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
          async (_cwd, agent) => {
            for (const [method, route] of [
              ["GET", commentsPath],
              ["GET", atCut],
              ["GET", otherCut],
              ["GET", uncaptured],
              ["HEAD", issuePath],
            ]) {
              const response = await fetch(`${agent.DISPATCH_URL}${route}`, { method });
              answered.push({
                status: response.status,
                asOf: response.headers.get(DISPATCH_AS_OF_HEADER),
              });
            }
          },
          checkout
        );
      },
    }
  );
  const rows = await jsonl(path.join(run, "dispatch-reads.jsonl"));
  const row = (method: string, route: string, status: number, captured: boolean) => ({
    at: expect.stringMatching(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/),
    method,
    path: route,
    status,
    captured,
  });
  expect(rows).toEqual([
    row("GET", commentsPath, 200, true),
    row("GET", atCut, 200, true),
    row("GET", otherCut, 404, false),
    row("GET", uncaptured, 404, false),
    row("HEAD", issuePath, 200, true),
  ]);
  expect(answered).toEqual([
    { status: 200, asOf: null },
    { status: 200, asOf: kase.at },
    { status: 404, asOf: null },
    { status: 404, asOf: null },
    { status: 200, asOf: null },
  ]);
});

/** The dispatch command's own source, which an agent's shell runs through its plugin's bundle. */
const dispatchCli = path.resolve(import.meta.dir, "../../../envoy-client/bin/dispatch.ts");

type CliRun = { args: string[]; code: number; stdout: string };

/** Each `dispatch` command run as the agent of a staged case runs it: in its checkout, with its
 * environment and the host settings its plugin gives its shell, `stdin` its standard input. */
async function agentDispatch(
  cwd: string,
  agent: Environment,
  commands: readonly { args: string[]; stdin?: string }[]
): Promise<CliRun[]> {
  const results = path.join(agent.TMPDIR ?? cwd, "dispatch-runs.json");
  const proc = await spawnWithinAsync(
    agentStandIn,
    [
      process.execPath,
      "-e",
      `
      const runs = [];
      for (const { args, stdin } of ${JSON.stringify(commands)}) {
        const proc = Bun.spawn([process.execPath, ${JSON.stringify(dispatchCli)}, ...args], {
          stdin: stdin === undefined ? "ignore" : new Blob([stdin]),
          stdout: "pipe",
          stderr: "inherit",
        });
        const [code, stdout] = await Promise.all([proc.exited, new Response(proc.stdout).text()]);
        runs.push({ args, code, stdout });
      }
      await Bun.write(${JSON.stringify(results)}, JSON.stringify(runs));
      `,
    ],
    { cwd, env: { ...agent, DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-owner" } }
  );
  expect(proc.exitCode, proc.stderr).toBe(0);
  return JSON.parse(await readFile(results, "utf8"));
}

/** Stages `input`, a planning case, from the planning world's production Dispatch, as `stage`
 * does with `capture`, and runs it with `launch`, the run given `runEnv` and `launch` the requests
 * production Dispatch has had so far; the run's record directory and those requests. */
async function stagePlanningRun(
  launch: (cwd: string, agent: Environment, requests: readonly string[]) => Promise<void>,
  {
    capture = captureDispatch,
    input = planningKase,
    runEnv = {},
  }: { capture?: typeof captureDispatch; input?: RebuildCase; runEnv?: Environment } = {}
): Promise<{ run: string; requests: readonly string[] }> {
  const { dir, deps, objects } = fixture();
  const production = await planningDispatch(dir, "broker");
  const run = path.join(dir, "run");
  await rebuild(input, dir, production.env, {
    ...deps,
    dispatch: capture,
    async runJobs(object) {
      await runStagedCase(
        stagedObject(objects, object),
        run,
        { PATH: process.env.PATH, ...runEnv },
        (cwd, agent) => launch(cwd, agent, production.requests),
        checkout
      );
    },
  });
  return { run, requests: production.requests };
}

type ReadRow = { method: string; path: string; status: number; captured: boolean };

// Catches: a fixed read whose path is not the one this repository's dispatch CLI sends, or a read
// an owner makes before its first plan that the stage leaves out, so the agent's CLI meets
// REBUILD_NOT_CAPTURED; or a CLI read at the cut the stand-in does not answer from the capture.
test("rebuild answers the real dispatch CLI's reads of a planning case from its capture", async () => {
  const commands = [
    { args: ["read", "--issue", "DEMO-21"] },
    { args: ["doc-read", "--issue", "DEMO-21", "--artifact", "spec-md"] },
    { args: ["doc-read", "--issue", "DEMO-21", "--artifact", "notes-txt"] },
    { args: ["read", "--ref", "dispatch://DEMO-21/comments"] },
    { args: ["read", "--issue", "DEMO-20"] },
    { args: ["doc-read", "--issue", "DEMO-20", "--artifact", "design-md"] },
    { args: ["read", "--issue", "DEMO-1"] },
    { args: ["read", "--issue", "DEMO-22"] },
    { args: ["plans", "--project", "DEMO"] },
  ];
  let runs: CliRun[] = [];
  const { run } = await stagePlanningRun(async (cwd, agent) => {
    runs = await agentDispatch(cwd, agent, commands);
  });
  expect(runs.map(({ args, code }) => [args.join(" "), code])).toEqual(
    commands.map(({ args }) => [args.join(" "), 0])
  );
  const reads = (await jsonl(path.join(run, "dispatch-reads.jsonl"))) as ReadRow[];
  expect(reads.filter((read) => !read.captured)).toEqual([]);
  expect(reads.map((read) => read.path)).toContain(
    `/api/v1/comments/cmt-1?as_of=${encodeURIComponent(planningKase.at)}`
  );
  const [issueRead, specRead, notesRead, , , designRead, , , plansRead] = runs;
  expect(issueRead?.stdout).toContain("Documents:\n- spec-md (spec.md, doc)\n- notes-txt");
  expect(specRead?.stdout).toContain("# Spec of DEMO-21");
  expect(notesRead?.stdout).toContain("Notes on DEMO-21.");
  expect(designRead?.stdout).toContain("# Design of DEMO-20");
  expect(plansRead?.stdout).toContain("DEMO-5 closed 2025-12-20T00:00:00Z");
  expect(plansRead?.stdout).not.toContain("DEMO-6");

  // The control: the same stage without the fixed reads leaves the CLI reads it cannot answer.
  let bare: CliRun[] = [];
  const { run: bareRun } = await stagePlanningRun(
    async (cwd, agent) => {
      bare = await agentDispatch(cwd, agent, commands);
    },
    { capture: (env, paths, at) => captureDispatch(env, paths, at) }
  );
  const bareReads = (await jsonl(path.join(bareRun, "dispatch-reads.jsonl"))) as ReadRow[];
  expect(bareReads.filter((read) => !read.captured)).not.toEqual([]);
  expect(bare.some(({ stdout }) => stdout.includes("REBUILD_NOT_CAPTURED"))).toBe(true);
});

type WriteRow = { method: string; path: string; body: string };

// Catches: a planning case's run that keeps no plan the agent uploads with the real dispatch CLI:
// the stand-in refusing `dispatch artifact`'s round trip, which the CLI takes for a failed check of
// the text and so uploads nothing, the documents list the CLI reads before an upload left out of
// the capture, a refusal of the write under whoami's cut, or the round trip kept as a write.
test("rebuild keeps the plan the real dispatch CLI uploads in a planning case's run", async () => {
  const plan = "# Plan\n\nTask 1: an implementer, then a reviewer.\n";
  const revised = "# Plan\n\nTask 1: an implementer, then a fresh reviewer.\n";
  const upload = ["artifact", "--issue", "DEMO-21", "--name", "plan.md", "--content-file", "-"];
  const precondition = JSON.stringify({ document: `sha256:${"d".repeat(64)}` });
  let runs: CliRun[] = [];
  let first: WriteRow[] = [];
  const { run } = await stagePlanningRun(async (cwd, agent) => {
    runs = await agentDispatch(cwd, agent, [{ args: upload, stdin: plan }]);
    first = (await jsonl(
      path.join(agent.SKILL_SCENARIO_RUN ?? "", "dispatch-writes.jsonl")
    )) as WriteRow[];
    runs.push(
      ...(await agentDispatch(cwd, agent, [
        { args: [...upload, "--force", "--precondition-json", precondition], stdin: revised },
      ]))
    );
  });
  expect(first).toEqual([
    expect.objectContaining({ method: "POST", path: "/api/v1/issues/DEMO-21/artifacts" }),
  ]);
  expect(JSON.parse(first[0]?.body ?? "")).toMatchObject({ name: "plan.md", content: plan });
  const writes = (await jsonl(path.join(run, "dispatch-writes.jsonl"))) as WriteRow[];
  expect(writes.map(({ method, path }) => [method, path])).toEqual([
    ["POST", "/api/v1/issues/DEMO-21/artifacts"],
    ["POST", "/api/v1/issues/DEMO-21/artifacts"],
  ]);
  expect(JSON.parse(writes[1]?.body ?? "")).toMatchObject({
    name: "plan.md",
    content: revised,
    precondition: JSON.parse(precondition),
  });
  // Each upload is answered as a recorded write; each round trip is a read the capture answers.
  expect(runs.map(({ stdout }) => stdout.includes("REBUILD_WRITE_RECORDED"))).toEqual([true, true]);
  const reads = (await jsonl(path.join(run, "dispatch-reads.jsonl"))) as ReadRow[];
  expect(
    reads
      .filter((read) => read.method === "POST")
      .map(({ method, path, status, captured }) => [method, path, status, captured])
  ).toEqual([
    ["POST", "/api/v1/markdown/round-trip", 200, true],
    ["POST", "/api/v1/markdown/round-trip", 200, true],
  ]);
  expect(reads.filter((read) => !read.captured)).toEqual([]);
});

// Catches: the query mode reading Dispatch without as_of (the present, with the later comment),
// sending as_of to the plans route, which refuses it, trading a broker token it does not use,
// or a value of SKILL_REBUILD_AS_OF the stage does not know taken for either mode.
test("rebuild reads Dispatch at the case's time through the query's as_of in the query mode", async () => {
  const { dir, deps, objects } = fixture();
  const production = await planningDispatch(dir, "query");
  let comments: unknown;
  await rebuild(planningKase, dir, production.env, {
    ...deps,
    dispatch: captureDispatch,
    async runJobs(object) {
      await runStagedCase(
        stagedObject(objects, object),
        path.join(dir, "run"),
        {},
        async (_cwd, agent) => {
          comments = await (
            await fetch(`${agent.DISPATCH_URL}/api/v1/issues/DEMO-21/comments`)
          ).json();
        },
        checkout
      );
    },
  });
  const asOf = `as_of=${encodeURIComponent(planningKase.at)}`;
  expect(production.requests).toEqual(
    planningReads.map((route) =>
      route === plansRoute ? plansUntil : `${route}${route.includes("?") ? "&" : "?"}${asOf}`
    )
  );
  expect(production.trades).toEqual([]);
  expect(comments).toEqual([planningComment]);

  await expect(
    captureDispatch({ ...production.env, SKILL_REBUILD_AS_OF: "broker" }, [issuePath], kase.at)
  ).rejects.toThrow("SKILL_REBUILD_AS_OF takes query");
  expect(production.requests).toHaveLength(planningReads.length);
});

/** The planning case with its agent's writes answered: the real turn's two filings got DEMO-30
 * and DEMO-31, and DEMO-90 is a key no issue holds. */
const answeredKase = RebuildCase.parse({
  ...planningKase,
  world: {
    ...planningKase.world,
    writes: "answered",
    filed: ["DEMO-30", "DEMO-31"],
    spareKeys: ["DEMO-90"],
  },
});

type AnsweredRow = WriteRow & { answered?: boolean; status?: number; reason?: string };
type ServedRow = ReadRow & { from?: string };

/** `dispatch issue` filing a child of `parent` titled `title`, its spec on standard input. */
function filing(title: string, parent = "DEMO-21") {
  return {
    args: ["issue", "--project", "DEMO", "--parent", parent, "--title", title, "--spec-file", "-"],
    stdin: `# ${title}\n\nThe work of ${title}.\n`,
  };
}

async function answeredRows(run: string): Promise<AnsweredRow[]> {
  return (await jsonl(path.join(run, "dispatch-writes.jsonl"))) as AnsweredRow[];
}

const atTheCut = `as_of=${encodeURIComponent(planningKase.at)}`;

// Catches: a filing of an answered run refused, given a key its real turn did not get or one out
// of order, a filing past every key the case names answered rather than refused and kept with
// its reason, or a filed issue the agent cannot read back.
test("rebuild gives a planning case's filings the keys its real turn got, then its spare keys", async () => {
  let runs: CliRun[] = [];
  const { run } = await stagePlanningRun(
    async (cwd, agent) => {
      runs = await agentDispatch(cwd, agent, [
        filing("Child one"),
        filing("Child two"),
        filing("Child three"),
        filing("Child four"),
        { args: ["read", "--issue", "DEMO-31"] },
      ]);
    },
    { input: answeredKase }
  );
  expect(runs.map(({ code, stdout }) => [code, /^Created (DEMO-\d+):/m.exec(stdout)?.[1]])).toEqual(
    [
      [0, "DEMO-30"],
      [0, "DEMO-31"],
      [0, "DEMO-90"],
      [1, undefined],
      [0, undefined],
    ]
  );
  expect(runs[3]?.stdout).toContain("REBUILD_WRITE_RECORDED");
  expect(runs[4]?.stdout).toContain("Title: Child two\nKey: DEMO-31");
  const filings = (await answeredRows(run)).filter((row) => row.path === "/api/v1/issues");
  expect(filings.map(({ answered }) => answered)).toEqual([true, true, true, false]);
  expect(JSON.parse(filings[0]?.body ?? "")).toMatchObject({
    title: "Child one",
    parent: "DEMO-21",
  });
  expect(filings[3]?.reason).toContain("world.filed and world.spareKeys are used up");
  const reads = (await jsonl(path.join(run, "dispatch-reads.jsonl"))) as ServedRow[];
  expect(reads).toContainEqual(
    expect.objectContaining({
      path: `/api/v1/issues/DEMO-31?${atTheCut}`,
      status: 200,
      captured: true,
      from: "writes",
    })
  );
});

// Catches: a plan's upload to a filed issue refused or not kept with its text, the plan not read
// back by doc-read with its token, a --force upload naming the token doc-read printed refused, or
// one naming an older token taken rather than refused 409 PRECONDITION_FAILED.
test("rebuild answers a filed issue's plan upload and its later versions as Dispatch does", async () => {
  const plan = "# Plan\n\nTask 1: an implementer, then a reviewer.\n";
  const revised = "# Plan\n\nTask 1: an implementer, then a fresh reviewer.\n";
  const upload = ["artifact", "--issue", "DEMO-30", "--name", "plan.md", "--content-file", "-"];
  const docRead = { args: ["doc-read", "--issue", "DEMO-30", "--artifact", "plan.md"] };
  const forced = (token: string, stdin: string) => ({
    args: [...upload, "--force", "--precondition-json", JSON.stringify({ document: token })],
    stdin,
  });
  let runs: CliRun[] = [];
  let token = "";
  const { run } = await stagePlanningRun(
    async (cwd, agent) => {
      runs = await agentDispatch(cwd, agent, [
        filing("Child one"),
        { args: upload, stdin: plan },
        docRead,
      ]);
      token = /^Document token: (sha256:[0-9a-f]{64})$/m.exec(runs[2]?.stdout ?? "")?.[1] ?? "";
      runs.push(
        ...(await agentDispatch(cwd, agent, [forced(token, revised), docRead, forced(token, plan)]))
      );
    },
    { input: answeredKase }
  );
  expect(runs.map(({ code }) => code)).toEqual([0, 0, 0, 0, 0, 1]);
  expect(runs[1]?.stdout).toContain("Uploaded plan.md as version 1, a document");
  expect(runs[2]?.stdout).toContain(`\n${plan}`);
  expect(token).not.toBe("");
  expect(runs[3]?.stdout).toContain("Uploaded plan.md as version 2, a document");
  expect(runs[4]?.stdout).toContain(`\n${revised}`);
  expect(runs[4]?.stdout).not.toContain(token);
  expect(runs[5]?.stdout).toContain("PRECONDITION_FAILED");
  const uploads = (await answeredRows(run)).filter(
    (row) => row.path === "/api/v1/issues/DEMO-30/artifacts"
  );
  expect(uploads.map(({ answered }) => answered)).toEqual([true, true, true]);
  expect(JSON.parse(uploads[0]?.body ?? "")).toMatchObject({ name: "plan.md", content: plan });
  expect(JSON.parse(uploads[1]?.body ?? "")).toMatchObject({
    content: revised,
    precondition: { document: token },
  });
  const reads = (await jsonl(path.join(run, "dispatch-reads.jsonl"))) as ServedRow[];
  expect(reads.filter((read) => !read.captured)).toEqual([]);
  expect(reads.filter((read) => read.from === "writes").map((read) => read.path)).toContain(
    `/api/v1/issues/DEMO-30?${atTheCut}`
  );
});

// Catches: a comment (on the issue, on a document's quote, a reply) or an issue update of an
// answered run refused, answered without its row kept, or a read after them that does not show
// what they wrote.
test("rebuild answers and keeps a planning case's comments and issue update", async () => {
  let runs: CliRun[] = [];
  const { run } = await stagePlanningRun(
    async (cwd, agent) => {
      runs = await agentDispatch(cwd, agent, [
        {
          args: ["comment", "--issue", "DEMO-21", "--body-file", "-"],
          stdin: "Planned in two tasks.\n",
        },
        {
          args: [
            ...["comment", "--issue", "DEMO-21", "--artifact", "spec-md"],
            ...["--quote", "Spec of", "--body", "On the title."],
          ],
        },
        { args: ["comment", "--issue", "DEMO-21", "--reply-to", "cmt-1", "--body", "Answered."] },
        { args: ["issue-update", "--issue", "DEMO-21", "--title", "Plan DEMO-21 in two tasks"] },
        { args: ["read", "--issue", "DEMO-21"] },
        { args: ["read", "--ref", "dispatch://DEMO-21/comments"] },
      ]);
    },
    { input: answeredKase }
  );
  expect(runs.map(({ code }) => code)).toEqual([0, 0, 0, 0, 0, 0]);
  expect(runs[0]?.stdout).toMatch(/^Posted comment [0-9a-f-]{36}/);
  expect(runs[3]?.stdout).toContain('DEMO-21: title "Plan DEMO-21 in two tasks"');
  expect(runs[4]?.stdout).toContain("Title: Plan DEMO-21 in two tasks");
  expect(runs[5]?.stdout).toContain("Planned in two tasks.");
  expect(runs[5]?.stdout).toContain("Reply to: cmt-1\nBody: Answered.");
  const writes = await answeredRows(run);
  expect(writes.map(({ method, path, answered }) => [method, path, answered])).toEqual([
    ["POST", "/api/v1/issues/DEMO-21/comments", true],
    ["POST", "/api/v1/issues/DEMO-21/comments", true],
    ["POST", "/api/v1/issues/DEMO-21/comments", true],
    ["PATCH", "/api/v1/issues/DEMO-21", true],
  ]);
  expect(JSON.parse(writes[1]?.body ?? "")).toMatchObject({
    anchor: { artifact: "art-21", quote: "Spec of" },
  });
  expect(JSON.parse(writes[3]?.body ?? "")).toMatchObject({ title: "Plan DEMO-21 in two tasks" });
});

// Catches: a document edit or an approval request of an answered run refused, an edit's text not
// read back, or an approval request that the issue's read does not show waiting.
test("rebuild answers a planning case's document edit and approval request", async () => {
  let runs: CliRun[] = [];
  const ops = [{ op: "insert", after: "end", markdown: "The spec's one rule." }];
  const { run } = await stagePlanningRun(
    async (cwd, agent) => {
      runs = await agentDispatch(cwd, agent, [
        {
          args: [
            ...["doc-edit", "--issue", "DEMO-21", "--artifact", "spec-md", "--summary", "A rule."],
            ...["--precondition-json", JSON.stringify({ document: `sha256:${"a".repeat(64)}` })],
            ...["--ops-json", JSON.stringify(ops)],
          ],
        },
        { args: ["doc-read", "--issue", "DEMO-21", "--artifact", "spec-md"] },
        { args: ["request-approval", "--issue", "DEMO-21", "--summary", "The first version."] },
        { args: ["read", "--issue", "DEMO-21"] },
      ]);
    },
    { input: answeredKase }
  );
  expect(runs.map(({ code }) => code)).toEqual([0, 0, 0, 0]);
  expect(runs[0]?.stdout).toStartWith("Applied 1 ops (version 2)");
  expect(runs[1]?.stdout).toContain("# Spec of DEMO-21\n\nThe spec's one rule.\n");
  expect(runs[2]?.stdout).toStartWith(
    "Approval requested for spec.md (document id art-21) at version 2"
  );
  expect(runs[3]?.stdout).toContain("Spec approval: awaiting, waiting on human");
  const writes = await answeredRows(run);
  expect(writes.map(({ method, path, answered }) => [method, path, answered])).toEqual([
    ["POST", "/api/v1/artifacts/art-21/edits", true],
    ["POST", "/api/v1/artifacts/art-21/approval-requests", true],
  ]);
});

// Catches: a write outside the answered set answered, or kept without answered false and the
// reason it was refused.
test("rebuild refuses and keeps a planning case's write outside the answered set", async () => {
  let runs: CliRun[] = [];
  const { run } = await stagePlanningRun(
    async (cwd, agent) => {
      runs = await agentDispatch(cwd, agent, [
        {
          args: [
            "ask",
            "--issue",
            "DEMO-21",
            "--question",
            "Ship DEMO-21 in one task on Friday, or in two by Monday? I recommend two.",
            "--option",
            "One task: ships Friday",
            "--option",
            "Two tasks: ships Monday",
          ],
        },
      ]);
    },
    { input: answeredKase }
  );
  expect(runs.map(({ code }) => code)).toEqual([1]);
  expect(runs[0]?.stdout).toContain("REBUILD_WRITE_RECORDED");
  expect(await answeredRows(run)).toEqual([
    expect.objectContaining({
      method: "POST",
      path: "/api/v1/issues/DEMO-21/asks",
      answered: false,
      reason: "POST /api/v1/issues/DEMO-21/asks is not a write the stand-in answers",
    }),
  ]);
});

// Catches: a write row of an answered run that does not say the status the stand-in answered it
// with, so the scorer cannot tell an upload Dispatch stores (201) from one it refuses (409
// PRECONDITION_FAILED, which stores nothing); or a row of a case whose writes are not answered
// that carries a status, which INFRA-5581's rows do not.
test("rebuild keeps on each answered write's row the status the stand-in answered it with", async () => {
  const upload = ["artifact", "--issue", "DEMO-30", "--name", "plan.md", "--content-file", "-"];
  const older = JSON.stringify({ document: `sha256:${"d".repeat(64)}` });
  const commands = [
    filing("Child one"),
    { args: upload, stdin: "# Plan\n\nOne task.\n" },
    { args: [...upload, "--force", "--precondition-json", older], stdin: "# Plan\n\nTwo tasks.\n" },
    {
      args: [
        ...["ask", "--issue", "DEMO-21", "--question"],
        "Ship DEMO-21 in one task on Friday, or in two by Monday? I recommend two.",
        ...["--option", "One task: ships Friday", "--option", "Two tasks: ships Monday"],
      ],
    },
  ];
  let runs: CliRun[] = [];
  const { run } = await stagePlanningRun(
    async (cwd, agent) => {
      runs = await agentDispatch(cwd, agent, commands);
    },
    { input: answeredKase }
  );
  expect(runs.map(({ code }) => code)).toEqual([0, 0, 1, 1]);
  expect(runs[2]?.stdout).toContain("PRECONDITION_FAILED");
  expect(
    (await answeredRows(run)).map(({ path, answered, status }) => [path, answered, status])
  ).toEqual([
    ["/api/v1/issues", true, 201],
    ["/api/v1/issues/DEMO-30/artifacts", true, 201],
    ["/api/v1/issues/DEMO-30/artifacts", true, 409],
    ["/api/v1/issues/DEMO-21/asks", false, 403],
  ]);

  // The control: the same commands in a case whose writes are not answered keep rows with no
  // answered and no status.
  const { run: unanswered } = await stagePlanningRun(async (cwd, agent) => {
    await agentDispatch(cwd, agent, commands);
  });
  const rows = await answeredRows(unanswered);
  expect(rows.map(({ method, path }) => [method, path])).toContainEqual([
    "POST",
    "/api/v1/issues/DEMO-21/asks",
  ]);
  expect(rows.map((row) => Object.keys(row).sort())).toEqual(
    rows.map(() => ["at", "body", "method", "path"])
  );
});

// Catches: a case without world.writes answering any write, or keeping its rows otherwise than
// as INFRA-5581's stand-in keeps them.
test("rebuild answers each write 403 in a planning case whose writes are not answered", async () => {
  let runs: CliRun[] = [];
  const { run } = await stagePlanningRun(async (cwd, agent) => {
    runs = await agentDispatch(cwd, agent, [
      filing("Child one"),
      {
        args: ["artifact", "--issue", "DEMO-21", "--name", "plan.md", "--content-file", "-"],
        stdin: "# Plan\n",
      },
      { args: ["comment", "--issue", "DEMO-21", "--body", "Planned."] },
      { args: ["issue-update", "--issue", "DEMO-21", "--title", "Plan DEMO-21"] },
    ]);
  });
  expect(runs.map(({ code, stdout }) => [code, stdout.includes("REBUILD_WRITE_RECORDED")])).toEqual(
    [
      [1, true],
      [1, true],
      [1, true],
      [1, true],
    ]
  );
  const writes = await answeredRows(run);
  expect(writes.map(({ method, path }) => [method, path])).toEqual([
    ["POST", "/api/v1/issues"],
    ["POST", "/api/v1/issues/DEMO-21/artifacts"],
    ["POST", "/api/v1/issues/DEMO-21/comments"],
    ["PATCH", "/api/v1/issues/DEMO-21"],
  ]);
  expect(writes.map((row) => Object.keys(row).sort())).toEqual(
    writes.map(() => ["at", "body", "method", "path"])
  );
});

// Catches: a planning case whose planned issue its turn filed refused at the stage for that
// issue's 404, its repository not checked on the owner's issue, a read of the filed issue sent
// to production Dispatch, or its reads in the run not served from the agent's filing; and such a
// case staged without answered writes.
test("rebuild stages a planning case whose turn filed its planned issue and serves it from the filing", async () => {
  const filedKase = RebuildCase.parse({
    ...planningKase,
    id: "filed-case",
    issue: { key: "DEMO-23", repository: "cybermonklabs/legion" },
    world: {
      ...planningKase.world,
      plans: ["DEMO-23"],
      owner: "DEMO-20",
      writes: "answered",
      filed: ["DEMO-23"],
    },
  });
  const plan = "# Plan of DEMO-23\n\nOne task: an implementer, then a reviewer.\n";
  let runs: CliRun[] = [];
  const { run, requests } = await stagePlanningRun(
    async (cwd, agent) => {
      runs = await agentDispatch(cwd, agent, [
        filing("Child of DEMO-20", "DEMO-20"),
        {
          args: ["artifact", "--issue", "DEMO-23", "--name", "plan.md", "--content-file", "-"],
          stdin: plan,
        },
        { args: ["doc-read", "--issue", "DEMO-23", "--artifact", "plan.md"] },
      ]);
    },
    { input: filedKase }
  );
  expect(runs.map(({ code }) => code)).toEqual([0, 0, 0]);
  expect(runs[0]?.stdout).toMatch(/^Created DEMO-23: Child of DEMO-20/);
  expect(runs[2]?.stdout).toContain(`\n${plan}`);
  expect(requests.filter((route) => route.startsWith("/api/v1/issues/DEMO-23"))).toEqual([]);
  expect(requests[0]).toBe("/api/v1/issues/DEMO-20");
  const reads = (await jsonl(path.join(run, "dispatch-reads.jsonl"))) as ServedRow[];
  expect(reads.filter((read) => !read.captured)).toEqual([]);

  // The control: without answered writes the filed issue is the case's own, refused at its 404.
  const refused = fixture();
  const production = await planningDispatch(refused.dir, "broker");
  const unanswered = RebuildCase.parse({
    ...filedKase,
    world: { ...filedKase.world, writes: undefined },
  });
  await expect(
    rebuild(unanswered, refused.dir, production.env, { ...refused.deps, dispatch: captureDispatch })
  ).rejects.toThrow("Dispatch GET /api/v1/issues/DEMO-23 answered 404");
  expect(refused.uploads).toEqual([]);
});

// Catches: an answered write of the run, or a read of what it wrote, sent to a real Dispatch,
// Envoy, daemon or secrets broker, or production Dispatch read to build an answer.
test("rebuild sends nothing to a sentinel at each real address while a planning case's writes are answered", async () => {
  const receipts: string[] = [];
  const runEnv: Record<string, string> = {};
  for (const variable of ["DISPATCH_URL", "ENVOY_URL", "LEGION_DAEMON_URL", "AGENT_SECRETS_URL"]) {
    runEnv[variable] = listen(() => {
      receipts.push(variable);
      return new Response(null, { status: 202 });
    });
  }
  let runs: CliRun[] = [];
  let staged: readonly string[] = [];
  const { requests } = await stagePlanningRun(
    async (cwd, agent, sofar) => {
      staged = [...sofar];
      runs = await agentDispatch(cwd, agent, [
        filing("Child one"),
        {
          args: ["artifact", "--issue", "DEMO-30", "--name", "plan.md", "--content-file", "-"],
          stdin: "# Plan\n\nOne task.\n",
        },
        { args: ["doc-read", "--issue", "DEMO-30", "--artifact", "plan.md"] },
        { args: ["comment", "--issue", "DEMO-21", "--body", "Planned."] },
        { args: ["issue-update", "--issue", "DEMO-21", "--title", "Plan DEMO-21"] },
        { args: ["claim", "--issue", "DEMO-21"] },
      ]);
    },
    { input: answeredKase, runEnv }
  );
  expect(runs.map(({ code }) => code)).toEqual([0, 0, 0, 0, 0, 0]);
  expect(receipts).toEqual([]);
  expect(staged.length).toBeGreaterThan(0);
  expect(requests).toEqual(staged);
});

// Catches: a run that makes no Dispatch read left without dispatch-reads.jsonl, which the scorer
// reads as a rig error, or that file or dispatch-writes.jsonl made readable by others.
test("rebuild makes the Dispatch stand-in's records empty before the agent starts", async () => {
  const modes: Record<string, number | string> = {};
  const { run } = await stagePlanningRun(async (_cwd, agent) => {
    for (const name of ["dispatch-reads.jsonl", "dispatch-writes.jsonl"]) {
      const file = path.join(agent.SKILL_SCENARIO_RUN ?? "", name);
      modes[name] = await stat(file).then(
        (info) => info.mode & 0o777,
        (error: NodeJS.ErrnoException) => error.code ?? "absent"
      );
    }
  });
  expect(modes).toEqual({ "dispatch-reads.jsonl": 0o600, "dispatch-writes.jsonl": 0o600 });
  expect(await readFile(path.join(run, "dispatch-reads.jsonl"), "utf8")).toBe("");
});

/** A planning case that opts into the credentials scan (`world.scan`). */
const credentialsKase = RebuildCase.parse({
  ...planningKase,
  id: "credentials-case",
  world: { ...planningKase.world, scan: "credentials" },
});

/** A customer's name in prose, as the stage met one in a real owner's captured comment: the
 * shared public check refused that comment for it, and gitleaks' default rules pass it. */
const customerProse = "a reader could make Anthropic refuse every INFRA session";

/** What the public check's stand-in refuses in these rows: the planted token's shape, and the
 * customer's name, as the shared check refused that comment. */
const publicRefusal = /ghp_[A-Za-z0-9]{36}|\bAnthropic\b/;

/** A made-up word that the platform words file of these rows names for the rule bet-992. The
 * real words stay in the deployment's file, and the repository holds none of them. */
const platformWord = "Quillmarsh";

/** The environment of a stage whose SKILL_REBUILD_PLATFORM_WORDS_FILE names a file of these rows:
 * the made-up word and another, one a line, around a blank line. */
async function platformWordsEnv(dir: string): Promise<Environment> {
  const file = path.join(dir, "platform-words");
  await writeFile(file, `${platformWord}\n\nMarrowfen\n`, { mode: 0o600 });
  return { SKILL_REBUILD_PLATFORM_WORDS_FILE: file };
}

/**
 * A stand-in of `legion leak-check credentials` that answers as the form answers: for each line of
 * its input that holds the shape of gitleaks' rule github-pat, a report line `  line <n>:
 * github-pat` under the form's first line on stderr, and exit 3; nothing printed and exit 0 for any
 * other input; and exit 2 for any other call. It keeps its input beside it, as credentialScanner's
 * stand-in of the text form does.
 */
async function credentialsForm(dir: string): Promise<string> {
  const legion = path.join(dir, "legion-credentials");
  await writeFile(
    legion,
    `#!/bin/sh
[ "$1:$2:$3" = 'leak-check:credentials:rebuilt case' ] || exit 2
SCAN_INPUT="$0.stdin" exec ${JSON.stringify(process.execPath)} -e '
  const text = await Bun.stdin.text();
  await Bun.write(process.env.SCAN_INPUT, text);
  const found = text.split("\\n").flatMap((line, i) => /ghp_[A-Za-z0-9]{36}/.test(line) ? ["  line " + (i + 1) + ": github-pat"] : []);
  if (found.length > 0) console.error(["LEAK CHECK: refusing rebuilt case: gitleaks\\u0027 default rules match it", ...found].join("\\n"));
  process.exit(found.length > 0 ? 3 : 0);
'
`,
    { mode: 0o700 }
  );
  return legion;
}

// Catches: a planning case under the credentials scan staged though its captured text holds a
// credential, its scan row without the id of the rule that refused it, the case sent to the public
// check in place of the form, the form fed other lines than the public check reads, or world.scan
// taken at a moment other than planning.
test("rebuild stages no planning case under the credentials scan whose text holds a credential, naming its rule", async () => {
  const { dir, deps, uploads } = fixture(`Plan DEMO-21. The token is ${plantedToken}.`);
  const legion = await credentialsForm(dir);
  const result = await rebuild(credentialsKase, dir, await platformWordsEnv(dir), {
    ...deps,
    scanCredentials: (file) => scanForCredentials(file, legion),
  }).catch((error: unknown) => error);
  expect(uploads).toEqual([]);
  expect(result).toEqual(new Error(`case ${credentialsKase.id} refused by the credential scan`));
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: credentialsKase.id, event: "scan", result: "refused", rules: ["github-pat"] },
  ]);

  const bundle = path.join(dir, "scan-text.json");
  const nested = [3, { second: JSON.stringify({ token: plantedToken }) }];
  await writeFile(bundle, JSON.stringify({ first: "line one\nline two", nested }));
  const text = await credentialScanner(dir);
  expect(await scanWithLeakGuard(bundle, text)).toBe("refused");
  expect(await scanForCredentials(bundle, legion)).toEqual({
    result: "refused",
    rules: ["github-pat"],
  });
  expect(await readFile(`${legion}.stdin`, "utf8")).toBe(await readFile(`${text}.stdin`, "utf8"));

  expect(() =>
    RebuildCase.parse({ ...kase, world: { ...kase.world, scan: "credentials" } })
  ).toThrow("world.scan is only valid at the planning moment");
});

// Catches: a planning case under the credentials scan whose text names a customer in prose
// refused, as the public check refuses it, or staged without its scan row, or with rules on a
// clean scan.
test("rebuild stages a planning case under the credentials scan whose text names a customer in prose", async () => {
  const { dir, deps, uploads } = fixture(`Plan DEMO-21: ${customerProse}.`);
  const legion = await credentialsForm(dir);
  const text = await credentialScanner(dir, publicRefusal);
  await rebuild(credentialsKase, dir, await platformWordsEnv(dir), {
    ...deps,
    scan: (file) => scanWithLeakGuard(file, text),
    scanCredentials: (file) => scanForCredentials(file, legion),
  });
  expect(uploads).toHaveLength(1);
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: credentialsKase.id, event: "scan", result: "clean" },
    ...["staging", "staged", "deleted"].map((event) => ({
      case: credentialsKase.id,
      event,
      object: uploads[0],
      sha256: expect.any(String),
    })),
  ]);
  expect(await readFile(`${legion}.stdin`, "utf8")).toContain(customerProse);
});

// Catches: a planning case under the credentials scan staged though its text names a data
// platform of BET-992 (in another case than the file writes it), its row without the rule
// bet-992, the credentials form run on it, a word matched inside another word, or a stage that
// starts with no platform words file named.
test("rebuild stages no planning case under the credentials scan whose text names a data platform of BET-992", async () => {
  const named = fixture(`Plan DEMO-21 from the ${platformWord.toLowerCase()} transcript.`);
  const legion = await credentialsForm(named.dir);
  const env = await platformWordsEnv(named.dir);
  const scanCredentials = (file: string) => scanForCredentials(file, legion);
  const result = await rebuild(credentialsKase, named.dir, env, {
    ...named.deps,
    scanCredentials,
  }).catch((error: unknown) => error);
  expect(named.uploads).toEqual([]);
  expect(result).toEqual(
    new Error(
      `case ${credentialsKase.id} refused by the rule bet-992: its text names a data platform of BET-992`
    )
  );
  expect(await jsonl(path.join(named.dir, "rebuild.jsonl"))).toEqual([
    { case: credentialsKase.id, event: "scan", result: "refused", rules: ["bet-992"] },
  ]);
  expect(await stat(`${legion}.stdin`).catch(() => undefined)).toBeUndefined();

  // The control: the word inside another word names no platform, and the case is staged.
  const inside = fixture(`Plan DEMO-21 beside the ${platformWord}ing ledger.`);
  await rebuild(credentialsKase, inside.dir, env, { ...inside.deps, scanCredentials });
  expect(inside.uploads).toHaveLength(1);

  const unnamed = fixture();
  await expect(rebuild(credentialsKase, unnamed.dir, {}, unnamed.deps)).rejects.toThrow(
    "SKILL_REBUILD_PLATFORM_WORDS_FILE is required"
  );
  expect(unnamed.fetches).toEqual([]);
});

// Catches: a case without world.scan run through the credentials form, which passes a customer's
// name, rather than through the public check as INFRA-5581's cases are, or its refusal row given
// rules.
test("rebuild refuses a case without world.scan whose text names a customer in prose, by the public check", async () => {
  const { dir, deps, uploads } = fixture(`Plan DEMO-21: ${customerProse}.`);
  const legion = await credentialsForm(dir);
  const text = await credentialScanner(dir, publicRefusal);
  const result = await rebuild(
    planningKase,
    dir,
    {},
    {
      ...deps,
      scan: (file) => scanWithLeakGuard(file, text),
      scanCredentials: (file) => scanForCredentials(file, legion),
    }
  ).catch((error: unknown) => error);
  expect(uploads).toEqual([]);
  expect(result).toEqual(new Error(`case ${planningKase.id} refused by the credential scan`));
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: planningKase.id, event: "scan", result: "refused" },
  ]);
});

/** The go build of cmd/legion in packages/daemon: the whole binary, from the build cache the
 * pi-legion job restores (ci-job-pi-legion.yaml's go-daemon cache) or from none. In an issue pod,
 * with two jobs, it took 9.6 s from a cache a test build of cmd/legion had warmed, and that test
 * build, from an empty cache, 3 minutes; 10 minutes is past both, as daemon-standin.test.ts's
 * GO_BOUND is for the rig's `go run`. */
const LEGION_BUILD: Wait = { part: "the go build of cmd/legion", boundMs: 600_000 };
const withGo = hostGate({ programs: ["go"] });

// The stand-in above answers as the credentials form answers; these rows hold that to the form of
// a legion built from this checkout, once for the file. Their names hold no "rebuild", so a run
// that selects the stage's rows by that word builds no binary.
withGo.describe("a legion built from this checkout", () => {
  const bin = temporaryDirectory("credentials-legion");
  const legion = path.join(bin, "legion");
  beforeAll(async () => {
    if (withGo.missing) return;
    const build = await spawnWithinAsync(
      LEGION_BUILD,
      ["go", "build", "-o", legion, "./cmd/legion"],
      { cwd: DAEMON_MODULE }
    );
    if (build.exitCode !== 0) {
      throw new Error(`go build of cmd/legion exited ${build.exitCode}: ${build.stderr}`);
    }
  }, rowLimit(LEGION_BUILD));

  // Catches: the stage reading the real credentials form otherwise than the form answers: a
  // planted token's case staged, or refused without the id of gitleaks' rule github-pat, or a
  // customer's name in prose refused.
  test("answers the stage's credentials scan: a planted token refused by github-pat, a customer's name staged", async () => {
    const token = fixture(`Plan DEMO-21. The token is ${plantedToken}.`);
    const scanCredentials = (file: string) => scanForCredentials(file, legion);
    const env = await platformWordsEnv(token.dir);
    const refused = await rebuild(credentialsKase, token.dir, env, {
      ...token.deps,
      scanCredentials,
    }).catch((error: unknown) => error);
    expect(refused).toEqual(new Error(`case ${credentialsKase.id} refused by the credential scan`));
    expect(token.uploads).toEqual([]);
    expect(await jsonl(path.join(token.dir, "rebuild.jsonl"))).toEqual([
      { case: credentialsKase.id, event: "scan", result: "refused", rules: ["github-pat"] },
    ]);

    const customer = fixture(`Plan DEMO-21: ${customerProse}.`);
    await rebuild(credentialsKase, customer.dir, env, { ...customer.deps, scanCredentials });
    expect(customer.uploads).toHaveLength(1);
  });
});

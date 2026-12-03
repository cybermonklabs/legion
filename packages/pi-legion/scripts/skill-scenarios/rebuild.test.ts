import { afterEach, expect, setDefaultTimeout, test } from "bun:test";
import { mkdir, readdir, readFile, stat, writeFile } from "node:fs/promises";
import path from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { spawnWithin, spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { gitEnvironment } from "./case-patch";
import { captureDispatch, RebuildCase, rebuild, runStagedCase, scanWithLeakGuard } from "./rebuild";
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
  const access = "fixture-access";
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
  await writeFile(projected, "stand-in-machine-token\n", { mode: 0o600 });
  const env = {
    HOME: dir,
    DISPATCH_URL: dispatch,
    DISPATCH_TOKEN: "not-the-read-trade",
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
          expect(agent.GITHUB_API_URL).toBeUndefined();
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

async function credentialScanner(dir: string, rule: RegExp = /ghp_[A-Za-z]{36}/): Promise<string> {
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
  const { dir, deps, uploads } = fixture(`ghp_${"m".repeat(36)}`);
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
      github: [{ match: "^gh pr view 1 --json body$", stdout: { body: `ghp_${"m".repeat(36)}` } }],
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

test("rebuild stages no case whose patch holds a credential shape", async () => {
  const { dir, deps, uploads } = fixture();
  const legion = await credentialScanner(dir);
  const { input, fetchCommits } = await patchFixture(dir);
  const patch = input.patch.replace("+after\n", `+ghp_${"m".repeat(36)}\n`);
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

async function collectStrings(root: string): Promise<string[]> {
  const texts: string[] = [];
  const visit = async (target: string) => {
    const info = await stat(target).catch(() => undefined);
    if (!info) return;
    if (info.isDirectory()) {
      for (const entry of await readdir(target)) {
        await visit(path.join(target, entry));
      }
    } else if (info.isFile()) {
      texts.push(await readFile(target, "utf8"));
    }
  };
  await visit(root);
  return texts;
}

async function brokerDispatchFixture(
  dir: string,
  respond: (route: string, headers: Record<string, string>) => Response
) {
  const access = "fixture-access";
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
  await writeFile(projected, "stand-in-machine-token\n", { mode: 0o600 });
  return {
    HOME: dir,
    DISPATCH_URL: dispatch,
    DISPATCH_SESSION_ID: "demo-rebuild",
    AGENT_SECRETS_URL: broker,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
  };
}

const plantedToken = `ghp_${"m".repeat(36)}`;
const escapedToken = `\\u0067hp_${"m".repeat(36)}`;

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
])(
  "rebuild refuses a case with $name under a word-bounded scan rule",
  async ({ input, commentsBody }) => {
    const { dir, deps, uploads } = fixture();
    const legion = await credentialScanner(dir, /\bghp_[A-Za-z]{36}\b/);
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

test("rebuild hands no stored task text to the launcher", async () => {
  const marker = "STORED-TASK-UNIQUE-MARKER-8b4d2c";
  const { dir, deps, objects } = fixture(`Only for role check: ${marker}`);
  const run = path.join(dir, "run");
  let sawEnv: Readonly<Record<string, string | undefined>> = {};
  const sawTexts: string[] = [];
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
          { PATH: process.env.PATH },
          async (cwd, env) => {
            sawEnv = env;
            const roots = new Set([cwd, run, env.HOME, env.TMPDIR].filter((p): p is string => !!p));
            for (const root of roots) {
              sawTexts.push(...(await collectStrings(root)));
            }
          },
          checkout
        );
      },
    }
  );
  expect(Object.keys(sawEnv)).not.toContain("SKILL_REBUILD_TASK_FILE");
  for (const value of Object.values(sawEnv)) {
    expect(value ?? "").not.toContain(marker);
  }
  for (const text of sawTexts) {
    expect(text).not.toContain(marker);
  }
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
    if (route === absentPath) return Response.json({ error: "not found" }, { status: 404 });
    if (route === forbiddenPath) return Response.json({ error: "forbidden" }, { status: 403 });
    if (route === wrongCutPath) {
      return Response.json([], { headers: { [DISPATCH_AS_OF_HEADER]: "2026-01-01T00:00:01Z" } });
    }
    if (route === outagePath) return new Response("busy", { status: 503 });
    return new Response(null, { status: 404 });
  });
  let recordedAbsentStatus: number | undefined;
  await rebuild({ ...kase, dispatchReads: [absentPath] }, kept.dir, env, {
    ...kept.deps,
    dispatch: captureDispatch,
    async runJobs(object) {
      await runStagedCase(
        stagedObject(kept.objects, object),
        path.join(kept.dir, "run"),
        env,
        async (_cwd, agent) => {
          recordedAbsentStatus = (await fetch(`${agent.DISPATCH_URL}${absentPath}`)).status;
        },
        checkout
      );
    },
  });
  expect(kept.uploads).toHaveLength(1);
  expect(recordedAbsentStatus).toBe(404);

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

test("rebuild refuses a nanosecond case time before fetching commits", () => {
  expect(() => RebuildCase.parse({ ...kase, at: "2026-01-01T00:00:00.1234567Z" })).toThrow(
    "at must have at most six fractional digits"
  );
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
  const legion = await credentialScanner(refused.dir, /\bghp_[A-Za-z]{36}\b/);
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

test("runStagedCase writes rebuilt-from.json before checkout", async () => {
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

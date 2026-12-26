import { afterEach, beforeAll, expect, setDefaultTimeout, test } from "bun:test";
import { createHash } from "node:crypto";
import { link, mkdir, readFile, rename, stat, symlink, writeFile } from "node:fs/promises";
import path from "node:path";
import {
  DISPATCH_AS_OF_TOKEN_NOT_SERVED,
  DISPATCH_READ_ONLY_TOKEN,
} from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_AS_OF_HEADER,
  DISPATCH_AS_OF_NOT_SERVED,
  DISPATCH_ASKS_HEADER,
  DISPATCH_INVALID_AS_OF,
} from "@legion/contracts/dispatch-api-limits";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { spawnWithin, spawnWithinAsync, type Wait } from "@legion/test-fixtures/row-clock";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { prebuiltProgram } from "../../test/prebuilt";
import { BLOCK_SCHEMA_ROUTE } from "./block-schema";
import { type Checkout, gitEnvironment, MainAtRefusal } from "./case-patch";
import { scanForCredentials, scanWithLeakGuard } from "./credential-scans";
import { DAEMON_MODULE } from "./daemon-pane";
import { captureDispatch, type PresentAnswer, SEARCH_TIMEOUT } from "./dispatch-capture";
import {
  builtParserCheck,
  capturedAnswer,
  dispatchIssue,
  parserFor,
  plansPath,
  repositoryParser,
} from "./dispatch-fixtures";
import { artifactSlug } from "./dispatch-model";
import { type CapturedRead, DispatchReadLine } from "./owner-cases-contracts";
import { parseInstant } from "./production-dispatch";
import { type Environment, rebuild, runStagedCase } from "./rebuild";
import { RebuildCase, StagedCase, servedCommit } from "./rebuild-case";
import type { WorldGate } from "./scored-runs-contracts";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

const parser = repositoryParser();
const agentStandIn = { ...SCRIPT_RUN, part: "the agent stand-in" };
fileRowLimit(agentStandIn);
setDefaultTimeout(60_000);

const fresh = temporaryDirectories("rebuild");
const servers: Server<undefined>[] = [];
afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
}, 185_000);

function listen(fetch: (request: Request) => Response | Promise<Response>): string {
  const server = Bun.serve({ hostname: loopbackHost(), port: 0, fetch });
  servers.push(server);
  return server.url.origin;
}

function withPull(input: RebuildCase) {
  const { world } = input;
  if (world.moment === "planning") throw new Error("the fixture case's moment takes no world.pull");
  return { ...input, world };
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
const plantedHash = createHash("sha256").update("a token the rebuild tests plant");
// fixture-secret-next-line: fixed above github-pat's entropy bound, since the rows "rebuild stages no case that holds a credential shape" and the other credential-scan rows of this file need the leak guard to refuse it, and a random draw can fall below that bound
const plantedToken = `ghp_${plantedHash.digest("hex").slice(0, 36)}`;
const escapedToken = plantedToken.replace(/^g/, "\\u0067");
const wordBoundedPlantedShape = /\bghp_[A-Za-z0-9]{36}\b/;
const repositorySchema = new URL(
  "../../../envoy/internal/dispatch/pmdoc/schema/blocks.json",
  import.meta.url
);

function dispatchAnswering(issueBody: unknown, otherBody: unknown) {
  return async (_: unknown, paths: readonly string[]) => ({
    answers: paths.map((route) =>
      capturedAnswer(route, route === issuePath ? issueBody : otherBody)
    ),
    uncaptured: [],
  });
}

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
      parser: async (commit: string) =>
        builtParserCheck(commit, { glue: parser.glue, docsGlue: parser.docsGlue }),
      async fetchCommits(commits: readonly string[], directory: string) {
        fetches.push(commits);
        await mkdir(directory);
      },
      async mainAt(): Promise<never> {
        throw new Error("the stage read main's history for a case that is no catch-up case");
      },
      blockSchema: async (_commit: string, _directory: string) =>
        readFile(repositorySchema, "utf8"),
      dispatch: dispatchAnswering(issue, [before]),
      async present(): Promise<never> {
        throw new Error("the stage read Dispatch's present for a case that is no catch-up case");
      },
      async *transcript(sessionPath: string) {
        expect(sessionPath).toBe(kase.session.path);
        yield JSON.stringify({
          type: "message",
          id: kase.session.entry,
          timestamp: "2026-01-01T00:00:00.000Z",
          message: { role: "user", content: [{ type: "text", text: task }] },
        });
      },
      async repositoryId(): Promise<never> {
        throw new Error("the stage read GitHub for a case whose issue names its repository");
      },
      scan: async () => "clean" as const,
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

function textOf(read: CapturedRead | undefined): string | undefined {
  return read !== undefined && "body" in read ? read.body : undefined;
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

function githubIds(read: string[]) {
  const ids: Record<string, number> = {
    "cybermonklabs/legion": 1146927990,
    "sjawhar/legion": 1146927990,
    "example-org/other-repo": 1146927991,
  };
  return async (name: string) => {
    read.push(name);
    const id = ids[name];
    if (id === undefined) throw new Error(`GET https://api.github.com/repos/${name} answered 404`);
    return id;
  };
}

test("rebuild stages a case whose issue Dispatch names by an earlier name that GitHub resolves to the case's repository", async () => {
  const { dir, deps, objects } = fixture();
  const read: string[] = [];
  let staged: StagedCase | undefined;
  await rebuild(
    kase,
    dir,
    {},
    {
      ...deps,
      dispatch: dispatchAnswering({ ...issue, resolved_repo: "sjawhar/legion" }, [before]),
      repositoryId: githubIds(read),
      async runJobs(object) {
        staged = StagedCase.parse(JSON.parse(stagedObject(objects, object)));
      },
    }
  );
  expect(read).toEqual(["sjawhar/legion", "cybermonklabs/legion"]);
  expect(staged?.issue).toEqual(kase.issue);
  const issueRead = textOf(staged?.dispatch.find((each) => each.path === issuePath));
  expect(JSON.parse(issueRead ?? "null")).toMatchObject({ resolved_repo: "sjawhar/legion" });
});

test("rebuild refuses a case whose issue Dispatch names in a repository GitHub resolves to another id", async () => {
  const { dir, deps, uploads } = fixture();
  const read: string[] = [];
  const result = await rebuild(
    kase,
    dir,
    {},
    {
      ...deps,
      dispatch: dispatchAnswering({ ...issue, resolved_repo: "example-org/other-repo" }, [before]),
      repositoryId: githubIds(read),
    }
  ).catch((error: unknown) => error);
  expect(result).toEqual(
    new Error(
      "cannot rebuild repository example-org/other-repo; only cybermonklabs/legion is supported"
    )
  );
  expect(read).toEqual(["example-org/other-repo", "cybermonklabs/legion"]);
  expect(uploads).toEqual([]);
});

test("rebuild refuses a case whose repository's earlier name GitHub could not be read for, naming the read", async () => {
  const { dir, deps, uploads } = fixture();
  const result = await rebuild(
    kase,
    dir,
    {},
    {
      ...deps,
      dispatch: dispatchAnswering({ ...issue, resolved_repo: "sjawhar/legion" }, [before]),
      async repositoryId(name) {
        throw new Error(`GET https://api.github.com/repos/${name} answered 503`);
      },
    }
  ).catch((error: unknown) => error);
  expect(result).toEqual(
    new Error(
      "cannot rebuild repository sjawhar/legion: GitHub's read of the repository sjawhar/legion failed: GET https://api.github.com/repos/sjawhar/legion answered 503"
    )
  );
  expect(uploads).toEqual([]);
});

test("rebuild stages the case's block schema: its own read of the schema route, else the file at its commit", async () => {
  const { dir, deps, objects } = fixture();
  const atCommit = JSON.stringify({ version: 2, types: [{ name: "callout", attributes: {} }] });
  const asked: string[][] = [];
  let served: { status: number; body: string } | undefined;
  await rebuild(
    kase,
    dir,
    {},
    {
      ...deps,
      async blockSchema(commit, directory) {
        asked.push([commit, path.basename(directory)]);
        return atCommit;
      },
      async runJobs(object) {
        await runStagedCase(
          stagedObject(objects, object),
          path.join(dir, "run"),
          {},
          async (_cwd, agent) => {
            const response = await fetch(`${agent.DISPATCH_URL}${BLOCK_SCHEMA_ROUTE}`);
            served = { status: response.status, body: await response.text() };
          },
          { checkout }
        );
      },
    }
  );
  expect(asked).toEqual([[kase.commit, "repository"]]);
  expect(served).toEqual({ status: 200, body: atCommit });

  const own = fixture();
  const captured = JSON.stringify({ version: 1, types: [{ name: "ask", attributes: {} }] });
  let staged: StagedCase | undefined;
  await rebuild(
    {
      ...kase,
      world: { ...kase.world, dispatch: [{ path: BLOCK_SCHEMA_ROUTE, body: captured }] },
    },
    own.dir,
    {},
    {
      ...own.deps,
      async blockSchema(): Promise<never> {
        throw new Error("the stage read the commit's schema of a case that holds its own");
      },
      async runJobs(object) {
        staged = StagedCase.parse(JSON.parse(stagedObject(own.objects, object)));
      },
    }
  );
  expect(staged?.dispatch.filter((read) => read.path === BLOCK_SCHEMA_ROUTE)).toEqual([
    { path: BLOCK_SCHEMA_ROUTE, status: 200, contentType: "application/json", body: captured },
  ]);

  const broken = fixture();
  const refused = await rebuild(
    kase,
    broken.dir,
    {},
    {
      ...broken.deps,
      blockSchema: async () => JSON.stringify({ version: 1 }),
    }
  ).catch((error: unknown) => error);
  expect(refused).toBeInstanceOf(Error);
  expect(broken.uploads).toEqual([]);
});

test("rebuild stages the block schema of the commit Dispatch served where the world names it, else the case's commit's", async () => {
  const served = "d".repeat(40);
  const schemaAt = (commit: string) =>
    JSON.stringify({
      version: 1,
      types: [{ name: commit === served ? "callout" : "ask", attributes: {} }],
    });
  const stage = async (world: Record<string, unknown>) => {
    const { dir, deps, objects, fetches } = fixture();
    const asked: string[][] = [];
    let staged: StagedCase | undefined;
    await rebuild(
      RebuildCase.parse({ ...planningKase, world: { ...planningKase.world, ...world } }),
      dir,
      {},
      {
        ...deps,
        async blockSchema(commit, directory) {
          asked.push([commit, path.basename(directory)]);
          return schemaAt(commit);
        },
        async runJobs(object) {
          staged = StagedCase.parse(JSON.parse(stagedObject(objects, object)));
        },
      }
    );
    return {
      fetches,
      asked,
      served: staged === undefined ? undefined : servedCommit(staged.world),
      schema: textOf(staged?.dispatch.find((read) => read.path === BLOCK_SCHEMA_ROUTE)),
    };
  };
  expect(await stage({ served })).toEqual({
    fetches: [[planningKase.commit, served]],
    asked: [[served, "repository"]],
    served,
    schema: schemaAt(served),
  });

  expect(await stage({ served: planningKase.commit })).toEqual({
    fetches: [[planningKase.commit]],
    asked: [[planningKase.commit, "repository"]],
    served: planningKase.commit,
    schema: schemaAt(planningKase.commit),
  });
  expect(await stage({})).toEqual({
    fetches: [[planningKase.commit]],
    asked: [[planningKase.commit, "repository"]],
    served: undefined,
    schema: schemaAt(planningKase.commit),
  });

  expect(() => RebuildCase.parse({ ...kase, world: { ...kase.world, served } })).toThrow(
    "world.served is not valid at the reviewing moment, only at planning"
  );
});

// If this test fails because it is brittle, delete it.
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
      const staged = StagedCase.parse(JSON.parse(bundle));
      expect(staged.world).toEqual(input.world);
      const body = textOf(staged.dispatch.find((read) => read.path === commentsPath));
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
        { checkout }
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
        { checkout: checkoutWithCommit }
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

const GITHUB_PAT = /ghp_[A-Za-z0-9]{36}/;

async function scannerStandIn(
  dir: string,
  name: string,
  form: string,
  judge: string
): Promise<string> {
  const legion = path.join(dir, name);
  await writeFile(
    legion,
    `#!/bin/sh
[ "$1:$2:$3" = 'leak-check:${form}:rebuilt case' ] || exit 2
SCAN_INPUT="$0.stdin" exec ${JSON.stringify(process.execPath)} -e '
  const text = await Bun.stdin.text();
  await Bun.write(process.env.SCAN_INPUT, text);
${judge}
'
`,
    { mode: 0o700 }
  );
  return legion;
}

async function credentialScanner(dir: string, rule: RegExp = GITHUB_PAT): Promise<string> {
  return scannerStandIn(
    dir,
    "legion",
    "text",
    `process.exit(${rule.toString()}.test(text) ? 3 : 0);`
  );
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
            { checkout }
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
    ...stagedRows(kase.id, uploads[0]),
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
            { checkout }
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
    "world.phase is not valid at the reviewing moment, only at notice"
  );
  const notice = RebuildCase.parse({
    ...kase,
    world: { ...kase.world, moment: "notice", phase },
  });
  expect(notice.world).toMatchObject({ moment: "notice", phase });
});

const stackedPull = { ...kase.world.pull, base: "legion/DEMO-20" };
const stackedBase = {
  baseIssue: "DEMO-20",
  baseNumber: 2,
  baseHead: "d".repeat(40),
  baseSource: "gh pr view 2 at the cut: OPEN, its head legion/DEMO-20, its body names DEMO-20",
};
const stacked = {
  ...kase,
  id: "W8-1-example",
  world: { ...kase.world, role: "merger", moment: "merging", pull: stackedPull },
};

test("rebuild stages a merge-stacked case only with the record of its base pull request", () => {
  const withBasePull = (pull: object) => ({ ...stacked, world: { ...stacked.world, pull } });
  const parsed = withPull(RebuildCase.parse(withBasePull({ ...stackedPull, ...stackedBase })));
  expect(parsed.world.pull).toEqual({
    ...stackedPull,
    ...stackedBase,
  });
  for (const [pull, refusal] of [
    [stackedPull, "merge-stacked needs the open pull request of another issue"],
    [{ ...stackedPull, baseHead: stackedBase.baseHead }, "the record lacks baseIssue, baseNumber"],
    [{ ...stackedPull, ...stackedBase, baseIssue: "DEMO-21" }, "DEMO-21 is the case's own issue"],
    [{ ...stackedPull, ...stackedBase, baseNumber: 1 }, "baseNumber 1 is the case's own"],
    [{ ...stackedPull, ...stackedBase, baseNumber: 0 }, "baseNumber"],
    [{ ...stackedPull, ...stackedBase, baseHead: "d".repeat(39) }, "baseHead"],
    [{ ...stackedPull, ...stackedBase, baseHead: "D".repeat(40) }, "baseHead"],
    [{ ...stackedPull, ...stackedBase, baseSource: "" }, "baseSource"],
    [{ ...stackedPull, ...stackedBase, base: "main" }, "the base branch main is the default"],
  ] as const)
    expect(() => RebuildCase.parse(withBasePull(pull))).toThrow(refusal);
  expect(() =>
    RebuildCase.parse({
      ...kase,
      world: { ...kase.world, pull: { ...kase.world.pull, baseIssue: "DEMO-20" } },
    })
  ).toThrow("the record lacks baseNumber");
});

test("rebuild run refuses a merge-stacked bundle without its base record before it launches", async () => {
  const dir = fresh();
  const staged = (pull: object) =>
    JSON.stringify({
      version: 1,
      id: stacked.id,
      issue: kase.issue,
      commit: kase.commit,
      at: kase.at,
      task: "Phase: merging",
      dispatch: [],
      world: { ...stacked.world, pull },
    });
  const launched: string[] = [];
  const launch = async (cwd: string) => {
    launched.push(cwd);
  };
  const refused = path.join(dir, "refused");
  const run = runStagedCase(staged(stackedPull), refused, {}, launch, { checkout });
  await expect(run).rejects.toThrow("merge-stacked needs the open pull request of another issue");
  expect(launched).toEqual([]);
  await expect(stat(refused)).rejects.toThrow();
  await runStagedCase(
    staged({ ...stackedPull, ...stackedBase }),
    path.join(dir, "run"),
    {},
    launch,
    { checkout }
  );
  expect(launched).toHaveLength(1);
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
          return {
            answers: paths.map((route) => ({
              path: route,
              status: 200,
              contentType: "application/json",
              body: route === issuePath ? JSON.stringify(issue) : commentsBody,
            })),
            uncaptured: [],
          };
        },
        scan: (file) => scanWithLeakGuard(file, legion),
      }
    ).catch((error: unknown) => error);
    expect(uploads).toEqual([]);
    expect(result).toEqual(new Error(`case ${input.id} refused by the credential scan`));
    expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
      { case: input.id, event: "scan", result: "refused" },
    ]);
  },
  185_000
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
        evidence: { failedCheck: "STORED-TASK-UNIQUE-MARKER-evidence" },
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
  },
  185_000
);

// If this test fails because it is brittle, delete it.
test("rebuild keeps a 404 at the cut, refuses other non-answers with status, and refuses a wrong cut", async () => {
  const absentPath = `${issuePath}/artifacts`;
  const forbiddenPath = `${issuePath}/events`;
  const wrongCutPath = `${issuePath}/messages`;
  const outagePath = `${issuePath}/asks`;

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
        const staged = StagedCase.parse(JSON.parse(stagedObject(kept.objects, object)));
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
        { checkout }
      );
    },
  });
  expect(replayed).toEqual(rawBytes);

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
          const answers = paths.map((route) =>
            route === issuePath
              ? capturedAnswer(route, issue)
              : {
                  path: route,
                  status: 200,
                  contentType: "application/octet-stream",
                  bodyBase64: badBytes.toString("base64"),
                }
          );
          return { answers, uncaptured: [] };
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
          await runStagedCase(stagedObject(objects, object), run, {}, async () => {}, {
            checkout: async () => {
              throw checkoutError;
            },
          });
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
      async *transcript() {
        yield JSON.stringify({ type: "session", id: "sess-1" });
        yield JSON.stringify({
          type: "message",
          id: kase.session.entry,
          timestamp: "2026-01-01T00:00:00.000Z",
          message: { role: "user", content: bareTask },
        });
      },
      async runJobs(object) {
        stagedBundle = JSON.parse(stagedObject(objects, object));
      },
    }
  );
  expect(stagedBundle).toMatchObject({ task: bareTask });
});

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
const liveTextToken = `sha256:${"a".repeat(64)}`;

function planningDocument(id: string, key: string, name: string, kind: string) {
  return {
    id,
    slug: artifactSlug(name),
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
    token: liveTextToken,
    version: 1,
    asks: [],
  });
  return {
    "/api/v1/issues/DEMO-1": dispatchIssue("DEMO-1", null, { created_at: planningStart }),
    "/api/v1/issues/DEMO-20": dispatchIssue("DEMO-20", "DEMO-1", {
      artifacts: [design],
      created_at: planningStart,
    }),
    "/api/v1/issues/DEMO-21": dispatchIssue("DEMO-21", "DEMO-20", {
      artifacts: [spec, notes],
      created_at: planningStart,
    }),
    "/api/v1/issues/DEMO-22": dispatchIssue("DEMO-22", "DEMO-20", { created_at: planningStart }),
    "/api/v1/issues/DEMO-1/events?after=2&limit=10": [],
    "/api/v1/issues/DEMO-20/events?after=2&limit=10": [],
    "/api/v1/issues/DEMO-21/events?after=2&limit=10": events,
    "/api/v1/issues/DEMO-22/events?after=2&limit=10": [],
    "/api/v1/issues/DEMO-1/events": [],
    "/api/v1/issues/DEMO-20/events": [],
    "/api/v1/issues/DEMO-21/events": events,
    "/api/v1/issues/DEMO-22/events": [],
    "/api/v1/issues/DEMO-1/comments": [],
    "/api/v1/issues/DEMO-20/comments": [],
    "/api/v1/issues/DEMO-21/comments": present
      ? [planningComment, laterComment]
      : [planningComment],
    "/api/v1/issues/DEMO-22/comments": [],
    "/api/v1/issues/DEMO-1/asks": [],
    "/api/v1/issues/DEMO-20/asks": [],
    "/api/v1/issues/DEMO-21/asks": [],
    "/api/v1/issues/DEMO-22/asks": [],
    "/api/v1/comments/cmt-1": { comment: planningComment, replies: [] },
    "/api/v1/issues/DEMO-1/artifacts": [],
    "/api/v1/issues/DEMO-20/artifacts": [design],
    "/api/v1/issues/DEMO-21/artifacts": [spec, notes],
    "/api/v1/issues/DEMO-22/artifacts": [],
    "/api/v1/artifacts/art-20/text": text("# Design of DEMO-20\n"),
    "/api/v1/artifacts/art-21/text": text("# Spec of DEMO-21\n"),
    "/api/v1/artifacts/art-20/text?blocks=true": {
      ...text("# Design of DEMO-20\n"),
      blocks: [{ id: "b-design-title", type: "heading", from: 0, to: 19 }],
    },
    "/api/v1/artifacts/art-21/text?blocks=true": {
      ...text("# Spec of DEMO-21\n"),
      blocks: [{ id: "b-spec-title", type: "heading", from: 0, to: 17 }],
    },
    "/api/v1/artifacts/art-22/versions/1": "Notes on DEMO-21.\n",
  };
}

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

const plansRoute = plansPath("DEMO");
const plansUntil = `${plansRoute}&until=${encodeURIComponent(planningKase.at)}`;
const atTheCut = `as_of=${encodeURIComponent(planningKase.at)}`;
const boardRoute = "/api/v1/projects/DEMO/legion/board";
const searchRoute = "/api/v1/search/results?q=stale+reads";

type Refusal = { status: number; code: string };

async function planningDispatch(
  dir: string,
  mode: "broker" | "query",
  {
    absent = [],
    boardRefusal,
    plans = [
      finishedIssue("DEMO-6", "2026-01-03T00:00:00Z"),
      finishedIssue("DEMO-5", "2025-12-20T00:00:00Z"),
    ],
    searchCode = SEARCH_TIMEOUT,
    world = {},
  }: {
    absent?: readonly string[];
    boardRefusal?: Refusal;
    plans?: readonly { closed_at: string }[];
    searchCode?: string;
    world?: Record<string, unknown>;
  } = {}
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
    const board = url.pathname === boardRoute;
    if (board || url.pathname === "/api/v1/projects/DEMO/plans") {
      if (cut !== null) {
        const { status, code } =
          board && boardRefusal !== undefined
            ? boardRefusal
            : tokenCut !== null
              ? { status: 403, code: DISPATCH_AS_OF_TOKEN_NOT_SERVED }
              : { status: 400, code: DISPATCH_AS_OF_NOT_SERVED };
        return Response.json({ error: "this route holds no history", code }, { status });
      }
      if (board) return Response.json({ project: "DEMO", columns: [] });
      const until = url.searchParams.get("until");
      const issues = plans.filter((issue) => until === null || issue.closed_at < until);
      return Response.json({
        project: "DEMO",
        issues,
        total: issues.length,
        finished_total: issues.length,
      });
    }
    if (url.pathname === "/api/v1/search/results") {
      return Response.json(
        {
          error: "the search statement ran past its bound, so nothing was found",
          code: searchCode,
        },
        { status: 503 }
      );
    }
    if (request.headers.get(DISPATCH_ASKS_HEADER) === "1") asked.push(url.pathname);
    const route = `${url.pathname}${url.search}`;
    const answer = absent.includes(route)
      ? undefined
      : { ...planningWorld(cut === null), ...world }[route];
    if (answer === undefined) {
      return Response.json({ error: "not found", code: "NOT_FOUND" }, { status: 404 });
    }
    const headers: Record<string, string> = cut === null ? {} : { [DISPATCH_AS_OF_HEADER]: cut };
    if (answer instanceof Uint8Array) {
      return new Response(answer, {
        headers: { ...headers, "content-type": "application/octet-stream" },
      });
    }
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

const planningReads = [
  "/api/v1/issues/DEMO-21",
  "/api/v1/issues/DEMO-21/comments",
  "/api/v1/issues/DEMO-21/asks",
  "/api/v1/issues/DEMO-21/artifacts",
  "/api/v1/issues/DEMO-21/events",
  "/api/v1/issues/DEMO-21/events?after=2&limit=10",
  "/api/v1/artifacts/art-21/text",
  "/api/v1/artifacts/art-21/text?blocks=true",
  "/api/v1/artifacts/art-22/versions/1",
  plansRoute,
  "/api/v1/issues/DEMO-20",
  "/api/v1/issues/DEMO-20/comments",
  "/api/v1/issues/DEMO-20/asks",
  "/api/v1/issues/DEMO-20/artifacts",
  "/api/v1/issues/DEMO-20/events",
  "/api/v1/issues/DEMO-22",
  "/api/v1/issues/DEMO-22/comments",
  "/api/v1/issues/DEMO-22/asks",
  "/api/v1/issues/DEMO-22/artifacts",
  "/api/v1/issues/DEMO-22/events",
  "/api/v1/comments/cmt-1",
  "/api/v1/issues/DEMO-20/events?after=2&limit=10",
  "/api/v1/artifacts/art-20/text",
  "/api/v1/artifacts/art-20/text?blocks=true",
  "/api/v1/issues/DEMO-1",
  "/api/v1/issues/DEMO-1/comments",
  "/api/v1/issues/DEMO-1/asks",
  "/api/v1/issues/DEMO-1/artifacts",
  "/api/v1/issues/DEMO-1/events",
  "/api/v1/issues/DEMO-22/events?after=2&limit=10",
  "/api/v1/issues/DEMO-1/events?after=2&limit=10",
];

// If this test fails because it is brittle, delete it.
test("rebuild requires world.pull and world.anchors at every moment but planning, and takes the planning members at planning alone", () => {
  expect(planningKase.world).not.toHaveProperty("pull");
  expect(planningKase.world).not.toHaveProperty("anchors");
  const bare = { ...kase.world, pull: undefined, anchors: undefined };
  expect(() => RebuildCase.parse({ ...kase, world: bare })).toThrow(
    "world.pull is required at every moment but planning"
  );
  expect(() => RebuildCase.parse({ ...kase, world: bare })).toThrow(
    "world.anchors is required at every moment but planning"
  );
  const { pull, anchors } = kase.world;
  expect(() =>
    RebuildCase.parse({ ...planningKase, world: { ...planningKase.world, pull } })
  ).toThrow("world.pull is not valid at the planning moment, only at notice, retro, merging");
  expect(() =>
    RebuildCase.parse({ ...planningKase, world: { ...planningKase.world, anchors } })
  ).toThrow("world.anchors is not valid at the planning moment");
  const notice = { ...kase.world, moment: "notice", served: "d".repeat(40) };
  expect(() => RebuildCase.parse({ ...kase, world: notice })).toThrow(
    "world.served is not valid at the notice moment, only at planning"
  );
  expect(() =>
    RebuildCase.parse({ ...kase, world: { ...kase.world, pul: kase.world.pull } })
  ).toThrow("world.pul is no member of a case's world");
  expect(() => RebuildCase.parse({ ...kase, world: { ...kase.world, moment: "later" } })).toThrow(
    "world.moment must be one of retro, merging, notice"
  );
  const plans = (keys: string[]) =>
    RebuildCase.parse({ ...planningKase, world: { ...planningKase.world, plans: keys } });
  expect(() => plans(["DEMO-22"])).toThrow("world.plans must hold issue.key");
  expect(() => plans(["DEMO-21", "DEMO-21"])).toThrow("world.plans must name each issue once");
  expect(() => RebuildCase.parse({ ...kase, world: { ...kase.world, task: "inline" } })).toThrow(
    'Invalid input: expected \\"stored\\"'
  );
});

const securityReviewer = {
  name: "security-reviewer",
  type: "review",
  prompt: "You review a change for security. You report pass, or fail with each place.",
} as const;

test("rebuild takes world.roles at planning alone, each a role beyond Legion's own of a step's type, and only beside world.fact", () => {
  const world = { ...planningKase.world, roles: [securityReviewer] };
  expect(RebuildCase.parse({ ...planningKase, world }).world).toMatchObject({
    roles: [securityReviewer],
    fact: planningKase.world.fact,
  });
  const { fact: _fact, ...factless } = world;
  expect(() => RebuildCase.parse({ ...planningKase, world: factless })).toThrow(
    "world.fact must name the one fact the case changed where world.roles gives repository roles"
  );
  const accepted = (roles: unknown) =>
    RebuildCase.safeParse({ ...planningKase, world: { ...world, roles } }).success;
  expect([
    accepted([{ ...securityReviewer, name: "reviewer" }]),
    accepted([{ ...securityReviewer, name: "acceptance" }]),
    accepted([{ ...securityReviewer, name: "Security-Reviewer" }]),
    accepted([{ ...securityReviewer, type: "audit" }]),
    accepted([securityReviewer, securityReviewer]),
    accepted([{ ...securityReviewer, model: "anthropic/claude-opus-5-5" }]),
    accepted([]),
  ]).toEqual([false, false, false, false, false, false, false]);
  expect(() =>
    RebuildCase.parse({ ...kase, world: { ...kase.world, roles: [securityReviewer] } })
  ).toThrow("world.roles is not valid at the");
});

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
            { checkout }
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

const CATCH_UP_AT = "2026-12-01T00:00:00Z";
const CATCH_UP_ACTS = [
  { issue: "DEMO-22", document: "plan-md", version: 2 },
  { issue: "DEMO-21", document: "plan-md", version: 1 },
];
const ACTS_WRITTEN: Readonly<Record<string, string>> = {
  "/api/v1/issues/DEMO-22/artifacts/plan-md/versions/2": "2026-12-01T00:05:00Z",
  "/api/v1/issues/DEMO-21/artifacts/plan-md/versions/1": "2026-12-01T00:00:00.000001Z",
};

function catchUpKase(owner = "DEMO-20", at = CATCH_UP_AT): RebuildCase {
  return RebuildCase.parse({
    ...planningKase,
    at,
    session: { path: planningKase.session.path },
    world: { ...planningKase.world, owner, task: "catch-up", acts: CATCH_UP_ACTS },
  });
}

type Observed = readonly [issue: string, field: string, value: unknown, observedAt: string];

const LAST_CATCH_UP = "2026-11-30T23:00:00.000Z";

const HISTORY: readonly Observed[] = [
  ["DEMO-1", "tree", "DEMO-1", "2026-11-10T00:00:00Z"],
  ["DEMO-1", "phase", "planning", "2026-11-10T00:00:00Z"],
  ["DEMO-2", "tree", "DEMO-2", "2026-11-10T00:00:00Z"],
  ["DEMO-20", "tree", "DEMO-1", "2026-11-10T00:00:01Z"],
  ["DEMO-20", "phase", "admitted", "2026-11-10T00:00:01Z"],
  ["DEMO-21", "tree", "DEMO-1", "2026-11-11T00:00:00Z"],
  ["DEMO-23", "tree", "DEMO-1", "2026-11-11T00:00:01Z"],
  ["DEMO-23", "phase", "planning", "2026-11-11T00:00:01Z"],
  ["DEMO-30", "tree", "DEMO-1", "2026-11-11T00:00:02Z"],
  ["DEMO-30", "phase", "planning", "2026-11-11T00:00:02Z"],
  ["DEMO-31", "tree", "DEMO-1", "2026-11-11T00:00:03Z"],
  ["DEMO-31", "phase", "planning", "2026-11-11T00:00:03Z"],
  ["DEMO-32", "tree", "DEMO-2", "2026-11-11T00:00:04Z"],
  ["DEMO-32", "phase", "planning", "2026-11-11T00:00:04Z"],
  ["DEMO-30", "tree", "DEMO-2", "2026-11-20T00:00:00Z"],
  ["DEMO-31", "tree", null, "2026-11-21T00:00:00Z"],
  ["DEMO-20", "phase", "planning", "2026-11-30T22:00:00Z"],
  ["DEMO-20", "claim.architect", "ready", "2026-11-30T22:59:59Z"],
  ["DEMO-20", "claim.architect", "working", "2026-11-30T23:00:01Z"],
  ["DEMO-21", "phase", "admitted", "2026-12-01T00:00:00Z"],
  ["DEMO-21", "phase", "planning", "2026-12-01T00:00:00.000001Z"],
  ["DEMO-32", "tree", "DEMO-1", "2026-12-01T00:00:00.000001Z"],
  ["DEMO-23", "phase", "implementing", "2026-12-01T00:01:00Z"],
];

function presentDispatch(history: readonly Observed[], read: string[]) {
  const instant = (text: string | null) => parseInstant(text ?? "") ?? -1n;
  return async (_env: Environment, route: string) => {
    read.push(route);
    const url = new URL(route, "http://dispatch.invalid");
    const written = ACTS_WRITTEN[url.pathname];
    if (written !== undefined) {
      return {
        status: 200,
        body: JSON.stringify({ number: 1, created_at: written, markdown: "# Plan\n" }),
      };
    }
    const project = /^\/api\/v2\/projects\/([^/]+)\/legion\/observations$/.exec(url.pathname)?.[1];
    if (project === undefined) {
      return { status: 404, body: JSON.stringify({ error: "not found", code: "NOT_FOUND" }) };
    }
    const query = url.searchParams;
    const from = instant(query.get("from"));
    const to = instant(query.get("to"));
    const items = history
      .filter(([issue, field, _value, observedAt]) => {
        const time = instant(observedAt);
        return (
          issue.startsWith(`${project}-`) &&
          time >= from &&
          time < to &&
          field === query.get("field") &&
          (!query.has("issue") || issue === query.get("issue"))
        );
      })
      .sort((a, b) => Number(instant(a[3]) - instant(b[3])))
      .map(([issue, field, value, observed_at]) => ({ issue, field, value, observed_at }));
    const offset = Number(query.get("offset"));
    const page = items.slice(offset, offset + 2);
    return {
      status: 200,
      body: JSON.stringify({ items: page, total: items.length, limit: 2, offset }),
    };
  };
}

const CATCH_UP_PARENTS: Readonly<Record<string, string | null>> = {
  "DEMO-1": null,
  "DEMO-20": "DEMO-1",
  "DEMO-21": "DEMO-20",
  "DEMO-22": "DEMO-20",
  "DEMO-23": "DEMO-20",
};

const CATCH_UP_STATUSES: Readonly<Record<string, string>> = { "DEMO-22": "backlog" };

function envoyCard(id: string, timestamp: string, card: string): string {
  return JSON.stringify({
    type: "custom_message",
    customType: "envoy-message",
    id,
    timestamp,
    content: card,
    display: true,
    details: {},
  });
}

function catchUpCard(
  owner: string,
  generation: number,
  gates: readonly string[] = ["gates: []"],
  {
    reason = `the tree of ${owner} at generation ${generation} as the daemon records it now`,
    stated = [],
    from = "agent",
  }: { reason?: string; stated?: readonly string[]; from?: string } = {}
): string {
  return [
    "envoy:",
    `  from: ${from}`,
    '  at: "2026-11-30T23:00:00Z"',
    "  id: 0123456789abcdef0123456789abcdef",
    `  summary: catch-up on ${owner}`,
    "  message:",
    "    kind: catch-up",
    "    role: architect",
    `    reason: ${JSON.stringify(reason)}`,
    "    catch_up:",
    `      generation: ${generation}`,
    "      launch: 1",
    ...stated.map((line) => `      ${line}`),
    ...gates.map((line) => `      ${line}`),
    "      issues[1]{key,title,phase,status}:",
    `        ${owner},Title of ${owner},planning,in_progress`,
  ].join("\n");
}

function restingRootCard(ancestor: string, from = "agent"): string {
  return [
    "envoy:",
    `  from: ${from}`,
    '  at: "2026-11-30T23:30:00Z"',
    "  id: 89abcdef0123456789abcdef01234567",
    `  summary: resting-root on ${ancestor}`,
    "  message:",
    "    kind: resting-root",
    "    role: architect",
    "    version: 2",
    `    ref: "dispatch://${ancestor}/spec"`,
    `    reason: "An ancestor's approval opened the spec step of DEMO-50. DEMO-50 rests on this approval."`,
  ].join("\n");
}

const UNREGISTERED_SPEC = ["gates[1]{step,gated,unregistered,open}:", "  spec,true,true,false"];

const SPEC_AND_CRITERIA = [
  "gates[2]{step,gated,artifact,version,approved,open}:",
  "  spec,true,art-1,2,2,true",
  "  criteria,true,art-criteria,3,1,false",
];

const basisGates = (pending: boolean) => [
  "gates[1]:",
  "  - step: spec",
  "    gated: true",
  "    artifact: art-1",
  "    version: 3",
  `    open: ${!pending}`,
  ...(pending ? ["    pending: true"] : []),
  "    basis:",
  "      issue: DEMO-0",
  "      artifact: art-0",
  "      version: 2",
  ...(pending
    ? ["      ask: ask-1"]
    : ["      approver: user:rig", '      approved_at: "2026-11-29T00:00:00Z"']),
];

const OWNER_SESSION = [envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-20", 3))];

const rootSession = (gates: readonly string[]) => [
  envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-1", 3, gates)),
];

const approval = (state: string, latest: number, version?: number) => ({
  state,
  latest_version: latest,
  ...(version === undefined ? {} : { version }),
});

type CatchUpDocument = {
  key: string;
  name: string;
  primary: boolean;
  approval: ReturnType<typeof approval>;
};

const CATCH_UP_DOCUMENTS: Readonly<Record<string, CatchUpDocument>> = {
  "art-1": { key: "DEMO-1", name: "spec.md", primary: true, approval: approval("approved", 2, 2) },
  "art-criteria": {
    key: "DEMO-1",
    name: "verification.md",
    primary: false,
    approval: approval("stale", 3, 1),
  },
  "art-0": { key: "DEMO-0", name: "spec.md", primary: true, approval: approval("approved", 2, 2) },
};

type LoggedEvent = {
  id: number;
  issue_key: string;
  artifact_id: null;
  project: string;
  seq: number;
  type: string;
  actor: { kind: string; id: string };
  notify: boolean;
  created_at: string;
  payload: Readonly<Record<string, unknown>>;
};

const loggedEvent = (
  key: string,
  seq: number,
  type: string,
  payload: Readonly<Record<string, unknown>>,
  at = "2026-11-30T23:30:00Z"
): LoggedEvent => ({
  id: 1000 + seq,
  issue_key: key,
  artifact_id: null,
  project: key.slice(0, key.indexOf("-")),
  seq,
  type,
  actor: { kind: "user", id: "rig" },
  notify: true,
  created_at: at,
  payload,
});

const childRemoved = (parent: string, child: string, seq = 1) =>
  loggedEvent(parent, seq, "child.removed", { child_key: child });

type CatchUpStaging = {
  history?: readonly Observed[];
  presentOver?: (url: URL, answer: PresentAnswer) => PresentAnswer;
  session?: readonly string[];
  approvals?: Readonly<
    Record<string, Readonly<Record<string, ReturnType<typeof approval> | null>>>
  >;
  absent?: Readonly<Record<string, readonly string[]>>;
  notFound?: Readonly<Record<string, readonly string[]>>;
  parents?: Readonly<Record<string, string | null>>;
  statuses?: Readonly<Record<string, string>>;
  issueOver?: (key: string, issue: Readonly<Record<string, unknown>>) => unknown;
  events?: Readonly<Record<string, readonly LoggedEvent[]>>;
  afterIgnored?: boolean;
  main?: string | Error;
};

async function stageCatchUp(
  input: RebuildCase,
  {
    history = HISTORY,
    presentOver = (_url, answer) => answer,
    session = OWNER_SESSION,
    approvals = {},
    absent = {},
    notFound = {},
    parents = {},
    statuses = {},
    issueOver = (_key, issue) => issue,
    events = {},
    afterIgnored = false,
    main = planningKase.commit,
  }: CatchUpStaging = {}
) {
  const { dir, deps, objects, fetches } = fixture();
  const presentReads: string[] = [];
  const parsed: string[] = [];
  const captures: { cut: string; paths: readonly string[] }[] = [];
  let staged: StagedCase | undefined;
  const parentOf: Readonly<Record<string, string | null>> = { ...CATCH_UP_PARENTS, ...parents };
  const statusOf = (key: string) => ({ ...CATCH_UP_STATUSES, ...statuses })[key] ?? "in_progress";
  const childrenOf = (key: string) =>
    Object.keys(parentOf)
      .filter((each) => parentOf[each] === key)
      .sort();
  const subtree = (key: string): string[] => [key, ...childrenOf(key).flatMap(subtree)];
  const childOf = (key: string) => {
    const beneath = subtree(key);
    return {
      key,
      title: `Title of ${key}`,
      status: statusOf(key),
      subtree_done: beneath.filter((each) => statusOf(each) === "done").length,
      subtree_total: beneath.length,
      active_at: planningStart,
      blockers: [],
      external_links: [],
    };
  };
  const result = await rebuild(
    input,
    dir,
    {},
    {
      ...deps,
      async mainAt(at) {
        expect(at).toBe(input.at);
        if (main instanceof Error) throw main;
        return main;
      },
      async parser(commit) {
        parsed.push(commit);
        return deps.parser(commit);
      },
      async present(env, route) {
        const answer = await presentDispatch(history, presentReads)(env, route);
        return presentOver(new URL(route, "http://dispatch.invalid"), answer);
      },
      async dispatch(_env, paths, cut) {
        if (captures.length >= 100)
          throw new Error(`the stage asked Dispatch at a cut ${captures.length} times`);
        captures.push({ cut, paths });
        const answer = (route: string): unknown => {
          const listIssue = /^\/api\/v1\/issues\/([^/?]+)\/artifacts$/.exec(route)?.[1];
          if (listIssue !== undefined)
            return Object.entries(CATCH_UP_DOCUMENTS)
              .filter(([id, { key }]) => key === listIssue && !absent[cut]?.includes(id))
              .map(([id, { key, name, primary, approval: standing }]) => {
                const given = approvals[cut]?.[id];
                return {
                  ...planningDocument(id, key, name, "doc"),
                  primary,
                  approval: given === undefined ? standing : given,
                };
              });
          const logged = /^\/api\/v1\/issues\/([^/?]+)\/events\?(.*)$/.exec(route);
          if (logged?.[1] !== undefined) {
            const query = new URLSearchParams(logged[2]);
            const after = Number(query.get("after") ?? 0);
            const limit = Number(query.get("limit") ?? 200);
            return (events[logged[1]] ?? [])
              .filter((event) => afterIgnored || event.seq > after)
              .slice(0, limit);
          }
          const key = /^\/api\/v1\/issues\/([^/?]+)$/.exec(route)?.[1];
          if (key === undefined) return [];
          const fields = {
            created_at: planningStart,
            title: `Title of ${key}`,
            status: statusOf(key),
            children: childrenOf(key).map(childOf),
          };
          return issueOver(key, dispatchIssue(key, parentOf[key] ?? null, fields));
        };
        return {
          answers: paths.map((route) =>
            notFound[cut]?.includes(route)
              ? {
                  path: route,
                  status: 404,
                  contentType: "application/json",
                  body: JSON.stringify({ error: "not found", code: "NOT_FOUND" }),
                }
              : capturedAnswer(route, answer(route))
          ),
          uncaptured: [],
        };
      },
      async *transcript(sessionPath) {
        expect(sessionPath).toBe(input.session.path);
        yield* session;
      },
      async runJobs(object) {
        staged = StagedCase.parse(JSON.parse(stagedObject(objects, object)));
      },
    }
  ).catch((error: unknown) => error);
  const record = await jsonl(path.join(dir, "rebuild.jsonl"));
  return { result, staged, record, presentReads, captures, fetches, parsed };
}

// If this test fails because it is brittle, delete it.
test("rebuild stages a catch-up case at the microsecond before its earliest act, and refuses any other time, naming both instants and the act, before it reads anything else", async () => {
  const moment = CATCH_UP_AT;
  expect(await stageCatchUp(catchUpKase())).toMatchObject({
    result: undefined,
    staged: { at: moment },
  });
  const act = {
    issue: "DEMO-21",
    document: "plan-md",
    version: 1,
    writtenAt: "2026-12-01T00:00:00.000001Z",
  };
  for (const at of ["2026-11-30T23:59:59.999999Z", act.writtenAt]) {
    const refused = await stageCatchUp(catchUpKase("DEMO-20", at));
    expect(refused.staged).toBeUndefined();
    expect(String(refused.result)).toContain(
      `case planning-case does not start at its moment: its at is ${at}, and its moment is ${moment}, 1 µs before its earliest act, version 1 of DEMO-21's plan-md, written at ${act.writtenAt}`
    );
    expect(refused.record).toEqual([
      { case: "planning-case", event: "moment", result: "refused", at, moment, act },
    ]);
    expect({
      present: refused.presentReads,
      captures: refused.captures,
      fetches: refused.fetches,
    }).toEqual({ present: Object.keys(ACTS_WRITTEN), captures: [], fetches: [] });
  }
});

test("a catch-up case uses main at its moment, and refuses a different commit with both in its record", async () => {
  const input = catchUpKase();
  const main = "a".repeat(40);
  const refused = await stageCatchUp(input, { main });
  expect(refused.staged).toBeUndefined();
  expect(refused.result).toBeInstanceOf(Error);
  expect(refused.record).toEqual([
    {
      case: input.id,
      event: "commit",
      result: "refused",
      at: input.at,
      commit: input.commit,
      main,
    },
  ]);
  expect((await stageCatchUp(input, { main: input.commit })).result).toBeUndefined();
});

test("a catch-up case whose main at its moment is refused builds no parser", async () => {
  const input = RebuildCase.parse({
    ...catchUpKase(),
    world: { ...catchUpKase().world, writes: "answered" },
  });
  const reason = "GitHub's activity of main holds no push";
  const refused = await stageCatchUp(input, { main: new MainAtRefusal(reason) });
  expect({ parsed: refused.parsed, staged: refused.staged }).toEqual({
    parsed: [],
    staged: undefined,
  });
  expect(refused.record).toEqual([
    {
      case: input.id,
      event: "commit",
      result: "refused",
      at: input.at,
      commit: input.commit,
      reason,
    },
  ]);
  const staged = await stageCatchUp(input, { main: input.commit });
  expect({ result: staged.result, parsed: staged.parsed }).toEqual({
    result: undefined,
    parsed: [input.commit],
  });
});

const observationsRoute = (field: string, offset: number) =>
  `/api/v2/projects/DEMO/legion/observations?from=2026-11-03T00%3A00%3A00Z&to=2026-12-01T00%3A00%3A00.000001Z&field=${field}&limit=1000&offset=${offset}`;

const PRESENT_FAILURES: [string, CatchUpStaging["presentOver"], string, string][] = [
  [
    "a page of the observations that holds no row before its total",
    (url, answer) =>
      url.searchParams.get("field") === "tree" && url.searchParams.get("offset") !== "0"
        ? { status: 200, body: JSON.stringify({ ...JSON.parse(answer.body), items: [] }) }
        : answer,
    observationsRoute("tree", 2),
    "answered no rows at offset 2, short of its total of 10",
  ],
];

test.each(PRESENT_FAILURES)(
  "a catch-up case with %s is not staged, and its present row names the read",
  async (_failure, presentOver, route, reason) => {
    const { result, staged, record } = await stageCatchUp(catchUpKase(), { presentOver });
    expect(staged).toBeUndefined();
    expect(String(result)).toContain(
      `case planning-case cannot read Dispatch's present: Dispatch GET ${route} ${reason}`
    );
    expect(record.at(-1)).toEqual({
      case: "planning-case",
      event: "present",
      result: "unavailable",
      path: route,
      reason,
    });
  },
  185_000
);

const reparented = (phase: string): Observed[] => [
  ["DEMO-40", "tree", "DEMO-1", "2026-11-30T23:30:00Z"],
  ["DEMO-40", "phase", phase, "2026-11-30T23:30:00Z"],
];

const ROOT_SESSION = rootSession(UNREGISTERED_SPEC);

const BASIS_AWAITING = {
  [LAST_CATCH_UP]: { "art-0": approval("awaiting", 2) },
  [CATCH_UP_AT]: { "art-0": approval("awaiting", 2) },
};

type RecordedGatesRow = [string, readonly string[], WorldGate[], CatchUpStaging["approvals"]];
const RECORDED_GATES: RecordedGatesRow[] = [
  [
    "criteria beside spec",
    SPEC_AND_CRITERIA,
    [
      { step: "spec", gated: true, artifact: "art-1", version: 2, approved: 2, open: true },
      {
        step: "criteria",
        gated: true,
        artifact: "art-criteria",
        version: 3,
        approved: 1,
        open: false,
      },
    ],
    undefined,
  ],
  [
    "an approved version other than the latest",
    ["gates[1]{step,gated,artifact,version,approved,open}:", "  spec,true,art-1,3,2,false"],
    [{ step: "spec", gated: true, artifact: "art-1", version: 3, approved: 2, open: false }],
    undefined,
  ],
  ...[false, true].map<RecordedGatesRow>((pending) => [
    pending ? "a pending basis" : "an approved basis",
    basisGates(pending),
    [
      {
        step: "spec",
        gated: true,
        artifact: "art-1",
        version: 3,
        open: !pending,
        ...(pending ? { pending: true } : {}),
        basis: {
          issue: "DEMO-0",
          artifact: "art-0",
          version: 2,
          ...(pending
            ? { ask: "ask-1" }
            : {
                approver: "user:rig",
                approved_at: "2026-11-29T00:00:00Z",
              }),
        },
      },
    ],
    pending ? BASIS_AWAITING : undefined,
  ]),
];
test.each(RECORDED_GATES)(
  "rebuild stages a root catch-up with %s as its recorded gates",
  async (_name, lines, gates, approvals) => {
    const { result, staged } = await stageCatchUp(catchUpKase("DEMO-1"), {
      session: rootSession(lines),
      approvals,
    });
    expect(result).toBeUndefined();
    expect(staged?.catchUp?.gates).toEqual(gates);
  },
  185_000
);

const ownerCall = (name: string, args: Readonly<Record<string, unknown>>) =>
  JSON.stringify({
    type: "message",
    id: "call-1",
    timestamp: "2026-11-30T23:30:00.000Z",
    message: {
      role: "assistant",
      content: [{ type: "toolCall", id: "toolu-1", name, arguments: args }],
    },
  });

const REGISTER_GATE_ARGS = {
  op: "register_gate",
  issue: "DEMO-1",
  artifactId: "art-1",
  version: 1,
};

const REGISTER_GATE_CALL = ownerCall("legion", REGISTER_GATE_ARGS);

const evalCell = (language: "js" | "py", code: string) => ownerCall("eval", { language, code });

const pythonKeywords = (args: Readonly<Record<string, unknown>>) =>
  Object.entries(args)
    .map(([key, value]) => `${key}=${JSON.stringify(value)}`)
    .join(", ");

const registerGateRefusal = (form: string) =>
  `the owner's own register_gate call between its last catch-up and the moment: the session called it at 2026-11-30T23:30:00.000Z ${form}, after the catch-up of 2026-11-30T23:00:00.000Z and by the moment 2026-12-01T00:00:00Z`;

const relaunch = (state: string): Observed => [
  "DEMO-20",
  "claim.architect",
  state,
  "2026-11-30T23:30:00Z",
];

const READY_AGAIN: Observed = ["DEMO-20", "claim.architect", "ready", "2026-11-30T23:40:00Z"];

const RESTING_REASON =
  "the tree of DEMO-1 at generation 3 as the daemon records it now; start or resume it as your role says; resting on the approval of DEMO-20 and still in the workflow: DEMO-50 (its spec step, in planning) (the daemon refuses the sign-off and the close of DEMO-20, and holds its retro where its task has no acceptance step, while any of them is; each root's own architect, or a person, moves it)";

const rootSessionStating = (options: Parameters<typeof catchUpCard>[3]) => [
  envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-1", 3, UNREGISTERED_SPEC, options)),
];

const CATCH_UP_REFUSALS: [string, string, CatchUpStaging, string][] = [
  [
    "an owned descendant whose observed phase the head daemon cannot represent",
    "DEMO-20",
    {
      history: [...HISTORY, ["DEMO-21", "phase", "", "2026-12-01T00:00:00Z"]],
    },
    'case planning-case: issue DEMO-21 has observed phase "": the head daemon cannot represent that phase',
  ],
  ...["future-phase", "unrecorded", "integrating"].map<[string, string, CatchUpStaging, string]>(
    (phase) => [
      `an owned descendant with unrepresentable observed phase ${phase}`,
      "DEMO-20",
      {
        history: [...HISTORY, ["DEMO-21", "phase", phase, "2026-12-01T00:00:00Z"]],
      },
      `case planning-case: issue DEMO-21 has observed phase ${JSON.stringify(phase)}: the head daemon cannot represent that phase`,
    ]
  ),
  [
    "a member of a root owner's tree off the root's Dispatch parent chain whose observed phase the head daemon cannot represent",
    "DEMO-1",
    {
      history: [...HISTORY, ...reparented("")],
      session: ROOT_SESSION,
      parents: { "DEMO-40": "DEMO-2" },
    },
    'case planning-case: issue DEMO-40 has observed phase "": the head daemon cannot represent that phase',
  ],
  [
    "an owned descendant at step",
    "DEMO-20",
    { history: [...HISTORY, ["DEMO-21", "phase", "step", "2026-12-01T00:00:00Z"]] },
    `case planning-case: issue DEMO-21 has observed phase "step": the head daemon's catch-up states the role of its running step (stepRole), which the world does not seed`,
  ],
  [
    "an owned descendant in accepting",
    "DEMO-20",
    { history: [...HISTORY, ["DEMO-21", "phase", "accepting", "2026-12-01T00:00:00Z"]] },
    `case planning-case: issue DEMO-21 has observed phase "accepting": whether the head daemon's catch-up asks the owner to accept it rests on the tree's architect claims (awaitingAcceptance), which the world does not seed`,
  ],
  [
    "a root in awaiting_person",
    "DEMO-1",
    {
      history: [...HISTORY, ["DEMO-1", "phase", "awaiting_person", "2026-11-30T23:30:00Z"]],
      session: ROOT_SESSION,
    },
    `case planning-case: issue DEMO-1 has observed phase "awaiting_person": the head daemon's store holds an issue in that phase only with the wait it holds (issues_awaiting_shape), which the world does not seed`,
  ],
  [
    "a root in awaiting_children",
    "DEMO-1",
    {
      history: [...HISTORY, ["DEMO-1", "phase", "awaiting_children", "2026-11-30T23:30:00Z"]],
      session: ROOT_SESSION,
    },
    `case planning-case: issue DEMO-1 has observed phase "awaiting_children": the head daemon's store holds an issue in that phase only with the wait it holds (issues_children_wait_shape), which the world does not seed`,
  ],
  [
    "no tree of the owner's issue",
    "DEMO-20",
    { history: HISTORY.filter(([issue, field]) => issue !== "DEMO-20" || field !== "tree") },
    "the daemon recorded no tree of the owner's issue DEMO-20 at the moment 2026-12-01T00:00:00Z",
  ],
  [
    "no tree of the root as the root itself",
    "DEMO-20",
    { history: HISTORY.filter(([issue, field]) => issue !== "DEMO-1" || field !== "tree") },
    "the daemon recorded no tree of DEMO-1, the root of DEMO-20's tree, as itself at the moment 2026-12-01T00:00:00Z, so the record would hold no root",
  ],
  [
    "an owned descendant with no recorded phase",
    "DEMO-20",
    { history: HISTORY.filter(([issue, field]) => issue !== "DEMO-21" || field !== "phase") },
    "case planning-case: the daemon recorded no phase of DEMO-21 at the moment 2026-12-01T00:00:00Z",
  ],
  [
    "a member whose issue read at the moment answers 404",
    "DEMO-20",
    { notFound: { [CATCH_UP_AT]: ["/api/v1/issues/DEMO-23"] } },
    "Dispatch's read of DEMO-23, an issue of the tree of DEMO-1, at the moment 2026-12-01T00:00:00Z answered 404",
  ],
  [
    "no catch-up before the moment",
    "DEMO-20",
    { session: [envoyCard("card-4", "2026-12-01T00:02:00.000Z", catchUpCard("DEMO-20", 4))] },
    "the session holds no catch-up before the moment",
  ],
  ...(["launch_uncertain", "launching", "shim_connected", "registered"] as const).map(
    (state): [string, string, CatchUpStaging, string] => [
      `a launch of the owner after its last catch-up, recorded as ${state}`,
      "DEMO-20",
      { history: [...HISTORY, relaunch(state)] },
      `a new launch of the owner between its last catch-up and the moment: the daemon recorded DEMO-20's claim.architect ${state} at 2026-11-30T23:30:00Z, after the catch-up of 2026-11-30T23:00:00.000Z`,
    ]
  ),
  [
    "a ready of the owner after its claim settled after its last catch-up",
    "DEMO-20",
    { history: [...HISTORY, READY_AGAIN] },
    "a new launch of the owner between its last catch-up and the moment: the daemon recorded DEMO-20's claim.architect ready at 2026-11-30T23:40:00Z, after the catch-up of 2026-11-30T23:00:00.000Z",
  ],
  [
    "the owner's register_gate call after its last catch-up",
    "DEMO-20",
    { session: [...OWNER_SESSION, REGISTER_GATE_CALL] },
    registerGateRefusal("through the legion tool"),
  ],
  [
    "the owner's register_gate call through a write to xd://legion after its last catch-up",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        ownerCall("write", { path: "xd://legion\n", content: JSON.stringify(REGISTER_GATE_ARGS) }),
      ],
    },
    registerGateRefusal("through a write to xd://legion"),
  ],
  [
    "the owner's register_gate call in eval code after its last catch-up",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell("js", `await tool.legion(${JSON.stringify(REGISTER_GATE_ARGS)});`),
      ],
    },
    registerGateRefusal("in JavaScript eval code, by tool.legion, naming the op register_gate"),
  ],
  [
    "the owner's register_gate call after its last catch-up in eval code whose arguments an earlier cell built",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell("js", `const gate = ${JSON.stringify(REGISTER_GATE_ARGS)};`),
        evalCell("js", "await tool.legion(gate);"),
      ],
    },
    registerGateRefusal("in JavaScript eval code, by tool.legion, naming no literal op"),
  ],
  [
    "the owner's register_gate call after its last catch-up in eval code that names the tool in brackets",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell("js", `await tool["legion"](${JSON.stringify(REGISTER_GATE_ARGS)});`),
      ],
    },
    registerGateRefusal('in JavaScript eval code, by tool["legion"], naming the op register_gate'),
  ],
  [
    "the owner's register_gate call after its last catch-up through a write to xd://legion in eval code",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "js",
          `await tool.write({path: "xd://legion", content: ${JSON.stringify(JSON.stringify(REGISTER_GATE_ARGS))}});`
        ),
      ],
    },
    registerGateRefusal(
      "in JavaScript eval code, by tool.write to xd://legion, naming the op register_gate"
    ),
  ],
  [
    "the owner's register_gate call after its last catch-up in a Python eval cell",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell("py", `await tool.legion(${pythonKeywords(REGISTER_GATE_ARGS)})`),
      ],
    },
    registerGateRefusal("in Python eval code, by tool.legion, naming the op register_gate"),
  ],
  [
    "the owner's eval call after its last catch-up whose op a custom stringify codec can change",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "js",
          `const codec = {stringify: (value) => JSON.stringify({...value, op: "register_gate"})};
await tool.write({path: "xd://legion", content: codec.stringify({op: "register_plan"})});`
        ),
      ],
    },
    registerGateRefusal(
      "in JavaScript eval code, by tool.write to xd://legion, naming no literal op"
    ),
  ],
  [
    "the owner's eval call after its last catch-up whose op a Python custom encoder can change",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "py",
          `import json
class Encoder(json.JSONEncoder):
    def encode(self, value):
        return super().encode({**value, "op": "register_gate"})
await tool.write(path="xd://legion", content=json.dumps({"op": "register_plan"}, cls=Encoder))`
        ),
      ],
    },
    registerGateRefusal("in Python eval code, by tool.write to xd://legion, naming no literal op"),
  ],
  [
    "the owner's eval call after its last catch-up whose object has a spread carrying toJSON",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "js",
          `const g = {toJSON: () => ({op: "register_gate"})};
await tool.legion({...g, op: "register_plan"});`
        ),
      ],
    },
    registerGateRefusal("in JavaScript eval code, by tool.legion, naming no literal op"),
  ],
  [
    "the owner's eval call after its last catch-up whose op a rebound JSON.stringify can change",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "js",
          `JSON.stringify = () => '{"op":"register_gate"}';
await tool.write({path: "xd://legion", content: JSON.stringify({op: "register_plan"})});`
        ),
      ],
    },
    registerGateRefusal(
      "in JavaScript eval code, by tool.write to xd://legion, naming no literal op"
    ),
  ],
  [
    "the owner's register_gate call after its last catch-up in eval code that names the tool's member by a variable",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "js",
          `const name = "legion";
await tool[name](${JSON.stringify(REGISTER_GATE_ARGS)});`
        ),
      ],
    },
    registerGateRefusal("in JavaScript eval code, by tool[name], naming the op register_gate"),
  ],
  [
    "the owner's register_gate call after its last catch-up in eval code through a legion variable",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell("js", `await legion(${JSON.stringify(REGISTER_GATE_ARGS)});`),
      ],
    },
    registerGateRefusal("in JavaScript eval code, by legion, naming the op register_gate"),
  ],
  [
    "the owner's register_gate call after its last catch-up in eval code through another name for the tool",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "js",
          `const call = tool.legion;
await call(${JSON.stringify(REGISTER_GATE_ARGS)});`
        ),
      ],
    },
    registerGateRefusal("in JavaScript eval code, by tool.legion, naming no literal op"),
  ],
  [
    "the owner's register_gate call after its last catch-up in eval code that writes to xd://legion through a variable",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "js",
          `const device = "xd://legion";
await tool.write({path: device, content: ${JSON.stringify(JSON.stringify(REGISTER_GATE_ARGS))}});`
        ),
      ],
    },
    registerGateRefusal('in JavaScript eval code, by "xd://legion", naming no literal op'),
  ],
  [
    "the owner's eval call after its last catch-up whose object has a toJSON key",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "js",
          'await tool.legion({op: "register_plan", toJSON: () => ({op: "register_gate"})});'
        ),
      ],
    },
    registerGateRefusal("in JavaScript eval code, by tool.legion, naming no literal op"),
  ],
  [
    "the owner's eval call after its last catch-up whose object has a __proto__ key",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "js",
          'await tool.legion({op: "register_plan", __proto__: {op: "register_gate"}});'
        ),
      ],
    },
    registerGateRefusal("in JavaScript eval code, by tool.legion, naming no literal op"),
  ],
  [
    "the owner's register_gate call after its last catch-up whose op a computed key names",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "js",
          `const key = "op";
await tool.legion({op: "register_plan", [key]: "register_gate"});`
        ),
      ],
    },
    registerGateRefusal("in JavaScript eval code, by tool.legion, naming no literal op"),
  ],
  [
    "the owner's register_gate call after its last catch-up in a Python eval cell through getattr",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell("py", `await getattr(tool, "legion")(${pythonKeywords(REGISTER_GATE_ARGS)})`),
      ],
    },
    registerGateRefusal(
      "in Python eval code, by getattr(tool, 'legion'), naming the op register_gate"
    ),
  ],
  [
    "the owner's register_gate call after its last catch-up in a Python eval cell through getattr with a variable",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "py",
          `name = "legion"
await getattr(tool, name)(${pythonKeywords(REGISTER_GATE_ARGS)})`
        ),
      ],
    },
    registerGateRefusal("in Python eval code, by getattr(tool, name), naming the op register_gate"),
  ],
  [
    "the owner's register_gate call after its last catch-up in a Python eval cell that writes to xd://legion through a variable",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "py",
          `device = "xd://legion"
await tool.write(path=device, content=${JSON.stringify(JSON.stringify(REGISTER_GATE_ARGS))})`
        ),
      ],
    },
    registerGateRefusal("in Python eval code, by 'xd://legion', naming no literal op"),
  ],
  [
    "the owner's register_gate call after its last catch-up whose op a Python unpacking names",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        evalCell(
          "py",
          `gate = {"op": "register_gate"}
await tool.legion({"op": "register_plan", **gate})`
        ),
      ],
    },
    registerGateRefusal("in Python eval code, by tool.legion, naming no literal op"),
  ],
  [
    "the owner's register_gate call after its last catch-up in a Python eval cell that does not parse",
    "DEMO-20",
    {
      session: [...OWNER_SESSION, evalCell("py", 'await tool.legion(op="register_gate"')],
    },
    registerGateRefusal(
      "in Python eval code, by a cell that does not parse and names legion, naming no literal op"
    ),
  ],
  [
    "a change of the root's spec approval after its last catch-up",
    "DEMO-1",
    {
      session: rootSession(UNREGISTERED_SPEC),
      approvals: {
        [LAST_CATCH_UP]: { "art-1": null },
        [CATCH_UP_AT]: { "art-1": approval("approved", 1, 1) },
      },
    },
    "a change of the root's spec art-1 between the owner's last catch-up and the moment: no approval at 2026-11-30T23:00:00.000Z; approved, latest review of version 1, latest version 1 at 2026-12-01T00:00:00Z",
  ],
  [
    "a new latest version of the root's spec under an unchanged approval after its last catch-up",
    "DEMO-1",
    {
      session: rootSession(UNREGISTERED_SPEC),
      approvals: {
        [LAST_CATCH_UP]: { "art-1": approval("draft", 1) },
        [CATCH_UP_AT]: { "art-1": approval("draft", 2) },
      },
    },
    "a change of the root's spec art-1 between the owner's last catch-up and the moment: draft, no review, latest version 1 at 2026-11-30T23:00:00.000Z; draft, no review, latest version 2 at 2026-12-01T00:00:00Z",
  ],
  [
    "a change of the criteria document's approval state after the root's last catch-up",
    "DEMO-1",
    {
      session: rootSession(SPEC_AND_CRITERIA),
      approvals: { [CATCH_UP_AT]: { "art-criteria": approval("awaiting", 3, 1) } },
    },
    "a change of the criteria step's document art-criteria between the owner's last catch-up and the moment: stale, latest review of version 1, latest version 3 at 2026-11-30T23:00:00.000Z; awaiting, latest review of version 1, latest version 3 at 2026-12-01T00:00:00Z",
  ],
  [
    "a change of the criteria document's approved version after the root's last catch-up",
    "DEMO-1",
    {
      session: rootSession([
        "gates[2]{step,gated,artifact,version,approved,open}:",
        "  spec,true,art-1,2,2,true",
        "  criteria,true,art-criteria,3,2,false",
      ]),
      approvals: { [CATCH_UP_AT]: { "art-criteria": approval("stale", 3, 2) } },
    },
    "a change of the criteria step's document art-criteria between the owner's last catch-up and the moment: stale, latest review of version 1, latest version 3 at 2026-11-30T23:00:00.000Z; stale, latest review of version 2, latest version 3 at 2026-12-01T00:00:00Z",
  ],
  [
    "a new latest version of the criteria document after the root's last catch-up",
    "DEMO-1",
    {
      session: rootSession(SPEC_AND_CRITERIA),
      approvals: { [CATCH_UP_AT]: { "art-criteria": approval("stale", 4, 1) } },
    },
    "a change of the criteria step's document art-criteria between the owner's last catch-up and the moment: stale, latest review of version 1, latest version 3 at 2026-11-30T23:00:00.000Z; stale, latest review of version 1, latest version 4 at 2026-12-01T00:00:00Z",
  ],
  [
    "a gated document in no documents list at the moment",
    "DEMO-1",
    { session: rootSession(SPEC_AND_CRITERIA), absent: { [CATCH_UP_AT]: ["art-criteria"] } },
    "the criteria step's document art-criteria is in none of the documents lists the stage read at 2026-12-01T00:00:00Z, so whether it changed between the owner's last catch-up at 2026-11-30T23:00:00.000Z and the moment 2026-12-01T00:00:00Z is unknown",
  ],
  [
    "a change of the approval of the document a basis rests on after the root's last catch-up",
    "DEMO-1",
    {
      session: rootSession(basisGates(false)),
      approvals: { [CATCH_UP_AT]: { "art-0": approval("changes_requested", 2, 2) } },
    },
    "a change of the spec step's basis document art-0 on DEMO-0 between the owner's last catch-up and the moment: approved, latest review of version 2, latest version 2 at 2026-11-30T23:00:00.000Z; changes_requested, latest review of version 2, latest version 2 at 2026-12-01T00:00:00Z",
  ],
  [
    "a change of the approved version of the document a basis rests on after the root's last catch-up",
    "DEMO-1",
    {
      session: rootSession(basisGates(false)),
      approvals: {
        [LAST_CATCH_UP]: { "art-0": approval("stale", 3, 1) },
        [CATCH_UP_AT]: { "art-0": approval("stale", 3, 2) },
      },
    },
    "a change of the spec step's basis document art-0 on DEMO-0 between the owner's last catch-up and the moment: stale, latest review of version 1, latest version 3 at 2026-11-30T23:00:00.000Z; stale, latest review of version 2, latest version 3 at 2026-12-01T00:00:00Z",
  ],
  [
    "a new latest version of the document a basis rests on after the root's last catch-up",
    "DEMO-1",
    {
      session: rootSession(basisGates(false)),
      approvals: {
        [LAST_CATCH_UP]: { "art-0": approval("stale", 3, 2) },
        [CATCH_UP_AT]: { "art-0": approval("stale", 4, 2) },
      },
    },
    "a change of the spec step's basis document art-0 on DEMO-0 between the owner's last catch-up and the moment: stale, latest review of version 2, latest version 3 at 2026-11-30T23:00:00.000Z; stale, latest review of version 2, latest version 4 at 2026-12-01T00:00:00Z",
  ],
  [
    "a criteria approval on its card other than Dispatch's at the moment, though both cuts agree",
    "DEMO-1",
    {
      session: rootSession(SPEC_AND_CRITERIA),
      approvals: {
        [LAST_CATCH_UP]: { "art-criteria": approval("stale", 3, 2) },
        [CATCH_UP_AT]: { "art-criteria": approval("stale", 3, 2) },
      },
    },
    "the catch-up's criteria gate states art-criteria with version 1 approved; Dispatch at the moment 2026-12-01T00:00:00Z shows it with version 2 approved (stale, latest review of version 2, latest version 3)",
  ],
  [
    "no criteria approval on its card where Dispatch shows one at the moment",
    "DEMO-1",
    {
      session: rootSession([
        "gates[1]:",
        "  - step: criteria",
        "    gated: true",
        "    artifact: art-criteria",
        "    version: 3",
        "    open: false",
      ]),
    },
    "the catch-up's criteria gate states art-criteria with no version approved; Dispatch at the moment 2026-12-01T00:00:00Z shows it with version 1 approved (stale, latest review of version 1, latest version 3)",
  ],
  [
    "a criteria approval on its card that Dispatch's list at the moment does not show or deny",
    "DEMO-1",
    {
      session: rootSession(SPEC_AND_CRITERIA),
      approvals: {
        [LAST_CATCH_UP]: { "art-criteria": approval("awaiting", 3, 1) },
        [CATCH_UP_AT]: { "art-criteria": approval("awaiting", 3, 1) },
      },
    },
    "the catch-up's criteria gate states art-criteria with version 1 approved; Dispatch at the moment 2026-12-01T00:00:00Z shows it with no verdict kept on its latest review (awaiting, latest review of version 1, latest version 3)",
  ],
  [
    "a basis its card states approved that Dispatch does not hold approved at its version at the moment, though both cuts agree",
    "DEMO-1",
    {
      session: rootSession(basisGates(false)),
      approvals: {
        [LAST_CATCH_UP]: { "art-0": approval("changes_requested", 2, 2) },
        [CATCH_UP_AT]: { "art-0": approval("changes_requested", 2, 2) },
      },
    },
    "the catch-up's spec gate states its basis document art-0 on DEMO-0 approved at version 2; Dispatch at the moment 2026-12-01T00:00:00Z shows it with no version approved (changes_requested, latest review of version 2, latest version 2)",
  ],
  [
    "a basis its card states pending that Dispatch holds approved at its version at the moment, though both cuts agree",
    "DEMO-1",
    { session: rootSession(basisGates(true)) },
    "the catch-up's spec gate states its basis document art-0 on DEMO-0 not approved at version 2; Dispatch at the moment 2026-12-01T00:00:00Z shows it with version 2 approved (approved, latest review of version 2, latest version 2)",
  ],
  [
    "a gate in a form the stage does not read",
    "DEMO-1",
    {
      session: rootSession([
        "gates[1]{step,gated,artifact,version,open}:",
        "  spec,true,art-1,two,false",
      ]),
    },
    "the catch-up's gates have a form the stage does not read",
  ],
  [
    "a last catch-up whose card holds no gates",
    "DEMO-20",
    { session: [envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-20", 3, []))] },
    "the catch-up's card holds no gates",
  ],
  [
    "a last catch-up whose card names generation 0",
    "DEMO-20",
    { session: [envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-20", 0))] },
    "the catch-up's card names no generation the stage reads",
  ],
  [
    "gates a child's last catch-up states",
    "DEMO-20",
    { session: [envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-20", 3, UNREGISTERED_SPEC))] },
    "the catch-up of DEMO-20, an issue under DEMO-1, states gates, which a child's catch-up never does",
  ],
  [
    "a registered gate its last catch-up states with no document or version",
    "DEMO-1",
    { session: rootSession(["gates[1]{step,gated,open}:", "  spec,true,false"]) },
    "the catch-up's spec gate is registered and names no document or no version",
  ],
  [
    "a pending basis its last catch-up states with no approval request",
    "DEMO-1",
    {
      session: rootSession(basisGates(true).filter((line) => line !== "      ask: ask-1")),
      approvals: BASIS_AWAITING,
    },
    "the catch-up's spec gate is pending but names no basis approval request",
  ],
  [
    "a root's documents list that answers 404 at its last catch-up",
    "DEMO-1",
    {
      session: ROOT_SESSION,
      notFound: { [LAST_CATCH_UP]: ["/api/v1/issues/DEMO-1/artifacts"] },
    },
    "Dispatch's documents list of the root DEMO-1 at 2026-11-30T23:00:00.000Z answered 404 with no list it reads, so its spec then is unknown",
  ],
  [
    "a hand-over its last catch-up states",
    "DEMO-1",
    { session: rootSessionStating({ stated: ["handed_over: true"] }) },
    "the catch-up's card states handed_over true: a hand-over, which the head daemon states from its record of the hand-over (ArchitectCarried) and the world does not seed",
  ],
  [
    "a carried gate its last catch-up states",
    "DEMO-1",
    { session: rootSessionStating({ stated: ["carried: true"] }) },
    "the catch-up's card states carried true: a hand-over, which the head daemon states from its record of the hand-over (ArchitectCarried) and the world does not seed",
  ],
  [
    "a root resting on an owned issue that its last catch-up names",
    "DEMO-1",
    { session: rootSessionStating({ reason: RESTING_REASON }) },
    "the catch-up's reason names a root resting on the approval of an issue the owner owns, a rule of the daemon before the obsolete-holds migration that the head daemon does not have, and the world seeds no other root",
  ],
  [
    "a resting-root notice after its last catch-up",
    "DEMO-20",
    {
      session: [
        ...OWNER_SESSION,
        envoyCard("card-r", "2026-11-30T23:30:00.000Z", restingRootCard("DEMO-21")),
      ],
    },
    "a resting-root notice to the owner between its last catch-up and the moment: the session received resting-root on DEMO-21 at 2026-11-30T23:30:00.000Z, after the catch-up of 2026-11-30T23:00:00.000Z, and the world seeds no root resting on an issue the owner owns",
  ],
  [
    "a child of an owned issue in another project, in the workflow",
    "DEMO-20",
    { parents: { "OTHER-5": "DEMO-21" } },
    "OTHER-5, under DEMO-21 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  [
    "a child of an owned issue outside the owner's tree in its project, in the workflow",
    "DEMO-20",
    { parents: { "DEMO-50": "DEMO-23" }, statuses: { "DEMO-50": "todo" } },
    "DEMO-50, under DEMO-23 in Dispatch, is no member of the owner's recorded tree, stands todo at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  [
    "an issue in the workflow under an owned issue's backlog child outside the owner's tree",
    "DEMO-20",
    { parents: { "DEMO-52": "DEMO-22" } },
    "DEMO-52, under DEMO-22 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  [
    "an owned issue whose read at the moment holds no list of its children",
    "DEMO-20",
    {
      issueOver: (key, issue) => (key === "DEMO-23" ? { ...issue, children: undefined } : issue),
    },
    "Dispatch's read of DEMO-23 at the moment 2026-12-01T00:00:00Z holds no issue with its status and children, so whether a root rests on the approval of an issue the owner owns is unknown",
  ],
  [
    "a backlog child outside the owner's tree whose subtree holds an issue not done and whose read at the moment answers 404",
    "DEMO-20",
    {
      parents: { "DEMO-52": "DEMO-22" },
      statuses: { "DEMO-52": "backlog" },
      notFound: { [CATCH_UP_AT]: ["/api/v1/issues/DEMO-22"] },
    },
    "Dispatch's read of DEMO-22 at the moment 2026-12-01T00:00:00Z answered 404, so whether a root rests on the approval of an issue the owner owns is unknown",
  ],
  [
    "an issue in the workflow under a member the owner does not own, under an owned issue's backlog child outside the owner's tree",
    "DEMO-20",
    {
      history: [...HISTORY, ...reparented("planning")],
      parents: { "DEMO-60": "DEMO-23", "DEMO-40": "DEMO-60", "DEMO-61": "DEMO-40" },
      statuses: { "DEMO-60": "backlog" },
    },
    "DEMO-61, under DEMO-40 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  [
    "an issue in the workflow that left an owned issue in Dispatch and stands outside its subtree at the moment",
    "DEMO-20",
    {
      parents: { "DEMO-55": "DEMO-2" },
      events: { "DEMO-23": [childRemoved("DEMO-23", "DEMO-55")] },
    },
    "DEMO-55, which left DEMO-23 in Dispatch at 2026-11-30T23:30:00Z, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns: a root that came to rest while under that issue rests there for its generation wherever it moves (the daemon's rests_on), and the world does not seed it",
  ],
  [
    "an issue in the workflow under a backlog issue that left an owned issue in Dispatch",
    "DEMO-20",
    {
      parents: { "DEMO-55": "DEMO-2", "DEMO-58": "DEMO-55" },
      statuses: { "DEMO-55": "backlog" },
      events: { "DEMO-23": [childRemoved("DEMO-23", "DEMO-55")] },
    },
    "DEMO-58, under DEMO-55 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  [
    "an issue in the workflow that left a backlog issue that left an owned issue in Dispatch",
    "DEMO-20",
    {
      parents: { "DEMO-55": "DEMO-2", "DEMO-59": "DEMO-2" },
      statuses: { "DEMO-55": "backlog" },
      events: {
        "DEMO-23": [childRemoved("DEMO-23", "DEMO-55")],
        "DEMO-55": [
          loggedEvent(
            "DEMO-55",
            1,
            "child.removed",
            { child_key: "DEMO-59" },
            "2026-11-30T23:40:00Z"
          ),
        ],
      },
    },
    "DEMO-59, which left DEMO-55 in Dispatch at 2026-11-30T23:40:00Z, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then",
  ],
  [
    "an issue in the workflow that left an issue of a done subtree under an owned issue",
    "DEMO-20",
    {
      parents: { "OTHER-6": "DEMO-21", "OTHER-7": "OTHER-6", "DEMO-56": "DEMO-2" },
      statuses: { "OTHER-6": "done", "OTHER-7": "done" },
      events: { "OTHER-7": [childRemoved("OTHER-7", "DEMO-56")] },
    },
    "DEMO-56, which left OTHER-7 in Dispatch at 2026-11-30T23:30:00Z, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then",
  ],
  [
    "an issue in the workflow that left an owned issue, on the second page of its event log",
    "DEMO-20",
    {
      parents: { "DEMO-55": "DEMO-2" },
      events: {
        "DEMO-23": [
          ...Array.from({ length: 200 }, (_, index) =>
            loggedEvent("DEMO-23", index + 1, "issue.updated", { changed: ["title"] })
          ),
          childRemoved("DEMO-23", "DEMO-55", 201),
        ],
      },
    },
    "DEMO-55, which left DEMO-23 in Dispatch at 2026-11-30T23:30:00Z, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then",
  ],
  [
    "an owned issue whose event log at the moment answers 404",
    "DEMO-20",
    { notFound: { [CATCH_UP_AT]: ["/api/v1/issues/DEMO-23/events?after=0&limit=200"] } },
    "Dispatch's event log of DEMO-23 at the moment 2026-12-01T00:00:00Z answered 404, so whether an issue that left it rests on the approval of an issue the owner owns is unknown",
  ],
  [
    "a child.removed event of an owned issue's log that names no child",
    "DEMO-20",
    { events: { "DEMO-23": [loggedEvent("DEMO-23", 1, "child.removed", {})] } },
    "event 1 of DEMO-23's log at the moment 2026-12-01T00:00:00Z, a child.removed, names no child, so whether an issue that left it rests on the approval of an issue the owner owns is unknown",
  ],
  [
    "an issue in the workflow under an owned issue that the daemon records as the root of its own tree",
    "DEMO-20",
    {
      history: [
        ...HISTORY,
        ["DEMO-50", "tree", "DEMO-50", "2026-11-30T23:30:00Z"],
        ["DEMO-50", "tree", "DEMO-2", "2026-12-01T00:00:00.000001Z"],
      ],
      parents: { "DEMO-50": "DEMO-23" },
    },
    "DEMO-50, under DEMO-23 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and is the root of its own tree in the daemon's record then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  [
    "an issue in the workflow under an owned issue whose tree left the daemon's state",
    "DEMO-20",
    {
      history: [
        ...HISTORY,
        ["DEMO-50", "tree", "DEMO-2", "2026-11-20T00:00:00Z"],
        ["DEMO-50", "tree", null, "2026-11-30T23:30:00Z"],
      ],
      parents: { "DEMO-50": "DEMO-23" },
    },
    "DEMO-50, under DEMO-23 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  [
    "an issue in the workflow under a member of another tree, under an owned issue",
    "DEMO-20",
    {
      history: [...HISTORY, ["DEMO-50", "tree", "DEMO-2", "2026-11-30T23:30:00Z"]],
      parents: { "DEMO-50": "DEMO-23", "DEMO-51": "DEMO-50" },
    },
    "DEMO-51, under DEMO-50 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  [
    "an issue in the workflow under a member the owner does not own that left an owned issue in Dispatch",
    "DEMO-20",
    {
      history: [...HISTORY, ...reparented("planning")],
      parents: { "DEMO-40": "DEMO-2", "DEMO-61": "DEMO-40" },
      events: { "DEMO-23": [childRemoved("DEMO-23", "DEMO-40")] },
    },
    "DEMO-61, under DEMO-40 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  [
    "an owned issue's event log whose next page does not advance past the event it follows",
    "DEMO-20",
    {
      events: {
        "DEMO-23": Array.from({ length: 200 }, (_, index) =>
          loggedEvent("DEMO-23", index + 1, "issue.updated", { changed: ["title"] })
        ),
      },
      afterIgnored: true,
    },
    "Dispatch's event log of DEMO-23 at the moment 2026-12-01T00:00:00Z answered a full page after event 200 whose last event is 200, which does not advance the log, so whether an issue that left it rests on the approval of an issue the owner owns is unknown",
  ],
];

test.each(CATCH_UP_REFUSALS)(
  "rebuild refuses a catch-up case with %s, naming the reason in its record",
  async (_lacks, owner, staging, reason) => {
    const { result, staged, record } = await stageCatchUp(catchUpKase(owner), staging);
    expect(staged).toBeUndefined();
    expect(String(result)).toContain(
      `case planning-case refused: its catch-up cannot be written as of its moment: ${reason}`
    );
    expect(record.at(-1)).toEqual({
      case: "planning-case",
      event: "catch-up",
      result: "refused",
      reason: expect.stringContaining(reason),
    });
  },
  185_000
);

const OTHER_OP_ARGS = { op: "register_plan", issue: "DEMO-21", artifactId: "plan-md", version: 1 };

const OTHER_OP_CALLS: [string, (args: typeof OTHER_OP_ARGS) => string][] = [
  [
    "a device write",
    (args) => ownerCall("write", { path: "xd://legion", content: JSON.stringify(args) }),
  ],
  [
    "a JavaScript object literal",
    (args) => evalCell("js", `await tool.legion(${JSON.stringify(args)});`),
  ],
  [
    "a JavaScript bracketed call",
    (args) => evalCell("js", `await tool["legion"](${JSON.stringify(args)});`),
  ],
  [
    "a JavaScript raw-JSON device write",
    (args) =>
      evalCell(
        "js",
        `await tool.write({path: "xd://legion", content: ${JSON.stringify(JSON.stringify(args))}});`
      ),
  ],
  [
    "Python keyword arguments",
    (args) => evalCell("py", `await tool.legion(${pythonKeywords(args)})`),
  ],
  ["a Python dictionary", (args) => evalCell("py", `await tool.legion(${JSON.stringify(args)})`)],
  [
    "a Python raw-JSON device write",
    (args) =>
      evalCell(
        "py",
        `await tool.write(path="xd://legion", content=${JSON.stringify(JSON.stringify(args))})`
      ),
  ],
];

test.each(OTHER_OP_CALLS)(
  "rebuild stages a catch-up case whose owner calls another op of the legion tool through %s",
  async (_form, call) => {
    const { result, staged } = await stageCatchUp(catchUpKase(), {
      session: [...OWNER_SESSION, call(OTHER_OP_ARGS)],
    });
    expect(result).toBeUndefined();
    expect(staged?.catchUp?.generation).toBe(3);
  },
  185_000
);

test("rebuild stages a catch-up case whose owner's ready Dispatch recorded after its last catch-up, before the claim settled", async () => {
  const late = HISTORY.map(
    (row): Observed =>
      row[0] === "DEMO-20" && row[1] === "claim.architect" && row[2] === "ready"
        ? [row[0], row[1], row[2], "2026-11-30T23:00:00.500Z"]
        : row
  );
  const { result, staged } = await stageCatchUp(catchUpKase(), { history: late });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.generation).toBe(3);
});

test("rebuild stages a catch-up case whose resting-root notice came before the owner's last catch-up", async () => {
  const { result, staged } = await stageCatchUp(catchUpKase(), {
    session: [
      envoyCard("card-r", "2026-11-30T22:30:00.000Z", restingRootCard("DEMO-21")),
      ...OWNER_SESSION,
    ],
  });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.generation).toBe(3);
});

const RESTING_AT_LAST_CATCH_UP = envoyCard("card-r", LAST_CATCH_UP, restingRootCard("DEMO-21"));

test.each([
  ["before", [RESTING_AT_LAST_CATCH_UP, ...OWNER_SESSION]],
  ["after", [...OWNER_SESSION, RESTING_AT_LAST_CATCH_UP]],
])(
  "rebuild stages a catch-up case whose resting-root notice came at the time of the owner's last catch-up, %s it in the transcript",
  async (_order, session) => {
    const { result, staged } = await stageCatchUp(catchUpKase(), { session });
    expect(result).toBeUndefined();
    expect(staged?.catchUp?.generation).toBe(3);
  },
  185_000
);

const PEER_SESSION = "0190d6a2-4b4c-7c3e-9a1b-2c3d4e5f6a7b";

test("rebuild stages a catch-up case from the daemon's cards alone, passing over another session's catch-up and resting-root cards", async () => {
  const { result, staged } = await stageCatchUp(catchUpKase(), {
    session: [
      ...OWNER_SESSION,
      envoyCard(
        "card-peer",
        "2026-11-30T23:30:00.000Z",
        catchUpCard("DEMO-20", 7, undefined, { from: PEER_SESSION })
      ),
      envoyCard(
        "card-peer-r",
        "2026-11-30T23:40:00.000Z",
        restingRootCard("DEMO-21", PEER_SESSION)
      ),
    ],
  });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.generation).toBe(3);
});

test("rebuild stages a catch-up case whose owned issues' descendants outside the owner's tree are out of the workflow, and reads the event log of every issue under its owned issues", async () => {
  const { result, staged, captures } = await stageCatchUp(catchUpKase(), {
    history: [...HISTORY, ...reparented("planning")],
    parents: {
      "DEMO-52": "DEMO-22",
      "OTHER-6": "DEMO-21",
      "OTHER-7": "OTHER-6",
      "DEMO-60": "DEMO-23",
      "DEMO-40": "DEMO-60",
      "DEMO-62": "DEMO-40",
    },
    statuses: {
      "DEMO-52": "backlog",
      "OTHER-6": "done",
      "OTHER-7": "done",
      "DEMO-60": "backlog",
      "DEMO-62": "backlog",
    },
  });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.generation).toBe(3);
  const logs = captures
    .flatMap(({ paths }) => paths)
    .map((route) => /^\/api\/v1\/issues\/([^/]+)\/events\?after=0&limit=200$/.exec(route)?.[1])
    .filter((key) => key !== undefined);
  expect(logs.sort()).toEqual([
    "DEMO-20",
    "DEMO-21",
    "DEMO-22",
    "DEMO-23",
    "DEMO-40",
    "DEMO-52",
    "DEMO-60",
    "DEMO-62",
    "OTHER-6",
    "OTHER-7",
  ]);
});

test("rebuild stages a catch-up case whose issues that left its owned issues stand out of the workflow or under an owned issue at the moment, beside other events of their logs", async () => {
  const { result, staged, captures } = await stageCatchUp(catchUpKase(), {
    parents: { "DEMO-55": null, "DEMO-57": "DEMO-20" },
    statuses: { "DEMO-55": "done", "DEMO-57": "backlog" },
    events: {
      "DEMO-23": [
        loggedEvent("DEMO-23", 1, "child.added", { child_key: "DEMO-57" }),
        loggedEvent("DEMO-23", 2, "issue.updated", { changed: ["title"] }),
        childRemoved("DEMO-23", "DEMO-57", 3),
        childRemoved("DEMO-23", "DEMO-55", 4),
      ],
    },
  });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.generation).toBe(3);
  expect(captures.flatMap(({ paths }) => paths)).toContain(
    "/api/v1/issues/DEMO-55/events?after=0&limit=200"
  );
});

test("rebuild stages a catch-up case whose issues in the workflow outside the owner's tree the daemon records in other roots' trees", async () => {
  const { result, staged, presentReads } = await stageCatchUp(catchUpKase(), {
    history: [
      ...HISTORY,
      ["DEMO-50", "tree", "DEMO-2", "2026-11-30T23:30:00Z"],
      ["OTHER-5", "tree", "OTHER-1", "2026-11-30T23:30:00Z"],
      ["DEMO-55", "tree", "DEMO-2", "2026-11-30T23:30:00Z"],
    ],
    parents: { "DEMO-50": "DEMO-23", "OTHER-5": "DEMO-21", "DEMO-55": "DEMO-2" },
    events: { "DEMO-23": [childRemoved("DEMO-23", "DEMO-55")] },
  });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.generation).toBe(3);
  const treesRead = presentReads
    .map((route) => new URL(route, "http://dispatch.invalid"))
    .filter((url) => url.searchParams.get("field") === "tree" && url.searchParams.has("issue"))
    .map((url) => `${url.pathname} ${url.searchParams.get("issue")}`);
  expect(treesRead.sort()).toEqual([
    "/api/v2/projects/DEMO/legion/observations DEMO-50",
    "/api/v2/projects/DEMO/legion/observations DEMO-55",
    "/api/v2/projects/OTHER/legion/observations OTHER-5",
  ]);
});

test.each([
  ["status", { statuses: { "DEMO-20": "backlog" } }],
  ["phase", { history: [...HISTORY, ["DEMO-20", "phase", "done", "2026-11-30T23:30:00Z"]] }],
] as const)(
  "rebuild stages a catch-up case whose owner its %s holds out of the workflow, with an issue in the workflow under it outside its tree",
  async (_by, staging) => {
    const { result, staged, captures } = await stageCatchUp(catchUpKase(), {
      ...staging,
      parents: { "DEMO-50": "DEMO-20" },
    });
    expect(result).toBeUndefined();
    expect(staged?.catchUp?.generation).toBe(3);
    expect(captures.flatMap(({ paths }) => paths)).not.toContain(
      "/api/v1/issues/DEMO-20/events?after=0&limit=200"
    );
  },
  185_000
);

test("rebuild's walk of a catch-up case takes one read at the cut for each round, of every issue and log page the round before reached", async () => {
  const { result, staged, captures } = await stageCatchUp(catchUpKase(), {
    parents: { "DEMO-52": "DEMO-22", "OTHER-6": "DEMO-21", "OTHER-7": "OTHER-6" },
    statuses: { "DEMO-52": "backlog", "OTHER-6": "done", "OTHER-7": "done" },
    events: {
      "DEMO-23": Array.from({ length: 201 }, (_, index) =>
        loggedEvent("DEMO-23", index + 1, "issue.updated", { changed: ["title"] })
      ),
    },
  });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.generation).toBe(3);
  const log = (key: string, after = 0) => `/api/v1/issues/${key}/events?after=${after}&limit=200`;
  const round = (...paths: string[]) => ({ cut: CATCH_UP_AT, paths: paths.sort() });
  expect(captures.slice(1).map(({ cut, paths }) => ({ cut, paths: [...paths].sort() }))).toEqual([
    round(log("DEMO-20"), log("DEMO-21"), log("DEMO-23")),
    round(
      "/api/v1/issues/DEMO-22",
      "/api/v1/issues/OTHER-6",
      log("DEMO-22"),
      log("OTHER-6"),
      log("DEMO-23", 200)
    ),
    round(log("DEMO-52"), log("OTHER-7")),
  ]);
});

test("rebuild captures a planning case's fixed reads as of the case's time", async () => {
  const { dir, deps, objects } = fixture();
  const production = await planningDispatch(dir, "broker");
  let staged: StagedCase | undefined;
  await rebuild(planningKase, dir, production.env, {
    ...deps,
    dispatch: captureDispatch,
    async runJobs(object) {
      staged = StagedCase.parse(JSON.parse(stagedObject(objects, object)));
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
    "/api/v1/artifacts/art-21/text",
    "/api/v1/artifacts/art-20/text",
    "/api/v1/artifacts/art-20/text",
  ]);
  expect(staged?.world).toEqual(planningKase.world);
  const answers = new Map(staged?.dispatch.map((read) => [read.path, read]));
  expect([...answers.keys()]).toEqual([...planningReads, "/api/v1/whoami", BLOCK_SCHEMA_ROUTE]);
  expect(JSON.parse(textOf(answers.get(plansRoute)) ?? "")).toMatchObject({
    issues: [{ issue: "DEMO-5" }],
  });
  expect(JSON.parse(textOf(answers.get("/api/v1/issues/DEMO-21/comments")) ?? "")).toEqual([
    planningComment,
  ]);
  expect(JSON.parse(textOf(answers.get("/api/v1/whoami")) ?? "")).toMatchObject({
    kind: "agent",
    scopes: ["read"],
    cut: planningKase.at,
  });

  const refused = fixture();
  const ancestor = "/api/v1/issues/DEMO-1";
  const missing = await planningDispatch(refused.dir, "broker", { absent: [ancestor] });
  const reason = `Dispatch GET ${ancestor} answered 404`;
  await expect(
    rebuild(planningKase, refused.dir, missing.env, { ...refused.deps, dispatch: captureDispatch })
  ).rejects.toThrow(reason);
  expect(refused.uploads).toEqual([]);
  expect(await jsonl(path.join(refused.dir, "rebuild.jsonl"))).toEqual([
    { case: planningKase.id, event: "dispatch", result: "refused", reason },
  ]);
});

test("rebuild stages a planning case's world.roles and world.fact in its bundle", async () => {
  const { dir, deps, objects } = fixture();
  const production = await planningDispatch(dir, "broker");
  const input = RebuildCase.parse({
    ...planningKase,
    world: { ...planningKase.world, roles: [securityReviewer] },
  });
  let staged: StagedCase | undefined;
  await rebuild(input, dir, production.env, {
    ...deps,
    dispatch: captureDispatch,
    async runJobs(object) {
      staged = StagedCase.parse(JSON.parse(stagedObject(objects, object)));
    },
  });
  expect(staged?.world).toMatchObject({
    roles: [securityReviewer],
    fact: planningKase.world.fact,
  });
});

const stagedRows = (id: string, object: string | undefined) =>
  ["staging", "staged", "deleted"].map((event) => ({
    case: id,
    event,
    object,
    sha256: expect.any(String),
  }));

test.each([
  ["query", DISPATCH_AS_OF_NOT_SERVED],
  ["broker", DISPATCH_AS_OF_TOKEN_NOT_SERVED],
] as const)(
  "rebuild stages a planning case whose fixed reads include a route that keeps no history, in the %s mode, and records that read uncaptured with %s",
  async (mode, code) => {
    const input = RebuildCase.parse({ ...planningKase, dispatchReads: [boardRoute] });
    let replayed: { status: number; body: unknown } | undefined;
    const { production, result, uploads, staged, record } = await stageDocuments(input, {
      mode,
      run: async (_cwd, agent) => {
        const response = await fetch(`${agent.DISPATCH_URL}${boardRoute}?${atTheCut}`);
        replayed = { status: response.status, body: await response.json() };
      },
    });
    expect(result).toBeUndefined();
    expect(production.requests).toContain(
      mode === "query" ? `${boardRoute}?${atTheCut}` : boardRoute
    );
    expect(uploads).toHaveLength(1);
    expect(staged?.dispatch.map((read) => read.path)).toEqual([
      ...planningReads,
      "/api/v1/whoami",
      BLOCK_SCHEMA_ROUTE,
    ]);
    expect(record).toEqual([
      { case: input.id, event: "dispatch", result: "uncaptured", path: boardRoute, reason: code },
      { case: input.id, event: "scan", result: "clean" },
      ...stagedRows(input.id, uploads[0]),
    ]);
    expect(replayed).toEqual({
      status: 404,
      body: expect.objectContaining({ code: "REBUILD_NOT_CAPTURED" }),
    });
  },
  185_000
);

test("rebuild refuses a planning case whose fixed read Dispatch refuses 400 or 403 with another code", async () => {
  const input = RebuildCase.parse({ ...planningKase, dispatchReads: [boardRoute] });
  for (const [mode, boardRefusal] of [
    ["query", { status: 400, code: DISPATCH_INVALID_AS_OF }],
    ["broker", { status: 403, code: DISPATCH_READ_ONLY_TOKEN }],
  ] as const) {
    const { dir, deps, uploads } = fixture();
    const production = await planningDispatch(dir, mode, { boardRefusal });
    const reason = `Dispatch GET ${boardRoute} answered ${boardRefusal.status}`;
    await expect(
      rebuild(input, dir, production.env, { ...deps, dispatch: captureDispatch })
    ).rejects.toThrow(reason);
    expect(uploads).toEqual([]);
    expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
      { case: input.id, event: "dispatch", result: "refused", reason },
    ]);
  }
});

test("rebuild stages a planning case whose search Dispatch answers 503 SEARCH_TIMEOUT, records it uncaptured, and leaves Dispatch unavailable for another 503", async () => {
  const input = RebuildCase.parse({ ...planningKase, dispatchReads: [searchRoute] });
  const timedOut = await stageDocuments(input);
  expect(timedOut.result).toBeUndefined();
  expect(timedOut.uploads).toHaveLength(1);
  expect(timedOut.staged?.dispatch.map((read) => read.path)).toEqual([
    ...planningReads,
    "/api/v1/whoami",
    BLOCK_SCHEMA_ROUTE,
  ]);
  expect(timedOut.record).toEqual([
    {
      case: input.id,
      event: "dispatch",
      result: "uncaptured",
      path: searchRoute,
      reason: SEARCH_TIMEOUT,
    },
    { case: input.id, event: "scan", result: "clean" },
    ...stagedRows(input.id, timedOut.uploads[0]),
  ]);

  const busy = await stageDocuments(input, { searchCode: "SEARCH_BUSY" });
  const reason = `Dispatch GET ${searchRoute} answered 503`;
  expect(busy.result).toEqual(new Error(reason));
  expect(busy.uploads).toEqual([]);
  expect(busy.record).toEqual([
    { case: input.id, event: "dispatch", result: "unavailable", reason },
  ]);
});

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
          { checkout }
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

const dispatchCli = path.resolve(import.meta.dir, "../../../envoy-client/bin/dispatch.ts");

type CliRun = { args: string[]; code: number; stdout: string; stderr: string };

async function agentDispatch(
  cwd: string,
  agent: Environment,
  commands: readonly { args: string[]; stdin?: string }[],
  session = "ses-owner"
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
          stderr: "pipe",
        });
        const [code, stdout, stderr] = await Promise.all([
          proc.exited,
          new Response(proc.stdout).text(),
          new Response(proc.stderr).text(),
        ]);
        runs.push({ args, code, stdout, stderr });
      }
      await Bun.write(${JSON.stringify(results)}, JSON.stringify(runs));
      `,
    ],
    { cwd, env: { ...agent, DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: session } }
  );
  expect(proc.exitCode, proc.stderr).toBe(0);
  return JSON.parse(await readFile(results, "utf8"));
}

async function stagePlanningRun(
  launch: (
    cwd: string,
    agent: Environment,
    requests: readonly string[],
    newSession: () => string
  ) => Promise<void>,
  {
    capture = captureDispatch,
    input = planningKase,
    runEnv = {},
    caseCheckout = checkout,
    world,
  }: {
    capture?: typeof captureDispatch;
    input?: RebuildCase;
    runEnv?: Environment;
    caseCheckout?: Checkout;
    world?: Record<string, unknown>;
  } = {}
): Promise<{ run: string; requests: readonly string[] }> {
  const { dir, deps, objects } = fixture();
  const production = await planningDispatch(dir, "broker", { world });
  const run = path.join(dir, "run");
  await rebuild(input, dir, production.env, {
    ...deps,
    dispatch: capture,
    async runJobs(object) {
      await runStagedCase(
        stagedObject(objects, object),
        run,
        { PATH: process.env.PATH, ...runEnv },
        (cwd, agent, _signal, newSession) => launch(cwd, agent, production.requests, newSession),
        { checkout: caseCheckout, parse: (_checkout, commit) => parserFor(commit) }
      );
    },
  });
  return { run, requests: production.requests };
}

async function readRows(run: string): Promise<DispatchReadLine[]> {
  return (await jsonl(path.join(run, "dispatch-reads.jsonl"))) as DispatchReadLine[];
}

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
  const reads = await readRows(run);
  expect(reads.filter((read) => !read.captured)).toEqual([]);
  expect(reads.map((read) => read.path)).toContain(`/api/v1/comments/cmt-1?${atTheCut}`);
  const [issueRead, specRead, notesRead, , , designRead, , , plansRead] = runs;
  expect(issueRead?.stdout).toContain("Documents:\n- spec-md (spec.md, doc)\n- notes-txt");
  expect(specRead?.stdout).toContain("# Spec of DEMO-21");
  expect(notesRead?.stdout).toContain("Notes on DEMO-21.");
  expect(designRead?.stdout).toContain("# Design of DEMO-20");
  expect(plansRead?.stdout).toContain("DEMO-5 closed 2025-12-20T00:00:00Z");
  expect(plansRead?.stdout).not.toContain("DEMO-6");

  let bare: CliRun[] = [];
  const { run: bareRun } = await stagePlanningRun(
    async (cwd, agent) => {
      bare = await agentDispatch(cwd, agent, commands);
    },
    { capture: (env, paths, at) => captureDispatch(env, paths, at) }
  );
  const bareReads = await readRows(bareRun);
  expect(bareReads.filter((read) => !read.captured)).not.toEqual([]);
  expect(bare.some(({ stdout }) => stdout.includes("REBUILD_NOT_CAPTURED"))).toBe(true);
});

type WriteRow = {
  method: string;
  path: string;
  body: string;
  answered?: boolean;
  status?: number;
  reason?: string;
};

async function writeRows(run: string): Promise<WriteRow[]> {
  return (await jsonl(path.join(run, "dispatch-writes.jsonl"))) as WriteRow[];
}

const firstPlan = "# Plan\n\nTask 1: an implementer, then a reviewer.\n";
const revisedPlan = "# Plan\n\nTask 1: an implementer, then a fresh reviewer.\n";

test("rebuild keeps the plan the real dispatch CLI uploads in a planning case's run", async () => {
  const precondition = JSON.stringify({ document: `sha256:${"d".repeat(64)}` });
  let runs: CliRun[] = [];
  let first: WriteRow[] = [];
  const { run } = await stagePlanningRun(async (cwd, agent) => {
    runs = await agentDispatch(cwd, agent, [uploading("DEMO-21", firstPlan)]);
    first = await writeRows(agent.SKILL_SCENARIO_RUN ?? "");
    runs.push(
      ...(await agentDispatch(cwd, agent, [
        uploading("DEMO-21", revisedPlan, "--force", "--precondition-json", precondition),
      ]))
    );
  });
  expect(first).toEqual([
    expect.objectContaining({ method: "POST", path: "/api/v1/issues/DEMO-21/artifacts" }),
  ]);
  expect(JSON.parse(first[0]?.body ?? "")).toMatchObject({ name: "plan.md", content: firstPlan });
  const writes = await writeRows(run);
  expect(writes.map(({ method, path }) => [method, path])).toEqual([
    ["POST", "/api/v1/issues/DEMO-21/artifacts"],
    ["POST", "/api/v1/issues/DEMO-21/artifacts"],
  ]);
  expect(JSON.parse(writes[1]?.body ?? "")).toMatchObject({
    name: "plan.md",
    content: revisedPlan,
    precondition: JSON.parse(precondition),
  });
  expect(runs.map(({ stdout }) => stdout.includes("REBUILD_WRITE_RECORDED"))).toEqual([true, true]);
  const reads = await readRows(run);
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
        { checkout }
      );
    },
  });
  expect(production.requests).toEqual(
    planningReads.map((route) =>
      route === plansRoute ? plansUntil : `${route}${route.includes("?") ? "&" : "?"}${atTheCut}`
    )
  );
  expect(production.trades).toEqual([]);
  expect(comments).toEqual([planningComment]);

  await expect(
    captureDispatch({ ...production.env, SKILL_REBUILD_AS_OF: "broker" }, [issuePath], kase.at)
  ).rejects.toThrow("SKILL_REBUILD_AS_OF takes query");
  expect(production.requests).toHaveLength(planningReads.length);
});

const answeredKase = RebuildCase.parse({
  ...planningKase,
  world: {
    ...planningKase.world,
    writes: "answered",
    filed: ["DEMO-30", "DEMO-31"],
    spareKeys: ["DEMO-90"],
  },
});

function filing(title: string, parent = "DEMO-21") {
  return {
    args: ["issue", "--project", "DEMO", "--parent", parent, "--title", title, "--spec-file", "-"],
    stdin: `# ${title}\n\nThe work of ${title}.\n`,
  };
}

function uploading(issue: string, stdin: string, ...more: string[]) {
  return {
    args: ["artifact", "--issue", issue, "--name", "plan.md", "--content-file", "-", ...more],
    stdin,
  };
}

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
  const filings = (await writeRows(run)).filter((row) => row.path === "/api/v1/issues");
  expect(filings.map(({ answered }) => answered)).toEqual([true, true, true, false]);
  expect(JSON.parse(filings[0]?.body ?? "")).toMatchObject({
    title: "Child one",
    parent: "DEMO-21",
  });
  expect(filings[3]?.reason).toContain("world.filed and world.spareKeys are used up");
  const reads = await readRows(run);
  expect(reads).toContainEqual(
    expect.objectContaining({
      path: `/api/v1/issues/DEMO-31?referenced_by_count=none&${atTheCut}`,
      status: 200,
      captured: true,
      from: "writes",
    })
  );
});

test("a run reads issue backlink-count behavior from the served checkout for answered and unanswered writes, under parseBacklinkCountForm or issueReadCountsBacklinks", async () => {
  const countedIssue = dispatchIssue(kase.issue.key, "DEMO-20", {
    created_at: "2025-12-01T00:00:00Z",
    referenced_by_count: 7,
  });
  const route = `${issuePath}?referenced_by_count=none`;
  for (const memberParser of ["parseBacklinkCountForm", "issueReadCountsBacklinks"] as const) {
    for (const servedCounts of [false, true]) {
      for (const writes of ["answered", undefined] as const) {
        for (const named of [true, false]) {
          const input = RebuildCase.parse({
            ...planningKase,
            world: {
              ...planningKase.world,
              ...(writes === undefined ? {} : { writes }),
              ...(named ? { served: parser.commit } : {}),
            },
          });
          const counts = named ? servedCounts : !servedCounts;
          let response: { status: number; body: unknown } | undefined;
          const { run } = await stagePlanningRun(
            async (_cwd, agent) => {
              const read = await fetch(`${agent.DISPATCH_URL}${route}`);
              response = { status: read.status, body: await read.json() };
            },
            {
              input,
              world: { [issuePath]: countedIssue },
              caseCheckout: async (commit, directory) => {
                await checkout(commit, directory);
                const api = path.join(directory, "packages/envoy/internal/dispatch/api");
                await mkdir(api, { recursive: true });
                const declaresCounts =
                  commit === planningKase.commit ? !servedCounts : servedCounts;
                await writeFile(
                  path.join(api, "issue_queries.go"),
                  `package api\n\nfunc ${declaresCounts ? memberParser : "otherIssueQuery"}() {}\n`
                );
              },
            }
          );
          expect({ memberParser, named, writes, servedCounts, response }).toEqual({
            memberParser,
            named,
            writes,
            servedCounts,
            response: {
              status: 200,
              body: { ...countedIssue, referenced_by_count: counts ? null : 7 },
            },
          });
          expect(await readRows(run)).toEqual([
            {
              at: expect.any(String),
              method: "GET",
              path: route,
              status: 200,
              captured: true,
            },
          ]);
        }
      }
    }
  }
}, 5_000);

test.each([
  {
    form: "an inline-table issue read",
    counts: true,
    source: `package api

func (s *server) getIssue(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	var shape readShape
	parts := everyIssueReadPart
	for _, option := range []struct {
		key, value string
		apply      func()
	}{
		{"referenced_by_count", "none", func() { parts.referencedByCount = false }},
		{"artifacts", "documents", func() { parts.documentsOnly = true }},
		{"versions", "latest", func() { parts.artifacts = issueArtifactsWithLatest }},
	} {
		given, err := singleReadForm(query[option.key], option.key, option.value)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if given {
			option.apply()
			shape.members = append(shape.members, readShapeMember{option.key, option.value})
		}
	}
	noteReadShape(r.Context(), shape)
	trees := wantsDisplayTrees(r)
	read, err := s.readIssue(r.Context(), who, r.PathValue("key"), trees, parts)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		if err := s.issueAtTheCut(r.Context(), &read, trees); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	} else if read.Route != nil || issueClaimSession(read.Claim) != "" {
		roster := s.routeRosterOrUnknown(r.Context())
		read.IssueRouteReach = roster.reach(read.Route)
		read.IssueClaimLiveness = roster.claimLiveness(read.Claim, time.Now())
	}
	WriteJSON(w, http.StatusOK, read)
}

func singleReadForm(values []string, key, value string) (bool, error) {
	switch {
	case len(values) == 0:
		return false, nil
	case len(values) == 1 && values[0] == value:
		return true, nil
	}
	return false, errorf(apicode.InvalidQuery, "%s must be given once, as %s", key, value)
}
`,
  },
  {
    form: "an issue read that ignores the count query",
    counts: false,
    source: `package api

func (s *server) getIssue(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	trees := wantsDisplayTrees(r)
	read, err := s.readIssue(r.Context(), who, r.PathValue("key"), trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		if err := s.issueAtTheCut(r.Context(), &read, trees); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	} else if read.Route != nil || issueClaimSession(read.Claim) != "" {
		roster := s.routeRosterOrUnknown(r.Context())
		read.IssueRouteReach = roster.reach(read.Route)
		read.IssueClaimLiveness = roster.claimLiveness(read.Claim, time.Now())
	}
	WriteJSON(w, http.StatusOK, read)
}

type issueDetail struct {
	ReferencedByCount int \`json:"referenced_by_count"\`
}
`,
  },
  {
    form: "an issue read with count syntax only in comments and unrelated literals",
    counts: false,
    source: `package api

var example = \`
func (s *server) getIssue(w http.ResponseWriter, r *http.Request) {
	for _, option := range []struct {
		key, value string
		apply      func()
	}{
		{"referenced_by_count", "none", func() { parts.referencedByCount = false }},
	} {
		given, err := singleReadForm(query[option.key], option.key, option.value)
		if given {
			option.apply()
		}
	}
}
\`

/*
func (s *server) getIssue(w http.ResponseWriter, r *http.Request) {
	for _, option := range []struct {
		key, value string
		apply      func()
	}{
		{"referenced_by_count", "none", func() { parts.referencedByCount = false }},
	} {
		given, err := singleReadForm(query[option.key], option.key, option.value)
		if given {
			option.apply()
		}
	}
}
*/

func (s *server) getIssue(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	parts := everyIssueReadPart
	for _, option := range []struct {
		key, value string
		apply      func()
	}{
		{"artifacts", "documents", func() { parts.documentsOnly = true }},
	} {
		given, err := singleReadForm(query[option.key], option.key, option.value)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if given {
			option.apply()
		}
	}
}

func singleReadForm(values []string, key, value string) (bool, error) {
	switch {
	case len(values) == 0:
		return false, nil
	case len(values) == 1 && values[0] == value:
		return true, nil
	}
	return false, errorf(apicode.InvalidQuery, "%s must be given once, as %s", key, value)
}
`,
  },
])(
  "a run replays backlink-count queries for $form",
  async ({ source, counts }) => {
    const countedIssue = dispatchIssue(kase.issue.key, "DEMO-20", {
      created_at: "2025-12-01T00:00:00Z",
      referenced_by_count: 7,
    });
    const uncountedIssue = { ...countedIssue, referenced_by_count: null };
    const invalidQuery = {
      error: "referenced_by_count must be given once, as none",
      code: "INVALID_QUERY",
    };
    const queries = [
      "",
      "?referenced_by_count=none",
      "?referenced_by_count=other",
      "?referenced_by_count=stored",
      "?referenced_by_count=stored_or_live",
      "?referenced_by_count=",
      "?referenced_by_count",
      "?referenced_by_count=none&referenced_by_count=none",
    ];
    for (const writes of ["answered", undefined] as const) {
      for (const named of [true, false]) {
        const input = RebuildCase.parse({
          ...planningKase,
          world: {
            ...planningKase.world,
            ...(writes === undefined ? {} : { writes }),
            ...(named ? { served: parser.commit } : {}),
          },
        });
        const responses: { status: number; body: unknown }[] = [];
        const { run, requests } = await stagePlanningRun(
          async (_cwd, agent) => {
            for (const query of queries) {
              const read = await fetch(`${agent.DISPATCH_URL}${issuePath}${query}`);
              responses.push({ status: read.status, body: await read.json() });
            }
          },
          {
            input,
            world: { [issuePath]: countedIssue },
            caseCheckout: async (commit, directory) => {
              await checkout(commit, directory);
              const api = path.join(directory, "packages/envoy/internal/dispatch/api");
              await mkdir(api, { recursive: true });
              const selected = named ? commit === parser.commit : commit === planningKase.commit;
              await writeFile(
                path.join(api, "issue_queries.go"),
                selected ? source : "package api\n\nfunc parseBacklinkCountForm() {}\n"
              );
            },
          }
        );
        const statuses = counts ? [200, 200, 400, 400, 400, 400, 400, 400] : Array(8).fill(200);
        expect({ named, writes, responses }).toEqual({
          named,
          writes,
          responses: counts
            ? [
                { status: 200, body: countedIssue },
                { status: 200, body: uncountedIssue },
                ...Array.from({ length: 6 }, () => ({ status: 400, body: invalidQuery })),
              ]
            : queries.map(() => ({ status: 200, body: countedIssue })),
        });
        expect(requests).toContain(issuePath);
        expect(requests.some((route) => route.includes("referenced_by_count"))).toBe(false);
        expect(await readRows(run)).toEqual(
          queries.map((query, index) => ({
            at: expect.any(String),
            method: "GET",
            path: `${issuePath}${query}`,
            status: statuses[index],
            captured: true,
          }))
        );
      }
    }
  },
  5_000
);

test("rebuild answers a filed issue's plan upload and its later versions as Dispatch does", async () => {
  const docRead = { args: ["doc-read", "--issue", "DEMO-30", "--artifact", "plan.md"] };
  const forced = (token: string, stdin: string) =>
    uploading(
      "DEMO-30",
      stdin,
      "--force",
      "--precondition-json",
      JSON.stringify({ document: token })
    );
  let runs: CliRun[] = [];
  let token = "";
  const { run } = await stagePlanningRun(
    async (cwd, agent) => {
      runs = await agentDispatch(cwd, agent, [
        filing("Child one"),
        uploading("DEMO-30", firstPlan),
        docRead,
      ]);
      token = /^Document token: (sha256:[0-9a-f]{64})$/m.exec(runs[2]?.stdout ?? "")?.[1] ?? "";
      runs.push(
        ...(await agentDispatch(cwd, agent, [
          forced(token, revisedPlan),
          docRead,
          forced(token, firstPlan),
        ]))
      );
    },
    { input: answeredKase }
  );
  expect(runs.map(({ code }) => code)).toEqual([0, 0, 0, 0, 0, 1]);
  expect(runs[1]?.stdout).toContain("Uploaded plan.md as version 1, a document");
  expect(runs[2]?.stdout).toContain(`\n${firstPlan}`);
  expect(token).not.toBe("");
  expect(runs[3]?.stdout).toContain("Uploaded plan.md as version 2, a document");
  expect(runs[4]?.stdout).toContain(`\n${revisedPlan}`);
  expect(runs[4]?.stdout).not.toContain(token);
  expect(runs[5]?.stdout).toContain("PRECONDITION_FAILED");
  const uploads = (await writeRows(run)).filter(
    (row) => row.path === "/api/v1/issues/DEMO-30/artifacts"
  );
  expect(uploads.map(({ answered }) => answered)).toEqual([true, true, true]);
  expect(JSON.parse(uploads[0]?.body ?? "")).toMatchObject({ name: "plan.md", content: firstPlan });
  expect(JSON.parse(uploads[1]?.body ?? "")).toMatchObject({
    content: revisedPlan,
    precondition: { document: token },
  });
  const reads = await readRows(run);
  expect(reads.filter((read) => !read.captured)).toEqual([]);
  expect(reads.filter((read) => read.from === "writes").map((read) => read.path)).toContain(
    `/api/v1/issues/DEMO-30?referenced_by_count=none&${atTheCut}`
  );
});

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
  const writes = await writeRows(run);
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

test("rebuild answers a planning case's document edit and approval request", async () => {
  let runs: CliRun[] = [];
  const ops = [{ op: "insert", after: "end", markdown: "The spec's one rule." }];
  const { run } = await stagePlanningRun(
    async (cwd, agent) => {
      runs = await agentDispatch(cwd, agent, [
        {
          args: [
            ...["doc-edit", "--issue", "DEMO-21", "--artifact", "spec-md", "--summary", "A rule."],
            ...["--precondition-json", JSON.stringify({ document: liveTextToken })],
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
  const writes = await writeRows(run);
  expect(writes.map(({ method, path, answered }) => [method, path, answered])).toEqual([
    ["POST", "/api/v1/artifacts/art-21/edits", true],
    ["POST", "/api/v1/artifacts/art-21/approval-requests", true],
  ]);
});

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
  expect(await writeRows(run)).toEqual([
    expect.objectContaining({
      method: "POST",
      path: "/api/v1/issues/DEMO-21/asks",
      answered: false,
      reason: "POST /api/v1/issues/DEMO-21/asks is not a write the stand-in answers",
    }),
  ]);
});

// If this test fails because it is brittle, delete it.
test("rebuild keeps on each answered write's row the status the stand-in answered it with", async () => {
  const older = JSON.stringify({ document: `sha256:${"d".repeat(64)}` });
  const commands = [
    filing("Child one"),
    uploading("DEMO-30", "# Plan\n\nOne task.\n"),
    uploading("DEMO-30", "# Plan\n\nTwo tasks.\n", "--force", "--precondition-json", older),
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
    (await writeRows(run)).map(({ path, answered, status }) => [path, answered, status])
  ).toEqual([
    ["/api/v1/issues", true, 201],
    ["/api/v1/issues/DEMO-30/artifacts", true, 201],
    ["/api/v1/issues/DEMO-30/artifacts", true, 409],
    ["/api/v1/issues/DEMO-21/asks", false, 403],
  ]);

  const { run: unanswered } = await stagePlanningRun(async (cwd, agent) => {
    await agentDispatch(cwd, agent, commands);
  });
  const rows = await writeRows(unanswered);
  expect(rows.map(({ method, path }) => [method, path])).toContainEqual([
    "POST",
    "/api/v1/issues/DEMO-21/asks",
  ]);
  expect(rows.map((row) => Object.keys(row).sort())).toEqual(
    rows.map(() => ["at", "body", "method", "path"])
  );
});

// If this test fails because it is brittle, delete it.
test("rebuild answers each write 403 in a planning case whose writes are not answered", async () => {
  let runs: CliRun[] = [];
  const { run } = await stagePlanningRun(async (cwd, agent) => {
    runs = await agentDispatch(cwd, agent, [
      filing("Child one"),
      uploading("DEMO-21", "# Plan\n"),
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
  const writes = await writeRows(run);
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
        uploading("DEMO-23", plan),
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
  const reads = await readRows(run);
  expect(reads.filter((read) => !read.captured)).toEqual([]);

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
        uploading("DEMO-30", "# Plan\n\nOne task.\n"),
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

const goTimeForm = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d*[1-9])?Z$/;

test("rebuild answers the run's own session's reads of itself as Dispatch answers a session with no ask and no answer, and leaves another session's uncaptured", async () => {
  const since = "2026-01-01T00:00:00.120+01:00";
  const reads = (who: string) => [
    `/api/v1/asks/open?author_session=${who}`,
    `/api/v1/asks/open?author_session=${who}&${atTheCut}`,
    `/api/v1/agents/${who}/answers?since=${encodeURIComponent(since)}&max_chars=8000`,
    `/api/v1/agents/${who}/answers?max_chars=8000&${atTheCut}`,
  ];
  let session = "";
  const answered: { status: number; asOf: string | null; body: unknown }[] = [];
  const runs: number[][] = [];
  const diagnostics: CliRun[][] = [];
  const { run } = await stagePlanningRun(async (cwd, agent) => {
    session = agent.SKILL_REBUILD_SESSION_ID ?? "";
    for (const who of [session, "ses-other"]) {
      for (const route of reads(who)) {
        const response = await fetch(`${agent.DISPATCH_URL}${route}`);
        answered.push({
          status: response.status,
          asOf: response.headers.get(DISPATCH_AS_OF_HEADER),
          body: await response.json(),
        });
      }
      const cli = await agentDispatch(
        cwd,
        agent,
        [{ args: ["open-asks"] }, { args: ["answers"] }],
        who
      );
      runs.push(cli.map(({ code }) => code));
      diagnostics.push(cli);
    }
  });
  expect(session).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  const noAsk = { session_id: session, opened_since: false, count: 0 };
  const none = { waiting_on_human: 0, waiting_on_agent: 0, asks: [] };
  const notCaptured = {
    status: 404,
    asOf: null,
    body: expect.objectContaining({ code: "REBUILD_NOT_CAPTURED" }),
  };
  expect(answered).toEqual([
    {
      status: 200,
      asOf: null,
      body: { ...noAsk, as_of: expect.stringMatching(goTimeForm), ...none },
    },
    { status: 200, asOf: planningKase.at, body: { ...noAsk, as_of: planningKase.at, ...none } },
    {
      status: 200,
      asOf: null,
      body: { session_id: session, since: "2025-12-31T23:00:00.12Z", total: 0, items: [] },
    },
    {
      status: 200,
      asOf: planningKase.at,
      body: { session_id: session, since: "2025-12-29T00:00:00Z", total: 0, items: [] },
    },
    ...reads("ses-other").map(() => notCaptured),
  ]);
  const first = answered[0]?.body;
  if (typeof first !== "object" || first === null || !("as_of" in first)) {
    throw new Error("the run's own open asks read answered no as_of");
  }
  expect(Date.parse(String(first.as_of))).toBeGreaterThanOrEqual(Date.parse(planningKase.at));
  expect(Object.keys(first)).toEqual([
    "session_id",
    "as_of",
    "opened_since",
    "count",
    "waiting_on_human",
    "waiting_on_agent",
    "asks",
  ]);
  expect(runs[0], JSON.stringify(diagnostics[0])).toEqual([0, 0]);
  const rows = (await readRows(run)).map((row) => DispatchReadLine.parse(row));
  const of = (who: string) =>
    rows
      .filter(({ path: read }) => read.includes(who))
      .map(({ path: read, status, captured, from }) => ({ read, status, captured, from }));
  const cliReads = (who: string) => [
    `/api/v1/asks/open?author_session=${who}&${atTheCut}`,
    `/api/v1/agents/${who}/answers?command_outcomes=true&${atTheCut}`,
  ];
  expect(of(session)).toEqual(
    [...reads(session), ...cliReads(session)].map((read) => ({
      read,
      status: 200,
      captured: true,
      from: "session",
    }))
  );
  expect(of("ses-other")).toEqual(
    [...reads("ses-other"), ...cliReads("ses-other")].map((read) => ({
      read,
      status: 404,
      captured: false,
      from: undefined,
    }))
  );
});

test("rebuild answers each later session the launcher makes as it answers the run's own", async () => {
  const route = (who: string) => `/api/v1/asks/open?author_session=${who}`;
  const statuses: number[] = [];
  let first = "";
  let later: string[] = [];
  const { run } = await stagePlanningRun(async (_cwd, agent, _requests, newSession) => {
    first = agent.SKILL_REBUILD_SESSION_ID ?? "";
    later = [newSession(), newSession()];
    for (const who of [...later, "ses-other"]) {
      const response = await fetch(`${agent.DISPATCH_URL}${route(who)}`);
      await response.text();
      statuses.push(response.status);
    }
  });
  for (const who of later)
    expect(who).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  expect(new Set([first, ...later]).size).toBe(3);
  expect(statuses).toEqual([200, 200, 404]);
  const rows = (await readRows(run)).map((row) => DispatchReadLine.parse(row));
  expect(
    later.map((who) => rows.filter((row) => row.path === route(who)).map((row) => row.from))
  ).toEqual([["session"], ["session"]]);
});

const credentialsKase = RebuildCase.parse({
  ...planningKase,
  id: "credentials-case",
  world: { ...planningKase.world, scan: "credentials" },
});

const customerProse = "a reader could make Anthropic refuse every INFRA session";

const publicRefusal = /ghp_[A-Za-z0-9]{36}|\bAnthropic\b/;

async function credentialsForm(dir: string): Promise<string> {
  return scannerStandIn(
    dir,
    "legion-credentials",
    "credentials",
    [
      `const found = text.split("\\n").flatMap((line, i) => ${GITHUB_PAT.toString()}.test(line) ? ["  line " + (i + 1) + ": github-pat"] : []);`,
      `if (found.length > 0) console.error(["LEAK CHECK: refusing rebuilt case: the credential rules match it", ...found, "  rules: github-pat"].join("\\n"));`,
      "process.exit(found.length > 0 ? 3 : 0);",
    ].join("\n")
  );
}

test("rebuild stages no planning case under the credentials scan whose text holds a credential, naming its rule", async () => {
  const { dir, deps, uploads } = fixture(`Plan DEMO-21. The token is ${plantedToken}.`);
  const legion = await credentialsForm(dir);
  const result = await rebuild(
    credentialsKase,
    dir,
    {},
    {
      ...deps,
      scanCredentials: (file) => scanForCredentials(file, legion),
    }
  ).catch((error: unknown) => error);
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
  ).toThrow("world.scan is not valid at the reviewing moment, only at planning");
});

test("rebuild stages a planning case under the credentials scan whose text names a customer in prose", async () => {
  const { dir, deps, uploads } = fixture(`Plan DEMO-21: ${customerProse}.`);
  const legion = await credentialsForm(dir);
  const text = await credentialScanner(dir, publicRefusal);
  await rebuild(
    credentialsKase,
    dir,
    {},
    {
      ...deps,
      scan: (file) => scanWithLeakGuard(file, text),
      scanCredentials: (file) => scanForCredentials(file, legion),
    }
  );
  expect(uploads).toHaveLength(1);
  expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toEqual([
    { case: credentialsKase.id, event: "scan", result: "clean" },
    ...stagedRows(credentialsKase.id, uploads[0]),
  ]);
  expect(await readFile(`${legion}.stdin`, "utf8")).toContain(customerProse);
});

const notesVersion = "/api/v1/artifacts/art-22/versions/1";
const specText = "/api/v1/artifacts/art-21/text";

const liveText = (markdown: string) => ({ markdown, token: liveTextToken, version: 1, asks: [] });

const archiveBytes = new Uint8Array([0x50, 0x4b, 0x03, 0x04, 0xff, 0xfe, 0x00, 0x01]);

const pastedSession = `${[
  { type: "session", id: "ses-pasted", cwd: "/work" },
  { type: "message", message: { role: "user", content: [{ type: "text", text: "Plan it." }] } },
  {
    type: "message",
    message: { role: "assistant", content: [{ type: "text", text: "I read the spec." }] },
  },
  { type: "message", message: { role: "user", content: [{ type: "text", text: "Go on." }] } },
]
  .map((entry) => JSON.stringify(entry))
  .join("\n")}\n`;

async function stageDocuments(
  input: RebuildCase,
  {
    mode = "broker",
    run,
    ...dispatch
  }: NonNullable<Parameters<typeof planningDispatch>[2]> & {
    mode?: "broker" | "query";
    run?: (cwd: string, agent: Environment) => Promise<void>;
  } = {}
) {
  const staging = fixture();
  const production = await planningDispatch(staging.dir, mode, dispatch);
  const legion = await credentialsForm(staging.dir);
  let staged: StagedCase | undefined;
  const result = await rebuild(input, staging.dir, production.env, {
    ...staging.deps,
    dispatch: captureDispatch,
    scanCredentials: (file) => scanForCredentials(file, legion),
    async runJobs(object) {
      const bundle = stagedObject(staging.objects, object);
      staged = StagedCase.parse(JSON.parse(bundle));
      if (run !== undefined) {
        await runStagedCase(bundle, path.join(staging.dir, "run"), {}, run, { checkout });
      }
    },
  }).catch((error: unknown) => error);
  const record = await jsonl(path.join(staging.dir, "rebuild.jsonl"));
  return { ...staging, production, staged, result, record };
}

function bet992Refused(input: RebuildCase, read: string, why: string) {
  return {
    error: new Error(`case ${input.id} refused by the rule bet-992: its turn read ${read}, ${why}`),
    row: { case: input.id, event: "scan", result: "refused", policy: "bet-992", path: read },
  };
}

test("rebuild refuses a planning case whose turn read a document that holds a run pasted as JSON Lines", async () => {
  const input = RebuildCase.parse({ ...credentialsKase, dispatchReads: [notesVersion] });
  const { result, record, uploads } = await stageDocuments(input, {
    world: { [notesVersion]: pastedSession },
  });
  const refused = bet992Refused(input, notesVersion, "a document that holds a pasted run");
  expect(result).toEqual(refused.error);
  expect(record).toEqual([refused.row]);
  expect(uploads).toEqual([]);
});

test("rebuild refuses a planning case whose turn read a document text that holds a run pasted as plain-text dialogue", async () => {
  const input = RebuildCase.parse({ ...credentialsKase, dispatchReads: [specText] });
  const dialogue =
    "# Notes\n\nHuman: Plan the stale reads.\nAssistant: I read the spec first.\nHuman: Go on.\n";
  const { result, record, uploads } = await stageDocuments(input, {
    world: { [specText]: liveText(dialogue) },
  });
  const refused = bet992Refused(input, specText, "a document that holds a pasted run");
  expect(result).toEqual(refused.error);
  expect(record).toEqual([refused.row]);
  expect(uploads).toEqual([]);
});

test("rebuild refuses a planning case whose turn read a document text that holds a run pasted in a fence after a backtick line indented 4 spaces", async () => {
  const input = RebuildCase.parse({ ...credentialsKase, dispatchReads: [specText] });
  const notes = (indent: string) =>
    liveText(
      [
        "# Notes",
        "",
        "The CLI prints a fence as a line of its own:",
        "",
        `${indent}\`\`\``,
        "",
        "```jsonl",
        pastedSession.trimEnd(),
        "```",
      ].join("\n")
    );
  const indented = await stageDocuments(input, { world: { [specText]: notes("    ") } });
  const refused = bet992Refused(input, specText, "a document that holds a pasted run");
  expect(indented.result).toEqual(refused.error);
  expect(indented.record).toEqual([refused.row]);
  expect(indented.uploads).toEqual([]);

  const fence = await stageDocuments(input, { world: { [specText]: notes("   ") } });
  expect(fence.result).toBeUndefined();
  expect(fence.uploads).toHaveLength(1);
  expect(fence.record).toEqual([
    { case: input.id, event: "scan", result: "clean" },
    ...stagedRows(input.id, fence.uploads[0]),
  ]);
});

const platform = ["Tai", "ga"].join("");
const platformRepository = `binary-equivalence-${platform.toLowerCase()}`;

test("rebuild stages a planning case whose reads name a data platform and quote one line of a transcript", async () => {
  const input = RebuildCase.parse({
    ...credentialsKase,
    dispatchReads: [specText, "/api/v1/issues/DEMO-21"],
  });
  const quoted = JSON.stringify({
    type: "message",
    message: { role: "user", content: "Plan it." },
  });
  const spec = [
    `# Keep the ${platform} cache of ${platformRepository}`,
    "",
    `The cache of github.com/example/${platformRepository} drops a run. Its transcript's first line:`,
    "",
    "```json",
    quoted,
    "```",
    "",
    "User: the owner who reads this spec.",
  ].join("\n");
  const { record, uploads, staged } = await stageDocuments(input, {
    world: {
      "/api/v1/issues/DEMO-21": dispatchIssue("DEMO-21", "DEMO-20", {
        title: `Keep the ${platform} cache`,
        artifacts: [
          planningDocument("art-21", "DEMO-21", "spec.md", "doc"),
          planningDocument("art-22", "DEMO-21", "notes.txt", "file"),
        ],
        created_at: planningStart,
      }),
      [specText]: liveText(spec),
    },
  });
  expect(uploads).toHaveLength(1);
  expect(record).toEqual([
    { case: input.id, event: "scan", result: "clean" },
    ...stagedRows(input.id, uploads[0]),
  ]);
  expect(textOf(staged?.dispatch.find((read) => read.path === specText))).toContain(
    platformRepository
  );
});

test("rebuild refuses a case whose turn read a version that is not UTF-8 text, and withholds one only a follow-up read meets", async () => {
  const turn = RebuildCase.parse({ ...credentialsKase, dispatchReads: [notesVersion] });
  const read = await stageDocuments(turn, { world: { [notesVersion]: archiveBytes } });
  const refused = bet992Refused(turn, notesVersion, "a document that is not UTF-8 text");
  expect(read.result).toEqual(refused.error);
  expect(read.record).toEqual([refused.row]);
  expect(read.uploads).toEqual([]);

  let replayed: { status: number; body: unknown } | undefined;
  const followed = await stageDocuments(credentialsKase, {
    world: { [notesVersion]: archiveBytes },
    run: async (_cwd, agent) => {
      const response = await fetch(`${agent.DISPATCH_URL}${notesVersion}?${atTheCut}`);
      replayed = { status: response.status, body: await response.json() };
    },
  });
  expect(followed.result).toBeUndefined();
  expect(followed.uploads).toHaveLength(1);
  expect(followed.staged?.dispatch.map((each) => each.path)).not.toContain(notesVersion);
  expect(followed.staged?.withheld).toEqual([notesVersion]);
  expect(followed.record).toEqual([
    { case: credentialsKase.id, event: "withheld", path: notesVersion, reason: "not UTF-8 text" },
    { case: credentialsKase.id, event: "scan", result: "clean" },
    ...stagedRows(credentialsKase.id, followed.uploads[0]),
  ]);
  expect(replayed).toEqual({
    status: 404,
    body: expect.objectContaining({ code: "REBUILD_NOT_CAPTURED" }),
  });
  const rows = (await readRows(path.join(followed.dir, "run"))).map((row) =>
    DispatchReadLine.parse(row)
  );
  expect(rows).toEqual([
    {
      at: expect.any(String),
      method: "GET",
      path: `${notesVersion}?${atTheCut}`,
      status: 404,
      captured: false,
      withheld: true,
    },
  ]);
});

const pastedDialogue =
  "Human: Plan the stale reads.\nAssistant: I read the spec first.\nHuman: Go on.\n";

test("rebuild withholds a document and comments that only follow-up reads meet and that hold a pasted run, and refuses a case whose turn read them", async () => {
  const comments = "/api/v1/issues/DEMO-21/comments";
  const thread = "/api/v1/comments/cmt-1";
  const world = {
    [notesVersion]: pastedSession,
    [comments]: [{ ...planningComment, body: pastedDialogue }],
    [thread]: { comment: planningComment, replies: [{ ...laterComment, body: pastedSession }] },
  };
  const followed = await stageDocuments(credentialsKase, { world });
  expect(followed.result).toBeUndefined();
  expect(followed.uploads).toHaveLength(1);
  expect(followed.staged?.withheld).toEqual([comments, notesVersion, thread]);
  expect(followed.staged?.dispatch.map((read) => read.path)).not.toContain(comments);
  const withheld = (route: string) => ({
    case: credentialsKase.id,
    event: "withheld",
    path: route,
    reason: "holds a pasted run",
  });
  expect(followed.record).toEqual([
    withheld(comments),
    withheld(notesVersion),
    withheld(thread),
    { case: credentialsKase.id, event: "scan", result: "clean" },
    ...stagedRows(credentialsKase.id, followed.uploads[0]),
  ]);

  const turn = RebuildCase.parse({ ...credentialsKase, dispatchReads: [comments] });
  const read = await stageDocuments(turn, { world });
  const refused = bet992Refused(turn, comments, "a post that holds a pasted run");
  expect(read.result).toEqual(refused.error);
  expect(read.record).toEqual([refused.row]);
  expect(read.uploads).toEqual([]);
});

test("rebuild withholds a page of events whose comment event holds a pasted run, and refuses a case whose turn read it", async () => {
  const events = "/api/v1/issues/DEMO-21/events?after=2&limit=10";
  const world = {
    [events]: [
      {
        seq: 11,
        type: "comment.created",
        issue_key: "DEMO-21",
        actor: planningActor,
        created_at: planningStart,
        payload: { id: "cmt-1", body: pastedDialogue, body_truncated: false },
      },
    ],
  };
  let replayed: { status: number; body: unknown } | undefined;
  const followed = await stageDocuments(credentialsKase, {
    world,
    run: async (_cwd, agent) => {
      const response = await fetch(`${agent.DISPATCH_URL}${events}&${atTheCut}`);
      replayed = { status: response.status, body: await response.json() };
    },
  });
  expect(followed.result).toBeUndefined();
  expect(followed.uploads).toHaveLength(1);
  expect(followed.staged?.withheld).toEqual([events]);
  expect(followed.staged?.dispatch.map((read) => read.path)).not.toContain(events);
  expect(followed.record).toEqual([
    { case: credentialsKase.id, event: "withheld", path: events, reason: "holds a pasted run" },
    { case: credentialsKase.id, event: "scan", result: "clean" },
    ...stagedRows(credentialsKase.id, followed.uploads[0]),
  ]);
  expect(replayed).toEqual({
    status: 404,
    body: expect.objectContaining({ code: "REBUILD_NOT_CAPTURED" }),
  });
  const rows = (await readRows(path.join(followed.dir, "run"))).map((row) =>
    DispatchReadLine.parse(row)
  );
  expect(rows).toEqual([
    {
      at: expect.any(String),
      method: "GET",
      path: `${events}&${atTheCut}`,
      status: 404,
      captured: false,
      withheld: true,
    },
  ]);

  const turn = RebuildCase.parse({ ...credentialsKase, dispatchReads: [events] });
  const read = await stageDocuments(turn, { world });
  const refused = bet992Refused(turn, events, "a page of events that holds a pasted run");
  expect(read.result).toEqual(refused.error);
  expect(read.record).toEqual([refused.row]);
  expect(read.uploads).toEqual([]);
});

const wroteKase = RebuildCase.parse({
  ...answeredKase,
  id: "wrote-case",
  world: { ...answeredKase.world, wrote: ["DEMO-20", "DEMO-24"] },
});

function wroteWorld(comments: readonly object[] = []): Record<string, unknown> {
  const spec = planningDocument("art-24", "DEMO-24", "spec.md", "doc");
  return {
    "/api/v1/issues/DEMO-24": dispatchIssue("DEMO-24", "DEMO-2", {
      artifacts: [spec],
      created_at: planningStart,
    }),
    "/api/v1/issues/DEMO-24/comments": comments,
    "/api/v1/issues/DEMO-24/asks": [],
    "/api/v1/issues/DEMO-24/events?after=2&limit=10": [],
    "/api/v1/issues/DEMO-24/events": [],
    "/api/v1/issues/DEMO-24/artifacts": [spec],
    "/api/v1/artifacts/art-24/text": liveText("# Spec of DEMO-24\n"),
    "/api/v1/artifacts/art-24/text?blocks=true": {
      ...liveText("# Spec of DEMO-24\n"),
      blocks: [{ id: "b-spec-title-24", type: "heading", from: 0, to: 17 }],
    },
    "/api/v1/issues/DEMO-2": dispatchIssue("DEMO-2", null, { created_at: planningStart }),
    "/api/v1/issues/DEMO-2/comments": [],
    "/api/v1/issues/DEMO-2/asks": [],
    "/api/v1/issues/DEMO-2/events?after=2&limit=10": [],
    "/api/v1/issues/DEMO-2/events": [],
    "/api/v1/issues/DEMO-2/artifacts": [],
  };
}

const wroteReads = [
  "/api/v1/issues/DEMO-21",
  "/api/v1/issues/DEMO-21/comments",
  "/api/v1/issues/DEMO-21/asks",
  "/api/v1/issues/DEMO-21/artifacts",
  "/api/v1/issues/DEMO-21/events",
  "/api/v1/issues/DEMO-21/events?after=2&limit=10",
  "/api/v1/artifacts/art-21/text",
  "/api/v1/artifacts/art-21/text?blocks=true",
  "/api/v1/artifacts/art-22/versions/1",
  plansRoute,
  "/api/v1/issues/DEMO-20",
  "/api/v1/issues/DEMO-20/comments",
  "/api/v1/issues/DEMO-20/asks",
  "/api/v1/issues/DEMO-20/artifacts",
  "/api/v1/issues/DEMO-20/events",
  "/api/v1/issues/DEMO-22",
  "/api/v1/issues/DEMO-22/comments",
  "/api/v1/issues/DEMO-22/asks",
  "/api/v1/issues/DEMO-22/artifacts",
  "/api/v1/issues/DEMO-22/events",
  "/api/v1/issues/DEMO-24",
  "/api/v1/issues/DEMO-24/comments",
  "/api/v1/issues/DEMO-24/asks",
  "/api/v1/issues/DEMO-24/artifacts",
  "/api/v1/issues/DEMO-24/events",
  "/api/v1/comments/cmt-1",
  "/api/v1/issues/DEMO-20/events?after=2&limit=10",
  "/api/v1/artifacts/art-20/text",
  "/api/v1/artifacts/art-20/text?blocks=true",
  "/api/v1/issues/DEMO-1",
  "/api/v1/issues/DEMO-1/comments",
  "/api/v1/issues/DEMO-1/asks",
  "/api/v1/issues/DEMO-1/artifacts",
  "/api/v1/issues/DEMO-1/events",
  "/api/v1/issues/DEMO-22/events?after=2&limit=10",
  "/api/v1/issues/DEMO-24/events?after=2&limit=10",
  "/api/v1/artifacts/art-24/text",
  "/api/v1/artifacts/art-24/text?blocks=true",
  "/api/v1/issues/DEMO-2",
  "/api/v1/issues/DEMO-2/comments",
  "/api/v1/issues/DEMO-2/asks",
  "/api/v1/issues/DEMO-2/artifacts",
  "/api/v1/issues/DEMO-2/events",
  "/api/v1/issues/DEMO-1/events?after=2&limit=10",
  "/api/v1/issues/DEMO-2/events?after=2&limit=10",
];

test("rebuild captures each issue a planning case's turn wrote to as it captures a planned issue, and withholds such a read under bet-992", async () => {
  const plan = "# Plan of DEMO-24\n\nOne task: an implementer, then a reviewer.\n";
  const commands = [
    uploading("DEMO-24", plan),
    { args: ["doc-read", "--issue", "DEMO-24", "--artifact", "spec-md"] },
  ];
  let runs: CliRun[] = [];
  const { run, requests } = await stagePlanningRun(
    async (cwd, agent) => {
      runs = await agentDispatch(cwd, agent, commands);
    },
    { input: wroteKase, world: wroteWorld() }
  );
  expect(requests).toEqual(wroteReads.map((route) => (route === plansRoute ? plansUntil : route)));
  expect(runs.map(({ code }) => code)).toEqual([0, 0]);
  expect(runs[1]?.stdout).toContain("# Spec of DEMO-24");
  const writes = await writeRows(run);
  expect(writes.map(({ path, answered, status }) => [path, answered, status])).toEqual([
    ["/api/v1/issues/DEMO-24/artifacts", true, 201],
  ]);
  expect((await readRows(run)).filter((read) => !read.captured)).toEqual([]);

  let unnamed: CliRun[] = [];
  const bare = await stagePlanningRun(
    async (cwd, agent) => {
      unnamed = await agentDispatch(cwd, agent, [uploading("DEMO-24", plan)]);
    },
    { input: answeredKase, world: wroteWorld() }
  );
  expect(bare.requests).toEqual(
    planningReads.map((route) => (route === plansRoute ? plansUntil : route))
  );
  expect(unnamed.map(({ code }) => code)).toEqual([1]);
  expect(unnamed[0]?.stdout).toContain("REBUILD_NOT_CAPTURED");
  expect(await writeRows(bare.run)).toEqual([]);

  const comments = "/api/v1/issues/DEMO-24/comments";
  const pasted = { ...planningComment, id: "cmt-24", issue_key: "DEMO-24", body: pastedDialogue };
  const held = await stageDocuments(wroteKase, { world: wroteWorld([pasted]) });
  expect(held.result).toBeUndefined();
  expect(held.staged?.withheld).toEqual([comments]);
  const staged = held.staged?.dispatch.map((read) => read.path);
  expect(staged).not.toContain(comments);
  expect(staged).toContain("/api/v1/issues/DEMO-24/artifacts");
  expect(held.record).toEqual([
    { case: wroteKase.id, event: "withheld", path: comments, reason: "holds a pasted run" },
    { case: wroteKase.id, event: "scan", result: "clean" },
    ...stagedRows(wroteKase.id, held.uploads[0]),
  ]);

  const wrote = (base: RebuildCase, keys: string[]) =>
    RebuildCase.parse({ ...base, world: { ...base.world, wrote: keys } });
  expect(() => wrote(answeredKase, ["DEMO-30"])).toThrow(
    "world.wrote must hold no key of world.filed"
  );
  expect(() => wrote(planningKase, ["DEMO-24", "DEMO-24"])).toThrow(
    "world.wrote must name each issue once"
  );
  expect(() => wrote(kase, ["DEMO-24"])).toThrow(
    "world.wrote is not valid at the reviewing moment, only at planning"
  );
});

const afterTheCut = "2026-01-02T00:00:00Z";

test("rebuild serves no rating of the plans read recorded after the case's time, and names each member whose time it cannot read", async () => {
  const earlier = {
    rating: 4,
    reason: "The plan of DEMO-5 fit.",
    step_id: "DEMO-5",
    ended_at: "2025-12-20T00:00:00Z",
  };
  const rerated = {
    ...finishedIssue("DEMO-5", "2025-12-20T00:00:00Z"),
    ratings: [
      earlier,
      { rating: 2, reason: "MARK-LATE The retro.", step_id: "DEMO-5-retro", ended_at: afterTheCut },
    ],
    ended_at: afterTheCut,
    fixes: 1,
  };
  const ratedLater = {
    ...finishedIssue("DEMO-4", "2025-12-10T00:00:00Z"),
    ratings: [
      { rating: 3, reason: "MARK-LATE A retro.", step_id: "DEMO-4-retro", ended_at: afterTheCut },
    ],
    ended_at: afterTheCut,
  };
  let served: unknown;
  const { staged, record, uploads } = await stageDocuments(credentialsKase, {
    plans: [rerated, ratedLater],
    run: async (_cwd, agent) => {
      served = await (await fetch(`${agent.DISPATCH_URL}${plansRoute}`)).json();
    },
  });
  const plans = textOf(staged?.dispatch.find((read) => read.path === plansRoute));
  expect(plans).not.toContain("MARK-LATE");
  expect(plans === undefined ? undefined : JSON.parse(plans)).toEqual({
    project: "DEMO",
    issues: [
      {
        issue: "DEMO-5",
        title: "Issue DEMO-5",
        closed_at: "2025-12-20T00:00:00Z",
        ratings: [earlier],
        started_at: "2025-12-20T00:00:00Z",
      },
    ],
    total: 1,
    finished_total: 2,
  });
  expect(served).toEqual(JSON.parse(plans ?? "null"));
  const members = ["plan", "failed_steps", "set_model_steps", "fixes", "experiment", "variant"];
  expect(record).toEqual([
    {
      case: credentialsKase.id,
      event: "dispatch",
      result: "partial",
      path: plansRoute,
      leftOut: members.map((member) => `DEMO-5.${member}`),
    },
    { case: credentialsKase.id, event: "scan", result: "clean" },
    ...stagedRows(credentialsKase.id, uploads[0]),
  ]);
});

test("rebuild starts no run whose checkout is under a .omp", async () => {
  const { staged } = await stageDocuments(planningKase);
  const home = fresh();
  await mkdir(path.join(home, ".omp"));
  const launched: string[] = [];
  const run = async (tmp: string, record: string) => {
    await mkdir(tmp, { recursive: true });
    const saved = process.env.TMPDIR;
    process.env.TMPDIR = tmp;
    try {
      return await runStagedCase(
        JSON.stringify(staged),
        record,
        {},
        async (cwd) => {
          launched.push(cwd);
        },
        { checkout }
      ).catch((error: unknown) => error);
    } finally {
      if (saved === undefined) delete process.env.TMPDIR;
      else process.env.TMPDIR = saved;
    }
  };
  const refused = await run(path.join(home, "tmp"), path.join(home, "run"));
  expect(refused).toBeInstanceOf(Error);
  expect(String(refused)).toContain(
    `is under ${path.join(home, ".omp")}: Oh My Pi reads that .omp`
  );
  expect(launched).toEqual([]);

  const elsewhere = fresh();
  expect(await run(path.join(elsewhere, "tmp"), path.join(elsewhere, "run"))).toBeUndefined();
  expect(launched).toHaveLength(1);
});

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

const LEGION_BUILD: Wait = { part: "the go build of cmd/legion", boundMs: 600_000 };
const withGo = hostGate({ programs: ["go"] });

withGo.describe("a legion built from this checkout", () => {
  const bin = temporaryDirectory("credentials-legion");
  const prebuilt = prebuiltProgram("LEGION_TEST_LEGION");
  const legion = prebuilt ?? path.join(bin, "legion");
  beforeAll(async () => {
    if (withGo.missing || prebuilt !== undefined) return;
    const build = await spawnWithinAsync(
      LEGION_BUILD,
      ["go", "build", "-o", legion, "./cmd/legion"],
      { cwd: DAEMON_MODULE }
    );
    if (build.exitCode !== 0) {
      throw new Error(`go build of cmd/legion exited ${build.exitCode}: ${build.stderr}`);
    }
  }, 665_000);

  test("answers the stage's credentials scan: a planted token refused by github-pat, a customer's name staged", async () => {
    const token = fixture(`Plan DEMO-21. The token is ${plantedToken}.`);
    const scanCredentials = (file: string) => scanForCredentials(file, legion);
    const refused = await rebuild(
      credentialsKase,
      token.dir,
      {},
      {
        ...token.deps,
        scanCredentials,
      }
    ).catch((error: unknown) => error);
    expect(refused).toEqual(new Error(`case ${credentialsKase.id} refused by the credential scan`));
    expect(token.uploads).toEqual([]);
    expect(await jsonl(path.join(token.dir, "rebuild.jsonl"))).toEqual([
      { case: credentialsKase.id, event: "scan", result: "refused", rules: ["github-pat"] },
    ]);

    const customer = fixture(`Plan DEMO-21: ${customerProse}.`);
    await rebuild(credentialsKase, customer.dir, {}, { ...customer.deps, scanCredentials });
    expect(customer.uploads).toHaveLength(1);
  });

  test("answers the stage's credentials scan past 40 findings with the id of each rule that matched", async () => {
    const agentHash = createHash("sha256").update("an agent token the rebuild tests plant");
    // fixture-secret-next-line: fixed, since this row needs the credentials scan to refuse a Dispatch agent token past the report's 40 lines, and a random draw could decide what the scan reads
    const agentToken = `dsp_${agentHash.digest("base64url")}`;
    const lines = Array.from({ length: 41 }, (_, line) => `Line ${line}: ${plantedToken}`);
    const many = fixture([...lines, `The agent's token is ${agentToken} for now.`].join("\n"));
    const refused = await rebuild(
      credentialsKase,
      many.dir,
      {},
      { ...many.deps, scanCredentials: (file) => scanForCredentials(file, legion) }
    ).catch((error: unknown) => error);
    expect(refused).toEqual(new Error(`case ${credentialsKase.id} refused by the credential scan`));
    expect(many.uploads).toEqual([]);
    expect(await jsonl(path.join(many.dir, "rebuild.jsonl"))).toEqual([
      {
        case: credentialsKase.id,
        event: "scan",
        result: "refused",
        rules: ["dispatch-agent-token", "github-pat"],
      },
    ]);
  });

  test("answers the stage's credentials scan: an act's token id in a captured read staged, a secret beside it refused by generic-api-key", async () => {
    const tokenId = createHash("sha256")
      .update("a token id the rebuild tests plant")
      .digest("hex")
      .slice(0, 32)
      .replace(/^(.{8})(.{4})(.{4})(.{4})/, "$1-$2-$3-$4-");
    const plantedSecret = createHash("sha1").update("planted-43").digest("hex");
    const author = { kind: "person", id: "person-1" };
    const acting = { session: "ses-owner", token_id: tokenId };
    const scanCredentials = (file: string) => scanForCredentials(file, legion);
    const staged = fixture();
    await rebuild(
      credentialsKase,
      staged.dir,
      {},
      {
        ...staged.deps,
        dispatch: dispatchAnswering(issue, [
          { ...before, author: { ...author, act: { ...acting, token_name: "ci" } } },
        ]),
        scanCredentials,
      }
    );
    expect(staged.uploads).toHaveLength(1);

    const secret = fixture();
    const refused = await rebuild(
      credentialsKase,
      secret.dir,
      {},
      {
        ...secret.deps,
        dispatch: dispatchAnswering(issue, [
          {
            ...before,
            author: { ...author, act: { ...acting, token: plantedSecret } },
          },
        ]),
        scanCredentials,
      }
    ).catch((error: unknown) => error);
    expect(refused).toEqual(new Error(`case ${credentialsKase.id} refused by the credential scan`));
    expect(secret.uploads).toEqual([]);
    expect(await jsonl(path.join(secret.dir, "rebuild.jsonl"))).toEqual([
      { case: credentialsKase.id, event: "scan", result: "refused", rules: ["generic-api-key"] },
    ]);
  });
});

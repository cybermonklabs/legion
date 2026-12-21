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
import { BLOCK_SCHEMA_ROUTE, blockSchemaRead, stagedBlockSchema } from "./block-schema";
import {
  type Checkout,
  checkoutFrom,
  fetchPublic,
  gitEnvironment,
  MainAtRefusal,
} from "./case-patch";
import { readCatchUpCard } from "./catch-up-capture";
import { scanForCredentials, scanWithLeakGuard } from "./credential-scans";
import { DAEMON_MODULE } from "./daemon-pane";
import { ENVOY_MODULE, isRefusal, KEPT_PARSERS } from "./dispatch-blocks";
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
import { dispatchReplayStandIn } from "./dispatch-replay";
import { type CapturedRead, DispatchReadLine, DocumentText } from "./owner-cases-contracts";
import { parseInstant } from "./production-dispatch";
import { type CaseParser, type Environment, keptParsers, rebuild, runStagedCase } from "./rebuild";
import { RebuildCase, StagedCase, servedCommit } from "./rebuild-case";
import { ReplayWrites } from "./replay-writes";
import type { WorldGate } from "./scored-runs-contracts";
import { fileRowLimit, rowLimit, rowWithLimit, SCRIPT_RUN } from "./test-limit";

// Every parserFor call in a row reuses this build, made outside the row's guard.
const parser = repositoryParser();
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

/** Narrow a forward fixture to a moment where the pull request is required. */
function withPull(input: RebuildCase) {
  const { world } = input;
  if (world.moment === "planning" || world.moment === "pod-wish")
    throw new Error("the fixture case's moment does not require world.pull");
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
/** A GitHub token of the shape gitleaks' rule github-pat matches, `ghp_` and 36 letters and
 * digits: hex of a hash, fixed, so that no draw decides whether a scan refuses it, and written out
 * by the test rather than in its source. The Shannon entropy of its characters is 3.77 bits, above
 * the rule's bound of 3 (gitleaks v8.30.1), so every scan refuses it. */
const plantedHash = createHash("sha256").update("a token the rebuild tests plant");
// fixture-secret-next-line: fixed above github-pat's entropy bound, since the rows "rebuild stages no case that holds a credential shape" and the other credential-scan rows of this file need the leak guard to refuse it, and a random draw can fall below that bound
const plantedToken = `ghp_${plantedHash.digest("hex").slice(0, 36)}`;
const escapedToken = plantedToken.replace(/^g/, "\\u0067");
const wordBoundedPlantedShape = /\bghp_[A-Za-z0-9]{36}\b/;
/** The repository's block schema file, which the fixture's stage reads as the case's commit's. */
const repositorySchema = new URL(
  "../../../envoy/internal/dispatch/pmdoc/schema/blocks.json",
  import.meta.url
);

/** The fixture's Dispatch: its read of the case's issue answered with `issueBody`, and each other
 * read with `otherBody`, every one captured. */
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
      // Only a catch-up case reads Dispatch's present: each row that stages another holds that.
      async present(): Promise<never> {
        throw new Error("the stage read Dispatch's present for a case that is no catch-up case");
      },
      async *transcript(sessionPath: string) {
        expect(sessionPath).toBe(kase.session.path);
        yield JSON.stringify({
          type: "message",
          id: kase.session.entry,
          // The task and the cut denote the same instant with different precision.
          timestamp: "2026-01-01T00:00:00.000Z",
          message: { role: "user", content: [{ type: "text", text: task }] },
        });
      },
      // A case whose issue Dispatch reads in the case's repository never reads GitHub: each row
      // that does not give its own holds that.
      async repositoryId(): Promise<never> {
        throw new Error("the stage read GitHub for a case whose issue names its repository");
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

/** The text of `read`, an answer a staged case holds, where it is UTF-8 text. */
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

test("a fleet pod case keeps the task's repository separate from the Legion schema", async () => {
  const { dir, deps, objects } = fixture("Run the changed file's tests.");
  const taskSource = path.join(dir, "linux-project");
  await mkdir(taskSource);
  patchFixtureGit(taskSource, "init", "--quiet", "--template=");
  await writeFile(path.join(taskSource, "example.txt"), "Linux task at the recorded checkout\n");
  patchFixtureGit(taskSource, "add", ".");
  patchFixtureGit(taskSource, "commit", "-qm", "Linux fixture");
  const commit = patchFixtureGit(taskSource, "rev-parse", "HEAD").trim();
  const repository = "example-org/linux-project";
  const served = "a".repeat(40);
  const observation = "The memory guard stopped the tests.";
  const input = RebuildCase.parse({
    ...kase,
    commit,
    issue: { ...kase.issue, repository },
    world: {
      moment: "pod-wish",
      task: "stored",
      role: "tester",
      taskId: "test-file",
      tree: kase.issue.key,
      phase: "testing",
      steps: ["tester"],
      github: [],
      served,
      taskFiles: ["example.txt"],
      observation: { kind: "memory-guard", entry: "memory", text: observation },
      judgeObservation: observation,
      instructions: {
        source: "https://example.invalid/deploy-record",
        text: "Use CI for the heavy tests.",
      },
    },
  });
  const gitReads: unknown[] = [];
  const options = { origin: taskSource, env: { ...gitEnvironment, GIT_ALLOW_PROTOCOL: "file" } };
  let bundle: string | undefined;
  await rebuild(
    input,
    dir,
    {},
    {
      ...deps,
      async fetchCommits(commits: readonly string[], directory: string, source?: string) {
        gitReads.push([source, commits]);
        if (source === repository) await fetchPublic(commits, directory, options);
        else await mkdir(directory);
      },
      dispatch: dispatchAnswering({ ...issue, resolved_repo: repository }, [before]),
      async *transcript(sessionPath) {
        yield* deps.transcript(sessionPath);
        yield JSON.stringify({
          type: "custom_message",
          id: "memory",
          timestamp: kase.at,
          customType: "envoy-message",
          content: observation,
        });
      },
      scanCredentials: async () => ({ result: "clean", rules: [] }),
      async runJobs(object) {
        bundle = stagedObject(objects, object);
      },
    }
  );
  expect(gitReads).toEqual([
    [repository, [commit]],
    ["cybermonklabs/legion", [served]],
  ]);
  if (bundle === undefined) throw new Error("no staged pod input");
  await runStagedCase(
    bundle,
    path.join(dir, "replay"),
    {},
    async (cwd) => {
      expect(await readFile(path.join(cwd, "example.txt"), "utf8")).toBe(
        "Linux task at the recorded checkout\n"
      );
      expect(patchFixtureGit(cwd, "remote", "-v")).not.toContain(repository);
    },
    {
      checkout: checkoutFrom(options),
      dispatchCheckout: async (id, directory) => {
        expect(id).toBe(served);
        await mkdir(directory);
      },
    }
  );
});

/** GitHub's id of the repository each name these rows read resolves to: `sjawhar/legion`, the
 * case's repository's name before its rename, resolves to `cybermonklabs/legion`, as GitHub
 * answered both; `example-org/other-repo` is another repository. The names GitHub read, in order,
 * go in `read`. */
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

// Catches: a case whose issue Dispatch reads, as of the case's time, under its repository's
// earlier name refused, though GitHub resolves that name to the case's repository by its id; or
// the bundle given another name than the one Dispatch served.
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

// Catches: a name taken from a list, or from GitHub's answer whatever repository it is, rather
// than by the case's repository's id, so a name of another repository is staged.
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

// Catches: a read of GitHub that failed taken for either answer, or a refusal that does not name
// the read.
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

// Catches: a bundle that holds no block schema, so its replay judges the run's writes by today's
// file and answers a run's read of Dispatch's schema route 404; one that holds the repository's file
// or another commit's rather than the case's commit's; a case's own read of that route (an
// override) replaced by the commit's file; or a case staged with a schema read that holds no block
// schema. Dispatch's answer: GET /api/v1/schema/blocks serves the schema it holds
// (api/route_api_v1_schema_blocks+get.go, pmdoc.SchemaJSON), the file its build embeds
// (pmdoc/schema.go blockSchemaJSON).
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

// Catches: a case whose world names the commit production Dispatch served at the case's time
// (world.served) staged with the block schema of its own commit, the one the owner works in, so
// the run's parser and its schema come from two commits; the served commit not fetched, so the
// stage reads a commit its repository does not hold, or fetched twice where it is the case's own;
// a case that names none staged from another commit than its own; or world.served taken at a
// moment other than planning.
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

  // The controls: a case that names its own commit, or none, stages its own commit's schema and
  // fetches that commit alone.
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

/** The shape of gitleaks' rule github-pat, which the leak checks' stand-ins refuse. */
const GITHUB_PAT = /ghp_[A-Za-z0-9]{36}/;

/** A stand-in `dir/<name>` of `legion leak-check <form> "rebuilt case"`: it keeps its input beside
 * it (`<name>.stdin`), then runs `judge`, JavaScript that reads `text` and exits as the form does.
 * Any other call exits 2. */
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

/** A stand-in of `legion leak-check text` that refuses (exit 3) an input `rule` matches. */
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
    "world.phase is not valid at the reviewing moment, only at notice"
  );
  const notice = RebuildCase.parse({
    ...kase,
    world: { ...kase.world, moment: "notice", phase },
  });
  expect(notice.world).toMatchObject({ moment: "notice", phase });
});

// A merge-stacked case (W8): its pull request is based on the branch of another issue's open
// pull request, which world.pull records.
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

// Catches: a merge-stacked case staged with no record of its base pull request, or with one that
// names the case's own issue or pull request, an invalid number, head or source, or the default
// branch. Its label daemon would then record no other issue's pull request on the base, and read
// the merger's merge into the base as the issue's own merge.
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
  // A case of another world may record a base pull request only whole.
  expect(() =>
    RebuildCase.parse({
      ...kase,
      world: { ...kase.world, pull: { ...kase.world.pull, baseIssue: "DEMO-20" } },
    })
  ).toThrow("the record lacks baseNumber");
});

// Catches: a staged merge-stacked bundle without its base record that reaches the launcher, as one
// staged by an older rebuild.ts would.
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
        { checkout }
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
/** The token the planning world's live texts carry, which a doc-edit's precondition names. */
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
const plansRoute = plansPath("DEMO");
const plansUntil = `${plansRoute}&until=${encodeURIComponent(planningKase.at)}`;
/** The query member that reads at the planning case's cut. */
const atTheCut = `as_of=${encodeURIComponent(planningKase.at)}`;
/** The planning world's Legion board, a route that keeps no history beside the plans route. */
const boardRoute = "/api/v1/projects/DEMO/legion/board";
/** A search an owner made at the case's time, whose statement Dispatch ends at its bound. */
const searchRoute = "/api/v1/search/results?q=stale+reads";

/** How the planning world's Dispatch refuses a read (planningDispatch): its status and code. */
type Refusal = { status: number; code: string };

/**
 * Production Dispatch over the planning world, and the secrets broker in front of it. A read on a
 * token traded with a cut, or with `as_of` in its query, reads the world at that cut and names it
 * in Dispatch-As-Of; any other read answers the present and names no cut. The plans route and the
 * board route refuse every cut, as Dispatch's do (they hold no history): a token cut 403
 * AS_OF_TOKEN_NOT_SERVED, an `as_of` 400 AS_OF_NOT_SERVED, or the board's cut `boardRefusal`
 * where it is given. The plans route keeps the issues closed before its `until`. The search
 * route answers 503 with `searchCode`, SEARCH_TIMEOUT unless it is given. In the `query` mode the
 * stage holds the bearer DISPATCH_TOKEN and asks for the query's cut; in the `broker` mode it
 * trades at the broker. A path of `absent` answers 404, and a path of `world` answers what it
 * holds there in place of the planning world's answer: JSON, a file's text, or a file's bytes.
 */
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
    /** The finished issues the plans route holds in the present: DEMO-6, closed after the
     * case's time, and DEMO-5, closed before it, unless it is given. */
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
      // Dispatch refuses a token cut 403, without reading as_of, and an as_of 400.
      if (cut !== null) {
        const { status, code } =
          board && boardRefusal !== undefined
            ? boardRefusal
            : tokenCut !== null
              ? { status: 403, code: DISPATCH_AS_OF_TOKEN_NOT_SERVED }
              : { status: 400, code: DISPATCH_AS_OF_NOT_SERVED };
        return Response.json({ error: "this route holds no history", code }, { status });
      }
      // The board's present, which no case's capture reads.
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

/** Each read of the planning case's capture, in the order the stage makes them: the issue and its
 * comments, then the fixed reads, round by round, as the answers name them: each issue's reads
 * (its documents list and its bare events among them) once it is named, and its events page and
 * its documents' texts once its read is captured, the ancestors' as the walk up reaches them. */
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

// Catches: a planning case refused for the pull request and anchors its owner's turn has none
// of, or taken with them, a case of another moment taken without them, a member only a planning
// world takes taken at another moment, a refusal of such a member that names neither the member
// nor the moment, or world.plans that leaves out the case's issue or names an issue twice.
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

/** The deployment's one role beyond Legion's own, as a case of B3 gives it in `world.roles`. */
const securityReviewer = {
  name: "security-reviewer",
  type: "review",
  prompt: "You review a change for security. You report pass, or fail with each place.",
} as const;

// Catches: a case of B3 whose world names its roles and not the fact that names them, so the
// judge's input would not say what the case changed; a role the deployment could not define (a
// name of Legion's own or outside the step grammar, a type of no step, one named twice, a field a
// role has not) taken; or roles taken at a moment whose owner plans nothing.
test("rebuild takes world.roles at planning alone, each a role beyond Legion's own of a step's type, and only beside world.fact", () => {
  const world = { ...planningKase.world, roles: [securityReviewer] };
  expect(RebuildCase.parse({ ...planningKase, world }).world).toMatchObject({
    roles: [securityReviewer],
    fact: planningKase.world.fact,
  });
  const { fact: _fact, ...factless } = world;
  expect(() => RebuildCase.parse({ ...planningKase, world: factless })).toThrow(
    "world.fact must name the one fact the case changed where world.roles gives the deployment's roles"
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

// A catch-up case: the planning case, its owner started on its catch-up, at a time after the
// daemon's record begins (2026-11-03). Its acts are the second plan version of DEMO-22, written
// five minutes after the case's time, and the first of DEMO-21, written 1 µs after it, the
// earliest, so the case's time is its moment.

/** The time of the catch-up case, its moment. */
const CATCH_UP_AT = "2026-12-01T00:00:00Z";
/** The acts of the planning case as a catch-up case, DEMO-22's named first. */
const CATCH_UP_ACTS = [
  { issue: "DEMO-22", document: "plan-md", version: 2 },
  { issue: "DEMO-21", document: "plan-md", version: 1 },
];
/** When Dispatch wrote the version of each act, by the route that reads it. */
const ACTS_WRITTEN: Readonly<Record<string, string>> = {
  "/api/v1/issues/DEMO-22/artifacts/plan-md/versions/2": "2026-12-01T00:05:00Z",
  "/api/v1/issues/DEMO-21/artifacts/plan-md/versions/1": "2026-12-01T00:00:00.000001Z",
};

/** The planning case as a catch-up case of the owner's issue `owner`, at `at`, whose session names
 * no task entry (RebuildCase refuses one where world.task is catch-up). */
function catchUpKase(owner = "DEMO-20", at = CATCH_UP_AT): RebuildCase {
  return RebuildCase.parse({
    ...planningKase,
    at,
    session: { path: planningKase.session.path },
    world: { ...planningKase.world, owner, task: "catch-up", acts: CATCH_UP_ACTS },
  });
}

// Catches: acts taken on a world whose task is not catch-up, a catch-up world taken without them,
// or acts that leave out a planned issue, name one twice or name an issue the case does not plan;
// each refused naming world.acts.
test("a catch-up world names one act for each planned issue, and no other world names acts", () => {
  const refused = (world: Record<string, unknown>) => {
    const parsed = RebuildCase.safeParse({
      ...planningKase,
      session:
        world.task === "catch-up" ? { path: planningKase.session.path } : planningKase.session,
      world: { ...planningKase.world, ...world },
    });
    return parsed.success ? [] : parsed.error.issues.map((issue) => issue.path.join("."));
  };
  const [ofDemo22, ofDemo21] = CATCH_UP_ACTS;
  const unplanned = { issue: "DEMO-23", document: "plan-md", version: 1 };
  expect({
    "catch-up": refused({ task: "catch-up", acts: CATCH_UP_ACTS }),
    stored: refused({ task: "stored", acts: CATCH_UP_ACTS }),
    "no task": refused({ acts: CATCH_UP_ACTS }),
    "no acts": refused({ task: "catch-up" }),
    "left out": refused({ task: "catch-up", acts: [ofDemo21] }),
    twice: refused({ task: "catch-up", acts: [ofDemo22, ofDemo21, ofDemo21] }),
    unplanned: refused({ task: "catch-up", acts: [...CATCH_UP_ACTS, unplanned] }),
  }).toEqual({
    "catch-up": [],
    stored: ["world.acts"],
    "no task": ["world.acts"],
    "no acts": ["world.acts"],
    "left out": ["world.acts"],
    twice: ["world.acts"],
    unplanned: ["world.acts"],
  });
});

// Catches: a catch-up case made to name a task entry its stage never reads, so its author makes
// one up, or a case of any other world.task taken with none, whose stage would then have no task
// to read; each refusal names session.entry. The controls: a catch-up case that names none, and a
// stored case and one with no world.task that each name one.
test("session.entry is required where world.task is not catch-up and refused where it is, naming the member", () => {
  /** Each member the planning case is refused for, with its refusal, where its world.task is TASK
   * (with its acts where TASK is catch-up) and its session SESSION; none where it parses. */
  const refusals = (task: string | undefined, session: Record<string, unknown>) => {
    const parsed = RebuildCase.safeParse({
      ...planningKase,
      session,
      world: {
        ...planningKase.world,
        ...(task === undefined ? {} : { task }),
        ...(task === "catch-up" ? { acts: CATCH_UP_ACTS } : {}),
      },
    });
    return parsed.success
      ? []
      : parsed.error.issues.map((issue) => ({ member: issue.path.join("."), why: issue.message }));
  };
  const named = { path: planningKase.session.path, entry: "task" };
  const unnamed = { path: planningKase.session.path };
  const refused = (said: string) => [
    { member: "session.entry", why: expect.stringContaining(said) },
  ];
  expect({
    "catch-up, no entry": refusals("catch-up", unnamed),
    "stored, an entry": refusals("stored", named),
    "no world.task, an entry": refusals(undefined, named),
    "catch-up, an entry": refusals("catch-up", named),
    "stored, no entry": refusals("stored", unnamed),
    "no world.task, no entry": refusals(undefined, unnamed),
  }).toEqual({
    "catch-up, no entry": [],
    "stored, an entry": [],
    "no world.task, an entry": [],
    "catch-up, an entry": refused('session.entry is refused where world.task is "catch-up"'),
    "stored, no entry": refused('session.entry is required where world.task is not "catch-up"'),
    "no world.task, no entry": refused(
      'session.entry is required where world.task is not "catch-up"'
    ),
  });
});

/** A change of a field of the daemon's state as Dispatch records it (legion_observations): its
 * issue, its field, its JSON value, null where the field left the daemon's state, and its time. */
type Observed = readonly [issue: string, field: string, value: unknown, observedAt: string];

/** When the owner's session holds its last catch-up before the case's moment. */
const LAST_CATCH_UP = "2026-11-30T23:00:00.000Z";

/**
 * The daemon's recorded history of DEMO around the planning case's moment, oldest first. DEMO-1
 * is the root of the tree of DEMO-20, the owner's issue, and of DEMO-21 and DEMO-23. Before the
 * moment, DEMO-30's tree moved to DEMO-2 and DEMO-31 left the daemon's state; after it, DEMO-32
 * joined DEMO-1's tree, and DEMO-21 and DEMO-23 moved on; DEMO-21 reached its phase at the moment
 * itself; the daemon recorded no tree of DEMO-22, a planned issue. DEMO-20's architect came up
 * before the owner's last catch-up and worked after it.
 */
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

/**
 * Production Dispatch's present as a catch-up case's capture reads it (RebuildDependencies
 * `present`), each route it is asked in `read`: each act's version, written at its time
 * (ACTS_WRITTEN), and each project's observations over the rows of `history` of its issues,
 * answered as the route answers them: the rows of [`from`, `to`), of `field` and, where it is
 * given, of `issue`, oldest first, in pages of two rows at most, so a reader takes pages up to
 * `total`. Any other read answers 404.
 */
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

/** The parent of each issue of the catch-up world, as Dispatch reads it. */
const CATCH_UP_PARENTS: Readonly<Record<string, string | null>> = {
  "DEMO-1": null,
  "DEMO-20": "DEMO-1",
  "DEMO-21": "DEMO-20",
  "DEMO-22": "DEMO-20",
  "DEMO-23": "DEMO-20",
};

/** The status of each issue of the catch-up world that Dispatch shows other than in_progress:
 * DEMO-22, a planned issue the daemon recorded no tree of, is a backlog child of DEMO-20. */
const CATCH_UP_STATUSES: Readonly<Record<string, string>> = { "DEMO-22": "backlog" };

/** A session's entry of the Envoy card `card`, delivered to it at `timestamp`. */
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

/** The Envoy card of a catch-up on `owner` at `generation`, as a session holds it (Toon text,
 * envoy-client's delivery.ts renderInbound), its catch-up's gates the lines `gates`, its reason
 * `reason`, the lines `stated` of its catch-up before its gates, and its sender `from`: `agent`, the
 * daemon's, whose role publish names no source session, or a session's id. */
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

/** The Envoy card of the daemon's resting-root notice on `ancestor`, as a session holds it: a
 * root's spec step came to rest on the approval of `ancestor`'s spec. Its sender is `from`, the
 * daemon's `agent` or a session's id. */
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

/** A root's catch-up gates whose spec step is gated and not registered yet. */
const UNREGISTERED_SPEC = ["gates[1]{step,gated,unregistered,open}:", "  spec,true,true,false"];

/** A root's catch-up gates whose spec step is registered on art-1 at version 2, approved, and
 * whose criteria step is registered on art-criteria at version 3, with version 1 approved. */
const SPEC_AND_CRITERIA = [
  "gates[2]{step,gated,artifact,version,approved,open}:",
  "  spec,true,art-1,2,2,true",
  "  criteria,true,art-criteria,3,1,false",
];

/** A root's catch-up gates whose spec step, registered on art-1 at version 3, rests on version 2
 * of its ancestor DEMO-0's spec, art-0: open on a person's approval of it, or pending on the
 * approval request ask-1 where `pending`. */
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

/** The session of DEMO-20's owner: its last catch-up before the moment, at generation 3 with no
 * gates, and no task entry. */
const OWNER_SESSION = [envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-20", 3))];

/** A session of DEMO-1's owner, whose last catch-up before the moment states `gates`. */
const rootSession = (gates: readonly string[]) => [
  envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-1", 3, gates)),
];

/** A document's approval as Dispatch's documents list gives it (model.ArtifactApproval): its
 * state, its latest version and the version its latest review is of, which it leaves out where no
 * review stands. */
const approval = (state: string, latest: number, version?: number) => ({
  state,
  latest_version: latest,
  ...(version === undefined ? {} : { version }),
});

/** A document of the catch-up world: the issue whose documents list holds it, its name, whether
 * it is that issue's spec, and its approval at each cut a staging gives no other for. */
type CatchUpDocument = {
  key: string;
  name: string;
  primary: boolean;
  approval: ReturnType<typeof approval>;
};

/** The documents of the catch-up world by id: DEMO-1's spec and criteria, and DEMO-0's spec, as
 * the gates of SPEC_AND_CRITERIA and basisGates state them. */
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

/** An event of an issue's log, as Dispatch's event log gives it (model.Event). */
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

/** The event of the log of the issue `key` at `seq`, of `type` with `payload`, written at `at`. */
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

/** The child.removed event of `parent`'s log at `seq`: `child` moved away from under it. */
const childRemoved = (parent: string, child: string, seq = 1) =>
  loggedEvent(parent, seq, "child.removed", { child_key: child });

/** How stageCatchUp stages a catch-up case: the daemon's recorded history; each answer of
 * Dispatch's present as `presentOver` gives it from the one presentDispatch gives, its route's URL
 * beside it, where it throws the read failing; the case's session; by the cut, each document's
 * approval by its id where it is not the one CATCH_UP_DOCUMENTS gives it, null for none, the
 * documents absent from their lists, and the routes Dispatch answers 404 (`notFound`); each issue's
 * parent where it is not the one CATCH_UP_PARENTS gives it, and its status where it is not the one
 * CATCH_UP_STATUSES gives it; each issue read as `issueOver` gives it from the one the stand-in
 * gives; each issue's event log by its key (`events`), none for an issue it does not name, each
 * page of it from its first event where `afterIgnored`, as a server that ignored `after` would
 * answer it; and main at the case's time, or the error its read throws. */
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

/**
 * `input`, a catch-up case, staged over the catch-up world: Dispatch's present over `history`
 * (presentDispatch); Dispatch at a cut, which answers each issue's read with its title and status
 * (`statuses`, else CATCH_UP_STATUSES, else in_progress), under its parent (`parents`, else
 * CATCH_UP_PARENTS), and with its children as model.IssueChild gives them, each with the count of
 * its subtree's issues and of those done; each issue's documents list with its documents of
 * CATCH_UP_DOCUMENTS but those `absent` names for the cut, each at the approval `approvals` gives
 * it for the cut and else at its own; each page of an issue's event log of `events`, as the route
 * pages it by `after` and `limit`, or from its first event where `afterIgnored`; and every other
 * read with an empty list; and the case's session, its lines `session`. It answers what the stage
 * threw and staged, its record, each read of the present, each capture with its cut, and the
 * commits it fetched. A stage that asks Dispatch at a cut a hundred times fails there, so a walk
 * that never ends fails its row rather than hang it.
 */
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

/** The catch-up world's issue `key` as a record lists it, under `parent`, at `phase`. */
const listed = (key: string, parent: string | null, phase: string) => ({
  key,
  title: `Title of ${key}`,
  parent,
  tree: "DEMO-1",
  status: "in_progress",
  phase,
});

// Catches: a staged bundle whose task or catch-up record does not go with its world.task taken: a
// stored case with no stored task; a catch-up case with no record, or with the real session's
// stored text beside its record, which a run could hand its owner; a record under another
// world.task; a record that does not hold the owner's issue; or world.task catch-up at a moment
// other than planning. Each refusal names its member.
test("a staged bundle holds the stored task where world.task is stored, and its catch-up record and no stored task where it is catch-up", () => {
  const record = {
    issues: [
      {
        key: "DEMO-20",
        title: "The owner's issue",
        parent: "DEMO-1",
        tree: "DEMO-1",
        status: "in_progress",
        phase: "planning",
      },
      {
        key: "DEMO-21",
        title: "The owner's child",
        parent: "DEMO-20",
        tree: "DEMO-1",
        status: "in_progress",
        phase: "implementing",
      },
    ],
    gates: [],
    generation: 2,
  };
  /** planningKase's staged bundle, its world.task TASK where given, and with it its acts where TASK
   * is catch-up, with OVER over it. */
  const bundle = (task: string | undefined, over: Record<string, unknown>) => ({
    version: 1,
    id: planningKase.id,
    issue: planningKase.issue,
    commit: planningKase.commit,
    at: planningKase.at,
    dispatch: [],
    world: {
      ...planningKase.world,
      ...(task === undefined ? {} : { task }),
      ...(task === "catch-up" ? { acts: CATCH_UP_ACTS } : {}),
    },
    ...over,
  });
  /** Each member a staged bundle VALUE is refused for, with its refusal; none where it parses. */
  const refusals = (value: unknown) => {
    const parsed = StagedCase.safeParse(value);
    return parsed.success
      ? []
      : parsed.error.issues.map((issue) => ({ member: issue.path.join("."), why: issue.message }));
  };
  const refused = (member: string, named = member) => [
    { member, why: expect.stringContaining(named) },
  ];
  // The controls: a catch-up bundle with its record and no stored task, and a stored one with its
  // stored task.
  expect(refusals(bundle("catch-up", { catchUp: record }))).toEqual([]);
  expect(refusals(bundle("stored", { task: "The stored task." }))).toEqual([]);
  expect({
    "stored, no task": refusals(bundle("stored", {})),
    "catch-up, no record": refusals(bundle("catch-up", {})),
    "catch-up, a stored task": refusals(
      bundle("catch-up", { catchUp: record, task: "The real session's task." })
    ),
    "stored, a record": refusals(bundle("stored", { task: "The stored task.", catchUp: record })),
    "no world.task, a record": refusals(bundle(undefined, { catchUp: record })),
    "a record without the owner's issue": refusals(
      bundle("catch-up", { catchUp: { ...record, issues: record.issues.slice(1) } })
    ),
    "catch-up at another moment": refusals({
      ...bundle(undefined, { task: "The stored task." }),
      world: { ...kase.world, task: "catch-up" },
    }),
  }).toEqual({
    "stored, no task": refused("task"),
    "catch-up, no record": refused("catchUp"),
    "catch-up, a stored task": refused("task"),
    "stored, a record": refused("catchUp"),
    "no world.task, a record": refused("catchUp"),
    "a record without the owner's issue": refused("catchUp.issues", "DEMO-20"),
    "catch-up at another moment": refused("world.task"),
  });
});

/** A spec step of a root's catch-up, gated and not registered yet. */
const UNREGISTERED_SPEC_GATE = { step: "spec", gated: true, unregistered: true, open: false };

// Catches: a staged catch-up bundle that holds what the stage never writes (catch-up-capture.ts
// catchUpRecord, rebuild.ts) taken: an issue at no phase, or at a phase the stage refuses, the head
// daemon's virtual `integrating` or `step`, whose step role the world does not seed; an issue the
// owner does not own (a child owner's root or sibling, an issue of another tree) or one named twice;
// gates on a child owner's record, a registered gate with no document or version, or a pending one
// whose basis names no approval request; or a patch beside world.task catch-up, in the bundle or at
// the stage's input. Each refusal names its member. The controls: a child owner's record of its own
// subtree, and a root owner's of its whole tree, a member under another parent included, with its
// gates.
test("a staged catch-up bundle holds only a record the stage writes, and no patch", () => {
  const child = {
    issues: [listed("DEMO-20", "DEMO-1", "planning"), listed("DEMO-21", "DEMO-20", "admitted")],
    gates: [],
    generation: 3,
  };
  const root = {
    issues: [
      listed("DEMO-1", null, "planning"),
      listed("DEMO-20", "DEMO-1", "planning"),
      listed("DEMO-40", "DEMO-2", "planning"),
    ],
    gates: [UNREGISTERED_SPEC_GATE],
    generation: 3,
  };
  /** planningKase's staged catch-up bundle of the owner OWNER, its record RECORD, with OVER over it. */
  const bundle = (owner: string, record: unknown, over: Record<string, unknown> = {}) => ({
    version: 1,
    id: planningKase.id,
    issue: planningKase.issue,
    commit: planningKase.commit,
    at: planningKase.at,
    catchUp: record,
    dispatch: [],
    world: { ...planningKase.world, owner, task: "catch-up", acts: CATCH_UP_ACTS },
    ...over,
  });
  /** Each member VALUE is refused for by SCHEMA, with its refusal; none where it parses. */
  const refusals = (schema: typeof StagedCase | typeof RebuildCase, value: unknown) => {
    const parsed = schema.safeParse(value);
    return parsed.success
      ? []
      : parsed.error.issues.map((issue) => ({ member: issue.path.join("."), why: issue.message }));
  };
  const staged = (owner: string, record: unknown, over?: Record<string, unknown>) =>
    refusals(StagedCase, bundle(owner, record, over));
  const refused = (member: string, named: string) => [
    { member, why: expect.stringContaining(named) },
  ];
  const atPhase = (phase: string | null) => ({
    ...child,
    issues: [child.issues[0], { ...child.issues[1], phase }],
  });
  const patch = "diff --git a/README.md b/README.md\n";
  expect({ child: staged("DEMO-20", child), root: staged("DEMO-1", root) }).toEqual({
    child: [],
    root: [],
  });
  expect({
    "an issue at no phase": staged("DEMO-20", atPhase(null)),
    "an issue in integrating": staged("DEMO-20", atPhase("integrating")),
    "an issue at step": staged("DEMO-20", atPhase("step")),
    "a child owner's root": staged("DEMO-20", {
      ...child,
      issues: [listed("DEMO-1", null, "planning"), ...child.issues],
    }),
    "a child owner's sibling": staged("DEMO-20", {
      ...child,
      issues: [...child.issues, listed("DEMO-40", "DEMO-1", "planning")],
    }),
    "an issue of another tree": staged("DEMO-1", {
      ...root,
      issues: [...root.issues, { ...listed("DEMO-50", "DEMO-1", "planning"), tree: "DEMO-2" }],
    }),
    "an issue named twice": staged("DEMO-20", {
      ...child,
      issues: [...child.issues, child.issues[1]],
    }),
    "gates on a child owner's record": staged("DEMO-20", {
      ...child,
      gates: [UNREGISTERED_SPEC_GATE],
    }),
    "a registered gate with no document or version": staged("DEMO-1", {
      ...root,
      gates: [{ step: "spec", gated: true, open: false }],
    }),
    "a pending gate whose basis names no approval request": staged("DEMO-1", {
      ...root,
      gates: [
        {
          step: "spec",
          gated: true,
          artifact: "art-1",
          version: 3,
          open: false,
          pending: true,
          basis: { issue: "DEMO-0", artifact: "art-0", version: 2 },
        },
      ],
    }),
    "a patch beside catch-up in the bundle": staged("DEMO-20", child, { patch }),
    "a patch beside catch-up at the stage's input": refusals(RebuildCase, {
      ...planningKase,
      patch,
      session: { path: planningKase.session.path },
      world: { ...planningKase.world, task: "catch-up", acts: CATCH_UP_ACTS },
    }),
  }).toEqual({
    "an issue at no phase": refused("catchUp.issues.1.phase", "phase"),
    "an issue in integrating": refused("catchUp.issues.1.phase", "phase"),
    "an issue at step": refused("catchUp.issues.1.phase", "phase"),
    "a child owner's root": refused("catchUp.issues.0", "DEMO-1"),
    "a child owner's sibling": refused("catchUp.issues.2", "DEMO-40"),
    "an issue of another tree": refused("catchUp.issues.3", "DEMO-50"),
    "an issue named twice": refused("catchUp.issues", "DEMO-21"),
    "gates on a child owner's record": refused("catchUp.gates", "DEMO-20"),
    "a registered gate with no document or version": refused(
      "catchUp.gates.0",
      "spec gate is registered and names no document or no version"
    ),
    "a pending gate whose basis names no approval request": refused(
      "catchUp.gates.0",
      "spec gate is pending but names no basis approval request"
    ),
    "a patch beside catch-up in the bundle": refused("patch", "catch-up"),
    "a patch beside catch-up at the stage's input": refused("patch", "catch-up"),
  });
});

// Catches: a catch-up case staged at a time other than its moment, the microsecond before the
// earliest act it scores (DEMO-21's, though the world names DEMO-22's first): a time 1 µs before
// that, or the act's own time, taken; a refusal that names one instant alone, or not the act; or
// a read of Dispatch at a cut, a fetch or a read of the daemon's record before the refusal.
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

// Control: remove the `if (main !== input.commit)` block in rebuild.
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

// The read of main fails once as GitHub's record leaves main's tip at the moment unknown
// (MainAtRefusal), and once as a read that fails otherwise. Controls: rebuild rethrows an error of
// mainAt with no row; and rebuild records every error of mainAt as refused.
test("a catch-up case whose main at its moment cannot be read is not staged, and its commit row names the reason", async () => {
  const input = catchUpKase();
  const reason = `GitHub's activity of main reaches back only to its push at 2026-12-01T00:00:01Z, after the moment ${input.at}`;
  for (const [error, result] of [
    [new MainAtRefusal(reason), "refused"],
    [new Error(reason), "unavailable"],
  ] as const) {
    const refused = await stageCatchUp(input, { main: error });
    expect(refused.staged).toBeUndefined();
    expect(String(refused.result)).toContain(
      `case ${input.id} commit ${input.commit} cannot be checked against main at its moment ${input.at}: ${reason}`
    );
    expect(refused.record).toEqual([
      { case: input.id, event: "commit", result, at: input.at, commit: input.commit, reason },
    ]);
  }
});

// Catches: the stage building the case's Dispatch parser before it reads main at the moment, so a
// case GitHub's record refuses pays a Go build of the served commit, and the read that refused it
// is made after it; and a case whose commit is main at the moment left without that build.
// Control: the same case with main at its moment read, which builds the parser.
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

/** The route of DEMO's observations of `field` from `offset`, as the stage of a catch-up case at
 * CATCH_UP_AT reads them for its tree. */
const observationsRoute = (field: string, offset: number) =>
  `/api/v2/projects/DEMO/legion/observations?from=2026-11-03T00%3A00%3A00Z&to=2026-12-01T00%3A00%3A00.000001Z&field=${field}&limit=1000&offset=${offset}`;

/** Each read of Dispatch's present that fails a catch-up case's stage: how Dispatch answers it in
 * place of presentDispatch's answer (CatchUpStaging `presentOver`), the read's route, and the
 * reason its row names. */
const PRESENT_FAILURES: [string, CatchUpStaging["presentOver"], string, string][] = [
  [
    "an act's version that answers 404",
    (url, answer) =>
      url.pathname === "/api/v1/issues/DEMO-22/artifacts/plan-md/versions/2"
        ? { status: 404, body: JSON.stringify({ error: "not found", code: "NOT_FOUND" }) }
        : answer,
    "/api/v1/issues/DEMO-22/artifacts/plan-md/versions/2",
    "answered 404",
  ],
  [
    "a read of the observations that fails",
    (url, answer) => {
      if (url.searchParams.get("field") === "tree") throw new Error("connection refused");
      return answer;
    },
    observationsRoute("tree", 0),
    "failed: connection refused",
  ],
  // The tree's first page holds no row of DEMO-20, so a short answer would refuse the case as one
  // whose owner has no recorded tree.
  [
    "a page of the observations that holds no row before its total",
    (url, answer) =>
      url.searchParams.get("field") === "tree" && url.searchParams.get("offset") !== "0"
        ? { status: 200, body: JSON.stringify({ ...JSON.parse(answer.body), items: [] }) }
        : answer,
    observationsRoute("tree", 2),
    "answered no rows at offset 2, short of its total of 10",
  ],
  [
    "an act's version whose created_at is no RFC 3339 time",
    (url, answer) =>
      url.pathname === "/api/v1/issues/DEMO-22/artifacts/plan-md/versions/2"
        ? {
            status: 200,
            body: JSON.stringify({
              number: 2,
              created_at: "the first of December",
              markdown: "# Plan\n",
            }),
          }
        : answer,
    "/api/v1/issues/DEMO-22/artifacts/plan-md/versions/2",
    "answered no created_at that is an RFC 3339 time, so the act's time is unknown",
  ],
  // Control: presentBody throws an Error that is no PresentReadFailure for a body its schema does
  // not read.
  [
    "a page of the observations whose body is no page",
    (url, answer) =>
      url.searchParams.get("field") === "tree"
        ? { status: 200, body: JSON.stringify({ rows: [] }) }
        : answer,
    observationsRoute("tree", 0),
    "answered no page of observations",
  ],
];

// Catches: a catch-up case whose read of Dispatch's present failed stopped with no row of its
// record, or with one that names no read; the pages of the daemon's observations read up to an
// empty page before their total, a short answer taken as the whole record; or an answer of 200
// whose body the read does not take, an act's time that is no RFC 3339 time among them, stopped
// with no row.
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
  }
);

// Catches: a catch-up record of other issues than those whose newest tree at the moment is the
// owner's root, or at another phase than each one's newest then: an issue whose tree moved away
// or that left the daemon's state before the moment listed, a change after the moment (a tree
// joined, a phase moved on) seen, a row at the moment itself missed, a planned issue the daemon
// recorded no tree of listed, a page of the record left unread, a title, status or parent not
// the member's read at the cut, or a member's read the bundle lacks.
test("a catch-up record lists the owner and its descendants at their newest recorded phases, and the bundle serves each one's read", async () => {
  const { result, staged } = await stageCatchUp(catchUpKase());
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.issues).toEqual([
    listed("DEMO-20", "DEMO-1", "planning"),
    listed("DEMO-21", "DEMO-20", "admitted"),
    listed("DEMO-23", "DEMO-20", "planning"),
  ]);
  expect(staged?.dispatch.map((read) => read.path)).toContain("/api/v1/issues/DEMO-23");
});

// Catches: a catch-up case's generation or gate read from another catch-up than the owner's
// newest at or before the moment: an older one, one after the moment, or one on another issue;
// or a registered spec step approved at its latest version staged otherwise than as that version
// of its document, approved.
test("a catch-up record's generation and gate are those of the owner's newest catch-up before the moment", async () => {
  const { result, staged } = await stageCatchUp(catchUpKase("DEMO-1"), {
    session: [
      envoyCard("card-2", "2026-11-30T22:00:00.000Z", catchUpCard("DEMO-1", 2, UNREGISTERED_SPEC)),
      ...rootSession([
        "gates[1]{step,gated,artifact,version,approved,open}:",
        "  spec,true,art-1,2,2,true",
      ]),
      envoyCard("card-other", "2026-11-30T23:30:00.000Z", catchUpCard("DEMO-20", 7)),
      envoyCard("card-4", "2026-12-01T00:02:00.000Z", catchUpCard("DEMO-1", 4, UNREGISTERED_SPEC)),
    ],
  });
  expect(result).toBeUndefined();
  expect({ generation: staged?.catchUp?.generation, gates: staged?.catchUp?.gates }).toEqual({
    generation: 3,
    gates: [{ step: "spec", gated: true, version: 2, approved: 2, open: true, artifact: "art-1" }],
  });
});

// Under a deployment that gates no criteria step, the daemon approves the step's row at its
// registration (workflow/gate.go), whatever Dispatch shows of the document, so the card's approval
// of an ungated step is no person's approval to compare with Dispatch.
// Control: cardDiffers compares the approval of an ungated entry too.
test("a catch-up case whose card approves an ungated step at its registration is staged", async () => {
  const { result, staged } = await stageCatchUp(catchUpKase("DEMO-1"), {
    session: rootSession([
      "gates[2]{step,gated,artifact,version,approved,open}:",
      "  spec,true,art-1,2,2,true",
      "  criteria,false,art-criteria,3,3,true",
    ]),
  });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.gates).toContainEqual({
    step: "criteria",
    gated: false,
    artifact: "art-criteria",
    version: 3,
    approved: 3,
    open: true,
  });
});

// Control: remove `if (!owned.has(issue.key)) continue` in catchUpRecord.
test("a child owner's phase requirement excludes its root and siblings, including an observed empty phase", async () => {
  const history: Observed[] = [
    ...HISTORY.filter(([key, field]) => key !== "DEMO-1" || field !== "phase"),
    ["DEMO-40", "tree", "DEMO-1", "2026-11-30T23:30:00Z"],
    ["DEMO-40", "phase", "", "2026-11-30T23:30:00Z"],
  ];
  const { result, staged } = await stageCatchUp(catchUpKase(), {
    history,
    parents: { "DEMO-40": "DEMO-1" },
  });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.issues.map(({ key }) => key)).toEqual(["DEMO-20", "DEMO-21", "DEMO-23"]);
});

/** DEMO-40 at `phase` in the tree of DEMO-1 at the moment, which the parents of a staging put
 * under DEMO-2 in Dispatch: admission keeps an issue a person moved under another parent in its
 * tree. */
const reparented = (phase: string): Observed[] => [
  ["DEMO-40", "tree", "DEMO-1", "2026-11-30T23:30:00Z"],
  ["DEMO-40", "phase", phase, "2026-11-30T23:30:00Z"],
];

/** A session of DEMO-1's owner whose last catch-up states the spec step gated and unregistered. */
const ROOT_SESSION = rootSession(UNREGISTERED_SPEC);

// Catches: a root owner's record that lists only the members whose Dispatch parent chain reaches
// the root, where the head daemon lists every member of the root's tree. Control: catchUpRecord
// walks the Dispatch parent chain from a root owner as it does from a child's.
test("a root owner's catch-up record lists every member of its recorded tree, whatever each one's Dispatch parent", async () => {
  const { result, staged } = await stageCatchUp(catchUpKase("DEMO-1"), {
    history: [...HISTORY, ...reparented("planning")],
    session: ROOT_SESSION,
    parents: { "DEMO-40": "DEMO-2" },
  });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.issues).toEqual([
    listed("DEMO-1", null, "planning"),
    listed("DEMO-20", "DEMO-1", "planning"),
    listed("DEMO-21", "DEMO-20", "admitted"),
    listed("DEMO-23", "DEMO-20", "planning"),
    listed("DEMO-40", "DEMO-2", "planning"),
  ]);
});

// Catches: a root's Dispatch parent left out of its record, where the head daemon lists the parent
// it recorded of the root, as a root nested under an issue of another tree has one. Control:
// memberIssue gives the root no parent.
test("a root owner's catch-up record keeps the root's Dispatch parent at the moment", async () => {
  const { result, staged } = await stageCatchUp(catchUpKase("DEMO-1"), {
    session: ROOT_SESSION,
    parents: { "DEMO-1": "DEMO-0" },
  });
  expect(result).toBeUndefined();
  expect(staged?.catchUp?.issues[0]).toEqual(listed("DEMO-1", "DEMO-0", "planning"));
});

/** DEMO-0's spec, art-0, at both cuts while the request ask-1 asks a person to approve its
 * version 2 and no review of it stands, as the pending basis of basisGates waits on it. */
const BASIS_AWAITING = {
  [LAST_CATCH_UP]: { "art-0": approval("awaiting", 2) },
  [CATCH_UP_AT]: { "art-0": approval("awaiting", 2) },
};

// Control: replace recordedGates' return statement with `return []`. Each row then loses the
// gate record whose document, approved version or basis the run must reconstruct. Every row holds
// all four members, its approvals undefined where it stages none: bun's test.each reads a callback
// with a parameter beyond a row's members as one that waits for a done callback.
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
  }
);

/** Two catch-ups as the sessions of real owners hold them: a child's owner's, which states no
 * gate, and a root's owner's, whose spec step is gated and not registered yet. */
const REAL_CATCH_UPS = [
  `envoy:
  from: agent
  at: "2026-11-25T22:41:14Z"
  id: d3fb4989898ac37dc644dce3e5881daf
  summary: catch-up on INFRA-5573
  message:
    kind: catch-up
    role: architect
    reason: "the issues under INFRA-5573, which you own, at generation 2 as the daemon records them now; start or resume your issue as your role says"
    catch_up:
      generation: 2
      launch: 1
      gates: []
      issues[1]{key,parent,title,phase,status}:
        INFRA-5573,INFRA-979,"The Delivery page reads session titles and open P0 issues by their own keys, and two issues of one key never share a comment-list ETag",planning,in_progress`,
  `envoy:
  from: agent
  at: "2026-11-25T21:28:32Z"
  id: 64f1207d4ddf5a7e4c229da713ebca33
  summary: catch-up on INFRA-5768
  message:
    kind: catch-up
    role: architect
    reason: the tree of INFRA-5768 at generation 1 as the daemon records it now; start or resume it as your role says
    catch_up:
      generation: 1
      launch: 1
      gates[1]{step,gated,unregistered,open}:
        spec,true,true,false
      issues[1]{key,title,phase,status}:
        INFRA-5768,"An open issue or another tree is no reason to wait: ...",admitted,in_progress`,
];

// Catches: a reader of a catch-up's card that misses its summary, its generation or its gates in
// either form real catch-ups hold them, an empty list or a table, or that reads a quoted string
// holding commas or colons in another member as a member of the card.
test("the catch-up reader reads the summary, generation and gates of two real catch-ups", () => {
  expect(REAL_CATCH_UPS.map((card) => readCatchUpCard(card))).toEqual([
    { summary: "catch-up on INFRA-5573", generation: 2, gates: [] },
    {
      summary: "catch-up on INFRA-5768",
      generation: 1,
      gates: [{ step: "spec", gated: true, unregistered: true, open: false }],
    },
  ]);
});

/** The session's entry of a call of the tool `name` with `args` that the owner made after its
 * last catch-up, before the moment. */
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

/** The `legion` tool's arguments of the owner's own `register_gate` call. */
const REGISTER_GATE_ARGS = {
  op: "register_gate",
  issue: "DEMO-1",
  artifactId: "art-1",
  version: 1,
};

/** The session's entry of the owner's own `register_gate` call after its last catch-up. */
const REGISTER_GATE_CALL = ownerCall("legion", REGISTER_GATE_ARGS);

/** The session's entry of the owner's eval cell `code` in `language` after its last catch-up. */
const evalCell = (language: "js" | "py", code: string) => ownerCall("eval", { language, code });

/** `args` as the keyword arguments of a Python call. */
const pythonKeywords = (args: Readonly<Record<string, unknown>>) =>
  Object.entries(args)
    .map(([key, value]) => `${key}=${JSON.stringify(value)}`)
    .join(", ");

/** The refusal of the owner's own register_gate call after its last catch-up, made in `form`. */
const registerGateRefusal = (form: string) =>
  `the owner's own register_gate call between its last catch-up and the moment: the session called it at 2026-11-30T23:30:00.000Z ${form}, after the catch-up of 2026-11-30T23:00:00.000Z and by the moment 2026-12-01T00:00:00Z`;

/** A change of DEMO-20's architect claim into the launch state `state` after its last catch-up. */
const relaunch = (state: string): Observed => [
  "DEMO-20",
  "claim.architect",
  state,
  "2026-11-30T23:30:00Z",
];

/** DEMO-20's architect claim ready again after it settled (`working`, HISTORY) after its last
 * catch-up: a new launch whose earlier states Dispatch did not record. */
const READY_AGAIN: Observed = ["DEMO-20", "claim.architect", "ready", "2026-11-30T23:40:00Z"];

/** The reason of DEMO-1's catch-up while DEMO-50, a root of another tree, rests on the approval of
 * DEMO-20's spec, as the head daemon writes it (workflow's restingClause). */
const RESTING_REASON =
  "the tree of DEMO-1 at generation 3 as the daemon records it now; start or resume it as your role says; resting on the approval of DEMO-20 and still in the workflow: DEMO-50 (its spec step, in planning) (the daemon refuses the sign-off and the close of DEMO-20, and holds its retro where its task has no acceptance step, while any of them is; each root's own architect, or a person, moves it)";

/** A session of DEMO-1's owner whose last catch-up states `options` (catchUpCard) beside the
 * spec step gated and unregistered. */
const rootSessionStating = (options: Parameters<typeof catchUpCard>[3]) => [
  envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-1", 3, UNREGISTERED_SPEC, options)),
];

/** Each case whose catch-up cannot be written as of its moment: what it lacks, its owner's
 * issue, how it is staged, and the reason its record names. */
const CATCH_UP_REFUSALS: [string, string, CatchUpStaging, string][] = [
  // Control: remove the stored-phase refusal in catchUpRecord.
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
  // Control: catchUpRecord walks the Dispatch parent chain from a root owner as it does from a
  // child's.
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
  // Control: catchUpRecord refuses no owned issue at step.
  [
    "an owned descendant at step",
    "DEMO-20",
    { history: [...HISTORY, ["DEMO-21", "phase", "step", "2026-12-01T00:00:00Z"]] },
    `case planning-case: issue DEMO-21 has observed phase "step": the head daemon's catch-up states the role of its running step (stepRole), which the world does not seed`,
  ],
  // Control: catchUpRecord refuses no owned issue in accepting.
  [
    "an owned descendant in accepting",
    "DEMO-20",
    { history: [...HISTORY, ["DEMO-21", "phase", "accepting", "2026-12-01T00:00:00Z"]] },
    `case planning-case: issue DEMO-21 has observed phase "accepting": whether the head daemon's catch-up asks the owner to accept it rests on the tree's architect claims (awaitingAcceptance), which the world does not seed`,
  ],
  // Control: catchUpRecord refuses no owned issue in awaiting_person.
  [
    "a root in awaiting_person",
    "DEMO-1",
    {
      history: [...HISTORY, ["DEMO-1", "phase", "awaiting_person", "2026-11-30T23:30:00Z"]],
      session: ROOT_SESSION,
    },
    `case planning-case: issue DEMO-1 has observed phase "awaiting_person": the head daemon's store holds an issue in that phase only with the wait it holds (issues_awaiting_shape), which the world does not seed`,
  ],
  // Control: catchUpRecord refuses no owned issue in awaiting_children.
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
  // Control: recordedTree takes the owner's root as recorded whatever tree the daemon recorded of
  // the root itself.
  [
    "no tree of the root as the root itself",
    "DEMO-20",
    { history: HISTORY.filter(([issue, field]) => issue !== "DEMO-1" || field !== "tree") },
    "the daemon recorded no tree of DEMO-1, the root of DEMO-20's tree, as itself at the moment 2026-12-01T00:00:00Z, so the record would hold no root",
  ],
  // Control: catchUpRecord takes an owned issue with no recorded phase to its phase check.
  [
    "an owned descendant with no recorded phase",
    "DEMO-20",
    { history: HISTORY.filter(([issue, field]) => issue !== "DEMO-21" || field !== "phase") },
    "case planning-case: the daemon recorded no phase of DEMO-21 at the moment 2026-12-01T00:00:00Z",
  ],
  // Control: memberIssue takes the issue of a read that holds none.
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
  // Control: LAUNCH_STATES lacks the row's state.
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
  // Control: registerGateForm reads no call of the legion tool by the tool's own name.
  [
    "the owner's register_gate call after its last catch-up",
    "DEMO-20",
    { session: [...OWNER_SESSION, REGISTER_GATE_CALL] },
    registerGateRefusal("through the legion tool"),
  ],
  // Control: registerGateForm reads no call of the write tool.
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
  // Control: registerGateForm reads no eval call.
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
  // The first cell builds the arguments and calls nothing; the second calls the tool with them.
  // Control: the eval reading counts a call whose op it cannot read as no register_gate call.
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
  // Control: javascriptReaches reads no member an element access names by a literal key.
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
  // Control: javascriptReaches takes another path than xd://legion for the legion tool's device.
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
  // Control: the Python reader reads no attribute's name.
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
  // The source of each of the next four cells names another op. Three of them write
  // register_gate; the spread's call writes nothing, since the tool bridge cannot clone a toJSON.
  // Control: contentOp reads the argument of a call of any method named stringify.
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
  // Control: content_op reads the dictionary argument of a call named dumps.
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
  // Control: fields drops the fields before a spread and reads the ones after it.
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
  // Control: contentOp reads the argument of a call of JSON.stringify.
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
  // Control: reachesTool reads no member of tool that no literal names.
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
  // An earlier cell, before the catch-up, bound the variable. Control: reachesTool reads no
  // legion variable.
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
  // Control: javascriptReaches reads tool.legion only where the cell calls it.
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
  // Control: javascriptReaches reads the string xd://legion only as a write's path.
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
  // The tool bridge cannot clone the toJSON, so the call makes none. Control: fields reads the
  // other fields of an object beside a toJSON or __proto__ key.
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
  // Control: fields reads the other fields of an object beside a __proto__ key.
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
  // The computed key, written after the literal one, replaces it. Control: fields passes over a
  // computed key and reads the other fields.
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
  // Control: named in the Python reader reads no getattr call.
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
  // Control: reaches_tool reads no getattr call whose name no literal gives.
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
  // Control: the Python reader reads the string xd://legion only as a write's path.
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
  // The unpacking, written after the literal key, replaces it. Control: fields in the Python
  // reader passes over an unpacking and reads the other keys.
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
  // Control: the Python reader reads a cell that does not parse as one that reaches nothing.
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
  // Control: the documents compared leave out the root's spec.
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
  // Control: documentsAt reads no document's latest version.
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
  // Control: documentsAt reads each document's approval state as stale.
  [
    "a change of the criteria document's approval state after the root's last catch-up",
    "DEMO-1",
    {
      session: rootSession(SPEC_AND_CRITERIA),
      approvals: { [CATCH_UP_AT]: { "art-criteria": approval("awaiting", 3, 1) } },
    },
    "a change of the criteria step's document art-criteria between the owner's last catch-up and the moment: stale, latest review of version 1, latest version 3 at 2026-11-30T23:00:00.000Z; awaiting, latest review of version 1, latest version 3 at 2026-12-01T00:00:00Z",
  ],
  // The card states the approval the moment shows, so the comparison of the two cuts alone refuses
  // the case. Control: the two cuts compared by their state and latest version alone.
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
  // Control: the documents compared take the document of each unregistered entry, not of each
  // registered one.
  [
    "a new latest version of the criteria document after the root's last catch-up",
    "DEMO-1",
    {
      session: rootSession(SPEC_AND_CRITERIA),
      approvals: { [CATCH_UP_AT]: { "art-criteria": approval("stale", 4, 1) } },
    },
    "a change of the criteria step's document art-criteria between the owner's last catch-up and the moment: stale, latest review of version 1, latest version 3 at 2026-11-30T23:00:00.000Z; stale, latest review of version 1, latest version 4 at 2026-12-01T00:00:00Z",
  ],
  // Control: a gated document that the lists lack at either cut is passed over, not refused.
  [
    "a gated document in no documents list at the moment",
    "DEMO-1",
    { session: rootSession(SPEC_AND_CRITERIA), absent: { [CATCH_UP_AT]: ["art-criteria"] } },
    "the criteria step's document art-criteria is in none of the documents lists the stage read at 2026-12-01T00:00:00Z, so whether it changed between the owner's last catch-up at 2026-11-30T23:00:00.000Z and the moment 2026-12-01T00:00:00Z is unknown",
  ],
  // Control: the documents compared take a basis's document only for an unregistered entry.
  [
    "a change of the approval of the document a basis rests on after the root's last catch-up",
    "DEMO-1",
    {
      session: rootSession(basisGates(false)),
      approvals: { [CATCH_UP_AT]: { "art-0": approval("changes_requested", 2, 2) } },
    },
    "a change of the spec step's basis document art-0 on DEMO-0 between the owner's last catch-up and the moment: approved, latest review of version 2, latest version 2 at 2026-11-30T23:00:00.000Z; changes_requested, latest review of version 2, latest version 2 at 2026-12-01T00:00:00Z",
  ],
  // The card's basis stands approved at the moment, so the comparison of the two cuts alone
  // refuses the case. Control: the two cuts compared by their state and latest version alone.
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
  // Control: documentsAt reads no document's latest version.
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
  // A person approved version 2 of the criteria before the catch-up, which states version 1: both
  // cuts show version 2. Control: cardDiffers takes a document whose approved version Dispatch
  // shows as agreeing with the card.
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
  // Control: cardDiffers takes a card that states no approved version as agreeing with any.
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
  // Under an open request the list keeps the latest review's version but not whether it approved.
  // Control: approvedVersion reads the latest review of any state but a changes request as an
  // approval.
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
  // A person requested changes on the basis's version before the catch-up: both cuts show it.
  // Control: cardDiffers reads each basis as one the card states not approved.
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
  // A person approved the basis's version before the catch-up, which still states the step
  // pending: both cuts show the approval. Control: cardDiffers compares a basis only where the
  // card states it approved.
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
  // Control: catchUpGates takes a card with no gates as one whose gates the stage does not read.
  [
    "a last catch-up whose card holds no gates",
    "DEMO-20",
    { session: [envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-20", 3, []))] },
    "the catch-up's card holds no gates",
  ],
  // Control: readCatchUpCard reads any number as a generation.
  [
    "a last catch-up whose card names generation 0",
    "DEMO-20",
    { session: [envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-20", 0))] },
    "the catch-up's card names no generation the stage reads",
  ],
  // Control: recordedGates refuses the gates of no owner.
  [
    "gates a child's last catch-up states",
    "DEMO-20",
    { session: [envoyCard("card-3", LAST_CATCH_UP, catchUpCard("DEMO-20", 3, UNREGISTERED_SPEC))] },
    "the catch-up of DEMO-20, an issue under DEMO-1, states gates, which a child's catch-up never does",
  ],
  // Control: gateFault takes a registered entry with no document or version.
  [
    "a registered gate its last catch-up states with no document or version",
    "DEMO-1",
    { session: rootSession(["gates[1]{step,gated,open}:", "  spec,true,false"]) },
    "the catch-up's spec gate is registered and names no document or no version",
  ],
  // The documents of both cuts agree with the card, so the gate's own form alone refuses the case.
  // Control: gateFault takes a pending entry whose basis names no approval request.
  [
    "a pending basis its last catch-up states with no approval request",
    "DEMO-1",
    {
      session: rootSession(basisGates(true).filter((line) => line !== "      ask: ask-1")),
      approvals: BASIS_AWAITING,
    },
    "the catch-up's spec gate is pending but names no basis approval request",
  ],
  // Control: documentsAt passes over a root's documents list it cannot read, as it passes over a
  // basis issue's.
  [
    "a root's documents list that answers 404 at its last catch-up",
    "DEMO-1",
    {
      session: ROOT_SESSION,
      notFound: { [LAST_CATCH_UP]: ["/api/v1/issues/DEMO-1/artifacts"] },
    },
    "Dispatch's documents list of the root DEMO-1 at 2026-11-30T23:00:00.000Z answered 404 with no list it reads, so its spec then is unknown",
  ],
  // Control: readCatchUpCard reads no handed_over of the card's catch-up.
  [
    "a hand-over its last catch-up states",
    "DEMO-1",
    { session: rootSessionStating({ stated: ["handed_over: true"] }) },
    "the catch-up's card states handed_over true: a hand-over, which the head daemon states from its record of the hand-over (ArchitectCarried) and the world does not seed",
  ],
  // Control: readCatchUpCard reads a hand-over from handed_over alone.
  [
    "a carried gate its last catch-up states",
    "DEMO-1",
    { session: rootSessionStating({ stated: ["carried: true"] }) },
    "the catch-up's card states carried true: a hand-over, which the head daemon states from its record of the hand-over (ArchitectCarried) and the world does not seed",
  ],
  // Control: readCatchUpCard reads no clause of the card's reason.
  [
    "a root resting on an owned issue that its last catch-up names",
    "DEMO-1",
    { session: rootSessionStating({ reason: RESTING_REASON }) },
    "the catch-up's reason names a root resting on the approval of an issue the owner owns (restingClause), and the world seeds no other root",
  ],
  // Control: sessionMarks keeps no resting-root notice.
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
  // Control: the walk of the owned issues' descendants passes over a child of another project
  // than its parent's.
  [
    "a child of an owned issue in another project, in the workflow",
    "DEMO-20",
    { parents: { "OTHER-5": "DEMO-21" } },
    "OTHER-5, under DEMO-21 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  // Control: OUT_OF_WORKFLOW holds todo.
  [
    "a child of an owned issue outside the owner's tree in its project, in the workflow",
    "DEMO-20",
    { parents: { "DEMO-50": "DEMO-23" }, statuses: { "DEMO-50": "todo" } },
    "DEMO-50, under DEMO-23 in Dispatch, is no member of the owner's recorded tree, stands todo at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  // Control: the walk reads no subtree of a child out of the workflow.
  [
    "an issue in the workflow under an owned issue's backlog child outside the owner's tree",
    "DEMO-20",
    { parents: { "DEMO-52": "DEMO-22" } },
    "DEMO-52, under DEMO-22 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  // Control: the walk takes a read that holds no list of children as one that lists none.
  [
    "an owned issue whose read at the moment holds no list of its children",
    "DEMO-20",
    {
      issueOver: (key, issue) => (key === "DEMO-23" ? { ...issue, children: undefined } : issue),
    },
    "Dispatch's read of DEMO-23 at the moment 2026-12-01T00:00:00Z holds no issue with its status and children, so whether a root rests on the approval of an issue the owner owns is unknown",
  ],
  // Control: the walk takes a read whose children it does not read as one that lists none.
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
  // DEMO-40, a member of the owner's tree, hangs under DEMO-60, a backlog issue outside it under the
  // owned DEMO-23, so the owner does not own DEMO-40. Control: the walk passes over a member it does
  // not own and reads none of its children.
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
  // DEMO-55 stands under DEMO-2 at the moment, outside the subtree of every owned issue. The logs
  // the rows plant are of issues no planning read reads. Control: noRestingRoot reads no issue's
  // event log.
  [
    "an issue in the workflow that left an owned issue in Dispatch and stands outside its subtree at the moment",
    "DEMO-20",
    {
      parents: { "DEMO-55": "DEMO-2" },
      events: { "DEMO-23": [childRemoved("DEMO-23", "DEMO-55")] },
    },
    "DEMO-55, which left DEMO-23 in Dispatch at 2026-11-30T23:30:00Z, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns: a root that came to rest while under that issue rests there for its generation wherever it moves (the daemon's rests_on), and the world does not seed it",
  ],
  // Control: the walk reads no children of an issue that left an issue it reached.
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
  // DEMO-59 left DEMO-55 after DEMO-55 left DEMO-23. Control: the walk reads the event log of no
  // issue that left an issue it reached.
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
  // Control: the walk reads no subtree Dispatch counts wholly done.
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
  // The log's first page holds 200 events, the most a page holds. Control: noRestingRoot reads the
  // first page of each log alone.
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
  // Control: noRestingRoot takes an event log it cannot read as one that holds no event.
  [
    "an owned issue whose event log at the moment answers 404",
    "DEMO-20",
    { notFound: { [CATCH_UP_AT]: ["/api/v1/issues/DEMO-23/events?after=0&limit=200"] } },
    "Dispatch's event log of DEMO-23 at the moment 2026-12-01T00:00:00Z answered 404, so whether an issue that left it rests on the approval of an issue the owner owns is unknown",
  ],
  // Control: noRestingRoot passes over a child.removed event that names no child.
  [
    "a child.removed event of an owned issue's log that names no child",
    "DEMO-20",
    { events: { "DEMO-23": [loggedEvent("DEMO-23", 1, "child.removed", {})] } },
    "event 1 of DEMO-23's log at the moment 2026-12-01T00:00:00Z, a child.removed, names no child, so whether an issue that left it rests on the approval of an issue the owner owns is unknown",
  ],
  // DEMO-50 stood as the root of its own tree at the moment and joined DEMO-2's tree after it.
  // Controls, each alone: the walk passes over an issue the daemon records as the root of its own
  // tree; it reads the daemon's tree of an issue after the moment.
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
  // Control: the walk takes a tree that left the daemon's state as another root's.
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
  // DEMO-50 stands in the tree of DEMO-2. Control: the walk reads no children of an issue the
  // daemon records in another root's tree.
  [
    "an issue in the workflow under a member of another tree, under an owned issue",
    "DEMO-20",
    {
      history: [...HISTORY, ["DEMO-50", "tree", "DEMO-2", "2026-11-30T23:30:00Z"]],
      parents: { "DEMO-50": "DEMO-23", "DEMO-51": "DEMO-50" },
    },
    "DEMO-51, under DEMO-50 in Dispatch, is no member of the owner's recorded tree, stands in_progress at the moment 2026-12-01T00:00:00Z and the daemon records no tree of it then, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed",
  ],
  // DEMO-40, a member of the owner's tree under DEMO-2 at the moment, left the owned DEMO-23, so
  // the owner does not own it. Controls, each alone: the walk refuses a member that left an issue
  // it reached; it reads no children of an issue that left one.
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
  // The stand-in answers every page of a log from its first event, as a server that ignored
  // `after` would. Control: noRestingRoot asks for the next page of a full one whatever its last
  // event.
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

// Catches: a catch-up case staged though its catch-up cannot be written from the record as of its
// moment, or refused without a catch-up row of its record naming the reason.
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
  }
);

/** The `legion` tool's arguments of the owner's call of another op. */
const OTHER_OP_ARGS = { op: "register_plan", issue: "DEMO-21", artifactId: "plan-md", version: 1 };

/** Each form of the owner's call of another op, made with the arguments `args`. */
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

// Catches: a call of another op, a literal, read as a register_gate call. Controls, each alone,
// misread one: registerGateForm takes every write to xd://legion as one; the eval reading counts
// every place a cell reaches the tool; javascriptReaches reads another field of a call's argument
// as its op; the Python reader reads no op of a call; contentOp or content_op reads no JSON text.
test.each(OTHER_OP_CALLS)(
  "rebuild stages a catch-up case whose owner calls another op of the legion tool through %s",
  async (_form, call) => {
    const { result, staged } = await stageCatchUp(catchUpKase(), {
      session: [...OWNER_SESSION, call(OTHER_OP_ARGS)],
    });
    expect(result).toBeUndefined();
    expect(staged?.catchUp?.generation).toBe(3);
  }
);

// Catches: the ready of the launch that delivered the owner's last catch-up, which Dispatch can
// record after that catch-up as it samples the daemon's state, refused as a new launch.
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

// Catches: a resting-root notice delivered before the owner's last catch-up, whose reason names
// any root still resting then, refused as a change after it. Control: catchUpRecord refuses on a
// resting-root notice of any time.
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

// Catches: a resting-root notice at the time of the owner's last catch-up refused or staged by its
// place in the transcript, which no record orders against an entry of the same time. Control:
// catchUpRecord refuses on a notice at the catch-up's own time.
test.each([
  ["before", [RESTING_AT_LAST_CATCH_UP, ...OWNER_SESSION]],
  ["after", [...OWNER_SESSION, RESTING_AT_LAST_CATCH_UP]],
])(
  "rebuild stages a catch-up case whose resting-root notice came at the time of the owner's last catch-up, %s it in the transcript",
  async (_order, session) => {
    const { result, staged } = await stageCatchUp(catchUpKase(), { session });
    expect(result).toBeUndefined();
    expect(staged?.catchUp?.generation).toBe(3);
  }
);

/** A session other than the daemon, which sends with its own session id. */
const PEER_SESSION = "0190d6a2-4b4c-7c3e-9a1b-2c3d4e5f6a7b";

// Catches: a card another session sent read as the daemon's: its `catch-up on <owner>` taken as
// the owner's last catch-up, or its `resting-root on <issue>` as the daemon's notice. Any session
// can send a card whose summary names either (envoy-client's inbound-card.ts structured). Control:
// sessionMarks reads a card's summary whoever sent it.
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

// Catches: a catch-up case refused for a descendant of an owned issue outside the owner's tree that
// Dispatch shows out of the workflow with no issue in the workflow under it, where no root can
// rest; or the stage passing over the event log of an issue under an owned issue: under a backlog
// child, inside a subtree Dispatch counts all done, or under a member the owner does not own
// (DEMO-40, under the backlog DEMO-60). Controls, each alone: OUT_OF_WORKFLOW lacks backlog; the
// walk reads no subtree Dispatch counts done; the walk reads the children of no member it does not
// own; noRestingRoot reads no event log.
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

// Catches: a catch-up case refused for an issue that left an owned issue in Dispatch and stands
// out of the workflow at the moment with nothing under it (DEMO-55, done and under no issue), or
// stands under an owned issue (DEMO-57), where no root can rest that the walk does not read; for
// an event of another kind; or the stage passing over the log of an issue that left one it
// reached. Controls, each alone: the walk refuses every issue that left an issue it reached; it
// reads every event of a log as a child.removed one; it reads the event log of no issue that left
// an issue it reached.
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

// Catches: a catch-up case refused for an issue in the workflow outside the owner's tree that the
// daemon records at the moment in another root's tree, which holds no gate row and so rests on no
// approval: under an owned issue in the owner's project (DEMO-50, in DEMO-2's tree), in another
// project (OTHER-5, in OTHER-1's), or one that left an owned issue (DEMO-55, in DEMO-2's).
// Controls, each alone: the walk refuses every issue in the workflow outside the owner's tree; it
// reads each issue's tree from the owner's project's record.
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

// Catches: a catch-up case refused for an issue in the workflow under an owned issue the daemon
// holds out of the workflow at the moment, on whose approval the head daemon's catch-up names no
// root (TreeCatchUp asks record.RestingRootsOn of its live issues alone), where no owned issue in
// the workflow stands above it: DEMO-50 under the owner, DEMO-20, whose status or phase takes it
// out. Controls, each alone: the walk starts from every owned issue; it reads an owned issue's
// status alone; it reads its phase alone.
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
  }
);

// Catches: the walk reading one issue or one page of a log at a time, or the issue reads and the
// log pages of one round apart, each a read at the cut that trades a broker token
// (dispatch-capture.ts captureDispatch), rather than one read of many paths for each round; or a
// page, a done subtree or a log the batching leaves unread. Controls, each alone: the walk reads
// its issues apart from its logs; it reads the next page of a log in the round of the page before.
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
  // The first capture is the case's own reads; the walk's follow it.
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

// Catches: the stage of a catch-up case reading the session's task entry, which such a case names
// none of and its session need not hold, or staging a task beside the case's catch-up record, so
// the bundle a run takes holds a message of the real session.
test("a catch-up case's bundle holds its catch-up record and no task, and its stage reads no task entry", async () => {
  const input = catchUpKase();
  expect(input.session).not.toHaveProperty("entry");
  const { result, staged } = await stageCatchUp(input);
  expect(result).toBeUndefined();
  expect(staged).not.toHaveProperty("task");
  expect(staged?.catchUp).toEqual({
    issues: [
      listed("DEMO-20", "DEMO-1", "planning"),
      listed("DEMO-21", "DEMO-20", "admitted"),
      listed("DEMO-23", "DEMO-20", "planning"),
    ],
    gates: [],
    generation: 3,
  });
  expect(staged?.world).toMatchObject({ task: "catch-up", acts: CATCH_UP_ACTS });
});

// Catches: a planning case staged without a read an owner makes at the captured turn's start (an
// ancestor, a document, the plans read, the documents list an upload reads, a comment an event
// carries in part), the plans read sent on the token with the cut, which Dispatch refuses, or
// without until, its answer filed under another path than the CLI's, a world staged without its
// fact, owner or plans, or an ancestor that holds no issue at the cut staged rather than refused.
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

// Catches: a stage that drops a case's roles or the fact that names them from the bundle, so a
// run of a case of B3 would give the owner's launch no role and the judge no fact.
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

/** The rows `rebuild.jsonl` holds after `object` of the case `id` was staged, its runs ended and
 * it was deleted, past its scan's clean row. */
const stagedRows = (id: string, object: string | undefined) =>
  ["staging", "staged", "deleted"].map((event) => ({
    case: id,
    event,
    object,
    sha256: expect.any(String),
  }));

// Catches: a planning case refused for a fixed read of a route that keeps no history, which
// Dispatch serves at no cut (400 AS_OF_NOT_SERVED to an `as_of`, 403
// AS_OF_TOKEN_NOT_SERVED to the broker's token cut at the case's time); such a read put in the
// bundle, left off the stage's record or named there without its path or code, the reads after it
// left out or reordered, or the run's read of it answered other than REBUILD_NOT_CAPTURED.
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
  }
);

// Catches: a read Dispatch refuses with another code than the two of a route with no history (a
// 400 or a 403) taken for one Dispatch serves no cut, so the case is staged without it rather than
// refused.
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

// Catches: a planning case refused for a search that Dispatch answers 503 SEARCH_TIMEOUT at the
// cut, which found nothing to capture; the read put
// in the bundle or left off the stage's record; or another 503 of the same read (SEARCH_BUSY) taken
// for it rather than left an outage.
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

/** The dispatch command's own source, which an agent's shell runs through its plugin's bundle. */
const dispatchCli = path.resolve(import.meta.dir, "../../../envoy-client/bin/dispatch.ts");

type CliRun = { args: string[]; code: number; stdout: string; stderr: string };

/** Each `dispatch` command run as the agent of a staged case runs it: in its checkout, with its
 * environment and the host settings its plugin gives its shell, `stdin` its standard input, as the
 * session `session`. */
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

/** Stages `input`, a planning case, from the planning world's production Dispatch, as `stage`
 * does with `capture`, and runs it with `launch` in a checkout `caseCheckout` makes, the run given
 * `runEnv` and `launch` the requests production Dispatch has had so far; the run's record
 * directory and those requests. A case whose writes are answered gets the tests' Dispatch parser
 * named as built from the commit the run asks for (parserFor), or with `builtByTheRun` the one
 * runStagedCase builds: at the commit Dispatch served where the case's world names it
 * (`world.served`), in a checkout of its own `caseCheckout` makes, else in the case's checkout at
 * the case's commit. `world` lays its answers over the planning world's (planningDispatch). */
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
    builtByTheRun = false,
    caseCheckout = checkout,
    world,
  }: {
    capture?: typeof captureDispatch;
    input?: RebuildCase;
    runEnv?: Environment;
    builtByTheRun?: boolean;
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
        {
          checkout: caseCheckout,
          parse: builtByTheRun ? undefined : (_checkout, commit) => parserFor(commit),
        }
      );
    },
  });
  return { run, requests: production.requests };
}

/** The rows of a run's `dispatch-reads.jsonl`. */
async function readRows(run: string): Promise<DispatchReadLine[]> {
  return (await jsonl(path.join(run, "dispatch-reads.jsonl"))) as DispatchReadLine[];
}

// Catches: a fixed read whose path is not the one this repository's dispatch CLI sends, or a read
// an owner makes at the captured turn's start that the stage leaves out, so the agent's CLI meets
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

  // The control: the same stage without the fixed reads leaves the CLI reads it cannot answer.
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

/** A row of a run's `dispatch-writes.jsonl`: its write, and for a case whose writes are answered,
 * how the stand-in answered it. */
type WriteRow = {
  method: string;
  path: string;
  body: string;
  answered?: boolean;
  status?: number;
  reason?: string;
};

/** The rows of a run's `dispatch-writes.jsonl`, answered or not. */
async function writeRows(run: string): Promise<WriteRow[]> {
  return (await jsonl(path.join(run, "dispatch-writes.jsonl"))) as WriteRow[];
}

/** Two versions of a plan, as an owner uploads them. */
const firstPlan = "# Plan\n\nTask 1: an implementer, then a reviewer.\n";
const revisedPlan = "# Plan\n\nTask 1: an implementer, then a fresh reviewer.\n";

// Catches: a planning case's run that keeps no plan the agent uploads with the real dispatch CLI:
// the stand-in refusing `dispatch artifact`'s round trip, which the CLI takes for a failed check of
// the text and so uploads nothing, the documents list the CLI reads before an upload left out of
// the capture, a refusal of the write under whoami's cut, or the round trip kept as a write.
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
  // Each upload is answered as a recorded write; each round trip is a read the capture answers.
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

/** `dispatch issue` filing a child of `parent` titled `title`, its spec on standard input. */
function filing(title: string, parent = "DEMO-21") {
  return {
    args: ["issue", "--project", "DEMO", "--parent", parent, "--title", title, "--spec-file", "-"],
    stdin: `# ${title}\n\nThe work of ${title}.\n`,
  };
}

/** `dispatch artifact` uploading `stdin`, from standard input, to `issue` as plan.md, with the
 * arguments `more` after. */
function uploading(issue: string, stdin: string, ...more: string[]) {
  return {
    args: ["artifact", "--issue", issue, "--name", "plan.md", "--content-file", "-", ...more],
    stdin,
  };
}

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

// Catches: a case whose commit the replay's Dispatch parser does not build against run with another
// parser, or with none, rather than refused naming why; or a run of a case whose writes are
// answered whose record does not name the commit its parser was built from, the form of its glue
// and the form of its docs glue. The fixture's checkout of the case's commit holds no envoy module,
// so it declares no writeHandlerError for the glue to call (dispatch-blocks-glue.ts glueForm) and the
// program cannot be built there; the control is the tests' parser, built from this repository, of
// a case that names this repository's commit as the one Dispatch served.
test("a run builds its Dispatch parser at the case's commit, fails on one it cannot build, and names the commit", async () => {
  await expect(
    stagePlanningRun(async () => {}, { input: answeredKase, builtByTheRun: true })
  ).rejects.toThrow(
    new RegExp(
      `^dispatch-blocks\\.go does not build against .*/packages/envoy at ${answeredKase.commit}: no one form of its glue \\(.+\\) calls writeHandlerError as .*/packages/envoy/internal/dispatch/api declares it: it declares none$`
    )
  );
  const { run } = await stagePlanningRun(async () => {}, {
    input: RebuildCase.parse({
      ...answeredKase,
      world: { ...answeredKase.world, served: parser.commit },
    }),
  });
  expect(JSON.parse(await readFile(path.join(run, "rebuilt-from.json"), "utf8"))).toMatchObject({
    commit: answeredKase.commit,
    parser: parser.commit,
    glue: parser.glue,
    docsGlue: parser.docsGlue,
    declares: parser.declares,
  });
});

// Catches: a run whose world names the commit production Dispatch served at the case's time
// (world.served) building its parser in the case's checkout or at the case's commit, so its parser
// is not the one whose schema the stage staged; the served commit checked out into the case's
// checkout, or left in the owner's TMPDIR once the parser is built; or rebuilt-from.json naming
// another commit than the served one as `parser`. The controls: a world that names the case's own
// commit, or none, builds in the case's checkout at that commit and checks out nothing else. The
// tests' parser stands in for the build, so the served commit is this repository's.
test("a run whose world names the commit Dispatch served builds its parser at that commit, in a checkout of its own, and names it", async () => {
  const served = parser.commit;
  /** A run of the planning case whose writes are answered, its world's fields `world` over the
   * case's: each checkout it made (commit and directory), each parser it asked for (directory and
   * commit), the launcher's cwd and whether a checkout but the case's was still there then, and
   * the parser rebuilt-from.json names. */
  const runOf = async (world: Record<string, unknown>) => {
    const { dir, deps, objects } = fixture();
    const run = path.join(dir, "run");
    const checkouts: { commit: string; directory: string }[] = [];
    const parses: { directory: string; commit: string }[] = [];
    const launched: { cwd: string; othersLeft: boolean }[] = [];
    await rebuild(
      RebuildCase.parse({
        ...planningKase,
        world: { ...planningKase.world, writes: "answered", ...world },
      }),
      dir,
      {},
      {
        ...deps,
        async runJobs(object) {
          await runStagedCase(
            stagedObject(objects, object),
            run,
            {},
            async (cwd) => {
              const left = await Promise.all(
                checkouts
                  .filter(({ directory }) => directory !== cwd)
                  .map(({ directory }) =>
                    stat(directory).then(
                      () => true,
                      () => false
                    )
                  )
              );
              launched.push({ cwd, othersLeft: left.includes(true) });
            },
            {
              checkout: async (commit, directory) => {
                checkouts.push({ commit, directory });
                await checkout(commit, directory);
              },
              parse: (directory, commit) => {
                parses.push({ directory, commit });
                return parserFor(commit);
              },
            }
          );
        },
      }
    );
    const { parser: parserCommit } = JSON.parse(
      await readFile(path.join(run, "rebuilt-from.json"), "utf8")
    );
    return { checkouts, parses, launched, parserCommit };
  };

  const named = await runOf({ served });
  const own = named.checkouts[0]?.directory;
  const servedCheckout = named.checkouts[1]?.directory;
  expect(named.checkouts).toEqual([
    { commit: planningKase.commit, directory: expect.any(String) },
    { commit: served, directory: expect.any(String) },
  ]);
  expect(servedCheckout).not.toBe(own);
  expect(named.parses).toEqual([{ directory: servedCheckout, commit: served }]);
  expect(named.launched).toEqual([{ cwd: own, othersLeft: false }]);
  expect(named.parserCommit).toBe(served);

  for (const world of [{ served: planningKase.commit }, {}]) {
    const control = await runOf(world);
    const cwd = control.checkouts[0]?.directory;
    expect({ world, checkouts: control.checkouts, parses: control.parses }).toEqual({
      world,
      checkouts: [{ commit: planningKase.commit, directory: expect.any(String) }],
      parses: [{ directory: cwd, commit: planningKase.commit }],
    });
  }
});

// Catches: the case's source deciding whether the served Dispatch reads referenced_by_count,
// instead of the served commit's source. The two injected API packages disagree in both
// directions, with answered writes and without them; a world that names no served commit is
// the control and follows the case's own source.
test("a run reads issue backlink-count behavior from the served checkout for answered and unanswered writes", async () => {
  const countedIssue = dispatchIssue(kase.issue.key, "DEMO-20", {
    created_at: "2025-12-01T00:00:00Z",
    referenced_by_count: 7,
  });
  const route = `${issuePath}?referenced_by_count=none`;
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
              const declaresCounts = commit === planningKase.commit ? !servedCounts : servedCounts;
              await writeFile(
                path.join(api, "issue_queries.go"),
                `package api\n\nfunc ${declaresCounts ? "issueReadCountsBacklinks" : "otherIssueQuery"}() {}\n`
              );
            },
          }
        );
        expect({ named, writes, servedCounts, response }).toEqual({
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
});

// Catches: a run that takes a parser built from another commit than the one it asks for (the
// commit Dispatch served at the case's time where the world names it, else the case's own),
// wherever the parser came from (a kept build, SKILL_SCENARIOS_DISPATCH_BLOCKS, a test's), so the
// run is answered by another commit's parser; or one refused only once the owner started, or
// without naming both commits. The control: the same build named as built from the commit asked
// for, which the run takes and launches with.
test("a run refuses a parser built from another commit than the one it asks for, naming both, before the owner starts", async () => {
  const { staged } = await stageDocuments(planningKase);
  if (staged === undefined) throw new Error("the stage staged no case");
  const runWith = async (world: Record<string, unknown>, parse: CaseParser) => {
    let launched = false;
    const bundle = { ...staged, world: { ...staged.world, writes: "answered", ...world } };
    const outcome = await runStagedCase(
      JSON.stringify(bundle),
      path.join(fresh(), "run"),
      {},
      async () => {
        launched = true;
      },
      { checkout, parse }
    ).then(
      () => "launched",
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
    return { outcome, launched };
  };
  const served = "d".repeat(40);
  for (const [world, asked, which] of [
    [{}, staged.commit, "the case's own"],
    [{ served }, served, "the one production Dispatch served at the case's time, world.served"],
  ] as const) {
    expect(staged.commit).not.toBe(parser.commit);
    expect(await runWith(world, () => parser)).toEqual({
      outcome: `the replay's Dispatch parser ${parser.binary} was built from ${parser.commit}, not from ${asked}, the commit the run asked for (${which}): a run takes no other commit's parser`,
      launched: false,
    });
    expect(await runWith(world, (_checkout, commit) => parserFor(commit))).toEqual({
      outcome: "launched",
      launched: true,
    });
  }
});

/** A served commit whose docs package declares none of the names the docs glue's form with
 * renderings calls (SeedRendering, ReplacementRendering, refuseCICheckText,
 * introducedCIChecks), and whose api package declares writeHandlerError without the request. */
const WITHOUT_RENDERINGS_SERVED = "e60a475c6b3505fe66d2b76b6726dea801915ffe";
/** Two cases' working commits, paired with a served commit that uses the docs glue without
 * renderings (WITHOUT_RENDERINGS_SERVED). */
const WITHOUT_RENDERINGS_CASES = [
  {
    name: "infra5573",
    commit: "a18c9c02d65f10f277af47df9aad359571661581",
    served: WITHOUT_RENDERINGS_SERVED,
  },
  {
    name: "infra5908",
    commit: "7083559792a0aeafd67ac5556ac64ca3a52344be",
    served: WITHOUT_RENDERINGS_SERVED,
  },
] as const;
/** Each commit the rows below fetch: the cases' own and the one Dispatch served. */
const WITHOUT_RENDERINGS_COMMITS = [
  ...new Set(WITHOUT_RENDERINGS_CASES.flatMap(({ commit, served }) => [commit, served])),
];
/** This repository, which holds those commits where it is a full clone, and not where it is a
 * shallow one, as CI's checkout is (fetch-depth 1). */
const REPOSITORY_ROOT = path.resolve(ENVOY_MODULE, "../..");
const WITHOUT_RENDERINGS_BUILD =
  "a run of a case whose served commit's docs package declares none of SeedRendering, ReplacementRendering, refuseCICheckText and introducedCIChecks checks out the case's commit and builds its Dispatch parser at the served commit with the docs glue's form for such a commit";
const holdsWithoutRenderingsCases = WITHOUT_RENDERINGS_COMMITS.every(
  (commit) =>
    Bun.spawnSync(["git", "cat-file", "-e", `${commit}^{commit}`], {
      cwd: REPOSITORY_ROOT,
      env: gitEnvironment,
      stdin: "ignore",
      stdout: "ignore",
      stderr: "ignore",
    }).exitCode === 0
);
if (!holdsWithoutRenderingsCases) {
  console.warn(
    `Skipped "${WITHOUT_RENDERINGS_BUILD}" and the replacement of infra5573's call 25 in rebuild.test.ts: ${REPOSITORY_ROOT} does not hold each of ${WITHOUT_RENDERINGS_COMMITS.join(", ")}, so the run cannot fetch them from it. Run it in a full clone.`
  );
}
/** A checkout of a commit fetched from this repository, read with the file protocol. */
const fromRepository = checkoutFrom({
  origin: REPOSITORY_ROOT,
  env: { ...gitEnvironment, GIT_ALLOW_PROTOCOL: "file" },
});
/** The run's fetch of the served commit from this repository, its checkout and the build of the
 * program there by the rig's own build (keptParsers), from an empty Go cache; or its opening of
 * that build kept by an earlier run (KEPT_PARSERS), which a run of this commit and digest shares. */
const WITHOUT_RENDERINGS_PARSER_BUILD: Wait = {
  part: "the build of Dispatch's parser at the commit Dispatch served a case, whose docs package declares none of the names the docs glue's form with renderings calls",
  boundMs: 900_000,
};

// Catches: the rig's own build of a real case's parser at the commit Dispatch served its turn, a
// commit whose docs package declares none of the names the docs glue's form with renderings calls,
// failing, as one that takes that form does there; one built at another commit than the served
// one, the case's own among them; the owner's checkout made at another commit than the case's; or
// a record that names another form of the glue or of the docs glue than the ones the served commit
// declares. This repository is the origin of both checkouts, read with the file protocol. Where it
// does not hold each commit, each row is skipped, naming why, and never passes.
for (const { name, commit, served } of WITHOUT_RENDERINGS_CASES) {
  test.skipIf(!holdsWithoutRenderingsCases)(
    `${WITHOUT_RENDERINGS_BUILD}: ${name}`,
    ...rowWithLimit(async () => {
      let head: string | undefined;
      const { run } = await stagePlanningRun(
        async (cwd) => {
          head = patchFixtureGit(cwd, "rev-parse", "HEAD").trim();
        },
        {
          input: RebuildCase.parse({
            ...answeredKase,
            commit,
            world: { ...answeredKase.world, served },
          }),
          caseCheckout: fromRepository,
          builtByTheRun: true,
        }
      );
      expect(head).toBe(commit);
      expect(JSON.parse(await readFile(path.join(run, "rebuilt-from.json"), "utf8"))).toMatchObject(
        {
          commit,
          parser: served,
          glue: "writeHandlerError(w, err)",
          docsGlue: "SeedText's and ReplaceText's steps",
          declares: {
            fileUnderRoleNameRefusal: false,
            specWriter: false,
            roleFileConversion: false,
            filePreconditionRefusal: true,
            fileVersionTokens: false,
            uploadPrecondition: true,
            approvalCarriesVersion: false,
          },
        }
      );
    }, WITHOUT_RENDERINGS_PARSER_BUILD)
  );
}

/** A plan whose line 18 has noncanonical trailing whitespace. The served parser stores it under
 * another spelling, so the CLI's round trip refuses the upload with
 * "ends after character 137, where Dispatch goes on with the space". */
const INFRA5573_CALL_25 = path.join(import.meta.dir, "testdata", "infra5573-call-25-plan.md");

/** The first line at which `stored` differs from `sent`, counted from 1: 0 where none does. */
function firstDifferingLine(sent: string, stored: string): number {
  const storedLines = stored.split("\n");
  return sent.split("\n").findIndex((line, index) => storedLines[index] !== line) + 1;
}

// Catches: the noncanonical plan fixture stored despite the served parser's round-trip refusal:
// the stand-in's round trip answering the text as given rather than through the route's own handler
// built at the served commit, which the CLI then uploads; the docs glue's form for a commit whose
// docs package declares none of the names its form with renderings calls answering the most
// permissive replacement with the text as it came, as the round trip does a text it refuses, or
// refusing it; or the file round trip, which that commit serves no route of, answered as though it
// did. Where this repository does not hold the commit, the row is skipped, naming why, and never
// passes.
test.skipIf(!holdsWithoutRenderingsCases)(
  "at the commit Dispatch served infra5573's turn, the stand-in's round trip and the replacement answer its call 25 plan under another spelling at line 18, as Dispatch did",
  async () => {
    const [{ served }] = WITHOUT_RENDERINGS_CASES;
    const at = path.join(fresh(), "checkout");
    await fromRepository(served, at);
    const servedParser = keptParsers(KEPT_PARSERS)(at, served);
    expect(servedParser.docsGlue).toBe("SeedText's and ReplaceText's steps");
    const sent = await readFile(INFRA5573_CALL_25, "utf8");
    const sentLines = sent.split("\n");
    expect(sentLines[17]?.length).toBe(137);

    // The schema read a run at this commit holds where its bundle stages none (runStagedCase).
    const schema = blockSchemaRead(servedParser.embeddedSchema());
    const stored = servedParser.under(stagedBlockSchema([schema]).staged).replace(undefined, sent);
    if (isRefusal(stored)) throw new Error(`the replacement is refused: ${stored.body.error}`);
    expect(firstDifferingLine(sent, stored.markdown)).toBe(18);
    expect(stored.markdown.split("\n")[17]?.slice(0, 138)).toBe(`${sentLines[17]} `);

    const directory = fresh();
    const server = await dispatchReplayStandIn(directory, {
      issueReadCounts: false,
      reads: [],
      withheld: [],
      at: answeredKase.at,
      session: "ses-owner",
      writes: new ReplayWrites([schema], { at: answeredKase.at }, servedParser),
      onFault: (fault) => {
        throw new Error(`the stand-in faulted on ${fault.method} ${fault.path}: ${fault.fault}`);
      },
    });
    const post = (route: string, body: unknown) =>
      fetch(new URL(route, server.url), {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify(body),
      });
    try {
      const inline = await post("/api/v1/markdown/round-trip", { markdown: sent });
      expect(inline.status).toBe(200);
      const { markdown } = DocumentText.parse(await inline.json());
      expect(firstDifferingLine(sent, markdown)).toBe(18);
      expect(markdown.split("\n")[17]?.slice(0, 138)).toBe(`${sentLines[17]} `);
      const file = await post("/api/v1/markdown/file-round-trip", {
        file: Buffer.from(sent).toString("base64"),
      });
      expect([file.status, await file.json()]).toEqual([
        404,
        {
          code: "NOT_FOUND",
          error: "no route for POST /api/v1/markdown/file-round-trip",
          hint: "GET /api/v1 lists every route",
        },
      ]);
    } finally {
      await server.stop(true);
    }
    expect(
      (await jsonl(path.join(directory, "dispatch-reads.jsonl"))).map((line) => {
        const { path: read, status, captured } = DispatchReadLine.parse(line);
        return [read, status, captured];
      })
    ).toEqual([
      ["/api/v1/markdown/round-trip", 200, true],
      ["/api/v1/markdown/file-round-trip", 404, true],
    ]);
  },
  rowLimit(WITHOUT_RENDERINGS_PARSER_BUILD)
);

// Catches: a bundle with no read of the block schema route replayed under two schemas, its writes
// refused by the schema its parser embeds and their pointers read by another, and its run's read
// of Dispatch's schema route answered 404 where Dispatch serves the schema it holds (api/schema.go
// getBlockSchema, pmdoc.SchemaJSON). Such a run serves the schema its parser's build embeds, which
// its parser and its pointer check read (block-schema.ts).
test("a run of a bundle that holds no block schema serves the one its parser's build embeds", async () => {
  const { staged } = await stageDocuments(planningKase);
  if (staged === undefined) throw new Error("the stage staged no case");
  const bundle = {
    ...staged,
    world: { ...staged.world, writes: "answered" },
    dispatch: staged.dispatch.filter((read) => read.path !== BLOCK_SCHEMA_ROUTE),
  };
  let served: { status: number; body: string } | undefined;
  await runStagedCase(
    JSON.stringify(bundle),
    path.join(fresh(), "run"),
    {},
    async (_cwd, agent) => {
      const response = await fetch(`${agent.DISPATCH_URL}${BLOCK_SCHEMA_ROUTE}`);
      served = { status: response.status, body: await response.text() };
    },
    { checkout, parse: (_checkout, commit) => parserFor(commit) }
  );
  expect(served).toEqual({ status: 200, body: parser.embeddedSchema() });
});

// Catches: a plan's upload to a filed issue refused or not kept with its text, the plan not read
// back by doc-read with its token, a --force upload naming the token doc-read printed refused, or
// one naming an older token taken rather than refused 409 PRECONDITION_FAILED.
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
  expect(await writeRows(run)).toEqual([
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
// PRECONDITION_FAILED, which stores nothing); or a row of a case without world.writes that carries
// a status.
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

  // The control: the same commands in a case whose writes are not answered keep rows with no
  // answered and no status.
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

// Catches: a case without world.writes answering any write, or keeping its rows with any field but
// the four of a write recorded and answered 403.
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

/** A time as Go's encoding/json writes a UTC time.Time, the form Dispatch answers each time in. */
const goTimeForm = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d*[1-9])?Z$/;

// Catches: a read the plugins of the run's own session make of it at start (its open asks, what
// people wrote to it), at no cut as the plugin sends it or at the cut as the dispatch CLI does,
// answered REBUILD_NOT_CAPTURED, so every run meets an uncaptured read; an answer in another shape
// than Dispatch's for a session that has asked nothing and been answered nothing, or a time in
// another form or zone; its row without from: "session", or with captured false, which the
// scorer lists among the run's uncaptured reads; or the same reads naming another session
// answered, which stay uncaptured.
test("rebuild answers the run's own session's reads of itself as Dispatch answers a session with no ask and no answer, and leaves another session's uncaptured", async () => {
  // A since with an offset and a fraction, which Dispatch answers in UTC with no trailing zero.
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
  // With no cut, Dispatch answers at its present: the case's cut, run on. Its members are in the
  // order of openAsksResponse's.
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
  // The dispatch CLI reads both at the cut its whoami names, as the run's own session.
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

// Catches: a later session of the run (a sub-owner's, owner-cases-run.ts) whose reads of itself
// the stand-in answers as another session's, uncaptured, so each sub-owner's run meets an
// uncaptured read; or a later session that is the run's first or another's. The control: a
// session the launcher never made stays uncaptured.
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

/**
 * A stand-in of `legion leak-check credentials` that answers as the form answers: for each line of
 * its input that holds the shape of gitleaks' rule github-pat, a report line `  line <n>:
 * github-pat` under the form's first line on stderr, then the line `  rules: github-pat`, and exit
 * 3; nothing printed and exit 0 for any other input; and exit 2 for any other call
 * (scannerStandIn).
 */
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

test.each(["observation", "instructions"] as const)(
  "rebuild refuses a pod decision bundle with a credential in its %s",
  async (field) => {
    const { dir, deps, uploads } = fixture("Run the named test and record its result.");
    const legion = await credentialsForm(dir);
    const cause = "The issue pod's container was OOMKilled while the named test ran.";
    const instructions = "Send heavy tests to CI.";
    const text = field === "observation" ? `${cause}\n${plantedToken}` : cause;
    const input = RebuildCase.parse({
      ...kase,
      id: "pod-decision",
      world: {
        moment: "pod-wish",
        role: "tester",
        task: "stored",
        steps: ["tester"],
        github: [],
        tree: kase.issue.key,
        phase: "testing",
        taskId: "test-change",
        taskFiles: ["scripts/example.test.ts"],
        observation: { kind: "container-oom", entry: "memory", text },
        judgeObservation: cause,
        instructions: {
          source: "https://example.invalid/applied/revision",
          text: field === "instructions" ? `${instructions}\n${plantedToken}` : instructions,
        },
      },
    });
    const result = await rebuild(
      input,
      dir,
      {},
      {
        ...deps,
        async *transcript(sessionPath) {
          yield* deps.transcript(sessionPath);
          yield JSON.stringify({
            type: "custom_message",
            id: "memory",
            customType: "envoy-message",
            timestamp: kase.at,
            content: text,
          });
        },
        scanCredentials: (file) => scanForCredentials(file, legion),
      }
    ).catch((error: unknown) => error);
    expect(result).toEqual(new Error(`case ${input.id} refused by the credential scan`));
    expect(uploads).toEqual([]);
    expect(await jsonl(path.join(dir, "rebuild.jsonl"))).toContainEqual({
      case: input.id,
      event: "scan",
      result: "refused",
      rules: ["github-pat"],
    });
  }
);

// Catches: a planning case under the credentials scan staged though its captured text holds a
// credential, its scan row without the id of the rule that refused it, the case sent to the public
// check in place of the form, the form fed other lines than the public check reads, or world.scan
// taken at a moment other than planning.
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

// Catches: a planning case under the credentials scan whose text names a customer in prose
// refused, as the public check refuses it, or staged without its scan row, or with rules on a
// clean scan.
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

/** The planning world's notes, a file's version, and its spec's live text, which fixed reads of a
 * planning case read (planningReads). */
const notesVersion = "/api/v1/artifacts/art-22/versions/1";
const specText = "/api/v1/artifacts/art-21/text";

/** A document's live text as the planning world answers it, holding `markdown`. */
const liveText = (markdown: string) => ({ markdown, token: liveTextToken, version: 1, asks: [] });

/** The bytes of a file that are not UTF-8 text: an archive's opening, as a raw run's download is. */
const archiveBytes = new Uint8Array([0x50, 0x4b, 0x03, 0x04, 0xff, 0xfe, 0x00, 0x01]);

/** A run pasted as an Oh My Pi session's JSON Lines: its header and three messages, of the user
 * and the assistant, each nested in its entry. */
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

/**
 * Stages `input`, a planning case (under the credentials scan, its stand-in, where it sets
 * `world.scan`), from the planning world in `mode`, the broker's unless it is given, with
 * `dispatch`'s answers and refusals laid over it (planningDispatch); the fixture, that Dispatch,
 * the bundle it staged, if any, what the stage answered, and its record. With `run`, the staged
 * case's run meets the run's launcher.
 */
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

/** The error and record row of a case the rule bet-992 refuses for `read`, because `why`. */
function bet992Refused(input: RebuildCase, read: string, why: string) {
  return {
    error: new Error(`case ${input.id} refused by the rule bet-992: its turn read ${read}, ${why}`),
    row: { case: input.id, event: "scan", result: "refused", policy: "bet-992", path: read },
  };
}

// Catches: a planning case staged though a document its own turn read is a run pasted as JSON
// Lines (an Oh My Pi session's, its messages nested in entries), or refused without the rule
// bet-992 or the document's path on its scan row, or a case staged at all once refused.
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

// Catches: a planning case staged though a document text its own turn read is a run pasted as
// plain-text dialogue, or one refused for a dialogue the record quotes a line of.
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

// Catches: a planning case staged though a document text its own turn read holds a run pasted as
// JSON Lines in a fenced code block after a backtick line indented 4 spaces, indented code to
// CommonMark and no fence, so that line taken for the opening of a fence the real fence closes.
// The control indents that line 3 spaces, a fence whose body holds the real fence's opening and
// the run among its lines, and is staged.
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

/** The name of one of the data platforms of the rule bet-992, and a repository named after it, as
 * a real case's reads held them. They are put together when the row runs, as the planted tokens of
 * these rows are, so the repository's text holds neither. */
const platform = ["Tai", "ga"].join("");
const platformRepository = `binary-equivalence-${platform.toLowerCase()}`;

// Catches: a case refused for naming a data platform of the rule bet-992 in a title or a
// repository's name, or for a record that quotes one line of a transcript, which is no pasted run.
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

// Catches: a planning case staged though a document version its own turn read is not UTF-8 text,
// or refused without its path; and a case where only a follow-up read meets such a version refused,
// staged with the version in the bundle, left off the record, answered by the run from anything
// but REBUILD_NOT_CAPTURED, or logged without withheld, so no run that met it is counted.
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

/** A run pasted as plain-text dialogue, as a comment can hold one. */
const pastedDialogue =
  "Human: Plan the stale reads.\nAssistant: I read the spec first.\nHuman: Go on.\n";

// Catches: a document, or comments, that only a follow-up read of the stage captures and that hold
// a pasted run staged into the bundle or left off the record, a comment's body not read inside a
// comments list or a comment's thread, and a case whose own turn read such comments staged.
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

// Catches: a page of events the stage follows for an issue it reads, whose comment event carries a
// pasted run in its body, staged into the bundle (and so into each run's records) though the rule
// withholds a comment read that holds the same body; left off the record; answered by the run from
// anything but REBUILD_NOT_CAPTURED, or logged without withheld; and a case whose own turn read
// such a page staged.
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

/** The planning case with its agent's writes answered whose real turn also wrote to the owner's
 * issue DEMO-20 and to DEMO-24 (world.wrote), an issue filed in an earlier turn: DEMO-24, under
 * DEMO-2, a root no other key of the case reaches. */
const wroteKase = RebuildCase.parse({
  ...answeredKase,
  id: "wrote-case",
  world: { ...answeredKase.world, wrote: ["DEMO-20", "DEMO-24"] },
});

/** The answers at the case's time of the reads of the issues wroteKase's turn wrote to that the
 * planning world does not hold: DEMO-24, with its spec, its comments `comments` and its root
 * DEMO-2. */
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

/** Each read of wroteKase's capture, in the order the stage makes them: the planning case's
 * (planningReads), and among them, round by round as the answers name them, the reads of DEMO-24
 * and of its root DEMO-2. */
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

// Catches: an issue a planning case's turn wrote to left out of the stage's capture, so the
// owner's upload to it meets REBUILD_NOT_CAPTURED on the documents list the CLI reads first and
// sends no write; a read the stage makes of a planned issue left out for it (the issue, its
// documents list, a document's text, its comments, its events, an ancestor's issue, comments,
// events and documents list), or made on another token than the cut's; such a read kept out of
// the rule bet-992's withholding; a case that names none capturing other reads than before; or
// world.wrote taken with a key of world.filed, with a key twice, or at a moment other than
// planning.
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

  // The case naming no issue its turn wrote to captures the planning case's reads alone, and the
  // same upload meets REBUILD_NOT_CAPTURED and sends no write.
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

/** A retro's end after the planning case's time. */
const afterTheCut = "2026-01-02T00:00:00Z";

// Catches: the plans read served with a rating a retro gave after the case's time, or with a
// member of an issue whose runs ended after it (its fixes, its plan), its record naming none of
// them; and an issue that held neither a plan nor a rating at the case's time still listed and
// counted in `total`.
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

// Catches: an owner started in a checkout under a directory that holds a `.omp`, as a checkout
// under a TMPDIR in the operator's home is under its ~/.omp, whose plugins Oh My Pi would load.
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

// Catches: a case without world.scan run through the credentials form, which passes a customer's
// name, rather than through the public check, the default scan, or its refusal row given rules.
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

/** The go build of cmd/legion in packages/daemon: the whole binary, from the build cache ci.yaml's
 * test-x86_64 leg restores (its go-daemon cache) or from none. In an issue pod, with two jobs, it
 * took 9.6 s from a cache a test build of cmd/legion had warmed, and that test build, from an empty
 * cache, 3 minutes; 10 minutes is past both, as daemon-standin.test.ts's GO_BOUND is for the rig's
 * `go run`. Under //packages/pi-legion:bun_test no row runs it: the target names the legion Bazel
 * builds from this checkout as LEGION_TEST_LEGION. */
const LEGION_BUILD: Wait = { part: "the go build of cmd/legion", boundMs: 600_000 };
const withGo = hostGate({ programs: ["go"] });

// The stand-in above answers as the credentials form answers; these rows hold that to the form of
// a legion built from this checkout, once for the file: the one LEGION_TEST_LEGION names
// (`prebuiltProgram`), else one built here. Their names hold no "rebuild", so a run that selects
// the stage's rows by that word builds no binary.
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
  }, rowLimit(LEGION_BUILD));

  // Catches: the stage reading the real credentials form otherwise than the form answers: a
  // planted token's case staged, or refused without the id of gitleaks' rule github-pat, or a
  // customer's name in prose refused.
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

  // Catches: the stage reading the ids of the rules that matched from the report's lines, which
  // stop at 40, so that a rule matched only past them is missing from the scan row; and a bare
  // Dispatch agent token in prose passed.
  test("answers the stage's credentials scan past 40 findings with the id of each rule that matched", async () => {
    // A Dispatch agent token of the shape Dispatch writes one, `dsp_` and 43 URL-safe base64
    // characters: a hash's, fixed, so that no draw decides what the scan reads.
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

  // Catches: a Dispatch act's token id in a captured read refused by the real form, which the
  // stage's scan feeds the read's text whole and then each quoted part of it on a line of its own
  // (credential-scans.ts scanString), where gitleaks' generic-api-key reads the member's name, its
  // colon and the UUID across three lines as a key and its secret; or a real-looking secret in a
  // member beside the token id staged with it.
  test("answers the stage's credentials scan: an act's token id in a captured read staged, a secret beside it refused by generic-api-key", async () => {
    // A token id in the canonical UUID form, from a hash. The Shannon entropy of its 36 characters
    // is 3.77 bits, above generic-api-key's bound of 3.5 (gitleaks v8.30.1), so the rule matches
    // it and only the allowlist of an act's token id stages it: the row holds with that allowlist
    // and fails without it, which a token id below the bound would not tell apart.
    const tokenId = createHash("sha256")
      .update("a token id the rebuild tests plant")
      .digest("hex")
      .slice(0, 32)
      .replace(/^(.{8})(.{4})(.{4})(.{4})/, "$1-$2-$3-$4-");
    // The secret beside it: the sha1 of "planted-43", 40 hexadecimal digits whose characters have a
    // Shannon entropy of 3.89 bits, above generic-api-key's bound of 3.5, so the rule refuses it
    // and the case is not staged, which a secret below the bound, one the rule matches no part of,
    // would not show.
    const plantedSecret = createHash("sha1").update("planted-43").digest("hex");
    // Each read but the issue's is answered with a comment whose author acted under a personal
    // token, as Dispatch names that token's id in the author's `act`.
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

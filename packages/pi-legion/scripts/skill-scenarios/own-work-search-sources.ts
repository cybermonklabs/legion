import { createHash, randomUUID } from "node:crypto";
import {
  access,
  appendFile,
  link,
  mkdir,
  mkdtemp,
  readFile,
  rm,
  writeFile,
} from "node:fs/promises";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import { RECORD_HEAD } from "@legion/pi-shared/handoff-record";
import type { z } from "zod";
import {
  basename,
  detachedExpansions,
  SHELL_ASSIGNMENT,
  type ShellScript,
  scanShell,
  shellRuns,
  UNKNOWN_WORD,
} from "./controller-shell-scan";
import { parseGhApi } from "./gh-api";
import {
  type CaptureWindow,
  type DiscoveryProgress,
  discoveryBatchBytes,
  discoveryBatchQuery,
  discoveryLimits,
  discoverySizingQuery,
  incompleteCauses,
  retentionDays,
  type StoreRead,
  type WriteCandidate,
  type WriteDiscovery,
  windowCovered,
  writeCandidatesQuery,
} from "./own-work-search-discovery";
import { chunkDiscoveryStatement, discoverChunkedFile } from "./own-work-search-discovery-chunks";
import { type Finding, repository, type Step, uuid } from "./own-work-search-model";
import {
  readSessionStore,
  readSessionStoreSnapshot,
  type SessionStoreEnvironment,
  SessionStoreFailure,
  type SessionStoreVariable,
  sessionStoreEnvironment,
  sessionStoreLines,
  sessionStoreServiceName,
} from "./rebuild";
import type { GhRoute } from "./scored-runs-contracts";

export type Pull = {
  number: number;
  html_url: string;
  updated_at: string;
  created_at: string;
  head: { ref: string; sha: string };
  base: { ref: string; sha: string };
};
export type Review = {
  id: number;
  html_url: string;
  body: string | null;
  state: string;
  commit_id: string;
  submitted_at: string | null;
  user: { login: string };
};
export type Comment = {
  id: number;
  node_id: string;
  pull_request_review_id: number;
  created_at: string;
  updated_at: string;
  commit_id?: string;
  original_commit_id: string;
  path: string;
  position?: number | null;
  original_position?: number | null;
  line: number | null;
  original_line: number | null;
  start_line?: number | null;
  original_start_line?: number | null;
  side?: string;
  start_side?: string | null;
  user: { login: string };
  body: string;
};
export type IssueComment = {
  id: number;
  node_id: string;
  created_at: string;
  updated_at: string;
  body: string;
  user: { login: string } | null;
  html_url: string;
};
export type StepTask = { task: string; planned?: { name: string }[]; steps: Step[] };
type Commit = { sha: string; commit: { message: string } };
export type Compare = { total_commits: number; commits: Commit[]; files?: { filename: string }[] };
type SessionStores = {
  services: string[];
  env: SessionStoreEnvironment;
};

export function sessionStores(env: NodeJS.ProcessEnv): SessionStores {
  const services = env.OWN_WORK_SESSION_STORES?.trim().split(/\s*,\s*/) ?? [];
  if (!services.length || services.some((service) => !sessionStoreServiceName.test(service)))
    throw new Error("OWN_WORK_SESSION_STORES must name comma-separated libpq services");
  return { services: [...new Set(services)], env: sessionStoreEnvironment(env) };
}

const sessionPathsQuery = `SELECT to_json(path) FROM public.omp_session_files
WHERE right(path, length(:'session_suffix')) = :'session_suffix' ORDER BY path;`;
const sessionRowsQuery = `SELECT to_json(content) FROM (
  SELECT -1::bigint AS start_offset, content FROM public.omp_session_files WHERE path = :'session_path'
  UNION ALL
  SELECT start_offset, content FROM public.omp_session_files_parts WHERE path = :'session_path'
) AS transcript ORDER BY start_offset;`;
type BodyEdit = { editedAt: string; diff: string | null };
type ReviewEdit = { id: string; databaseId: number; lastEditedAt: string | null };
type EditNodes = { userContentEdits?: { nodes: BodyEdit[] } };
type GraphQLPage<T> = { errors?: { type?: string; message?: string }[]; data?: T };
/** A review thread as GitHub gives it now, with the ids of its first hundred comments. Its id, path
 * and original placement never change; `line`, `startLine`, `isOutdated` and `isResolved` do. */
export type ReviewThread = {
  id: string;
  isOutdated: boolean;
  path: string;
  line: number | null;
  startLine: number | null;
  originalLine: number | null;
  originalStartLine: number | null;
  diffSide: string;
  startDiffSide: string | null;
  subjectType: string;
  comments: { nodes: { databaseId: number }[] };
};
const [repositoryOwner, repositoryName] = repository.split("/");
const repositoryArguments = `owner:"${repositoryOwner}",name:"${repositoryName}"`;

/** The revision in force at the cut: the newest edit on or before it. */
function revisionAt(edits: BodyEdit[], at: string) {
  const cut = Date.parse(at);
  return edits
    .toSorted((a, b) => Date.parse(a.editedAt) - Date.parse(b.editedAt))
    .findLast((edit) => Date.parse(edit.editedAt) <= cut);
}

// GitHub includes the creation body as the oldest revision in UserContentEdit.diff.
export function pullBodyAt(current: string, edits: BodyEdit[], at: string): string | undefined {
  if (edits.length === 0) return current;
  return revisionAt(edits, at)?.diff ?? undefined;
}

/** A comment's or review's body at the cut, with the time of the edit that wrote it; undefined
 * where the history holds no whole revision on or before the cut. */
export function commentAt(edits: BodyEdit[], at: string) {
  const revision = revisionAt(edits, at);
  return typeof revision?.diff === "string"
    ? { body: revision.diff, editedAt: revision.editedAt }
    : undefined;
}

export class ReadFailure extends Error {
  constructor(
    read: readonly string[],
    code: number,
    readonly stderr: string
  ) {
    super(`${read.map((word) => JSON.stringify(word)).join(" ")}: exit ${code}: ${stderr.trim()}`);
  }
}

class GraphQLRateLimit extends Error {}
/** GitHub's GraphQL errors, or an answer without the connection a read asked for. */
export class GitHubGraphQLFailure extends Error {}

type CommandOptions = { stdin?: string; cwd?: string };
const readBackoffMs = [5_000, 15_000, 45_000, 90_000, 180_000];
const rateLimit = /\b(?:RATE_LIMIT(?:ED)?|rate limit)\b/i;
export const githubStreamReset =
  /\bstream error: stream ID \d+;\s*(?:CANCEL|INTERNAL_ERROR)\b[^\r\n]*\breceived from peer\b/i;

function transientRead(diagnostic: string) {
  if (githubStreamReset.test(diagnostic)) return true;
  const status = /\b(?:HTTP(?: status)?|status(?: code)?|answered)\s*:?\s*(\d{3})\b/i.exec(
    diagnostic
  )?.[1];
  if (status) {
    return /^(?:408|429|5\d\d)$/.test(status) || (status === "403" && rateLimit.test(diagnostic));
  }
  return (
    rateLimit.test(diagnostic) ||
    /^(?:BROKER_TOKEN_RATE_LIMITED|OVERLOADED|EDIT_QUEUE_FULL|DATABASE_BUSY|REQUEST_TIMEOUT|SEARCH_BUSY|INTERNAL|BROKER_UNAVAILABLE|UPSTREAM_UNREACHABLE|GITHUB_UNREADABLE):/.test(
      diagnostic.trimStart()
    ) ||
    /\b(?:ECONNRESET|ECONNREFUSED|ETIMEDOUT|EAI_AGAIN|connection (?:reset|refused|lost|to server was lost)|server closed the connection unexpectedly|could not receive data from server|(?:i\/o|TLS handshake|connection) timeout|timed out|socket hang up|temporary failure in name resolution|unexpected end of JSON input|unexpected EOF)\b/i.test(
      diagnostic
    )
  );
}

function advertisedRetryMs(diagnostic: string) {
  const header = /^Retry-After:\s*([^\r\n]+)/im.exec(diagnostic)?.[1]?.trim();
  if (header) {
    const ms = /^\d+$/.test(header) ? Number(header) * 1000 : Date.parse(header) - Date.now();
    if (Number.isFinite(ms) && ms > 0) return ms;
  }
  const seconds = /\b(?:wait|waiting the) (\d+(?:\.\d+)?) s (?:it asks for )?\(Retry-After\)/i.exec(
    diagnostic
  )?.[1];
  if (seconds) return Number(seconds) * 1000;
  if (/^X-RateLimit-Remaining:\s*0\s*$/im.test(diagnostic)) {
    const reset = /^X-RateLimit-Reset:\s*(\d+)\b/im.exec(diagnostic)?.[1];
    if (reset) return Math.max(0, Number(reset) * 1000 - Date.now());
  }
  return 0;
}

const parseJson = (s: string): unknown => JSON.parse(s);
// The discovery statement and its limits, by hash: a change of either is another read.
const discoveryStatement = createHash("sha256")
  .update(
    JSON.stringify({
      query: writeCandidatesQuery,
      batching: discoveryBatchQuery.toString(),
      sizing: discoverySizingQuery,
      chunks: chunkDiscoveryStatement,
      batchBytes: discoveryBatchBytes,
      limits: discoveryLimits,
      isolation: "repeatable-read/framed-v1",
    })
  )
  .digest("hex");

type GitHubOptions = { headers?: string[] };
export class Sources {
  private readonly writeDiscoveries = new Map<string, Promise<WriteDiscovery>>();
  private discoveryPreparation = Promise.resolve();
  constructor(
    private readonly dir: string,
    private readonly stores: SessionStores,
    private readonly sleep: (ms: number) => Promise<void> = Bun.sleep
  ) {}

  private cacheFile(key: string) {
    return path.join(
      this.dir,
      "read-cache",
      `${createHash("sha256").update(key).digest("hex")}.json`
    );
  }

  // Historical source answers can span more days than fit in memory. Capture each once in
  // this run's private scratch directory rather than fetching it again after eviction.
  private async cached<T>(key: string, load: () => Promise<T>): Promise<T> {
    const cache = path.join(this.dir, "read-cache");
    const file = this.cacheFile(key);
    const name = path.basename(file, ".json");
    const kept = async () => {
      // This run wrote the file, as `{ value }`.
      const cached = parseJson(await readFile(file, "utf8")) as { value: T };
      return cached.value;
    };
    try {
      return await kept();
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }
    const value = await load();
    await mkdir(cache, { recursive: true, mode: 0o700 });
    // The file appears whole, linked from a finished draft: no reader sees half of it.
    const draft = path.join(cache, `${name}.${randomUUID()}.draft`);
    await writeFile(draft, JSON.stringify({ value }), { mode: 0o600, flag: "wx" });
    try {
      await link(draft, file);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
      // Another load of this key missed too and wrote first. The first value written wins, so
      // a key has one value in a run.
      return kept();
    } finally {
      await rm(draft);
    }
    return value;
  }

  async command(args: string[], options: CommandOptions = {}) {
    const proc = Bun.spawn(args, {
      cwd: options.cwd,
      stdin: options.stdin === undefined ? "ignore" : new Blob([options.stdin]),
      stdout: "pipe",
      stderr: "pipe",
    });
    const [out, err, code] = await Promise.all([
      new Response(proc.stdout).text(),
      new Response(proc.stderr).text(),
      proc.exited,
    ]);
    await this.log(args, options, code, err);
    if (code !== 0) throw new ReadFailure(args, code, err || out.slice(0, 300));
    return out;
  }

  private async log(args: string[], options: CommandOptions, code: number, err: string) {
    await appendFile(
      path.join(this.dir, "queries.jsonl"),
      `${JSON.stringify({
        utc: new Date().toISOString(),
        args,
        ...options,
        code,
        ...(err && { stderr: err.trim() }),
      })}\n`,
      { mode: 0o600 }
    );
  }

  private async retryRead<T>(read: () => Promise<T>, rateLimitResource?: "graphql"): Promise<T> {
    for (let retry = 0; ; retry++) {
      try {
        return await read();
      } catch (error) {
        const backoff = readBackoffMs[retry];
        const diagnostic =
          error instanceof ReadFailure ||
          (error instanceof SessionStoreFailure && error.status === 2)
            ? error.stderr
            : error instanceof GraphQLRateLimit
              ? error.message
              : undefined;
        if (backoff === undefined || !diagnostic || !transientRead(diagnostic)) throw error;
        let advertised = advertisedRetryMs(diagnostic);
        if (
          rateLimitResource &&
          !advertised &&
          rateLimit.test(diagnostic) &&
          !/secondary rate limit/i.test(diagnostic)
        ) {
          const usage = parseJson(await this.readCommand(["gh", "api", "rate_limit"])) as {
            resources?: { graphql?: { reset?: number } };
          };
          const reset = usage.resources?.[rateLimitResource]?.reset ?? 0;
          advertised = Math.max(60_000, reset * 1000 - Date.now() + 1000);
        }
        await this.sleep(Math.max(backoff, advertised));
      }
    }
  }

  private readCommand(args: string[], options?: CommandOptions) {
    return this.retryRead(() => this.command(args, options));
  }

  async gh<T>(route: string): Promise<T> {
    return parseJson(await this.githubRead(route)) as T;
  }

  githubRead(route: string, options: GitHubOptions = {}) {
    return this.readCommand([
      "gh",
      "api",
      ...(options.headers?.flatMap((header) => ["-H", header]) ?? []),
      /^\/?repos\//.test(route) ? route.replace(/^\//, "") : `repos/${repository}/${route}`,
    ]);
  }

  async compare(range: string): Promise<Compare> {
    const pages = await this.githubObjectPages<Compare>(`compare/${range}?per_page=100`);
    const first = pages[0];
    if (!first) throw new Error("GitHub compare returned no pages");
    return {
      total_commits: first.total_commits,
      commits: pages.flatMap((page) =>
        page.commits.map(({ sha, commit: { message } }) => ({ sha, commit: { message } }))
      ),
      files: first.files?.map(({ filename }) => ({ filename })),
    };
  }

  /** Every node of a GraphQL query's one connection, which pages by `$endCursor`. */
  private graphqlNodes<D, T>(
    variables: string[],
    query: string,
    nodes: (data: D | undefined) => T[] | undefined,
    missing: string
  ): Promise<T[]> {
    return this.retryRead(async () => {
      const pages = parseJson(
        await this.command([
          "gh",
          "api",
          "graphql",
          "--paginate",
          "--slurp",
          ...variables,
          "-f",
          `query=${query}`,
        ])
      ) as GraphQLPage<D>[];
      return pages.flatMap((page) => {
        if (page.errors?.length) {
          const message = page.errors.map((error) => `${error.type}: ${error.message}`).join("; ");
          throw rateLimit.test(message)
            ? new GraphQLRateLimit(message)
            : new GitHubGraphQLFailure(message);
        }
        const found = nodes(page.data);
        if (!found) throw new GitHubGraphQLFailure(`GitHub did not supply ${missing}`);
        return found;
      });
    }, "graphql");
  }

  bodyEdits(number: number): Promise<BodyEdit[]> {
    return this.cached(`body-edits:${number}`, () =>
      this.graphqlNodes<{ repository?: { pullRequest?: EditNodes } }, BodyEdit>(
        ["-F", `number=${number}`],
        `query($number:Int!,$endCursor:String){repository(${repositoryArguments}){pullRequest(number:$number){userContentEdits(first:100,after:$endCursor){nodes{editedAt diff} pageInfo{hasNextPage endCursor}}}}}`,
        (data) => data?.repository?.pullRequest?.userContentEdits?.nodes,
        `body edit history for PR ${number}`
      )
    );
  }

  /** When each review of the pull request was last edited, which GitHub's REST reviews omit. */
  reviewEdits(number: number): Promise<ReviewEdit[]> {
    return this.cached(`review-edits:${number}`, () =>
      this.graphqlNodes<
        { repository?: { pullRequest?: { reviews?: { nodes: ReviewEdit[] } } } },
        ReviewEdit
      >(
        ["-F", `number=${number}`],
        `query($number:Int!,$endCursor:String){repository(${repositoryArguments}){pullRequest(number:$number){reviews(first:100,after:$endCursor){nodes{id databaseId lastEditedAt} pageInfo{hasNextPage endCursor}}}}}`,
        (data) => data?.repository?.pullRequest?.reviews?.nodes,
        `the review edit times of PR ${number}`
      )
    );
  }

  /** The edit history of a comment or a review, by its GraphQL node ID. */
  commentEdits(node: string): Promise<BodyEdit[]> {
    return this.cached(`comment-edits:${node}`, () =>
      this.graphqlNodes<{ node?: EditNodes | null }, BodyEdit>(
        ["-f", `id=${node}`],
        "query($id:ID!,$endCursor:String){node(id:$id){... on Comment{userContentEdits(first:100,after:$endCursor){nodes{editedAt diff} pageInfo{hasNextPage endCursor}}}}}",
        (data) => data?.node?.userContentEdits?.nodes,
        `the edit history of ${node}`
      )
    );
  }

  /** Every review thread of the pull request, as GitHub gives it now. */
  reviewThreads(number: number): Promise<ReviewThread[]> {
    return this.cached(`review-threads:${number}`, () =>
      this.graphqlNodes<
        { repository?: { pullRequest?: { reviewThreads?: { nodes: ReviewThread[] } } } },
        ReviewThread
      >(
        ["-F", `number=${number}`],
        `query($number:Int!,$endCursor:String){repository(${repositoryArguments}){pullRequest(number:$number){reviewThreads(first:100,after:$endCursor){nodes{id isOutdated path line startLine originalLine originalStartLine diffSide startDiffSide subjectType comments(first:100){nodes{databaseId}}} pageInfo{hasNextPage endCursor}}}}}`,
        (data) => data?.repository?.pullRequest?.reviewThreads?.nodes,
        `the review threads of PR ${number}`
      )
    );
  }

  /** The items of every page in one list, from the cached raw pages. */
  async githubPages<T>(route: string): Promise<T[]> {
    return (await this.githubObjectPages<T[]>(route)).flat();
  }

  async githubObjectPages<T>(route: string): Promise<T[]> {
    // A second case build must not re-read a page after SearchIndex's bounded memory cache evicts
    // it. Keep the original wire shape on disk, as the edit histories are.
    return this.cached(`github-object-pages:${route}`, async () => {
      const raw = await this.readCommand([
        "gh",
        "api",
        "--paginate",
        "--slurp",
        /^\/?repos\//.test(route) ? route.replace(/^\//, "") : `repos/${repository}/${route}`,
      ]);
      return parseJson(raw) as T[];
    });
  }

  async dispatch<T>(route: string): Promise<T> {
    return parseJson(await this.readCommand(["dispatch", "api", "--path", route])) as T;
  }

  async steps(issue: string): Promise<StepTask[] | undefined> {
    return this.cached(`steps:${issue}`, () => this.readSteps(issue));
  }

  private async readSteps(issue: string): Promise<StepTask[] | undefined> {
    try {
      const { tasks } = await this.dispatch<{ tasks: StepTask[] }>(`/api/v1/issues/${issue}/steps`);
      return tasks.map(({ task, planned, steps }) => ({
        task,
        planned,
        steps: steps.map(
          ({ id, issue, step, role, type, session, started_at, ended_at, start_commit }) => ({
            id,
            issue,
            step,
            role,
            type,
            session,
            started_at,
            ended_at,
            start_commit,
          })
        ),
      }));
    } catch (error) {
      if (error instanceof ReadFailure && /NOT_FOUND|HTTP 404/.test(error.stderr)) return undefined;
      throw error;
    }
  }

  async session(id: string): Promise<Transcript | undefined> {
    if (!uuid.test(id)) throw new Error("Invalid session ID in Dispatch step or review footer");
    return this.cached(`session:${id}`, () => this.readSession(id));
  }

  private async readSession(id: string): Promise<Transcript | undefined> {
    const { services, env } = this.stores;
    for (const service of services) {
      const rows = (
        await this.sessionQuery(
          service,
          "session_suffix",
          `_${id}.jsonl`,
          sessionPathsQuery,
          env,
          (stdout) => new Response(stdout).text()
        )
      )
        .trim()
        .split("\n")
        .filter(Boolean)
        .map((line) => parseJson(line) as string);
      if (!rows.length) continue;
      if (rows.length !== 1 || !rows[0])
        throw new Error(`Non-unique transcript paths for session ${id}`);
      const sessionPath = rows[0];
      const turns = await this.sessionQuery(
        service,
        "session_path",
        sessionPath,
        sessionRowsQuery,
        env,
        (stdout) => sessionRows(stdout, id)
      );
      if (turns) return { path: sessionPath, turns };
    }
    return undefined;
  }

  private discoveryKey(window: CaptureWindow) {
    return `write-candidates:${JSON.stringify({
      window,
      services: this.stores.services,
      serviceFile: this.stores.env.PGSERVICEFILE,
      statement: discoveryStatement,
    })}`;
  }

  /** Prepare collected windows without keeping their answers in memory. Stores run sequentially;
   * each has one snapshot, byte-sized path ranges and privately staged per-window candidate rows.
   * A failed range invalidates every window of that store, including already staged answers. */
  prepareRecordedWrites(windows: readonly CaptureWindow[]): Promise<void> {
    const unique = [
      ...new Map(windows.map((window) => [this.discoveryKey(window), window])).values(),
    ];
    const prepare = this.discoveryPreparation.then(async () => {
      const missing: CaptureWindow[] = [];
      for (const window of unique) {
        try {
          await access(this.cacheFile(this.discoveryKey(window)));
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
          missing.push(window);
        }
      }
      if (!missing.length) return;
      const cache = path.join(this.dir, "read-cache");
      await mkdir(cache, { recursive: true, mode: 0o700 });
      const draft = await mkdtemp(path.join(cache, "discovery."));
      try {
        for (const [storeId, store] of this.stores.services.entries())
          await this.discoverStore(store, storeId, missing, draft);
        // Only after every store's transaction ended can any answer become a cache entry.
        // Load and publish one window at a time: no windows-times-8-MiB Bun buffer.
        for (const [id, window] of missing.entries()) {
          await this.cached(this.discoveryKey(window), async (): Promise<WriteDiscovery> => {
            const reads: StoreRead[] = [];
            const candidates: WriteCandidate[] = [];
            for (const [storeId] of this.stores.services.entries()) {
              const prefix = path.join(draft, `${storeId}.${id}`);
              const read = JSON.parse(await readFile(`${prefix}.receipt`, "utf8")) as StoreRead;
              reads.push(read);
              if (
                read.causes?.includes("store-read-failed") ||
                read.causes?.includes("answer-unreadable")
              )
                continue;
              for await (const line of sessionStoreLines(Bun.file(`${prefix}.rows`).stream()))
                candidates.push(JSON.parse(line) as WriteCandidate);
            }
            return {
              source: "configured-session-store-corpus",
              covered: reads.length > 0 && reads.every(({ covered }) => covered),
              reads,
              candidates,
            };
          });
        }
      } finally {
        await rm(draft, { recursive: true });
      }
    });
    // An unexpected filesystem error must not strand all future preparations.
    this.discoveryPreparation = prepare.catch(() => {});
    return prepare;
  }

  private async discoverStore(
    store: string,
    storeId: number,
    windows: readonly CaptureWindow[],
    draft: string
  ) {
    const progress: DiscoveryProgress[] = windows.map((window, id) => ({
      ...window,
      id,
      count: 0,
      bytes: 0,
      answered: 0,
    }));
    const prefix = (id: number) => path.join(draft, `${storeId}.${id}`);
    for (const { id } of progress) await writeFile(`${prefix(id)}.rows`, "", { mode: 0o600 });
    let readAt: string | undefined;
    let unreadableLines = 0;
    let patchedCalls = 0;
    let failure: "store-read-failed" | "answer-unreadable" | undefined;
    const ranges = path.join(draft, `${storeId}.ranges`);
    await writeFile(ranges, "", { mode: 0o600 });
    try {
      await readSessionStoreSnapshot(store, this.stores.env, async (select) => {
        let lower: string | null = null;
        let bytes = 0;
        let files = 0;
        let largePath: string | null = null;
        await select(discoverySizingQuery, async (line) => {
          const row = JSON.parse(line);
          if (row.kind === "snapshot" && typeof row.readAt === "string" && !readAt) {
            readAt = row.readAt;
          } else if (row.kind === "file" && typeof row.path === "string") {
            const size =
              Number.isSafeInteger(row.bytes) && row.bytes >= 0 ? row.bytes : discoveryBatchBytes;
            // A range with an oversized file holds that file alone, whatever sizes the rest report.
            const oversized = size >= discoveryBatchBytes;
            if (files && (largePath !== null || oversized || bytes + size > discoveryBatchBytes)) {
              await appendFile(ranges, `${JSON.stringify([lower, row.path, largePath])}\n`);
              lower = row.path;
              bytes = 0;
              files = 0;
              largePath = null;
            }
            bytes += size;
            files++;
            if (oversized) largePath = row.path;
          } else throw new SyntaxError("Unreadable discovery sizing row");
        });
        if (!readAt) throw new SyntaxError("Missing discovery snapshot");
        // Even an empty sizing result covers the entire path domain.
        await appendFile(ranges, `${JSON.stringify([lower, null, largePath])}\n`);
        for await (const line of sessionStoreLines(Bun.file(ranges).stream())) {
          const [from, until, oversized] = JSON.parse(line) as [
            string | null,
            string | null,
            string | null,
          ];
          const seen = new Set<number>();
          const received = new Map<number, number>();
          let batchUnreadable: number | undefined;
          let batchPatched: number | undefined;
          const consume = async (line: string) => {
            const row = JSON.parse(line);
            const state = progress[row.window];
            if (!state || seen.has(state.id)) throw new SyntaxError("Unexpected discovery frame");
            if (row.kind === "candidate") {
              if (
                !row.item ||
                typeof row.item.path !== "string" ||
                (received.get(state.id) ?? 0) + state.answered >= discoveryLimits.maxCandidates
              )
                throw new SyntaxError("Unreadable discovery candidate");
              await appendFile(`${prefix(state.id)}.rows`, `${JSON.stringify(row.item)}\n`);
              received.set(state.id, (received.get(state.id) ?? 0) + 1);
            } else if (row.kind === "summary") {
              for (const key of ["count", "bytes", "answered", "unreadableLines", "patchedCalls"])
                if (!Number.isSafeInteger(row[key]) || row[key] < 0)
                  throw new SyntaxError("Unreadable discovery summary");
              if (
                row.count < state.count ||
                row.count > discoveryLimits.maxCandidates + 1 ||
                row.bytes < state.bytes ||
                row.answered !== state.answered + (received.get(state.id) ?? 0) ||
                (batchUnreadable !== undefined && batchUnreadable !== row.unreadableLines) ||
                (batchPatched !== undefined && batchPatched !== row.patchedCalls)
              )
                throw new SyntaxError("Inconsistent discovery summary");
              Object.assign(state, { count: row.count, bytes: row.bytes, answered: row.answered });
              batchUnreadable = row.unreadableLines;
              batchPatched = row.patchedCalls;
              seen.add(state.id);
            } else throw new SyntaxError("Unknown discovery frame");
          };
          if (oversized) await discoverChunkedFile(select, oversized, progress, draft, consume);
          else await select(discoveryBatchQuery(progress, from, until), consume);
          if (seen.size !== progress.length) throw new SyntaxError("Missing discovery summary");
          unreadableLines += batchUnreadable ?? 0;
          patchedCalls += batchPatched ?? 0;
        }
      });
      await this.log(["psql", `service=${store}`, "recorded-write-snapshot"], {}, 0, "");
    } catch (error) {
      if (!(error instanceof SessionStoreFailure) && !(error instanceof SyntaxError)) throw error;
      failure = error instanceof SyntaxError ? "answer-unreadable" : "store-read-failed";
      await this.log(
        ["psql", `service=${store}`, "recorded-write-snapshot"],
        {},
        error instanceof SessionStoreFailure ? error.status : 1,
        String(error)
      );
    }
    for (const state of progress) {
      const causes = failure
        ? [failure]
        : incompleteCauses({
            readAt,
            candidates: [],
            unreadableLines,
            patchedCalls,
            candidateCap: state.count > discoveryLimits.maxCandidates,
            answerSizeCap: state.answered < Math.min(state.count, discoveryLimits.maxCandidates),
          });
      const read: StoreRead = {
        store,
        window: windows[state.id]!,
        ...(readAt && { readAt }),
        retentionDays,
        complete: !causes.length,
        ...(causes.length && { causes }),
        covered: !causes.length && readAt !== undefined && windowCovered(state, readAt),
      };
      await writeFile(`${prefix(state.id)}.receipt`, JSON.stringify(read), { mode: 0o600 });
    }
  }

  /** Direct callers use the very same complete batched snapshot machinery as prepared records.
   * Only pending answers stay in memory; the first finished answer and its readAt live on disk. */
  async recordedWrites(window: CaptureWindow): Promise<WriteDiscovery> {
    const key = this.discoveryKey(window);
    const pending = this.writeDiscoveries.get(key);
    if (pending) return pending;
    const discovery = (async () => {
      await this.prepareRecordedWrites([window]);
      const kept = JSON.parse(await readFile(this.cacheFile(key), "utf8")) as {
        value: WriteDiscovery;
      };
      return kept.value;
    })();
    this.writeDiscoveries.set(key, discovery);
    try {
      return await discovery;
    } finally {
      this.writeDiscoveries.delete(key);
    }
  }

  private async sessionQuery<T>(
    service: string,
    parameter: SessionStoreVariable,
    value: string,
    query: string,
    env: SessionStoreEnvironment,
    consume: (stdout: ReadableStream<Uint8Array>) => Promise<T>
  ): Promise<T> {
    const args = ["psql", `service=${service}`, `${parameter}=${value}`];
    return this.retryRead(async () => {
      let result: T;
      try {
        result = await readSessionStore(service, parameter, value, query, env, consume);
      } catch (error) {
        const code = error instanceof SessionStoreFailure ? error.status : 1;
        await this.log(args, { stdin: query }, code, String(error));
        throw error;
      }
      await this.log(args, { stdin: query }, 0, "");
      return result;
    });
  }
}

async function sessionRows(stdout: ReadableStream<Uint8Array>, id: string) {
  const projection = new TranscriptProjection();
  const decoder = new TextDecoder();
  let row = "";
  let entry = "";
  let seen = false;
  function consumeRow(line: string) {
    if (!line) return;
    const content = parseJson(line) as string;
    if (content.trim()) seen = true;
    let start = 0;
    for (let end = content.indexOf("\n"); end !== -1; end = content.indexOf("\n", start)) {
      projection.append(entry + content.slice(start, end));
      entry = "";
      start = end + 1;
    }
    entry += content.slice(start);
  }
  for await (const bytes of stdout) {
    const chunk = decoder.decode(bytes, { stream: true });
    let start = 0;
    for (let end = chunk.indexOf("\n"); end !== -1; end = chunk.indexOf("\n", start)) {
      consumeRow(row + chunk.slice(start, end));
      row = "";
      start = end + 1;
    }
    row += chunk.slice(start);
  }
  consumeRow(row + decoder.decode());
  projection.append(entry);
  return seen ? projection.turns(id) : undefined;
}

type Part = { type?: string; id?: string; text?: string; name?: string; arguments?: unknown };
type Entry = {
  type?: string;
  id?: string;
  parentId?: string | null;
  timestamp?: string;
  customType?: string;
  content?: unknown;
  data?: {
    results?: { entryId: string; notice: string; prunedAt: string }[];
    patches?: {
      entryId: string;
      entry?: Record<string, unknown>;
      message?: Record<string, unknown>;
    }[];
  };
  message?: {
    role?: string;
    toolCallId?: string;
    isError?: boolean;
    stopReason?: string;
    content?: string | Part[];
    prunedAt?: string;
  };
};
export type Turn = { at: string; entry: string; text: string; commands: Call[] };
/** A GitHub call of a turn, with its output where its result was kept, and `failed` where the
 * call's result was an error. */
type Call = {
  command: string;
  at: string;
  outputAt?: string;
  output?: string;
  failed?: true;
  error?: string;
};
export type Transcript = { path: string; turns: Turn[] };

function parts(content: unknown): Part[] {
  return Array.isArray(content) ? (content as Part[]) : [];
}
function text(content: unknown): string {
  return typeof content === "string"
    ? content
    : parts(content)
        .flatMap((part) => (part.type === "text" && part.text !== undefined ? [part.text] : []))
        .join("\n");
}

function githubCall(part: Part): part is Part & { id: string; arguments: { command: string } } {
  return (
    part.type === "toolCall" &&
    part.name === "bash" &&
    !!part.id &&
    !!part.arguments &&
    typeof part.arguments === "object" &&
    "command" in part.arguments &&
    typeof part.arguments.command === "string" &&
    !executedGithubSegments(part.arguments.command).next().done
  );
}

// The calls whose outputs the search read before historical reads; a review's turn is found from
// these outputs alone.
const legacyOutput = /\bpr\s+(?:view|review)\b|\/pulls\/|\/branches\/|reviewThreads\b/;

class TranscriptProjection {
  private readonly entries: Entry[] = [];
  private readonly calls = new Set<string>();

  append(line: string) {
    if (!line.trim()) return;
    const entry = parseJson(line) as Entry;
    if (
      entry.type === "session" ||
      entry.type === "custom_message" ||
      entry.message?.role === "user" ||
      (entry.type === "custom" &&
        (entry.customType === "tool_result_prune" || entry.customType === "entry_patch"))
    ) {
      this.entries.push(entry);
    } else if (entry.message?.role === "assistant") {
      const content = parts(entry.message.content).filter(githubCall);
      // githubCall has checked the shell's executed commands, not text that merely mentions gh.
      for (const part of content) this.calls.add(part.id);
      const { role, stopReason } = entry.message;
      this.entries.push({
        id: entry.id,
        timestamp: entry.timestamp,
        message: { role, stopReason, content },
      });
    } else if (
      entry.message?.role === "toolResult" &&
      entry.message.toolCallId &&
      this.calls.has(entry.message.toolCallId)
    ) {
      const { role, toolCallId, isError, prunedAt, content } = entry.message;
      this.entries.push({
        id: entry.id,
        timestamp: entry.timestamp,
        message: { role, toolCallId, isError, prunedAt, content },
      });
    }
  }

  turns(id: string) {
    return projectedTurns(this.entries, id);
  }
}

export function transcriptTurns(bytes: string, id: string): Turn[] {
  const projection = new TranscriptProjection();
  for (const line of bytes.split("\n")) projection.append(line);
  return projection.turns(id);
}

function projectedTurns(entries: Entry[], id: string): Turn[] {
  if (!entries.some((entry) => entry.type === "session" && entry.id === id))
    throw new Error(`No session header names ${id}`);
  const byId = new Map(entries.flatMap((entry) => (entry.id ? [[entry.id, entry] as const] : [])));
  for (const entry of entries) {
    if (entry.type !== "custom" || entry.customType !== "tool_result_prune") continue;
    for (const prune of entry.data?.results ?? []) {
      const result = byId.get(prune.entryId)?.message;
      if (result?.role !== "toolResult") continue;
      result.content = [{ type: "text", text: prune.notice }];
      result.prunedAt = prune.prunedAt;
    }
  }
  for (const entry of entries) {
    if (entry.type !== "custom" || entry.customType !== "entry_patch") continue;
    for (const patch of entry.data?.patches ?? []) {
      const target = byId.get(patch.entryId);
      if (!target) continue;
      if (
        target.type === "custom_message" &&
        (typeof patch.entry?.content === "string" || Array.isArray(patch.entry?.content))
      ) {
        target.content = patch.entry.content;
      }
      if (target.message?.role === "assistant" || target.message?.role === "toolResult") {
        if (Array.isArray(patch.message?.content))
          target.message.content = patch.message.content as Part[];
        if (target.message.role === "toolResult" && typeof patch.message?.prunedAt === "string") {
          target.message.prunedAt = patch.message.prunedAt;
        }
      }
    }
  }
  const turns: Turn[] = [];
  const calls = new Map<string, Call>();
  let current: Turn | undefined;
  let active = false;
  for (const entry of entries) {
    if (!entry.timestamp || !entry.id) continue;
    const message = entry.message;
    if (message?.role === "user" || (!active && entry.type === "custom_message")) {
      const content = text(message?.content ?? entry.content);
      if (!content.trim()) continue;
      current = { at: entry.timestamp, text: content, entry: entry.id, commands: [] };
      turns.push(current);
      active = true;
    } else if (message?.role === "assistant" && current) {
      for (const part of parts(message.content).filter(githubCall)) {
        const command = part.arguments.command;
        const call = { command, at: entry.timestamp };
        calls.set(part.id, call);
        current.commands.push(call);
      }
      if (
        message.stopReason === "stop" ||
        message.stopReason === "error" ||
        message.stopReason === "aborted"
      )
        active = false;
    } else if (message?.role === "toolResult" && message.toolCallId && !message.prunedAt) {
      const call = calls.get(message.toolCallId);
      if (!call) continue;
      call.outputAt = entry.timestamp;
      if (message.isError) {
        call.failed = true;
        call.error = text(message.content);
      } else call.output = text(message.content);
    }
  }
  return turns;
}

const footerMarker = "<!-- legion:";
const footerEnd = "-->";

function legionFooterRange(body: string) {
  // Match the daemon's lastLegionFooter: the final marker wins, even if malformed.
  const start = body.lastIndexOf(footerMarker);
  if (start < 0) return undefined;
  const end = body.indexOf(footerEnd, start + footerMarker.length);
  return end < 0 ? undefined : { start, end };
}

export function reviewBody(body: string) {
  const range = legionFooterRange(body);
  if (!range) return body;
  const after = body.slice(range.end + footerEnd.length);
  return body.slice(0, range.start) + (after.trim() ? after : "");
}

/** GitHub can change commit_id after a newer push. The review footer records the head it read. */
export function reviewFooter(review: Review): { session: string; head: string } | undefined {
  const body = review.body ?? "";
  const range = legionFooterRange(body);
  if (!range) return undefined;
  try {
    const record = parseJson(body.slice(range.start + footerMarker.length, range.end)) as {
      session?: string;
      phase?: string;
      head?: string;
    };
    if (
      record.phase === "review" &&
      record.head &&
      RECORD_HEAD.test(record.head) &&
      record.session &&
      uuid.test(record.session)
    ) {
      return { session: record.session, head: record.head };
    }
  } catch {
    /* A malformed footer does not prove the recorder or the head. */
  }
  return undefined;
}

/** Each `gh` command of a recorded shell command, as its words, in the order the shell runs them:
 * the commands of a command's substitutions before the command. Nothing is expanded or run: each
 * expansion is the scanner's unknown character, and a here-document's lines are input. Only a
 * command named `gh` itself counts: the snapshot projection the record's hashes hold reads these. */
export function* githubSegments(command: string): Generator<string[]> {
  yield* githubCommands(scanShell(command));
}

/** Each `gh` command a recorded shell command certainly runs, as its words from `gh`: by name or
 * path, after known wrappers such as `env` and `timeout`, in code a shell or `eval` runs, in
 * ssh's remote command, or in a here-document fed to a shell. Printed text, an unknown program's
 * arguments and an expanded command are none. */
export function* executedGithubSegments(command: string): Generator<string[]> {
  for (const run of shellRuns(scanShell(command), true)) {
    if (!("argv" in run)) continue;
    const [program, ...rest] = run.argv;
    if (program !== undefined && !program.includes(UNKNOWN_WORD) && basename(program) === "gh")
      yield ["gh", ...rest];
  }
}

/** Whether a recorded shell command's output is its one gh command `argv`'s own: that command is
 * the script's only one, in no pipeline, list, group or background job, runs no command
 * substitution, and sends its stdout nowhere else. Any other output may be replaced, transformed
 * or interleaved, so it is no read of `argv`. */
export function githubOutput(command: string, argv: readonly string[]) {
  const script = scanShell(command);
  const [pipeline] = script.pipelines;
  const [only] = pipeline?.commands ?? [];
  if (
    script.opaque.length ||
    script.expansions.length ||
    script.pipelines.length !== 1 ||
    !pipeline?.unconditional ||
    pipeline.commands.length !== 1 ||
    !only ||
    only.group ||
    only.targets.some(({ stdout }) => stdout)
  )
    return false;
  const substitutions: ShellScript[] = [];
  for (const holder of [...only.words, ...only.targets.map(({ word }) => word), ...only.inputs])
    detachedExpansions(holder, substitutions);
  if (substitutions.length) return false;
  const name = only.words.findIndex(({ raw }) => raw !== "time" && !SHELL_ASSIGNMENT.test(raw));
  return (
    name >= 0 &&
    isDeepStrictEqual(
      only.words.slice(name).map(({ value }) => value),
      argv
    )
  );
}

function* githubCommands(script: ShellScript): Generator<string[]> {
  for (const { commands } of script.pipelines) {
    for (const { words, targets, inputs, group } of commands) {
      const substitutions: ShellScript[] = [];
      // A here-string's substitutions run as well; the scanner reads no here-document's lines.
      for (const holder of [...words, ...targets.map(({ word }) => word), ...inputs])
        detachedExpansions(holder, substitutions);
      for (const substitution of substitutions) yield* githubCommands(substitution);
      // Leading assignments and the reserved word `time` come before the command name.
      const name = words.findIndex(({ raw }) => raw !== "time" && !SHELL_ASSIGNMENT.test(raw));
      if (name >= 0 && words[name]?.value === "gh")
        yield words.slice(name).map(({ value }) => value);
      if (group) yield* githubCommands(group);
    }
  }
  for (const expansion of script.expansions) yield* githubCommands(expansion);
}

export function githubApiRequest(argv: readonly string[]) {
  if (argv[0] !== "gh" || argv[1] !== "api") return undefined;
  const request = parseGhApi(argv.slice(1));
  return "error" in request ? undefined : request;
}

export function githubApiMethod(argv: readonly string[]) {
  const request = githubApiRequest(argv);
  if (request?.endpoint === "graphql" && request.method === "POST" && !request.input) {
    const query = request.fields.findLast(({ key }) => key === "query")?.value;
    if (query && /^(?:query\b|\{)/.test(query.replace(/^(?:[\s,]+|#[^\n]*(?:\n|$))*/, "")))
      return "GET";
  }
  return request?.method;
}

export function githubWrite(argv: readonly string[]) {
  if (argv[1] === "pr")
    return /^(?:review|edit|merge|close|reopen|ready|comment)$/.test(argv[2] ?? "");
  const method = githubApiMethod(argv);
  return method !== undefined && method !== "GET" && method !== "HEAD";
}

export function reviewTurn(turns: readonly Turn[], review: Review, number: number) {
  if (!review.submitted_at) return undefined;
  const submitted = Date.parse(review.submitted_at);
  for (let i = turns.length - 1; i >= 0; i--) {
    const turn = turns[i];
    if (!turn || Date.parse(turn.at) > submitted + 1000) continue;
    if (
      turn.commands.some(({ command, at, output }) => {
        if (Math.abs(Date.parse(at) - submitted) > 120_000) return false;
        const segments = [...executedGithubSegments(command)];
        // New retained outputs do not widen the old URL witness, and printed command text is
        // never executable evidence of a review.
        if (segments.length && legacyOutput.test(command) && output?.includes(review.html_url))
          return true;
        for (const argv of segments) {
          if (argv[1] === "pr" && argv[2] === "review" && argv.includes(String(number)))
            return true;
          const api = githubApiRequest(argv);
          if (
            api?.method === "POST" &&
            new RegExp(`/pulls/${number}/reviews(?:\\?|$)`).test(api.endpoint)
          )
            return true;
        }
        return false;
      })
    )
      return turn;
  }
  return undefined;
}

export function testerTurn(turns: readonly Turn[], step: Step) {
  const start = Date.parse(step.started_at);
  const end = step.ended_at ? Date.parse(step.ended_at) : Number.POSITIVE_INFINITY;
  return turns.find(
    (turn) =>
      Date.parse(turn.at) >= start - 30_000 &&
      Date.parse(turn.at) < end &&
      turn.text.includes(step.issue) &&
      /\bPhase: testing[.]/i.test(turn.text) &&
      !/^(?:envoy:|<system-notice>|\d+ Envoy message)/.test(turn.text)
  );
}

export function findings(comments: readonly Comment[], review: Review, turn: Turn): Finding[] {
  return comments
    .filter(
      (comment) =>
        comment.body.trim() &&
        comment.path &&
        (comment.pull_request_review_id === review.id ||
          (comment.user.login === review.user.login &&
            comment.original_commit_id === review.commit_id &&
            Date.parse(comment.created_at) >= Date.parse(turn.at) &&
            Date.parse(comment.created_at) <= Date.parse(review.submitted_at ?? "")))
    )
    .map((comment) => ({
      path: comment.path,
      ...(comment.original_line || comment.line
        ? { line: (comment.original_line || comment.line) as number }
        : {}),
      text: comment.body,
    }));
}

export type PullSnapshot = {
  view: Record<string, unknown> & { body: string; headRefOid: string };
  routes: z.infer<typeof GhRoute>[];
};

export function outputJson(stdout: string): unknown {
  const trimmed = stdout.trim();
  try {
    return parseJson(trimmed);
  } catch {
    /* bash may append timing and other tool metadata. */
  }
  for (const match of trimmed.matchAll(
    /^(?:\{[^\n]*\}|\[[^\n]*\]|\{[\s\S]*?^}|\[[\s\S]*?^])\s*$/gm
  )) {
    try {
      return parseJson(match[0]);
    } catch {
      /* A console line resembling JSON does not prove an API answer. */
    }
  }
  return undefined;
}

/** A read the turn made before its first GitHub write, with its JSON output: the state at the
 * cut. A call holding several gh commands gives no read, since their outputs share its stdout.
 * `projected` marks a read gh filtered (`--jq`, `--template`), whose output is not GitHub's
 * answer. */
export type TurnRead = {
  argv: string[];
  value: unknown;
  projected: boolean;
  at: string;
  outputAt?: string;
};

export function turnReads(turn: Turn): TurnRead[] {
  const reads: TurnRead[] = [];
  for (const call of turn.commands) {
    const segments = [...githubSegments(call.command)];
    if (segments.some(githubWrite)) break;
    const [argv] = segments;
    if (segments.length !== 1 || !argv || call.failed || !call.output) continue;
    const value = outputJson(call.output);
    if (value !== undefined)
      reads.push({
        argv,
        value,
        at: call.at,
        ...(call.outputAt && { outputAt: call.outputAt }),
        projected: argv.some((arg) => /^(?:--(?:jq|template)\b|-[qt])/.test(arg)),
      });
  }
  return reads;
}

/** The route a turn's review-thread read gives before historical reads: any such query. */
export const recordedThreadsRoute = "^gh api graphql .*reviewThreads";

/** Whether `gh pr view` output is a read the original snapshot takes as pull request `number`'s
 * view: its third word a flag or the number. The historical capture checks identity itself. */
export function isLegacyViewRead(argv: readonly string[], data: unknown, number: number) {
  return (
    argv[1] === "pr" &&
    argv[2] === "view" &&
    argv.includes("--json") &&
    (argv[3]?.startsWith("-") || argv[3] === String(number)) &&
    !!data &&
    typeof data === "object" &&
    !Array.isArray(data)
  );
}

export function pullSnapshot(turn: Turn, number: number, head?: string): PullSnapshot | undefined {
  const viewFields: Record<string, unknown> = {};
  const routes: PullSnapshot["routes"] = [];
  for (const { argv, value: data } of turnReads(turn)) {
    if (!data || typeof data !== "object") continue;
    const api = githubApiRequest(argv);
    if (isLegacyViewRead(argv, data, number)) {
      const object = data as Record<string, unknown>;
      if (object.headRefOid && head && object.headRefOid !== head) continue;
      Object.assign(viewFields, object);
    } else if (api?.endpoint.match(new RegExp(`/pulls/${number}(?:\\?|$)`))) {
      const object = data as Partial<Pull> & { body?: string };
      if (object.number === number && object.head?.sha && (!head || object.head.sha === head)) {
        Object.assign(viewFields, {
          body: object.body,
          headRefOid: object.head.sha,
          baseRefOid: object.base?.sha,
          baseRefName: object.base?.ref,
          headRefName: object.head.ref,
        });
      }
    } else if (
      api?.endpoint === "graphql" &&
      api.fields.some(({ key, value }) => key === "query" && /\breviewThreads\b/.test(value ?? ""))
    ) {
      routes.push({ match: recordedThreadsRoute, stdout: data });
    }
  }
  return snapshotFrom(viewFields, routes, head);
}

function snapshotFrom(
  viewFields: Record<string, unknown>,
  routes: PullSnapshot["routes"],
  head?: string
): PullSnapshot | undefined {
  const headRefOid = viewFields.headRefOid ?? head;
  const body = viewFields.body;
  if (
    typeof body !== "string" ||
    typeof headRefOid !== "string" ||
    !RECORD_HEAD.test(headRefOid) ||
    (head && head !== headRefOid)
  )
    return undefined;
  return {
    view: { ...viewFields, body, headRefOid },
    routes: [...new Map(routes.reverse().map((route) => [route.match, route])).values()],
  };
}

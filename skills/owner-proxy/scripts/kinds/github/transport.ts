import { readFileSync, renameSync, writeFileSync } from "node:fs";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { captureCommand } from "../../lib/commands.ts";
import { credentialFor, type ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import {
  apiUrl,
  GitHubReadError,
  githubDefaultAccept,
  githubJson,
  githubRequest,
  githubResponsePath,
  githubTimeoutMs,
  withGitHubResponsePath,
} from "./request.ts";

export { GitHubReadError, githubReadError, githubRequest, githubResponsePath } from "./request.ts";

type ReadProgress = (activePath: () => string | undefined) => void;

export type GitHubRead = (
  config: ProxyConfig,
  ownerOrRepository: string,
  path: string,
  accept?: string,
  remainingMs?: number,
  progress?: ReadProgress
) => Promise<Response>;

const maxBytes = 16 * 1024 * 1024;
const credentialEnv = "OWNER_PROXY_GITHUB_READ_TOKEN";

const progressEnv = "OWNER_PROXY_GITHUB_READ_PROGRESS";

async function snapshot(response: Response) {
  const chunks: Buffer[] = [];
  const reader = response.ok ? response.body?.getReader() : undefined;
  let size = 0;
  if (!reader) await response.body?.cancel();
  else {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      size += value.byteLength;
      if (size > maxBytes) {
        await reader.cancel();
        throw new Error("GitHub response exceeded the read size limit");
      }
      chunks.push(Buffer.from(value));
    }
  }
  const headers = ["date", "link", "content-type", "x-github-request-id"].flatMap((name) => {
    const value = response.headers.get(name);
    return value ? [[name, value]] : [];
  });
  return {
    status: response.status,
    headers,
    data: Buffer.concat(chunks).toString("base64"),
    path: githubResponsePath(response),
  };
}

export const readAsGitHubOwner: GitHubRead = async (
  config,
  ownerOrRepository,
  path,
  accept,
  remainingMs,
  observe
) => {
  apiUrl(path);
  const organization = ownerOrRepository.split("/", 1)[0]?.toLowerCase();
  const github = config.credentials.github;
  const key =
    typeof github === "object"
      ? Object.keys(github).find((name) => name.toLowerCase() === organization)
      : organization;
  const secret = credentialFor(config, "github", "read", key);
  if (!secret) throw new Error(`No GitHub read credential is configured for ${organization}`);
  const directory = observe && (await mkdtemp(join(tmpdir(), "owner-proxy-github-read-")));
  const progress = directory && join(directory, "request");
  let active: string | undefined;
  const activePath = () => {
    if (progress) {
      try {
        active = readFileSync(progress, "utf8");
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
      }
    }
    return active;
  };
  observe?.(activePath);
  try {
    const result = await captureCommand(
      [
        "agent-secrets",
        `${secret}=${credentialEnv}`,
        "--reason",
        "Read a GitHub source for the owner proxy.",
        "--ttl",
        `${config.credentials.grant_ttl / 1000}s`,
        "--wait",
        "0s",
        "--",
        process.execPath,
        import.meta.path,
        config.owner.github,
        path,
        accept ?? githubDefaultAccept,
      ],
      {
        timeoutMs: Math.min(githubTimeoutMs + 15_000, remainingMs ?? Infinity),
        env: { ...process.env, [progressEnv]: progress },
      }
    );
    if (result.timedOut) throw new GitHubReadError(activePath() ?? path, "owner read timed out");
    if (result.code !== 0) {
      let detail = "";
      let observed: string | undefined;
      let status: number | undefined;
      try {
        const failure: unknown = JSON.parse(result.stdout);
        detail = stringField(failure, "error");
        observed = stringField(failure, "path") || undefined;
        const code = field(failure, "status");
        if (typeof code === "number" && Number.isInteger(code) && code >= 400 && code <= 599)
          status = code;
      } catch {}
      throw new GitHubReadError(
        observed ?? activePath() ?? path,
        detail || `owner read failed (exit ${result.code})`,
        { status }
      );
    }
    const { status, headers, data, path: observed } = JSON.parse(result.stdout);
    return withGitHubResponsePath(
      new Response(data ? Buffer.from(data, "base64") : null, { status, headers }),
      observed
    );
  } finally {
    if (directory) {
      activePath();
      await rm(directory, { recursive: true, force: true });
    }
  }
};

export async function githubPage(
  read: GitHubRead,
  config: ProxyConfig,
  ownerOrRepository: string,
  path: string
): Promise<{ body: unknown; date: string | null; next?: string; response: Response }> {
  const page = apiUrl(path);
  const route = page.pathname + page.search;
  const response = await read(config, ownerOrRepository, route);
  if (!response.ok) throw new Error(`GitHub ${route} returned HTTP ${response.status}`);
  const body = await githubJson(response, route);
  const date = response.headers.get("date");
  const link = /<([^>]+)>;\s*rel="next"/.exec(response.headers.get("link") ?? "")?.[1];
  if (!link) return { body, date, response };
  const next = new URL(link, page.origin);
  const number = next.searchParams.get("page");
  if (next.origin !== page.origin || !number || !/^[1-9]\d*$/.test(number))
    throw new Error(`GitHub ${route}: invalid pagination link`);
  return { body, date, next: number, response };
}

export async function* githubPages(
  read: GitHubRead,
  config: ProxyConfig,
  ownerOrRepository: string,
  path: string
) {
  for await (const { body } of githubPageResponses(read, config, ownerOrRepository, path))
    yield body;
}

export async function* githubPageResponses(
  read: GitHubRead,
  config: ProxyConfig,
  ownerOrRepository: string,
  path: string
) {
  const page = apiUrl(path);
  const visited = new Set<string>();
  while (true) {
    const current = page.pathname + page.search;
    if (visited.has(current)) throw new Error(`GitHub ${current}: repeated pagination link`);
    visited.add(current);
    const { body, next, response } = await githubPage(read, config, ownerOrRepository, current);
    yield { body, path: current, response };
    if (!next) return;
    page.searchParams.set("page", next);
  }
}

export async function runGitHubReadWorker(
  [owner, path, accept]: string[],
  env: NodeJS.ProcessEnv,
  send: typeof fetch
) {
  let active = path;
  try {
    if (!owner || !path) throw new Error("GitHub owner and API path are required");
    const response = await githubRequest(
      owner,
      env[credentialEnv] ?? "",
      path,
      accept,
      send,
      (route) => {
        active = route;
        const progress = env[progressEnv];
        if (progress) {
          writeFileSync(`${progress}.next`, route, { mode: 0o600 });
          renameSync(`${progress}.next`, progress);
        }
      }
    );
    return { exitCode: 0, body: await snapshot(response) };
  } catch (error) {
    const message =
      error instanceof GitHubReadError
        ? error.message.slice(`GitHub ${error.path}: `.length)
        : "owner read failed before the response could be recorded";
    return {
      exitCode: 1,
      body: {
        error: message,
        path: active,
        ...(error instanceof GitHubReadError && { status: error.status }),
      },
    };
  }
}

if (import.meta.main) {
  const { exitCode, body } = await runGitHubReadWorker(Bun.argv.slice(2), process.env, fetch);
  console.log(JSON.stringify(body));
  process.exitCode = exitCode;
}

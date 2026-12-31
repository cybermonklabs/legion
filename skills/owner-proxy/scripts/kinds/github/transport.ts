import { captureCommand } from "../../lib/commands.ts";
import { credentialFor, type ProxyConfig } from "../../lib/config.ts";
import { stringField } from "../../lib/json.ts";

export type GitHubRead = (
  config: ProxyConfig,
  ownerOrRepository: string,
  path: string,
  accept?: string,
  remainingMs?: number
) => Promise<Response>;

const origin = "https://api.github.com";
const timeoutMs = 45_000;
const maxBytes = 16 * 1024 * 1024;
const defaultAccept = "application/vnd.github+json";
const credentialEnv = "OWNER_PROXY_GITHUB_READ_TOKEN";

function apiUrl(path: string): URL {
  const url = new URL(path, origin);
  if (!path.startsWith("/") || url.origin !== origin || url.hash || url.username || url.password) {
    throw new Error("GitHub request must name an API path");
  }
  return url;
}

export async function githubRequest(
  owner: string,
  token: string,
  path: string,
  accept = defaultAccept,
  send: typeof fetch = fetch
): Promise<Response> {
  const target = apiUrl(path);
  if (!token) throw new Error("GitHub owner credential was not supplied");
  const headers = new Headers({
    Authorization: `Bearer ${token}`,
    Accept: defaultAccept,
    "User-Agent": "owner-proxy",
    "X-GitHub-Api-Version": "2022-11-28",
  });
  const signal = AbortSignal.timeout(timeoutMs);
  const user = await send(new URL("/user", origin), { headers, redirect: "manual", signal });
  if (!user.ok) throw new Error(`GitHub identity read returned HTTP ${user.status}`);
  if (stringField(await user.json(), "login").toLowerCase() !== owner.toLowerCase()) {
    throw new Error("GitHub owner mismatch");
  }
  headers.set("Accept", accept);
  const response = await send(target, { headers, redirect: "manual", signal });
  if (
    response.status !== 302 ||
    !/^\/repos\/[^/]+\/[^/]+\/actions\/artifacts\/\d+\/zip$/.test(target.pathname)
  ) {
    return response;
  }
  await response.body?.cancel();
  const asset = URL.parse(response.headers.get("location") ?? "");
  if (
    asset?.protocol !== "https:" ||
    asset.username ||
    asset.password ||
    asset.port ||
    ![".actions.githubusercontent.com", ".blob.core.windows.net"].some((suffix) =>
      asset.hostname.endsWith(suffix)
    )
  ) {
    throw new Error("GitHub artifact redirected outside the download service");
  }
  return await send(asset, { redirect: "manual", signal });
}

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
  const headers = ["link", "content-type", "x-github-request-id"].flatMap((name) => {
    const value = response.headers.get(name);
    return value ? [[name, value]] : [];
  });
  return { status: response.status, headers, data: Buffer.concat(chunks).toString("base64") };
}

export const readAsGitHubOwner: GitHubRead = async (
  config,
  ownerOrRepository,
  path,
  accept,
  remainingMs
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
      accept ?? defaultAccept,
    ],
    { timeoutMs: Math.min(timeoutMs + 15_000, remainingMs ?? Infinity) }
  );
  if (result.timedOut) throw new Error("GitHub owner read timed out");
  if (result.code !== 0) {
    let detail = "";
    try {
      detail = stringField(JSON.parse(result.stdout), "error");
    } catch {}
    throw new Error(detail || `GitHub owner read failed (exit ${result.code})`);
  }
  const { status, headers, data } = JSON.parse(result.stdout);
  return new Response(data ? Buffer.from(data, "base64") : null, { status, headers });
};

export async function githubPage(
  read: GitHubRead,
  config: ProxyConfig,
  ownerOrRepository: string,
  path: string
): Promise<{ body: unknown; next?: string }> {
  const page = apiUrl(path);
  const response = await read(config, ownerOrRepository, page.pathname + page.search);
  if (!response.ok) throw new Error(`GitHub ${page.pathname} returned HTTP ${response.status}`);
  const body: unknown = await response.json();
  const link = /<([^>]+)>;\s*rel="next"/.exec(response.headers.get("link") ?? "")?.[1];
  if (!link) return { body };
  const next = new URL(link, origin);
  const number = next.searchParams.get("page");
  if (next.origin !== origin || !number || !/^[1-9]\d*$/.test(number))
    throw new Error("GitHub returned an invalid pagination link");
  return { body, next: number };
}

export async function* githubPages(
  read: GitHubRead,
  config: ProxyConfig,
  ownerOrRepository: string,
  path: string
) {
  const page = apiUrl(path);
  const visited = new Set<string>();
  while (true) {
    const current = page.pathname + page.search;
    if (visited.has(current)) throw new Error("GitHub returned a repeated pagination link");
    visited.add(current);
    const { body, next } = await githubPage(read, config, ownerOrRepository, current);
    yield body;
    if (!next) return;
    page.searchParams.set("page", next);
  }
}

if (import.meta.main) {
  const [owner, path, accept] = Bun.argv.slice(2);
  try {
    if (!owner || !path) throw new Error("GitHub owner and API path are required");
    const response = await githubRequest(owner, process.env[credentialEnv] ?? "", path, accept);
    console.log(JSON.stringify(await snapshot(response)));
  } catch (error) {
    const message =
      error instanceof Error && /^(GitHub |GitHub request)/.test(error.message)
        ? error.message
        : "GitHub owner read failed before the response could be recorded";
    console.log(JSON.stringify({ error: message }));
    process.exitCode = 1;
  }
}

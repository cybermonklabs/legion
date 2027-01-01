import { createPublicKey, type KeyObject, randomBytes, timingSafeEqual, verify } from "node:crypto";
import { readFile } from "node:fs/promises";

const github = "https://api.github.com";
export const fixtureClientId = "single-node-fixture";
const readPermissions = Object.fromEntries(
  ["metadata", "contents", "pull_requests", "checks", "statuses", "actions", "issues"].map(
    (permission) => [permission, "read"]
  )
);

function signedByFixture(auth: string, key: KeyObject) {
  const [h, p, s, extra] = auth.split(".");
  if (!h || !p || !s || extra !== undefined) return false;
  try {
    const header = JSON.parse(Buffer.from(h, "base64url").toString());
    const claims = JSON.parse(Buffer.from(p, "base64url").toString());
    const now = Math.floor(Date.now() / 1000);
    return (
      header.alg === "RS256" &&
      claims.iss === fixtureClientId &&
      Number.isSafeInteger(claims.iat) &&
      claims.iat <= now &&
      Number.isSafeInteger(claims.exp) &&
      claims.exp > now &&
      claims.exp <= now + 600 &&
      verify("RSA-SHA256", Buffer.from(`${h}.${p}`), key, Buffer.from(s, "base64url"))
    );
  } catch {
    return false;
  }
}

export function fixtureApp(
  repo: string,
  installationId: number,
  repositoryId: number,
  key: KeyObject,
  read: (path: string, headers: Headers) => Promise<Response>
) {
  const repoPath = `/repos/${repo}`;
  const repoAlias = `/repositories/${repositoryId}`;
  const installationPath = `/app/installations/${installationId}`;
  const owner = repo.split("/")[0];
  const installation = {
    id: installationId,
    app_id: 1,
    app_slug: fixtureClientId,
    account: { login: owner },
    permissions: readPermissions,
  };
  const handle = randomBytes(32).toString("hex");
  const allowed = (path: string) =>
    path === "/installation/repositories" || path === repoPath || path.startsWith(`${repoPath}/`);
  return async (req: Request): Promise<Response> => {
    const url = new URL(req.url);
    const path = url.pathname;
    const auth = /^Bearer (\S+)$/i.exec(req.headers.get("Authorization") ?? "")?.[1] ?? "";
    if (
      [
        "/app",
        "/app/installations",
        installationPath,
        `${repoPath}/installation`,
        `${installationPath}/access_tokens`,
      ].includes(path)
    ) {
      if (!signedByFixture(auth, key)) return new Response(null, { status: 401 });
      if (path === `${installationPath}/access_tokens` && req.method === "POST") {
        const input = (await req.json().catch(() => null)) as {
          permissions?: Record<string, string>;
        } | null;
        const asked = Object.entries(input?.permissions ?? {});
        if (
          !asked.length ||
          asked.some(([name, access]) => access !== "read" || readPermissions[name] !== "read")
        )
          return new Response(null, { status: 403 });
        return Response.json(
          {
            token: handle,
            expires_at: new Date(Date.now() + 3_600_000).toISOString(),
            permissions: input?.permissions,
          },
          { status: 201 }
        );
      }
      if (req.method !== "GET" || path.endsWith("/access_tokens"))
        return new Response(null, { status: 405 });
      if (path === "/app") return Response.json({ id: 1, slug: fixtureClientId });
      return Response.json(path === "/app/installations" ? [installation] : installation);
    }
    if (!allowed(path)) return new Response(null, { status: 404 });
    if (req.method !== "GET") return new Response(null, { status: 405 });
    if (!/^[a-f0-9]{64}$/.test(auth) || !timingSafeEqual(Buffer.from(auth), Buffer.from(handle)))
      return new Response(null, { status: 401 });
    const decoded = decodeURIComponent(path);
    if (
      !allowed(decoded) ||
      /[\\%\0]/.test(decoded) ||
      decoded.split("/").some((part) => part === "." || part === "..")
    ) {
      return new Response(null, { status: 400 });
    }
    const answer = await read(path + url.search, req.headers);
    const headers = new Headers();
    for (const name of [
      "content-type",
      "etag",
      "retry-after",
      "x-github-request-id",
      "x-ratelimit-limit",
      "x-ratelimit-remaining",
      "x-ratelimit-reset",
      "x-ratelimit-used",
      "x-ratelimit-resource",
    ]) {
      const value = answer.headers.get(name);
      if (value !== null) headers.set(name, value);
    }
    const link = answer.headers.get("Link");
    if (link) {
      headers.set(
        "Link",
        link.replace(/<([^>]+)>/g, (entry, target: string) => {
          const page = new URL(target);
          if (page.origin !== github) return entry;
          const name = page.pathname;
          const route =
            name === repoAlias || name.startsWith(`${repoAlias}/`)
              ? repoPath + name.slice(repoAlias.length)
              : name;
          return allowed(route) ? `<${url.origin}${route}${page.search}>` : entry;
        })
      );
    }
    return new Response(answer.body, { status: answer.status, headers });
  };
}

type Credential = { installation_id: number; token: string; expires_at: string };

async function release(repo: string, profile: string): Promise<Credential> {
  const proc = Bun.spawn(
    [
      "agent-secrets",
      profile,
      "--target",
      repo,
      "--wait",
      "0s",
      "--reason",
      "Read the single-node acceptance repository as scratch Dispatch",
      "--",
      "printenv",
      profile,
    ],
    { stdout: "pipe", stderr: "inherit", timeout: 30_000 }
  );
  const [status, output] = await Promise.all([proc.exited, new Response(proc.stdout).text()]);
  if (status !== 0)
    throw new Error(`broker did not release ${profile} for ${repo} (exit ${status})`);
  let selected: Credential | undefined;
  try {
    selected = JSON.parse(output)?.installations?.[repo.split("/")[0]];
  } catch {
    throw new Error(`the broker did not return a JSON installation for ${profile}`);
  }
  if (
    !selected ||
    !Number.isSafeInteger(selected.installation_id) ||
    selected.installation_id <= 0 ||
    typeof selected.token !== "string" ||
    selected.token.length === 0 ||
    /[\s\p{Cc}]/u.test(selected.token) ||
    selected.token.startsWith("agent-secrets-placeholder-") ||
    !(Date.parse(selected.expires_at) > Date.now() + 60_000)
  )
    throw new Error(`the broker returned no live direct GitHub installation for ${repo}`);
  return selected;
}

function airlockCredential(profile: string): Credential {
  const token = process.env[profile] ?? "";
  if (!/^agent-secrets-placeholder-[A-Za-z0-9_-]+$/.test(token))
    throw new Error(`the airlock run gave ${profile} no airlock placeholder`);
  if (!process.env.HTTPS_PROXY && !process.env.https_proxy)
    throw new Error(`the airlock run set no HTTPS_PROXY to carry the placeholder of ${profile}`);
  return { installation_id: 1, token, expires_at: "" };
}

async function readGitHub(path: string, token: string, source: Headers) {
  const headers = new Headers({
    Authorization: `Bearer ${token}`,
    Accept: source.get("Accept") ?? "application/vnd.github+json",
    "User-Agent": "legion-single-node-acceptance",
  });
  const etag = source.get("If-None-Match");
  if (etag) headers.set("If-None-Match", etag);
  return fetch(`${github}${path}`, {
    headers,
    redirect: "error",
    signal: AbortSignal.timeout(15_000),
  });
}

async function repositoryIn(repo: string, token: string): Promise<number> {
  const listing = await readGitHub("/installation/repositories?per_page=2", token, new Headers());
  if (!listing.ok)
    throw new Error(`GitHub installation repository read answered ${listing.status}`);
  const inventory = (await listing.json()) as {
    total_count: number;
    repositories: { full_name: string; id: number }[];
  };
  const only = inventory.repositories?.[0];
  if (
    inventory.total_count !== 1 ||
    inventory.repositories.length !== 1 ||
    only?.full_name !== repo ||
    !Number.isSafeInteger(only.id)
  ) {
    throw new Error(`the GitHub installation token was not confined to ${repo}`);
  }
  return only.id;
}

if (import.meta.main) {
  try {
    const args = process.argv.slice(2);
    const airlock = args[0] === "--airlock";
    const [repo, profile, publicKey] = airlock ? args.slice(1) : args;
    if (!repo || !/^[A-Za-z0-9-]+\/[A-Za-z0-9_.-]+$/.test(repo) || !profile || !publicKey)
      throw new Error(
        "usage: single-node-dispatch-github.ts [--airlock] OWNER/REPO BROKER_READ_PROFILE PUBLIC_KEY_FILE"
      );
    const key = createPublicKey(await readFile(publicKey));
    let current = airlock ? airlockCredential(profile) : await release(repo, profile);
    const installation = current.installation_id;
    const repository = await repositoryIn(repo, current.token);
    let refresh: Promise<Credential> | undefined;
    const handler = fixtureApp(repo, installation, repository, key, async (path, headers) => {
      if (!airlock && Date.parse(current.expires_at) <= Date.now() + 60_000) {
        refresh ??= (async () => {
          const renewed = await release(repo, profile);
          if (
            renewed.installation_id !== installation ||
            (await repositoryIn(repo, renewed.token)) !== repository
          ) {
            throw new Error("the broker changed the fixture installation or repository");
          }
          return renewed;
        })().finally(() => {
          refresh = undefined;
        });
        current = await refresh;
      }
      return readGitHub(path, current.token, headers);
    });
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      maxRequestBodySize: 16_384,
      fetch: handler,
      error() {
        console.error(
          "the single-node Dispatch GitHub adapter could not finish an authenticated read"
        );
        return new Response(null, { status: 502 });
      },
    });
    console.log(`single-node Dispatch GitHub adapter on 127.0.0.1:${server.port}`);
  } catch (error) {
    console.error(
      `single-node Dispatch GitHub adapter: ${error instanceof Error ? error.message : "startup failed"}`
    );
    process.exitCode = 1;
  }
}

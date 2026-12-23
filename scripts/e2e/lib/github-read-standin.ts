import { randomUUID } from "node:crypto";

const installationID = 713;
const readRoutes =
  /^$|^\/(?:pulls(?:\/\d+)?(?:\/(?:commits|files))?|commits(?:\/[A-Za-z0-9._-]+(?:\/(?:check-runs|status))?)?|branches(?:\/[A-Za-z0-9._-]+)?|rules\/branches\/[A-Za-z0-9._-]+|check-runs\/\d+)$/;

export function githubReadStandIn(repo: string, read: (path: string) => Promise<Response>) {
  if (!/^[A-Za-z0-9-]+\/[A-Za-z0-9_.-]+$/.test(repo))
    throw new Error("expected the fixture GitHub repository");
  const repoPath = `/repos/${repo}`;
  const installation = {
    id: installationID,
    account: { login: repo.split("/")[0] },
    permissions: {
      contents: "read",
      metadata: "read",
      pull_requests: "read",
      checks: "read",
      actions: "read",
      statuses: "read",
    },
    repository_selection: "selected",
  };
  const token = `fixture-installation-${randomUUID()}`;
  return async (request: Request): Promise<Response> => {
    const { pathname, search } = new URL(request.url);
    const auth = request.headers.get("Authorization") ?? "";
    if (
      pathname === `${repoPath}/installation` ||
      pathname === "/app/installations" ||
      pathname === `/app/installations/${installationID}/access_tokens`
    ) {
      if (!/^Bearer [\w-]+\.[\w-]+\.[\w-]+$/.test(auth)) {
        return Response.json({ message: "expected the scratch App JWT" }, { status: 401 });
      }
      if (pathname.endsWith("/access_tokens") && request.method === "POST") {
        return Response.json(
          { token, expires_at: new Date(Date.now() + 3600_000).toISOString() },
          { status: 201 }
        );
      }
      if (!pathname.endsWith("/access_tokens") && request.method === "GET") {
        return Response.json(pathname === "/app/installations" ? [installation] : installation);
      }
      return new Response(null, { status: 405 });
    }
    if (!pathname.startsWith(repoPath) || !readRoutes.test(pathname.slice(repoPath.length))) {
      return Response.json({ message: "not a read of the fixture repository" }, { status: 404 });
    }
    if (request.method !== "GET") return new Response(null, { status: 405 });
    if (auth !== `Bearer ${token}`) {
      return Response.json({ message: "expected the fixture installation token" }, { status: 403 });
    }
    return read(pathname + search);
  };
}

if (import.meta.main) {
  const repo = process.argv[2];
  if (repo === undefined) throw new Error("name the fixture GitHub repository");
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: githubReadStandIn(repo, async (path) => {
      try {
        const gh = Bun.spawn(["gh", "api", "--method", "GET", "--", path], {
          stdout: "pipe",
          stderr: "ignore",
          signal: AbortSignal.timeout(20_000),
        });
        const [code, body] = await Promise.all([gh.exited, new Response(gh.stdout).text()]);
        if (code === 0)
          return new Response(body, { headers: { "Content-Type": "application/json" } });
        const error: unknown = JSON.parse(body);
        if (
          typeof error === "object" &&
          error !== null &&
          "status" in error &&
          error.status === "404"
        ) {
          return new Response(body, {
            status: 404,
            headers: { "Content-Type": "application/json" },
          });
        }
      } catch {
        // No CLI output goes to evidence on an unrecognized upstream response.
      }
      return Response.json(
        { message: "could not read the fixture repository from GitHub" },
        { status: 502 }
      );
    }),
  });
  console.log(`GitHub read stand-in on 127.0.0.1:${server.port}`);
}

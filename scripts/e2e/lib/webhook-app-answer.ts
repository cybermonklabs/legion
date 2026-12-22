// Stands between a single-node rig's daemon and its scratch Dispatch, and answers the one read the
// scratch Dispatch cannot: whether Dispatch's GitHub App, the one GitHub sends a repository's
// webhook events through, is installed on the test repository. The scratch Dispatch holds no App
// key and answers that read 503 GITHUB_APP_UNCONFIGURED, which the daemon's read of a pull request
// an issue links takes as a failed read and makes again without end, so the linked pull request
// never enters the issue's set. In the rig the relay (github-relay.ts) delivers the repository's
// events in the App's place, so for --repo this answers installed; every other request goes to
// Dispatch as it came. docs/lib/webhook-app-answer.md says where the rig uses it.
import { appendFile, rename, writeFile } from "node:fs/promises";
import { parseArgs } from "node:util";

const { values: v } = parseArgs({
  args: process.argv.slice(2),
  strict: true,
  options: {
    dispatch: { type: "string" },
    repo: { type: "string" },
    "port-file": { type: "string" },
    log: { type: "string" },
  },
});
const repo = (v.repo ?? "").toLowerCase();
if (!/^[^/\s]+\/[^/\s]+$/.test(repo) || !v.dispatch || !v["port-file"] || !v.log)
  throw new Error(
    "usage: webhook-app-answer.ts --dispatch URL --repo OWNER/REPO --port-file FILE --log FILE"
  );
const dispatch = new URL(v.dispatch);
const log = v.log;

// The check under Dispatch's two routes: v1's, which the daemon reads, and v2's.
const check =
  /^\/api\/(?:v1\/github\/app-installation\/([^/]+)\/([^/]+)|v2\/repositories\/([^/]+)\/([^/]+)\/app-installation)$/;

function checked(request: Request, url: URL): string | undefined {
  if (request.method !== "GET") return undefined;
  const m = check.exec(url.pathname);
  if (!m) return undefined;
  return `${decodeURIComponent(m[1] ?? m[3] ?? "")}/${decodeURIComponent(m[2] ?? m[4] ?? "")}`.toLowerCase();
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const named = checked(request, url);
    if (named === repo) {
      await appendFile(
        log,
        `${JSON.stringify({ at: new Date().toISOString(), answered: named, installed: true })}\n`
      );
      return Response.json({ installed: true });
    }
    const headers = new Headers(request.headers);
    headers.delete("host");
    // Dispatch then answers uncompressed, so its answer passes on with the headers it came with.
    headers.delete("accept-encoding");
    const body =
      request.method === "GET" || request.method === "HEAD"
        ? undefined
        : await request.arrayBuffer();
    return fetch(new URL(url.pathname + url.search, dispatch), {
      method: request.method,
      headers,
      body,
      redirect: "manual",
    });
  },
});

// The port file is written whole, so the rig's read of it (lib/port-file.sh) never sees a part.
const portFile = v["port-file"];
await writeFile(`${portFile}.tmp`, `${server.port}\n`);
await rename(`${portFile}.tmp`, portFile);

// Stands between a single-node rig's daemon and its scratch Dispatch, and answers the one read the
// scratch Dispatch cannot: whether Dispatch's GitHub App, the one GitHub sends a repository's
// webhook events through, is installed on the test repository. The scratch Dispatch holds no App
// key and answers that read 503 GITHUB_APP_UNCONFIGURED, which the daemon's read of a pull request
// an issue links takes as a failed read and makes again without end, so the linked pull request
// never enters the issue's set. In the rig the relay (github-relay.ts) delivers the repository's
// events in the App's place, so for --repo this answers installed; every other request goes to
// Dispatch as it came. It starts before Dispatch, since Dispatch must take a DPoP proof signed for
// this address (DISPATCH_PROOF_ORIGINS), and reads Dispatch's port from --dispatch-port-file at the
// first request it passes on. docs/lib/webhook-app-answer.md says where the rig uses it.
import { appendFile, rename, writeFile } from "node:fs/promises";
import { parseArgs } from "node:util";

const { values: v } = parseArgs({
  args: process.argv.slice(2),
  strict: true,
  options: {
    "dispatch-port-file": { type: "string" },
    repo: { type: "string" },
    "port-file": { type: "string" },
    log: { type: "string" },
  },
});
const repo = (v.repo ?? "").toLowerCase();
if (!/^[^/\s]+\/[^/\s]+$/.test(repo) || !v["dispatch-port-file"] || !v["port-file"] || !v.log)
  throw new Error(
    "usage: webhook-app-answer.ts --dispatch-port-file FILE --repo OWNER/REPO --port-file FILE --log FILE"
  );
const dispatchPortFile = v["dispatch-port-file"];
const log = v.log;

// dispatch is Dispatch's base URL, from the port its held-port.py start writes (lib/rig.sh
// start_held), read once Dispatch has written it.
let dispatchBase: URL | undefined;
async function dispatch(): Promise<URL> {
  if (dispatchBase) return dispatchBase;
  const port = (await Bun.file(dispatchPortFile).text()).trim();
  if (!/^[0-9]+$/.test(port)) throw new Error(`${dispatchPortFile} holds no port`);
  dispatchBase = new URL(`http://127.0.0.1:${port}`);
  return dispatchBase;
}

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
    // Dispatch's answer passes on as Dispatch sent it, compressed only where the caller asked for
    // that (the daemon's client asks for gzip and inflates it itself), with the headers that say
    // so: fetch neither inflates it nor asks for an encoding the caller did not.
    if (!headers.has("accept-encoding")) headers.set("accept-encoding", "identity");
    const body =
      request.method === "GET" || request.method === "HEAD"
        ? undefined
        : await request.arrayBuffer();
    return fetch(new URL(url.pathname + url.search, await dispatch()), {
      method: request.method,
      headers,
      body,
      redirect: "manual",
      decompress: false,
    });
  },
});

// The port file is written whole, so the rig's read of it (lib/port-file.sh) never sees a part.
const portFile = v["port-file"];
await writeFile(`${portFile}.tmp`, `${server.port}\n`);
await rename(`${portFile}.tmp`, portFile);

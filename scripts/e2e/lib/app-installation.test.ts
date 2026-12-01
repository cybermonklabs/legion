import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { installationFor } from "./app-installation";
import { appPrivateKey } from "./stand-in-github-fixtures";

const workDir = temporaryDirectories("app-installation-test");

test.each([
  { owner: "example-owner", found: true },
  { owner: "not-installed", found: false },
])(
  "reads past the first page for $owner and stops at a match or short page",
  async ({ owner, found }) => {
    const path = join(workDir(), "app.pem");
    writeFileSync(path, appPrivateKey(101), { mode: 0o600 });
    const seen: string[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const { pathname, search } = new URL(request.url);
        seen.push(`${request.method} ${pathname}${search}`);
        if (pathname === "/app/installations" && search === "?per_page=100&page=1") {
          return Response.json(
            Array.from({ length: 100 }, (_, id) => ({ id, account: { login: `other-${id}` } }))
          );
        }
        if (pathname === "/app/installations" && search === "?per_page=100&page=2") {
          return Response.json([{ id: 1234, account: { login: "Example-Owner" } }]);
        }
        if (request.method === "POST" && pathname === "/app/installations/1234/access_tokens") {
          return Response.json({ token: "install-token" });
        }
        return new Response(null, { status: 404 });
      },
    });
    try {
      const installation = await installationFor(
        "implement",
        {
          appId: "101",
          kind: "private_key_command",
          command: `cat -- '${path.replaceAll("'", "'\\''")}'`,
        },
        owner,
        false,
        server.url.href
      );
      expect(installation).toEqual(
        found ? { token: "install-token", installation: 1234, account: "Example-Owner" } : undefined
      );
      expect(seen).toEqual([
        "GET /app/installations?per_page=100&page=1",
        "GET /app/installations?per_page=100&page=2",
        ...(found ? ["POST /app/installations/1234/access_tokens"] : []),
      ]);
    } finally {
      server.stop(true);
    }
  }
);

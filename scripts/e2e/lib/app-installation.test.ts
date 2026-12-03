import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { installationFor } from "./app-installation";
import { appPrivateKey, release } from "./stand-in-github-fixtures";

const workDir = temporaryDirectories("app-installation-test");

const owner = "example-owner";
const token = "installation-token";
const repo = `${owner}/test-repo`;
const releaseCommand = `printf '%s\\n' '${release({ [owner]: token })}'`;
const script = join(import.meta.dir, "app-installation.ts");

async function runInstallation(api: string, command: string, env: Record<string, string> = {}) {
  const config = join(workDir(), "legion.yaml");
  writeFileSync(
    config,
    `github_apps:\n  implement:\n    app_id: 101\n    token_command: ${JSON.stringify(command)}\n`
  );
  const child = Bun.spawn([process.execPath, script, "--roles", "implement", config, repo, api], {
    env: { ...process.env, ...env },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { code, stdout, stderr };
}

test("token command receives its owner and read-only flag but no inherited LEGION_GITHUB_EXTRA", async () => {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => Response.json({ total_count: 1, repositories: [{ full_name: repo }] }),
  });
  try {
    // biome-ignore lint/suspicious/noTemplateCurlyInString: a shell parameter expansion
    const extra = "${LEGION_GITHUB_EXTRA-unset}";
    const command = `printf '%s\\n' "$LEGION_GITHUB_OWNER|$LEGION_GITHUB_READ_ONLY|${extra}" >&2; ${releaseCommand}`;
    const { code, stdout, stderr } = await runInstallation(server.url.origin, command, {
      LEGION_GITHUB_OWNER: "inherited-owner",
      LEGION_GITHUB_READ_ONLY: "inherited-flag",
      LEGION_GITHUB_EXTRA: "inherited-extra",
    });
    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual({
      implement: { installed: true, installation: 1000, account: owner },
    });
    expect(stderr.trim()).toBe(`${owner}|1|unset`);
  } finally {
    await server.stop(true);
  }
});

test("an installation repositories read that loses its connection says GitHub did not answer", async () => {
  const closed = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        socket.end();
      },
      data() {},
    },
  });
  try {
    const { code, stdout, stderr } = await runInstallation(
      `http://127.0.0.1:${closed.port}`,
      releaseCommand
    );
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toContain(
      `GET /installation/repositories?page=1 for the implement App on ${owner}: GitHub did not answer (`
    );
  } finally {
    closed.stop(true);
  }
});

test("an installation repositories read that GitHub refuses includes a masked body head", async () => {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: (request) =>
      new Response(`refused ${request.headers.get("authorization")}`, { status: 403 }),
  });
  try {
    const { code, stdout, stderr } = await runInstallation(server.url.origin, releaseCommand);
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toContain(
      `GET /installation/repositories?page=1 for the implement App on ${owner} answered 403: refused Bearer <credential>`
    );
    expect(stderr).not.toContain(token);
  } finally {
    await server.stop(true);
  }
});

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

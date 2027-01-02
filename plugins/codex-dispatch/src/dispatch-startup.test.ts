import { expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

for (const registered of [false, true]) {
  test(`the startup hook reads asks for the ${registered ? "registered session" : "Codex thread"}`, async () => {
    const home = await mkdtemp(join(tmpdir(), "dispatch-startup-"));
    const reads: string[] = [];
    const expected = registered ? "registered-session" : "codex-thread";
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const url = new URL(request.url);
        reads.push(url.pathname + url.search);
        return Response.json({
          session_id: expected,
          as_of: new Date().toISOString(),
          opened_since: false,
          count: 0,
          waiting_on_human: 0,
          waiting_on_agent: 0,
          asks: [],
        });
      },
    });
    try {
      await mkdir(join(home, "legion"));
      await writeFile(
        join(home, "legion/envoy.json"),
        JSON.stringify({ dispatch: { enabled: true, serverUrl: server.url.origin, token: "test" } })
      );
      const hook = Bun.spawn(
        [
          process.execPath,
          "--no-env-file",
          join(import.meta.dir, "dispatch-hook.ts"),
          "session-start",
        ],
        {
          cwd: home,
          env: {
            HOME: home,
            XDG_CONFIG_HOME: home,
            ...(registered ? { AGENT_SESSION_OMP_ID: "registered-session" } : {}),
          },
          stdin: new Blob([JSON.stringify({ session_id: "codex-thread", cwd: home })]),
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [exit, out, err] = await Promise.all([
        hook.exited,
        new Response(hook.stdout).text(),
        new Response(hook.stderr).text(),
      ]);
      expect(exit).toBe(0);
      expect(err).toBe("");
      expect(reads).toEqual([`/api/v1/asks/open?author_session=${expected}`]);
      expect(out).toContain("Dispatch authored-ask summary:");
      expect(out).toContain("`dispatch` MCP server");
    } finally {
      server.stop(true);
      await rm(home, { recursive: true, force: true });
    }
  });
}

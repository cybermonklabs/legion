import { afterEach, expect, test } from "bun:test";
import { join } from "node:path";
import { writingRulesCompactions } from "@legion/envoy-client/dispatch-session-state";
import {
  RULES_MARKER,
  rulesCliChild,
  writingRulesEnvironment,
  writingRulesStandin,
} from "@legion/envoy-client/test/writing-rules";
import {
  type Cleanup,
  deliveryFor,
  messageStream,
  ompRoot,
  resumeId,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { settled, until } from "@legion/test-fixtures/wait";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

test.skipIf(omp === undefined && !onActions)(
  "a real Oh My Pi compact RPC restores exactly one written-rules refusal for its CLI session",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const { home, workspace, sessions } = await ompRoot(omp, "written-rules-omp-", cleanup);
    const dispatch = writingRulesStandin(),
      server = dispatch.serve();
    cleanup.push(async () => {
      server.stop();
    });
    let summaries = 0;
    const { base } = serveStandin(cleanup, (url, body) => {
      if (url.pathname === "/anthropic/v1/messages") {
        summaries++;
        return new Response(
          messageStream(
            [{ type: "text", text: "The session discussed two deployment steps." }],
            `rules-${summaries}`
          ),
          { headers: { "content-type": "text/event-stream" } }
        );
      }
      if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
      const id = typeof body["session_id"] === "string" ? body["session_id"] : "";
      return Response.json({
        session_id: id,
        machine_id: "written-rules-machine",
        dir: workspace,
        topics: [],
        ...deliveryFor(url.pathname, body, id),
      });
    });
    await writeStandinProfile(home, base, [
      "compaction:",
      "  keepRecentTokens: 1",
      "  methodOrder: [soft]",
    ]);
    const env = writingRulesEnvironment(home, server.url);
    const token = env["DISPATCH_TOKEN"];
    if (token === undefined) throw new Error("the CLI fixture supplied no Dispatch token");
    let awaited: ((frame: object) => boolean) | undefined;
    let completion = Promise.withResolvers<void>();
    const rpc = spawnRpc(
      omp,
      {
        extensions: [join(import.meta.dir, "envoy.ts")],
        home,
        workspace,
        sessions,
        env: {
          ENVOY_URL: base,
          DISPATCH_URL: server.url,
          DISPATCH_TOKEN: token,
          DISPATCH_STATE_DIR: join(home, "state"),
        },
        onFrame: (frame) => {
          if (awaited?.(frame)) {
            awaited = undefined;
            completion.resolve();
          }
        },
      },
      cleanup
    );
    for (const prompt of [
      "Discuss the first deployment step.",
      "Discuss the second deployment step.",
    ]) {
      completion = Promise.withResolvers<void>();
      awaited = (frame) =>
        "type" in frame &&
        frame.type === "agent_end" &&
        !("isTerminal" in frame && frame.isTerminal === false);
      rpc.send({ type: "prompt", message: prompt });
      await settled(
        "the real Oh My Pi prompt to finish",
        Promise.race([completion.promise, rpc.closed])
      );
    }
    const session = await resumeId(sessions);
    const cliEnv = { DISPATCH_SESSION_ID: session };
    const first = await rulesCliChild(home, server.url, cliEnv);
    expect(first.code).toBe(1);
    expect(first.stdout).toContain(RULES_MARKER);
    expect((await rulesCliChild(home, server.url, cliEnv)).code).toBe(0);
    const before = summaries;
    completion = Promise.withResolvers<void>();
    let compactError: unknown;
    awaited = (frame) => {
      if (
        !(
          "type" in frame &&
          frame.type === "response" &&
          "command" in frame &&
          frame.command === "compact"
        )
      )
        return false;
      if (!("success" in frame && frame.success === true))
        compactError = "error" in frame ? frame.error : "no compaction result";
      return true;
    };
    rpc.send({ type: "compact" });
    await settled(
      "the real Oh My Pi compact response",
      Promise.race([completion.promise, rpc.closed])
    );
    if (compactError !== undefined)
      throw new Error(`Oh My Pi refused compaction: ${String(compactError)}`);
    expect(summaries).toBeGreaterThan(before);
    await until(
      "the completed host compaction to reach the CLI session",
      () => writingRulesCompactions(join(home, "state", "sessions", session)) === 1
    );
    const after = await rulesCliChild(home, server.url, cliEnv);
    expect(after.code).toBe(1);
    expect(after.stdout).toContain(RULES_MARKER);
    expect((await rulesCliChild(home, server.url, cliEnv)).code).toBe(0);
    expect(dispatch.posted()).toHaveLength(2);
    expect(dispatch.asked("/api/v1/writing-rules")).toHaveLength(2);
    await rpc.end();
  }
);

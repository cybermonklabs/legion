import { afterEach, expect, test } from "bun:test";
import * as path from "node:path";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import {
  type Cleanup,
  deliveryFor,
  isSummarization,
  messageStream,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
const DISPATCH_TOKEN = fixtureSecret("dsp");

type Step = { readonly prompt: string } | { readonly compact: true };

const cleanup: Cleanup = [];
afterEach(async () => {
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
      cause: failures[0],
    });
  }
});

function markers(request: Request): number {
  return JSON.stringify(request.body).split(DISPATCH_FIRST_MARKER).length - 1;
}

async function runSession(
  binary: string,
  steps: readonly Step[],
  options: { readonly dispatch: boolean; readonly summary?: string }
): Promise<{ readonly turns: Request[]; readonly summaries: Request[] }> {
  const { home, workspace, sessions } = await ompRoot(binary, "dispatch-first-omp-", cleanup);

  let answered = 0;
  const { requests, base } = serveStandin(cleanup, (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const summary = isSummarization({ path: url.pathname, body });
      if (!summary) answered += 1;
      const reply = summary
        ? (options.summary ?? "The conversation so far.")
        : `Answer ${answered}.`;
      return new Response(
        messageStream([{ type: "text", text: reply }], `msg_${requests.length}`),
        {
          headers: { "content-type": "text/event-stream" },
        }
      );
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
    const id = typeof body.session_id === "string" ? body.session_id : "";
    return Response.json({
      session_id: id,
      machine_id: "dispatch-first-machine",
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

  let settle: ((frame: object) => boolean) | undefined;
  let stepSettled = Promise.withResolvers<void>();
  const rpc = spawnRpc(
    binary,
    {
      extensions: [path.join(import.meta.dir, "envoy.ts")],
      home,
      workspace,
      sessions,
      env: {
        ENVOY_URL: base,
        ...(options.dispatch ? { DISPATCH_URL: base, DISPATCH_TOKEN } : {}),
      },
      onFrame: (frame) => {
        if (settle?.(frame)) {
          settle = undefined;
          stepSettled.resolve();
        }
      },
    },
    cleanup
  );
  for (const step of steps) {
    stepSettled = Promise.withResolvers<void>();
    let compactError: unknown;
    settle =
      "compact" in step
        ? (frame) => {
            if (!("type" in frame && frame.type === "response")) return false;
            if (!("command" in frame && frame.command === "compact")) return false;
            if (!("success" in frame && frame.success === true)) {
              compactError = "error" in frame ? frame.error : "no error given";
            }
            return true;
          }
        : (frame) =>
            "type" in frame &&
            frame.type === "agent_end" &&
            !("isTerminal" in frame && frame.isTerminal === false);
    rpc.send("compact" in step ? { type: "compact" } : { type: "prompt", message: step.prompt });
    await settled("the step to settle in omp", Promise.race([stepSettled.promise, rpc.closed]));
    if (compactError !== undefined) throw new Error(`omp refused the compaction: ${compactError}`);
  }
  await rpc.end();

  const messages = requests.filter((request) => request.path === "/anthropic/v1/messages");
  return {
    turns: messages.filter((request) => !isSummarization(request)),
    summaries: messages.filter(isSummarization),
  };
}

// If this test fails because it is brittle, delete it.
test.skipIf(omp === undefined && !onActions)(
  "a session with Dispatch carries the dispatch-first skill once in every turn, after a compaction too",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const summary = "SUMMARY-OF-THE-FIRST-TWO-TURNS";
    const session = await runSession(
      omp,
      [
        { prompt: "First question." },
        { prompt: "Second question." },
        { compact: true },
        { prompt: "Third question." },
      ],
      { dispatch: true, summary }
    );

    const [first, second, third, ...rest] = session.turns;
    expect(rest).toEqual([]);
    expect(session.summaries.length).toBeGreaterThan(0);
    for (const turn of [first, second, third]) expect(markers(turn as Request)).toBe(1);
    const third_ = JSON.stringify((third as Request).body.messages);
    expect(third_).not.toContain("First question.");
    expect(third_.indexOf(summary)).toBeGreaterThan(-1);
    expect(third_.indexOf(summary)).toBeLessThan(third_.indexOf(DISPATCH_FIRST_MARKER));
    expect(third_.indexOf(DISPATCH_FIRST_MARKER)).toBeLessThan(third_.indexOf("Third question."));
  }
);

test.skipIf(omp === undefined && !onActions)(
  "a session without Dispatch configured carries no dispatch-first skill",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const session = await runSession(omp, [{ prompt: "First question." }], { dispatch: false });

    expect(session.turns).toHaveLength(1);
    expect(markers(session.turns[0] as Request)).toBe(0);
  }
);

import { afterEach, expect, test } from "bun:test";
import { mkdir, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import {
  type Cleanup,
  deliveryFor,
  describeDifference,
  firstRequestDifference,
  isSummarization,
  messageStream,
  ompRoot,
  type Request,
  resumeId,
  serveStandin,
  spawnRpc,
  textsOf,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";

// The dispatch-first skill's insertion on the real Oh My Pi (src/dispatch-first.ts): Oh My Pi keeps
// nothing a `context` handler returns, so what reaches the model can only be read off the requests
// the binary sends. LEGION_TEST_OMP names the binary, as in legion-phase-stall-omp.test.ts: the
// fork pin CI's pi-envoy job installs. A run without one skips, except on GitHub Actions.
const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
/** The Dispatch token a session with Dispatch is handed. */
const DISPATCH_TOKEN = fixtureSecret("dsp");

/** One thing the session is told over RPC, in order: a user prompt, or a manual compaction. A
 *  relaunch ends omp, writes its text as the plugin copy's dispatch-first skill file, and starts
 *  omp again over the same session (`--resume`), as a pod's next life resumes the session on an
 *  image whose plugin build has another skill text; with `dispatch`, that life and the ones after
 *  it have Dispatch on or off as it says. */
type Step =
  | { readonly prompt: string }
  | { readonly compact: true }
  | { readonly relaunch: string; readonly dispatch?: boolean };

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

/** How many times a Messages request carries the injected skill. */
function markers(request: Request): number {
  return JSON.stringify(request.body).split(DISPATCH_FIRST_MARKER).length - 1;
}

/**
 * A copy of this plugin under `root` in the packed layout a worker image carries: the bundle the
 * package's `build` script makes, `dist/envoy.js`, with the same `--external` host packages, and
 * its skills at `dist/skills`, where that bundle reads the dispatch-first skill at load
 * (`resolveSkillsDirectory` in envoy.ts). The skill file holds `skill`. Returns the bundle and
 * the skill file, which a relaunch writes again.
 */
async function pluginCopy(
  root: string,
  skill: string
): Promise<{ readonly entry: string; readonly skill: string }> {
  const manifest: { readonly scripts: { readonly build: string } } = await Bun.file(
    path.join(import.meta.dir, "..", "package.json")
  ).json();
  const external = [...manifest.scripts.build.matchAll(/--external (\S+)/g)].map(
    ([, name]) => name
  );
  const outdir = path.join(root, "plugin", "dist");
  const built = await Bun.build({
    entrypoints: [path.join(import.meta.dir, "envoy.ts")],
    outdir,
    target: "bun",
    format: "esm",
    external,
  });
  if (!built.success) throw new AggregateError(built.logs, "the plugin copy did not build");
  const skillPath = path.join(outdir, "skills", "dispatch-first", "SKILL.md");
  await mkdir(path.dirname(skillPath), { recursive: true });
  await writeFile(skillPath, skill);
  return { entry: path.join(outdir, "envoy.js"), skill: skillPath };
}

/** A dispatch-first skill file whose body is `line`. Every file a case writes has the same
 *  frontmatter, so two lives' skills differ in the text the plugin injects alone. */
function skillFile(line: string): string {
  return [
    "---",
    "name: dispatch-first",
    "description: Search Dispatch first.",
    "---",
    "",
    line,
    "",
  ].join("\n");
}

/**
 * Runs an ordinary session (the Envoy extension from this checkout, no Legion environment) through
 * `steps` on the real Oh My Pi, against one stand-in that is the model gateway, the Envoy listener
 * and, while Dispatch is on (`dispatch`, or the newest relaunch's), Dispatch. Each prompt is
 * answered `Answer N.`, each compaction summary call with `summary`. With `skill`, every life
 * loads a copy of the plugin (`pluginCopy`) whose dispatch-first skill file is `skill` until a
 * relaunch writes another. Returns the conversation's Messages requests and the summary calls, in
 * order.
 */
async function runSession(
  binary: string,
  steps: readonly Step[],
  options: { readonly dispatch: boolean; readonly summary?: string; readonly skill?: string }
): Promise<{ readonly turns: Request[]; readonly summaries: Request[] }> {
  const { home, workspace, sessions, root } = await ompRoot(binary, "dispatch-first-omp-", cleanup);
  const copy = options.skill === undefined ? undefined : await pluginCopy(root, options.skill);
  let dispatch = options.dispatch;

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
    // An unavailable open-asks read arms no run-end self-check, so every Messages request is a
    // turn of the conversation or a compaction's summary call.
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
    // The Envoy listener: registration and any read answer with an interest, and a registration
    // is answered the consumer the listener gave the session (`deliveryFor`), as every stand-in
    // listener of this repository answers one: the client refuses a registration answered no
    // delivery, which would leave this session's Envoy inbound unavailable.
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
    // Keep only the newest turn, so a short conversation still has something to summarize.
    "  keepRecentTokens: 1",
    "  methodOrder: [soft]",
  ]);

  // A prompt has settled at its terminal agent_end, a compaction at its RPC response.
  let settle: ((frame: object) => boolean) | undefined;
  let stepSettled = Promise.withResolvers<void>();
  const start = (args: readonly string[]) =>
    spawnRpc(
      binary,
      {
        extensions: [copy?.entry ?? path.join(import.meta.dir, "envoy.ts")],
        home,
        workspace,
        sessions,
        env: {
          ENVOY_URL: base,
          ...(dispatch ? { DISPATCH_URL: base, DISPATCH_TOKEN } : {}),
        },
        args,
        onFrame: (frame) => {
          if (settle?.(frame)) {
            settle = undefined;
            stepSettled.resolve();
          }
        },
      },
      cleanup
    );
  let rpc = start([]);
  for (const step of steps) {
    if ("relaunch" in step) {
      if (copy === undefined)
        throw new Error("a relaunch writes the skill of a plugin copy: pass `skill`");
      // omp exits once its stdin closes, and the next process resumes the session from its
      // transcript, as the pod's next life does.
      await rpc.end();
      await writeFile(copy.skill, step.relaunch);
      dispatch = step.dispatch ?? dispatch;
      rpc = start(["--resume", await resumeId(sessions)]);
      continue;
    }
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

// A `context` insertion lives only in the one request it was made for, so a skill inserted once
// would reach the first turn and be gone from the second. The compaction case is the other way
// it could drop out: the summary replaces the history the skill sat at the head of.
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
    // The third turn is sent over the compacted history: the summary, then the skill at the head
    // of what follows it, then the new question.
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

// A relaunch onto another plugin build (a pod update, `replace_pod`, a stale-plugin relaunch, an
// image move) loads another dispatch-first text. The session sends the text it sent before at the
// head, and the new text once after its last message (src/dispatch-first.ts), so the first
// request after the relaunch repeats every byte the last request before it sent. Both lives load
// one copy of the plugin, whose skill file the relaunch rewrites, so nothing else in the plugin
// moves.
test.skipIf(omp === undefined && !onActions)(
  "INFRA-6536 L2: the first request after a relaunch onto a build with another dispatch-first text repeats the last request before it and carries the new text at its tail",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const oldText = "SKILL-TEXT-A: search Dispatch before you act.";
    const newText = "SKILL-TEXT-B: search Dispatch, then read each hit.";
    const session = await runSession(
      omp,
      [
        { prompt: "First question." },
        { relaunch: skillFile(newText) },
        { prompt: "Second question." },
        { prompt: "Third question." },
      ],
      { dispatch: true, skill: skillFile(oldText) }
    );

    const [before, after, next, ...rest] = session.turns as [Request, Request, Request];
    expect(rest).toEqual([]);
    expect(describeDifference(firstRequestDifference(before.body, after.body))).toBeUndefined();
    const sent = before.body.messages;
    const resumed = after.body.messages;
    if (!Array.isArray(sent) || !Array.isArray(resumed)) {
      throw new Error("a request has no list of messages");
    }
    const tail = JSON.stringify(resumed.slice(sent.length));
    expect(tail).toContain(newText);
    expect(tail).not.toContain(oldText);
    // The new text goes once: the next request repeats this one, the new text where it went.
    expect(describeDifference(firstRequestDifference(after.body, next.body))).toBeUndefined();
    expect(JSON.stringify(next.body).split(newText)).toHaveLength(2);
  }
);

// A session started with Dispatch off and resumed with it on loads a skill text its requests never
// carried. The session recorded that they carried none, so no message at the head carries the
// skill until its next compaction, and the loaded text goes once after its last message
// (src/dispatch-first.ts): the first request after the relaunch repeats every byte the last
// request before it sent.
test.skipIf(omp === undefined && !onActions)(
  "K1 M1: a session started with Dispatch off and resumed with it on keeps its request prefix and gets the skill once as a tail notice",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const text = "SKILL-TEXT-A: search Dispatch before you act.";
    const session = await runSession(
      omp,
      [
        { prompt: "First question." },
        { prompt: "Second question." },
        { relaunch: skillFile(text), dispatch: true },
        { prompt: "Third question." },
        { prompt: "Fourth question." },
      ],
      { dispatch: false, skill: skillFile(text) }
    );

    const [first, before, after, next, ...rest] = session.turns as [
      Request,
      Request,
      Request,
      Request,
    ];
    expect(rest).toEqual([]);
    expect(markers(first)).toBe(0);
    expect(markers(before)).toBe(0);
    expect(describeDifference(firstRequestDifference(first.body, before.body))).toBeUndefined();
    expect(describeDifference(firstRequestDifference(before.body, after.body))).toBeUndefined();
    const sent = before.body.messages;
    const resumed = after.body.messages;
    if (!Array.isArray(sent) || !Array.isArray(resumed)) {
      throw new Error("a request has no list of messages");
    }
    expect(textsOf(resumed[0]).filter((text) => text.startsWith(DISPATCH_FIRST_MARKER))).toEqual(
      []
    );
    expect(JSON.stringify(resumed.slice(sent.length))).toContain(text);
    expect(describeDifference(firstRequestDifference(after.body, next.body))).toBeUndefined();
    expect(JSON.stringify(next.body).split(text)).toHaveLength(2);
  }
);

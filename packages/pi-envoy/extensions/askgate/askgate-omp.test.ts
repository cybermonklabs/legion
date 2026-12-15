import { afterEach, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { chmod, mkdir, readdir, readFile, symlink, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer";
import {
  type Block,
  type Cleanup,
  call,
  deliveryFor,
  messageStream,
  newestMessage,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  toolResultsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import charterFrame from "./askgate-system.md" with { type: "text" };
import ruleFrame from "./rule-check-system.md" with { type: "text" };

// AskGate on the real Oh My Pi: the loader resolves the gate's string-literal imports of the host's
// own modules (pi-ai, the session context, the settings, the fallback chains) only inside the
// binary, so only a real session shows that the gate binds, reviews a `dispatch ask` with the
// session's model and records one `advisor-gate` entry. LEGION_TEST_OMP names the binary, as in
// dispatch-first-omp.test.ts. A run without one skips, except on GitHub Actions.
//
// What these tests prove, and what they do not: the gate binds inside the binary, reads the call,
// asks the session's model, records its entry, and hands its note back where the agent reads it.
// The model is a stand-in that answers a scripted line, so nothing here is evidence about a real
// model's judgement; one `bash` form and one eval cell in each language are driven, not the
// grammar's range, which `askgate.test.ts` covers.
const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

/** The opening line of a frame file, as a provider request's JSON body writes it. The two checks'
 *  frames differ in it, and it is read from the file, so a reworded frame still matches. */
function openingInJson(frame: string): string {
  const opening = frame.trimStart().split("\n")[0] ?? "";
  if (opening === "") throw new Error("a frame file opens with no line");
  return JSON.stringify(opening).slice(1, -1);
}
/** The system prompt of a request the charter check sends: its own frame heads it. */
const isGateRequest = (request: Request): boolean =>
  JSON.stringify(request.body.system ?? "").includes(openingInJson(charterFrame));
/** The rules check's own frame, which a `dispatch ask` brings beside the charter call. */
const isRuleRequest = (request: Request): boolean =>
  JSON.stringify(request.body.system ?? "").includes(openingInJson(ruleFrame));

/** The scripted bash call: a `dispatch ask` by the stand-in's literal path, which the gate reads.
 * The path is one double-quoted word, which bash and the grammar both take as written when it
 * holds a blank, a `'` or a `?`; a single-quoted one with a `'` in it would hold `'\''`, whose
 * backslash the grammar does not take as literal. */
const ask = (dispatch: string) =>
  `"${dispatch}" ask --issue DSP-1 --question 'Ship the release today?'`;

/**
 * One later turn of the scripted model: its tool call, built from the Messages request that asks
 * for it, which holds the previous turn's tool results (`toolResultsIn`). It may change files on
 * disk first, so that the call it gives finds what the case staged.
 */
type LaterTurn = (dispatch: string, request: Request) => Block | Promise<Block>;

/** The real `dispatch` CLI's entry, which a case runs from source through a shim. */
const CLI_ENTRY = path.join(
  import.meta.dir,
  "..",
  "..",
  "..",
  "envoy-client",
  "bin",
  "dispatch.ts"
);
/** Where the fake Dispatch takes a `dispatch ask` for DSP-1. */
const ASKS = "/api/v1/issues/DSP-1/asks";
/** The Dispatch token the session is handed. */
const DISPATCH_TOKEN = fixtureSecret("dsp");

/**
 * One real session: a `dispatch` on disk, a stand-in model that answers `gateAnswer` to every
 * charter request, no match to every rules request, `firstTurn(dispatch)` to the session's first
 * turn, each of `laterTurns` in order to the turns after it and a line of text to the turn after
 * those, then one prompt run to its end. A later turn that throws gets that line of text instead,
 * so the session ends at once, and the case fails with its error once it has.
 * The `dispatch` is a stand-in whose --dry-run prints the arguments and whose send prints that it
 * sent, or, with `cli: "real"`, a shim that runs the real CLI from source against the fake Dispatch
 * the stand-in serves, which records each ask it takes. With `captureMarkers`, that shim first
 * copies every marker file in the CLI state root's marker stores into that directory, so the case
 * reads the marker the gate minted for a call after the CLI has consumed (removed) it.
 * `envoyJson` is the session's envoy.json, by default one that turns AskGate on, and `config`
 * lines are added to the profile's config.yml. `files` are written into the root, beside `bin/`,
 * and `skills` into the profile's user skills directory, each at its path relative to it, before
 * the session starts, and omp then starts with skill discovery on (`spawnRpc`'s `skills`).
 * `dispatchUrl` names another fake Dispatch. Gives back every request the stand-in took and where
 * the session file landed.
 */
async function runSession(options: {
  gateAnswer: string;
  firstTurn: (dispatch: string) => Block;
  laterTurns?: readonly LaterTurn[];
  cli?: "standin" | "real";
  captureMarkers?: string;
  envoyJson?: string;
  config?: readonly string[];
  files?: Readonly<Record<string, string>>;
  skills?: Readonly<Record<string, string>>;
  dispatchUrl?: string;
  /** OMP_ASKGATE for the session: unset leaves the defaults, block for a verdict, warn for checks. */
  mode?: "warn" | "block";
}): Promise<{ requests: Request[]; sessions: string }> {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  const { root, home, workspace, sessions } = await ompRoot(omp, "askgate-omp-", cleanup);

  // The `dispatch` the session calls by its literal path. The real one sets the transpiler-cache
  // key itself: an eval cell's kernel passes its child only the names it allows, and HOME is one
  // of them, so the key the harness gives omp does not reach the CLI that way.
  const dispatch = path.join(root, "bin", "dispatch");
  await mkdir(path.dirname(dispatch));
  await writeFile(
    dispatch,
    options.cli === "real"
      ? [
          "#!/bin/sh",
          `export BUN_RUNTIME_TRANSPILER_CACHE_PATH=${bunCacheOff.BUN_RUNTIME_TRANSPILER_CACHE_PATH}`,
          ...(options.captureMarkers === undefined
            ? []
            : [
                // The CLI state root as the CLI reads it (`sessionStateRoot`): here envoy.ts names
                // it in DISPATCH_STATE_DIR, under the profile's home. In it each process's store,
                // `askgate/<owner>/markers/`, whose temporary files start with a dot, which `*`
                // does not match.
                `state="\${DISPATCH_STATE_DIR:-\${XDG_STATE_HOME:-$HOME/.local/state}/dispatch}"`,
                'for marker in "$state"/askgate/*/markers/*; do',
                `  if [ -f "$marker" ]; then cp "$marker" "${options.captureMarkers}/"; fi`,
                "done",
              ]),
          `exec "${process.execPath}" "${CLI_ENTRY}" "$@"`,
          "",
        ].join("\n")
      : [
          "#!/bin/sh",
          'case " $* " in',
          '  *" --dry-run "*) printf \'{"issue":"DSP-1","question":"Ship the release today?"}\\n\' ;;',
          "  *) echo 'stand-in dispatch: sent' ;;",
          "esac",
          "",
        ].join("\n")
  );
  await chmod(dispatch, 0o755);
  await writeFile(
    path.join(root, "envoy.json"),
    options.envoyJson ?? `${JSON.stringify({ askgate: { enabled: true } })}\n`
  );
  for (const [name, text] of Object.entries(options.files ?? {}))
    await writeFile(path.join(root, name), text);
  for (const [name, text] of Object.entries(options.skills ?? {})) {
    const file = path.join(home, ".omp", "agent", "skills", name);
    await mkdir(path.dirname(file), { recursive: true });
    await writeFile(file, text);
  }

  let turns = 0;
  let turnFailure: { error: unknown } | undefined;
  const { requests, base } = serveStandin(cleanup, async (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      if (isRuleRequest({ path: url.pathname, body }))
        return new Response(
          messageStream([{ type: "text", text: '{"matches": [], "reason": ""}' }], "rules"),
          { headers: { "content-type": "text/event-stream" } }
        );
      if (isGateRequest({ path: url.pathname, body }))
        return new Response(messageStream([{ type: "text", text: options.gateAnswer }], "gate"), {
          headers: { "content-type": "text/event-stream" },
        });
      // A request that offers no tool is no turn of the session but a side call of the host's:
      // with skills on, the call that turns each skill's description into the catalog's one-line
      // hint, sent as the session starts.
      if (!Array.isArray(body.tools) || body.tools.length === 0)
        return new Response(messageStream([{ type: "text", text: "A hint." }], "side"), {
          headers: { "content-type": "text/event-stream" },
        });
      turns += 1;
      const later = options.laterTurns?.[turns - 2];
      let blocks: readonly Block[] = [{ type: "text", text: "Asked." }];
      if (turns === 1) blocks = [options.firstTurn(dispatch)];
      else if (later !== undefined && turnFailure === undefined)
        try {
          blocks = [await later(dispatch, { path: url.pathname, body })];
        } catch (error) {
          turnFailure = { error };
        }
      return new Response(messageStream(blocks, `turn_${turns}`), {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    // An unavailable open-asks read arms no run-end self-check.
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
    // The fake Dispatch takes an ask.
    if (url.pathname === ASKS)
      return Response.json({
        id: "ask-1",
        issue_key: "DSP-1",
        question: body.question,
        urgency: "med",
        advice: { issue_status: "in_progress", session_writes_since_human: 0, your_open_asks: [] },
      });
    // The Envoy listener: registration and any read answer with an interest, and a registration
    // is answered the consumer the listener gave the session (`deliveryFor`), as every stand-in
    // listener of this repository answers one: the client refuses a registration answered no
    // delivery, which would leave this session's Envoy inbound unavailable.
    const id = typeof body.session_id === "string" ? body.session_id : "";
    return Response.json({
      session_id: id,
      machine_id: "askgate-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, id),
    });
  });
  // With skills on, the session would also load every skill the plugin serves (the repository's
  // `skills/`, `resources_discover` in envoy.ts); `includeSkills` keeps only the case's own.
  const skillNames = [
    ...new Set(Object.keys(options.skills ?? {}).map((name) => name.split("/")[0])),
  ];
  await writeStandinProfile(home, base, [
    ...(options.config ?? []),
    ...(skillNames.length === 0
      ? []
      : ["skills:", `  includeSkills: ${JSON.stringify(skillNames)}`]),
  ]);

  let runEnded = Promise.withResolvers<void>();
  const rpc = spawnRpc(
    omp,
    {
      extensions: [path.join(import.meta.dir, "..", "envoy.ts")],
      home,
      workspace,
      sessions,
      skills: options.skills !== undefined,
      env: {
        ENVOY_URL: base,
        DISPATCH_URL: options.dispatchUrl ?? base,
        DISPATCH_TOKEN,
        ENVOY_CONFIG_FILE: path.join(root, "envoy.json"),
        ...(options.mode === undefined ? {} : { OMP_ASKGATE: options.mode }),
      },
      onFrame: (frame) => {
        if (
          "type" in frame &&
          frame.type === "agent_end" &&
          !("isTerminal" in frame && frame.isTerminal === false)
        )
          runEnded.resolve();
      },
    },
    cleanup
  );
  runEnded = Promise.withResolvers<void>();
  rpc.send({ type: "prompt", message: "Ask whether to ship." });
  await settled("the prompt's run to end", Promise.race([runEnded.promise, rpc.closed]));
  await rpc.end();
  if (turnFailure !== undefined) throw turnFailure.error;
  return { requests, sessions };
}

/** Every `advisor-gate` entry the session recorded, in order. Every line is parsed, the last one
 * included: `runSession` awaited `rpc.end()`, so nothing is still appending and a trailing
 * fragment is a defect that must throw rather than be withheld. */
async function gateEntries(sessions: string): Promise<unknown[]> {
  const files = (await readdir(sessions, { recursive: true })).filter((file) =>
    file.endsWith(".jsonl")
  );
  expect(files).toHaveLength(1);
  return (await readFile(path.join(sessions, files[0] ?? ""), "utf8"))
    .split("\n")
    .filter(Boolean)
    .map((line): unknown => JSON.parse(line))
    .flatMap((entry) =>
      typeof entry === "object" &&
      entry !== null &&
      "customType" in entry &&
      entry.customType === "advisor-gate" &&
      "data" in entry
        ? [entry.data]
        : []
    );
}

test.skipIf(omp === undefined && !onActions)(
  "a dispatch ask in a session with Dispatch on is reviewed once by the session's model, and one advisor-gate entry is recorded",
  async () => {
    const { requests, sessions } = await runSession({
      gateAnswer: '{"decision":"allow"}',
      firstTurn: (dispatch) => ({
        type: "tool_use",
        name: "bash",
        input: { command: ask(dispatch) },
      }),
    });

    const gate = requests.filter(
      (request) => request.path === "/anthropic/v1/messages" && isGateRequest(request)
    );
    expect(gate).toHaveLength(1);
    expect(JSON.stringify(gate[0]?.body.messages)).toContain("Ship the release today?");
    // The `dispatch ask` opens a new ask, so the rules check asks the model beside the charter check.
    const rules = requests.filter(
      (request) => request.path === "/anthropic/v1/messages" && isRuleRequest(request)
    );
    expect(rules).toHaveLength(1);
    // The request body is JSON, so the listed ask is looked for as JSON escapes it.
    expect(JSON.stringify(rules[0]?.body.messages)).toContain(
      JSON.stringify('<ask n="1" kind="ask">\nShip the release today?\n</ask>').slice(1, -1)
    );

    expect(await gateEntries(sessions)).toMatchObject([
      {
        tool: "dispatch_ask",
        outcome: "verdict",
        decision: "allow",
        model: "standin/standin-model",
        ruleOutcome: "none",
        ruleModel: "standin/standin-model",
        target: "dispatch_ask issue=DSP-1",
      },
    ]);
  }
);

// A write an eval cell makes reaches the gate through the tool bridge, which calls the tool with no
// loop context, so the note of a write that went out unreviewed was dropped: the agent was told
// nothing. The note rides on the call's own result now, so the next model request holds it. A JS
// cell runs in a worker of the Oh My Pi process; a Python cell runs in a Python process of its own
// and reaches the same bridge over HTTP, so each language gets a case. The Python runner needs only
// the standard library and a `python3` on PATH.
for (const [language, code] of [
  ["js", (command: string) => `return await tool.bash({ command: ${JSON.stringify(command)} })`],
  ["py", (command: string) => `print(await tool.bash({"command": ${JSON.stringify(command)}}))`],
] as const)
  test.skipIf(omp === undefined && !onActions)(
    `a write a ${language} eval cell makes, whose review gives no verdict, tells the next model request it went out unreviewed`,
    async () => {
      const { requests, sessions } = await runSession({
        // No JSON verdict on the last line: the gate reaches no verdict and the write posts
        // unreviewed.
        gateAnswer: "The call looks fine to me.",
        firstTurn: (dispatch) => ({
          type: "tool_use",
          name: "eval",
          input: { language, code: code(ask(dispatch)) },
        }),
      });

      const main = requests.filter(
        (request) =>
          request.path === "/anthropic/v1/messages" &&
          !isGateRequest(request) &&
          !isRuleRequest(request)
      );
      expect(main.length).toBeGreaterThanOrEqual(2);
      const next = JSON.stringify(main.at(-1)?.body.messages);
      expect(next).toContain("AskGate did not review this Dispatch write");
      expect(next).toContain("The call ran unreviewed.");
      expect(next).toContain("stand-in dispatch: sent");

      expect(await gateEntries(sessions)).toMatchObject([
        { tool: "dispatch_ask", outcome: "no-verdict", decision: "allow" },
      ]);
    }
  );

// AskGate's enforcement at the CLI, on the real binary with the real CLI and a fake Dispatch: the
// gate reviews a literal call, mints its marker, and the CLI consumes it and posts once. Every
// other form reaches the CLI with no marker and is refused before it sends, which the CLI logs and
// pi-envoy records as an `unmarked` entry. With the switch off nothing asks any form for a marker.
const REFUSED = "dispatch ask was not called: AskGate is on for this session";
/** The CLI's own line that the ask is stored: a command that failed after its post posted once too. */
const ASKED = "Asked ask-1 on DSP-1";
/** The ask's argument vector as a JS or Python list literal, the CLI called by its path. */
const askArgv = (dispatch: string) =>
  JSON.stringify([dispatch, "ask", "--issue", "DSP-1", "--question", "Ship the release today?"]);
const asksPosted = (requests: readonly Request[]) =>
  requests.filter((request) => request.path === ASKS).length;
/** The messages of the last turn of the conversation, which hold the call's result. */
const lastTurn = (requests: readonly Request[]) =>
  JSON.stringify(
    requests
      .filter(
        (request) =>
          request.path === "/anthropic/v1/messages" &&
          !isGateRequest(request) &&
          !isRuleRequest(request)
      )
      .at(-1)?.body.messages
  );
const PYTHON_PASSTHROUGH = ["eval:", "  envPassthrough:", "    prefixes: [DISPATCH_, ENVOY_]"];

test.skipIf(omp === undefined && !onActions)(
  "the real CLI: a literal dispatch ask is reviewed, carries its marker and posts once",
  async () => {
    const { requests, sessions } = await runSession({
      cli: "real",
      gateAnswer: '{"decision":"allow"}',
      firstTurn: (dispatch) => ({
        type: "tool_use",
        name: "bash",
        input: { command: ask(dispatch) },
      }),
    });
    expect(asksPosted(requests)).toBe(1);
    expect(lastTurn(requests)).toContain(ASKED);
    expect(lastTurn(requests)).not.toContain(REFUSED);
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_ask", outcome: "verdict", decision: "allow" },
    ]);
  }
);

/** A fake Dispatch that takes a markdown upload to DSP-1 and records the bytes of each, behind
 *  Dispatch's keyed layer (`keyedLayer`), so each 2xx names the write's key back as Dispatch's own
 *  answers do. Gives back its URL and the uploads, in order. */
function uploadFake(): { readonly url: string; readonly uploads: readonly string[] } {
  const uploads: string[] = [];
  const fake = Bun.serve({
    port: 0,
    fetch: keyedLayer(async (request: globalThis.Request) => {
      const route = new URL(request.url).pathname;
      // The upload of a Markdown --path file first asks the file round trip about its bytes
      // (POST /api/v1/markdown/file-round-trip), which this fake answers 503 below, so the
      // check goes unchecked and the upload goes on. It then reads the issue's own documents
      // before it posts, so it can refuse a name the issue already carries, and an empty list
      // lets it through.
      if (request.method === "GET" && route === "/api/v1/issues/DSP-1/artifacts") {
        return Response.json([]);
      }
      if (request.method === "POST" && route === "/api/v1/issues/DSP-1/artifacts") {
        const file = (await request.formData()).get("file");
        uploads.push(file instanceof Blob ? await file.text() : "");
        return Response.json({
          artifact: { id: "artifact-1", issue_key: "DSP-1", name: "brief.md", slug: "brief-md" },
          version: { number: 1 },
        });
      }
      // An unavailable open-asks read arms no run-end self-check.
      return new Response("unavailable", { status: 503 });
    }),
  });
  cleanup.push(() => fake.stop(true));
  return { url: `http://127.0.0.1:${fake.port}`, uploads };
}

test.skipIf(omp === undefined && !onActions)(
  "the real CLI: a markdown upload by --path asks no model, carries its marker and posts its bytes once",
  async () => {
    const brief = "# Brief\n\nShip the release today.\n";
    const fake = uploadFake();
    const { requests, sessions } = await runSession({
      cli: "real",
      gateAnswer: '{"decision":"allow"}',
      dispatchUrl: fake.url,
      files: { "brief.md": brief },
      firstTurn: (dispatch) => ({
        type: "tool_use",
        name: "bash",
        input: {
          command: `"${dispatch}" artifact --issue DSP-1 --name brief.md --path "${path.join(path.dirname(path.dirname(dispatch)), "brief.md")}"`,
        },
      }),
    });
    // An upload gets no charter call, and a document with no ask block no rules call either.
    expect(requests.filter(isGateRequest)).toEqual([]);
    expect(requests.filter(isRuleRequest)).toEqual([]);
    expect(fake.uploads).toEqual([brief]);
    // The command's own line that the upload is stored: a command that failed after its post
    // (an answer that names no key back, say) still posted the bytes once.
    expect(lastTurn(requests)).toContain("Uploaded brief.md as version 1");
    expect(lastTurn(requests)).not.toContain("was not called");
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_artifact", outcome: "verdict", decision: "allow" },
    ]);
  }
);

// Internal URLs as a gated write's file operand, in a real session in block mode with the real CLI
// and a fake Dispatch. For a `local://` file and the caller's own `artifact://` file, the path
// AskGate read, which the marker it minted names, is the path the bash tool gives the command
// (`realpath` of the URL in a bash call of the same session), and AskGate found it from the
// caller's own context: the CLI consumes that marker and posts the file's bytes once. A
// `skill://` file is refused, since its path depends on session state the extension context does
// not give, and so are a `local://` link to it and a `local://` URL with a `..` segment. What these
// rows do not cover: `agent://`, `memory://`, `vault://` and `attachment://` are refused the same
// way as `skill://`, which the unit rows of askgate.test.ts show.

/** Where the shim of a row that reads the gate's marker copies it (`captureMarkers`). */
const markerCaptures = temporaryDirectories("askgate-markers-");
/** A user skill of the test's home, with a file beside its SKILL.md. */
const SKILL = "askgate-question";
const SKILL_FILES = {
  [`${SKILL}/SKILL.md`]: `---\nname: ${SKILL}\ndescription: A question kept beside a skill.\n---\n\n# Question\n`,
  [`${SKILL}/question.md`]: "Ship the release today?",
};

/** The host's bash tool adds this line, after blank lines, to the result of a call that ran long;
 *  it is the host's footer, not the command's output, and its presence follows the runner's speed. */
const WALL_TIME_FOOTER = /\n+Wall time: \d+(?:\.\d+)? seconds(?=\n|$)/u;

/** The text of the previous turn's one tool call, which `request` carries back, without the host's
 *  wall-time footer; a call that failed, or none, throws, naming what came back. */
function previousResult(request: Request): string {
  const result = toolResultsIn(request).at(-1);
  if (result === undefined || result.is_error)
    throw new Error(`the previous turn's call gave no result: ${JSON.stringify(result)}`);
  return result.text.replace(WALL_TIME_FOOTER, "");
}

const fileSha256 = async (file: string) =>
  createHash("sha256")
    .update(await readFile(file))
    .digest("hex");

/** The `files` of the one marker the shim copied into `capture`: the gate mints one for the call,
 *  and the shim copies it before the CLI consumes it. */
async function capturedMarkerFiles(capture: string): Promise<unknown> {
  const names = await readdir(capture);
  expect(names).toHaveLength(1);
  const marker: unknown = JSON.parse(await readFile(path.join(capture, names[0] ?? ""), "utf8"));
  return typeof marker === "object" && marker !== null && "files" in marker
    ? marker.files
    : undefined;
}

/** The text the one charter review read: what follows the last `### Gate request` of its newest
 *  message. */
function reviewedText(requests: readonly Request[]): string | undefined {
  const reviews = requests.filter(isGateRequest);
  expect(reviews).toHaveLength(1);
  return newestMessage(reviews[0]?.body ?? {})
    .split("### Gate request")
    .at(-1);
}

/** The text the gate read of the session's one upload, which its entry records: an upload gets no
 *  charter call, so no gate request carries it. */
async function uploadReadText(requests: readonly Request[], sessions: string): Promise<string> {
  expect(requests.filter(isGateRequest)).toEqual([]);
  const [entry] = await gateEntries(sessions);
  return typeof entry === "object" &&
    entry !== null &&
    "reviewedText" in entry &&
    typeof entry.reviewedText === "string"
    ? entry.reviewedText
    : "";
}

test.skipIf(omp === undefined && !onActions)(
  "the real CLI: a dispatch ask by --question-file local://q.md, a file the file tool wrote, posts its text once, and its marker names the path the bash tool gives the command",
  async () => {
    const question = "Ship the release today?";
    const capture = markerCaptures();
    let located = "";
    const { requests, sessions } = await runSession({
      cli: "real",
      mode: "block",
      captureMarkers: capture,
      gateAnswer: '{"decision":"allow"}',
      firstTurn: () => call("write", { path: "local://q.md", content: question }),
      laterTurns: [
        () => call("bash", { command: "realpath local://q.md" }),
        (dispatch, request) => {
          located = previousResult(request).trim();
          return call("bash", {
            command: `${dispatch} ask --issue DSP-1 --question-file local://q.md`,
          });
        },
      ],
    });
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_ask", outcome: "verdict", decision: "allow" },
    ]);
    expect(await readFile(located, "utf8")).toBe(question);
    expect(
      requests.filter((request) => request.path === ASKS).map((request) => request.body.question)
    ).toEqual([question]);
    expect(lastTurn(requests)).toContain(ASKED);
    expect(lastTurn(requests)).not.toContain(REFUSED);
    expect(await capturedMarkerFiles(capture)).toEqual([
      { flag: "--question-file", operand: located, sha256: await fileSha256(located) },
    ]);
  }
);

test.skipIf(omp === undefined && !onActions)(
  "the real CLI: a markdown upload by --path local://brief.md, a file the file tool wrote, posts its bytes once, and its marker names the path the bash tool gives the command",
  async () => {
    const brief = "# Brief\n\nShip the release today.\n";
    const fake = uploadFake();
    const capture = markerCaptures();
    let located = "";
    const { requests, sessions } = await runSession({
      cli: "real",
      mode: "block",
      captureMarkers: capture,
      gateAnswer: '{"decision":"allow"}',
      dispatchUrl: fake.url,
      firstTurn: () => call("write", { path: "local://brief.md", content: brief }),
      laterTurns: [
        () => call("bash", { command: "realpath local://brief.md" }),
        (dispatch, request) => {
          located = previousResult(request).trim();
          return call("bash", {
            command: `${dispatch} artifact --issue DSP-1 --name brief.md --path local://brief.md`,
          });
        },
      ],
    });
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_artifact", outcome: "verdict", decision: "allow" },
    ]);
    expect(await readFile(located, "utf8")).toBe(brief);
    expect(fake.uploads).toEqual([brief]);
    expect(lastTurn(requests)).toContain("Uploaded brief.md as version 1");
    expect(lastTurn(requests)).not.toContain("was not called");
    expect(await capturedMarkerFiles(capture)).toEqual([
      { flag: "--path", operand: located, sha256: await fileSha256(located) },
    ]);
  }
);

test.skipIf(omp === undefined && !onActions)(
  "the real CLI: an extensionless upload by --path local://brief%2Emd is gated, posts its bytes once, and its marker names the path the bash tool gives the command",
  async () => {
    const brief = "# Brief\n\nShip the release today.\n";
    const fake = uploadFake();
    const capture = markerCaptures();
    let located = "";
    const { requests, sessions } = await runSession({
      cli: "real",
      mode: "block",
      captureMarkers: capture,
      gateAnswer: '{"decision":"allow"}',
      dispatchUrl: fake.url,
      firstTurn: () => call("write", { path: "local://brief.md", content: brief }),
      laterTurns: [
        () => call("bash", { command: "realpath local://brief%2Emd" }),
        (dispatch, request) => {
          located = previousResult(request).trim();
          return call("bash", {
            command: `${dispatch} artifact --issue DSP-1 --name brief --path local://brief%2Emd`,
          });
        },
      ],
    });
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_artifact", outcome: "verdict", decision: "allow" },
    ]);
    expect(await readFile(located, "utf8")).toBe(brief);
    expect(fake.uploads).toEqual([brief]);
    expect(lastTurn(requests)).toContain("Uploaded brief.md as version 1");
    expect(lastTurn(requests)).not.toContain("was not called");
    expect(await capturedMarkerFiles(capture)).toEqual([
      { flag: "--path", operand: located, sha256: await fileSha256(located) },
    ]);
  }
);

test.skipIf(omp === undefined && !onActions)(
  "the real CLI: --name local://brief%2Emd with --path ../bytes.txt reads and posts the source bytes, and its marker binds only the source",
  async () => {
    const brief = "# Brief\n\nShip the actual upload source today.\n";
    const decoy = "The name target is not the upload source.";
    const fake = uploadFake();
    const capture = markerCaptures();
    let named = "";
    let source = "";
    const { requests, sessions } = await runSession({
      cli: "real",
      mode: "block",
      captureMarkers: capture,
      gateAnswer: '{"decision":"allow"}',
      dispatchUrl: fake.url,
      files: { "bytes.txt": brief },
      firstTurn: () => call("write", { path: "local://brief.md", content: decoy }),
      laterTurns: [
        () => call("bash", { command: "realpath local://brief%2Emd" }),
        (dispatch, request) => {
          named = previousResult(request).trim();
          source = path.join(path.dirname(path.dirname(dispatch)), "bytes.txt");
          return call("bash", {
            command: `${dispatch} artifact --issue DSP-1 --name local://brief%2Emd --path ../bytes.txt`,
          });
        },
      ],
    });
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_artifact", outcome: "verdict", decision: "allow" },
    ]);
    const read = await uploadReadText(requests, sessions);
    expect(read).toContain(`"content": ${JSON.stringify(brief)}`);
    expect(read).not.toContain(decoy);
    expect(await readFile(named, "utf8")).toBe(decoy);
    expect(fake.uploads).toEqual([brief]);
    expect(lastTurn(requests)).toContain("Uploaded brief.md as version 1");
    expect(lastTurn(requests)).not.toContain("was not called");
    expect(await capturedMarkerFiles(capture)).toEqual([
      { flag: "--path", operand: "../bytes.txt", sha256: await fileSha256(source) },
    ]);
  }
);

// A leading `cd /` in a real session, with the real CLI and a fake Dispatch: in a call with no
// `cwd` of its own the bash tool takes that `cd` as the command's directory, the filesystem root,
// and in a call with one the shell's own `cd` goes there. The upload names its source by the
// source's absolute path without the leading slash, a path only `/` resolves to the source, and a
// decoy of other Markdown sits at that same path under the directory the call starts in.

/** Where a row keeps the source it uploads by its path from the filesystem root. */
const rootSources = temporaryDirectories("askgate-root-source-");

for (const row of [
  { mode: "block", cwd: undefined, where: "without a tool cwd" },
  { mode: "warn", cwd: undefined, where: "without a tool cwd" },
  { mode: "block", cwd: "tool-dir", where: "with an explicit tool cwd" },
] as const)
  test.skipIf(omp === undefined && !onActions)(
    `the real CLI in ${row.mode} mode: cd / ${row.where} reads, binds and uploads the root-relative source, not the tool-directory decoy`,
    async () => {
      const brief = "# Brief\n\nShip the source the filesystem root reaches.\n";
      const decoyLine = "The copy under the directory the call starts in.";
      const source = path.join(rootSources(), "brief.md");
      await writeFile(source, brief);
      const relative = source.slice(1);
      const fake = uploadFake();
      const capture = markerCaptures();
      const { requests, sessions } = await runSession({
        cli: "real",
        mode: row.mode,
        captureMarkers: capture,
        gateAnswer: '{"decision":"allow"}',
        dispatchUrl: fake.url,
        firstTurn: () => call("bash", { command: "pwd -P" }),
        laterTurns: [
          async (dispatch, request) => {
            // The session's workspace, inside the root this case's session owns.
            const workspace = previousResult(request).trim();
            const decoy = path.join(workspace, row.cwd ?? "", relative);
            await mkdir(path.dirname(decoy), { recursive: true });
            await writeFile(decoy, `# Decoy\n\n${decoyLine}\n`);
            return call("bash", {
              command: `cd / && ${dispatch} artifact --issue DSP-1 --name brief.md --path ${relative}`,
              ...(row.cwd === undefined ? {} : { cwd: row.cwd }),
            });
          },
        ],
      });
      const read = await uploadReadText(requests, sessions);
      expect(read).toContain(`"content": ${JSON.stringify(brief)}`);
      expect(read).not.toContain(decoyLine);
      expect(await capturedMarkerFiles(capture)).toEqual([
        { flag: "--path", operand: relative, sha256: await fileSha256(source) },
      ]);
      expect(fake.uploads).toEqual([brief]);
      expect(lastTurn(requests)).toContain("Uploaded brief.md as version 1");
      expect(lastTurn(requests)).not.toContain("was not called");
      expect(await gateEntries(sessions)).toMatchObject([
        { tool: "dispatch_artifact", outcome: "verdict", decision: "allow" },
      ]);
    }
  );

// The file tool refuses a name that ends in a read selector (`:1-2`), so the test process writes
// both files into the session's local root. The bash tool peels no selector off a URL argument:
// `local://notes.md:1-2` is the file of that name, not lines 1-2 of `notes.md`.
test.skipIf(omp === undefined && !onActions)(
  "the real CLI: a dispatch ask by --question-file local://notes.md:1-2 posts the text of the file of that name, not of notes.md, and its marker names the path the bash tool gives the command",
  async () => {
    const plain = "The text of notes.md.";
    const suffixed = "Ship the release today?";
    const capture = markerCaptures();
    let root = "";
    let located = "";
    const { requests, sessions } = await runSession({
      cli: "real",
      mode: "block",
      captureMarkers: capture,
      gateAnswer: '{"decision":"allow"}',
      firstTurn: () => call("bash", { command: "realpath local://" }),
      laterTurns: [
        async (_dispatch, request) => {
          root = previousResult(request).trim();
          await writeFile(path.join(root, "notes.md"), plain);
          await writeFile(path.join(root, "notes.md:1-2"), suffixed);
          return call("bash", { command: "realpath local://notes.md:1-2" });
        },
        (dispatch, request) => {
          located = previousResult(request).trim();
          return call("bash", {
            command: `${dispatch} ask --issue DSP-1 --question-file local://notes.md:1-2`,
          });
        },
      ],
    });
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_ask", outcome: "verdict", decision: "allow" },
    ]);
    expect(located).toBe(path.join(root, "notes.md:1-2"));
    expect(
      requests.filter((request) => request.path === ASKS).map((request) => request.body.question)
    ).toEqual([suffixed]);
    expect(lastTurn(requests)).toContain(ASKED);
    expect(lastTurn(requests)).not.toContain(REFUSED);
    expect(await capturedMarkerFiles(capture)).toEqual([
      { flag: "--question-file", operand: located, sha256: await fileSha256(located) },
    ]);
  }
);

test.skipIf(omp === undefined && !onActions)(
  "a dispatch ask by --question-file skill://<name>/question.md, a file the bash tool gives the command, is refused as unreadable and posts nothing",
  async () => {
    let located = "";
    const { requests, sessions } = await runSession({
      cli: "real",
      mode: "block",
      gateAnswer: '{"decision":"allow"}',
      skills: SKILL_FILES,
      firstTurn: () => call("bash", { command: `realpath skill://${SKILL}/question.md` }),
      laterTurns: [
        (dispatch, request) => {
          located = previousResult(request).trim();
          return call("bash", {
            command: `${dispatch} ask --issue DSP-1 --question-file skill://${SKILL}/question.md`,
          });
        },
      ],
    });
    // The URL names a real file, which the command would read.
    expect(await readFile(located, "utf8")).toBe(SKILL_FILES[`${SKILL}/question.md`]);
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_ask", outcome: "unreadable", decision: "revise", verdictMode: "block" },
    ]);
    expect(lastTurn(requests)).toContain("is an Oh My Pi `skill://` URL");
    expect(lastTurn(requests)).toContain(`\`realpath skill://${SKILL}/question.md\``);
    expect(asksPosted(requests)).toBe(0);
  }
);

// The `local` handler's own lookup finds no file behind a link whose literal target is a URL,
// and AskGate asks no other: the bash tool follows such a link into the `skill://` file, which
// AskGate never reads.
test.skipIf(omp === undefined && !onActions)(
  "a dispatch ask by --question-file local://to-skill.md, a symbolic link to a skill:// URL, is refused as unreadable and posts nothing",
  async () => {
    let followed = "";
    const { requests, sessions } = await runSession({
      cli: "real",
      mode: "block",
      gateAnswer: '{"decision":"allow"}',
      skills: SKILL_FILES,
      firstTurn: () => call("bash", { command: "realpath local://" }),
      laterTurns: [
        async (_dispatch, request) => {
          const root = previousResult(request).trim();
          await symlink(`skill://${SKILL}/question.md`, path.join(root, "to-skill.md"));
          return call("bash", { command: "realpath local://to-skill.md" });
        },
        (dispatch, request) => {
          followed = previousResult(request).trim();
          return call("bash", {
            command: `${dispatch} ask --issue DSP-1 --question-file local://to-skill.md`,
          });
        },
      ],
    });
    // The bash tool gives the command the skill's file.
    expect(await readFile(followed, "utf8")).toBe(SKILL_FILES[`${SKILL}/question.md`]);
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_ask", outcome: "unreadable", decision: "revise", verdictMode: "block" },
    ]);
    // The `local` handler's lookup found no file behind the link.
    expect(lastTurn(requests)).toContain("which does not exist");
    expect(asksPosted(requests)).toBe(0);
  }
);

test.skipIf(omp === undefined && !onActions)(
  "a dispatch ask by --question-file local://dir/../notes.md is refused as unreadable and posts nothing, though the bash tool gives the command notes.md",
  async () => {
    const question = "Ship the release today?";
    let located = "";
    const { requests, sessions } = await runSession({
      cli: "real",
      mode: "block",
      gateAnswer: '{"decision":"allow"}',
      firstTurn: () => call("write", { path: "local://notes.md", content: question }),
      laterTurns: [
        // `dir/` is in the local root too, so the kernel could resolve the `..` as written.
        () => call("write", { path: "local://dir/kept.md", content: "Kept." }),
        () => call("bash", { command: "realpath local://dir/../notes.md" }),
        (dispatch, request) => {
          located = previousResult(request).trim();
          return call("bash", {
            command: `${dispatch} ask --issue DSP-1 --question-file local://dir/../notes.md`,
          });
        },
      ],
    });
    expect(await readFile(located, "utf8")).toBe(question);
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_ask", outcome: "unreadable", decision: "revise", verdictMode: "block" },
    ]);
    expect(lastTurn(requests)).toContain("`realpath local://dir/../notes.md`");
    expect(asksPosted(requests)).toBe(0);
  }
);

// The session saves a bash call's whole output as an artifact once it passes the spill threshold
// (`tools.artifactSpillThreshold`, in KB, 50 by default), and the result's footer names it. The row
// lowers the threshold to 10 KB, so that `seq 1 4000`'s 18,893 bytes spill and the question stays
// within the 32,000 characters an ask holds in Dispatch (`DISPATCH_EVENT_BODY_MAX`).
test.skipIf(omp === undefined && !onActions)(
  "the real CLI: a dispatch ask by --question-file artifact://<id>, the saved output of the session's own bash call, posts its bytes once, and its marker names the path the bash tool gives the command",
  async () => {
    const output = Array.from({ length: 4000 }, (_, at) => `${at + 1}\n`).join("");
    const capture = markerCaptures();
    let artifact = "";
    let located = "";
    const { requests, sessions } = await runSession({
      cli: "real",
      mode: "block",
      captureMarkers: capture,
      gateAnswer: '{"decision":"allow"}',
      config: ["tools:", "  artifactSpillThreshold: 10"],
      firstTurn: () => call("bash", { command: "seq 1 4000" }),
      laterTurns: [
        (_dispatch, request) => {
          const text = previousResult(request);
          // At this threshold the host also saves the formatted preview as an artifact; its
          // raw-output footer names the artifact holding the command's bytes.
          const id = /\[raw output: artifact:\/\/(\d+)\]/.exec(text)?.[1];
          if (id === undefined)
            throw new Error(`the call's result names no artifact: ${text.slice(-400)}`);
          artifact = `artifact://${id}`;
          return call("bash", { command: `realpath ${artifact}` });
        },
        (dispatch, request) => {
          located = previousResult(request).trim();
          return call("bash", {
            command: `${dispatch} ask --issue DSP-1 --question-file ${artifact}`,
          });
        },
      ],
    });
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_ask", outcome: "verdict", decision: "allow" },
    ]);
    expect(await readFile(located, "utf8")).toBe(output);
    expect(
      requests.filter((request) => request.path === ASKS).map((request) => request.body.question)
    ).toEqual([output]);
    expect(lastTurn(requests)).toContain(ASKED);
    expect(lastTurn(requests)).not.toContain(REFUSED);
    expect(await capturedMarkerFiles(capture)).toEqual([
      { flag: "--question-file", operand: located, sha256: await fileSha256(located) },
    ]);
  }
);

// An internal URL as the value of an ordinary argument (`--question <URL>`), in a real session
// with the real CLI and a fake Dispatch. The bash tool gives the command a host path in place of
// such a word, so a review of the URL as written would judge text the command never posts. For a
// `local://` file the session holds, AskGate resolves the word as the bash tool does: the model
// reviews the path, and the CLI consumes the marker that keys it and posts it. For a `skill://`
// file and for a `local://` URL no file backs, AskGate cannot tell the word the command
// receives: it asks no model, block mode refuses the call, and warn mode lets it post,
// unreviewed, the path the bash tool gives.
test.skipIf(omp === undefined && !onActions)(
  "the real CLI: a dispatch ask by --question local://note.md, a file the file tool wrote, posts the path the bash tool gives the command, which the model reviewed, with one verdict and no unmarked entry",
  async () => {
    let located = "";
    const { requests, sessions } = await runSession({
      cli: "real",
      mode: "block",
      gateAnswer: '{"decision":"allow"}',
      firstTurn: () => call("write", { path: "local://note.md", content: "A note." }),
      laterTurns: [
        () => call("bash", { command: "realpath local://note.md" }),
        (dispatch, request) => {
          located = previousResult(request).trim();
          return call("bash", {
            command: `${dispatch} ask --issue DSP-1 --question local://note.md`,
          });
        },
      ],
    });
    // One entry: the review's. The CLI consumed the marker, so it logged no unmarked write.
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_ask", outcome: "verdict", decision: "allow" },
    ]);
    expect(path.isAbsolute(located)).toBe(true);
    const reviewed = reviewedText(requests);
    const question = JSON.stringify(`"question": ${JSON.stringify(located)}`).slice(1, -1);
    expect(reviewed).toContain(question);
    expect(reviewed).not.toContain("local://note.md");
    expect(
      requests.filter((request) => request.path === ASKS).map((request) => request.body.question)
    ).toEqual([located]);
    expect(lastTurn(requests)).toContain(ASKED);
    expect(lastTurn(requests)).not.toContain(REFUSED);
  }
);

for (const row of [
  {
    what: "skill://<name>/question.md, a file the bash tool gives the command",
    url: `skill://${SKILL}/question.md`,
    locate: `realpath skill://${SKILL}/question.md`,
    skills: SKILL_FILES,
  },
  {
    what: "local://inline-missing.md, which no file backs",
    url: "local://inline-missing.md",
    // The bash tool gives the path of the URL's name under the session's local root.
    locate: "realpath local://",
    leaf: "inline-missing.md",
  },
])
  for (const mode of ["block", "warn"] as const)
    test.skipIf(omp === undefined && !onActions)(
      `the real CLI in ${mode} mode: a dispatch ask by --question ${row.what}, asks no model and ${mode === "block" ? "is refused as unreadable, posting nothing" : "posts, unreviewed, the path the bash tool gives the command"}`,
      async () => {
        let located = "";
        const { requests, sessions } = await runSession({
          cli: "real",
          mode,
          gateAnswer: '{"decision":"allow"}',
          ...(row.skills === undefined ? {} : { skills: row.skills }),
          firstTurn: () => call("bash", { command: row.locate }),
          laterTurns: [
            (dispatch, request) => {
              located = path.join(previousResult(request).trim(), row.leaf ?? "");
              return call("bash", {
                command: `${dispatch} ask --issue DSP-1 --question ${row.url}`,
              });
            },
          ],
        });
        expect(path.isAbsolute(located)).toBe(true);
        // Neither the charter check nor the rules check asked the model.
        expect(requests.filter(isGateRequest)).toHaveLength(0);
        expect(requests.filter(isRuleRequest)).toHaveLength(0);
        const entries = await gateEntries(sessions);
        const unreadable = { tool: "dispatch_ask", outcome: "unreadable", verdictMode: mode };
        const questions = requests
          .filter((request) => request.path === ASKS)
          .map((request) => request.body.question);
        const turn = lastTurn(requests);
        expect(turn).toContain(row.url);
        if (mode === "block") {
          expect(entries).toMatchObject([{ ...unreadable, decision: "revise" }]);
          expect(questions).toEqual([]);
        } else {
          // The marker of an unreviewed call keys the URL as written, so the CLI finds none for
          // the path it receives: it posts with its warning, and pi-envoy records that write.
          expect(entries).toMatchObject([
            { ...unreadable, decision: "allow" },
            { tool: "dispatch_ask", outcome: "unmarked", decision: "allow", verdictMode: "warn" },
          ]);
          expect(questions).toEqual([located]);
          expect(turn).toContain(ASKED);
        }
      }
    );

for (const [form, firstTurn, config] of [
  [
    "python3 -c under bash",
    (dispatch: string): Block => ({
      type: "tool_use",
      name: "bash",
      input: {
        command: `python3 -c ${shellQuote(`import subprocess; subprocess.run(${askArgv(dispatch)})`)}`,
      },
    }),
    [],
  ],
  [
    "a Python eval cell's subprocess.run",
    (dispatch: string): Block => ({
      type: "tool_use",
      name: "eval",
      input: {
        language: "py",
        code: `import subprocess\nr = subprocess.run(${askArgv(dispatch)}, capture_output=True, text=True)\nprint(r.stdout)`,
      },
    }),
    PYTHON_PASSTHROUGH,
  ],
  [
    "a JS eval cell's Bun.spawnSync",
    (dispatch: string): Block => ({
      type: "tool_use",
      name: "eval",
      input: {
        language: "js",
        code: `const r = Bun.spawnSync(${askArgv(dispatch)});\nreturn new TextDecoder().decode(r.stdout);`,
      },
    }),
    [],
  ],
] as const)
  test.skipIf(omp === undefined && !onActions)(
    `the real CLI refuses a gated write from ${form}, which carries no marker, once the session chose block`,
    async () => {
      const { requests, sessions } = await runSession({
        cli: "real",
        gateAnswer: '{"decision":"allow"}',
        firstTurn,
        config,
        mode: "block",
      });
      expect(asksPosted(requests)).toBe(0);
      expect(lastTurn(requests)).toContain(REFUSED);
      // The gate read no call; the CLI's refusal is recorded from its ledger.
      expect(await gateEntries(sessions)).toMatchObject([
        { tool: "dispatch_ask", outcome: "unmarked", decision: "revise", verdictMode: "block" },
      ]);
    }
  );

// The CLI's checks default to warn: in a session that chose no mode, a gated write with no marker
// posts with its warning, and pi-envoy records an `unmarked` entry for the report.
test.skipIf(omp === undefined && !onActions)(
  "the real CLI posts a gated write with no marker, with its warning, when the session chose no mode",
  async () => {
    const { requests, sessions } = await runSession({
      cli: "real",
      gateAnswer: '{"decision":"allow"}',
      firstTurn: (dispatch) => ({
        type: "tool_use",
        name: "bash",
        input: {
          command: `python3 -c ${shellQuote(`import subprocess; subprocess.run(${askArgv(dispatch)})`)}`,
        },
      }),
    });
    expect(asksPosted(requests)).toBe(1);
    expect(lastTurn(requests)).toContain(ASKED);
    expect(lastTurn(requests)).not.toContain(REFUSED);
    expect(lastTurn(requests)).toContain("AskGate is on for this session in warn mode");
    expect(await gateEntries(sessions)).toMatchObject([
      { tool: "dispatch_ask", outcome: "unmarked", decision: "allow", verdictMode: "warn" },
    ]);
  }
);

test.skipIf(omp === undefined && !onActions)(
  "with no askgate section no record is written, and python3 -c under bash posts once in block mode",
  async () => {
    const { requests, sessions } = await runSession({
      cli: "real",
      envoyJson: "{}\n",
      mode: "block",
      gateAnswer: '{"decision":"allow"}',
      firstTurn: (dispatch) => ({
        type: "tool_use",
        name: "bash",
        input: {
          command: `python3 -c ${shellQuote(`import subprocess; subprocess.run(${askArgv(dispatch)})`)}`,
        },
      }),
    });
    expect(asksPosted(requests)).toBe(1);
    expect(lastTurn(requests)).toContain(ASKED);
    expect(lastTurn(requests)).not.toContain(REFUSED);
    expect(await gateEntries(sessions)).toEqual([]);
  }
);

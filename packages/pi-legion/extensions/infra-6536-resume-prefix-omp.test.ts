import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdir, readFile, rm, utimes, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  describeDifference,
  firstRequestDifference,
  isSelfCheck,
  isSummarization,
  type LegionPaneOptions,
  messageStream,
  ompNatsGuard,
  ownMessages,
  type PaneLife,
  type PaneStep,
  type Request,
  type Rpc,
  roleLaneEnvelope,
  runLegionPane,
  type StandinSkill,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
import { SYSTEM_PROMPT_HOOK_BLOCK } from "../test/system-prompt-block-hook";

// K4, the check of INFRA-6536's R4 (rule 9 of its plan, `c-resume`): when a session's process
// starts again in the same session, its first request sends the system prompt bytes the session
// stored and keeps the last request before the start as its prefix; a changed instruction section
// (the role prompt, the deployment instructions, a context file, the skills list) reaches the model
// as a message at the tail that names the section and says its text replaces the section of the
// same heading; the next compaction gives the system prompt the current texts; a model change
// sends the new model's prompt.
//
// Each row is a Legion pane as the daemon launches one (`runLegionPane`): the pinned binary in RPC
// mode with pi-envoy and pi-legion from this checkout, the daemon's launch flags (`--model
// @default` and `--append-system-prompt <file>`, `innerCommand` in
// packages/daemon/internal/runtime/tmux/prompt.go), and in front of the plugins
// `test/system-prompt-block-hook.ts`, the fixture with pi-codegraph's `before_agent_start` hook. The
// appended prompt file is the daemon's own output for each launch: `ComposePrompt` over synthetic
// role files and deployment instructions, the goldens `TestComposePromptResumeGoldens` writes
// (packages/daemon/internal/runtime/systemprompt_test.go), and the daemon rewrites the one file of
// the claim before each launch (`WriteSystemPrompt`). The model is `claude-opus-5-5` under a
// stand-in provider whose rows reason (`StandinProvider.reasoning`): Oh My Pi binds that id's
// thinking to the prompt prefix by its catalog rule, and its restore of a stored prompt runs only
// for such a model (`#restoreTranscriptPrompt`, session/session-tools.ts). Every main reply says it
// read and wrote the prompt cache with the five-minute split (`messageStream`'s `cache`), so the
// session holds a live entry, and each row starts its second process well inside those five
// minutes, against the same stand-in, whose URL is part of the prompt cache's key.
//
// The first process makes a prompt-started run, so its last request carries the hook's block, and
// is stopped. The workspace is then made again as a new checkout makes it (the same files, written
// afresh), the prompt file is rewritten for the relaunch, and the session resumes (`--resume`):
// an Envoy card starts its first run, then a prompt starts the next. Row 1 dates the new checkout's
// files as the first was dated, so nothing of the session's inputs changed; every other row gives
// them new times, as a new checkout does, and row 6 changes nothing else. (The pin renders no
// workspace tree, which dates files, unless a profile turns on `includeWorkspaceTree`.) Rows 2c and
// 3c start omp with skills (`LegionPaneOptions.skills`, then `PaneLife.skills`): the profile's own
// and those pi-envoy brings (`resources_discover`), each asked of the stand-in for a routing hint
// once, which a later process lists in place of the description. Every row but row 4 holds that
// the restore ran: the newest `system-prompt-digest` entry after the restart names the digest the
// session named before it (`SYSTEM_PROMPT_DIGEST_CUSTOM_TYPE`, session-tools.ts).
//
// At Oh My Pi `18.18.6-sami.20261127-055727` rows 1 and 6 fail on cause C2 (no `before_agent_start`
// for a card-started run, so the hook's block is missing from the first request after the resume).
// Rows 2 to 2c fail with no section message, and their card-started first request carries this
// process's own build under a new digest: in rows 2 and 2a the restore is refused, since the
// operator digest hashes the appended text; in rows 2b and 2c the card-started run sends it,
// where a prompt-started first run keeps the stored prompt (measured on that pin). Rows 3 to 3c
// fail on the rows they build on; row 4 passes, a regression row. Rows 1 to 3c and 6 pass once the
// pin carries INFRA-6536's FX1 and FX2 members.
//
// LEGION_TEST_OMP names the binary (the repository's .omp-pin) and LEGION_TEST_NATS_URL a
// JetStream NATS server, which a pane's Envoy registration and every card need. A run without both
// skips, except on GitHub Actions (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();

// Each row runs two cold Oh My Pi processes, and a compaction in four of them, so each needs more
// than Bun's 5000 ms default in every mode: the row takes `useRowGuard` for the shared wait's
// deadline and the same value as `test`'s third argument for Bun's row kill, and the afterEach,
// whose cleanup kills a real Oh My Pi, takes it as its hook timeout, as the rows of
// `infra-6536-prefix-causes-omp.test.ts` do.
const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** Each row's directory for the claim's prompt file. */
const scratch = temporaryDirectories("infra-6536-resume-");

/** The pane's claim: a root architect's, the one role the phase reminder leaves alone, so only a
 *  row's own cards and prompts start a run. Its claim token names the role topic the goldens'
 *  addressing sentence names. */
const PANE = { name: "resume", role: "architect", tree: "RESUME-1", issue: "RESUME-1" } as const;

/** The claim token `runLegionPane` names the pane's claim with (`legion-<name>-<issue>-<role>`):
 *  the claim's Envoy role, whose lane a card arrives on. */
const CLAIM_TOKEN = `legion-${PANE.name}-${PANE.issue.toLowerCase()}-${PANE.role}`;

/** The model of every row: an id whose catalog rule binds thinking to the prompt prefix. */
const MODEL = "claude-opus-5-5";

/** Row 4's model after the relaunch: another id of a prefix-bound family. */
const NEW_MODEL = "claude-sonnet-5-5";

/** The extension with pi-codegraph's hook, loaded before pi-envoy and pi-legion. */
const HOOK_EXTENSION = path.resolve(import.meta.dir, "../test/system-prompt-block-hook.ts");

/** The daemon's appended prompt texts, one golden per launch (`TestComposePromptResumeGoldens`). */
const GOLDENS = path.resolve(
  import.meta.dir,
  "../../daemon/internal/runtime/testdata/resume-prompt/golden"
);

/** What each main reply says it did with the prompt cache: any read or write leaves a live entry. */
const CACHE_USE = { read: 4096, write: 256 } as const;

/** The first process's assignment, and the prompt each second process is given after the card. */
const TASK = "Legion task: plan RESUME-1.";
const NEXT_TASK = "Legion task: go on with RESUME-1 from the card.";

/** The words of Oh My Pi's instruction-section notice (FX2) that say a section's text replaces
 *  the section of the same heading. */
const REPLACES_SECTION = "replaces the section of the same heading";

/** The context file of every checkout, under `<repo-rules>`, and its changed text (rows 2b, 3b). */
const AGENTS_MD = [
  "# Fixture repository rules",
  "",
  "Synthetic rules of this row's checkout.",
  "",
  "## Tests",
  "",
  "Run the named test before you report a change.",
  "",
].join("\n");
const AGENTS_MD_CHANGED = AGENTS_MD.replace(
  "Run the named test before",
  "Run the named test, and its package's typecheck, before"
);

/** A checkout: each file's path under the workspace and its text. */
type Checkout = Readonly<Record<string, string>>;

/** The files of the issue's checkout: one file in the workspace's root and one in each of two
 *  directories, so the workspace tree Oh My Pi puts in the prompt dates files and directories. */
const CHECKOUT: Checkout = {
  "AGENTS.md": AGENTS_MD,
  "README.md": "# Resume fixture\n\nThe checkout a resume row's workspace holds.\n",
  "docs/notes.md": "# Notes\n\nNothing here changes between the two launches.\n",
  "src/plan.ts": 'export const plan = "RESUME-1";\n',
};

/** The skills of rows 2c and 3c: the first process's list, and the relaunch's, with one more. */
const REVIEW_SKILL: StandinSkill = {
  name: "fixture-review",
  description: "Use when a change needs a second reading before it merges.",
};
const RELEASE_SKILL: StandinSkill = {
  name: "fixture-release",
  description: "Use when a build is ready to go out to the deployment.",
};

/** The profile lines rows 3 to 3c compact under: only the newest turn is kept, so a short
 *  conversation still has something to summarize, by the summary method alone. */
const COMPACTION = ["compaction:", "  keepRecentTokens: 1", "  methodOrder: [soft]"];

/** An instruction section a row changes: how Oh My Pi's notice names it, the text only its new
 *  version holds, and the text only its old version held, if one. */
interface Section {
  readonly name: string;
  readonly now: readonly string[];
  readonly was?: string;
}

/** Row 2's section: the deployment instructions' `## Builds`, by its heading path. */
const DEPLOYMENT_SECTION: Section = {
  name: "Deployment instructions › Builds",
  now: ["keep its artifacts for seven days"],
  was: "Run each build in a job of its own, and read its log",
};

/** Row 2a's section: the role prompt's `# The architect`. */
const ROLE_SECTION: Section = {
  name: "The architect",
  now: ["write each task's acceptance"],
  was: "You decompose the issue into tasks, and you read every result",
};

/** Row 2b's section: the context file, named by its path (`<file path="…">`). */
function contextSection(file: string): Section {
  return {
    name: `<file path="${file}">`,
    now: ["and its package's typecheck"],
    was: "Run the named test before you report a change.",
  };
}

/** Row 2c's section: the skills list, which now lists both skills. */
const SKILLS_SECTION: Section = {
  name: "<skills>",
  now: [`- ${REVIEW_SKILL.name}:`, `- ${RELEASE_SKILL.name}:`],
};

/** The daemon's flags for a launch whose prompt file is `file`, as the tmux runtime starts Oh My
 *  Pi (`innerCommand`): the model role the profile names, and the appended prompt file. */
function launchFlags(file: string, model = "@default"): string[] {
  return ["--model", model, "--append-system-prompt", file];
}

/** The gateway's answer to one request: `blocks`, with the cache use every main reply reports. */
function streamed(blocks: readonly Block[], id: string, cache = true): Response {
  return new Response(messageStream(blocks, id, 5, cache ? { cache: CACHE_USE } : {}), {
    headers: { "content-type": "text/event-stream" },
  });
}

/** The text pieces of one message: its string content, or each of its text blocks. */
function textsOf(message: unknown): string[] {
  if (typeof message !== "object" || message === null || !("content" in message)) return [];
  const { content } = message;
  if (typeof content === "string") return [content];
  if (!Array.isArray(content)) return [];
  return content.flatMap((block: unknown) =>
    typeof block === "object" && block !== null && "text" in block && typeof block.text === "string"
      ? [block.text]
      : []
  );
}

/** A request's messages, as sent. */
function messagesOf(request: Request): unknown[] {
  return Array.isArray(request.body.messages) ? request.body.messages : [];
}

/** The text of every message of a request, as JSON: where a card's summary or a prompt is found. */
function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

/** A request's system prompt blocks, as text. */
function systemBlocks(request: Request): string[] {
  const system = request.body.system;
  const blocks: unknown[] =
    typeof system === "string" ? [system] : Array.isArray(system) ? system : [];
  return blocks.map((block) =>
    typeof block === "string"
      ? block
      : typeof block === "object" && block !== null && "text" in block
        ? String(block.text)
        : ""
  );
}

/** A request's system prompt, its blocks joined. */
function systemText(request: Request): string {
  return systemBlocks(request).join("\n");
}

/** How many times the hook's block is in a request's system prompt. */
function hookBlocks(request: Request): number {
  return systemBlocks(request).reduce(
    (count, text) => count + text.split(SYSTEM_PROMPT_HOOK_BLOCK).length - 1,
    0
  );
}

/** Where `next` first stops repeating `previous`, as a failing row prints it; undefined when it
 *  repeats all of it. */
function differenceOf(previous: Request, next: Request): string | undefined {
  const difference = firstRequestDifference(previous.body, next.body);
  return difference === undefined ? undefined : describeDifference(difference);
}

/** The section notices among the text pieces of `messages`: each piece that says its text
 *  replaces the section of the same heading. */
function sectionNotices(messages: readonly unknown[]): string[] {
  return messages.flatMap(textsOf).filter((text) => text.includes(REPLACES_SECTION));
}

/** Whether a Messages request is Oh My Pi's ask for a skill's routing hint
 *  (`prompts/skills/compress-description.md` at the pin), which it sends in the background for
 *  each skill whose hint the profile does not hold yet: no turn of the session. */
function isSkillHint(request: Request): boolean {
  return textsOf(ownMessages(request.body).at(-1)).some((text) =>
    text.startsWith("Compress into one routing hint")
  );
}

/** The one hint the stand-in gives a skill, the same every time it is asked. */
function skillHint(request: Request): string {
  const text = textsOf(ownMessages(request.body).at(-1)).join("\n");
  const name = /^Skill: (.+)$/m.exec(text)?.[1] ?? "a skill";
  return `Routing hint for ${name}.`;
}

/** An RPC frame read as a record of its fields. */
type Frame = Readonly<Record<string, unknown>>;

/** The first answer to the RPC command `command` among `frames` from `from` on. */
function answerTo(frames: readonly object[], from: number, command: string): Frame | undefined {
  return frames
    .slice(from)
    .find(
      (frame): frame is Frame =>
        "type" in frame &&
        frame.type === "response" &&
        "command" in frame &&
        frame.command === command
    );
}

/** Writes `files` into `workspace` as a new checkout does: the directory removed and made again,
 *  each file written afresh. With `at`, every file and directory is then dated `at`. */
async function writeCheckout(workspace: string, files: Checkout, at?: Date): Promise<void> {
  await rm(workspace, { recursive: true, force: true });
  await mkdir(workspace, { recursive: true });
  const directories = new Set<string>();
  for (const [name, text] of Object.entries(files)) {
    const file = path.join(workspace, name);
    await mkdir(path.dirname(file), { recursive: true });
    await writeFile(file, text);
    if (path.dirname(name) !== ".") directories.add(path.dirname(file));
  }
  if (at === undefined) return;
  for (const name of Object.keys(files)) await utimes(path.join(workspace, name), at, at);
  for (const directory of directories) await utimes(directory, at, at);
  await utimes(workspace, at, at);
}

/** How a row relaunches the session: what the second launch is given otherwise than the first. */
interface Relaunch {
  /** The golden of the relaunch's appended prompt file; the first launch's (`launch`) unless
   *  given. */
  readonly prompt?: string;
  /** The relaunch's checkout; the first launch's unless given. */
  readonly checkout?: Checkout;
  /** The new checkout's files keep the first checkout's times (row 1) instead of new ones. */
  readonly keepTimes?: boolean;
  /** The model the relaunch names; the profile's role (`@default`) unless given. */
  readonly model?: string;
  /** The skills of the first launch and of the relaunch (rows 2c and 3c); none unless given. */
  readonly skills?: {
    readonly first: readonly StandinSkill[];
    readonly second: readonly StandinSkill[];
  };
  /** After the card's run, the relaunch compacts, then takes the next prompt (rows 3 to 3c). */
  readonly compact?: boolean;
}

/** What a row's two launches left: the requests and the digests a row's assertions read. */
interface ResumeRun {
  /** The last main request of the first process. */
  readonly lastBefore: Request;
  /** The first main request of the second process: the card's. */
  readonly firstAfter: Request;
  /** The first main request after the compaction, in a row that compacts. */
  readonly afterCompaction: Request | undefined;
  /** The digest of the newest `system-prompt-digest` entry once the first process ended. */
  readonly digestBefore: string | undefined;
  /** The same after the restart: the newest entry before the relaunch's compaction, if one. */
  readonly digestAfter: string | undefined;
}

/** The digest of the newest `system-prompt-digest` entry among `entries`. */
function newestDigest(entries: readonly unknown[]): string | undefined {
  return entries
    .filter(
      (entry): entry is Frame =>
        typeof entry === "object" &&
        entry !== null &&
        "customType" in entry &&
        entry.customType === "system-prompt-digest"
    )
    .map((entry) => (typeof entry.data === "string" ? entry.data : undefined))
    .at(-1);
}

/**
 * Runs one row's two launches of one session, as the daemon launches and relaunches a root
 * architect, and returns what they left. The first launch is given the first checkout, dated an
 * hour before the row as an older checkout is, and the prompt file `launch`, and makes one
 * prompt-started run; while it is up it reads the running binary's own model list, which the row
 * prints. The relaunch (`relaunch`) gets a new checkout and its own prompt file, and an Envoy card
 * starts its first run, relayed on the session's own subject as the listener relays it; then the
 * next prompt starts a run, after a compaction where the row compacts. One stand-in serves both:
 * each main request with a short text and the cache use, each compaction summary call and each
 * skill's routing hint with fixed text, and the run-end self-check is the runner's.
 */
async function resumeRow(relaunch: Relaunch = {}): Promise<ResumeRun> {
  const { binary, nats } = setup();
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  const summary = `CARD-${randomUUID().slice(0, 8)}`;
  const card: PaneStep = async (requests) => {
    // The newest registration's session: the one the listener relays to.
    const sessionID = await until("the pane to register with the Envoy listener", () =>
      requests
        .filter((request) => request.path === "/v1/interests/subscribe")
        .map((request) => request.body.session_id)
        .filter((id): id is string => typeof id === "string" && id !== "")
        .at(-1)
    );
    await sendRelayFrame({
      connection,
      newHeaders: headers,
      sessionID,
      subject: `notifications.agent.${sessionID}`,
      seq: 1,
      payload: codec.encode(
        roleLaneEnvelope(`${ROLE_TOPIC_PREFIX}${CLAIM_TOKEN}`, summary, `resume-${randomUUID()}`)
      ),
    });
  };

  // The claim's one prompt file, which the daemon writes before each launch.
  const promptFile = path.join(scratch(), "system-prompt.md");
  const writePrompt = async (golden: string) =>
    writeFile(promptFile, await readFile(path.join(GOLDENS, `${golden}.md`), "utf8"));
  await writePrompt("launch");
  const firstCheckoutAt = new Date(Math.floor((Date.now() - 3_600_000) / 60_000) * 60_000);

  const frames: object[] = [];
  let served = 0;
  const answer: LegionPaneOptions["answer"] = (url, body) => {
    if (url.pathname !== "/anthropic/v1/messages") return undefined;
    const request: Request = { path: url.pathname, body };
    // The runner answers the self-check with its verdict.
    if (isSelfCheck(request)) return undefined;
    if (isSkillHint(request)) {
      return streamed([{ type: "text", text: skillHint(request) }], `hint_${randomUUID()}`, false);
    }
    if (isSummarization(request)) {
      return streamed(
        [{ type: "text", text: "The conversation so far." }],
        `summary_${randomUUID()}`
      );
    }
    served += 1;
    return streamed([{ type: "text", text: `Noted ${served}.` }], `msg_${served}`);
  };
  const pane = await runLegionPane(
    binary,
    [],
    {
      ...PANE,
      nats,
      prompt: [TASK],
      extensions: [HOOK_EXTENSION],
      providers: [
        {
          provider: "standin",
          models: relaunch.model === undefined ? [MODEL] : [MODEL, relaunch.model],
          reasoning: true,
        },
      ],
      config: relaunch.compact === true ? COMPACTION : undefined,
      args: launchFlags(promptFile),
      skills: relaunch.skills?.first,
      prepare: ({ workspace }) => writeCheckout(workspace, CHECKOUT, firstCheckoutAt),
      onFrame: (frame) => frames.push(frame),
      whileUp: (rpc) => printModelRow(rpc, frames),
      answer,
    },
    cleanup
  );
  // A main request is a Messages request that is a turn of the session's own conversation: not
  // the run-end self-check, a compaction's summary call, or a skill's routing hint.
  const main = (): Request[] =>
    pane.requests.filter(
      (request) =>
        request.path === "/anthropic/v1/messages" &&
        !isSelfCheck(request) &&
        !isSummarization(request) &&
        !isSkillHint(request)
    );
  const before = main();
  const lastBefore = before.at(-1);
  if (lastBefore === undefined) throw new Error("the first process sent no main request");
  const firstLife = await pane.transcript();

  // The process is gone. The relaunch finds a new checkout and the prompt file the daemon wrote
  // for it, and resumes the session well inside the cache entry's five minutes.
  await writeCheckout(
    pane.workspace,
    relaunch.checkout ?? CHECKOUT,
    relaunch.keepTimes === true ? firstCheckoutAt : undefined
  );
  await writePrompt(relaunch.prompt ?? "launch");
  const life: PaneLife = {
    args: launchFlags(
      promptFile,
      relaunch.model === undefined ? undefined : `standin/${relaunch.model}`
    ),
    skills: relaunch.skills?.second,
    whileUp: relaunch.compact === true ? (rpc) => compactThenPrompt(rpc, frames) : undefined,
  };
  await pane.resume([], relaunch.compact === true ? [card] : [card, NEXT_TASK], life);

  const firstAfter = main()[before.length];
  if (firstAfter === undefined) throw new Error("the relaunch sent no main request");
  // The relaunch's first run is the card's.
  expect(conversation(firstAfter)).toContain(summary);
  const afterCompaction =
    relaunch.compact === true
      ? main().find((request) => conversation(request).includes(NEXT_TASK))
      : undefined;
  const entries = await pane.transcript();
  const compactedAt = entries.findIndex(
    (entry, index) =>
      index >= firstLife.length &&
      typeof entry === "object" &&
      entry !== null &&
      "type" in entry &&
      entry.type === "compaction"
  );
  return {
    lastBefore,
    firstAfter,
    afterCompaction,
    digestBefore: newestDigest(firstLife),
    digestAfter: newestDigest(compactedAt === -1 ? entries : entries.slice(0, compactedAt)),
  };
}

/** Reads the running binary's model list (RPC `get_available_models`) and prints the row of
 *  `standin/claude-opus-5-5`, which each K4 result names: its thinking binds to the prompt prefix
 *  (`prefixBinding`), which the restore needs. */
async function printModelRow(rpc: Rpc, frames: object[]): Promise<void> {
  const from = frames.length;
  rpc.send({ id: "k4-models", type: "get_available_models" });
  const answered = await until("omp to answer get_available_models", () =>
    answerTo(frames, from, "get_available_models")
  );
  const data = answered.data;
  const models: unknown[] =
    typeof data === "object" && data !== null && "models" in data && Array.isArray(data.models)
      ? data.models
      : [];
  const row = models.find(
    (model) =>
      typeof model === "object" &&
      model !== null &&
      "provider" in model &&
      model.provider === "standin" &&
      "id" in model &&
      model.id === MODEL
  );
  const thinking =
    typeof row === "object" && row !== null && "thinking" in row ? row.thinking : undefined;
  console.log(`K4 model row: standin/${MODEL} thinking ${JSON.stringify(thinking)}`);
  expect(thinking).toMatchObject({ prefixBinding: true });
}

/** Compacts the session (RPC `compact`) and then sends the next prompt, and returns once the run
 *  that prompt starts has ended. */
async function compactThenPrompt(rpc: Rpc, frames: object[]): Promise<void> {
  const from = frames.length;
  rpc.send({ type: "compact" });
  const compacted = await until("omp to answer the compaction", () =>
    answerTo(frames, from, "compact")
  );
  if (compacted.success !== true) {
    throw new Error(`omp refused the compaction: ${JSON.stringify(compacted)}`);
  }
  const prompted = frames.length;
  rpc.send({ type: "prompt", message: NEXT_TASK });
  await until("the run the prompt after the compaction started to end", () =>
    frames
      .slice(prompted)
      .some(
        (frame) =>
          "type" in frame &&
          frame.type === "agent_end" &&
          !("isTerminal" in frame && frame.isTerminal === false)
      )
  );
}

/** What rows 1 and 6 hold, as the row prints it: the first request after the resume repeats the
 *  last one before it, the hook's block in both, and the restore kept the session's digest. */
function unchangedReport(run: ResumeRun) {
  return {
    firstDifference: differenceOf(run.lastBefore, run.firstAfter),
    hookBlocks: { beforeStop: hookBlocks(run.lastBefore), afterResume: hookBlocks(run.firstAfter) },
    digestAfterRestart: run.digestAfter,
  };
}

/** What rows 2 to 2c hold for `section`: the first request after the resume repeats the last one
 *  before it, its new messages hold one notice, which names the section and carries its current
 *  text, and the restore kept the session's digest. */
function sectionReport(run: ResumeRun, section: Section) {
  const tail = messagesOf(run.firstAfter).slice(messagesOf(run.lastBefore).length);
  return {
    firstDifference: differenceOf(run.lastBefore, run.firstAfter),
    sectionNotices: sectionNotices(tail).map((notice) => ({
      namesTheSection: notice.includes(section.name),
      carriesTheCurrentText: section.now.every((text) => notice.includes(text)),
    })),
    digestAfterRestart: run.digestAfter,
  };
}

/** What rows 2 to 2c expect of `sectionReport`. */
function sectionKept(run: ResumeRun) {
  return {
    firstDifference: undefined,
    sectionNotices: [{ namesTheSection: true, carriesTheCurrentText: true }],
    digestAfterRestart: run.digestBefore,
  };
}

/** What rows 3 to 3c hold after the compaction: the first request after it carries the section's
 *  current text in its system prompt, not its old one, and no section notice. */
function compactionReport(run: ResumeRun, section: Section) {
  const after = run.afterCompaction;
  if (after === undefined) throw new Error("no main request followed the compaction");
  const system = systemText(after);
  return {
    currentText: section.now.every((text) => system.includes(text)),
    oldText: section.was !== undefined && system.includes(section.was),
    sectionNotices: sectionNotices(messagesOf(after)).length,
  };
}

/** What rows 3 to 3c expect of `compactionReport`. */
const COMPACTED = { currentText: true, oldText: false, sectionNotices: 0 } as const;

/** The path Oh My Pi gives the checkout's `AGENTS.md` under `<repo-rules>`, from a request's
 *  system prompt. */
function contextFilePath(request: Request): string {
  const file = /<file path="([^"]*AGENTS\.md)">/.exec(systemText(request))?.[1];
  if (file === undefined)
    throw new Error("the system prompt holds no AGENTS.md under <repo-rules>");
  return file;
}

test.skipIf(skip)(
  "K4 row 1: nothing changed, and the first request after the resume continues the last request before it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({ keepTimes: true });
    expect(run.digestBefore).toBeString();
    expect(unchangedReport(run)).toEqual({
      firstDifference: undefined,
      hookBlocks: { beforeStop: 1, afterResume: 1 },
      digestAfterRestart: run.digestBefore,
    });
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 2: a changed section of the deployment instructions is a tail message after the resume, and the prefix holds",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({ prompt: "relaunch-deployment-section" });
    expect(run.digestBefore).toBeString();
    expect(sectionReport(run, DEPLOYMENT_SECTION)).toEqual(sectionKept(run));
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 2a: a changed section of the role prompt is a tail message after the resume, and the prefix holds",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({ prompt: "relaunch-role-section" });
    expect(run.digestBefore).toBeString();
    expect(sectionReport(run, ROLE_SECTION)).toEqual(sectionKept(run));
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 2b: a changed section of a context file is a tail message after the resume, and the prefix holds",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({ checkout: { ...CHECKOUT, "AGENTS.md": AGENTS_MD_CHANGED } });
    expect(run.digestBefore).toBeString();
    const section = contextSection(contextFilePath(run.lastBefore));
    expect(sectionReport(run, section)).toEqual(sectionKept(run));
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 2c: a changed skills list is a tail message after the resume, and the prefix holds",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({
      skills: { first: [REVIEW_SKILL], second: [REVIEW_SKILL, RELEASE_SKILL] },
    });
    expect(run.digestBefore).toBeString();
    expect(sectionReport(run, SKILLS_SECTION)).toEqual(sectionKept(run));
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 3: after row 2's resume, the first request after a compaction carries the current deployment instructions and no section message",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({ prompt: "relaunch-deployment-section", compact: true });
    expect(run.digestBefore).toBeString();
    expect({
      resume: sectionReport(run, DEPLOYMENT_SECTION),
      compaction: compactionReport(run, DEPLOYMENT_SECTION),
    }).toEqual({ resume: sectionKept(run), compaction: COMPACTED });
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 3a: after row 2a's resume, the first request after a compaction carries the current role prompt and no section message",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({ prompt: "relaunch-role-section", compact: true });
    expect(run.digestBefore).toBeString();
    expect({
      resume: sectionReport(run, ROLE_SECTION),
      compaction: compactionReport(run, ROLE_SECTION),
    }).toEqual({ resume: sectionKept(run), compaction: COMPACTED });
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 3b: after row 2b's resume, the first request after a compaction carries the current context file and no section message",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({
      checkout: { ...CHECKOUT, "AGENTS.md": AGENTS_MD_CHANGED },
      compact: true,
    });
    expect(run.digestBefore).toBeString();
    const section = contextSection(contextFilePath(run.lastBefore));
    expect({
      resume: sectionReport(run, section),
      compaction: compactionReport(run, section),
    }).toEqual({ resume: sectionKept(run), compaction: COMPACTED });
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 3c: after row 2c's resume, the first request after a compaction carries the current skills list and no section message",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({
      skills: { first: [REVIEW_SKILL], second: [REVIEW_SKILL, RELEASE_SKILL] },
      compact: true,
    });
    expect(run.digestBefore).toBeString();
    expect({
      resume: sectionReport(run, SKILLS_SECTION),
      compaction: compactionReport(run, SKILLS_SECTION),
    }).toEqual({ resume: sectionKept(run), compaction: COMPACTED });
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 4: after a model change, the first request after the resume goes to the new model with that model's prompt",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({ model: NEW_MODEL });
    const system = systemText(run.firstAfter);
    expect({
      beforeStop: run.lastBefore.body.model,
      afterResume: run.firstAfter.body.model,
      namesTheNewModel: system.includes(`Model: standin/${NEW_MODEL}`),
      namesTheOldModel: system.includes(`Model: standin/${MODEL}`),
    }).toEqual({
      beforeStop: MODEL,
      afterResume: NEW_MODEL,
      namesTheNewModel: true,
      namesTheOldModel: false,
    });
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 6: only the workspace was re-created, and the first request after the resume continues the last request before it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow();
    expect(run.digestBefore).toBeString();
    expect(unchangedReport(run)).toEqual({
      firstDifference: undefined,
      hookBlocks: { beforeStop: 1, afterResume: 1 },
      digestAfterRestart: run.digestBefore,
    });
  },
  COLD_PANE_GUARD_MS
);

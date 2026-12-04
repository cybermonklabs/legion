import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdir, readFile, rm, utimes, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { roleTopic } from "@legion/contracts";
import {
  type Cleanup,
  customEntriesIn,
  describeDifference,
  firstRequestDifference,
  isSelfCheck,
  isSkillHint,
  isSummarization,
  type LegionPaneOptions,
  legionPaneClaimToken,
  ompNatsGuard,
  ownMessages,
  type PaneLife,
  type Request,
  type Rpc,
  runLegionPane,
  type StandinSkill,
  systemText,
  textsOf,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span, until } from "@legion/test-fixtures/wait";
import {
  conversation,
  HOOK_EXTENSION,
  MODEL,
  roleLaneCards,
  streamed,
} from "../test/infra-6536-rows";
import { DEVICE_TOOL_NAME } from "../test/xdev-device-tool";

// When a session's process starts again in the same session, its first request sends the system
// prompt bytes the session stored and keeps the last request before the start as its prefix; a
// changed instruction section (the role prompt, the deployment instructions, a context file, the
// skills list) reaches the model as a message at the tail that names the section and says its text
// replaces the section of the same heading; an `xd://` device mounted between the two processes
// reaches the model as Oh My Pi's mount notice, and the stored prompt stays past five minutes; the
// next compaction gives the system prompt the current texts; a model change sends the new model's
// prompt.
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
// read and wrote the prompt cache with the five-minute split (`messageStream`'s `cache`), except in
// row 2d, so the session holds a live entry, and each row starts its second process well inside
// those five minutes, against the same stand-in, whose URL is part of the prompt cache's key.
//
// The first process makes a prompt-started run, so its last request carries the hook's block, and
// is stopped. The workspace is then made again as a new checkout makes it (the same files, written
// afresh), the prompt file is rewritten for the relaunch, and the session resumes (`--resume`):
// an Envoy card starts its first run, then a prompt starts the next; where `INFRA_6536_RESUME_INPUT`
// is `prompt`, a prompt starts that first run instead, for a build without the fix of a
// card-started run's system prompt (cybermonklabs/oh-my-pi 4513ce28cf). The new checkout's files get
// new times, as a new checkout does. (The pin renders no workspace tree, which dates files, unless
// a profile turns on `includeWorkspaceTree`.) Rows 2c and 3c start omp with skills
// (`LegionPaneOptions.skills`, then `PaneLife.skills`): the profile's own and those pi-envoy brings
// (`resources_discover`), each asked of the stand-in for a routing hint once, which a later
// process lists in place of the description. Every row holds that the restore ran: the newest
// `system-prompt-digest` entry after the restart names the digest the session named before it
// (`SYSTEM_PROMPT_DIGEST_CUSTOM_TYPE`, session-tools.ts).
//
// Row 2d differs from the other rows. Its profile asks for one-hour entries
// (`providers.cacheRetention: long`), its stand-in provider supports them
// (`StandinProvider.longCacheRetention`), and every main reply reports a one-hour write. The
// relaunch also loads `test/xdev-device-tool.ts`, whose tool Oh My Pi mounts as an `xd://` device.
// Then the session makes a call each minute to minute 6 after the resume, in real time. The last
// calls come past the five minutes that Oh My Pi holds a change behind a restored prompt
// (`WITHHELD_CHANGE_MAX_AGE_MS`, session-tools.ts), and the calls keep the one-hour entry warm.
//
// The rows are the cases of R4 that fail at this pull request's base. Its cases with no fix here
// (nothing changed, and a changed model) pass at the base, so they run at the head from a driver
// on the issue (dispatch://INFRA-6536/artifact/k4-driver-omp-test-ts).
//
// LEGION_TEST_OMP names the binary (the repository's .omp-pin) and LEGION_TEST_NATS_URL a
// JetStream NATS server, which a pane's Envoy registration and every card need. A run without both
// skips, except on GitHub Actions (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();

// Each row runs two cold Oh My Pi processes, and a compaction in four of them, so each needs more
// than Bun's 5000 ms default in every mode: the row takes `useRowGuard` for the shared wait's
// deadline and the same value as `test`'s third argument for Bun's row kill, as the rows of
// `infra-6536-prefix-causes-omp.test.ts` do. Row 2d also holds the session for six minutes, so it
// takes a guard of its own. The afterEach, whose cleanup kills a real Oh My Pi, takes the longer
// guard as its hook timeout.
const COLD_PANE_GUARD_MS = 300_000;
const MINUTES_ROW_GUARD_MS = 600_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, MINUTES_ROW_GUARD_MS);

/** Each row's directory for the claim's prompt file. */
const scratch = temporaryDirectories("infra-6536-resume-");

/** The pane's claim: a root architect's, the one role the phase reminder leaves alone, so only a
 *  row's own cards and prompts start a run. Its claim token names the role topic the goldens'
 *  addressing sentence names. */
const PANE = { name: "resume", role: "architect", tree: "RESUME-1", issue: "RESUME-1" } as const;

const CLAIM_TOKEN = legionPaneClaimToken(PANE);

/** The daemon's appended prompt texts, one golden per launch (`TestComposePromptResumeGoldens`). */
const GOLDENS = path.resolve(
  import.meta.dir,
  "../../daemon/internal/runtime/testdata/resume-prompt/golden"
);

/** The first process's assignment, and the prompt each second process is given after the card. */
const TASK = "Legion task: plan RESUME-1.";
const NEXT_TASK = "Legion task: go on with RESUME-1 from the card.";

/** The words of Oh My Pi's instruction-section notice that say a section's text replaces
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
function launchFlags(file: string): string[] {
  return ["--model", "@default", "--append-system-prompt", file];
}

/** A request's messages, as sent. */
function messagesOf(request: Request): unknown[] {
  return Array.isArray(request.body.messages) ? request.body.messages : [];
}

/** The section notices among the text pieces of `messages`: each piece that says its text
 *  replaces the section of the same heading. */
function sectionNotices(messages: readonly unknown[]): string[] {
  return messages.flatMap(textsOf).filter((text) => text.includes(REPLACES_SECTION));
}

/** Row 2d's extension, which the relaunch loads: one tool Oh My Pi mounts as an `xd://` device. */
const DEVICE_EXTENSION = path.resolve(import.meta.dir, "../test/xdev-device-tool.ts");

/** How many text pieces of `messages` are Oh My Pi's mount notice line for row 2d's device
 *  (`prompts/system/xdev-mount-notice.md`: `- xd://<name> — <summary>`). */
function mountNotices(messages: readonly unknown[]): number {
  return messages.flatMap(textsOf).filter((text) => text.includes(`- xd://${DEVICE_TOOL_NAME} —`))
    .length;
}

/** The distinct `ttl` of each `cache_control` marker in `request`, sorted; `none` for a marker
 *  without one. A request with no marker gives none. */
function cacheTtls(request: Request): string[] {
  const ttls = new Set<string>();
  const visit = (value: unknown): void => {
    if (Array.isArray(value)) {
      for (const item of value) visit(item);
      return;
    }
    if (typeof value !== "object" || value === null) return;
    for (const [key, item] of Object.entries(value)) {
      if (key === "cache_control" && typeof item === "object" && item !== null) {
        ttls.add("ttl" in item && typeof item.ttl === "string" ? item.ttl : "none");
      } else {
        visit(item);
      }
    }
  };
  visit(request.body);
  return [...ttls].sort();
}

/** Each row's first input after the resume, from `INFRA_6536_RESUME_INPUT`: a card where it is
 *  unset, a prompt where it is `prompt`, for a build without the fix of a card-started run's
 *  system prompt (cybermonklabs/oh-my-pi 4513ce28cf). */
function resumeInput(): "card" | "prompt" {
  const value = process.env.INFRA_6536_RESUME_INPUT;
  if (value === undefined) return "card";
  if (value === "prompt") return "prompt";
  throw new Error(`INFRA_6536_RESUME_INPUT is unset or "prompt", not ${JSON.stringify(value)}`);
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
  readonly promptGolden?: string;
  /** The relaunch's checkout; the first launch's unless given. */
  readonly checkout?: Checkout;
  /** The skills of the first launch and of the relaunch (rows 2c and 3c); none unless given. */
  readonly skills?: {
    readonly first: readonly StandinSkill[];
    readonly second: readonly StandinSkill[];
  };
  /** After the card's run, the relaunch compacts, then takes the next prompt (rows 3 to 3c). */
  readonly compact?: boolean;
  /** The profile asks for one-hour entries, the stand-in provider supports them, and every main
   *  reply reports a one-hour write (row 2d). */
  readonly longRetention?: boolean;
  /** Extensions the relaunch loads beside the first launch's (row 2d's device). */
  readonly extensions?: readonly string[];
  /** The relaunch's first input: an Envoy card unless given (row 2d reads it from the
   *  environment). */
  readonly firstInput?: "card" | "prompt";
  /** After its first run, the relaunch makes a call each minute from minute 1 to this one after
   *  its first request, and takes no other prompt (row 2d). */
  readonly callsEachMinuteTo?: number;
}

/** What a row's two launches left: the requests and the digests a row's assertions read. */
interface ResumeRun {
  /** The main requests of the first process. */
  readonly before: readonly Request[];
  /** The last main request of the first process. */
  readonly lastBefore: Request;
  /** The main requests of the second process. */
  readonly after: readonly Request[];
  /** The first main request of the second process: its first input's. */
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
  return customEntriesIn(entries, "system-prompt-digest")
    .map((entry) => (typeof entry.data === "string" ? entry.data : undefined))
    .at(-1);
}

/** The profile lines of row 2d: the session asks for one-hour prompt-cache entries. */
const LONG_RETENTION = ["providers:", "  cacheRetention: long"];

/** The prompt of row 2d's call at `minute` after the resume's first request. */
function minuteCall(minute: number): string {
  return `A call at minute ${minute} after the resume.`;
}

/**
 * Runs one row's two launches of one session, as the daemon launches and relaunches a root
 * architect, and returns what they left. The first launch is given the first checkout, dated an
 * hour before the row as an older checkout is, and the prompt file `launch`, and makes one
 * prompt-started run; while it is up it reads the running binary's own model list, which the row
 * prints. The relaunch (`relaunch`) gets a new checkout and its own prompt file, and an Envoy card
 * starts its first run, relayed on the session's own subject as the listener relays it, or a
 * prompt where the row asks for one; then the next prompt starts a run, after a compaction where
 * the row compacts, or the row's calls each minute follow. One stand-in serves both: each main
 * request with a short text and the cache use, each compaction summary call and each skill's
 * routing hint with fixed text, and the run-end self-check is the runner's.
 */
async function resumeRow(relaunch: Relaunch = {}): Promise<ResumeRun> {
  const { binary, nats } = setup();
  const cardStep = await roleLaneCards(nats, roleTopic(CLAIM_TOKEN), cleanup);
  const summary = `CARD-${randomUUID().slice(0, 8)}`;
  const card = cardStep(summary, () => ({ seq: 1, label: `resume-${randomUUID()}` }));

  // The claim's one prompt file, which the daemon writes before each launch.
  const promptFile = path.join(scratch(), "system-prompt.md");
  const writePrompt = async (golden: string) =>
    writeFile(promptFile, await readFile(path.join(GOLDENS, `${golden}.md`), "utf8"));
  await writePrompt("launch");
  const firstCheckoutAt = new Date(Math.floor((Date.now() - 3_600_000) / 60_000) * 60_000);

  const frames: object[] = [];
  const tier = relaunch.longRetention === true ? "1h" : "5m";
  let served = 0;
  /** When the stand-in took each main request (`performance.now()`), in order. */
  const servedAt: number[] = [];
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
    servedAt.push(performance.now());
    return streamed([{ type: "text", text: `Noted ${served}.` }], `msg_${served}`, true, tier);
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
          models: [MODEL],
          reasoning: true,
          longCacheRetention: relaunch.longRetention,
        },
      ],
      config: [
        ...(relaunch.compact === true ? COMPACTION : []),
        ...(relaunch.longRetention === true ? LONG_RETENTION : []),
      ],
      args: launchFlags(promptFile),
      skills: relaunch.skills?.first,
      prepare: ({ workspace }) => writeCheckout(workspace, CHECKOUT, firstCheckoutAt),
      onFrame: (frame) => frames.push(frame),
      whileUp: (rpc) => printModelRow(rpc, frames),
      answer,
    },
    cleanup
  );
  // A main request is a turn of the session's own conversation (`turns`, which leaves out the
  // run-end self-check): not a compaction's summary call, or a skill's routing hint.
  const main = (): Request[] =>
    pane.turns().filter((request) => !isSummarization(request) && !isSkillHint(request));
  const before = main();
  const lastBefore = before.at(-1);
  if (lastBefore === undefined) throw new Error("the first process sent no main request");
  const firstLife = await pane.transcript();

  // The process is gone. The relaunch finds a new checkout and the prompt file the daemon wrote
  // for it, and resumes the session well inside the cache entry's five minutes.
  await writeCheckout(pane.workspace, relaunch.checkout ?? CHECKOUT);
  await writePrompt(relaunch.promptGolden ?? "launch");
  const firstInput = relaunch.firstInput === "prompt" ? minuteCall(0) : card;
  const lastMinute = relaunch.callsEachMinuteTo;
  let whileUp: PaneLife["whileUp"];
  if (relaunch.compact === true) whileUp = (rpc) => compactThenPrompt(rpc, frames);
  if (lastMinute !== undefined) {
    whileUp = (rpc) => callEachMinute(rpc, frames, servedAt[before.length], lastMinute);
  }
  const life: PaneLife = {
    args: [
      ...launchFlags(promptFile),
      ...(relaunch.extensions ?? []).flatMap((file) => ["-e", file]),
    ],
    skills: relaunch.skills?.second,
    whileUp,
  };
  await pane.resume([], whileUp === undefined ? [firstInput, NEXT_TASK] : [firstInput], life);

  const after = main().slice(before.length);
  const firstAfter = after[0];
  if (firstAfter === undefined) throw new Error("the relaunch sent no main request");
  // The relaunch's first run is its first input's.
  expect(conversation(firstAfter)).toContain(firstInput === card ? summary : minuteCall(0));
  const afterCompaction =
    relaunch.compact === true
      ? after.find((request) => conversation(request).includes(NEXT_TASK))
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
    before,
    lastBefore,
    after,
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
  await promptThenSettle(rpc, frames, NEXT_TASK);
}

/** Sends the prompt `message` (RPC `prompt`), and returns once the run it starts has ended. */
async function promptThenSettle(rpc: Rpc, frames: object[], message: string): Promise<void> {
  const prompted = frames.length;
  rpc.send({ type: "prompt", message });
  await until(`the run the prompt ${JSON.stringify(message)} started to end`, () =>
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

/** How long apart row 2d's calls are: one minute. */
const MINUTE_MS = 60_000;

/** Row 2d's calls after the relaunch's first run: a prompt at each minute from minute 1 to
 *  `lastMinute` after `startedAt`, the moment the stand-in took the relaunch's first main request,
 *  each once the run before it has ended. */
async function callEachMinute(
  rpc: Rpc,
  frames: object[],
  startedAt: number | undefined,
  lastMinute: number
): Promise<void> {
  if (startedAt === undefined) throw new Error("the relaunch sent no main request");
  for (let minute = 1; minute <= lastMinute; minute++) {
    const due = startedAt + minute * MINUTE_MS - performance.now();
    if (due > 0) {
      await span(
        due,
        "Oh My Pi releases a change held behind a restored prompt five minutes after the restore by its own clock (`WITHHELD_CHANGE_MAX_AGE_MS`), which no test can move, so only calls in real time reach it; one call a minute keeps the one-hour entry warm, as a working session does"
      );
    }
    await promptThenSettle(rpc, frames, minuteCall(minute));
  }
}

/** What rows 2 to 2c hold for `section`: the first request after the resume repeats the last one
 *  before it, its new messages hold one notice, which names the section and carries its current
 *  text, and the restore kept the session's digest. */
function sectionReport(run: ResumeRun, section: Section) {
  const tail = messagesOf(run.firstAfter).slice(messagesOf(run.lastBefore).length);
  return {
    firstDifference: describeDifference(
      firstRequestDifference(run.lastBefore.body, run.firstAfter.body)
    ),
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
  "K4 row 2: a changed section of the deployment instructions is a tail message after the resume, and the prefix holds",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({
      firstInput: resumeInput(),
      promptGolden: "relaunch-deployment-section",
    });
    expect(run.digestBefore).toBeString();
    expect(sectionReport(run, DEPLOYMENT_SECTION)).toEqual(sectionKept(run));
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 2a: a changed section of the role prompt is a tail message after the resume, and the prefix holds",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({
      firstInput: resumeInput(),
      promptGolden: "relaunch-role-section",
    });
    expect(run.digestBefore).toBeString();
    expect(sectionReport(run, ROLE_SECTION)).toEqual(sectionKept(run));
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 2b: a changed section of a context file is a tail message after the resume, and the prefix holds",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({
      firstInput: resumeInput(),
      checkout: { ...CHECKOUT, "AGENTS.md": AGENTS_MD_CHANGED },
    });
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
      firstInput: resumeInput(),
      skills: { first: [REVIEW_SKILL], second: [REVIEW_SKILL, RELEASE_SKILL] },
    });
    expect(run.digestBefore).toBeString();
    expect(sectionReport(run, SKILLS_SECTION)).toEqual(sectionKept(run));
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 2d: a device mounted between the two processes gives the mount notice, and the system prompt stays as stored past five minutes",
  async () => {
    useRowGuard(MINUTES_ROW_GUARD_MS);
    const firstInput = resumeInput();
    console.log(
      `K4 row 2d: the first input after the resume is a ${firstInput} (INFRA_6536_RESUME_INPUT=${process.env.INFRA_6536_RESUME_INPUT ?? "unset"})`
    );
    const run = await resumeRow({
      longRetention: true,
      extensions: [DEVICE_EXTENSION],
      firstInput,
      callsEachMinuteTo: 6,
    });
    expect(run.digestBefore).toBeString();
    // Every request asks for the one-hour tier, the tier each reply reports, so the entry the
    // comparisons below rely on is the one the replies kept warm.
    const captured = [...run.before, ...run.after];
    expect(captured.map(cacheTtls)).toEqual(captured.map(() => ["1h"]));
    // The calls at minutes 0 to 6 after the resume, each compared with the last request before
    // the stop.
    const tail = messagesOf(run.firstAfter).slice(messagesOf(run.lastBefore).length);
    expect({
      firstDifferences: run.after.map((request) =>
        describeDifference(firstRequestDifference(run.lastBefore.body, request.body))
      ),
      mountNoticesInTheFirstRequestsNewMessages: mountNotices(tail),
      mountNoticesInTheNewestRequest: mountNotices(messagesOf(run.after.at(-1) ?? run.firstAfter)),
      digestAfterRestart: run.digestAfter,
    }).toEqual({
      firstDifferences: Array<undefined>(7).fill(undefined),
      mountNoticesInTheFirstRequestsNewMessages: 1,
      mountNoticesInTheNewestRequest: 1,
      digestAfterRestart: run.digestBefore,
    });
  },
  MINUTES_ROW_GUARD_MS
);

test.skipIf(skip)(
  "K4 row 3: after row 2's resume, the first request after a compaction carries the current deployment instructions and no section message",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = await resumeRow({
      firstInput: resumeInput(),
      promptGolden: "relaunch-deployment-section",
      compact: true,
    });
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
    const run = await resumeRow({
      firstInput: resumeInput(),
      promptGolden: "relaunch-role-section",
      compact: true,
    });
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
      firstInput: resumeInput(),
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
      firstInput: resumeInput(),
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

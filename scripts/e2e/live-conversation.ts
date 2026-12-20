import { mkdir, mkdtemp, readFile, realpath, stat } from "node:fs/promises";
import { dirname, isAbsolute, join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { parseArgs } from "node:util";
import type { ConversationPage, HistoryProbeResponse } from "./lib/live-conversation-browser";
import type { Report } from "./lib/live-conversation-check";
import { OLD_HOST_FRAME_SHAPE } from "./lib/live-conversation-codex";
import {
  type NativeAttachmentInventoryEntry,
  nativeAttachmentScenarios,
  nativeResourceScenario,
} from "./lib/live-conversation-native";
import {
  type NativeMentionAdmission,
  nativeClaudePin,
} from "./lib/live-conversation-native-inputs";
import { nativeMentionScenario } from "./lib/live-conversation-native-mentions";
import {
  type NativePiProviderProof,
  nativePiAppendixScenario,
} from "./lib/live-conversation-native-pi";
import { type Rig, waitFor } from "./lib/live-conversation-runtime";

// `main` before the first change this proof judges, which each case's baseline describes.
const mainRevision = "b29a7d9a77a56035638243b50edeec6829a8f2cc";
// The first `main` with the live view's Stop of a Claude Code turn: the control of the focused
// Claude Code runs.
const claudeMainRevision = "f038551e7c3440bf5c3a087b4471834a6b65f95a";
// The first `main` whose sessions answer a view's "Load earlier turns" with history pages:
// the control of the earlier-turns step.
const historyMainRevision = "5f38fc74b966fd82f7a4f125c4661574a24e112e";
// The `main` that deploys the Oh My Pi pin whose recoveries copy rows onto a new branch: the
// control of the copied-rows step.
const copiedRowsMainRevision = "47db61791228a58a99b917bcb3a630bedf5d3ede";
// The head before the sender changes, which reads a row's sender from its words: the control of
// c-sender-origin.
const orderBaseRevision = "b34dd355564e06eb7cf59bc4b79bf778af1ff645";

async function drive(): Promise<number> {
  const { values } = parseArgs({
    options: {
      baseline: { type: "boolean" },
      chromium: { type: "string" },
      "claude-commands": { type: "boolean" },
      "claude-stop": { type: "boolean" },
      "codex-bin": { type: "string" },
      "codex-history": { type: "boolean" },
      "codex-old-plugin": { type: "boolean" },
      "codex-stages": { type: "string" },
      "codex-thread": { type: "string" },
      "codex-tmux": { type: "string" },
      "codex-reference": { type: "string" },
      "copied-rows": { type: "boolean" },
      control: { type: "string" },
      dispatch: { type: "string" },
      help: { short: "h", type: "boolean" },
      "history-page": { type: "boolean" },
      listener: { type: "string" },
      "main-web": { type: "string" },
      "native-attachments": { type: "string" },
      "native-codex": { type: "string" },
      "older-dispatch": { type: "boolean" },
      person: { type: "string" },
      "pi-ask": { type: "boolean" },
      "plugins-from": { type: "string" },
      "send-order": { type: "boolean" },
      "send-order-case": { type: "string" },
      "sender-origin": { type: "boolean" },
      "web-dist": { type: "string" },
      "web-revision": { type: "string" },
    },
  });
  if (values.help) {
    console.log(`bun scripts/e2e/live-conversation.ts [--baseline] [--plugins-from REV] [--web-dist DIR] [--chromium PATH]
                                       [--native-attachments plan|normal|mentions | --claude-stop --claude-commands --history-page --copied-rows
                                        | --sender-origin [--native-codex PATH] --send-order [--send-order-case 1|3] --codex-history
                                        | --codex-old-plugin (--codex-reference FILE | --older-dispatch)]
                                       [--older-dispatch [--web-revision REV] [--control NAME]] [--main-web DIR [--control NAME] [--pi-ask]]
       bun scripts/e2e/live-conversation.ts --codex-stages DIR --dispatch URL --listener URL --codex-thread ID
                                       --codex-tmux "TMUX -S SOCKET" --codex-bin PATH [--person NAME] [--chromium PATH]
Run c-shown-local on a fresh loopback stack. --baseline defaults to ${mainRevision}.
--claude-stop: only the step that presses the live view's Stop on a Claude Code turn.
--claude-commands: only a Send in a command-output shape and a model pick, each from Dispatch.
--history-page: only the step that opens an Oh My Pi session, a Claude Code pane and a Claude
Code terminal after event rows older than the replay window, then presses the live view's "Load
earlier turns".
--copied-rows: only the step that has the pinned Oh My Pi copy a session's rows onto a new branch,
by dropping a stored empty length stop at the next prompt, with the live view open, and checks
each row once, in the new branch's order, live, after a reload and in "Load earlier turns".
Each of the four runs without the regular cases, alone or with the others on one stack.
The Claude Code steps' --baseline defaults to ${claudeMainRevision}, --history-page's to
${historyMainRevision}, --copied-rows' to ${copiedRowsMainRevision}; a baseline of --history-page
or --copied-rows with another of these steps names --plugins-from.
--sender-origin (c-sender-origin), --send-order (c-send-order) and --codex-history
(c-codex-history) run on a stack with a Codex session, alone or together, without the other
steps. --sender-origin's --baseline defaults to ${orderBaseRevision}, --codex-history's to the
merge base, git merge-base origin/main HEAD with main fetched from origin first; a baseline of
--codex-history with --sender-origin names --plugins-from.
--send-order's --baseline names --plugins-from and --web-dist, the head and its patched web.
--sender-origin uses the unmodified native Codex release .codex-pin names, the installed plugin and a local scripted
Responses/realtime backend. --native-codex PATH (or SESSION_DELIVERY_NATIVE_CODEX,
LEGION_TEST_CODEX, then codex on PATH) selects that binary, not the other steps' stand-in.
--codex-old-plugin (c-codex-old-plugin) runs alone, on the Codex host built from that merge base
(--plugins-from may name it), with the web app --web-dist names, and fails on a host built from
another revision. With --older-dispatch it records the rows the merge base's own Dispatch and web
draw; with --codex-reference FILE, that run's report, it requires each of those rows. Each run
that derives the merge base prints it and records it in its report (mergeBase).
--older-dispatch: explicitly names a web older than the head (c-old-clients step 2 or the
original-main omission control). Where that web predates event rows, built from a revision that
f048df29 is no ancestor of, expect its legacy person style for an event, while retaining every
sender, word, identity and order check. Omit it for the head web, even with old plugins.
Without --baseline (step 2), a head plugin's event must be drawn once, under its frame's id, from
its exact frame, its first line the source heading; that web renders markdown, so its words are
not compared with the frame's, and it keeps its own place for a Send. Dispatch's log must hold
no error, no warning about an agent, a frame or a stream, and no 4xx or 5xx answer.
--web-revision REV: with --older-dispatch and --web-dist, the revision the web app --web-dist
names was built from, taken on the caller's word, since a dist that bun run build:web writes
records no revision of its own. A web the stack builds itself is built from the plugins'
revision, and --codex-old-plugin's is the merge base's, so neither takes it.
--main-web DIR: with --baseline --plugins-from and --web-dist on the head's web (c-old-clients
step 1), DIR is main's web app, which main's envoy-dispatch, SESSION_DELIVERY_MAIN_DISPATCH_BIN,
serves beside the head's Dispatch on the same stack. Both views read the same sessions; each
observation reads main's page, then the head's, judged against it, then main's page again: each
case drawn as main's view drew it, once, from the same frames, in its style and words, and none
lost or added, but for a row not the person's that this web draws as an event row, and a Send at
its journal place. main's view's reports are written to main-view.json beside report.json.
main's web is taken as built from --plugins-from's revision.
--control NAME: with --main-web, the run is the step 1 control NAME of
scripts/e2e/testdata/old-clients-step1-controls.json, and passes only with the verdict and the
failure of a case that table names. A control whose row names piAsk is one of the Oh My Pi ask's
and runs with --pi-ask; any other runs without it. With --older-dispatch --web-dist and no
--baseline, Codex step, focused step or native profile, the run is the step 2 control NAME of
scripts/e2e/testdata/old-clients-step2-controls.json, from a checkout with its patch applied, and
passes only with the verdict and exit that table names, by the failures of the reports it names
alone.
--pi-ask: with --main-web, only c-old-clients step 1's interactive Oh My Pi ask: in an Oh My Pi
terminal with its built-in tools, a call that fails, then an ask form read while the person
leaves it open, live and after a reload, then answered at the terminal; the head's page must
also draw the open ask's question notice and each call's state. main's view must hold the ask's
cases, none failing, or the run is invalid proof.
The exposure guard still judges a legacy person's row of an event frame as that event.
--send-order-case 1|3: with --send-order --baseline, the one case that baseline must fail. Case 1's
control is the head with each accepted Send kept at its press place until a reload; case 3's is the
head with the restored Send placed at its stored time. The guide's patch makes each, on its own
web.
The regular run asks a Claude Code terminal's model for an AskUserQuestion form and answers it in
the terminal; --sender-origin's head run pastes its blocks into a Claude Code terminal and an
interactive Oh My Pi (SESSION_DELIVERY_OMP), and --pi-ask asks such an Oh My Pi for an ask form.
Those terminals run on the served model: ANTHROPIC_BASE_URL, SESSION_DELIVERY_MODEL_KEY_FILE and
SESSION_DELIVERY_MODEL, as the stack's sessions do. A turn any session's model refused for its
window fails the run.
Exit 0: head passed, a Codex reference recorded, or the head's view drawn as main's view draws.
Exit 1: baseline omissions, misattribution and ordering defects proved, or the head's view drawn
otherwise than main's. Exit 2: invalid proof. Exit 3: a --control failed as its table names.`);
    return 0;
  }
  if (values["codex-stages"] !== undefined) {
    // c-sender-origin step 6 drives a stack already served with --real-sessions and
    // --codex-plugins-from, whose evidence directory DIR is, and whose banner names the rest.
    const named = (flag: string, value: string | undefined) => {
      if (!value)
        throw new Error(`--codex-stages needs --${flag}, as the served stack's banner names it`);
      return value;
    };
    const scratch = process.env.TMPDIR;
    if (!scratch) throw new Error("Set TMPDIR to the evidence volume");
    // Loaded once the arguments are read, as the driver's other modules are: it brings in
    // Playwright, which `--help` and a refused argument must not need.
    const { runCodexStages } = await import("./lib/live-conversation-codex-stages");
    return runCodexStages(
      {
        work: resolve(values["codex-stages"]),
        dispatch: named("dispatch", values.dispatch),
        person: values.person ?? "live-delivery",
        thread: named("codex-thread", values["codex-thread"]),
        listener: named("listener", values.listener),
        tmux: named("codex-tmux", values["codex-tmux"])
          .split(" ")
          .filter((part) => part !== ""),
        codex: named("codex-bin", values["codex-bin"]),
      },
      await realpath(scratch),
      values.chromium ?? process.env.SESSION_SETTINGS_CHROMIUM
    );
  }
  const profile = values["native-attachments"];
  if (
    profile !== undefined &&
    profile !== "plan" &&
    profile !== "normal" &&
    profile !== "mentions"
  ) {
    throw new Error("--native-attachments needs plan, normal or mentions");
  }
  const focused = (
    ["claude-stop", "claude-commands", "history-page", "copied-rows"] as const
  ).filter((name) => values[name]);
  // The proofs of a stack with a Codex session, in the order they run.
  const codexSteps = (["sender-origin", "send-order", "codex-history"] as const).filter(
    (name) => values[name]
  );
  const oldPlugin = values["codex-old-plugin"] === true;
  const codexStack = oldPlugin || codexSteps.length > 0;
  if (focused.length > 0 && profile !== undefined) {
    throw new Error(
      "--claude-stop, --claude-commands, --history-page and --copied-rows run without --native-attachments"
    );
  }
  if (codexStack && (focused.length > 0 || profile !== undefined)) {
    throw new Error(
      "--sender-origin, --send-order, --codex-history and --codex-old-plugin run without the other steps"
    );
  }
  if (oldPlugin && codexSteps.length > 0) throw new Error("--codex-old-plugin runs alone");
  if (oldPlugin) {
    if (values.baseline) {
      throw new Error(
        `--codex-old-plugin has no --baseline: its control is the head run against a Dispatch or web that refuses a frame in the shape the merge base's Codex host writes and the head's does not (${OLD_HOST_FRAME_SHAPE})`
      );
    }
    if ((values["codex-reference"] === undefined) === (values["older-dispatch"] !== true)) {
      throw new Error(
        "--codex-old-plugin takes --codex-reference FILE, the report of the merge base's own run, or --older-dispatch, which is that run"
      );
    }
    if (values["web-dist"] === undefined) {
      throw new Error(
        "--codex-old-plugin draws on the web app --web-dist names: the head's, or the merge base's with --older-dispatch"
      );
    }
  } else if (values["codex-reference"] !== undefined) {
    throw new Error("--codex-reference goes with --codex-old-plugin");
  }
  const sendOrderCase = values["send-order-case"];
  if (sendOrderCase !== undefined && sendOrderCase !== "1" && sendOrderCase !== "3") {
    throw new Error("--send-order-case needs 1 or 3");
  }
  if (
    (sendOrderCase !== undefined) !==
    (values.baseline === true && values["send-order"] === true)
  ) {
    throw new Error(
      "--send-order --baseline names its one control case with --send-order-case 1 (the head's press-place patch) or 3 (the head's stored-time patch), and only that baseline takes it"
    );
  }
  if (
    sendOrderCase !== undefined &&
    (values["plugins-from"] === undefined || values["web-dist"] === undefined)
  ) {
    throw new Error(
      "--send-order --baseline runs the head's plugins on the web of the head with the case's patch: name --plugins-from and --web-dist"
    );
  }
  if (
    values["main-web"] !== undefined &&
    (!values.baseline ||
      values["older-dispatch"] ||
      values["plugins-from"] === undefined ||
      values["web-dist"] === undefined ||
      !process.env.SESSION_DELIVERY_MAIN_DISPATCH_BIN ||
      focused.length > 0 ||
      profile !== undefined ||
      codexStack)
  ) {
    throw new Error(
      "--main-web goes with --baseline --plugins-from --web-dist and SESSION_DELIVERY_MAIN_DISPATCH_BIN alone, the regular cases on the head's web beside main's"
    );
  }
  // c-old-clients step 2: the head's plugins on main's server and web, the regular cases alone.
  const stepTwo =
    values["older-dispatch"] === true &&
    values["web-dist"] !== undefined &&
    !values.baseline &&
    !codexStack &&
    focused.length === 0 &&
    profile === undefined;
  if (values.control !== undefined && values["main-web"] === undefined && !stepTwo) {
    throw new Error(
      "--control names a control of c-old-clients step 1, which runs with --main-web, or of step 2, which runs with --older-dispatch --web-dist and no --baseline, Codex step, focused step or native profile"
    );
  }
  const piAsk = values["pi-ask"] === true;
  if (piAsk && values["main-web"] === undefined) {
    throw new Error("--pi-ask runs c-old-clients step 1's Oh My Pi ask with --main-web");
  }
  if (
    values["older-dispatch"] &&
    values["web-dist"] !== undefined &&
    !oldPlugin &&
    values["web-revision"] === undefined
  ) {
    throw new Error(
      "--older-dispatch with --web-dist names a web older than the head: give the revision it was built from with --web-revision"
    );
  }
  if (
    values["web-revision"] !== undefined &&
    (!values["older-dispatch"] || values["web-dist"] === undefined || oldPlugin)
  ) {
    throw new Error(
      "--web-revision names the revision of the web --web-dist names on an --older-dispatch run, outside --codex-old-plugin, whose web is the merge base's"
    );
  }
  if (
    values.baseline &&
    (((focused.includes("history-page") || focused.includes("copied-rows")) &&
      focused.length > 1) ||
      (codexSteps.includes("codex-history") && codexSteps.length > 1)) &&
    values["plugins-from"] === undefined
  ) {
    throw new Error(
      `Run --history-page's baseline (${historyMainRevision}) and --copied-rows' (${copiedRowsMainRevision}) apart from each other and from the Claude Code steps' (${claudeMainRevision}), and --codex-history's (the merge base) apart from --sender-origin's (${orderBaseRevision}), or name --plugins-from`
    );
  }
  const omp = process.env.SESSION_DELIVERY_OMP ?? "";
  if (
    (profile === "normal" ||
      piAsk ||
      focused.includes("copied-rows") ||
      (codexSteps.includes("sender-origin") && !values.baseline)) &&
    !isAbsolute(omp)
  ) {
    throw new Error("Set SESSION_DELIVERY_OMP to the absolute path of the Oh My Pi in .omp-pin");
  }
  const scratch = process.env.TMPDIR;
  if (!scratch) throw new Error("Set TMPDIR to the evidence and build volume");
  // The merge base's own run of c-codex-old-plugin records the rows the head's run requires.
  const label =
    oldPlugin && values["older-dispatch"] ? "reference" : values.baseline ? "baseline" : "head";
  const steps = oldPlugin
    ? ["codex-old-plugin"]
    : [...focused, ...codexSteps, ...(piAsk ? ["pi-ask"] : [])];
  const evidenceName =
    profile !== undefined
      ? `${label}-native-${profile}`
      : steps.length > 0
        ? `${label}-${steps.join("-")}`
        : label;
  const temp = await realpath(scratch);
  const web = values["web-dist"] === undefined ? undefined : await realpath(values["web-dist"]);
  if (web !== undefined && !web.startsWith(`${temp}/`))
    throw new Error("Keep --web-dist under TMPDIR");
  const mainWeb = values["main-web"] === undefined ? undefined : await realpath(values["main-web"]);
  if (mainWeb !== undefined && !mainWeb.startsWith(`${temp}/`))
    throw new Error("Keep --main-web under TMPDIR");
  let reference: { path: string; report: Record<string, unknown> } | undefined;
  if (values["codex-reference"] !== undefined) {
    const path = await realpath(values["codex-reference"]);
    const report: unknown = JSON.parse(await readFile(path, "utf8"));
    if (
      typeof report !== "object" ||
      report === null ||
      Reflect.get(report, "label") !== "reference" ||
      Reflect.get(report, "verdict") !== "reference recorded"
    ) {
      throw new Error(`${path} is no recorded reference of --codex-old-plugin`);
    }
    reference = { path, report: report as Record<string, unknown> };
  }
  const [
    { withBrowser },
    {
      builtFromOrAfter,
      claudeCommandScenario,
      claudeStopScenario,
      historyPageScenario,
      scenarios,
      servesHistoryPages,
    },
    { codexHistoryScenario, codexOldPluginScenario, driverMergeBase },
    { senderOriginScenario },
    { sendOrderScenario },
    { copiedRowsScenario },
    { dispatchLogRefusals, EVENT_ROWS_FIRST, sessionWindows },
    {
      OLD_CLIENTS_CONTROLS,
      OLD_CLIENTS_STEP2_CONTROLS,
      readControl,
      readStepTwoControl,
      reportLines,
      runVerdict,
    },
    { claudeQuestionScenario },
    { askMainViewFailures, piAskScenario },
  ] = await Promise.all([
    import("./lib/live-conversation-browser"),
    import("./lib/live-conversation-scenarios"),
    import("./lib/live-conversation-codex"),
    import("./lib/live-conversation-sender-origin"),
    import("./lib/live-conversation-send-order"),
    import("./lib/live-conversation-copied-rows"),
    import("./lib/live-conversation-check"),
    import("./lib/live-conversation-verdict"),
    import("./lib/live-conversation-terminal-cases"),
    import("./lib/live-conversation-pi-ask"),
  ]);
  const control =
    values.control === undefined
      ? undefined
      : values["main-web"] !== undefined
        ? await readControl(OLD_CLIENTS_CONTROLS, values.control)
        : await readStepTwoControl(OLD_CLIENTS_STEP2_CONTROLS, values.control);
  if (control?.step === 1 && control.piAsk !== piAsk) {
    throw new Error(
      control.piAsk
        ? `--control ${control.name} is a control of the Oh My Pi ask: run it with --pi-ask`
        : `--control ${control.name} is no control of the Oh My Pi ask: run it without --pi-ask`
    );
  }
  const mergeBase = await driverMergeBase(
    {
      oldPlugin,
      baseline: values.baseline === true,
      codexHistory: codexSteps.includes("codex-history"),
      pluginsFrom: values["plugins-from"],
    },
    resolve(import.meta.dir, "../..")
  );
  if (mergeBase !== undefined)
    console.log(`Merge base: ${mergeBase} (git merge-base origin/main HEAD)`);
  const defaultRevision = (): string | undefined => {
    if (!values.baseline) return undefined;
    if (codexSteps.length > 0) return orderBaseRevision;
    if (focused.includes("history-page")) return historyMainRevision;
    if (focused.includes("copied-rows")) return copiedRowsMainRevision;
    return focused.length > 0 ? claudeMainRevision : mainRevision;
  };
  const rev = values["plugins-from"] ?? mergeBase ?? defaultRevision();
  if (profile !== undefined && values.baseline && rev !== mainRevision) {
    throw new Error(`The native attachment baseline uses ${mainRevision}`);
  }
  // A Claude Code step's earlier turns: its sessions answer history pages at the head, and on a
  // baseline only where its plugins are built from the first `main` whose sessions do, or later.
  const claudeHistory =
    !values.baseline ||
    (rev !== undefined &&
      (focused.includes("claude-stop") || focused.includes("claude-commands")) &&
      (await servesHistoryPages(rev, historyMainRevision, resolve(import.meta.dir, "../.."))));
  // A web draws an event frame as a person's row where it is built from a revision before the
  // first that draws event rows. A web the stack builds itself comes from the plugins' revision,
  // or from this checkout with none, and --codex-old-plugin's is the merge base's.
  const predatesEventRows = async (revision: string) =>
    !(await builtFromOrAfter(
      revision,
      EVENT_ROWS_FIRST,
      resolve(import.meta.dir, "../.."),
      `whether the web built from ${revision} draws event rows`
    ));
  const webRevision = oldPlugin
    ? mergeBase
    : (values["web-revision"] ?? (web === undefined ? rev : undefined));
  const headPredates =
    values["older-dispatch"] === true &&
    webRevision !== undefined &&
    (await predatesEventRows(webRevision));
  const mainPredates = mainWeb !== undefined && rev !== undefined && (await predatesEventRows(rev));
  // The head's plugins on `main`'s server and web (c-old-clients step 2): Dispatch's log, read
  // before the stack stops, must refuse nothing they or the view asked of it. c-codex-old-plugin
  // reads its own step's part of the log the same way (`codexOldPluginScenario`).
  const checksDispatchLog = values["older-dispatch"] === true && !values.baseline && !oldPlugin;
  let dispatchRefusals: string[] | undefined;
  // Keep the real Claude bridge's nested Unix socket path within sockaddr_un.
  const evidence = await mkdtemp(join(temp, "live-conv."));
  const work = join(evidence, "stack");
  await mkdir(work, { mode: 0o700 });
  console.log(`Evidence: ${evidence}`);
  const stack = Bun.spawn(
    [
      "bash",
      join(import.meta.dir, "envoy-session-delivery.sh"),
      "--serve",
      "--conversation-fixtures",
      ...(profile !== undefined
        ? ["--native-attachments", profile]
        : process.env.ANTHROPIC_BASE_URL
          ? ["--log-model-requests"]
          : []),
      ...(rev === undefined ? [] : ["--plugins-from", rev]),
      ...(codexStack ? ["--codex"] : []),
    ],
    {
      cwd: resolve(import.meta.dir, "../.."),
      env: {
        ...process.env,
        SESSION_DELIVERY_EVIDENCE_DIR: work,
        SESSION_DELIVERY_OMP: process.env.SESSION_DELIVERY_OMP ?? process.env.LEGION_OMP_PATH,
        ...(web === undefined ? {} : { SESSION_DELIVERY_WEB_DIST: web }),
        ...(mainWeb === undefined ? {} : { SESSION_DELIVERY_MAIN_WEB_DIST: mainWeb }),
      },
      stderr: "inherit",
      stdin: "ignore",
      stdout: "inherit",
    }
  );
  const cancel = new AbortController();
  const { signal } = cancel;
  let stopping = false;
  const exited = stack.exited.then((status) => {
    if (!stopping) cancel.abort(new Error(`Loopback stack exited ${status}; see ${work}/logs`));
    return status;
  });
  const stop = () => {
    if (stopping) return;
    stopping = true;
    if (stack.exitCode === null) stack.kill("SIGTERM");
  };
  const interrupt = () => {
    cancel.abort(new Error("Conversation proof interrupted"));
    stop();
  };
  process.on("SIGINT", interrupt);
  process.on("SIGTERM", interrupt);

  let rig: Rig | undefined;
  let webDigest: string | undefined;
  let cases: Report[] = [];
  let mainPage: ConversationPage | undefined;
  let mainDispatchLog: string | undefined;
  let browserErrors: string[] = [];
  let historyProbeErrors: string[] = [];
  let historyProbeResponses: HistoryProbeResponse[] = [];
  let historyProbeFailures: string[] = [];
  let nativeInventory: NativeAttachmentInventoryEntry[] = [];
  let nativePiProvider: NativePiProviderProof | undefined;
  let nativeMentionProvider: NativeMentionAdmission | undefined;
  let observedNativePin = false;
  const failures: string[] = [];
  try {
    const manifest = join(work, "conversation.json");
    rig = await waitFor(
      "the loopback stack manifest",
      async ({ signal }) => {
        try {
          return JSON.parse(await readFile(manifest, { encoding: "utf8", signal })) as Rig;
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
          return undefined;
        }
      },
      900000,
      signal
    );
    if (profile !== undefined) {
      observedNativePin = rig.claudeReported === `${nativeClaudePin} (Claude Code)`;
      if (!observedNativePin)
        throw new Error(`The native attachment proof requires Claude Code ${nativeClaudePin}`);
    }
    for (const url of [rig.url, rig.listener]) {
      const parsed = new URL(url);
      if (parsed.protocol !== "http:" || parsed.hostname !== "127.0.0.1" || parsed.origin !== url)
        throw new Error("The fixture endpoints must be HTTP loopback origins");
    }
    for (const session of [rig.pi, rig.cc]) {
      // Pi can register before it creates its journal. Its parent already belongs to the rig.
      const paths = [
        session.home,
        dirname(session.transcript),
        session.fifo,
        session.rpcLog,
        session.stderr,
      ];
      for (const path of paths) {
        if (!(await realpath(path)).startsWith(`${work}/`))
          throw new Error("The fixture sessions must belong to this run");
      }
      if (!(await stat(session.fifo)).isFIFO()) throw new Error("The fixture input is not a FIFO");
    }
    // The bridge makes its inbox under the run's private runtime directory, which keeps the
    // socket's path short (`cc_runtime_dir` in envoy-session-delivery.sh).
    const runtime = await realpath(rig.ccRuntime);
    const inbox = await realpath(rig.ccInbox);
    if (
      !runtime.startsWith("/tmp/envoy-cc.") ||
      ((await stat(runtime)).mode & 0o077) !== 0 ||
      !inbox.startsWith(`${runtime}/`) ||
      !(await stat(inbox)).isSocket()
    ) {
      throw new Error("The Claude Code inbox is not a Unix socket in this run's runtime directory");
    }
    if (codexStack) {
      const codex = rig.codex;
      if (codex === undefined) throw new Error("The stack started no Codex session");
      for (const path of [codex.home, codex.transcript, codex.plugin, codex.fifo, codex.out]) {
        if (!(await realpath(path)).startsWith(`${work}/`))
          throw new Error("The Codex session must belong to this run");
      }
      if (!(await stat(codex.fifo)).isFIFO()) throw new Error("The Codex input is not a FIFO");
    }
    if (mainWeb !== undefined) {
      const parsed = new URL(rig.mainUrl ?? "");
      if (
        parsed.protocol !== "http:" ||
        parsed.hostname !== "127.0.0.1" ||
        parsed.origin !== rig.mainUrl
      )
        throw new Error("main's view must be an HTTP loopback origin beside the head's");
    }
    const checkedRig = { ...rig, ccInbox: inbox };
    cases = await withBrowser(
      rig.url,
      rig.person,
      values.chromium ?? process.env.SESSION_SETTINGS_CHROMIUM,
      join(evidence, `${evidenceName}-trace.zip`),
      signal,
      async (view) => {
        browserErrors = view.errors;
        historyProbeErrors = view.historyProbeErrors;
        historyProbeResponses = view.historyProbeResponses;
        historyProbeFailures = view.historyProbeFailures;
        view.olderDispatch = values["older-dispatch"] === true;
        view.predatesEventRows = headPredates;
        if (view.beside !== undefined) {
          view.beside.olderDispatch = true;
          view.beside.predatesEventRows = mainPredates;
          view.beside.recordsReference = true;
          mainPage = view.beside;
        }
        // The driver's Claude Code terminal, as `historyPageScenario` starts it, for the cases a
        // person types or answers there.
        const claudeTerminal = {
          scratch: temp,
          cli: join(work, "bin/claude"),
          plugin: join(work, "claude-envoy"),
          envoyConfig: join(checkedRig.cc.home, "config/envoy.json"),
        };
        if (oldPlugin) {
          if (mergeBase === undefined) throw new Error("The older Codex host has no merge base");
          return codexOldPluginScenario(view, checkedRig, reference, mergeBase);
        }
        if (codexSteps.length > 0) {
          const baseline = values.baseline === true;
          const reports: Report[] = [];
          // The Claude Code pane restarts at the end of the sender proof and in the Send order's
          // last case; the Codex history fills the Codex session last.
          if (codexSteps.includes("sender-origin")) {
            reports.push(
              ...(await senderOriginScenario(
                view,
                checkedRig,
                baseline,
                {
                  scratch: temp,
                  evidence: join(evidence, "native-sender-origin"),
                  cli: values["native-codex"],
                },
                {
                  claude: claudeTerminal,
                  pi: {
                    scratch: temp,
                    omp,
                    plugin: join(work, "pi-envoy/dist/envoy.js"),
                    envoyConfig: join(checkedRig.pi.home, "home/.config/legion/envoy.json"),
                  },
                  evidence: join(evidence, "terminal-senders"),
                }
              ))
            );
          }
          if (codexSteps.includes("send-order")) {
            const control = sendOrderCase === "1" ? 1 : sendOrderCase === "3" ? 3 : undefined;
            reports.push(...(await sendOrderScenario(view, checkedRig, control)));
          }
          if (codexSteps.includes("codex-history")) {
            reports.push(...(await codexHistoryScenario(view, checkedRig, baseline)));
          }
          return reports;
        }
        if (focused.length > 0) {
          const reports: Report[] = [];
          // The Stop first and the commands last: their model pick ends them, and no turn may run
          // on the model it picked, as the pane turns of the history page would.
          if (focused.includes("claude-stop")) {
            reports.push(
              ...(await claudeStopScenario(
                view,
                checkedRig,
                values.baseline === true,
                claudeHistory
              ))
            );
          }
          if (focused.includes("history-page")) {
            reports.push(
              ...(await historyPageScenario(view, checkedRig, values.baseline === true, {
                scratch: temp,
                cli: join(work, "bin/claude"),
                plugin: join(work, "claude-envoy"),
                envoyConfig: join(checkedRig.cc.home, "config/envoy.json"),
              }))
            );
          }
          if (focused.includes("copied-rows")) {
            reports.push(
              ...(await copiedRowsScenario(view, values.baseline === true, {
                omp,
                evidence,
                plugin: join(work, "pi-envoy/dist/envoy.js"),
                envoyConfig: join(checkedRig.pi.home, "home/.config/legion/envoy.json"),
              }))
            );
          }
          if (focused.includes("claude-commands")) {
            reports.push(
              ...(await claudeCommandScenario(
                view,
                checkedRig,
                values.baseline === true,
                claudeHistory
              ))
            );
          }
          return reports;
        }
        if (piAsk) {
          return piAskScenario(
            view,
            values.baseline === true,
            {
              scratch: temp,
              omp,
              plugin: join(work, "pi-envoy/dist/envoy.js"),
              envoyConfig: join(checkedRig.pi.home, "home/.config/legion/envoy.json"),
            },
            join(evidence, "pi-ask")
          );
        }
        if (profile === undefined) {
          const regular = await scenarios(view, checkedRig, values.baseline === true);
          regular.push(
            ...(await claudeQuestionScenario(
              view,
              values.baseline === true,
              claudeTerminal,
              join(evidence, "claude-question")
            ))
          );
          return regular;
        }
        const terminalOptions = checkedRig.nativeModelUrl
          ? {
              // The Claude mod socket cannot bind below the deeper stack fixture directory.
              scratch: temp,
              cli: join(work, "bin/claude"),
              plugin: join(work, "claude-envoy"),
              envoyConfig: join(checkedRig.cc.home, "config/envoy.json"),
              modelUrl: checkedRig.nativeModelUrl,
            }
          : undefined;
        if (profile === "mentions") {
          if (!terminalOptions) throw new Error("The fixture's model URL is missing");
          const mentions = await nativeMentionScenario(
            view,
            values.baseline === true,
            terminalOptions
          );
          ({ cases, nativeInventory, provider: nativeMentionProvider } = mentions);
          // Cover the shared terminal lifecycle without running the normal or Pi profiles.
          const resource = await nativeResourceScenario(
            view,
            values.baseline === true,
            terminalOptions
          );
          nativeInventory.push(...resource.nativeInventory);
          cases.push(...resource.cases);
          return cases;
        }
        const result = await nativeAttachmentScenarios(
          view,
          checkedRig.cc,
          values.baseline === true,
          profile
        );
        ({ cases, nativeInventory } = result);
        if (profile === "normal") {
          if (!terminalOptions) throw new Error("The fixture's model URL is missing");
          const resource = await nativeResourceScenario(
            view,
            values.baseline === true,
            terminalOptions
          );
          nativeInventory.push(...resource.nativeInventory);
          result.cases.push(...resource.cases);
          const pi = await nativePiAppendixScenario(view, values.baseline === true, {
            omp,
            evidence,
            plugin: join(work, "pi-envoy/dist/envoy.js"),
            envoyConfig: join(checkedRig.pi.home, "home/.config/legion/envoy.json"),
          });
          nativePiProvider = pi.provider;
          result.cases.push(...pi.cases);
        }
        return result.cases;
      },
      mainWeb !== undefined && rig.mainUrl !== undefined
        ? { url: rig.mainUrl, trace: join(evidence, `${evidenceName}-main-trace.zip`) }
        : undefined
    );
    signal.throwIfAborted();
    if (checksDispatchLog) {
      dispatchRefusals = dispatchLogRefusals(await readFile(rig.dispatchLog, "utf8"));
      if (dispatchRefusals.length > 0) {
        failures.push(`Dispatch's log refused or failed: ${dispatchRefusals[0]}`);
      }
    }
    if (mainPage !== undefined && rig.mainDispatchLog !== undefined) {
      mainDispatchLog = await readFile(rig.mainDispatchLog, "utf8");
    }
    webDigest = new Bun.CryptoHasher("sha256")
      .update(await Bun.file(join(rig.web, "index.html")).arrayBuffer())
      .digest("hex");
    signal.throwIfAborted();
  } catch (error) {
    const reason = signal.aborted ? signal.reason : error;
    failures.push(
      reason instanceof Error ? reason.message.split("\n", 1).join("") : "The driver stopped"
    );
  } finally {
    stop();
    try {
      const status = await Promise.race([exited, sleep(95000, "timeout", { ref: false })]);
      if (status === "timeout") {
        stack.unref();
        failures.push("The loopback stack did not finish cleanup within 95 seconds");
      } else if (status !== 143 && status !== 0) {
        failures.push(`The loopback stack exited ${status}; see ${work}/logs`);
      }
    } finally {
      process.removeListener("SIGINT", interrupt);
      process.removeListener("SIGTERM", interrupt);
    }
  }
  // Each session's largest prompt, and a turn its model refused for its window, which leaves
  // every case after it unproved: the stack's sessions keep their transcripts under its evidence.
  const windows = await sessionWindows(join(work, "sessions")).catch((error: unknown) => {
    failures.push(`The sessions' transcripts could not be read: ${String(error)}`);
    return [];
  });
  for (const { transcript, refusals } of windows) {
    for (const refusal of refusals) failures.push(`${transcript}: ${refusal}`);
  }
  if (signal.aborted && failures.length === 0) failures.push("Conversation proof interrupted");
  // Against `main`'s own drawing (--main-web) no baseline expectation decides a case.
  if (
    values.baseline &&
    mainWeb === undefined &&
    !cases.some(
      (item) =>
        item.verdict === "omission witnessed" ||
        item.verdict === "misattribution witnessed" ||
        item.verdict === "ordering defect witnessed"
    )
  ) {
    failures.push("No baseline omission, misattribution or ordering defect was proved");
  }
  // A row can arrive above a quick Send in the gap between Dispatch's answer and the reader's
  // second scroll-up, so each case may check none. The held-turn Send draws its rows long after
  // that gap, so a run with no checked row has proved nothing about the reader's place. A web
  // older than event rows keeps its own place for a Send, so it is held to none of this.
  const sendWatches = cases.flatMap(({ sendWatch }) => (sendWatch ? [sendWatch] : []));
  if (
    !values.baseline &&
    values["older-dispatch"] !== true &&
    sendWatches.length > 0 &&
    !sendWatches.some((watch) => watch.rowsAboveSendWhileScrolled > 0)
  ) {
    failures.push("No row was drawn above a pending Send while the reader was scrolled up");
  }
  if (piAsk) failures.push(...askMainViewFailures(mainPage?.recorded ?? []));
  // An older web's history support probe is answered 409 for a session with no history responder,
  // which Chromium logs as a console error at the probe's address: the no-history answer two runs
  // witness, a reference run, which still records its rows, and the baseline of --codex-history
  // alone, whose `main` reads no page. Either may hold those errors as `historyProbeExcused` allows,
  // and every other run, each head run among them, stays invalid on any browser error.
  const historyControl =
    values.baseline === true && codexSteps.length === 1 && codexSteps[0] === "codex-history";
  const judged = runVerdict({
    cases,
    failures,
    browserErrors,
    ...((label === "reference" || historyControl) && {
      excused: { historyProbeErrors, historyProbeResponses, historyProbeFailures },
    }),
    ...(mainPage !== undefined && { main: { view: mainPage, log: mainDispatchLog } }),
    ...(control !== undefined && { control }),
    proves:
      mainWeb !== undefined
        ? "drawn as main draws"
        : values.baseline
          ? "negative control proved"
          : label === "reference"
            ? "reference recorded"
            : "head passed",
  });
  const { verdict } = judged;
  const attachmentCases = cases.flatMap(({ nativeAttachment }) => nativeAttachment ?? []);
  await Bun.write(
    join(
      evidence,
      profile !== undefined
        ? `${evidenceName}-receipt.json`
        : codexStack
          ? `${evidenceName}-report.json`
          : "report.json"
    ),
    `${JSON.stringify(
      {
        browserErrors,
        dispatchRefusals,
        historyProbeErrors,
        historyProbeResponses,
        historyProbeFailures,
        cases,
        failures: judged.failures,
        label,
        mainView: mainWeb === undefined ? undefined : "main-view.json",
        mergeBase,
        olderDispatch: values["older-dispatch"] === true,
        plugins: rig?.plugins,
        nativePiProvider,
        nativeMentionProvider,
        sessionWindows: windows,
        ...(profile !== undefined && {
          nativeAttachments: {
            profile,
            pin: {
              expected: nativeClaudePin,
              reported: rig?.claudeReported,
              observed: observedNativePin,
            },
            exactNativeIdsObserved:
              attachmentCases.length > 0 &&
              attachmentCases.every((receipt) => receipt.exactUuidObserved) &&
              new Set(attachmentCases.map(({ wireId }) => wireId)).size === attachmentCases.length,
            inventory: nativeInventory,
          },
        }),
        verdict,
        web: rig?.web,
        webDigest,
      },
      null,
      2
    )}\n`,
    { mode: 0o600 }
  );
  if (mainWeb !== undefined) {
    await Bun.write(
      join(evidence, "main-view.json"),
      `${JSON.stringify(
        {
          plugins: rig?.plugins,
          pluginsRevision: rig?.pluginsRevision,
          dispatchSha256: rig?.mainDispatchSha256,
          web: mainWeb,
          webSha256: rig?.mainWebSha256,
          url: rig?.mainUrl,
          cases: mainPage?.recorded ?? [],
        },
        null,
        2
      )}\n`,
      { mode: 0o600 }
    );
  }
  for (const item of cases) {
    const expectation =
      values.baseline && mainWeb === undefined ? `; baseline expects ${item.baseline}` : "";
    for (const line of reportLines(item, expectation)) console.log(line);
  }
  for (const failure of [...browserErrors, ...judged.failures]) console.error(failure);
  console.log(`Conversation proof: ${verdict}`);
  return judged.exitCode;
}

try {
  process.exitCode = await drive();
} catch (error) {
  console.error(error instanceof Error ? error.message : "Conversation proof failed to start");
  process.exitCode = 2;
}

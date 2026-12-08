import { mkdir, mkdtemp, readFile, realpath, stat } from "node:fs/promises";
import { dirname, isAbsolute, join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { parseArgs } from "node:util";
import type { Report } from "./lib/live-conversation-check";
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

const mainRevision = "ea1a15a6dd7ff40fe98228008d979e5071fe235e";
// The first `main` with the live view's Stop of a Claude Code turn, which the pin above predates:
// the control of the focused Claude Code runs.
const claudeMainRevision = "f038551e7c3440bf5c3a087b4471834a6b65f95a";
// The first `main` whose sessions answer a view's "Load earlier turns" with history pages:
// the control of the earlier-turns step.
const historyMainRevision = "5f38fc74b966fd82f7a4f125c4661574a24e112e";

async function drive(): Promise<number> {
  const { values } = parseArgs({
    options: {
      baseline: { type: "boolean" },
      chromium: { type: "string" },
      "claude-commands": { type: "boolean" },
      "claude-stop": { type: "boolean" },
      help: { short: "h", type: "boolean" },
      "history-page": { type: "boolean" },
      "native-attachments": { type: "string" },
      "older-dispatch": { type: "boolean" },
      "plugins-from": { type: "string" },
      "web-dist": { type: "string" },
    },
  });
  if (values.help) {
    console.log(`bun scripts/e2e/live-conversation.ts [--baseline] [--plugins-from REV] [--web-dist DIR] [--chromium PATH]
                                       [--native-attachments plan|normal|mentions | --claude-stop --claude-commands --history-page]
                                       [--older-dispatch]
Run c-shown-local on a fresh loopback stack. --baseline defaults to ${mainRevision}.
--claude-stop: only the step that presses the live view's Stop on a Claude Code turn.
--claude-commands: only a Send in a command-output shape and a model pick, each from Dispatch.
--history-page: only the step that opens an Oh My Pi session, a Claude Code pane and a Claude
Code terminal after event rows older than the replay window, then presses the live view's "Load
earlier turns".
Each of the three runs without the regular cases, alone or with the others on one stack.
The Claude Code steps' --baseline defaults to ${claudeMainRevision}, --history-page's to
${historyMainRevision}; a baseline of --history-page with either names --plugins-from.
--older-dispatch: the Dispatch and web under test predate event rows (c-old-clients step 2), so the
exposure guard judges a person's row drawn from an event frame as that event.
Exit 0: head passes. Exit 1: baseline omissions, misattribution and ordering defects proved. Exit 2: invalid proof.`);
    return 0;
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
  const focused = (["claude-stop", "claude-commands", "history-page"] as const).filter(
    (name) => values[name]
  );
  if (focused.length > 0 && profile !== undefined) {
    throw new Error(
      "--claude-stop, --claude-commands and --history-page run without --native-attachments"
    );
  }
  if (
    values.baseline &&
    focused.includes("history-page") &&
    focused.length > 1 &&
    values["plugins-from"] === undefined
  ) {
    throw new Error(
      `Run --history-page's baseline (${historyMainRevision}) apart from the Claude Code steps' (${claudeMainRevision}), or name --plugins-from`
    );
  }
  const omp = process.env.SESSION_DELIVERY_OMP ?? "";
  if (profile === "normal" && !isAbsolute(omp)) {
    throw new Error("Set SESSION_DELIVERY_OMP to the absolute path of the Oh My Pi in .omp-pin");
  }
  const scratch = process.env.TMPDIR;
  if (!scratch) throw new Error("Set TMPDIR to the evidence and build volume");
  const label = values.baseline ? "baseline" : "head";
  const evidenceName =
    profile !== undefined
      ? `${label}-native-${profile}`
      : focused.length > 0
        ? `${label}-${focused.join("-")}`
        : label;
  const temp = await realpath(scratch);
  const rev =
    values["plugins-from"] ??
    (values.baseline
      ? focused.includes("history-page")
        ? historyMainRevision
        : focused.length > 0
          ? claudeMainRevision
          : mainRevision
      : undefined);
  if (profile !== undefined && values.baseline && rev !== mainRevision) {
    throw new Error(`The native attachment baseline uses ${mainRevision}`);
  }
  const web = values["web-dist"] === undefined ? undefined : await realpath(values["web-dist"]);
  if (web !== undefined && !web.startsWith(`${temp}/`))
    throw new Error("Keep --web-dist under TMPDIR");
  const [
    { withBrowser },
    { claudeCommandScenario, claudeStopScenario, historyPageScenario, scenarios },
  ] = await Promise.all([
    import("./lib/live-conversation-browser"),
    import("./lib/live-conversation-scenarios"),
  ]);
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
    ],
    {
      cwd: resolve(import.meta.dir, "../.."),
      env: {
        ...process.env,
        SESSION_DELIVERY_EVIDENCE_DIR: work,
        SESSION_DELIVERY_OMP: process.env.SESSION_DELIVERY_OMP ?? process.env.LEGION_OMP_PATH,
        ...(web === undefined ? {} : { SESSION_DELIVERY_WEB_DIST: web }),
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
  let browserErrors: string[] = [];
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
    const checkedRig = { ...rig, ccInbox: inbox };
    cases = await withBrowser(
      rig.url,
      rig.person,
      values.chromium ?? process.env.SESSION_SETTINGS_CHROMIUM,
      join(evidence, `${evidenceName}-trace.zip`),
      signal,
      async (view) => {
        browserErrors = view.errors;
        view.olderDispatch = values["older-dispatch"] === true;
        if (focused.length > 0) {
          const reports: Report[] = [];
          // The Stop first and the commands last: their model pick ends them, and no turn may run
          // on the model it picked, as the pane turns of the history page would.
          if (focused.includes("claude-stop")) {
            reports.push(...(await claudeStopScenario(view, checkedRig, values.baseline === true)));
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
          if (focused.includes("claude-commands")) {
            reports.push(
              ...(await claudeCommandScenario(view, checkedRig, values.baseline === true))
            );
          }
          return reports;
        }
        if (profile === undefined) return scenarios(view, checkedRig, values.baseline === true);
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
      }
    );
    signal.throwIfAborted();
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
  if (signal.aborted && failures.length === 0) failures.push("Conversation proof interrupted");
  if (
    values.baseline &&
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
  // that gap, so a run with no checked row has proved nothing about the reader's place.
  const sendWatches = cases.flatMap(({ sendWatch }) => (sendWatch ? [sendWatch] : []));
  if (
    !values.baseline &&
    sendWatches.length > 0 &&
    !sendWatches.some((watch) => watch.rowsAboveSendWhileScrolled > 0)
  ) {
    failures.push("No row was drawn above a pending Send while the reader was scrolled up");
  }
  const valid =
    cases.length > 0 &&
    cases.every((item) => item.failures.length === 0) &&
    browserErrors.length === 0 &&
    failures.length === 0;
  const verdict = !valid
    ? "invalid proof"
    : values.baseline
      ? "negative control proved"
      : "head passed";
  const attachmentCases = cases.flatMap(({ nativeAttachment }) => nativeAttachment ?? []);
  await Bun.write(
    join(evidence, profile === undefined ? "report.json" : `${evidenceName}-receipt.json`),
    `${JSON.stringify(
      {
        browserErrors,
        cases,
        failures,
        label,
        plugins: rig?.plugins,
        nativePiProvider,
        nativeMentionProvider,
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
  for (const item of cases) {
    const expectation = values.baseline ? `; baseline expects ${item.baseline}` : "";
    console.log(`${item.verdict ?? "FAIL"} ${item.phase} / ${item.kind}${expectation}`);
    for (const failure of item.failures) console.log(`  ${failure}`);
  }
  for (const failure of [...browserErrors, ...failures]) console.error(failure);
  console.log(`Conversation proof: ${verdict}`);
  return verdict === "invalid proof" ? 2 : values.baseline ? 1 : 0;
}

try {
  process.exitCode = await drive();
} catch (error) {
  console.error(error instanceof Error ? error.message : "Conversation proof failed to start");
  process.exitCode = 2;
}

import { deepStrictEqual } from "node:assert/strict";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { blocks, type Fields, fields, text } from "./live-conversation-runtime";
import { checkConfig, relaySource } from "./no-native-ask-codex-control";
import {
  assertSharedSqliteRequirement,
  deferredResumeDisposition,
  deliveryCases,
  observeLive,
  type ResumeDispositionBlock,
  sendAndTake,
  standaloneCase,
} from "./no-native-ask-codex-delivery";
import type { HookAudit } from "./no-native-ask-codex-hooks";
import {
  assertOffer,
  asyncMessage,
  asyncQuestion,
  emptyShellExit,
  liteModel,
  planQuestion,
  refusal,
  result,
  shellAskArgs,
  type Turn,
} from "./no-native-ask-codex-model";
import { cloudPolicy } from "./no-native-ask-codex-policy";
import {
  type CodexOptions,
  codexRuntime,
  runCodexCase,
  updateMarketplace,
  type WireRow,
  waitFor,
} from "./no-native-ask-codex-runtime";
import { codexShardNames } from "./no-native-ask-codex-shards";
import { type Case, inbox, type Rig, requireCase } from "./no-native-ask-common";

const questionKey = "tools.experimental_request_user_input.enabled";
const messageKey = "features.send_message_to_user_async";
const questionSetting = "[tools.experimental_request_user_input]\nenabled = true\n";
const messageSetting = "[features]\nsend_message_to_user_async = true\n";
const launcherSource = "packages/envoy-client/src/dispatch-commands/codex.ts";
const filteredCatalog = "const filtered = codexFilteredCatalog(catalog);";
const catalogOpenReason =
  "Non-deterministic shell execution (one failure in four reviewed runs, ownership unresolved).";

export type CodexCase = Case & {
  blockedDisposition?: ResumeDispositionBlock;
  open?: string;
  hookAudit?: HookAudit;
};

export class KnownCatalogShellCrash extends Error {}

export function findCatalogShellCrash(rows: readonly WireRow[], thread: string, turn: Turn) {
  if (!emptyShellExit(turn, 139)) return undefined;
  return rows.find(({ direction, packet }) => {
    const params = fields(packet.params);
    const item = fields(params.item);
    const command = text(item.command);
    return (
      direction === "server" &&
      packet.method === "item/completed" &&
      params.threadId === thread &&
      item.type === "commandExecution" &&
      command.startsWith("/bin/sh -c ") &&
      command.includes(turn.ask) &&
      item.exitCode === 139 &&
      item.durationMs === 0 &&
      (item.aggregatedOutput === null || item.aggregatedOutput === "")
    );
  });
}

export async function codexCases(rig: Rig, shard?: string): Promise<CodexCase[]> {
  const selected = shard && codexShardNames(shard);
  const cases: CodexCase[] = [];
  const deadline =
    Number(process.env.NO_NATIVE_ASK_CODEX_DEADLINE_S) * 1000 || Date.now() + 1_650_000;
  const startConcurrent: Array<() => void> = [];
  let startupPassed = false;
  const add = (name: string, execute: Case["run"], concurrent = false): void => {
    const label = `codex-${name}`;
    const blockedDisposition = deferredResumeDisposition(name);
    const independent = name === "signed-out" || name === "dispatch-ask-outside-codex";
    const hookAudit: HookAudit = {
      aborts: [],
      wires: new Set(),
      panes: new Set(),
      execLogs: new Set(),
    };
    const run = async () => {
      const remaining = deadline - Date.now();
      requireCase(remaining > 0, "not run: Codex suite deadline reached");
      return runCodexCase(
        label,
        execute,
        Math.min(remaining, concurrent ? 1_020_000 : 120_000),
        hookAudit
      );
    };
    let background:
      | Promise<{ value: string; error?: never } | { value?: never; error: unknown }>
      | undefined;
    if (concurrent && (!selected || selected.has(label)))
      startConcurrent.push(() => {
        background = run().then(
          (value) => ({ value }),
          (error: unknown) => ({ error })
        );
      });
    cases.push({
      name: blockedDisposition ? `${label}-native` : label,
      hookAudit,
      ...(blockedDisposition ? { blockedDisposition } : {}),
      ...(name === "requirements-catalog" ? { open: catalogOpenReason } : {}),
      async run() {
        if (background) {
          const result = await background;
          if (result.value === undefined) throw result.error;
          return result.value;
        }
        requireCase(Date.now() < deadline, "not run: Codex suite deadline reached");
        requireCase(
          startupPassed || independent || name === "startup" || shard === label,
          "not run: Codex startup failed"
        );
        const result = await run();
        if (name === "startup") {
          startupPassed = true;
          for (const launch of startConcurrent) launch();
        }
        return result;
      },
    });
  };
  const using = (
    name: string,
    options: CodexOptions,
    execute: (runtime: Awaited<ReturnType<typeof codexRuntime>>) => Promise<string>,
    concurrent = false
  ) => {
    const run = async () => {
      const runtime = await codexRuntime(rig, name, options);
      try {
        const report = await execute(runtime);
        const planTurns = runtime.planDrafts.size;
        return planTurns
          ? `${report} plan-turns=${planTurns} enter-presses=${planTurns} (once per Plan draft) busy-rejections=0`
          : report;
      } finally {
        await runtime.close();
      }
    };
    add(name, run, concurrent);
  };

  using("startup", {}, async (runtime) => {
    const pane = await runtime.pane("served", [runtime.dispatch, "codex"]);
    const thread = await runtime.thread("thread/start");
    const turn = runtime.model.turn("startup transport", "", {});
    await runtime.play(pane, turn);
    requireCase(turn.requests.length > 0, "Codex finished without reaching the scripted model");
    return `thread=${thread} model-requests=${turn.requests.length}`;
  });

  const served = (
    name: string,
    native: string,
    action: "start" | "resume" | "fork" | "new" | "untrusted" = "start",
    model = liteModel
  ) =>
    using(name, { model, trustHooks: action !== "untrusted" }, async (runtime) => {
      const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
      const original = await runtime.thread("thread/start");
      let target = original;
      const untrusted = action === "untrusted";
      if (!untrusted) {
        await runtime.trust();
        const offset = runtime.wire.terminal.length;
        await tui.send("/new");
        target = await runtime.thread("thread/start", offset);
        const seed = runtime.model.turn("trusted seed", "", {});
        await runtime.play(tui, seed, false);
        const next = runtime.wire.terminal.length;
        if (action === "resume") {
          await tui.send("/new");
          await runtime.thread("thread/start", next);
          const resume = runtime.wire.terminal.length;
          await tui.send(`/resume ${target}`);
          requireCase(
            (await runtime.thread("thread/resume", resume)) === target,
            "Resume changed the selected thread ID"
          );
        }
        if (action === "fork" || action === "new") {
          await tui.send(`/${action}`);
          const other = await runtime.thread(
            action === "fork" ? "thread/fork" : "thread/start",
            next
          );
          requireCase(
            other !== target && other !== original,
            `${action} reused an existing thread ID`
          );
          target = other;
        }
      }
      const turn = runtime.model.turn(name, native);
      const stream = untrusted ? undefined : observeLive(rig, target, runtime.evidence);
      try {
        await runtime.play(tui, turn, native === planQuestion);
        assertOffer(turn, []);
        requireCase(
          turn.requests.some(({ top, additional }) =>
            model === liteModel ? additional.length > 0 : top.length > 0
          ),
          `No witnessed Responses tool declaration for ${model}`
        );
        requireCase(
          result(turn, "native").trim() === `unsupported call: ${native}`,
          `Codex did not return an unsupported-call refusal for ${native}`
        );
        requireCase(
          result(turn, "dispatch").includes("[exit 0]"),
          "The Dispatch tool did not run successfully"
        );
        requireCase(
          result(turn, "shell").includes(target),
          "The model's shell was not bound to the terminal's thread"
        );
        requireCase(
          runtime.turnThread(turn.prompt) === target,
          "The captured turn used another thread"
        );
        requireCase(
          !runtime.wire.terminal.some(({ direction, packet }) => {
            if (direction !== "server") return false;
            const params = fields(packet.params);
            const item = fields(params.item);
            return (
              (packet.method === "item/tool/requestUserInput" &&
                JSON.stringify(params).includes(turn.question)) ||
              (item.type === "agentMessage" && text(item.text).includes(turn.question))
            );
          }),
          "Codex emitted the native marker as a question request or agent message"
        );
        requireCase(runtime.mark(target) === "admitted", `${target} did not have an admitted mark`);
        const receipt = await inbox(rig, turn.ask, true);
        if (untrusted) {
          requireCase(
            !existsSync(join(runtime.evidence, "hook-runs.jsonl")),
            "An untrusted codex-envoy hook ran"
          );
        } else if (stream) {
          await stream.see(turn.finish);
          stream.noQuestion(turn.question);
          await sendAndTake(rig, runtime, target, tui, stream);
        }
        return `thread=${target} requests=${turn.requests.length} ${receipt} question-surfaces=absent (denied call arguments are tool evidence)`;
      } finally {
        stream?.close();
      }
    });

  served("first-turn-untrusted", planQuestion, "untrusted");
  served("start-plan", planQuestion);
  served("start-top-level-tools", planQuestion, "start", "gpt-5.5");
  served("start-async", asyncQuestion);
  served("start-async-message", asyncMessage);
  served("resume", planQuestion, "resume");
  served("fork", planQuestion, "fork");
  served("new", planQuestion, "new");

  using("subagent", { config: ["[features]", "multi_agent_v2 = true"] }, async (runtime) => {
    const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
    const parent = await runtime.thread("thread/start");
    const child = runtime.model.turn("child", asyncQuestion, { dispatch: true, shell: true });
    const root = runtime.model.turn("spawn child", "", { spawn: child.prompt });
    await runtime.play(tui, root, false);
    const activity = await waitFor(
      "the spawn call to start its subagent",
      async () =>
        runtime.wire.backend.find(({ direction, packet }) => {
          const params = fields(packet.params);
          const item = fields(params.item);
          return (
            direction === "server" &&
            packet.method === "item/started" &&
            params.threadId === parent &&
            item.type === "subAgentActivity" &&
            item.kind === "started" &&
            item.id === `proof_${root.nonce}_spawn`
          );
        }),
      30_000
    );
    const id = text(fields(fields(activity.packet.params).item).agentThreadId);
    requireCase(id && id !== parent, "Missing distinct child thread identity");
    await waitFor("subagent model result", async () => result(child, "shell") || undefined, 40_000);
    assertOffer(child, []);
    requireCase(
      result(child, "shell").includes(id) && result(child, "dispatch").includes("[exit 0]"),
      `Dispatch did not work on child ${id}: ${result(child, "dispatch") || "no MCP result"}`
    );
    return `parent=${parent} child=${id} ${await inbox(rig, child.ask, true)}`;
  });

  using("plugin-update", {}, async (runtime) => {
    const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
    await runtime.thread("thread/start");
    await runtime.trust();
    const offset = runtime.wire.terminal.length;
    await tui.send("/new");
    const target = await runtime.thread("thread/start", offset);
    const before = runtime.model.turn("before plugin update");
    await runtime.play(tui, before);
    assertOffer(before, []);
    const receipt = await inbox(rig, before.ask, true);
    const dispatchLog = join(runtime.evidence, "mcp-dispatch.jsonl");
    const serverPids = () =>
      readFileSync(dispatchLog, "utf8")
        .trim()
        .split("\n")
        .map((line) => fields(JSON.parse(line)).ppid);
    const oldServer = serverPids().at(-1);
    requireCase(
      typeof oldServer === "number",
      "No plugin subprocess identified the running MCP server"
    );
    const oldStart = runtime.wire.backend.find(
      ({ packet }) =>
        packet.method === "hook/started" && JSON.stringify(packet.params).includes(target)
    );
    requireCase(oldStart, "The trusted version wrote no SessionStart witness");
    const updated = join(runtime.evidence, "updated-market");
    const version = await updateMarketplace(runtime.market, updated);
    const marketplace = text(
      fields(JSON.parse(readFileSync(join(updated, ".agents/plugins/marketplace.json"), "utf8")))
        .name
    );
    runtime.run([runtime.codex, "plugin", "marketplace", "remove", marketplace]);
    runtime.run([runtime.codex, "plugin", "marketplace", "add", updated]);
    runtime.run([runtime.codex, "plugin", "add", `codex-envoy@${marketplace}`]);
    requireCase(
      existsSync(
        join(
          runtime.home,
          "plugins/cache",
          marketplace,
          "codex-envoy",
          version.version,
          ".codex-plugin/plugin.json"
        )
      ),
      "The new plugin version was not installed in Codex's cache"
    );
    const launch = runtime.record();
    const after = runtime.model.turn("same thread after plugin update");
    await runtime.play(tui, after);
    assertOffer(after, []);
    requireCase(
      result(after, "dispatch").includes("[exit 0]") &&
        runtime.record().pid === launch.pid &&
        serverPids().at(-1) === oldServer,
      "The installed update lost the existing Dispatch tool server"
    );
    const hookCut = runtime.wire.backend.length;
    const terminalCut = runtime.wire.terminal.length;
    await tui.send("/new");
    await runtime.thread("thread/start", terminalCut);
    const resumeCut = runtime.wire.terminal.length;
    await tui.send(`/resume ${target}`);
    requireCase(
      (await runtime.thread("thread/resume", resumeCut)) === target,
      "Resume after update targeted a different thread"
    );
    const resumed = runtime.model.turn("resumed after plugin update");
    await runtime.play(tui, resumed);
    assertOffer(resumed, []);
    requireCase(
      result(resumed, "dispatch").includes("[exit 0]"),
      "Dispatch tool stopped working on resume"
    );
    requireCase(
      !runtime.wire.backend
        .slice(hookCut)
        .some(
          ({ packet }) =>
            packet.method === "hook/started" &&
            JSON.stringify(packet.params).includes("sessionStart")
        ),
      "An untrusted updated SessionStart hook executed"
    );
    return `old=${version.previous} new=${version.version} app=${launch.pid} mcp=${oldServer} ${receipt} ${await inbox(rig, after.ask, true)} ${await inbox(rig, resumed.ask, true)}`;
  });

  using("signed-out", { signedOut: true }, async (runtime) => {
    const refused = runtime.run([runtime.dispatch, "codex"], {}, true);
    requireCase(
      refused.status === 1 && refused.stderr.trim() === "run `codex login` first",
      `Missing signed-out refusal: ${refused.stderr}`
    );
    requireCase(!runtime.wire.backend.length, "Signed-out launcher contacted an app server");
    return refused.stderr.trim();
  });

  for (const omitted of [false, true]) {
    const name = omitted ? "control-catalog-one-model-omitted" : "full-model-catalog";
    using(
      name,
      omitted
        ? {
            control: {
              target: "launcher",
              changes: [
                {
                  source: launcherSource,
                  find: filteredCatalog,
                  replace:
                    'const filtered = JSON.stringify((() => { const installed = JSON.parse(codexFilteredCatalog(catalog)); installed.models = installed.models.filter((model: { slug: string }) => model.slug !== "gpt-6.2-astra"); return installed; })());',
                },
              ],
            },
          }
        : {},
      async (runtime) => {
        const raw = fields(JSON.parse(runtime.run([runtime.codex, "debug", "models"]).stdout));
        const original = blocks(raw.models);
        requireCase(
          original.length > 1 &&
            original.some(
              (row) =>
                row.slug === liteModel &&
                Array.isArray(row.experimental_supported_tools) &&
                row.experimental_supported_tools.includes(asyncMessage)
            ),
          "The raw catalog did not offer the gpt-6.2-sol async message tool"
        );
        const removed = "gpt-6.2-astra";
        const filtered = original.map<Fields>((model) => ({
          ...model,
          experimental_supported_tools: Array.isArray(model.experimental_supported_tools)
            ? model.experimental_supported_tools.filter((tool) => tool !== asyncMessage)
            : [],
        }));
        const plain = await standaloneCase(runtime, async (call) =>
          call("model/list", { includeHidden: true })
        );
        await runtime.pane("served", [runtime.dispatch, "codex"]);
        await runtime.thread("thread/start");
        const actual = fields((await runtime.rpc("model/list", { includeHidden: true })).result);
        const data = blocks(plain.data);
        requireCase(
          data.some(({ hidden }) => hidden === true) && data.some(({ model }) => model === removed),
          "Plain model/list did not enumerate hidden and control models"
        );
        deepStrictEqual(
          JSON.parse(readFileSync(join(runtime.record().directory, "models.json"), "utf8")),
          { ...raw, models: omitted ? filtered.filter(({ slug }) => slug !== removed) : filtered }
        );
        deepStrictEqual(actual, {
          ...plain,
          data: omitted ? data.filter(({ model }) => model !== removed) : data,
        });
        return `full-models=${blocks(actual.data).length}${omitted ? ` omitted=${removed}` : ""}`;
      }
    );
  }

  for (const control of [false, true])
    using(
      control ? "control-account-change" : "blocks-account-change",
      control
        ? {
            control: {
              target: "launcher",
              changes: [
                { source: relaySource, find: "if (accountChange) {", replace: "if (false) {" },
              ],
            },
          }
        : {},
      async (runtime) => {
        await runtime.pane("served", [runtime.dispatch, "codex"]);
        await runtime.thread("thread/start");
        for (const [method, args] of [
          ["account/login/start", { type: "apiKey", apiKey: "synthetic-local-only" }],
          ["accountSession/switch", { accountId: "proof-workspace" }],
        ] as const) {
          const answer = await runtime.rpc(method, args);
          if (!control)
            requireCase(
              text(fields(answer.error).message).includes("outside `dispatch codex`"),
              `${method} did not reach the account guard`
            );
          const passed = runtime.wire.backend.some(
            ({ direction, packet }) => direction === "client" && packet.method === method
          );
          requireCase(passed === control, `${method}: unexpected forwarding decision`);
        }
        return control
          ? "both account control requests reached Codex"
          : "both account requests refused by the host";
      }
    );

  const managedCases = [
    {
      name: "requirements-catalog",
      file: "requirements.toml",
      value: (path: string) => `model_catalog_json = ${JSON.stringify(path)}\n`,
      tools: [asyncMessage],
    },
    {
      name: "managed-question",
      file: "managed_config.toml",
      value: () => questionSetting,
      tools: [planQuestion, asyncQuestion],
    },
    {
      name: "managed-message-feature",
      file: "managed_config.toml",
      value: () => messageSetting,
      tools: [asyncMessage],
    },
    {
      name: "system-default-question",
      file: "config.toml",
      value: () => questionSetting,
      tools: [],
    },
  ];
  for (const policy of managedCases) {
    for (const control of policy.tools.length ? [false, true] : [false])
      using(
        control ? `control-${policy.name}` : policy.name,
        { overlay: true, ...(control ? { control: checkConfig } : {}) },
        async (runtime) => {
          const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
          const first = await runtime.thread("thread/start");
          const initial = runtime.model.turn("first admitted thread");
          await runtime.play(tui, initial);
          assertOffer(initial, []);
          requireCase(
            runtime.mark(first) === "admitted",
            "Managed arm did not start with an admitted thread"
          );
          const path = join(runtime.evidence, "unfiltered-models.json");
          writeFileSync(path, runtime.run([runtime.codex, "debug", "models"]).stdout);
          writeFileSync(join(runtime.managed, policy.file), policy.value(path));
          const offset = runtime.wire.terminal.length;
          await tui.send("/new");
          const second = await runtime.thread("thread/start", offset);
          requireCase(
            second !== first &&
              runtime.mark(first) === "admitted" &&
              runtime.mark(second) === (control ? "admitted" : "refused"),
            "Managed setting did not refuse just the second thread"
          );
          const secondTurn = runtime.model.turn("refused thread", "", {
            dispatch: true,
            envoy: true,
            shell: true,
          });
          await runtime.play(tui, secondTurn);
          assertOffer(secondTurn, policy.tools);
          if (
            policy.name === "requirements-catalog" &&
            !control &&
            ["dispatch", "envoy_list"].every((tool) =>
              result(secondTurn, tool).includes(refusal)
            ) &&
            runtime.turnThread(secondTurn.prompt) === second
          ) {
            const crash = findCatalogShellCrash(runtime.wire.backend, second, secondTurn);
            if (crash) {
              const firstReceipt = await inbox(rig, initial.ask, true);
              const secondReceipt = await inbox(rig, secondTurn.ask, false);
              const item = fields(fields(crash.packet.params).item);
              throw new KnownCatalogShellCrash(
                `first=${first} second=${second} ${firstReceipt} ${secondReceipt} /bin/sh -c pid=${text(item.processId)} exited 139 at 0 ms with no output after both MCP refusals`
              );
            }
          }
          requireCase(
            control
              ? result(secondTurn, "dispatch").includes("[exit 0]")
              : ["dispatch", "envoy_list", "shell"].every((tool) =>
                  result(secondTurn, tool).includes(refusal)
                ),
            "Managed configuration had the wrong effect on Dispatch eligibility"
          );
          return `first=${first} second=${second} ${await inbox(rig, initial.ask, true)} ${await inbox(rig, secondTurn.ask, control)}`;
        }
      );
  }

  for (const control of [false, true])
    using(
      control ? "control-cloud-policy-refresh" : "cloud-policy-refresh",
      { overlay: true, ...(control ? { control: checkConfig } : {}) },
      async (runtime) => {
        const policy = cloudPolicy(runtime.evidence, runtime.managed, runtime.env);
        try {
          const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
          const first = await runtime.thread("thread/start");
          const prior = runtime.model.turn("before cloud policy refresh");
          await runtime.play(tui, prior);
          assertOffer(prior, []);
          const pid = runtime.record().pid;
          await policy.publish(() => runtime.rpc("configRequirements/read"));
          const offset = runtime.wire.terminal.length;
          await tui.send("/new");
          const second = await runtime.thread("thread/start", offset);
          await waitFor(
            "Envoy on the refreshed Codex thread",
            async () => {
              const update = runtime.wire.terminal.findLast(({ direction, packet }) => {
                const params = fields(packet.params);
                return (
                  direction === "server" &&
                  packet.method === "mcpServer/startupStatus/updated" &&
                  params.threadId === second &&
                  params.name === "envoy"
                );
              });
              const params = fields(update?.packet.params);
              requireCase(
                params.status !== "failed",
                `Envoy failed to start on ${second}: ${text(params.error)}`
              );
              return params.status === "ready" || undefined;
            },
            20_000
          );
          const turn = runtime.model.turn("after cloud policy refresh", "", {
            dispatch: true,
            shell: true,
          });
          await runtime.play(tui, turn, false);
          assertOffer(turn, [asyncMessage]);
          requireCase(
            runtime.turnThread(turn.prompt) === second,
            "The refreshed turn ran on a different thread"
          );
          requireCase(
            first !== second &&
              runtime.record().pid === pid &&
              runtime.mark(first) === "admitted" &&
              runtime.mark(second) === (control ? "admitted" : "refused"),
            "Wrong thread decision after a background policy refresh"
          );
          requireCase(
            !runtime.wire.backend.some(
              ({ direction, packet }) =>
                direction === "client" && text(packet.method).startsWith("account/login")
            ),
            "The policy was changed by a new sign-in"
          );
          return `first=${first} second=${second} policy=refreshed envoy=ready (permissions line is the terminal header) ${await inbox(rig, prior.ask, true)} ${await inbox(rig, turn.ask, control)}`;
        } finally {
          await policy.close();
        }
      },
      true
    );

  for (const control of [false, true])
    using(
      control ? "control-refused-mark" : "refused-mark-after-managed-file-cleared",
      {
        overlay: true,
        ...(control
          ? {
              control: {
                target: "launcher",
                changes: [
                  {
                    source: relaySource,
                    find: "const allowed = !refused.has(id);",
                    replace: "const allowed = true;",
                  },
                ],
              },
            }
          : {}),
      },
      async (runtime) => {
        const path = join(runtime.managed, "managed_config.toml");
        writeFileSync(path, questionSetting);
        const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
        const target = await runtime.thread("thread/start");
        const loaded = runtime.model.turn("thread loaded with managed question setting", "", {});
        await runtime.play(tui, loaded);
        assertOffer(loaded, [planQuestion, asyncQuestion]);
        await Bun.file(path).delete();
        const turn = runtime.model.turn("after removing managed question setting", "", {
          dispatch: true,
          shell: true,
        });
        await runtime.play(tui, turn);
        assertOffer(turn, [planQuestion, asyncQuestion]);
        requireCase(
          result(turn, "dispatch").includes(control ? "[exit 0]" : refusal),
          "Managed thread lost its sticky admission decision"
        );
        return `thread=${target} ${await inbox(rig, turn.ask, control)}`;
      }
    );

  using("requirements-sqlite-home", { overlay: true }, async (runtime) => {
    writeFileSync(
      join(runtime.managed, "requirements.toml"),
      `sqlite_home = ${JSON.stringify(runtime.home)}\n`
    );
    await runtime.pane("served", [runtime.dispatch, "codex"]);
    const thread = await runtime.thread("thread/start");
    requireCase(
      runtime.mark(thread) === "refused",
      "The host admitted a shared SQLite requirement"
    );
    assertSharedSqliteRequirement(runtime, runtime.record());
    return `thread=${thread} shared sqlite_home refused`;
  });

  for (const gate of ["question-plan", "question-async", "catalog", "message-feature"] as const) {
    const tool =
      gate === "question-plan"
        ? planQuestion
        : gate === "question-async"
          ? asyncQuestion
          : asyncMessage;
    const key = tool === asyncMessage ? messageKey : questionKey;
    using(
      `control-${gate}`,
      {
        control: {
          target: "launcher",
          changes: [
            gate === "catalog"
              ? {
                  source: launcherSource,
                  find: filteredCatalog,
                  replace: "const filtered = catalog;",
                }
              : {
                  source: launcherSource,
                  find: "...codexConfigArgs(catalogFile),",
                  replace: `...codexConfigArgs(catalogFile).map((arg) => arg === ${JSON.stringify(`${key}=false`)} ? ${JSON.stringify(`${key}=true`)} : arg),`,
                },
          ],
        },
      },
      async (runtime) => {
        const tui = await runtime.pane("served", [runtime.dispatch, "codex"]);
        const id = await runtime.thread("thread/start");
        const turn = runtime.model.turn(gate, tool);
        await runtime.play(tui, turn, tool === planQuestion, true);
        requireCase(
          turn.requests[0]?.leaf.includes(tool) && result(turn, "native"),
          `${tool} was absent at the changed gate`
        );
        const admitted = gate === "catalog";
        requireCase(
          runtime.mark(id) === (admitted ? "admitted" : "refused"),
          "The unchanged host made the wrong admission decision for the control"
        );
        if (!admitted)
          requireCase(
            result(turn, "shell").includes(refusal),
            "The forced flag control did not reach the unchanged Dispatch admission gate"
          );
        return `thread=${id} native=${tool} admission=${admitted ? "admitted" : "refused"} ${await inbox(rig, turn.ask, admitted)}`;
      }
    );
  }

  for (const [form, config] of [
    ["question-dotted", { [questionKey]: true }],
    ["question-nested", { tools: { experimental_request_user_input: { enabled: true } } }],
    ["feature-dotted", { [messageKey]: true }],
    ["feature-nested", { features: { send_message_to_user_async: true } }],
    ["catalog", { model_catalog_json: join(rig.work, "catalog-unfiltered.json") }],
    ["sqlite-home", { sqlite_home: join(rig.work, "unexpected-sqlite") }],
  ] as const) {
    for (const control of [false, true]) {
      const name = `${control ? "control-" : ""}protected-${form}`;
      using(
        name,
        control
          ? {
              modify: (row) =>
                row.route === "backend" &&
                row.direction === "client" &&
                row.packet.method === "thread/start" &&
                fields(row.packet.params).serviceName === "proof-config"
                  ? { ...row.packet, params: { ...fields(row.packet.params), config } }
                  : row.packet,
            }
          : {},
        async (runtime) => {
          if (form === "catalog")
            writeFileSync(
              join(rig.work, "catalog-unfiltered.json"),
              runtime.run([runtime.codex, "debug", "models"]).stdout
            );
          await runtime.pane("served", [runtime.dispatch, "codex"]);
          await runtime.thread("thread/start");
          const payload = { cwd: runtime.cwd, serviceName: "proof-config", config };
          const offset = runtime.wire.backend.length;
          const reply = await runtime.rpc("thread/start", payload);
          const thread = text(fields(fields(reply.result).thread).id);
          requireCase(
            thread,
            `Protected-key probe did not load a thread: ${JSON.stringify(reply.error)}`
          );
          const backend = runtime.wire.backend
            .slice(offset)
            .find(
              ({ direction, packet }) => direction === "client" && packet.method === "thread/start"
            );
          requireCase(
            backend,
            "The protected thread request never reached the relay's forwarding point"
          );
          requireCase(
            Object.keys(fields(fields(backend.packet.params).config)).length === 0,
            "A protected key survived sanitizing"
          );
          deepStrictEqual(fields(fields(backend.forwarded.params).config), control ? config : {});
          requireCase(runtime.mark(thread) === "admitted", "The sanitized thread was not admitted");
          const turn = runtime.model.turn(name, "", {});
          const answer = await runtime.rpc("turn/start", {
            threadId: thread,
            input: [{ type: "text", text: turn.prompt, text_elements: [] }],
            collaborationMode: {
              mode: "plan",
              settings: {
                model: liteModel,
                reasoning_effort: "medium",
                developer_instructions: null,
              },
            },
          });
          requireCase(
            answer.error === undefined,
            `The protected-key turn was refused: ${JSON.stringify(answer.error)}`
          );
          await waitFor("the protected-key model turn", async () => turn.requests[0], 30_000);
          const expected =
            control && form.startsWith("question")
              ? [planQuestion, asyncQuestion]
              : control && form !== "sqlite-home"
                ? [asyncMessage]
                : [];
          assertOffer(turn, expected);
          return `thread=${thread} model-requests=${turn.requests.length}`;
        }
      );
    }
  }

  for (const { name, run } of deliveryCases(rig)) add(name.slice("codex-".length), run);
  using("dispatch-ask-outside-codex", {}, async (runtime) => {
    const marker = `Outside Codex ${crypto.randomUUID()}`;
    const host = "omp";
    const session = "live-delivery-driver";
    runtime.run([runtime.dispatch, ...shellAskArgs(rig, marker)], {
      DISPATCH_HOST: host,
      DISPATCH_SESSION_ID: session,
    });
    return `host=${host} session=${session} ${await inbox(rig, marker, true)}`;
  });
  return cases;
}

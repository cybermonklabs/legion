import { appendFileSync } from "node:fs";
import { cp, readFile } from "node:fs/promises";
import { basename, join, resolve } from "node:path";
import {
  type NativeCodex,
  type NativeCodexThread,
  startNativeCodex,
} from "./live-conversation-native-codex";
import { blocks, type Fields, fields, render, text, waitFor } from "./live-conversation-runtime";
import {
  askCommand,
  type Case,
  envValue,
  inbox,
  type Rig,
  removeHook,
  requireCase,
  sessionEnv,
} from "./no-native-ask-common";
import { dispatchCall, finished, nativeCall, options, question, sse } from "./no-native-ask-model";

const model = "standin-model";
const planTool = "request_user_input";
const asyncTool = "request_user_input_async";
const denial = "Dispatch is on in this session, so Codex's request_user_input is off";

type Read = {
  offered: string[];
  envoyTools: string[];
  skills: boolean;
  result: string;
  dispatchResult: string;
};
type Turn = { prompt: string; marker: string; nativeId: string; shellId: string; reads: Read[] };
type Variant = {
  name: string;
  server: "shared" | "stdio";
  dispatch: boolean;
  control?: boolean;
  async?: boolean;
  resume?: boolean;
  trustTransition?: boolean;
};

function catalog(asyncToolOffered: boolean): Fields {
  return {
    models: [
      {
        slug: model,
        display_name: "Local proof model",
        base_instructions: "You are a local proof model.",
        supported_in_api: true,
        visibility: "list",
        priority: 1,
        default_reasoning_level: "medium",
        supported_reasoning_levels: [{ effort: "medium", description: "Medium" }],
        shell_type: "unified_exec",
        support_verbosity: false,
        truncation_policy: { mode: "tokens", limit: 10000 },
        context_window: 64000,
        tool_mode: asyncToolOffered ? "code_mode_only" : "direct",
        experimental_supported_tools: asyncToolOffered ? [asyncTool] : [],
      },
    ],
  };
}

function fixture(rig: Rig, turns: Map<string, Turn>, tool: string, log: string) {
  let sequence = 0;
  return async (request: Request): Promise<Response> => {
    if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
      return new Response("No fixture for this route", { status: 404 });
    }
    const body = fields(await request.json());
    const input = blocks(body.input);
    const tools = blocks(body.tools);
    const envoyTools = tools.flatMap((entry) => {
      const name = text(entry.name);
      if (name === "mcp__envoy") return blocks(entry.tools).map((tool) => text(tool.name));
      return name.startsWith("mcp__envoy__") ? [name.slice("mcp__envoy__".length)] : [];
    });
    const modelContext = render([body.instructions, ...input]);
    const skills = /\/skills\/(?:using-dispatch|dispatch-first)\/SKILL\.md/u.test(modelContext);
    const title = fields(fields(body.text).format).type === "json_schema";
    const lastUser = render(input.findLast((item) => item.role === "user")?.content);
    const turn = title
      ? undefined
      : [...turns.values()].find((entry) => lastUser.includes(entry.prompt));
    const serial = ++sequence;
    const functionCall = (callId: string, name: string, args: Fields, namespace?: string) => ({
      type: "function_call",
      id: `fc_${serial}`,
      call_id: callId,
      name,
      arguments: JSON.stringify(args),
      namespace,
    });
    const assistant = (value: string) => ({
      type: "message",
      id: `msg_${serial}`,
      role: "assistant",
      status: "completed",
      phase: "final_answer",
      content: [{ type: "output_text", annotations: [], text: value }],
    });
    let output = assistant(
      title ? JSON.stringify({ title: "Native ask rehearsal" }) : finished
    ) as Fields;
    if (turn) {
      const result = (id: string) =>
        render(
          input.find(
            (item) =>
              item.call_id === id &&
              (item.type === "function_call_output" || item.type === "custom_tool_call_output")
          )?.output
        );
      const read = {
        offered: tools.map((entry) => text(entry.name)),
        envoyTools,
        skills,
        result: result(turn.nativeId),
        dispatchResult: result(turn.shellId),
      };
      turn.reads.push(read);
      appendFileSync(log, `${JSON.stringify({ turn: turn.prompt, ...read })}\n`);
      if (!read.result) {
        output =
          tool === asyncTool
            ? functionCall(
                turn.nativeId,
                tool,
                { questions: [{ title: question, options: options.map(({ label }) => label) }] },
                "functions"
              )
            : functionCall(turn.nativeId, tool, {
                questions: [{ id: "color", question, header: "Rehearsal", options }],
              });
      } else if (!read.dispatchResult) {
        const command = askCommand(rig, turn.marker);
        output =
          tool === asyncTool
            ? {
                type: "custom_tool_call",
                id: `exec_${serial}`,
                call_id: turn.shellId,
                name: "exec",
                input: `const result = await tools.exec_command(${JSON.stringify({ cmd: command, login: false })}); text(result);`,
              }
            : functionCall(turn.shellId, "exec_command", { cmd: command, login: false });
      }
    }
    const id = `resp_${serial}`;
    return sse([
      { type: "response.created", response: { id } },
      { type: "response.output_item.done", item: output },
      {
        type: "response.completed",
        response: {
          id,
          usage: {
            input_tokens: 1,
            input_tokens_details: { cached_tokens: 0 },
            output_tokens: 1,
            output_tokens_details: { reasoning_tokens: 0 },
            total_tokens: 2,
          },
        },
      },
    ]);
  };
}

export async function codexCases(rig: Rig): Promise<Case[]> {
  const cli = envValue("LEGION_TEST_CODEX");
  const market = join(rig.work, "codex-market");
  const controlMarket = join(rig.work, "codex-no-hook");
  await cp(market, controlMarket, { recursive: true });
  await removeHook(
    join(controlMarket, "plugins/codex-envoy/hooks/hooks.json"),
    `${planTool}|${asyncTool}`
  );

  async function exercise(
    variant: Variant,
    host: NativeCodex,
    target: NativeCodexThread,
    turns: Map<string, Turn>,
    phase: string,
    denied: boolean
  ) {
    const prompt = `Native ask rehearsal ${variant.name} ${phase} ${crypto.randomUUID()}`;
    const marker = `Dispatch question for ${prompt}`;
    const turn: Turn = {
      prompt,
      marker,
      nativeId: `${nativeCall}_${turns.size}`,
      shellId: `${dispatchCall}_${turns.size}`,
      reads: [],
    };
    turns.set(prompt, turn);
    const turnId = await host.startTurn(target, prompt, {
      collaborationMode: {
        mode: variant.async ? "default" : "plan",
        settings: { model, reasoning_effort: "medium", developer_instructions: null },
      },
    });
    requireCase(turnId, "Codex did not return a turn ID");
    let syncQuestion = false;
    let observedUntrusted = false;
    const records = await waitFor(
      `${variant.name} ${phase} turn completion`,
      async () => {
        const first = turn.reads[0];
        if (phase === "untrusted" && first && !observedUntrusted) {
          observedUntrusted = true;
          const dispatchMcp = first.envoyTools.includes("dispatch");
          const envoyMcp = first.envoyTools.some((name) => name.startsWith("envoy_"));
          const present = (seen: boolean) => (seen ? "present" : "absent");
          let hooksRan = false;
          const records = new Bun.Glob(
            `plugins/data/${basename(host.pluginData)}/codex-sessions/**/*.json`
          );
          for await (const file of records.scan({
            cwd: resolve(host.pluginData, "../../.."),
            absolute: true,
          })) {
            const record = fields(JSON.parse(await readFile(file, "utf8")));
            if (record.session_id === target.id) hooksRan = true;
          }
          console.log(
            `codex-untrusted job=${process.env.PROOF_JOB_NAME ?? "local"} plugin-tools=${present(dispatchMcp && envoyMcp)} dispatch-mcp=${present(dispatchMcp)} envoy-mcp=${present(envoyMcp)} skills=${present(first.skills)} hooks-ran=${hooksRan ? "yes" : "no"}`
          );
          await Bun.write(
            join(rig.work, "codex-hook-trust/untrusted-observation.json"),
            JSON.stringify({
              thread: target.id,
              dispatchMcp,
              envoyMcp,
              skills: first.skills,
              hooksRan,
            })
          );
          requireCase(!hooksRan, "Untrusted Codex wrote a plugin SessionStart record");
        }
        const packets = (await host.packets.read()).filter((row) => {
          const params = fields(row.params);
          return (
            params.threadId === target.id &&
            (params.turnId === turnId || fields(params.turn).id === turnId)
          );
        });
        for (const packet of packets) {
          if (packet.method !== "item/tool/requestUserInput" || syncQuestion) continue;
          const params = fields(packet.params);
          requireCase(
            params.itemId === turn.nativeId &&
              blocks(params.questions).some((entry) => entry.question === question),
            "Codex sent an unrelated native question"
          );
          requireCase(
            typeof packet.id === "string" || typeof packet.id === "number",
            "Codex question has no request ID"
          );
          syncQuestion = true;
          await host.answer(packet.id, { answers: { color: { answers: ["Blue"] } } });
        }
        return packets.some((entry) => entry.method === "turn/completed") ? packets : undefined;
      },
      90_000
    );
    await host.completed(target, turnId);
    const presented = records.some((row) => {
      const item = fields(fields(row.params).item);
      return (
        (row.method === "item/started" || row.method === "item/completed") &&
        item.type === "agentMessage" &&
        item.id === turn.nativeId &&
        text(item.text).includes(question)
      );
    });
    const tool = variant.async ? asyncTool : planTool;
    const reads = turn.reads;
    requireCase(
      reads[0]?.offered.includes(tool),
      `Codex did not offer ${tool}: ${JSON.stringify(reads[0]?.offered)}`
    );
    requireCase(
      reads[1]?.result,
      `The first model request after ${tool} had no result for that call`
    );
    requireCase(
      reads.some(({ dispatchResult }) => dispatchResult),
      "The scripted Dispatch shell call produced no model result"
    );
    requireCase(
      records.some(
        (row) =>
          row.method === "item/completed" && text(fields(fields(row.params).item).text) === finished
      ),
      "Codex did not finish its scripted answer"
    );
    if (denied) {
      requireCase(
        !syncQuestion && !presented,
        "Codex exposed the denied question at its native surface"
      );
      requireCase(
        reads[1].result.includes(denial),
        `Codex did not return the hook denial to its model: ${reads[1].result}`
      );
    } else {
      requireCase(
        variant.async ? presented && !syncQuestion : syncQuestion,
        "Codex did not show the native question"
      );
      requireCase(
        !reads[1].result.includes(denial),
        "Codex returned a denial after presenting the question"
      );
    }
    const receipt = await inbox(rig, marker, variant.dispatch);
    return `${phase}=${denied ? "denied" : variant.async ? "agent-message" : "requestUserInput"} ${receipt}`;
  }

  async function run(variant: Variant) {
    const path = join(rig.work, `codex-${variant.name}`);
    const env = await sessionEnv(rig, path, variant.dispatch);
    const turns = new Map<string, Turn>();
    const host = await startNativeCodex({
      rig: {
        url: rig.stack.url,
        person: rig.stack.person,
        listener: rig.stack.listener,
        manifest: join(rig.work, "stack/services.json"),
      },
      scratch: "/tmp",
      evidence: path,
      cli,
      version: "0.171.0",
      server: variant.server,
      marketplace: variant.control ? controlMarket : market,
      trustHooks: !variant.trustTransition,
      envoyConfig: env.ENVOY_CONFIG_FILE,
      env,
      catalog: catalog(Boolean(variant.async)),
      fixture: fixture(rig, turns, variant.async ? asyncTool : planTool, join(path, "model.jsonl")),
      signal: AbortSignal.timeout(300_000),
    });
    try {
      const target = await host.startThread();
      const denied = variant.dispatch && !variant.control && !variant.trustTransition;
      const first = await exercise(
        variant,
        host,
        target,
        turns,
        variant.trustTransition ? "untrusted" : "start",
        denied
      );
      if (variant.trustTransition) {
        await Bun.write(join(path, "trusted-hooks.json"), JSON.stringify(await host.trustHooks()));
        return `${first} ${await exercise(variant, host, target, turns, "trusted", true)}`;
      }
      if (variant.resume) {
        const resumed = await host.resumeThread(target);
        return `${first} ${await exercise(variant, host, resumed, turns, "resume", denied)} thread=${target.id}`;
      }
      return `${variant.control ? "control=failed-on-native-question " : ""}${first}`;
    } finally {
      await host.close();
    }
  }

  const variants: Variant[] = [
    { name: "hook-trust", server: "shared", dispatch: true, trustTransition: true },
    { name: "plan-control", server: "shared", dispatch: true, control: true },
    { name: "async-control", server: "shared", dispatch: true, control: true, async: true },
    { name: "shared-off", server: "shared", dispatch: false, resume: true },
    { name: "standalone-off", server: "stdio", dispatch: false },
    { name: "async-off", server: "shared", dispatch: false, async: true },
    { name: "shared", server: "shared", dispatch: true, resume: true },
    { name: "standalone", server: "stdio", dispatch: true },
    { name: "async", server: "shared", dispatch: true, async: true },
  ];
  return variants.map((variant) => ({ name: `codex-${variant.name}`, run: () => run(variant) }));
}

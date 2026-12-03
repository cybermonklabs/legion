import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { PICTURE_PLACEHOLDER } from "../../../packages/contracts/src/dispatch-text-rules";
import type { ConversationPage, StoredSend } from "./live-conversation-browser";
import {
  type Check,
  checkPhase,
  DISPATCH_ANSWER,
  DISPATCH_ANSWERS_SOURCE,
  type Report,
} from "./live-conversation-check";
import {
  blocks,
  claudeInput,
  type Fields,
  fields,
  Journal,
  legacySession,
  type Rig,
  type Runtime,
  render,
  rpc as sendRpc,
  type TranscriptRow,
  text,
  transcript,
  waitFor,
  idle as waitIdle,
} from "./live-conversation-runtime";

const user = "agent-message-user";
const assistant = "agent-message-assistant";
const png =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a6YsAAAAASUVORK5CYII=";
const piSource = (row: TranscriptRow) => `e:omp:${text(row.id)}`;
const claudeSource = (row: TranscriptRow) => `e:${text(row.uuid)}`;
const includes = (row: TranscriptRow, marker: string) =>
  render(row.message ?? row.content).includes(marker);
const roleOf = (row: TranscriptRow) => fields(row.message).role;
const custom = (type: string) => (row: TranscriptRow) => row.customType === type;
const typeIs = (type: string) => (row: TranscriptRow) => row.type === type;
const roleIs = (role: string) => (row: TranscriptRow) => roleOf(row) === role;
const attachment = (type: string) => (row: TranscriptRow) =>
  row.type === "attachment" && fields(row.attachment).type === type;

type Selector = (row: TranscriptRow) => boolean;
function event(
  kind: string,
  operation: string,
  source: string,
  test: Selector,
  id: Check["id"] = piSource
): Check {
  return {
    baseline: "missing",
    id,
    kind,
    operation,
    select: (rows) => rows.find(test),
    source,
    testId: user,
  };
}

function words(
  kind: string,
  operation: string,
  role: "assistant" | "user",
  marker: string,
  select: Selector = textFrom(role, marker)
): Check {
  return {
    baseline: "shown",
    kind,
    marker,
    operation,
    role,
    select: (rows) => rows.find(select),
    testId: role === "assistant" ? assistant : user,
  };
}

function bashCall(row: TranscriptRow, runtime: "pi" | "cc", command: string): string {
  if (roleOf(row) !== "assistant" || row.type !== (runtime === "pi" ? "message" : "assistant"))
    return "";
  const part = blocks(fields(row.message).content).find(
    (part) =>
      part.type === (runtime === "pi" ? "toolCall" : "tool_use") &&
      part.name === (runtime === "pi" ? "bash" : "Bash") &&
      fields(runtime === "pi" ? part.arguments : part.input).command === command
  );
  return text(part?.id);
}

function bashResult(row: TranscriptRow, runtime: "pi" | "cc", id: string): boolean {
  const message = fields(row.message);
  return runtime === "pi"
    ? message.role === "toolResult" && message.toolCallId === id
    : row.type === "user" &&
        blocks(message.content).some(
          (part) => part.type === "tool_result" && part.tool_use_id === id
        );
}

function tools(operation: string, runtime: "pi" | "cc", command: string): Check[] {
  const name = runtime === "pi" ? "bash" : "Bash";
  const selectCall = (rows: TranscriptRow[]) => rows.find((row) => bashCall(row, runtime, command));
  return (["call", "result"] as const).map((kind) => ({
    baseline: "shown",
    kind: `tool ${kind}`,
    operation,
    select: (rows) => {
      const call = selectCall(rows);
      if (!call || kind === "call") return call;
      const id = bashCall(call, runtime, command);
      return rows.find((row) => row.line > call.line && bashResult(row, runtime, id));
    },
    testId: assistant,
    tool: (row, rows) => {
      const call = kind === "call" ? row : selectCall(rows);
      if (!call) return undefined;
      const id = bashCall(call, runtime, command);
      if (!id) return undefined;
      if (kind === "call") return { command, id, kind, name };
      const message = fields(row.message);
      const content =
        runtime === "pi"
          ? message.content
          : blocks(message.content).find(
              (part) => part.type === "tool_result" && part.tool_use_id === id
            )?.content;
      const output =
        typeof content === "string"
          ? content
          : blocks(content)
              .map((part) => text(part.text))
              .join("\n");
      return { command, id, kind, name, output };
    },
  }));
}

function only(runtime: "pi" | "cc", rows: TranscriptRow[], id: string): TranscriptRow[] {
  return runtime === "pi"
    ? rows
    : rows.filter(
        (row) => row.sessionId === id && row.isSidechain !== true && row.agentId === undefined
      );
}

function textFrom(role: "assistant" | "user", marker: string): Selector {
  return (row) =>
    (row.type === "message" || row.type === role) &&
    roleOf(row) === role &&
    blocks(fields(row.message).content).some(
      (part) => part.type === "text" && text(part.text).includes(marker)
    );
}

function answerTo(rows: TranscriptRow[], input: string, marker: string): TranscriptRow | undefined {
  const start = rows.findIndex(textFrom("user", input));
  if (start === -1) return undefined;
  const answer = textFrom("assistant", marker);
  const nextInput = textFrom("user", "");
  for (let index = start + 1; index < rows.length; index++) {
    const row = rows[index];
    if (!row) break;
    if (answer(row)) return row;
    if (row.isMeta !== true && nextInput(row)) break;
  }
  return undefined;
}

function picture(operation: string, input: string): Check {
  return {
    ...words(
      "user picture",
      operation,
      "user",
      input,
      (row) =>
        textFrom("user", input)(row) &&
        blocks(fields(row.message).content).some((part) => part.type === "image")
    ),
    exactPart: PICTURE_PLACEHOLDER,
  };
}

async function post(
  base: string,
  route: string,
  body: Fields,
  signal: AbortSignal,
  headers: Record<string, string> = {}
) {
  const answer = await fetch(new URL(route, base), {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json", ...headers },
    method: "POST",
    redirect: "error",
    signal: AbortSignal.any([signal, AbortSignal.timeout(15000)]),
  });
  if (!answer.ok) throw new Error(`${route}: HTTP ${answer.status}`);
  return fields(await answer.json());
}

async function addAnswer(rig: Rig, signal: AbortSignal): Promise<void> {
  const config = fields(await Bun.file(join(rig.pi.home, "home/.config/legion/envoy.json")).json());
  const token = text(fields(config.dispatch).token);
  if (!token || fields(config.dispatch).serverUrl !== rig.url)
    throw new Error("No local Dispatch agent identity");
  const response = await post(
    rig.url,
    `/api/v1/issues/${rig.issue}/asks`,
    {
      actor: { id: rig.pi.id, kind: "session" },
      asked_of: rig.person,
      options: [{ label: "Use blue" }, { label: "Use green" }],
      question: "Which fixture color?",
    },
    signal,
    { Authorization: `Bearer ${token}` }
  );
  const id = text(response.id);
  if (!id) throw new Error("The local Dispatch ask has no ID");
  const headers = { "X-Dispatch-User": rig.person };
  await post(
    rig.url,
    `/api/v1/asks/${encodeURIComponent(id)}/answer`,
    {
      expected_edited_at: null,
      selected: ["Use blue"],
      text: DISPATCH_ANSWER,
    },
    signal,
    headers
  );
}

export async function scenarios(
  view: ConversationPage,
  rig: Rig,
  baseline: boolean
): Promise<Report[]> {
  const reports: Report[] = [];
  const { signal } = view;
  const rpc = (runtime: Runtime, command: Fields, completion?: string) =>
    sendRpc(runtime, command, completion, signal);
  const idle = (runtime: Runtime) => waitIdle(runtime, signal);
  let runtime = rig.pi;
  let journal = new Journal(runtime.transcript);
  let runtimeName: "pi" | "cc" = "pi";
  let phase = "";
  const sends = new Map<string, StoredSend>();
  let caseFloor = 0;
  const failures = new Map<string, string>();
  const attempt = async (operation: string, action: () => Promise<unknown>) => {
    signal.throwIfAborted();
    try {
      await action();
    } catch (error) {
      signal.throwIfAborted();
      const status = error instanceof Error ? error.message.split("\n", 1)[0] : "failed";
      failures.set(operation, status ?? "failed");
      console.error(`${phase} / ${operation}: ${status}`);
    }
  };
  const check = async (cases: Check[], mode: "frame" | "replay" = "frame") => {
    const result = await checkPhase({
      baseline,
      journal,
      mode,
      phase,
      scope: (rows) => only(runtimeName, rows, runtime.id).filter((row) => row.line > caseFloor),
      view,
      cases,
    });
    for (const row of result) {
      const failed = failures.get(row.operation);
      if (failed) {
        row.failures.push(`native operation: ${failed}`);
        delete row.verdict;
      }
    }
    reports.push(...result);
    failures.clear();
  };
  const arm = async (name: string) => {
    phase = name;
    signal.throwIfAborted();
    view.clearCapture();
    caseFloor = (await journal.read()).length;
  };
  const piPrompt = async (message: string, images?: Fields[]) => {
    await idle(rig.pi);
    return rpc(rig.pi, { images, message, type: "prompt" }, "prompt_result");
  };
  const ccPrompt = async (message: string) => {
    await idle(rig.cc);
    await rpc(rig.cc, { message, type: "prompt" }, "prompt_result");
  };
  const seen = (label: string, predicate: Selector, ms = 60000) =>
    waitFor(
      label,
      async () =>
        only(runtimeName, await journal.read(), runtime.id).find(
          (row) => row.line > caseFloor && predicate(row)
        ),
      ms,
      signal
    );
  const send = async (marker: string) => {
    const stored = await view.send(`Reply ${marker}-ACK. Do not call tools.`);
    sends.set(marker, stored);
    await seen("the answer to Dispatch Send", textFrom("assistant", `${marker}-ACK`));
    await idle(runtime);
  };
  const dispatchSend = (operation: string, marker: string): Check => {
    const stored = sends.get(marker);
    return {
      ...words(
        "Dispatch Send",
        operation,
        "user",
        marker,
        (row) => stored !== undefined && textFrom("user", stored.body)(row)
      ),
      dispatch: stored,
    };
  };
  const envoy = (marker: string) =>
    post(
      rig.listener,
      "/v1/messages/send",
      {
        message: `Reply ${marker}-ACK. Do not call tools.`,
        source: "agent",
        source_session: "conversation-driver",
        target_session: runtime.id,
      },
      signal
    );
  const deliver = async (marker: string) => {
    await envoy(marker);
    await seen(
      "the native Envoy delivery",
      (row) => roleOf(row) !== "assistant" && includes(row, marker)
    );
    await idle(runtime);
  };

  await view.open(rig.pi.id);
  await arm("Oh My Pi native inputs");
  await attempt("Dispatch ask and answer", () => addAnswer(rig, signal));
  await attempt("Pi shell RPC", async () => {
    await rpc(rig.pi, {
      command: "printf CONVERSATION-SHELL-EXCLUDED",
      excludeFromContext: true,
      type: "bash",
    });
    await rpc(rig.pi, {
      command: "printf CONVERSATION-SHELL-INCLUDED",
      excludeFromContext: false,
      type: "bash",
    });
  });
  await attempt("Pi /conversation-python", () => piPrompt("/conversation-python"));
  const piFileInput =
    "Read @./conversation-mention.txt as context, but do not repeat it. Reply CONVERSATION-PI-REPLY only.";
  await attempt("Pi /conversation-context and @file input", async () => {
    await piPrompt("/conversation-context CONVERSATION-CTX");
    await piPrompt(piFileInput);
  });
  const hookLog = new Journal(join(rig.pi.home, "cwd/conversation-dispatch-seen"));
  const piImage = "CONVERSATION-PI-IMAGE: reply with OK only.";
  await attempt("Pi image input", () =>
    piPrompt(piImage, [{ data: png, mimeType: "image/png", type: "image" }])
  );
  await attempt("Pi /conversation-developer", async () => {
    await piPrompt("/conversation-developer");
    await idle(rig.pi);
  });
  await attempt("Pi /conversation-roster", async () => {
    const state = await rpc(rig.pi, { type: "get_state" });
    const model = fields(state.model);
    // The host sends roster notices after a prefix-binding model has used its current roster.
    await rpc(rig.pi, {
      modelId: "claude-fable-5-1",
      provider: "anthropic",
      type: "set_model",
    });
    try {
      await piPrompt("Reply CONVERSATION-PI-ROSTER-BEFORE only. Do not call tools.");
      await piPrompt("/conversation-roster");
      await piPrompt("Reply CONVERSATION-PI-ROSTER-ACK only. Do not call tools.");
    } finally {
      await rpc(rig.pi, {
        modelId: model.id,
        provider: model.provider,
        type: "set_model",
      });
    }
  });
  await attempt("Pi native thinking level", async () => {
    await rpc(rig.pi, { level: "medium", type: "set_thinking_level" });
    try {
      await piPrompt("Work out 17 times 19, then reply CONVERSATION-PI-REASONING and the number.");
    } finally {
      await rpc(rig.pi, { level: "off", type: "set_thinking_level" });
    }
  });
  const piBg = "Pi native async Bash";
  const piBgCommand = "sleep 2; printf CONVERSATION-PI-BACKGROUND";
  await attempt(piBg, async () => {
    await piPrompt(
      `Call the bash tool with async true and command \`${piBgCommand}\`. When the call returns its job ID, reply CONVERSATION-PI-BACKGROUND-STARTED and stop your turn without waiting. After the runtime delivers its result, reply CONVERSATION-PI-BACKGROUND-ACK. Do not poll.`
    );
    await idle(rig.pi);
  });
  await attempt("Dispatch Send to Pi", () => send("CONVERSATION-PI-DISPATCH"));
  await attempt("Envoy direct send to Pi", () => deliver("CONVERSATION-PI-ENVOY"));
  await check([
    words(
      "user input",
      "Pi /conversation-context and @file input",
      "user",
      "@./conversation-mention.txt",
      textFrom("user", piFileInput)
    ),
    picture("Pi image input", piImage),
    {
      ...words(
        "assistant response",
        "Pi /conversation-context and @file input",
        "assistant",
        "CONVERSATION-PI-REPLY"
      ),
      select: (rows) => answerTo(rows, piFileInput, "CONVERSATION-PI-REPLY"),
    },
    {
      ...words(
        "assistant reasoning",
        "Pi native thinking level",
        "assistant",
        "CONVERSATION-PI-REASONING",
        (row) =>
          textFrom("assistant", "CONVERSATION-PI-REASONING")(row) &&
          blocks(fields(row.message).content).some((part) => part.type === "thinking")
      ),
      reasoning: true,
    },
    ...tools(piBg, "pi", piBgCommand),
    words(
      "visible Envoy card",
      "Envoy direct send to Pi",
      "user",
      "CONVERSATION-PI-ENVOY",
      (row) =>
        custom("envoy-message")(row) &&
        row.display === true &&
        includes(row, "CONVERSATION-PI-ENVOY")
    ),
    dispatchSend("Dispatch Send to Pi", "CONVERSATION-PI-DISPATCH"),
    event(
      "hidden Envoy card",
      "Pi /conversation-context and @file input",
      "Envoy notice",
      (row) =>
        custom("envoy-message")(row) &&
        row.display === false &&
        includes(row, "CONVERSATION-CTX-ENVOY-HIDDEN")
    ),
    event("background result", piBg, "Oh My Pi background result", custom("async-result")),
    words(
      "reply to background result",
      piBg,
      "assistant",
      "CONVERSATION-PI-BACKGROUND-ACK",
      textFrom("assistant", "CONVERSATION-PI-BACKGROUND-ACK")
    ),
    event(
      "runtime tool roster notice",
      "Pi /conversation-roster",
      "Oh My Pi tool roster notice",
      custom("tool-roster-notice")
    ),
    event(
      "plug-in context (visible)",
      "Pi /conversation-context and @file input",
      "Oh My Pi plug-in or hook context",
      (row) => custom("conversation-fixture")(row) && row.display === true
    ),
    event(
      "plug-in context (hidden)",
      "Pi /conversation-context and @file input",
      "Oh My Pi plug-in or hook context",
      (row) => custom("conversation-fixture")(row) && row.display === false
    ),
    event(
      "workspace recreation notice",
      "Pi /conversation-context and @file input",
      "Legion workspace notice",
      custom("legion-workspace-recreated")
    ),
    event(
      "Dispatch ask reminder",
      "Pi /conversation-context and @file input",
      "Envoy Dispatch ask reminder",
      custom("dispatch-ask-reminder")
    ),
    event(
      "developer context",
      "Pi /conversation-developer",
      "Oh My Pi developer context",
      (row) => roleOf(row) === "developer" && includes(row, "CONVERSATION-DEVELOPER-PRIVATE")
    ),
    event(
      "shell execution",
      "Pi shell RPC",
      "Oh My Pi shell execution",
      (row) => roleOf(row) === "bashExecution" && fields(row.message).excludeFromContext !== true
    ),
    event(
      "Python execution",
      "Pi /conversation-python",
      "Oh My Pi Python execution",
      roleIs("pythonExecution")
    ),
    event(
      "file mention",
      "Pi /conversation-context and @file input",
      "Oh My Pi file mention",
      roleIs("fileMention")
    ),
    event(
      "context notes",
      "Pi /conversation-context and @file input",
      "Oh My Pi context notes",
      custom("experimental_context_notes")
    ),
    event("Dispatch answers context", "Dispatch ask and answer", DISPATCH_ANSWERS_SOURCE, (row) => {
      const parts = fields(row.data).blocks;
      return (
        custom("envoy-answers-sent")(row) &&
        Array.isArray(parts) &&
        parts.some((part) => text(part).includes(DISPATCH_ANSWER))
      );
    }),
    {
      baseline: "missing",
      kind: "Dispatch skill context",
      operation: "Pi /conversation-context and @file input",
      source: "Envoy Dispatch instructions",
      testId: user,
      hookId: "e:omp:dispatch-first",
      hook: async (rows) => {
        const input = rows.find(textFrom("user", piFileInput));
        const turn = text(input?.id);
        const timestamp = fields(input?.message).timestamp;
        if (!turn || typeof timestamp !== "number" || timestamp <= 0) return undefined;
        const observed = (await hookLog.read()).find(
          (row) => row.session === rig.pi.id && row.turn === timestamp
        );
        return typeof observed?.request === "number"
          ? { kind: "context hook", request: observed.request, session: rig.pi.id, turn }
          : undefined;
      },
    },
    event(
      "date and directory reminder",
      "Pi /conversation-context and @file input",
      "Oh My Pi date and directory reminder",
      custom("date-cwd-reminder")
    ),
  ]);

  await arm("Oh My Pi compaction");
  await attempt("Pi compact RPC", async () => {
    await idle(rig.pi);
    await rpc(rig.pi, { type: "compact" });
    await piPrompt("Reply CONVERSATION-PI-COMPACT-ACK only.");
  });
  await check([
    event(
      "compaction summary",
      "Pi compact RPC",
      "Oh My Pi compaction summary",
      typeIs("compaction")
    ),
    words(
      "reply after compaction",
      "Pi compact RPC",
      "assistant",
      "CONVERSATION-PI-COMPACT-ACK",
      textFrom("assistant", "CONVERSATION-PI-COMPACT-ACK")
    ),
  ]);

  await arm("Oh My Pi branch move");
  const abandoned = view.page.getByTestId("agent-thread").getByText("CONVERSATION-PI-OLD-BRANCH");
  await attempt("Pi navigate_tree summarize", async () => {
    const state = await rpc(rig.pi, { type: "get_tree" });
    const target = text(state.leafId);
    if (!target) throw new Error("Pi did not name its current branch leaf");
    await piPrompt("Reply CONVERSATION-PI-OLD-BRANCH only.");
    await abandoned.first().waitFor({ timeout: 15000 });
    await rpc(rig.pi, { entryId: target, summarize: true, type: "navigate_tree" });
    await piPrompt("Reply CONVERSATION-PI-BRANCH-ACK only.");
    if (!baseline) {
      await waitFor(
        "the attached view to remove the abandoned branch",
        async () => ((await abandoned.count()) === 0 ? true : undefined),
        15000,
        signal
      );
    }
  });
  await check([
    event(
      "branch summary",
      "Pi navigate_tree summarize",
      "Oh My Pi branch summary",
      typeIs("branch_summary")
    ),
    words(
      "reply after branch move",
      "Pi navigate_tree summarize",
      "assistant",
      "CONVERSATION-PI-BRANCH-ACK",
      textFrom("assistant", "CONVERSATION-PI-BRANCH-ACK")
    ),
  ]);
  if (!baseline && (await abandoned.count()) > 0) {
    reports.push({
      baseline: "missing",
      failures: ["reload replay retained an abandoned branch"],
      kind: "branch replacement",
      operation: "Pi navigate_tree summarize",
      phase,
    });
  }

  await arm("Oh My Pi continuation");
  const continuation = process.env.ANTHROPIC_BASE_URL
    ? "interrupt Pi provider stream after real text"
    : "Pi abort and /retry (no gateway URL for the transport cut)";
  await attempt(continuation, async () => {
    if (process.env.ANTHROPIC_BASE_URL) {
      await piPrompt(
        "CONVERSATION-PI-TRANSPORT-INTERRUPT. Count from 1 to 100 in words, one number per line. Do not use tools."
      );
      await idle(rig.pi);
      const log = await transcript(join(rig.pi.home, "../../logs/model-requests.jsonl"));
      if (!log.some((row) => row.fixture === "interrupted after text delta")) {
        throw new Error("the proxy did not see a real text delta to interrupt");
      }
      return;
    }
    const prompt = rpc(
      rig.pi,
      {
        message:
          "Call bash with command `sleep 12; printf CONVERSATION-PI-INTERRUPTED`, then reply OK.",
        type: "prompt",
      },
      "prompt_result"
    );
    try {
      await seen(
        "the interrupted turn's own tool call",
        (row) => bashCall(row, "pi", "sleep 12; printf CONVERSATION-PI-INTERRUPTED") !== "",
        20000
      );
      await rpc(rig.pi, { type: "abort" });
    } finally {
      await prompt;
    }
    await piPrompt("/retry");
    await idle(rig.pi);
  });
  await check([
    event(
      "continuation reminder",
      continuation,
      "Oh My Pi continued-turn reminder",
      custom("continue-reminder")
    ),
  ]);

  runtime = await legacySession(rig.pi);
  journal = new Journal(runtime.transcript);
  phase = "Oh My Pi legacy resume";
  caseFloor = 0;
  view.clearCapture();
  await attempt("Pi switch_session with the legacy view open", async () => {
    await view.open(runtime.id, false);
    const responder = view.replies.length;
    await rpc(rig.pi, { sessionPath: runtime.transcript, type: "switch_session" });
    const state = await rpc(rig.pi, { type: "get_state" });
    if (state.sessionId !== runtime.id) throw new Error("Pi resumed a different session");
    await view.waitResponder(responder);
    await piPrompt("Reply CONVERSATION-PI-LEGACY-ACK only.");
  });
  await check(
    [
      event(
        "legacy hookMessage",
        "Pi switch_session with the legacy view open",
        "Oh My Pi plug-in or hook context",
        (row) => row.id === "5eed0001"
      ),
    ],
    "replay"
  );

  runtime = rig.cc;
  journal = new Journal(runtime.transcript);
  runtimeName = "cc";
  phase = "Claude Code opening attachments";
  caseFloor = 0;
  view.clearCapture();
  await idle(rig.cc);
  await view.open(runtime.id);
  await check(
    [
      event(
        "model-facing attachment (tool list)",
        "Claude Code startup prompt",
        "Claude Code tool list change",
        attachment("deferred_tools_delta"),
        claudeSource
      ),
      event(
        "model-facing attachment (skill list)",
        "Claude Code startup prompt",
        "Claude Code skill list change",
        attachment("skill_listing"),
        claudeSource
      ),
      event(
        "model-facing attachment (model identity)",
        "Claude Code startup prompt",
        "Claude Code model identity",
        attachment("model"),
        claudeSource
      ),
      event(
        "model-facing attachment (date)",
        "Claude Code startup prompt",
        "Claude Code date context",
        attachment("date"),
        claudeSource
      ),
      event(
        "model-facing attachment (session context)",
        "Claude Code startup prompt",
        "Claude Code session context",
        attachment("session_context"),
        claudeSource
      ),
      event(
        "model-facing attachment (agent list)",
        "Claude Code startup prompt",
        "Claude Code agent list change",
        attachment("agent_listing_delta"),
        claudeSource
      ),
      event(
        "model-facing attachment (environment)",
        "Claude Code startup prompt",
        "Claude Code environment context",
        attachment("environment"),
        claudeSource
      ),
      event(
        "model-facing attachment (MCP instructions)",
        "Claude Code startup prompt",
        "Claude Code MCP instructions change",
        attachment("mcp_instructions_delta"),
        claudeSource
      ),
      event(
        "model-facing attachment (remote session change)",
        "Claude Code startup prompt",
        "Claude Code remote session change",
        attachment("remote_session_change"),
        claudeSource
      ),
    ],
    "replay"
  );

  await arm("Claude Code native inputs");
  const ccBg = "Claude Code native background Bash";
  const ccFg = "Claude Code native foreground Bash";
  const ccFgCommand = "printf CONVERSATION-CLAUDE-TOOL-RESULT";
  const ccFgInput = `Use Bash once with \`${ccFgCommand}\` (do not background it), then reply CONVERSATION-CLAUDE-REPLY. Do not run another tool.`;
  const ccReasoningInput =
    "Work out 17 times 19, then reply CONVERSATION-CLAUDE-REASONING and the number.";
  const ccBgCommand = "sleep 2; printf CONVERSATION-CLAUDE-BACKGROUND";
  await attempt("Claude Code native effort", async () => {
    await ccPrompt("/effort high");
    await ccPrompt(ccReasoningInput);
  });
  await attempt(ccFg, () => ccPrompt(ccFgInput));
  await attempt(ccBg, async () => {
    await ccPrompt(
      `Use Bash once with run_in_background true, command \`${ccBgCommand}\`, and description CONVERSATION-CLAUDE-TASK. Reply CONVERSATION-CLAUDE-STARTED and end your turn. When the runtime reports completion, reply CONVERSATION-CLAUDE-TASK-ACK. Do not poll.`
    );
    await seen(
      "Claude Code's task notification",
      (row) => row.turnOrigin === "task_notification" && includes(row, "CONVERSATION-CLAUDE-TASK"),
      30000
    );
    await idle(rig.cc);
  });
  await attempt("Dispatch Send to Claude Code", () => send("CONVERSATION-CLAUDE-DISPATCH"));
  await attempt("Envoy direct send to Claude Code", () => deliver("CONVERSATION-CLAUDE-ENVOY"));
  const ccQueued = "Envoy delivery during Claude Code Bash";
  const queuedMarker = "CONVERSATION-CLAUDE-QUEUED";
  const busyCommand = "sleep 15; printf CONVERSATION-CLAUDE-BUSY";
  let queued: Check["queue"];
  await attempt(ccQueued, async () => {
    // Settle before starting the competing operations, then let both run under the same
    // cancellation signal. A ctl failure must not leave an unhandled prompt rejection.
    await idle(rig.cc);
    const operation = async () => {
      const call = await seen(
        "the active Claude Code Bash invocation",
        (row) => bashCall(row, "cc", busyCommand) !== "",
        30000
      );
      const callId = bashCall(call, "cc", busyCommand);
      const callRow = text(call.uuid);
      if (!callRow) throw new Error("The active Claude Code Bash invocation has no journal ID");
      const { event_id } = await envoy(queuedMarker);
      const eventId = text(event_id);
      if (!eventId) throw new Error("The listener did not return a delivery event ID");
      const bridgeLogLine = await waitFor(
        "that Envoy event to queue in the Claude Code bridge",
        async (budget) => {
          // Read the journal after the bridge log, so a completed Bash cannot qualify
          // just because the bridge still has an assistant step open.
          const log = await readFile(rig.cc.stderr, { encoding: "utf8", signal: budget.signal });
          const lines = log.split("\n");
          const index = lines.indexOf(
            `[claude-bridge] Envoy delivery ${eventId} waits for the next step`
          );
          if ((await journal.read()).some((row) => bashResult(row, "cc", callId)))
            throw new Error("Claude Code Bash ended before its delivery was observed queued");
          if (index >= 0) return index + 1;
          if (lines.includes(`[claude-bridge] Envoy delivery ${eventId} starts a turn`))
            throw new Error("The Claude Code bridge received the Envoy event while idle");
          return undefined;
        },
        10000,
        signal
      );
      queued = { bridgeLogLine, callId, callRow, eventId };
    };
    const results = await Promise.allSettled([
      rpc(
        rig.cc,
        {
          message: `Use Bash in the foreground with \`${busyCommand}\`, then reply OK.`,
          type: "prompt",
        },
        "prompt_result"
      ),
      operation(),
    ]);
    for (const result of results) if (result.status === "rejected") throw result.reason;
    await seen("that queued Envoy event in Claude Code's journal", queuedInput);
    await idle(rig.cc);
  });
  function queuedInput(row: TranscriptRow): boolean {
    const eventId = queued?.eventId;
    return (
      eventId !== undefined &&
      textFrom("user", queuedMarker)(row) &&
      blocks(fields(row.message).content).some((part) =>
        text(part.text).split("\n").includes(`  id: ${eventId}`)
      )
    );
  }
  const ccImage = "CONVERSATION-CLAUDE-IMAGE: reply with OK only.";
  await attempt("Claude Code image input", async () => {
    await idle(rig.cc);
    await claudeInput(
      rig.ccInbox,
      ccImage,
      [
        { text: ccImage, type: "text" },
        { source: { data: png, media_type: "image/png", type: "base64" }, type: "image" },
      ],
      signal
    );
    await seen(
      "the native Claude Code picture",
      (row) =>
        textFrom("user", ccImage)(row) &&
        blocks(fields(row.message).content).some((part) => part.type === "image")
    );
    await idle(rig.cc);
  });
  await attempt("Claude Code local /usage", () => ccPrompt("/usage"));
  await attempt("Claude Code native plug-in note", () =>
    ccPrompt("CONVERSATION-CLAUDE-NOTE-PROBE. Reply OK only.")
  );
  const ccSkill = "Claude Code native Skill tool";
  await attempt(ccSkill, () =>
    ccPrompt(
      "Call the Skill tool with skill name live-conversation:fixture-steps. Then follow its instructions exactly."
    )
  );
  const notification = event(
    "engine/tool delivery: task notification",
    ccBg,
    "Claude Code task notification",
    (row) =>
      row.promptSource === "system" &&
      row.turnOrigin === "task_notification" &&
      fields(row.origin).kind === "task-notification" &&
      includes(row, "CONVERSATION-CLAUDE-TASK"),
    claudeSource
  );
  await check([
    words(
      "ordinary prompt",
      ccFg,
      "user",
      "CONVERSATION-CLAUDE-TOOL-RESULT",
      textFrom("user", ccFgInput)
    ),
    picture("Claude Code image input", ccImage),
    {
      ...words("answer", ccFg, "assistant", "CONVERSATION-CLAUDE-REPLY"),
      select: (rows) => answerTo(rows, ccFgInput, "CONVERSATION-CLAUDE-REPLY"),
    },
    {
      ...words(
        "reasoning",
        "Claude Code native effort",
        "assistant",
        "CONVERSATION-CLAUDE-REASONING"
      ),
      reasoning: true,
      select: (rows) => {
        const answer = answerTo(rows, ccReasoningInput, "CONVERSATION-CLAUDE-REASONING");
        const id = fields(answer?.message).id;
        return id === undefined
          ? undefined
          : rows.find(
              (row) =>
                roleOf(row) === "assistant" &&
                fields(row.message).id === id &&
                blocks(fields(row.message).content).some(
                  (part) => part.type === "thinking" || part.type === "redacted_thinking"
                )
            );
      },
    },
    ...tools(ccFg, "cc", ccFgCommand),
    words(
      "slash command echo",
      "Claude Code local /usage",
      "user",
      "/usage",
      (row) => row.type === "user" && includes(row, "<command-name>/usage</command-name>")
    ),
    dispatchSend("Dispatch Send to Claude Code", "CONVERSATION-CLAUDE-DISPATCH"),
    words(
      "Envoy delivery",
      "Envoy direct send to Claude Code",
      "user",
      "CONVERSATION-CLAUDE-ENVOY",
      (row) => roleOf(row) !== "assistant" && includes(row, "CONVERSATION-CLAUDE-ENVOY")
    ),
    {
      ...words(
        "queued input / mid-turn Envoy delivery",
        ccQueued,
        "user",
        queuedMarker,
        queuedInput
      ),
      queue: queued,
    },
    {
      ...notification,
      baseline: "wrong source",
      eventBody: (row) =>
        /^<summary>([^\r\n]*)<\/summary>\r?$/m.exec(text(fields(row.message).content))?.[1] ?? "",
    },
    words(
      "reply to background completion",
      ccBg,
      "assistant",
      "CONVERSATION-CLAUDE-TASK-ACK",
      textFrom("assistant", "CONVERSATION-CLAUDE-TASK-ACK")
    ),
    event(
      "third-party plug-in hook context",
      "Claude Code UserPromptSubmit hook",
      "Claude Code UserPromptSubmit hook context",
      (row) =>
        attachment("hook_additional_context")(row) &&
        render(row.attachment).includes("CONVERSATION-CLAUDE-HOOK-PRIVATE"),
      claudeSource
    ),
    event(
      "engine or plug-in meta note",
      "Claude Code native plug-in note",
      "Claude Code plugin live-conversation",
      (row) =>
        fields(row.origin).kind === "plugin" && includes(row, "CONVERSATION-CLAUDE-PLUGIN-NOTE"),
      claudeSource
    ),
    event(
      "model input from a tool",
      ccSkill,
      "Claude Code tool Skill",
      (row) =>
        row.type === "user" &&
        typeof row.sourceToolUseID === "string" &&
        includes(row, "CONVERSATION-CLAUDE-SKILL-PRIVATE"),
      claudeSource
    ),
    words(
      "reply to the Skill tool input",
      ccSkill,
      "assistant",
      "CONVERSATION-CLAUDE-SKILL-ACK",
      textFrom("assistant", "CONVERSATION-CLAUDE-SKILL-ACK")
    ),
    {
      ...event(
        "model-facing attachment (token count)",
        "Claude Code native effort",
        "Claude Code token count",
        () => false,
        claudeSource
      ),
      eventBody: (row) => text(fields(row.attachment).text),
      select: (rows) => {
        // The tool runtime also sends reminders for other requests in this phase.
        const input = rows.find(textFrom("user", ccReasoningInput));
        return (
          input &&
          rows.find(
            (row) => row.parentUuid === input.uuid && attachment("total_tokens_reminder")(row)
          )
        );
      },
    },
  ]);

  await arm("Claude Code compaction");
  await attempt("Claude Code local /compact", () => ccPrompt("/compact"));
  await attempt("Claude Code prompt after compact", () =>
    ccPrompt("Reply CONVERSATION-CLAUDE-COMPACT-ACK only.")
  );
  await check([
    event(
      "compaction",
      "Claude Code local /compact",
      "Claude Code compaction",
      (row) => row.type === "system" && row.subtype === "compact_boundary",
      claudeSource
    ),
    words(
      "reply after compaction",
      "Claude Code prompt after compact",
      "assistant",
      "CONVERSATION-CLAUDE-COMPACT-ACK",
      textFrom("assistant", "CONVERSATION-CLAUDE-COMPACT-ACK")
    ),
  ]);
  return reports;
}

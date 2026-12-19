import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import type { ConversationPage } from "./live-conversation-browser";
import { type Check, checkPhase, type Report } from "./live-conversation-check";
import {
  blocks,
  type Fields,
  fields,
  Journal,
  piInstructionMarker,
  type TranscriptRow,
  text,
  waitFor,
} from "./live-conversation-runtime";
import { earlierTurnsPhase } from "./live-conversation-scenarios";

const model = "gpt-6.2-sol";
const primePrompt = "Native Pi appendix turn one.";
const resumePrompt = "Native Pi appendix turn two.";
const primeReply = "Native Pi appendix reply one.";
const resumeReply = "Native Pi appendix reply two.";
const originalName = `${piInstructionMarker} Original section`;
const originalWords = `${piInstructionMarker} original private words.`;
const changedName = `${piInstructionMarker} Changed section`;
const changedWords = `${piInstructionMarker} changed private words.`;
const stateKinds = ["system-prompt", "system-prompt-digest", "openai-responses-prefix"];

export type NativePiProviderProof = {
  requests: number;
  changedSection: true;
  addedTools: string[];
};

// The measured host fixture uses these five Responses events, with no tool calls.
function modelReply(turn: number, reply: string): Response {
  const item = {
    id: `msg_${turn}`,
    type: "message",
    role: "assistant",
    status: "completed",
    content: [{ type: "output_text", text: reply, annotations: [] }],
  };
  const response = { id: `resp_${turn}`, object: "response", model };
  const usage = {
    input_tokens: 1000,
    output_tokens: 20,
    total_tokens: 1020,
    input_tokens_details: { cached_tokens: 0 },
    output_tokens_details: { reasoning_tokens: 0 },
  };
  const frames = [
    { type: "response.created", response: { ...response, status: "in_progress", output: [] } },
    {
      type: "response.output_item.added",
      output_index: 0,
      item: { ...item, status: "in_progress", content: [] },
    },
    {
      type: "response.output_text.delta",
      output_index: 0,
      content_index: 0,
      item_id: item.id,
      delta: reply,
    },
    { type: "response.output_item.done", output_index: 0, item },
    {
      type: "response.completed",
      response: { ...response, status: "completed", usage, output: [item] },
    },
  ];
  const wire = frames.map(
    (frame, sequence_number) => `data: ${JSON.stringify({ ...frame, sequence_number })}\n\n`
  );
  return new Response(wire.join(""), { headers: { "Content-Type": "text/event-stream" } });
}

const eventId = (row: TranscriptRow) => `e:omp:${text(row.id)}`;

// Each padding prompt and its reply are two messages the view draws: one more of them than the
// replay keeps pushes every older row out of it.
const paddingTurns = Math.ceil((AGENT_STREAM_LIMITS.historyMessages + 1) / 2);
const paddingPrompt = (number: number) => `Native Pi appendix padding prompt ${number}.`;

/**
 * The scripted provider's answer to its `turn`th request `data`: the words of its reply, and on
 * the second turn the tools the request added, or why the request is not the fixture's. The first
 * turn must declare `bash` and `write` and carry the original section, the second the changed
 * section and the added `read` declaration, and each later one, up to `paddingTurns` of them, the
 * padding prompt of its own number.
 */
export function appendixAnswer(
  turn: number,
  data: Fields
): { reply: string; addedTools?: string[] } | { error: string } {
  const padding = turn - 2;
  const prompt = turn === 1 ? primePrompt : turn === 2 ? resumePrompt : paddingPrompt(padding);
  const input = blocks(data.input);
  const wire = JSON.stringify(turn === 1 ? data : input);
  if (padding > paddingTurns || data.model !== model || !wire.includes(prompt)) {
    return { error: "Unexpected fixture turn" };
  }
  if (padding > 0) return { reply: `Native Pi appendix padding reply ${padding}.` };
  if (turn === 1) {
    const tools = blocks(data.tools);
    if (
      tools.length !== 2 ||
      !tools.some((tool) => tool.name === "bash") ||
      !tools.some((tool) => tool.name === "write") ||
      !wire.includes(originalName) ||
      !wire.includes(originalWords)
    ) {
      return { error: "Expected bash, write and the original section" };
    }
    return { reply: primeReply };
  }
  const additions = input.filter((item) => item.type === "additional_tools");
  const tools = blocks(additions[0]?.tools);
  if (
    additions.length !== 1 ||
    tools.length !== 1 ||
    tools[0]?.name !== "read" ||
    !wire.includes(changedName) ||
    !wire.includes(changedWords)
  ) {
    return { error: "Expected the changed system section and added read declaration" };
  }
  return { reply: resumeReply, addedTools: [text(tools[0].name)] };
}

function exactReply(row: TranscriptRow, reply: string): boolean {
  const message = fields(row.message);
  const parts = blocks(message.content);
  return (
    row.type === "message" &&
    message.role === "assistant" &&
    parts.length === 1 &&
    parts[0]?.type === "text" &&
    parts[0].text === reply
  );
}

export async function nativePiAppendixScenario(
  view: ConversationPage,
  baseline: boolean,
  options: { omp: string; plugin: string; envoyConfig: string; evidence: string }
): Promise<{ cases: Report[]; provider: NativePiProviderProof }> {
  const { omp, plugin, envoyConfig, evidence } = options;
  const { signal } = view;
  signal.throwIfAborted();
  const root = await mkdtemp(join(evidence, "pi-append."));
  const home = join(root, "home");
  const cwd = join(root, "cwd");
  const tmp = join(root, "tmp");
  const sessions = join(root, "sessions");
  const agent = join(home, ".omp/profiles/legion/agent");
  await Promise.all([cwd, tmp, sessions, agent].map((path) => mkdir(path, { recursive: true })));
  let requests = 0;
  let provider: NativePiProviderProof | undefined;
  // This credential is valid only for this run's loopback provider.
  const apiKey = crypto.randomUUID();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
        return new Response("Not a fixture model request", { status: 404 });
      }
      if (request.headers.get("authorization") !== `Bearer ${apiKey}`) {
        return new Response("Expected synthetic model auth", { status: 401 });
      }
      const data = fields(await request.json());
      const turn = ++requests;
      const answer = appendixAnswer(turn, data);
      if ("error" in answer) return new Response(answer.error, { status: 400 });
      if (answer.addedTools !== undefined) {
        provider = { requests, changedSection: true, addedTools: answer.addedTools };
      }
      return modelReply(turn, answer.reply);
    },
  });
  try {
    const endpoint = `http://127.0.0.1:${server.port}/v1`;
    const original = join(root, "original.md");
    const changed = join(root, "changed.md");
    await Promise.all([
      writeFile(original, `## ${originalName}\n${originalWords}\n`),
      writeFile(changed, `## ${changedName}\n${changedWords}\n`),
      writeFile(
        join(agent, "models.yml"),
        `providers:
  openai:
    baseUrl: ${endpoint}
    apiKey: ${apiKey}
    compat:
      statefulResponses: false
    models:
      - id: ${model}
        api: openai-responses
        baseUrl: ${endpoint}
        reasoning: true
        input: [text]
        contextWindow: 922000
        maxTokens: 128000
        cost: {input: 0, output: 0, cacheRead: 0, cacheWrite: 0}
        compat:
          supportsDeveloperRole: true
`
      ),
    ]);
    const args = [
      omp,
      "--model",
      `openai/${model}`,
      "--thinking",
      "low",
      "--no-extensions",
      "--no-rules",
      "--no-skills",
      "--no-lsp",
      "--no-title",
      "--cwd",
      cwd,
      "--session-dir",
      sessions,
    ];
    const launch = <Stdin extends "ignore" | "pipe">(
      name: string,
      stdin: Stdin,
      flags: string[],
      timeout?: number
    ) =>
      Bun.spawn([...args, ...flags], {
        cwd,
        env: {
          HOME: home,
          OMP_PROFILE: "legion",
          OMP_SESSION_STORAGE: "file",
          PATH: "/usr/bin:/bin",
          TMPDIR: tmp,
        },
        killSignal: "SIGKILL",
        signal,
        stdin,
        stdout: Bun.file(join(root, `${name}.out`)),
        stderr: Bun.file(join(root, `${name}.err`)),
        timeout,
      });
    signal.throwIfAborted();
    const prime = launch(
      "prime",
      "ignore",
      [
        "--print",
        "--mode",
        "json",
        "--append-system-prompt",
        original,
        "--tools",
        "bash,write",
        primePrompt,
      ],
      45_000
    );
    const status = await prime.exited;
    signal.throwIfAborted();
    if (status !== 0) throw new Error(`Native Pi prime exited ${status}; see ${root}`);
    const files = (await readdir(sessions)).filter((name) => name.endsWith(".jsonl"));
    if (files.length !== 1 || !files[0]) throw new Error("Native Pi did not create one journal");
    const transcript = join(sessions, files[0]);
    const journal = new Journal(transcript);
    const primed = await journal.read();
    const id = text(primed.find((row) => row.type === "session")?.id);
    if (!id || !primed.some((row) => exactReply(row, primeReply))) {
      throw new Error("The native Pi journal lacks the priming session ID or exact reply");
    }

    // A named Oh My Pi profile reads Envoy configuration from its agent directory.
    await writeFile(join(agent, "envoy.json"), await readFile(envoyConfig, { signal }), {
      mode: 0o600,
    });
    signal.throwIfAborted();
    const resumed = launch("resume", "pipe", [
      "--mode",
      "rpc",
      "--no-ui",
      "--resume",
      transcript,
      "--append-system-prompt",
      changed,
      "--tools",
      "bash,read,write",
      "-e",
      plugin,
    ]);
    try {
      const rpc = new Journal(join(root, "resume.out"));
      const send = (command: Fields) => {
        signal.throwIfAborted();
        resumed.stdin.write(`${JSON.stringify(command)}\n`);
        resumed.stdin.flush();
      };
      const answer = (id: string, type: string) =>
        waitFor(
          `Pi RPC ${type} for ${id}`,
          async () => {
            if (resumed.exitCode !== null || resumed.signalCode !== null) {
              throw new Error(`The native Pi RPC process exited; see ${root}`);
            }
            return (await rpc.read()).find(
              (frame) => frame.id === id && (frame.type === type || frame.success === false)
            );
          },
          45_000,
          signal
        );
      send({ id: "state", type: "get_state" });
      const state = await answer("state", "response");
      const data = fields(state.data);
      if (state.success !== true || data.sessionId !== id || data.sessionFile !== transcript) {
        throw new Error("Pi RPC did not resume the primed native journal");
      }
      await view.open(id);
      // The runtime answers replay on the same control subject that arms live delivery.
      await waitFor(
        "the browser's watch on the primed Pi reply",
        async () =>
          view.frames.find(({ frame, mode }) => {
            if (mode !== "replay" || frame.kind !== "message") return false;
            const message = fields(frame.message);
            return (
              message.role === "assistant" &&
              blocks(message.parts).some((part) => part.text === primeReply)
            );
          }),
        60_000,
        signal
      );
      const beforePrompt = (await journal.read()).length;
      send({ id: "second", type: "prompt", message: resumePrompt });
      const result = await answer("second", "prompt_result");
      if (result.status !== "completed" || result.agentInvoked !== true) {
        throw new Error(`Pi RPC did not complete the second prompt; see ${root}`);
      }
      if (requests !== 2 || !provider) {
        throw new Error("The loopback provider did not receive the two expected requests");
      }

      const rows = await journal.read();
      const reply = rows.find((row) => row.line > beforePrompt && exactReply(row, resumeReply));
      if (!reply) throw new Error("The native Pi journal lacks the exact second reply");
      const stateRows = rows.filter(
        (row) => row.type === "custom" && stateKinds.includes(text(row.customType))
      );
      for (const kind of stateKinds) {
        if (!stateRows.some((row) => row.customType === kind && text(row.id))) {
          throw new Error(`Native Pi did not record identifiable ${kind} state`);
        }
      }
      if (stateRows.some((row) => !text(row.id))) {
        throw new Error("The native Pi journal contains an unidentified state entry");
      }
      const operation =
        "Resume with a changed system section and add read before the second prompt";
      const notice = (
        kind: string,
        body: string,
        matches: (row: TranscriptRow) => boolean
      ): Check => ({
        kind,
        operation,
        baseline: "missing",
        source: "Oh My Pi runtime",
        eventBody: () => [body],
        id: eventId,
        marker: body,
        exactPart: body,
        role: "user",
        testId: "agent-message-user",
        select: (records) => {
          const recordsOfKind = records.filter(
            (item) => item.type === "custom_message" && item.customType === kind
          );
          const row = recordsOfKind[0];
          if (
            recordsOfKind.length !== 1 ||
            !row ||
            row.line <= beforePrompt ||
            row.line >= reply.line ||
            !text(row.id)
          ) {
            return undefined;
          }
          return matches(row) ? row : undefined;
        },
      });
      const phase = "Oh My Pi native append-only context";
      const appendixCases: Check[] = [
        notice(
          "system-prompt-change",
          "The system prompt changed.",
          (row) =>
            text(row.content).includes(changedName) && text(row.content).includes(changedWords)
        ),
        notice("additional-tools", "Added tools: read.", (row) => {
          const tools = blocks(fields(row.details).tools);
          return tools.length === 1 && tools[0]?.name === "read";
        }),
        ...stateRows.map(
          (row): Check => ({
            kind: text(row.customType),
            operation,
            baseline: "withheld",
            id: eventId,
            select: () => row,
          })
        ),
        {
          kind: "assistant order control",
          operation: resumePrompt,
          baseline: "shown",
          role: "assistant",
          testId: "agent-message-assistant",
          marker: resumeReply,
          exactPart: resumeReply,
          select: () => reply,
        },
      ];
      const cases = await checkPhase({
        view,
        journal,
        scope: (entries) => entries,
        phase,
        mode: "frame",
        baseline,
        cases: appendixCases,
      });
      // The roster stays the resumed session's: the scripted provider answers each padding prompt
      // (`appendixAnswer`), so the session needs no other extension to write the rows.
      const ceiling = (await journal.read()).length;
      const pad = async () => {
        const asked = requests;
        for (let number = 1; number <= paddingTurns; number++) {
          send({ id: `pad-${number}`, type: "prompt", message: paddingPrompt(number) });
          const done = await answer(`pad-${number}`, "prompt_result");
          if (done.status !== "completed") {
            throw new Error(`Pi RPC did not complete padding prompt ${number}; see ${root}`);
          }
        }
        const written = (await journal.read()).filter((row) => {
          const role = fields(row.message).role;
          return (
            row.line > ceiling &&
            row.type === "message" &&
            (role === "user" || role === "assistant")
          );
        });
        if (requests - asked !== paddingTurns) {
          throw new Error(`The scripted provider answered ${requests - asked} padding prompts`);
        }
        return {
          rows: written.length,
          characters: written.reduce(
            (sum, row) =>
              sum +
              blocks(fields(row.message).content).reduce(
                (words, part) => words + text(part.text).length,
                0
              ),
            0
          ),
          modelCalls: requests - asked,
        };
      };
      cases.push(
        ...(await earlierTurnsPhase({
          view,
          id,
          journal,
          scope: (entries) => entries,
          phase: `${phase}, Load earlier turns`,
          phases: [
            {
              cases: appendixCases,
              failed: new Map(),
              scope: (entries) => entries.filter((row) => row.line <= ceiling),
            },
          ],
          padOperation: `Oh My Pi ${paddingTurns} padding prompts the scripted provider answers`,
          pad,
          baseline,
          scriptedTurns: true,
        }))
      );
      return { cases, provider };
    } finally {
      if (resumed.exitCode === null && resumed.signalCode === null) resumed.kill("SIGKILL");
      await resumed.exited;
    }
  } finally {
    await server.stop(true);
    // Keep evidence, but not the copy of the stack's agent token.
    await rm(home, { recursive: true, force: true });
  }
}

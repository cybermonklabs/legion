#!/usr/bin/env bun
import { createHash } from "node:crypto";
import { appendFileSync, readFileSync } from "node:fs";
import { parseArgs } from "node:util";

const usage = `scripted-model.ts: a model that gives each agent the next step of a list

  scripted-model.ts --listen HOST:PORT --steps FILE --log FILE
  scripted-model.ts --check FILE

The guide scripts/e2e/docs/lib/scripted-model.md has the form of FILE and of the log.`;

export type Step = {
  bash?: string;
  timeout?: number;
  pty?: boolean;
  tool?: string;
  input?: Record<string, unknown>;
  say?: string;
  fail?: number;
  pause?: number;
  times?: number;
  until?: string;
  when?: string;
  else?: Step;
  take?: Record<string, string>;
  save?: Record<string, string>;
};
export type Steps = Record<string, Step[]>;

const fields: Record<keyof Step, "text" | "number" | "flag" | "map" | "step"> = {
  bash: "text",
  timeout: "number",
  pty: "flag",
  tool: "text",
  input: "map",
  say: "text",
  fail: "number",
  pause: "number",
  times: "number",
  until: "text",
  when: "text",
  else: "step",
  take: "map",
  save: "map",
};
const least: Record<string, number> = { times: 1, fail: 400 };
const acts = ["bash", "tool", "say", "fail"] as const;

function faultOf(step: unknown): string | undefined {
  if (typeof step !== "object" || step === null || Array.isArray(step)) return "is no object";
  for (const [key, value] of Object.entries(step)) {
    const want = Object.hasOwn(fields, key) ? fields[key as keyof Step] : undefined;
    if (!want) return `has the unknown field ${key}`;
    const is = { string: "text", number: "number", boolean: "flag" }[typeof value as string];
    if (want === "map" || want === "step") {
      if (typeof value !== "object" || value === null || Array.isArray(value))
        return `has no object as ${key}`;
      if (want === "step") {
        const inner = faultOf(value);
        if (inner) return `has an else that ${inner}`;
      }
      if (key === "take" || key === "save")
        for (const [name, pattern] of Object.entries(value))
          if (typeof pattern !== "string") return `has no text as ${key}.${name}`;
    } else if (is !== want) return `has no ${want} as ${key}`;
    if (want === "number" && !(Number(value) >= (least[key] ?? 0))) return `has ${value} as ${key}`;
  }
  const one = step as Step;
  if (acts.filter((act) => one[act] !== undefined).length !== 1)
    return `needs one of ${acts.join(", ")}`;
  for (const pattern of [
    one.when,
    one.until,
    ...Object.values(one.take ?? {}),
    ...Object.values(one.save ?? {}),
  ])
    try {
      if (pattern !== undefined) new RegExp(pattern);
    } catch {
      return `has the broken pattern ${pattern}`;
    }
}

export function stepsIn(text: string): Steps {
  const steps = JSON.parse(text) as Steps;
  for (const [role, list] of Object.entries(steps)) {
    if (!Array.isArray(list)) throw new Error(`${role} has no list`);
    list.forEach((step, at) => {
      const fault = faultOf(step);
      if (fault) throw new Error(`step ${at + 1} of ${role} ${fault}`);
    });
  }
  return steps;
}

export type Message = {
  from: "model" | "outside";
  text: string;
  calls: string[];
  results: { id: string; text: string }[];
};
export type Tool = {
  name: string;
  properties: Record<string, unknown>;
  kind?: "function" | "custom" | "local_shell";
  namespace?: string;
};
export type Asked = { model: string; system: string; messages: Message[]; tools: Tool[] };

type Block = {
  type?: string;
  text?: string;
  id?: string;
  tool_use_id?: string;
  content?: string | Block[];
};
const blocksOf = (content: string | Block[] = []): Block[] =>
  typeof content === "string" ? [{ type: "text", text: content }] : content;
const wordsOf = (content: string | Block[] | undefined): string =>
  blocksOf(content)
    .flatMap(({ type, text }) => (type === "text" && text ? text : []))
    .join("\n");

export function askedOfAnthropic(body: string): Asked {
  const { model, system, messages, tools } = JSON.parse(body) as {
    model?: string;
    system?: string | Block[];
    messages?: { role: string; content: string | Block[] }[];
    tools?: { name: string; input_schema?: { properties?: Record<string, unknown> } }[];
  };
  return {
    model: model ?? "scripted",
    system: wordsOf(system),
    messages: (messages ?? []).map(({ role, content }) => {
      const blocks = blocksOf(content);
      return {
        from: role === "assistant" ? "model" : "outside",
        text: wordsOf(blocks),
        calls: blocks.flatMap(({ type, id }) => (type === "tool_use" && id ? id : [])),
        results: blocks.flatMap(({ type, tool_use_id: id, content: said }) =>
          type === "tool_result" && id ? { id, text: wordsOf(said) } : []
        ),
      };
    }),
    tools: (tools ?? []).map(({ name, input_schema }) => ({
      name,
      properties: input_schema?.properties ?? {},
    })),
  };
}

type Item = {
  type?: string;
  role?: string;
  content?: string | { type?: string; text?: string }[];
  call_id?: string;
  output?: unknown;
  tools?: OpenAITool[];
};
const wordsOfItem = (content: Item["content"] = []): string =>
  typeof content === "string"
    ? content
    : content.flatMap(({ text }) => (typeof text === "string" ? text : [])).join("\n");
function outputOf(output: unknown): string {
  if (typeof output === "string") return output;
  if (Array.isArray(output)) return wordsOfItem(output);
  if (typeof output === "object" && output !== null && "content" in output)
    return outputOf(output.content);
  return output === undefined ? "" : JSON.stringify(output);
}
type OpenAITool = {
  type?: string;
  name?: string;
  parameters?: { properties?: Record<string, unknown> };
  tools?: OpenAITool[];
};
function toolsOf(tools: OpenAITool[], namespace?: string): Tool[] {
  return tools.flatMap((tool): Tool[] => {
    if (Array.isArray(tool.tools)) return toolsOf(tool.tools, tool.name);
    const kind = tool.type === "custom" || tool.type === "local_shell" ? tool.type : "function";
    const name = kind === "local_shell" ? "local_shell" : tool.name;
    if (!name) return [];
    const properties = tool.parameters?.properties ?? {};
    return [{ name, properties, kind, ...(namespace ? { namespace } : {}) }];
  });
}
const inSystem = ({ type = "message", role }: Item) =>
  type === "message" && (role === "developer" || role === "system");

export function askedOfOpenAI(body: string): Asked {
  const { model, instructions, input, tools } = JSON.parse(body) as {
    model?: string;
    instructions?: string;
    input?: string | Item[];
    tools?: OpenAITool[];
  };
  const items: Item[] =
    typeof input === "string" ? [{ role: "user", content: input }] : (input ?? []);
  return {
    model: model ?? "scripted",
    system: [
      instructions ?? "",
      ...items.filter(inSystem).map(({ content }) => wordsOfItem(content)),
    ]
      .filter((each) => each !== "")
      .join("\n"),
    messages: items.flatMap((item): Message[] => {
      const { type = "message", role, content, call_id: id, output } = item;
      if (type === "message" && !inSystem(item))
        return [
          {
            from: role === "assistant" ? "model" : "outside",
            text: wordsOfItem(content),
            calls: [],
            results: [],
          },
        ];
      if (!id) return [];
      if (["function_call", "custom_tool_call", "local_shell_call"].includes(type))
        return [{ from: "model", text: "", calls: [id], results: [] }];
      if (["function_call_output", "custom_tool_call_output"].includes(type))
        return [
          { from: "outside", text: "", calls: [], results: [{ id, text: outputOf(output) }] },
        ];
      return [];
    }),
    tools: toolsOf([
      ...(tools ?? []),
      ...items.flatMap((item) => (item.type === "additional_tools" ? (item.tools ?? []) : [])),
    ]),
  };
}

export type Who = { slot: string; role: string; issue: string };
export function whoIs(system: string): Who {
  const token = /`notifications\.role\.(legion-[^`]+)`/.exec(system)?.[1] ?? "";
  const [, issue = "", slot = ""] =
    /^legion-.+?-([a-z][a-z0-9]*-\d+)-(.+)$/.exec(token) ??
    (token.endsWith("-controller") ? ["", "", "controller"] : []);
  const title =
    /^# (?:Root |Child )?(architect|controller|implementer|merger|planner|reviewer|tester)$/im.exec(
      system
    )?.[1] ?? "";
  return { slot, role: title.toLowerCase(), issue: issue.toUpperCase() };
}

function listFor(steps: Steps, { slot, role }: Who): [string, Step[]] | undefined {
  for (const name of [slot, slot.replace(/-\d+$/, ""), role, "anyone"])
    if (name !== "" && Object.hasOwn(steps, name)) return [name, steps[name]];
}

type Made = { number: number; branch: number };
const markOf = ({ number, branch }: Made) => (branch === 0 ? `${number}` : `${number}-${branch}`);
function madeIn(mark: string | undefined): Made | undefined {
  const [, number, branch] = /^(\d+)(?:-(\d+))?$/.exec(mark ?? "") ?? [];
  return number === undefined ? undefined : { number: Number(number), branch: Number(branch ?? 0) };
}
const calledAs = (id: string) => madeIn(/^step_([\d-]+)_/.exec(id)?.[1]);
const waitedAs = (id: string) => madeIn(/^cell_([\d-]+)_/.exec(id)?.[1]);
const saidAs = (text: string) => madeIn(/\[step ([\d-]+)\]$/.exec(text.trimEnd())?.[1]);

const spoke = ({ from, text, calls }: Message) =>
  from === "model" && (calls.length > 0 || text.trim() !== "");
const heardIn = (messages: Message[]) => messages.slice(messages.findLastIndex(spoke) + 1);
const textOf = (messages: Message[]) =>
  messages.flatMap(({ text, results }) => [...results.map((each) => each.text), text]).join("\n");

const branches = (step: Step): Step[] => (step.else ? [step, ...branches(step.else)] : [step]);
const branchFor = (step: Step, heard: string) =>
  branches(step).findIndex(({ when }) => when === undefined || new RegExp(when).test(heard));

function namesIn(list: Step[]): string[] {
  const all = list.flatMap(branches);
  return all.flatMap(({ take, save }) => Object.keys({ ...take, ...save }));
}

type Place = { done: Made; times: number; values: Map<string, string> };
const placeMark = ({ done, times, values }: Place) =>
  `[steps so far: ${JSON.stringify({ step: markOf(done), times, values: [...values] })}]`;
function placeFrom(text: string): Place | undefined {
  const [, json] = /\[steps so far: (\{.*\})\]/.exec(text) ?? [];
  if (!json) return;
  const { step, times, values } = JSON.parse(json);
  return { done: madeIn(step) ?? { number: 0, branch: 0 }, times, values: new Map(values) };
}

function readInto(values: Map<string, string>, patterns: Record<string, string>, text: string) {
  for (const [name, pattern] of Object.entries(patterns)) {
    const found = new RegExp(pattern, "m").exec(text);
    if (found) values.set(name, found[1] ?? found[0]);
  }
}

function placeIn(list: Step[], messages: Message[]): Place {
  let place: Place = { done: { number: 0, branch: 0 }, times: 0, values: new Map() };
  const results = new Map(
    messages.flatMap((each) => each.results).map(({ id, text }) => [id, text])
  );
  messages.forEach((message, at) => {
    if (message.from !== "model") {
      place = placeFrom(message.text) ?? place;
      return;
    }
    for (const id of message.calls) {
      const made = waitedAs(id);
      const step = made && list[made.number - 1] && branches(list[made.number - 1])[made.branch];
      const result = results.get(id);
      if (step && result !== undefined) readInto(place.values, step.save ?? {}, result);
    }
    const calls = message.calls.map((id) => [calledAs(id), results.get(id)] as const);
    for (const [made, result] of [...calls, [saidAs(message.text), undefined] as const]) {
      const step = made && list[made.number - 1] && branches(list[made.number - 1])[made.branch];
      if (!step) continue;
      const { done, times, values } = place;
      const again = made.number === done.number && made.branch === done.branch;
      place = { done: made, times: again ? times + 1 : 1, values };
      readInto(values, step.take ?? {}, textOf(heardIn(messages.slice(0, at))));
      if (result !== undefined) readInto(values, step.save ?? {}, result);
    }
  });
  return place;
}

export type Next = Made & { step: Step; values: Map<string, string> };
export function nextOf(list: Step[], messages: Message[]): Next | undefined {
  const { done, times, values } = placeIn(list, messages);
  const last = done.number > 0 ? branches(list[done.number - 1])[done.branch] : undefined;
  const heard = textOf(heardIn(messages));
  const over = last?.until !== undefined && new RegExp(last.until).test(heard);
  if (last && !over && times < (last.times ?? 1)) return { ...done, step: last, values };
  for (let number = done.number + 1; number <= list.length; number++) {
    const branch = branchFor(list[number - 1], heard);
    if (branch < 0) continue;
    const step = branches(list[number - 1])[branch];
    readInto(values, step.take ?? {}, heard);
    return { number, branch, step, values };
  }
}

export type Answer = {
  text?: string;
  call?: { name: string; input: object; waits?: boolean };
  fail?: number;
};

function filled(value: unknown, names: string[], values: Map<string, string>): unknown {
  if (Array.isArray(value)) return value.map((each) => filled(each, names, values));
  if (typeof value === "object" && value !== null)
    return Object.fromEntries(
      Object.entries(value).map(([key, each]) => [key, filled(each, names, values)])
    );
  if (typeof value !== "string") return value;
  return value.replaceAll(/\$\{([A-Za-z_]\w*)\}/g, (whole, name) => {
    if (!names.includes(name)) return whole;
    const known = values.get(name);
    if (known === undefined) throw new Error(`nothing that came so far gives ${name}`);
    return known;
  });
}

const bare = (name: string) => name.replace(/^_+/, "").toLowerCase();
function offered(tools: Tool[], ...wanted: string[]): Tool | undefined {
  for (const want of wanted)
    for (const fits of [
      (name: string) => name === want,
      (name: string) => bare(name) === bare(want),
      (name: string) => name.endsWith(`__${want}`),
    ]) {
      const found = tools.find(({ name }) => fits(name));
      if (found) return found;
    }
}
function toolFor(tools: Tool[], ...wanted: string[]): Tool {
  const found = offered(tools, ...wanted);
  if (found) return found;
  const names = tools.map(({ name }) => name).join(", ");
  throw new Error(`the request offers no tool ${wanted[0]}, only ${names}`);
}

const shells = ["bash", "exec_command", "shell", "local_shell"];
const scriptHelpers = [
  'const said = (r) => (typeof r === "string" ? r : (r?.output ?? JSON.stringify(r)));',
  "const running = (r) =>",
  '  typeof r === "string"',
  "    ? /Process running with session ID (\\d+)/.exec(r)?.[1]",
  "    : r?.exit_code == null ? r?.session_id : undefined;",
];
function scriptOf(step: Step, tool: string, input: Record<string, unknown>): string {
  const wait = (step.timeout ?? 600) * 1000;
  const pragma = `// @exec: ${JSON.stringify({ yield_time_ms: wait })}`;
  const name = tool.replaceAll(/\W/g, "_");
  if (tool !== "exec_command")
    return [pragma, `const r = await tools.${name}(${JSON.stringify(input)});`, scriptHelpers[0]]
      .concat("text(said(r));")
      .join("\n");
  return [
    pragma,
    ...scriptHelpers,
    `let r = await tools.exec_command(${JSON.stringify(input)});`,
    "let out = said(r);",
    "for (let id = running(r); id != null; id = running(r)) {",
    '  r = await tools.write_stdin({ session_id: Number(id), chars: "", yield_time_ms: 30000 });',
    "  out += said(r);",
    "}",
    "text(out);",
  ].join("\n");
}
function scripted(next: Next, names: string[], tools: Tool[]): Answer | undefined {
  const { step, values } = next;
  const wanted = step.bash === undefined ? [step.tool ?? ""] : shells;
  const runner = tools.find(({ name, kind }) => name === "exec" && kind === "custom");
  if (!runner || offered(tools, ...wanted)) return;
  const input: Record<string, unknown> = { ...(filled(step.input ?? {}, names, values) as object) };
  if (step.bash !== undefined) {
    input.cmd = filled(step.bash, names, values);
    input.yield_time_ms = 30000;
    if (step.pty !== undefined) input.tty = step.pty;
  }
  const tool = step.bash === undefined ? (step.tool ?? "") : "exec_command";
  return { call: { name: runner.name, input: { input: scriptOf(step, tool, input) } } };
}

const runningCell = /^Script running with cell ID ([\w:.-]+)/;
export function waitOf(messages: Message[], tools: Tool[]): [Answer, string] | undefined {
  if (!offered(tools, "wait")) return;
  const ids = new Set(messages.findLast(spoke)?.calls ?? []);
  for (const { id, text } of heardIn(messages).flatMap(({ results }) => results)) {
    const cell = runningCell.exec(text.trimStart())?.[1];
    const made = calledAs(id) ?? waitedAs(id);
    if (!cell || !made || !ids.has(id)) continue;
    const input = { cell_id: cell, yield_time_ms: 30000 };
    return [{ call: { name: "wait", input, waits: true } }, markOf(made)];
  }
}

export function answerOf(next: Next, names: string[], tools: Tool[]): Answer {
  const { number, step, values } = next;
  if (step.fail !== undefined) return { fail: step.fail };
  if (step.say !== undefined)
    return { text: `${filled(step.say, names, values)}\n[step ${markOf(next)}]` };
  const script = scripted(next, names, tools);
  if (script) return script;
  const tool =
    step.bash === undefined
      ? toolFor(tools, step.tool ?? "")
      : toolFor(tools, "bash", "exec_command", "shell", "local_shell");
  const input: Record<string, unknown> = { ...(filled(step.input ?? {}, names, values) as object) };
  if (step.bash !== undefined) {
    const command = filled(step.bash, names, values);
    const many =
      tool.kind === "local_shell" ||
      (tool.properties.command as { type?: string } | undefined)?.type === "array";
    if (many) input.command = ["bash", "-lc", command];
    else input["cmd" in tool.properties ? "cmd" : "command"] = command;
    if (step.timeout !== undefined && tool.kind !== undefined) {
      if ("timeout_ms" in tool.properties || tool.kind === "local_shell")
        input.timeout_ms = step.timeout * 1000;
    } else if (step.timeout !== undefined)
      input.timeout = tool.name === "Bash" ? step.timeout * 1000 : step.timeout;
    if (step.pty !== undefined && "pty" in tool.properties) input.pty = step.pty;
    if (step.pty !== undefined && "tty" in tool.properties) input.tty = step.pty;
  }
  if ("i" in tool.properties && input.i === undefined) input.i = `Step ${number}`;
  return { call: { name: tool.name, input } };
}

const summaries = [
  "Write a handoff document for another instance of yourself.",
  "Summarize user",
  "CONTEXT CHECKPOINT COMPACTION",
];
export const summaryOf = ({ messages }: Asked, list: Step[]) =>
  `The session so far: the task, what was done and what is still open.\n${placeMark(placeIn(list, messages))}`;
export function asideOf(asked: Asked, list: Step[]): string | undefined {
  const { system, messages, tools } = asked;
  const words = [system, ...heardIn(messages).map(({ text }) => text)].join("\n");
  if (summaries.some((each) => words.includes(each))) return summaryOf(asked, list);
  if (words.includes("Compress into one routing hint")) return "";
  if (words.includes("<btw>")) return "PROCEEDING";
  if (tools.length === 0) return "A scripted agent";
}

let made = 0;
const unique = () => `${Date.now().toString(36)}${(made++).toString(36)}`;
type Event = Record<string, unknown> & { type: string };
const usageOf = (output: number) => ({
  input_tokens: 1000,
  cache_creation_input_tokens: 0,
  cache_read_input_tokens: 0,
  output_tokens: output,
});
function headOfAnthropic(model: string): Event[] {
  const message = {
    ...{ id: `msg_${unique()}`, type: "message", role: "assistant", model, content: [] },
    ...{ stop_reason: null, stop_sequence: null, usage: usageOf(1) },
  };
  return [{ type: "message_start", message }];
}
function restOfAnthropic({ text, call }: Answer, mark: string): Event[] {
  const [block, delta] = call
    ? [
        { type: "tool_use", id: `step_${mark}_${unique()}`, name: call.name, input: {} },
        { type: "input_json_delta", partial_json: JSON.stringify(call.input) },
      ]
    : [
        { type: "text", text: "" },
        { type: "text_delta", text: text ?? "" },
      ];
  const stop_reason = call ? "tool_use" : "end_turn";
  return [
    { type: "content_block_start", index: 0, content_block: block },
    { type: "content_block_delta", index: 0, delta },
    { type: "content_block_stop", index: 0 },
    { type: "message_delta", delta: { stop_reason, stop_sequence: null }, usage: usageOf(16) },
    { type: "message_stop" },
  ];
}

function headOfOpenAI(model: string, id: string): Event[] {
  const response = { id, object: "response", model, status: "in_progress", output: [] };
  return [{ type: "response.created", response }];
}
function itemOf({ text, call }: Answer, mark: string, tools: Tool[]): Record<string, unknown> {
  const id = unique();
  if (!call) {
    const content = [{ type: "output_text", text: text ?? "", annotations: [] }];
    return { type: "message", id: `msg_${id}`, role: "assistant", status: "completed", content };
  }
  const call_id = `${call.waits ? "cell" : "step"}_${mark}_${id}`;
  const tool = tools.find(({ name }) => name === call.name);
  const input = call.input as Record<string, unknown>;
  if (tool?.kind === "local_shell") {
    const action = { type: "exec", command: input.command, timeout_ms: input.timeout_ms ?? null };
    return { type: "local_shell_call", id: `lsh_${id}`, call_id, status: "completed", action };
  }
  if (tool?.kind === "custom") {
    const words = typeof input.input === "string" ? input.input : JSON.stringify(input);
    return { type: "custom_tool_call", id: `ctc_${id}`, call_id, name: call.name, input: words };
  }
  return {
    type: "function_call",
    id: `fc_${id}`,
    call_id,
    name: call.name,
    arguments: JSON.stringify(input),
    status: "completed",
    ...(tool?.namespace && tool.namespace !== "functions" ? { namespace: tool.namespace } : {}),
  };
}
function restOfOpenAI(answer: Answer, mark: string, asked: Asked, id: string): Event[] {
  const item = itemOf(answer, mark, asked.tools);
  const added =
    item.type === "message"
      ? [
          { type: "response.output_item.added", output_index: 0, item: { ...item, content: [] } },
          {
            ...{ type: "response.output_text.delta", item_id: item.id, output_index: 0 },
            ...{ content_index: 0, delta: answer.text ?? "" },
          },
        ]
      : [{ type: "response.output_item.added", output_index: 0, item }];
  const usage = {
    ...{ input_tokens: 1000, input_tokens_details: { cached_tokens: 0 } },
    ...{ output_tokens: 16, output_tokens_details: { reasoning_tokens: 0 }, total_tokens: 1016 },
  };
  const response = {
    id,
    object: "response",
    model: asked.model,
    status: "completed",
    output: [item],
    usage,
  };
  return [
    ...added,
    { type: "response.output_item.done", output_index: 0, item },
    { type: "response.completed", response },
  ];
}

function streamed(
  head: Event[],
  rest: Event[],
  pause: number,
  left: AbortSignal,
  ping: Event = { type: "ping" }
): Response {
  const encoder = new TextEncoder();
  const words = (event: Event) =>
    encoder.encode(`event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`);
  const until = Date.now() + pause * 1000;
  const body = new ReadableStream<Uint8Array>({
    async start(stream) {
      for (const event of head) stream.enqueue(words(event));
      while (Date.now() < until && !left.aborted) {
        await Bun.sleep(Math.min(5000, until - Date.now()));
        if (!left.aborted) stream.enqueue(words(ping));
      }
      if (left.aborted) return;
      for (const event of rest) stream.enqueue(words(event));
      stream.close();
    },
  });
  return new Response(body, { headers: { "content-type": "text/event-stream; charset=utf-8" } });
}

const nothingLeft = "The list has no further step.";

export function serve(listen: { hostname: string; port: number }, steps: string, log: string) {
  return Bun.serve({
    ...listen,
    idleTimeout: 0,
    async fetch(request, server) {
      const { pathname } = new URL(request.url);
      if (request.method !== "POST") return Response.json({ data: [] });
      const openAI = /\/responses(\/compact)?$/.exec(pathname);
      if (!openAI && !pathname.endsWith("/v1/messages"))
        return Response.json({ input_tokens: 1000 });
      const body = await request.text();
      const asked = openAI ? askedOfOpenAI(body) : askedOfAnthropic(body);
      const who = whoIs(asked.system);
      let list: [string, Step[]] | undefined;
      let answer: Answer = { text: nothingLeft };
      let mark = "";
      let pause = 0;
      const line: Record<string, unknown> = {
        at: Date.now() / 1000,
        ...who,
        from: server.requestIP(request)?.address ?? "",
        conversation: createHash("sha256")
          .update(asked.messages[0]?.text ?? "")
          .digest("hex")
          .slice(0, 12),
        messages: asked.messages.length,
        heard: heardIn(asked.messages).flatMap(({ text, results }) => [
          ...results.map((each) => each.text),
          ...(text === "" ? [] : [text]),
        ]),
        aside: false,
        step: null,
      };
      try {
        list = listFor(stepsIn(readFileSync(steps, "utf8")), who);
        line.list = list?.[0] ?? null;
        const aside = openAI?.[1]
          ? summaryOf(asked, list?.[1] ?? [])
          : asideOf(asked, list?.[1] ?? []);
        line.aside = aside !== undefined;
        const waits = aside === undefined ? waitOf(asked.messages, asked.tools) : undefined;
        const next =
          aside === undefined && !waits && list ? nextOf(list[1], asked.messages) : undefined;
        if (aside !== undefined) answer = { text: aside };
        else if (!list) throw new Error(`there is no list for ${who.slot || who.role || "anyone"}`);
        else if (waits) [answer, mark] = waits;
        else if (next) {
          next.values.set("ISSUE", who.issue);
          answer = answerOf(next, [...namesIn(list[1]), "ISSUE"], asked.tools);
          mark = markOf(next);
          pause = next.step.pause ?? 0;
          line.step = next.number;
        }
      } catch (error) {
        line.wrong = (error as Error).message;
        answer = { text: `The scripted model cannot answer: ${line.wrong}` };
      }
      appendFileSync(log, `${JSON.stringify(line)}\n`);
      if (answer.fail !== undefined) {
        await Bun.sleep(pause * 1000);
        if (openAI) {
          const error = { type: "server_error", message: "the list says that this call fails" };
          return Response.json({ error }, { status: answer.fail });
        }
        const error = { type: "overloaded_error", message: "the list says that this call fails" };
        return Response.json({ type: "error", error }, { status: answer.fail });
      }
      if (openAI?.[1]) {
        const content = [{ type: "input_text", text: answer.text ?? "" }];
        return Response.json({ output: [{ type: "message", role: "user", content }] });
      }
      if (openAI) {
        const id = `resp_${unique()}`;
        const ping = { type: "response.in_progress", response: { id, status: "in_progress" } };
        const head = headOfOpenAI(asked.model, id);
        return streamed(head, restOfOpenAI(answer, mark, asked, id), pause, request.signal, ping);
      }
      const head = headOfAnthropic(asked.model);
      return streamed(head, restOfAnthropic(answer, mark), pause, request.signal);
    },
  });
}

if (import.meta.main) {
  const { values } = parseArgs({
    options: {
      listen: { type: "string" },
      steps: { type: "string" },
      log: { type: "string" },
      check: { type: "string" },
    },
  });
  if (values.check) {
    stepsIn(readFileSync(values.check, "utf8"));
    console.log(`ok ${values.check}`);
  } else {
    const [, hostname, port] = /^(.+):(\d+)$/.exec(values.listen ?? "") ?? [];
    if (!hostname || !values.steps || !values.log) {
      console.error(usage);
      process.exit(2);
    }
    stepsIn(readFileSync(values.steps, "utf8"));
    const server = serve({ hostname, port: Number(port) }, values.steps, values.log);
    console.log(`listens on ${server.hostname}:${server.port}`);
  }
}

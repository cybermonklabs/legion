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
export type Tool = { name: string; properties: Record<string, unknown> };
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

export type Who = { slot: string; role: string; issue: string };
export function whoIs(system: string, heard = ""): Who {
  const token = /`notifications\.role\.(legion-[^`]+)`/.exec(system)?.[1] ?? "";
  const [, issue = "", slot = ""] =
    /^legion-.+?-([a-z][a-z0-9]*-\d+)-(.+)$/.exec(token) ??
    (token.endsWith("-controller") ? ["", "", "controller"] : []);
  const title =
    /^# (?:Root |Child )?(architect|controller|implementer|merger|planner|reviewer|tester)$/im.exec(
      system
    )?.[1] ?? "";
  const [, owned = "", worked = ""] =
    /\b([A-Z][A-Z0-9]*-\d+) is yours\b|\bWork on task \S+ of ([A-Z][A-Z0-9]*-\d+) as\b/.exec(
      heard
    ) ?? [];
  return { slot, role: title.toLowerCase(), issue: issue.toUpperCase() || owned || worked };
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

export type Answer = { text?: string; call?: { name: string; input: object }; fail?: number };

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
function toolFor(tools: Tool[], ...wanted: string[]): Tool {
  for (const want of wanted)
    for (const fits of [
      (name: string) => name === want,
      (name: string) => bare(name) === bare(want),
      (name: string) => name.endsWith(`__${want}`),
    ]) {
      const found = tools.find(({ name }) => fits(name));
      if (found) return found;
    }
  const offered = tools.map(({ name }) => name).join(", ");
  throw new Error(`the request offers no tool ${wanted[0]}, only ${offered}`);
}

export function answerOf(next: Next, names: string[], tools: Tool[]): Answer {
  const { number, step, values } = next;
  if (step.fail !== undefined) return { fail: step.fail };
  if (step.say !== undefined)
    return { text: `${filled(step.say, names, values)}\n[step ${markOf(next)}]` };
  const tool =
    step.bash === undefined
      ? toolFor(tools, step.tool ?? "")
      : toolFor(tools, "bash", "exec_command");
  const input: Record<string, unknown> = { ...(filled(step.input ?? {}, names, values) as object) };
  if (step.bash !== undefined) {
    input["cmd" in tool.properties ? "cmd" : "command"] = filled(step.bash, names, values);
    if (step.timeout !== undefined)
      input.timeout = tool.name === "Bash" ? step.timeout * 1000 : step.timeout;
    if (step.pty !== undefined && "pty" in tool.properties) input.pty = step.pty;
  }
  if ("i" in tool.properties && input.i === undefined) input.i = `Step ${number}`;
  return { call: { name: tool.name, input } };
}

const summaries = ["Write a handoff document for another instance of yourself.", "Summarize user"];
export function asideOf({ system, messages, tools }: Asked, list: Step[]): string | undefined {
  const words = [system, ...heardIn(messages).map(({ text }) => text)].join("\n");
  if (summaries.some((each) => words.includes(each)))
    return `The session so far: the task, what was done and what is still open.\n${placeMark(placeIn(list, messages))}`;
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

function streamed(head: Event[], rest: Event[], pause: number, left: AbortSignal): Response {
  const encoder = new TextEncoder();
  const words = (event: Event) =>
    encoder.encode(`event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`);
  const until = Date.now() + pause * 1000;
  const body = new ReadableStream<Uint8Array>({
    async start(stream) {
      for (const event of head) stream.enqueue(words(event));
      while (Date.now() < until && !left.aborted) {
        await Bun.sleep(Math.min(5000, until - Date.now()));
        if (!left.aborted) stream.enqueue(words({ type: "ping" }));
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
      if (!pathname.endsWith("/v1/messages")) return Response.json({ input_tokens: 1000 });
      const body = await request.text();
      const asked = askedOfAnthropic(body);
      const who = whoIs(
        asked.system,
        textOf(asked.messages.filter(({ from }) => from === "outside"))
      );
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
        const aside = asideOf(asked, list?.[1] ?? []);
        line.aside = aside !== undefined;
        const next = aside === undefined && list ? nextOf(list[1], asked.messages) : undefined;
        if (aside !== undefined) answer = { text: aside };
        else if (!list) throw new Error(`there is no list for ${who.slot || who.role || "anyone"}`);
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
        const error = { type: "overloaded_error", message: "the list says that this call fails" };
        return Response.json({ type: "error", error }, { status: answer.fail });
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

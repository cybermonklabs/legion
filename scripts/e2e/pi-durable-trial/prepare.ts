import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  ANSWER_MESSAGE,
  ANSWER_SESSION,
  AnswerLoop,
  type Arm,
  OhMyPi,
  type Setting,
} from "./arms.ts";
import { until } from "./machine.ts";
import { fixedPlan, WORKLOADS } from "./plan.ts";
import { argument, type Json, now, optionalArgument, post } from "./server.ts";

const HERE = import.meta.dirname;

/** The SHA-256 of a file. */
export function sha256(file: string): string {
  return createHash("sha256").update(readFileSync(file)).digest("hex");
}

function filesBelow(directory: string): string[] {
  return readdirSync(directory, { recursive: true, withFileTypes: true })
    .filter((entry) => entry.isFile())
    .map((entry) => join(entry.parentPath, entry.name))
    .sort();
}

/** The hash of every input of a workload, by the file's path below the trial's inputs. */
export function inputHashes(inputs: string, workload: string): Record<string, string> {
  const own = filesBelow(inputs).filter((file) => {
    const [first, ...rest] = file.slice(inputs.length + 1).split("/");
    return rest.length === 0 || first === workload;
  });
  return Object.fromEntries(own.map((file) => [file.slice(inputs.length + 1), sha256(file)]));
}

/** Every line that the relay recorded about one run. */
export async function relayLines(setting: Setting, id: string): Promise<Json[]> {
  const relay = (await setting.machines.control.file("relay/log.jsonl")) ?? "";
  return relay
    .split("\n")
    .filter((line) => line.includes(`"run":"${id}"`))
    .map((line) => JSON.parse(line) as Json);
}

/**
 * Starts the servers of a run's tools on the sandbox machine. An issue has one server, which holds its files. An
 * answer has one for each copy of the program, so that each copy's writes carry its name.
 */
export async function startTools(
  setting: Setting,
  id: string,
  workload: string
): Promise<Record<"a" | "b", string>> {
  const { machines, services, key, model, answerTrial, legion, gh } = setting;
  const { sandbox } = machines;
  const bind = sandbox.address === "127.0.0.1" ? "127.0.0.1" : "0.0.0.0";
  const destination = `${services.destination}/runs/${id}`;
  const flags = (values: Record<string, string>) =>
    Object.entries(values).flatMap(([name, value]) => [`--${name}`, value]);
  if (workload !== "answer") {
    await sandbox.start(`tools-${id}`, [
      ...[process.execPath, join(HERE, "tool-server.ts")],
      ...flags({
        host: bind,
        port: "0",
        "port-file": "port",
        key,
        log: "log.jsonl",
        workload: `../inputs/${workload}`,
        workspace: "issue",
        destination,
        "legion-tools": "../inputs/legion-tools.json",
      }),
    ]);
    const url = await sandbox.listening(`tools-${id}`, key);
    return { a: url, b: url };
  }
  const question = readFileSync(join(setting.inputs, "answer", "question"), "utf8");
  const start = async (copy: string) => {
    await sandbox.start(`tools-${copy}-${id}`, [
      ...[answerTrial, "tools"],
      ...flags({
        listen: `${bind}:0`,
        "port-file": "port",
        key,
        dir: "state",
        message: ANSWER_MESSAGE,
        "model-url": `${services.relay}/runs/${id}/tools`,
        model,
        destination: `${destination}/copies/${copy}`,
        legion,
        gh,
        question,
        session: ANSWER_SESSION,
        issue: "LEGION-9",
        role: "tester",
      }),
    ]);
    return sandbox.listening(`tools-${copy}-${id}`, key);
  };
  return { a: await start("a"), b: await start("b") };
}

/** Stops the servers of a run's tools. */
export async function stopTools(setting: Setting, id: string): Promise<void> {
  const { sandbox } = setting.machines;
  await Promise.all(
    [`tools-${id}`, `tools-a-${id}`, `tools-b-${id}`].map((name) => sandbox.kill(name))
  );
}

async function lastRequest(setting: Setting, id: string, arm: Arm, answer: Json): Promise<Json> {
  await arm.start();
  const script = { copy: "a", answers: [answer], whole: true };
  await post(`${setting.services.relay}/control/${id}/script`, script);
  await arm.send(false);
  await until("the scripted answer", 120, () => arm.ended());
  await arm.stop();
  const last = (await relayLines(setting, id)).filter((line) => line["event"] === "request").at(-1);
  if (last === undefined) throw new Error(`${id} made no model call`);
  return last["request"] as Json;
}

/**
 * Runs both of today's programs once on scripted answers, and keeps what they offer the model as inputs: the
 * candidate then gets the same tools, and for the answer the same prompts, as today's program sends.
 */
export async function recordInputs(setting: Setting): Promise<void> {
  const { inputs } = setting;
  const write = (file: string, text: string) => writeFileSync(join(inputs, file), text);
  const keepTools = (file: string, request: Json) => {
    const tools = (request["tools"] as Json[]).map((tool) => ({
      name: tool["name"],
      description: tool["description"],
      parameters: tool["input_schema"],
    }));
    write(file, JSON.stringify(tools, null, 2));
  };
  const worker = "prepare-worker";
  const tools = await startTools(setting, worker, "slug");
  const issue = { id: worker, answer: false, text: "Say hello.", tools, heedsStop: true };
  const issueRun = new OhMyPi(setting, issue);
  keepTools("worker-tools.json", await lastRequest(setting, worker, issueRun, { text: "Hello." }));
  await stopTools(setting, worker);

  const text = readFileSync(join(inputs, "answer", "issue.md"), "utf8").trimEnd();
  const question = {
    id: "prepare-answer",
    answer: true,
    text,
    tools: { a: "", b: "" },
    heedsStop: true,
  };
  const request = await lastRequest(setting, question.id, new AnswerLoop(setting, question), {
    tool: "reply",
    input: { kind: "answered", text: "A scripted answer.", needs: "" },
  });
  keepTools("answer/tools.json", request);
  const texts = (value: unknown) =>
    typeof value === "string"
      ? [value]
      : ((value ?? []) as Json[]).flatMap((block) =>
          block["type"] === "text" ? [String(block["text"])] : []
        );
  const prompt = (request["messages"] as Json[])
    .filter((message) => message["role"] === "user")
    .flatMap((message) => texts(message["content"]))
    .findLast((block) => block.startsWith('[Legion question "'));
  const id = /^\[Legion question "([^"]+)"\]/.exec(prompt ?? "")?.[1];
  if (prompt === undefined || id === undefined)
    throw new Error("the control's prompt names no question");
  write("answer-system-prompt.md", texts(request["system"]).join("\n\n"));
  write("answer/prompt.md", prompt);
  write("answer/question", id);
  write("answer/effort", String((request["output_config"] as Json)["effort"]));
}

function versions(): Json {
  const output = (program: string, ...argv: string[]) =>
    spawnSync(program, argv, { encoding: "utf8" }).stdout.trim();
  const lock = JSON.parse(readFileSync(join(HERE, "package-lock.json"), "utf8")) as {
    readonly packages: Record<string, { readonly version?: string; readonly integrity?: string }>;
  };
  const wanted = /^node_modules\/(@earendil-works|@rivet-dev|@rivetkit|rivetkit)/;
  const packages = Object.entries(lock.packages)
    .filter(([path]) => wanted.test(path) && existsSync(join(HERE, path)))
    .map(([path, { version, integrity }]) => [
      path.slice("node_modules/".length),
      { version, integrity },
    ]);
  const postgres = join(argument("postgres"), "postgres");
  return {
    commit: output("git", "-C", HERE, "rev-parse", "HEAD"),
    image: optionalArgument("image") ?? null,
    node: output(process.execPath, "--version"),
    omp: output(argument("omp"), "--version"),
    rivet: output(argument("rivet"), "--version"),
    postgres: { version: output(postgres, "--version"), sha256: sha256(postgres) },
    packages: Object.fromEntries(packages),
  };
}

async function machineFiles(setting: Setting): Promise<Json> {
  const sources = filesBelow(HERE).filter(
    (file) => file.endsWith(".ts") || file.endsWith("package-lock.json")
  );
  const files = [
    ...[process.execPath, argument("omp"), argument("rivet"), setting.answerTrial, setting.legion],
    ...sources.filter((file) => !file.includes("/node_modules/")),
  ];
  const { control, ...others } = setting.machines;
  const wanted = await control.hashes(files);
  for (const machine of Object.values(others)) {
    const found = await machine.hashes(files);
    const different = files.filter((file) => found[file] !== wanted[file]);
    if (different.length > 0)
      throw new Error(`machine ${machine.name} has another ${different.join(", ")}`);
  }
  return wanted;
}

/**
 * Writes down everything that the runs depend on, before the first of them. Where the evidence already has a
 * manifest, the trial goes on only if nothing has changed since.
 */
export async function writeManifest(setting: Setting, evidence: string): Promise<void> {
  const file = join(evidence, "manifest.json");
  const hosts = await Promise.all(
    Object.values(setting.machines).map(async (machine) => [machine.name, await machine.hostname()])
  );
  const manifest = {
    ...versions(),
    files: await machineFiles(setting),
    hosts: Object.fromEntries(hosts),
    model: setting.model,
    thinking: setting.thinking,
    lateCalls: Number(argument("late")),
    inputs: Object.fromEntries(
      WORKLOADS.map((workload) => [workload, inputHashes(setting.inputs, workload)])
    ),
    plan: fixedPlan(),
  };
  if (!existsSync(file)) {
    writeFileSync(file, JSON.stringify({ recordedAt: now(), ...manifest }, null, 2));
    return;
  }
  const { recordedAt: _, ...before } = JSON.parse(readFileSync(file, "utf8")) as Json;
  const after = JSON.parse(JSON.stringify(manifest)) as Json;
  const changed = Object.keys(after).filter(
    (name) => JSON.stringify(after[name]) !== JSON.stringify(before[name])
  );
  if (changed.length > 0)
    throw new Error(
      `this evidence was started with another ${changed.join(", ")}: start the trial again in an empty directory`
    );
}

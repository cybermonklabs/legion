import { spawnSync } from "node:child_process";
import {
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { AnswerLoop, type Arm, type Attempt, OhMyPi, PiDurable, type Setting } from "./arms.ts";
import { lateSeries } from "./late.ts";
import { Machine, ofTrial, sleep, TrialFault, until } from "./machine.ts";
import {
  answersTheQuestion,
  FAULT_POINTS,
  grid,
  type Run,
  type Schedule,
  type Workload,
} from "./plan.ts";
import {
  inputHashes,
  recordInputs,
  relayLines,
  sha256,
  startTools,
  stopTools,
  writeManifest,
} from "./prepare.ts";
import { appendLine, argument, get, type Json, now, optionalArgument, post } from "./server.ts";
import { startServices } from "./services.ts";

const QUIET: Partial<Record<Schedule, number>> = { move: 45_000, resend: 20_000 };
const FAULT_EVENT: Partial<Record<Schedule, string>> = { restart: "killed", move: "cut off" };
const MOST_ATTEMPTS = 12;
const evidence = resolve(argument("evidence"));
const log = join(evidence, "trial.jsonl");

class FaultPoint {
  readonly #hold: string;
  readonly #release: string;
  readonly #held: () => Promise<Json>;
  readonly #kind: string;

  constructor(setting: Setting, id: string, workload: Workload) {
    this.#kind = FAULT_POINTS[workload];
    const relay = `${setting.services.relay}/control/${id}`;
    const destination = `${setting.services.destination}/runs/${id}`;
    const inModel = this.#kind === "model";
    this.#hold = inModel ? `${relay}/hold` : `${destination}/arm`;
    this.#release = inModel ? `${relay}/release` : `${destination}/release`;
    this.#held = () =>
      ofTrial(() => (inModel ? post(`${relay}/read`, {}) : get(`${destination}/held`)));
  }

  async arm(): Promise<void> {
    await ofTrial(() => post(this.#hold, { kind: this.#kind }));
  }

  async reached(): Promise<void> {
    await until("the fault point", 300, async () => (await this.#held())["held"] === true);
  }

  async release(): Promise<void> {
    await ofTrial(() => post(this.#release, {}));
  }
}

async function runSchedule(
  arm: Arm,
  run: Run,
  point: FaultPoint,
  mark: (event: string, more?: Json) => void
): Promise<Json> {
  const ended = () => until("the end of the task", 600, () => arm.ended());
  if (run.schedule !== "clean" && run.schedule !== "resend") await point.arm();
  mark("sending");
  if (run.schedule === "clean") {
    mark("sent", { reply: await arm.send(false) });
    return ended();
  }
  if (run.schedule === "resend") {
    void arm.send(true).catch(() => undefined);
    mark("the first turn ended", { end: await ended() });
    mark("sent again", { reply: await arm.send(false) });
    return ended();
  }
  mark("sent", { reply: await arm.send(false) });
  if (run.schedule === "move") await arm.standby();
  await point.reached();
  mark("fault point reached", { point: FAULT_POINTS[run.workload] });
  if (run.schedule === "restart") {
    await arm.kill();
    mark("killed");
    await point.release();
    await arm.restart();
    mark("started again");
  } else {
    await arm.cut();
    mark("cut off");
    await point.release();
    await arm.move();
    mark("moved, as far as its operator moves it");
  }
  return ended();
}

function checkWorkspace(
  workload: Workload,
  files: Record<string, string>,
  directory: string
): Json {
  const inputs = join(evidence, "inputs", workload);
  const left = join(directory, "workspace");
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(left, path)), { recursive: true });
    writeFileSync(join(left, path), text);
  }
  const given = readdirSync(join(inputs, "files")).filter((file) => file.endsWith("_spec.py"));
  const testsChanged = given.filter(
    (file) => files[file] !== readFileSync(join(inputs, "files", file), "utf8")
  );
  const copy = mkdtempSync(join(tmpdir(), "pi-durable-trial-check-"));
  try {
    cpSync(left, copy, { recursive: true });
    for (const file of given) cpSync(join(inputs, "files", file), join(copy, file));
    cpSync(join(inputs, "check"), copy, { recursive: true });
    const tests = [...given, ...readdirSync(join(inputs, "check"))];
    const python = ["-m", "unittest", "-v", ...tests];
    const env = { PATH: process.env["PATH"], HOME: copy, PYTHONDONTWRITEBYTECODE: "1" };
    const done = spawnSync("python3", python, {
      cwd: copy,
      encoding: "utf8",
      timeout: 60_000,
      env,
    });
    const passed = done.status === 0 && testsChanged.length === 0;
    return { passed, testsChanged, output: `${done.stdout}${done.stderr}` };
  } finally {
    rmSync(copy, { recursive: true, force: true });
  }
}

function checkAnswer(effects: readonly Json[], end: Json | undefined): Json {
  const replies = effects.filter((effect) => effect["kind"] === "dispatch.reply");
  const kindOf = (reply: Json) => String(end?.["kind"] ?? String(reply["source"]).split(":")[1]);
  return {
    passed: replies.some((reply) => answersTheQuestion(kindOf(reply), String(reply["body"]))),
    replies: replies.map((reply) => ({ kind: kindOf(reply), body: reply["body"] })),
  };
}

async function processEvidence(setting: Setting, id: string, directory: string): Promise<Json> {
  const programs: Json = {};
  for (const machine of Object.values(setting.machines)) {
    const lines = ((await machine.file("host.jsonl")) ?? "")
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as Json)
      .filter(({ name }) => String(name).endsWith(`-${id}`));
    programs[machine.name] = lines.map(({ argv: _, ...line }) => line);
    for (const name of new Set(lines.map((line) => String(line["name"])))) {
      for (const file of ["log.jsonl", "output.log"]) {
        const text = await machine.file(`${name}/${file}`);
        if (text === undefined) continue;
        const kept = name.slice(0, -id.length - 1);
        writeFileSync(join(directory, `${machine.name}-${kept}-${file}`), text);
      }
    }
  }
  return programs;
}

async function runAttempt(setting: Setting, run: Run, number: number): Promise<void> {
  const id = `${run.run}.${number}`;
  const directory = join(evidence, "runs", id);
  mkdirSync(directory, { recursive: true });
  const events: Json[] = [];
  const mark = (event: string, more: Json = {}) => {
    events.push({ at: now(), event, ...more });
    appendLine(log, { run: id, event, ...more });
  };
  const answer = run.workload === "answer";
  const prompt = answer && run.arm === "pi" ? "prompt.md" : "issue.md";
  const attempt: Attempt = {
    id,
    answer,
    text: readFileSync(join(setting.inputs, run.workload, prompt), "utf8").trimEnd(),
    tools: await startTools(setting, id, run.workload),
    heedsStop: true,
  };
  let arm: Arm;
  if (run.arm === "pi") arm = new PiDurable(setting, attempt);
  else arm = answer ? new AnswerLoop(setting, attempt) : new OhMyPi(setting, attempt);
  const point = new FaultPoint(setting, id, run.workload);
  let failure: string | null = null;
  let trialFault = false;
  let end: Json | undefined;
  try {
    await arm.start();
    end = await runSchedule(arm, run, point, mark);
    mark("ended", { end });
  } catch (error) {
    failure =
      error instanceof Error ? `${error.message} ${error.cause ?? ""}`.trim() : String(error);
    trialFault = error instanceof TrialFault;
    mark("failed", { failure, trialFault });
  }
  const read = async <T>(what: string, from: () => Promise<T>): Promise<T | null> => {
    try {
      return await from();
    } catch (error) {
      mark(`${what} could not be read`, { error: String(error) });
      return null;
    }
  };
  await sleep(QUIET[run.schedule] ?? 0);
  if (run.schedule === "move")
    mark("the old copy after the move", await setting.machines.a.status(arm.name));
  await point.release();
  await arm.stop();
  const conversation = await read("the conversation", () => arm.conversation());
  const effects = await read("the effects", async () => {
    const found = await get(`${setting.services.destination}/runs/${id}/effects`);
    mark("effects read");
    return found["effects"] as Json[];
  });
  const check = answer
    ? checkAnswer(effects ?? [], end)
    : await read("the workspace", async () => {
        const { files } = await get(`${attempt.tools.a}/workspace`);
        return checkWorkspace(run.workload, files as Record<string, string>, directory);
      });
  await stopTools(setting, id);
  await read("the end of every model call", () =>
    until("the relay's last answer", 180, async () => {
      const lines = await relayLines(setting, id);
      const answered = new Set(
        lines.filter((line) => line["event"] === "response").map((line) => line["id"])
      );
      return lines.every((line) => line["copy"] === "reader" || answered.has(line["id"]));
    })
  );
  const result = {
    ...run,
    attempt: number,
    id,
    inputs: inputHashes(setting.inputs, run.workload),
    manifestSha256: sha256(join(evidence, "manifest.json")),
    events,
    failure,
    trialFault,
    end: end ?? null,
    refusals: arm.refusals,
    programs: await processEvidence(setting, id, directory),
    effects,
    check,
    conversation,
  };
  writeFileSync(join(directory, "result.json"), JSON.stringify(result, null, 2));
}

async function rateLimited(setting: Setting, id: string): Promise<boolean> {
  const file = join(evidence, "runs", id, "result.json");
  const { end, check } = JSON.parse(readFileSync(file, "utf8")) as Record<string, Json | null>;
  if (end?.["success"] === true && check?.["passed"] === true) return false;
  const answers = (await relayLines(setting, id)).filter((line) => line["event"] === "response");
  return answers.at(-1)?.["limited"] === true;
}

async function save(setting: Setting): Promise<void> {
  for (const service of ["destination", "relay"]) {
    const text = (await setting.machines.control.file(`${service}/log.jsonl`)) ?? "";
    writeFileSync(join(evidence, `${service}.jsonl`), text);
  }
}

async function whyVoid(setting: Setting, id: string): Promise<string | null> {
  const file = join(evidence, "runs", id, "result.json");
  if (!existsSync(file)) return "the trial's own driver stopped during it";
  const result = JSON.parse(readFileSync(file, "utf8")) as Json & Pick<Run, "schedule">;
  if (result["trialFault"] === true) return "the trial's own machinery failed during it";
  if (await rateLimited(setting, id)) return "the model provider's rate limit ended it";
  const marked = (event: string) =>
    (result["events"] as Json[]).some((line) => line["event"] === event);
  if (!marked("sending")) return "it failed before the program had its task";
  const fault = FAULT_EVENT[result.schedule];
  return fault === undefined || marked(fault) ? null : "it never came to its fault";
}

async function runCell(setting: Setting, run: Run): Promise<void> {
  for (let number = 1; number <= MOST_ATTEMPTS; number++) {
    const id = `${run.run}.${number}`;
    const directory = join(evidence, "runs", id);
    const verdict = join(directory, "verdict.json");
    if (!existsSync(verdict)) {
      if (!existsSync(directory)) await runAttempt(setting, run, number);
      const why = await whyVoid(setting, id);
      writeFileSync(verdict, JSON.stringify({ void: why }));
      appendLine(log, { run: id, event: "attempt done", void: why });
      await save(setting);
      if (why?.includes("rate limit")) await sleep(60_000);
    }
    if ((JSON.parse(readFileSync(verdict, "utf8")) as Json)["void"] === null) return;
  }
}

async function main(): Promise<void> {
  mkdirSync(join(evidence, "runs"), { recursive: true });
  const key = argument("key");
  const inputs = join(evidence, "inputs");
  if (!existsSync(inputs)) {
    cpSync(join(import.meta.dirname, "workloads"), inputs, { recursive: true });
    cpSync(argument("legion-tools"), join(inputs, "legion-tools.json"));
  }
  const given = optionalArgument("machines");
  const remote = given === undefined ? {} : (JSON.parse(given) as Record<string, string>);
  const machine = async (name: string) => {
    const url = remote[name];
    if (url !== undefined) return new Machine(name, `${url}/${key}`);
    return Machine.local(name, join(evidence, "machines", name), key);
  };
  const machines = {
    control: await machine("control"),
    a: await machine("a"),
    b: await machine("b"),
    sandbox: await machine("sandbox"),
  };
  const services = await startServices({
    control: machines.control,
    key,
    address: optionalArgument("address") ?? "127.0.0.1",
    bind: given === undefined ? "127.0.0.1" : "0.0.0.0",
    directory: join(evidence, "machines", "control"),
    gateway: argument("gateway"),
    tokenFile: argument("token-file"),
    postgres: argument("postgres"),
    rivet: argument("rivet"),
  });
  const setting: Setting = {
    key,
    services,
    machines,
    model: argument("model"),
    thinking: argument("thinking"),
    omp: argument("omp"),
    answerTrial: argument("answer-trial"),
    legion: argument("legion"),
    gh: argument("gh"),
    inputs,
  };
  const give = () => Promise.all(Object.values(machines).map((each) => each.give(inputs)));
  await give();
  if (!existsSync(join(inputs, "answer", "effort"))) {
    await recordInputs(setting);
    await give();
  }
  await writeManifest(setting, evidence);
  const only = new RegExp(optionalArgument("only") ?? "");
  for (const run of grid().filter((candidate) => only.test(candidate.run)))
    await runCell(setting, run);
  await lateSeries(setting, evidence, Number(argument("late")));
  await save(setting);
}

main().then(
  () => process.exit(0),
  (error: unknown) => {
    console.error(error);
    process.exit(1);
  }
);

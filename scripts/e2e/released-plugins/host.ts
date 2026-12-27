import { type Call, Model } from "./model";
import { type Cleanup, processTree, programs, type Running, stillRunning } from "./programs";

const EXIT_MS = 10_000;

interface Command {
  readonly id: number;
  readonly op: "start" | "state" | "refuse" | "pause" | "kill" | "end";
  readonly calls?: readonly Call[];
  readonly env?: Readonly<Record<string, string>>;
  readonly text?: string;
}

const [kind = "", binary, plugin] = process.argv.slice(2);
if (!(kind in programs) || binary === undefined || plugin === undefined) {
  console.error(`usage: host.ts ${Object.keys(programs).join("|")} <binary> <plugin directory>`);
  process.exit(2);
}

const cleanup: Cleanup = [];
const model = new Model();
cleanup.push(() => model.close());
const program = await programs[kind as keyof typeof programs]({
  binary,
  plugin,
  model: model.base,
  cleanup,
});

let lives = 0;
let running: Running | undefined;
let exited: number | undefined;

function live(): Running {
  if (running === undefined) throw new Error("the program is not running");
  return running;
}

function signalAll(pids: readonly number[], signal: NodeJS.Signals): void {
  for (const pid of pids) {
    try {
      process.kill(pid, signal);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
    }
  }
}

async function gone(tree: readonly number[]): Promise<number[]> {
  const by = Date.now() + EXIT_MS;
  for (;;) {
    const left = stillRunning(tree);
    if (left.length === 0 || Date.now() > by) return left;
    await Bun.sleep(50);
  }
}

async function kill(): Promise<void> {
  const { pid, exited: ended } = live();
  const tree = processTree(pid);
  signalAll(tree, "SIGKILL");
  await ended;
  running = undefined;
  const left = await gone(tree);
  if (left.length > 0) throw new Error(`processes ${left.join(", ")} outlived SIGKILL`);
}

async function end(): Promise<{ left: number }> {
  const { pid, exited: ended } = live();
  const tree = processTree(pid);
  signalAll([pid], "SIGTERM");
  const left = await gone(tree);
  signalAll(left, "SIGKILL");
  await ended;
  running = undefined;
  return { left: left.length };
}

async function run({ op, calls = [], env = {}, text }: Command): Promise<object> {
  switch (op) {
    case "start": {
      if (running !== undefined) throw new Error("the program already runs");
      const resume = lives === 0 ? undefined : await program.session();
      if (lives > 0 && resume === undefined) throw new Error("no session to start again");
      lives += 1;
      model.begin(calls);
      exited = undefined;
      const started = await program.start({ prompt: `Begin life ${lives}.`, resume, env });
      running = started;
      void started.exited.then((code) => {
        if (running === started) exited = code;
      });
      return {};
    }
    case "state":
      return {
        session: (await program.session()) ?? "",
        ready: model.ready,
        exited: exited ?? null,
        results: model.results,
        shown: await program.shown(),
        side_questions: model.sideQuestions,
        turns: model.turns,
        output: program.output(),
      };
    case "refuse":
      if (text === undefined) throw new Error("refuse names no text");
      model.refuse(text);
      return {};
    case "pause":
      signalAll(processTree(live().pid), "SIGSTOP");
      return {};
    case "kill":
      await kill();
      return {};
    case "end":
      return await end();
  }
}

function answer(line: object): void {
  process.stdout.write(`${JSON.stringify(line)}\n`);
}

answer({ id: 0 });
try {
  for await (const line of console) {
    if (line.trim() === "") continue;
    const command = JSON.parse(line) as Command;
    try {
      answer({ id: command.id, ...(await run(command)) });
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      answer({ id: command.id, error: message });
    }
  }
} finally {
  if (running !== undefined) await kill();
  for (const step of cleanup.reverse()) await step();
}
process.exit(0);

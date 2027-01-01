interface FixtureCommandOptions {
  env?: NodeJS.ProcessEnv;
  stdin?: Blob | string;
}

type SpawnCommand = string[] | ({ cmd: string[] } & FixtureCommandOptions);
type SpawnImplementation = (command: SpawnCommand, options?: FixtureCommandOptions) => unknown;

export interface FixtureCommandResult {
  code: number;
  stdout?: string;
  stderr?: string;
}

export type FixtureCommand = (
  args: string[],
  stdin: string,
  env: NodeJS.ProcessEnv
) => FixtureCommandResult | Promise<FixtureCommandResult>;

export function installFixtureCommandSpawn(commands: Readonly<Record<string, FixtureCommand>>) {
  const spawn = Bun.spawn as SpawnImplementation;
  const replacement: SpawnImplementation = (command, options) => {
    const [name, ...args] = Array.isArray(command) ? command : command.cmd;
    if (!Object.hasOwn(commands, name)) return spawn(command, options);
    const handler = commands[name];
    const settings = Array.isArray(command) ? options : command;
    const input = settings?.stdin;
    const reply = Promise.resolve(input instanceof Blob ? input.text() : "").then((stdin) =>
      handler(args, stdin, settings?.env ?? process.env)
    );
    return {
      exited: reply.then(({ code }) => code),
      stdout: replyStream(reply, "stdout"),
      stderr: replyStream(reply, "stderr"),
      kill() {},
    };
  };
  Bun.spawn = replacement as typeof Bun.spawn;
}

function replyStream(reply: Promise<FixtureCommandResult>, field: "stdout" | "stderr") {
  return new ReadableStream<Uint8Array>({
    async start(controller) {
      const text = (await reply)[field];
      if (text) controller.enqueue(Buffer.from(text));
      controller.close();
    },
  });
}

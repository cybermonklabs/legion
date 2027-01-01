type Environment = Record<string, string | undefined>;
export type CommandAnswer = { code?: number; stdout?: string; stderr?: string };
type CommandOptions = { cmd: string[]; env?: Environment; stdin?: Blob | string };

export function installCommandFixture(
  answer: (args: string[], env: Environment, input: string) => CommandAnswer
) {
  Bun.spawn = new Proxy(Bun.spawn, {
    apply(spawn, receiver, args: [CommandOptions | string[], unknown?]) {
      const [options] = args;
      if (Array.isArray(options) || options.cmd[0] === "flock") {
        return Reflect.apply(spawn, receiver, args);
      }
      const input = options.stdin instanceof Blob ? options.stdin.text() : Promise.resolve("");
      const result = input.then((body) => answer(options.cmd, options.env ?? process.env, body));
      const stream = (name: "stdout" | "stderr") =>
        new ReadableStream<Uint8Array>({
          async start(controller) {
            const bytes = (await result)[name];
            if (bytes) controller.enqueue(new TextEncoder().encode(bytes));
            controller.close();
          },
        });
      return {
        stdout: stream("stdout"),
        stderr: stream("stderr"),
        exited: result.then(({ code }) => code ?? 0),
        kill() {},
      };
    },
  });
}

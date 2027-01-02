const [engine = "", schema = ""] = process.argv.slice(2);
(0, eval)(await Bun.file(engine).text());
const { dispatchEngine } = globalThis as unknown as {
  dispatchEngine: {
    install(schemaJSON: string): void;
    ready(): boolean;
    call(requestJSON: string): string;
  };
};
dispatchEngine.install(await Bun.file(schema).text());
while (!dispatchEngine.ready()) await Bun.sleep(0);
const requests = (await Bun.stdin.text()).split("\n").filter(Boolean);
await Bun.write(Bun.stdout, requests.map((line) => `${dispatchEngine.call(line)}\n`).join(""));

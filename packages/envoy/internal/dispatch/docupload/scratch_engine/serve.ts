const [engine = "", schema = ""] = process.argv.slice(2);
(0, eval)(await Bun.file(engine).text());
const { dispatchEngine } = globalThis as any;
dispatchEngine.install(await Bun.file(schema).text());
while (!dispatchEngine.ready()) await Bun.sleep(0);
for await (const line of console) process.stdout.write(`${dispatchEngine.call(line)}\n`);

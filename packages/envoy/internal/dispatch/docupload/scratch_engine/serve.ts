(0, eval)(await Bun.file(process.argv[2] ?? "").text());
const { dispatchEngine } = globalThis as any;
for await (const line of console) {
  if (line.startsWith('{"install":')) {
    dispatchEngine.install(line.slice('{"install":'.length, -1));
    while (!dispatchEngine.ready()) await Bun.sleep(0);
    process.stdout.write('"installed"\n');
  } else process.stdout.write(`${dispatchEngine.call(line)}\n`);
}

import { constants } from "node:os";

if (import.meta.main) {
  const [kept = "", ended = "", cwd = "", ...args] = process.argv.slice(2);
  const input = await Bun.stdin.bytes();
  const newline = input.indexOf(0x0a);
  const end = newline + 1 + Number(new TextDecoder().decode(input.subarray(0, newline)));
  const env = JSON.parse(new TextDecoder().decode(input.subarray(newline + 1, end)));
  const stdin = input.subarray(end);
  const go = await (async () => {
    try {
      return Bun.spawn(["go", ...args], {
        cwd,
        env,
        stdin: stdin.length === 0 ? "ignore" : stdin,
        stdout: "inherit",
        stderr: "pipe",
      });
    } catch (error) {
      const why = `go did not start: ${error instanceof Error ? error.message : String(error)}\n`;
      await Bun.write(kept, why);
      process.stderr.write(why);
      return process.exit(127);
    }
  })();
  const file = Bun.file(kept).writer();
  for await (const chunk of go.stderr) {
    process.stderr.write(chunk);
    file.write(chunk);
  }
  await file.end();
  const status = await go.exited;
  const signal = go.signalCode;
  if (signal === null) process.exit(status);
  await Bun.write(ended, String(signal));
  process.exit(128 + (typeof signal === "number" ? signal : constants.signals[signal]));
}

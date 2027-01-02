const [dir, seconds, tools, ...prompts] = process.argv.slice(2);
const began = Date.now();
const since = () => ((Date.now() - began) / 1000).toFixed(1).padStart(6);
const child = Bun.spawn(
  ["omp", "acp", "--approval-mode", "yolo", "--model", process.env.TRY_MODEL ?? "haiku", "--no-extensions", "--no-skills", "--no-lsp", "--tools", tools!, "--append-system-prompt", process.env.ROLE_TEXT!],
  { cwd: dir, stdin: "pipe", stdout: "pipe", stderr: "ignore" }
);
let next = 0;
const waiting = new Map<number, (value: any) => void>();
const send = (message: object) => {
  child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", ...message })}\n`);
  child.stdin.flush();
};
const ask = (method: string, params: object) => {
  const id = ++next;
  send({ id, method, params });
  return new Promise<any>((done) => waiting.set(id, done));
};
(async () => {
  let rest = "";
  for await (const chunk of child.stdout.pipeThrough(new TextDecoderStream())) {
    rest += chunk;
    const lines = rest.split("\n");
    rest = lines.pop()!;
    for (const line of lines) {
      if (!line.trim()) continue;
      const message = JSON.parse(line);
      if (message.id !== undefined && !message.method) {
        waiting.get(message.id)?.(message.result ?? { error: message.error });
        continue;
      }
      if (message.id !== undefined) {
        send({ id: message.id, error: { code: -32601, message: "no" } });
        continue;
      }
      const update = message.params?.update;
      if (["tool_call", "tool_call_update"].includes(update?.sessionUpdate))
        console.log(since(), update.sessionUpdate, JSON.stringify(update).slice(0, Number(process.env.WIDE ?? 330)));
    }
  }
})();
setTimeout(() => {
  console.log(since(), "the time is over");
  child.kill();
  process.exit(0);
}, Number(seconds) * 1000);
await ask("initialize", { protocolVersion: 1, clientCapabilities: {} });
const { sessionId } = await ask("session/new", { cwd: dir, mcpServers: [] });
console.log(since(), "session", sessionId);
for (const text of prompts) {
  const stop = process.env.CANCEL && text === prompts[0] ? setTimeout(() => { console.log(since(), "cancel"); send({ method: "session/cancel", params: { sessionId } }); }, Number(process.env.CANCEL) * 1000) : undefined;
  const end = await ask("session/prompt", { sessionId, prompt: [{ type: "text", text }] });
  clearTimeout(stop);
  console.log(since(), "the turn ended", JSON.stringify(end).slice(0, 200));
}
await new Promise((done) => setTimeout(done, Number(process.env.LINGER ?? 5) * 1000));
child.kill();
process.exit(0);

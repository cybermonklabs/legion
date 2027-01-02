#!/usr/bin/env bun
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import path from "node:path";
import { LAUNCHER_VERSION, type LauncherAgentIdentity } from "@legion/contracts/launcher";

const [sessionFile, saved] = Bun.argv.slice(2);
if (!sessionFile || !saved) {
  console.error("usage: bun launcher-standin.ts <session id file> <saved directory>");
  process.exit(2);
}

function answer(
  line: string,
  file: string,
  state: string
): LauncherAgentIdentity | { id: string; state: "refused" } {
  const { v, id, kind } = JSON.parse(line) as { v: number; id: string; kind: string };
  if (v !== LAUNCHER_VERSION || kind !== "agent" || !existsSync(file)) {
    return { id, state: "refused" };
  }
  const session = readFileSync(file, "utf8").trim();
  return { id, state: "ok", role: "controller", session, saved: state };
}

const dir = mkdtempSync("/tmp/rig-launcher.");
process.on("exit", () => rmSync(dir, { recursive: true, force: true }));
for (const signal of ["SIGTERM", "SIGINT"] as const) process.on(signal, () => process.exit(0));

const socketPath = path.join(dir, "launcher.sock");
Bun.listen<{ read: string }>({
  unix: socketPath,
  socket: {
    open(socket) {
      socket.data = { read: "" };
    },
    data(socket, chunk) {
      const lines = (socket.data.read + chunk.toString()).split("\n");
      socket.data.read = lines.pop() ?? "";
      for (const line of lines)
        socket.write(`${JSON.stringify(answer(line, sessionFile, saved))}\n`);
    },
  },
});
console.log(`listening on ${socketPath}`);

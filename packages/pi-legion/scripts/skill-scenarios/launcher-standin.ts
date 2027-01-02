#!/usr/bin/env bun
import { mkdtempSync, rmSync } from "node:fs";
import path from "node:path";
import { LAUNCHER_VERSION, type LauncherAgentIdentity } from "@legion/contracts/launcher";

const [session, saved] = Bun.argv.slice(2);
if (!session || !saved) {
  console.error("usage: bun launcher-standin.ts <session> <saved directory>");
  process.exit(2);
}

const agent = { state: "ok", role: "controller", session, saved } as const;

function answer(line: string): LauncherAgentIdentity | { id: string; state: "refused" } {
  const request = JSON.parse(line) as { v: number; id: string; kind: string };
  return request.v === LAUNCHER_VERSION && request.kind === "agent"
    ? { id: request.id, ...agent }
    : { id: request.id, state: "refused" };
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
      for (const line of lines) socket.write(`${JSON.stringify(answer(line))}\n`);
    },
  },
});
console.log(`listening on ${socketPath}`);

import { randomUUID } from "node:crypto";
import { appendFileSync, existsSync, writeFileSync } from "node:fs";
import path from "node:path";
import type { ServerWebSocket } from "bun";
import { z } from "zod";
import type { CommandReply, InputReply, InputRequest } from "./command-client";

const invocation = z.object({ argv: z.array(z.string()) });
const record = z.object({ at: z.iso.datetime(), argv: z.array(z.string()), exit: z.int() });
const inputReply = z.union([z.object({ text: z.string() }), z.object({ error: z.string() })]);

interface Call {
  started?: boolean;
  child?: Bun.Subprocess;
}

const [run, commands] = Bun.argv.slice(2);
if (run === undefined || commands === undefined)
  throw new Error("usage: gh-service.ts RUN COMMANDS");
const token = `/${randomUUID()}`;
const gitPrefix = `${token}/git/`;

// A call may keep state that the next call reads. Only one gh subprocess may change it at a time.
let pending = Promise.resolve();
async function answer(socket: ServerWebSocket<Call>, argv: string[]) {
  if (socket.readyState !== WebSocket.OPEN) return;
  const child = Bun.spawn(
    [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...argv],
    {
      env: { SKILL_SCENARIO_RUN: run },
      stdout: "pipe",
      stderr: "pipe",
      ipc: (message: InputRequest) => {
        socket.send(JSON.stringify(message));
      },
    }
  );
  socket.data.child = child;
  const [stdout, stderr, exit] = await Promise.all([
    child.stdout.text(),
    child.stderr.text(),
    child.exited,
  ]);
  socket.send(JSON.stringify({ stdout, stderr, exit } satisfies CommandReply));
}

// Keep the tester's bare remote and its push hook on the host. Git serves only this repository
// and only its smart HTTP endpoints; the per-run URL also gates the command calls.
async function git(request: Request, url: URL, operation: string) {
  const body = new Uint8Array(await request.arrayBuffer());
  const encoding = request.headers.get("content-encoding");
  const child = Bun.spawn(["git", "http-backend"], {
    env: {
      PATH: process.env.PATH,
      GIT_PROJECT_ROOT: run,
      GIT_HTTP_EXPORT_ALL: "1",
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_CONFIG_GLOBAL: "/dev/null",
      PATH_INFO: `/remote.git/${operation}`,
      REQUEST_METHOD: request.method,
      QUERY_STRING: url.search.slice(1),
      CONTENT_TYPE: request.headers.get("content-type") ?? "",
      CONTENT_LENGTH: String(body.byteLength),
      ...(encoding === null ? {} : { HTTP_CONTENT_ENCODING: encoding }),
      HTTP_GIT_PROTOCOL: request.headers.get("git-protocol") ?? "",
      REMOTE_USER: "git",
    },
    stdin: body,
    stdout: "pipe",
    stderr: "inherit",
  });
  const output = Buffer.from(await new Response(child.stdout).arrayBuffer());
  await child.exited;
  const boundary = output.indexOf("\r\n\r\n");
  if (boundary < 0) return new Response(null, { status: 502 });
  const headers = new Headers();
  let status = 200;
  for (const header of output.toString("utf8", 0, boundary).split("\r\n")) {
    const colon = header.indexOf(":");
    const name = header.slice(0, colon);
    const value = header.slice(colon + 1).trim();
    if (name === "Status") status = Number.parseInt(value, 10);
    else headers.append(name, value);
  }
  return new Response(output.subarray(boundary + 4), { status, headers });
}

const server = Bun.serve<Call>({
  hostname: "127.0.0.1",
  port: 0,
  development: false,
  async fetch(request, server) {
    const url = new URL(request.url);
    if (url.pathname !== token) {
      if (url.pathname.startsWith(gitPrefix)) {
        const operation = url.pathname.slice(gitPrefix.length);
        if (["info/refs", "git-upload-pack", "git-receive-pack"].includes(operation))
          return git(request, url, operation);
      }
      return new Response(null, { status: 404 });
    }
    if (request.method === "POST") {
      const call = record.parse(await request.json());
      appendFileSync(`${run}/calls.jsonl`, `${JSON.stringify({ as: "bun", ...call })}\n`);
      return new Response(null, { status: 204 });
    }
    return server.upgrade(request, { data: {} }) ? undefined : new Response(null, { status: 400 });
  },
  websocket: {
    idleTimeout: 0,
    message(socket, message) {
      try {
        const body: unknown = JSON.parse(String(message));
        if (socket.data.child !== undefined)
          socket.data.child.send(inputReply.parse(body) satisfies InputReply);
        else if (!socket.data.started) {
          const { argv } = invocation.parse(body);
          socket.data.started = true;
          pending = pending
            .then(() => answer(socket, argv))
            .catch((error) => {
              console.error(error);
              socket.close(1011);
            });
        } else socket.close(1008);
      } catch {
        socket.close(1008);
      }
    },
    close(socket) {
      if (socket.data.child?.exitCode === null) socket.data.child.kill();
    },
  },
});

const endpoint = `http://127.0.0.1:${server.port}${token}`;
const remote = `${endpoint}/git`;
const source = await Bun.file(path.join(import.meta.dir, "command-client.ts")).text();
const javascript = new Bun.Transpiler({ loader: "ts" }).transformSync(source);
// Use the real Bun by path; resolving it on PATH would run the recording wrapper again.
const script = `#!${process.execPath}\nconst endpoint = ${JSON.stringify(endpoint)};\n${javascript}`;
for (const command of ["gh", "bun"])
  writeFileSync(`${commands}/${command}`, script, { mode: 0o755 });
if (existsSync(path.join(run, "remote.git")))
  writeFileSync(`${commands}/remote`, `${remote}\n`, { mode: 0o600 });
console.log(`listening on 127.0.0.1:${server.port}`);

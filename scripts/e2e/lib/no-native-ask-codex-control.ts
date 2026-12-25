import { chmod, readFile, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import {
  daemonContract,
  type PluginManifest,
} from "../../../packages/contracts/src/daemon-contract";
import { type Rig, requireCase } from "./no-native-ask-common";

export type Change = { source: string; find: string; replace: string };
export type Control = {
  changes: Change[];
  target: "launcher" | "channel" | "session-hook" | "tool-hook";
};

const entrypoints = {
  launcher: "packages/envoy-client/bin/dispatch.ts",
  channel: "packages/claude-envoy/bin/envoy-channel.ts",
  "session-hook": "packages/claude-envoy/hooks/codex-hook.ts",
  "tool-hook": "packages/claude-envoy/hooks/codex-tool-hook.ts",
};

export async function compileControl(rig: Rig, control: Control, output: string) {
  const remaining = new Set(control.changes);
  const pluginRoot = join(rig.root, "packages/claude-envoy");
  const manifestPath = join(pluginRoot, "package.json");
  let daemonApiVersion: number | undefined;
  const result = await Bun.build({
    entrypoints: [join(rig.root, entrypoints[control.target])],
    target: "bun",
    format: "esm",
    plugins: [
      {
        name: "codex-verification-control",
        setup(build) {
          if (control.target === "channel") {
            build.onLoad({ filter: /[\\/]package\.json$/u }, async ({ path }) => {
              if (path !== manifestPath) return undefined;
              const manifest: PluginManifest = JSON.parse(await readFile(path, "utf8"));
              daemonApiVersion = daemonContract(manifest, pluginRoot);
              requireCase(
                Number.isInteger(daemonApiVersion),
                "MCP control manifest has no legion.daemonApiVersion"
              );
              return {
                loader: "json",
                contents: JSON.stringify({
                  ...manifest,
                  legion: { ...manifest.legion, daemonApiVersion },
                }),
              };
            });
          }
          build.onLoad({ filter: /\.ts$/u }, async ({ path }) => {
            const changes = control.changes.filter(({ source }) => path === join(rig.root, source));
            if (!changes.length) return undefined;
            let contents = await readFile(path, "utf8");
            for (const change of changes) {
              requireCase(
                contents.split(change.find).length === 2,
                `${basename(path)}: expected exactly one gate matching ${change.find}`
              );
              contents = contents.replace(change.find, () => change.replace);
              remaining.delete(change);
            }
            return { contents, loader: "ts" };
          });
        },
      },
    ],
  });
  requireCase(
    result.success && result.outputs.length === 1 && remaining.size === 0,
    `Control did not build from all requested gates: ${result.logs.map(String).join("\n")}`
  );
  const binary = result.outputs[0];
  requireCase(binary, "Control build produced no bundle");
  const contents = await binary.text();
  if (control.target === "channel") {
    requireCase(
      daemonApiVersion !== undefined && contents.includes("daemonApiVersion"),
      "MCP control bundle did not inline the generated legion.daemonApiVersion"
    );
  }
  if (control.target === "launcher") {
    await writeFile(output, `#!${process.execPath}\n${contents.replace(/^#![^\n]*\n/u, "")}`);
    await chmod(output, 0o700);
  } else {
    await writeFile(output, contents);
  }
}

export const relaySource = "packages/envoy-client/src/dispatch-commands/codex-relay.ts";
export const channelSource = "packages/claude-envoy/src/codex/codex-server.ts";
export const checkConfig: Control = {
  target: "launcher",
  changes: [
    {
      source: relaySource,
      find: "reportThread(thread, before && after && actual === cwd, actual);",
      replace: "reportThread(thread, actual === cwd, actual);",
    },
  ],
};

export const secondQueueClient: Control = {
  target: "launcher",
  changes: [
    {
      source: relaySource,
      find: 'const result = await call("thread/queue/add", {',
      replace: "const result = await secondQueueConnection(options.backend, {",
    },
    {
      source: relaySource,
      find: "export async function codexRelay(",
      replace: `async function secondQueueConnection(backend: string, params: CodexObject) {
  const socket = new WebSocket(\`ws+unix://\${backend}:/\`);
  const outcome = Promise.withResolvers<CodexObject>();
  const send = (packet: CodexObject) => socket.send(JSON.stringify(packet));
  const timer = setTimeout(() => outcome.reject(new Error("second queue client timed out")), 15_000);
  socket.onerror = () => outcome.reject(new Error("second queue client disconnected"));
  socket.onopen = () => send({ id: 1, method: "initialize", params: {
    clientInfo: { name: "native-ask-verification", version: "1" }, capabilities: { experimentalApi: true },
  } });
  socket.onmessage = ({ data }) => {
    const reply = codexObject(JSON.parse(String(data)));
    if (!reply || reply.id === undefined) return;
    if (reply.error !== undefined) outcome.reject(new Error(JSON.stringify(reply.error)));
    else if (reply.id === 1) {
      send({ method: "initialized" });
      send({ id: 2, method: "thread/queue/add", params });
    } else if (reply.id === 2) outcome.resolve(codexObject(reply.result) ?? {});
  };
  try {
    return await outcome.promise;
  } finally {
    clearTimeout(timer);
    socket.close();
  }
}

export async function codexRelay(`,
    },
  ],
};

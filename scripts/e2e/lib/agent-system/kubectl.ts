#!/usr/bin/env bun
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { entering } from "./node";
import { run } from "./processes";

const real = process.env.AGENT_SYSTEM_KUBECTL ?? "";
const node = process.env.AGENT_SYSTEM_NODE ?? "";
const argv = process.argv.slice(2);
const valued = new Set([
  "--context",
  "--kubeconfig",
  "--namespace",
  "-n",
  "--container",
  "-c",
  "--request-timeout",
  "--pod-running-timeout",
]);

function parts() {
  const cut = argv.indexOf("--");
  const own = cut < 0 ? argv : argv.slice(0, cut);
  const words: string[] = [];
  const options: Record<string, string> = {};
  for (let at = 0; at < own.length; at++) {
    const word = own[at];
    if (!word.startsWith("-")) words.push(word);
    else if (word.includes("=")) options[word.replace(/=.*/s, "")] = word.replace(/^[^=]*=/, "");
    else if (valued.has(word)) options[word] = own[++at] ?? "";
  }
  return { words, options, command: cut < 0 ? words.slice(2) : argv.slice(cut + 1) };
}

async function podNamed(name: string, namespace: string): Promise<string> {
  const [kind, own] = name.includes("/") ? name.split("/") : ["pod", name];
  if (/^pods?$/.test(kind)) return own;
  const get = async (...words: string[]) =>
    JSON.parse(await run([real, "--namespace", namespace, "get", ...words, "--output", "json"]));
  const { spec } = await get(name);
  const labels = Object.entries(spec.selector.matchLabels).map(([key, text]) => `${key}=${text}`);
  const { items } = await get("pods", "--selector", labels.join(","));
  const [pod] = items
    .filter(
      ({ metadata }: { metadata: { deletionTimestamp?: string } }) => !metadata.deletionTimestamp
    )
    .filter(({ status }: { status: { phase: string } }) => status.phase === "Running");
  if (!pod) throw new Error(`no pod of ${name} runs`);
  return pod.metadata.name;
}

const { words, options, command } = parts();
if (words[0] !== "exec") {
  const child = Bun.spawn([real, ...argv], { stdio: ["inherit", "inherit", "inherit"] });
  process.exit(await child.exited);
}
try {
  const namespace = options["-n"] ?? options["--namespace"] ?? "default";
  const pod = await podNamed(words[1], namespace);
  let entry: {
    main: string;
    held: Record<string, Parameters<typeof entering>[0] & { env: Record<string, string> }>;
  };
  try {
    entry = JSON.parse(readFileSync(join(node, "running", `${namespace}_${pod}.json`), "utf8"));
  } catch {
    throw new Error(`pods "${pod}" not found`);
  }
  const name = options["-c"] ?? options["--container"] ?? entry.main;
  const held = entry.held[name];
  if (!held) throw new Error(`container ${name} of ${pod} does not run`);
  const interactive = argv.some((word) => /^(-[it]+|--stdin|--tty)$/.test(word));
  const child = Bun.spawn(entering(held, command), {
    env: held.env,
    stdio: [interactive ? "inherit" : "ignore", "inherit", "inherit"],
  });
  for (const signal of ["SIGINT", "SIGTERM"] as const) process.on(signal, () => child.kill(signal));
  const code = await child.exited;
  if (code !== 0) console.error(`command terminated with exit code ${code}`);
  process.exit(code ?? 1);
} catch (error) {
  console.error(`Error from server: ${(error as Error).message}`);
  process.exit(1);
}

#!/usr/bin/env bun
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { dirname, resolve } from "node:path";

const usage = `usage: bun run-cli.mjs --stack-json <path> --cli <path> --home <dir> --out <json> -- <dispatch args...>

Runs one built dispatch CLI bundle with the exact isolated child environment of
dispatchCliEnvironment, reading dispatch_token privately from stack.json without
placing credentials in argv, stdout, stderr, or serialized output.`;

const argv = process.argv.slice(2);
if (argv.includes("--help") || argv.includes("-h")) {
  console.log(usage);
  process.exit(0);
}
const sep = argv.indexOf("--");
const flags = sep === -1 ? argv : argv.slice(0, sep);
const cliArgs = sep === -1 ? [] : argv.slice(sep + 1);
const opts = {};
for (let i = 0; i < flags.length; i += 2) {
  const key = flags[i];
  const value = flags[i + 1];
  if (!key?.startsWith("--") || value === undefined) {
    console.error(usage);
    process.exit(2);
  }
  opts[key.slice(2)] = value;
}
for (const name of ["stack-json", "cli", "home", "out"]) {
  if (!opts[name]) {
    console.error(`run-cli.mjs: missing --${name}`);
    process.exit(2);
  }
}
if (cliArgs.length === 0) {
  console.error("run-cli.mjs: require dispatch CLI arguments after --");
  process.exit(2);
}

const stack = JSON.parse(await readFile(resolve(opts["stack-json"]), "utf8"));
const port = stack?.ports?.dispatch;
const token = stack?.dispatch_token;
if (!Number.isInteger(port) || typeof token !== "string" || token.length === 0) {
  console.error("run-cli.mjs: stack.json missing ports.dispatch or dispatch_token");
  process.exit(2);
}
const url = `http://127.0.0.1:${port}`;
const home = resolve(opts.home);
const cli = resolve(opts.cli);
const out = resolve(opts.out);
await rm(home, { recursive: true, force: true });
await mkdir(home, { recursive: true });
await mkdir(dirname(out), { recursive: true });

const childEnv = {
  BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
  PATH: process.env.PATH ?? "/usr/local/bin:/usr/bin:/bin",
  HOME: home,
  DISPATCH_STATE_DIR: home,
  DISPATCH_HOST: "omp",
  DISPATCH_SESSION_ID: "caller-proof",
  DISPATCH_URL: url,
  DISPATCH_TOKEN: token,
  DISPATCH_PUBLIC_URL: "https://caller-proof.invalid",
};

const child = Bun.spawn([process.execPath, cli, ...cliArgs], {
  cwd: home,
  env: childEnv,
  stdin: "ignore",
  stdout: "pipe",
  stderr: "pipe",
});
const [stdout, stderr, code] = await Promise.all([
  new Response(child.stdout).text(),
  new Response(child.stderr).text(),
  child.exited,
]);

const record = {
  argv: [process.execPath, cli, ...cliArgs],
  code,
  stdout,
  stderr,
  environment: {
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: childEnv.BUN_RUNTIME_TRANSPILER_CACHE_PATH,
    HOME: home,
    DISPATCH_STATE_DIR: home,
    DISPATCH_HOST: childEnv.DISPATCH_HOST,
    DISPATCH_SESSION_ID: childEnv.DISPATCH_SESSION_ID,
    DISPATCH_URL: url,
    DISPATCH_PUBLIC_URL: childEnv.DISPATCH_PUBLIC_URL,
    DISPATCH_TOKEN: "withheld",
  },
};
await writeFile(out, JSON.stringify(record, null, 2) + "\n", "utf8");
await writeFile(`${out}.stdout`, stdout, "utf8");
await writeFile(`${out}.stderr`, stderr, "utf8");

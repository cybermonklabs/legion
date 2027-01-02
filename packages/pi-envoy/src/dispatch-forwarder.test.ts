import { afterAll, expect, test } from "bun:test";
import {
  chmodSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";

const forwarder = readFileSync(path.resolve(import.meta.dir, "..", "bin", "dispatch"), "utf8");
const roots: string[] = [];
afterAll(() => {
  for (const root of roots) rmSync(root, { recursive: true, force: true });
});

const fake = (name: string) =>
  `#!/bin/sh\necho "ran ${name}"\nfor arg do printf '<%s>\\n' "$arg"; done\ncat\necho "to stderr" >&2\nexit 7\n`;

function tree(files: Record<string, string>): string {
  const root = mkdtempSync(path.join(tmpdir(), "dispatch-forwarder-"));
  roots.push(root);
  for (const [name, body] of Object.entries(files)) {
    const file = path.join(root, name);
    mkdirSync(path.dirname(file), { recursive: true });
    writeFileSync(file, body);
    chmodSync(file, 0o755);
  }
  return root;
}

function run(file: string, args: string[] = [], stdin = "") {
  const result = Bun.spawnSync(["/bin/sh", "-c", 'exec "$0" "$@"', file, ...args], {
    stdin: Buffer.from(stdin),
    timeout: 3000,
    env: { PATH: process.env.PATH ?? "" },
  });
  return {
    exit: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

const passedThrough = (name: string) => ({
  exit: 7,
  stdout: `ran ${name}\n<--help>\n<two words>\n<>\ninput line\n`,
  stderr: "to stderr\n",
});

test.each([
  ["an npm install", "node_modules/@sjawhar"],
  ["the worker image", "opt/legion"],
])(
  "in %s, a sibling pi-dispatch runs with the same arguments, input, output and exit status",
  (_, dir) => {
    const root = tree({
      [`${dir}/pi-envoy/bin/dispatch`]: forwarder,
      [`${dir}/pi-dispatch/bin/dispatch`]: fake("sibling"),
      [`${dir}/pi-dispatch/dist/dispatch.js`]: "",
    });
    expect(
      run(
        path.join(root, dir, "pi-envoy/bin/dispatch"),
        ["--help", "two words", ""],
        "input line\n"
      )
    ).toEqual(passedThrough("sibling"));
  }
);

test("in a repository checkout, plugins/pi-dispatch runs", () => {
  const root = tree({
    "repo/packages/pi-envoy/bin/dispatch": forwarder,
    "repo/plugins/pi-dispatch/bin/dispatch": fake("checkout"),
    "repo/plugins/pi-dispatch/dist/dispatch.js": "",
  });
  expect(
    run(
      path.join(root, "repo/packages/pi-envoy/bin/dispatch"),
      ["--help", "two words", ""],
      "input line\n"
    )
  ).toEqual(passedThrough("checkout"));
});

test("through an omp plugin link, the pi-dispatch beside the link runs, not the checkout's", () => {
  const root = tree({
    "repo/packages/pi-envoy/bin/dispatch": forwarder,
    "repo/plugins/pi-dispatch/bin/dispatch": fake("checkout"),
    "repo/plugins/pi-dispatch/dist/dispatch.js": "",
    "plugins/node_modules/@sjawhar/pi-dispatch/bin/dispatch": fake("beside the link"),
    "plugins/node_modules/@sjawhar/pi-dispatch/dist/dispatch.js": "",
  });
  symlinkSync(
    path.join(root, "repo/packages/pi-envoy"),
    path.join(root, "plugins/node_modules/@sjawhar/pi-envoy"),
    "dir"
  );
  expect(run(path.join(root, "plugins/node_modules/@sjawhar/pi-envoy/bin/dispatch")).stdout).toBe(
    "ran beside the link\n"
  );
});

test("through an omp plugin link with no sibling, the checkout's pi-dispatch runs", () => {
  const root = tree({
    "repo/packages/pi-envoy/bin/dispatch": forwarder,
    "repo/plugins/pi-dispatch/bin/dispatch": fake("checkout"),
    "repo/plugins/pi-dispatch/dist/dispatch.js": "",
  });
  mkdirSync(path.join(root, "plugins/node_modules/@sjawhar"), { recursive: true });
  symlinkSync(
    path.join(root, "repo/packages/pi-envoy"),
    path.join(root, "plugins/node_modules/@sjawhar/pi-envoy"),
    "dir"
  );
  expect(run(path.join(root, "plugins/node_modules/@sjawhar/pi-envoy/bin/dispatch")).stdout).toBe(
    "ran checkout\n"
  );
});

test("through a plugins directory that links pi-envoy and pi-dispatch from unrelated directories, the pi-dispatch beside the link runs", () => {
  const root = tree({
    "a/pi-envoy/bin/dispatch": forwarder,
    "b/pi-dispatch/bin/dispatch": fake("linked"),
    "b/pi-dispatch/dist/dispatch.js": "",
  });
  const plugins = path.join(root, "plugins/node_modules/@sjawhar");
  mkdirSync(plugins, { recursive: true });
  symlinkSync(path.join(root, "a/pi-envoy"), path.join(plugins, "pi-envoy"), "dir");
  symlinkSync(path.join(root, "b/pi-dispatch"), path.join(plugins, "pi-dispatch"), "dir");
  expect(run(path.join(plugins, "pi-envoy/bin/dispatch")).stdout).toBe("ran linked\n");
});

test("through a relative symlink to the script, the plugin's sibling runs", () => {
  const root = tree({
    "node_modules/@sjawhar/pi-envoy/bin/dispatch": forwarder,
    "node_modules/@sjawhar/pi-dispatch/bin/dispatch": fake("sibling"),
    "node_modules/@sjawhar/pi-dispatch/dist/dispatch.js": "",
  });
  mkdirSync(path.join(root, "shims"));
  symlinkSync("../node_modules/@sjawhar/pi-envoy/bin/dispatch", path.join(root, "shims/dispatch"));
  expect(run(path.join(root, "shims/dispatch")).stdout).toBe("ran sibling\n");
});

test("an unpacked pi-envoy outside packages/ does not try the checkout candidate", () => {
  const root = tree({
    "unpacked/pi-envoy/bin/dispatch": forwarder,
    "plugins/pi-dispatch/bin/dispatch": fake("checkout candidate"),
    "plugins/pi-dispatch/dist/dispatch.js": "",
  });
  const result = run(path.join(root, "unpacked/pi-envoy/bin/dispatch"));
  expect(result.exit).toBe(127);
  expect(result.stderr).toContain("@sjawhar/pi-dispatch");
});

test.each([
  ["no pi-dispatch", {}],
  ["a pi-dispatch whose bin/dispatch is not executable", { "x/pi-dispatch/bin/dispatch": "" }],
])("with %s beside it, it exits 127 with one line naming @sjawhar/pi-dispatch", (_, extra) => {
  const root = tree({ "x/pi-envoy/bin/dispatch": forwarder, ...extra });
  if ("x/pi-dispatch/bin/dispatch" in extra)
    chmodSync(path.join(root, "x/pi-dispatch/bin/dispatch"), 0o644);
  const result = run(path.join(root, "x/pi-envoy/bin/dispatch"), ["--help"]);
  expect({
    exit: result.exit,
    stdout: result.stdout,
    lines: result.stderr.trimEnd().split("\n").length,
  }).toEqual({
    exit: 127,
    stdout: "",
    lines: 1,
  });
  expect(result.stderr).toContain("@sjawhar/pi-dispatch");
  expect(result.stderr).toContain("omp plugin install @sjawhar/pi-dispatch");
});

test("the working sibling beside a profile link wins over an unbuilt physical sibling", () => {
  const root = tree({
    "repo/pi-envoy/bin/dispatch": forwarder,
    "repo/pi-dispatch/bin/dispatch": fake("unbuilt"),
    "profile/pi-dispatch/bin/dispatch": fake("installed"),
    "profile/pi-dispatch/dist/dispatch.js": "",
  });
  symlinkSync(path.join(root, "repo/pi-envoy"), path.join(root, "profile/pi-envoy"), "dir");
  expect(run(path.join(root, "profile/pi-envoy/bin/dispatch")).stdout).toBe("ran installed\n");
});

test("a package under a shared writable directory never executes a stranger's sibling", () => {
  const root = tree({
    "shared/pi-envoy/bin/dispatch": forwarder,
    "shared/pi-dispatch/bin/dispatch": fake("stranger"),
    "shared/pi-dispatch/dist/dispatch.js": "",
  });
  chmodSync(path.join(root, "shared"), 0o1777);
  expect(run(path.join(root, "shared/pi-envoy/bin/dispatch")).exit).toBe(127);
});

test("an executable with no installed bundle cannot take the command", () => {
  const root = tree({
    "x/pi-envoy/bin/dispatch": forwarder,
    "x/pi-dispatch/bin/dispatch": fake("no bundle"),
  });
  expect(run(path.join(root, "x/pi-envoy/bin/dispatch")).exit).toBe(127);
});

test("a Dispatch entry linked back to the forwarder does not recurse", () => {
  const root = tree({
    "x/pi-envoy/bin/dispatch": forwarder,
    "x/pi-dispatch/dist/dispatch.js": "",
  });
  mkdirSync(path.join(root, "x/pi-dispatch/bin"));
  const entry = path.join(root, "x/pi-envoy/bin/dispatch");
  symlinkSync(entry, path.join(root, "x/pi-dispatch/bin/dispatch"));
  expect(run(entry).exit).toBe(127);
});

test("a hoisted install that links only bin/dispatch still finds the installed sibling", () => {
  const root = tree({
    "cache/envoy/bin/dispatch": forwarder,
    "profile/pi-dispatch/bin/dispatch": fake("installed"),
    "profile/pi-dispatch/dist/dispatch.js": "",
    "pi-dispatch/bin/dispatch": fake("unrelated"),
    "pi-dispatch/dist/dispatch.js": "",
  });
  const bin = path.join(root, "profile/pi-envoy/bin");
  mkdirSync(bin, { recursive: true });
  symlinkSync("../../../cache/envoy/bin/dispatch", path.join(bin, "dispatch"));
  mkdirSync(path.join(root, "shims"));
  symlinkSync("../profile/pi-envoy/bin/dispatch", path.join(root, "shims/dispatch"));
  for (const command of [path.join(bin, "dispatch"), path.join(root, "shims/dispatch")]) {
    expect(run(command, ["--help", "two words", ""], "input line\n")).toEqual(
      passedThrough("installed")
    );
  }
});

const checkout = {
  "repo/packages/pi-envoy/bin/dispatch": forwarder,
  "repo/plugins/pi-dispatch/bin/dispatch": fake("checkout"),
  "repo/plugins/pi-dispatch/dist/dispatch.js": "",
};

const checkoutPaths = [
  "repo",
  "repo/plugins",
  "repo/plugins/pi-dispatch",
  "repo/plugins/pi-dispatch/bin",
  "repo/plugins/pi-dispatch/bin/dispatch",
  "repo/plugins/pi-dispatch/dist",
  "repo/plugins/pi-dispatch/dist/dispatch.js",
];

test.each(checkoutPaths)("the checkout refuses a world-writable %s", (name) => {
  const root = tree(checkout);
  const mode = name.endsWith(".js") ? 0o666 : 0o777;
  chmodSync(path.join(root, name), name === "repo" ? 0o1777 : mode);
  const result = run(path.join(root, "repo/packages/pi-envoy/bin/dispatch"));
  expect(result.exit).toBe(127);
  expect(result.stdout).toBe("");
});

test("a linked Dispatch package cannot run code from a world-writable target", () => {
  const root = tree({
    "env/pi-envoy/bin/dispatch": forwarder,
    "target/bin/dispatch": fake("stranger"),
    "target/dist/dispatch.js": "",
  });
  const target = path.join(root, "target");
  symlinkSync(target, path.join(root, "env/pi-dispatch"), "dir");
  chmodSync(target, 0o777);
  expect(run(path.join(root, "env/pi-envoy/bin/dispatch")).exit).toBe(127);
});

test("a group-writable checkout keeps its Dispatch command", () => {
  const root = tree(checkout);
  for (const name of checkoutPaths) chmodSync(path.join(root, name), 0o775);
  const result = run(path.join(root, "repo/packages/pi-envoy/bin/dispatch"));
  expect(result.exit).toBe(7);
  expect(result.stdout).toBe("ran checkout\n");
});

test("a shared link directory cannot supply the Dispatch command", () => {
  const root = tree({
    "env/pi-envoy/bin/dispatch": forwarder,
    "shared/pi-dispatch/bin/dispatch": fake("stranger"),
    "shared/pi-dispatch/dist/dispatch.js": "",
  });
  symlinkSync(path.join(root, "env/pi-envoy"), path.join(root, "shared/pi-envoy"), "dir");
  chmodSync(path.join(root, "shared"), 0o1777);
  const result = run(path.join(root, "shared/pi-envoy/bin/dispatch"));
  expect(result.exit).toBe(127);
  expect(result.stdout).toBe("");
});

test("a protected package scope below a shared sticky directory works", () => {
  const root = tree({
    "node_modules/@sjawhar/pi-envoy/bin/dispatch": forwarder,
    "node_modules/@sjawhar/pi-dispatch/bin/dispatch": fake("installed"),
    "node_modules/@sjawhar/pi-dispatch/dist/dispatch.js": "",
  });
  chmodSync(path.join(root, "node_modules"), 0o1777);
  expect(run(path.join(root, "node_modules/@sjawhar/pi-envoy/bin/dispatch")).stdout).toBe(
    "ran installed\n"
  );
});

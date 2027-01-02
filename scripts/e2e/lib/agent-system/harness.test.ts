import { afterAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  watch,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { basename, join } from "node:path";
import { knownCallers, refreshTokens, startBroker, type Token } from "../agent-broker";
import { type ConfigSettings, daemonConfig } from "./daemon";
import { Ends } from "./ends";
import { trustBundle } from "./github";
import {
  account,
  agentDefinition,
  boundTokenRequest,
  brokerService,
  commandTrust,
  daemonAnswers,
  daemonSettings,
  databaseAt,
  databaseName,
  enrolmentId,
  type HarnessSystem,
  harnessHost,
  hasFlag,
  hider,
  legionRoles,
  listeningInodes,
  modelTable,
  ownedProcesses,
  passwordless,
  readyListen,
  rolesArgs,
  type Started,
  type StopReport,
  start,
  subjectOf,
  testCertificates,
  within,
} from "./harness";

const tcp = [
  "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode",
  "   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 4242 1 0 100 0 0 10 0",
  "   1: 0100007F:1F90 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  1000        0 4343 1 0 20 4 30 10 -1",
  "   2: 00000000:1F91 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 4444 1 0 100 0 0 10 0",
].join("\n");

const roots: string[] = [];
const scratch = () => {
  const root = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "harness-test."));
  roots.push(root);
  return root;
};
const leftover = new Set<number>();
// Each start is held from the moment it begins, so that a start still under way when a test
// fails is stopped as well.
const begun: Promise<Started | undefined>[] = [];
const begin = (...args: Parameters<typeof start>) => {
  const [system, settings] = args;
  const started = start(system, { readySeconds: 3, ...settings });
  begun.push(started.catch(() => undefined));
  return started;
};
afterAll(async () => {
  for (const started of await Promise.all(begun)) {
    const report = await started?.stop().catch(() => undefined);
    for (const { pid } of report?.leftovers ?? []) leftover.add(pid);
  }
  for (const pid of leftover) {
    try {
      process.kill(pid, "SIGKILL");
    } catch {}
  }
  for (const root of roots) rmSync(root, { recursive: true, force: true });
});

const alive = (pid: number) => {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
};

const program = (file: string, text: string) => {
  writeFileSync(file, text);
  chmodSync(file, 0o755);
};

const password = "s3cr:t-pw";
const server = `postgres://ada:${encodeURIComponent(password)}@127.0.0.1:5999/postgres?sslmode=disable`;
const rolesHelp = [
  "--daemon-url",
  "--daemon-ca-file",
  "--daemon-server-name",
  "--broker-url",
  "--broker-token-file",
  "--pod-token-file",
  "--enrollment-dir",
  "--executor-listen",
  "--executor-tls-cert-file",
  "--executor-tls-key-file",
  "--ready-file",
  "--postgres-dsn-file",
  "--models-file",
  "--agents-dir",
]
  .map((flag) => `      ${flag} string\n`)
  .join("");

function stubs(root: string) {
  const here = join(root, "stubs");
  const built = join(root, "built");
  mkdirSync(here, { recursive: true });
  mkdirSync(join(built, "legion", "bin"), { recursive: true });
  mkdirSync(join(built, "bin"), { recursive: true });
  const bun = process.execPath;
  writeFileSync(join(here, "run.help"), "      --listen string\n      --caller string\n");
  writeFileSync(join(here, "roles.help"), rolesHelp);
  writeFileSync(
    join(here, "serve.ts"),
    `import { appendFileSync, existsSync, renameSync, rmSync, watch, writeFileSync } from "node:fs";
const here = ${JSON.stringify(here)};
const [mode, ...args] = process.argv.slice(2);
appendFileSync(\`\${here}/children\`, \`\${mode} \${process.pid}\\n\`);
appendFileSync(\`\${here}/calls\`, \`\${JSON.stringify([mode, ...args])}\\n\`);
const value = (flag: string) => args[args.indexOf(flag) + 1];
const address = mode === "run" ? value("--listen") : value("--executor-listen");
const [hostname, port] = address.split(":");
const flag = (name: string) => existsSync(\`\${here}/\${name}\`);
const quiet = ["ignore", "ignore", "ignore"] as const;
const sleep = Bun.which("sleep") ?? "/bin/sleep";
const unmarked = Object.fromEntries(
  Object.entries(process.env).filter(([name]) => name !== "LEGION_HARNESS_OWNER")
);
if (flag("busy-once") && !flag("busy-done")) {
  writeFileSync(\`\${here}/busy-done\`, "");
  console.error(\`listen tcp \${address}: bind: address already in use\`);
  process.exit(1);
}
if (flag("say-password")) console.error(${JSON.stringify(`connecting with ${password}`)});
if (flag("leave-child")) Bun.spawn([sleep, "60"], { cwd: "/", stdio: quiet, env: unmarked });
if (flag("leave-escaped")) Bun.spawn([sleep, "60"], { cwd: "/", stdio: quiet, detached: true });
if (flag("leave-hidden")) {
  const hidden = Bun.spawn([sleep, "60"], { cwd: "/", stdio: quiet, detached: true, env: {} });
  writeFileSync(\`\${here}/hidden\`, String(hidden.pid));
}
process.on("SIGTERM", () => {
  const code = flag("fail-on-term") ? 1 : 0;
  try {
    appendFileSync(\`\${here}/terms\`, \`\${mode}\\n\`);
  } finally {
    process.exit(code);
  }
});
if (!flag("never-listen")) Bun.listen({ hostname, port: Number(port), socket: { data() {} } });
if (mode === "roles") {
  const ready = value("--ready-file");
  writeFileSync(\`\${value("--enrollment-dir")}/enrollment\`, "e-1\\n");
  const leaseEnd = new Date(Date.now() + 3_600_000).toISOString();
  writeFileSync(\`\${ready}.new\`, JSON.stringify({ executorListen: address, enrollmentId: "e-1", leaseEnd }));
  renameSync(\`\${ready}.new\`, ready);
  // The test writes lose-lease or lapse-lease into the stub directory to act as the broker.
  const lease = watch(here, (_event, name) => {
    if (name === "lapse-lease") {
      lease.close();
      rmSync(ready, { force: true });
      console.error("legion-harness roles: the lease ended while the broker was unreachable");
    } else if (name === "lose-lease") {
      lease.close();
      rmSync(ready, { force: true });
      console.error("legion-harness roles: the broker lease is lost: the broker refused the renewal");
      process.exit(1);
    }
  });
}
`
  );
  program(
    join(built, "legion", "bin", "legion-harness"),
    `#!/bin/sh
here=${here}
case "$1" in
  migrate) [ ! -e "$here/migrate-fails" ] || { echo "migrate: no such database" >&2; exit 4; }; exit 0;;
  run|roles)
    [ "$2" != --help ] || exec cat "$here/$1.help"
    exec ${bun} "$here/serve.ts" "$@";;
esac
exit 9
`
  );
  // The copy must call no agent-secrets: roles enrols and renews in its own process. This stub
  // records any call, so that a test sees an enrolment or a renewer that the copy started.
  program(
    join(built, "bin", "agent-secrets"),
    `#!/bin/sh
echo "$1 $AGENT_SECRETS_URL" >> "${here}/secrets.calls"
exit 0
`
  );
  program(
    join(here, "psql"),
    `#!/bin/sh
printf '%s\\n' "$*" >> ${here}/psql.calls
printf 'PGPASSFILE=%s\\n' "$PGPASSFILE" >> ${here}/psql.calls
[ ! -e ${here}/psql-fails ] || { echo "psql: error: authentication failed with $(cat "$PGPASSFILE")" >&2; exit 2; }
[ ! -e ${here}/psql-fails-at-cut ] || { printf 'psql: error: %s%s' '${password}' '${"x".repeat(596)}' >&2; exit 2; }
exit 0
`
  );
  const lines = (name: string) =>
    existsSync(join(here, name))
      ? readFileSync(join(here, name), "utf8").split("\n").filter(Boolean)
      : [];
  const pids = () =>
    lines("children").map((line) => {
      const [name, pid] = line.split(" ");
      return { name, pid: Number(pid) };
    });
  const mark = (name: string) => writeFileSync(join(here, name), "");
  return { here, built, lines, pids, mark };
}

function standalone(root: string, built: string, here: string): HarnessSystem {
  return {
    commit: "0123456789abcdef",
    built,
    directory: join(root, "harness"),
    postgres: server,
    psql: join(here, "psql"),
    model: { url: "http://127.0.0.1:9", name: "m1" },
  };
}

function filesHolding(dir: string, text: string): string[] {
  const found: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true, recursive: true })) {
    if (!entry.isFile()) continue;
    const file = join(entry.parentPath, entry.name);
    if (readFileSync(file, "utf8").includes(text)) found.push(file);
  }
  return found;
}

function forget(report: StopReport) {
  for (const { pid } of report.leftovers) leftover.add(pid);
}

// /proc/PID/exe names the file that runs, so a sleep that is a link (gnusleep on some runners)
// shows the name of its target.
const sleepExe = basename(realpathSync(Bun.which("sleep") ?? "/bin/sleep"));

/** The session of a live process, from /proc/PID/stat. */
function session(pid: number): number {
  const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  return Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[3]);
}

/** Whether a process has ended: it is gone, or a zombie that nobody has reaped yet. */
function stopped(pid: number): boolean {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    return stat.slice(stat.lastIndexOf(")") + 2).startsWith("Z");
  } catch {
    return true;
  }
}

/** Resolves once `holds` is true, checked at each change in `dir`. The processes that these tests
 * drive are not children of the test, so a change of their files is the one event to await. */
function change(dir: string, holds: () => boolean): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  const watcher = watch(dir, () => {
    if (!holds()) return;
    watcher.close();
    resolve();
  });
  if (holds()) {
    watcher.close();
    resolve();
  }
  return promise;
}

describe("the standalone form", () => {
  test("the LISTEN socket of 127.0.0.1:8080 is found, and an ESTABLISHED one on the port is not", () => {
    expect([...listeningInodes(tcp, 8080)]).toEqual(["4242"]);
  });

  test("a listener on 0.0.0.0 is not this loopback listener (control)", () => {
    expect(listeningInodes(tcp, 8081).size).toBe(0);
  });

  test("a flag in the help is found, and one that is a prefix of another is not", () => {
    const help =
      "Flags:\n      --toolreap string   the legion-toolreap binary\n      --toolwrap string   the binary\n";
    expect(hasFlag(help, "toolreap")).toBe(true);
    expect(hasFlag(help, "tool")).toBe(false);
  });

  test("the model table names the gateway, the key file and the one model", () => {
    const table = JSON.parse(
      modelTable({ url: "http://127.0.0.1:9", name: "m1", tokenFile: "/t" })
    );
    expect(table.providers.system.base_url).toBe("http://127.0.0.1:9");
    expect(table.providers.system.token_file).toBe("/t");
    expect(table.roles.default).toEqual(["system/m1"]);
  });

  test("a model name with spaces is refused (control)", () => {
    expect(() => modelTable({ url: "x", name: "a b", tokenFile: "/t" })).toThrow("is not one name");
  });

  test("the agent definition names the model, and a name with spaces is refused", () => {
    expect(agentDefinition("system", "m1", " hi ")).toContain("model: system/m1\n---\nhi\n");
    expect(() => agentDefinition("Bad Name", "m1", "x")).toThrow("is not lowercase");
  });

  test("each run gets a database of its own, named for the commit", () => {
    const name = databaseName("37A4BBECF9C2deadbeef");
    expect(name).toMatch(/^harness_37a4bbecf9c2_[0-9a-f]{8}$/);
    expect(name.length).toBeLessThanOrEqual(63);
    expect(databaseName("abc")).not.toBe(databaseName("abc"));
  });

  test("the database URL keeps the server and its options", () => {
    expect(databaseAt("postgres://postgres@127.0.0.1:5/postgres?sslmode=disable", "h1")).toBe(
      "postgres://postgres@127.0.0.1:5/h1?sslmode=disable"
    );
    expect(databaseAt("postgres://u@h:5", "h1")).toBe("postgres://u@h:5/h1");
  });

  test("the database URL cannot keep an option that selects the old database", () => {
    expect(databaseAt("postgresql://u@h/old?sslmode=require&dbname=old", "new/db")).toBe(
      "postgresql://u@h/new%2Fdb?sslmode=require"
    );
  });

  test("a URL with a host still has to use the PostgreSQL scheme", () => {
    expect(() => databaseAt("https://u:secret@h/old", "h1")).toThrow("PostgreSQL");
  });

  test("an address that is no URL with a host is refused, without repeating it (control)", () => {
    expect(() => databaseAt("u:secret@h", "h1")).toThrow("is not a URL with a host");
    expect(() => databaseAt("u:secret@h", "h1")).not.toThrow("secret");
  });

  test("psql gets the server without its password, from the user part or from the options", () => {
    expect(passwordless(server)).toMatchObject({
      url: "postgres://ada@127.0.0.1:5999/postgres?sslmode=disable",
      password,
    });
    expect(passwordless("postgres://ada@h/db?password=pw2&sslmode=require")).toMatchObject({
      url: "postgres://ada@h/db?sslmode=require",
      password: "pw2",
    });
  });

  test("the hider masks the password as written and as encoded, and a planted copy is found without it (control)", () => {
    const hide = hider(passwordless(server).secrets);
    const planted = `a ${password} b ${encodeURIComponent(password)} c`;
    expect(planted).toContain(password);
    expect(hide(planted)).toBe("a [password] b [password] c");
  });
});

function fakeProc(proc: string) {
  const uid = process.getuid?.() ?? 0;
  return (
    pid: number | string,
    { parent = 1, session = Number(pid), env = "", cwd = "/", hidden = false, start = 1000 } = {}
  ) => {
    const at = join(proc, `${pid}`);
    mkdirSync(at, { recursive: true });
    writeFileSync(
      join(at, "stat"),
      `${pid} (p${pid}) S ${parent} ${session} ${session} 0 -1 ${"0 ".repeat(13)}${start} 0`
    );
    writeFileSync(join(at, "status"), `Name:\tp${pid}\nUid:\t${uid}\t${uid}\t${uid}\t${uid}\n`);
    writeFileSync(join(at, "environ"), `PATH=/bin\0${env}\0`);
    symlinkSync(cwd, join(at, "cwd"));
    if (hidden) chmodSync(join(at, "environ"), 0o000);
    return at;
  };
}

describe("a start and a stop with a real child", () => {
  test("run listens, COMMAND gets the four shared names, and a clean stop drops the database and leaves no process", async () => {
    const root = scratch();
    const { here, built, lines, pids } = stubs(root);
    const system = standalone(root, built, here);
    const started = await begin(system, { graceSeconds: 5 });
    const dir = join(root, "harness");
    expect(started.env).toMatchObject({
      LEGION_HARNESS_BIN: join(built, "legion", "bin", "legion-harness"),
      LEGION_HARNESS_DSN_FILE: join(dir, "dsn"),
      LEGION_HARNESS_MODELS_FILE: join(dir, "models.yaml"),
      LEGION_HARNESS_AGENTS_DIR: join(dir, "agents"),
    });
    expect(existsSync(join(dir, "agents", "system.md"))).toBe(true);
    expect(statSync(join(dir, "pgpass")).mode & 0o777).toBe(0o600);
    expect(readFileSync(join(dir, "pgpass"), "utf8")).toBe("*:*:*:*:s3cr\\:t-pw\n");
    const [child] = pids();
    expect(child.name).toBe("run");
    expect(alive(child.pid)).toBe(true);
    const report = await started.stop();
    forget(report);
    expect(report).toMatchObject({
      verdict: "clean",
      database: "dropped",
      leftovers: [],
      children: [{ name: "run-1", before: "running", exit: 0, signal: null, forced: false }],
    });
    expect(alive(child.pid)).toBe(false);
    const psql = lines("psql.calls");
    expect(
      psql.filter((line) => /^-X -qAtc (create|drop) database harness_/.test(line))
    ).toHaveLength(2);
    expect(psql.join("\n")).not.toContain("s3cr");
    expect(psql).toContain(`PGPASSFILE=${join(dir, "pgpass")}`);
    expect(filesHolding(dir, password)).toEqual([]);
    expect(filesHolding(dir, encodeURIComponent(password))).toEqual([]);
    writeFileSync(join(dir, "planted"), `x${password}x`);
    expect(filesHolding(dir, password)).toEqual([join(dir, "planted")]);
  });

  test("a child killed before the stop reads UNKNOWN and keeps the database", async () => {
    const root = scratch();
    const { here, built, lines, pids } = stubs(root);
    const started = await begin(standalone(root, built, here), { graceSeconds: 5 });
    const [child] = pids();
    process.kill(child.pid, "SIGKILL");
    const report = await started.stop();
    forget(report);
    expect(report.verdict).toBe("UNKNOWN");
    expect(report.database).toBe("kept");
    expect(report.children[0]).toMatchObject({ name: "run-1", signal: "SIGKILL" });
    expect(lines("psql.calls").filter((line) => line.includes("drop database"))).toEqual([]);
    expect(report.notes.join("\n")).toContain("is kept");
  });

  test("a child that exits 1 on SIGTERM reads UNKNOWN and keeps the database", async () => {
    const root = scratch();
    const { here, built, pids, mark } = stubs(root);
    mark("fail-on-term");
    const started = await begin(standalone(root, built, here), { graceSeconds: 5 });
    const report = await started.stop();
    forget(report);
    expect(report.children[0]).toMatchObject({ before: "running", exit: 1, signal: null });
    expect(report).toMatchObject({ verdict: "UNKNOWN", database: "kept" });
    expect(alive(pids()[0].pid)).toBe(false);
  });

  test("a process of the child that left the work directory is found and killed at the stop", async () => {
    const root = scratch();
    const { here, built, mark } = stubs(root);
    mark("leave-child");
    const started = await begin(standalone(root, built, here), { graceSeconds: 5 });
    const report = await started.stop();
    forget(report);
    expect(report).toMatchObject({ verdict: "UNKNOWN", database: "kept" });
    expect(report.leftovers).toEqual([{ pid: expect.any(Number), exe: sleepExe }]);
    expect(stopped(report.leftovers[0].pid)).toBe(true);
  });

  test("a process that left both the session and the work directory is found", async () => {
    const root = scratch();
    const { here, built, mark } = stubs(root);
    mark("leave-escaped");
    const started = await begin(standalone(root, built, here), { graceSeconds: 5 });
    const report = await started.stop();
    forget(report);
    expect(report).toMatchObject({ verdict: "UNKNOWN", database: "kept" });
    expect(report.leftovers.map(({ exe }) => exe)).toEqual([sleepExe]);
  });

  test("a process that changes its session, its environment and its directory together is still found below the child's reaper", async () => {
    const root = scratch();
    const { here, built, pids, mark } = stubs(root);
    mark("leave-hidden");
    const started = await begin(standalone(root, built, here), { graceSeconds: 5 });
    const hidden = Number(readFileSync(join(here, "hidden"), "utf8"));
    const [child] = pids();
    expect(session(hidden)).not.toBe(session(child.pid));
    expect(readFileSync(`/proc/${hidden}/environ`, "utf8")).not.toContain("LEGION_HARNESS_OWNER=");
    expect(readlinkSync(`/proc/${hidden}/cwd`)).toBe("/");
    // Control: the scan by session, owner variable and work directory alone sees the child but
    // not this process.
    const owner = readFileSync(`/proc/${child.pid}/environ`, "utf8")
      .split("\0")
      .find((each) => each.startsWith("LEGION_HARNESS_OWNER="))
      ?.slice("LEGION_HARNESS_OWNER=".length);
    const scan = await ownedProcesses(
      {
        work: realpathSync(join(root, "harness", "work")),
        sessions: [session(child.pid)],
        owner: owner ?? "none",
      },
      "/proc",
      { rounds: 0, wait: async () => {} }
    );
    expect(scan.leftovers.map(({ pid }) => pid)).toContain(child.pid);
    expect(scan.leftovers.map(({ pid }) => pid)).not.toContain(hidden);
    const report = await started.stop();
    forget(report);
    expect(report).toMatchObject({ verdict: "UNKNOWN", database: "kept" });
    expect(report.leftovers).toEqual([{ pid: hidden, exe: sleepExe }]);
    expect(stopped(hidden)).toBe(true);
  });

  test("an attempt that found its port taken reads UNKNOWN, though the next attempt served", async () => {
    const root = scratch();
    const { here, built, mark } = stubs(root);
    mark("busy-once");
    const started = await begin(standalone(root, built, here), { graceSeconds: 5 });
    const report = await started.stop();
    forget(report);
    expect(report.children.map(({ name, before }) => [name, before])).toEqual([
      ["run-2", "running"],
      ["run-1", "retired"],
    ]);
    expect(report).toMatchObject({ verdict: "UNKNOWN", database: "kept", leftovers: [] });
    expect(report.notes.join("\n")).toContain("run-1 found its port taken and never served");
  });

  test("a child that never listens ends the start within readySeconds, and the stop ends it", async () => {
    const root = scratch();
    const { here, built, pids, mark } = stubs(root);
    mark("never-listen");
    const began = Date.now();
    const failed = await start(standalone(root, built, here), {
      graceSeconds: 1,
      readySeconds: 1,
    }).catch((error) => error);
    expect(String(failed)).toContain("UNKNOWN: legion-harness run did not become ready on");
    expect(String(failed)).toContain("within 1s");
    expect(Date.now() - began).toBeLessThan(4_000);
    expect(alive(pids()[0].pid)).toBe(false);
  });

  test("a call that does not answer ends with the name of what was asked, and one that answers is returned (control)", async () => {
    const signal = new AbortController().signal;
    await expect(within("the CA ConfigMap", 50, signal, new Promise(() => {}))).rejects.toThrow(
      "the CA ConfigMap did not answer within 0.05s"
    );
    expect(await within("the CA ConfigMap", 1_000, signal, Promise.resolve(7))).toBe(7);
  });

  test("a child's log that holds the password is masked at the stop", async () => {
    const root = scratch();
    const { here, built, mark } = stubs(root);
    mark("say-password");
    const started = await begin(standalone(root, built, here), { graceSeconds: 5 });
    const dir = join(root, "harness");
    // Control: before the stop, the check finds the password in the child's log.
    expect(filesHolding(dir, password)).toContain(join(dir, "run-1.err"));
    const report = await started.stop();
    forget(report);
    expect(report.verdict).toBe("clean");
    expect(filesHolding(dir, password)).toEqual([]);
    expect(readFileSync(join(dir, "run-1.err"), "utf8")).toContain("connecting with [password]");
  });

  test("a password that is also a key of the stop report, such as exit, leaves the report's keys whole", async () => {
    const root = scratch();
    const { here, built } = stubs(root);
    const system = {
      ...standalone(root, built, here),
      postgres: "postgres://ada:exit@127.0.0.1:5999/postgres?sslmode=disable",
    };
    const started = await begin(system, { graceSeconds: 5 });
    const report = await started.stop();
    forget(report);
    const written = JSON.parse(readFileSync(join(root, "harness", "stop.json"), "utf8"));
    expect(Object.keys(written)).toEqual(["children", "leftovers", "database", "verdict", "notes"]);
    expect(Object.keys(written.children[0])).toEqual([
      "name",
      "before",
      "exit",
      "signal",
      "forced",
    ]);
    expect(written).toMatchObject({
      verdict: "clean",
      database: "dropped",
      children: [{ exit: 0 }],
    });
    // Control: masking the whole serialized report would rename the key.
    const masked = JSON.parse(hider(["exit"])(JSON.stringify(report.children[0])));
    expect(Object.keys(masked)).not.toContain("exit");
  });

  test("ownership: a session, the owner variable or the work directory marks a process; an unreadable one takes the answer of its session's leader or of its parent, and is UNKNOWN when only an ancestor of this process could answer", async () => {
    const root = scratch();
    const proc = join(root, "proc");
    const work = join(root, "work");
    const entry = fakeProc(proc);
    entry("self");
    entry(process.pid);
    entry(400);
    entry(401, { env: "LEGION_HARNESS_OWNER=o1" });
    entry(500, { parent: 400, hidden: true });
    entry(501, { parent: process.pid, hidden: true });
    entry(502, { parent: 401, hidden: true });
    entry(503, { cwd: join(work, "deep") });
    entry(504, { session: 77 });
    entry(505, { parent: process.pid, session: 400, hidden: true });
    entry(506, { parent: process.pid, session: 401, hidden: true });
    const scan = await ownedProcesses({ work, sessions: [77], owner: "o1" }, proc, {
      rounds: 1,
      wait: async () => {},
    });
    expect(scan.leftovers.map(({ pid }) => pid).sort()).toEqual([401, 502, 503, 504, 506]);
    expect(scan.unread).toEqual([expect.stringMatching(/^501 \(p501\): .*EACCES/)]);
  });

  test("an unreadable process that ends or turns readable while the scan settles, or that began before the harness's first child, is not UNKNOWN; one that stays unreadable is", async () => {
    const root = scratch();
    const proc = join(root, "proc");
    const work = join(root, "work");
    const entry = fakeProc(proc);
    entry("self");
    entry(process.pid);
    entry(501, { parent: process.pid, hidden: true });
    entry(507, { parent: process.pid, hidden: true, start: 10 });
    const ends = entry(508, { parent: process.pid, hidden: true });
    const turns = entry(509, { parent: process.pid, hidden: true });
    const scope = { work, sessions: [], owner: "o1" };
    const raw = await ownedProcesses(scope, proc, { rounds: 0, wait: async () => {} });
    expect(raw.unread.map((line) => line.split(" ")[0]).sort()).toEqual([
      "501",
      "507",
      "508",
      "509",
    ]);
    const settled = await ownedProcesses({ ...scope, since: 500 }, proc, {
      rounds: 3,
      wait: async () => {
        rmSync(ends, { recursive: true, force: true });
        chmodSync(join(turns, "environ"), 0o644);
      },
    });
    expect(settled.leftovers).toEqual([]);
    expect(settled.unread).toEqual([expect.stringMatching(/^501 \(p501\): .*EACCES/)]);
  });

  test("a /proc that cannot be read gives UNKNOWN, never clean (control)", async () => {
    const scan = await ownedProcesses(
      { work: "/nowhere", sessions: [], owner: "x" },
      join(scratch(), "no-proc")
    );
    expect(scan.leftovers).toEqual([]);
    expect(scan.unread).toHaveLength(1);
  });

  test("a failed migration drops the database that the start made", async () => {
    const root = scratch();
    const { here, built, lines, mark } = stubs(root);
    mark("migrate-fails");
    const failed = await start(standalone(root, built, here)).catch((error) => error);
    expect(String(failed)).toContain("migrate exited 4");
    const psql = lines("psql.calls");
    expect(psql.filter((line) => line.includes("create database"))).toHaveLength(1);
    expect(psql.filter((line) => line.includes("drop database"))).toHaveLength(1);
  });

  test("a psql failure names no password, though psql printed it", async () => {
    const root = scratch();
    const { here, built, mark } = stubs(root);
    mark("psql-fails");
    const failed = await start(standalone(root, built, here)).catch((error) => error);
    const said = `${failed} ${failed.message} ${JSON.stringify(failed.errors?.map(String))}`;
    expect(said).toContain("[password]");
    expect(said).not.toContain(password);
    expect(said).not.toContain(encodeURIComponent(password));
    const pgpass = join(root, "pgpass-control");
    writeFileSync(pgpass, `*:*:*:*:${password}\n`);
    const direct = Bun.spawnSync([join(here, "psql")], { env: { PGPASSFILE: pgpass } });
    expect(direct.stderr.toString()).toContain(password);
  });

  test("a password at the 600-character cut of an error leaves no piece of itself", async () => {
    const root = scratch();
    const { here, built, mark } = stubs(root);
    mark("psql-fails-at-cut");
    const failed = await start(standalone(root, built, here)).catch((error) => error);
    const said = `${failed} ${failed.message} ${JSON.stringify(failed.errors?.map(String))}`;
    const padding = "x".repeat(596);
    const piece = password.slice(-4);
    expect(said).toContain(padding);
    expect(said).not.toContain(`${piece}${padding}`);
    // Control: a cut before the mask keeps that piece, which the mask then cannot find.
    const cutFirst = hider(passwordless(server).secrets)(`${password}${padding}`.slice(-600));
    expect(cutFirst).toBe(`${piece}${padding}`);
  });
});

describe("the role form", () => {
  const role = {
    daemonUrl: "wss://10.0.0.5:13370/stream",
    issuer: "https://127.0.0.1:6443",
    broker: { url: "http://127.0.0.1:7002", tokenFile: "/tok", audience: "agent-secrets" },
  };
  const tls = {
    ca: "/ca.crt",
    daemonCert: "/d.crt",
    daemonKey: "/d.key",
    executorCert: "/x.crt",
    executorKey: "/x.key",
  };
  const enrolment = { podTokenFile: "/h/pod-token", enrollmentDir: "/h/enrollment" };

  test("the roles that the case's settings put on legion are found", () => {
    expect(
      legionRoles({ worker_backends: { implementer: "legion", tester: "omp", merger: "legion" } })
    ).toEqual(["implementer", "merger"]);
  });

  test("settings that put no role on legion name none (control)", () => {
    expect(legionRoles(undefined)).toEqual([]);
    expect(legionRoles({ worker_backends: { tester: "omp" } })).toEqual([]);
    expect(legionRoles({ worker_backends: ["legion"] })).toEqual([]);
  });

  test("roles gets the daemon's TLS stream and its name, the broker, the pod token and the enrolment directory, and the listener with its certificate", () => {
    expect(rolesArgs(role, tls, enrolment, "127.0.0.1:12000", "/ready")).toEqual([
      "--daemon-url",
      "wss://10.0.0.5:13370/stream",
      "--daemon-ca-file",
      "/ca.crt",
      "--daemon-server-name",
      "agent-staging.legion.svc",
      "--broker-url",
      "http://127.0.0.1:7002",
      "--broker-token-file",
      "/tok",
      "--pod-token-file",
      "/h/pod-token",
      "--enrollment-dir",
      "/h/enrollment",
      "--executor-listen",
      "127.0.0.1:12000",
      "--executor-tls-cert-file",
      "/x.crt",
      "--executor-tls-key-file",
      "/x.key",
      "--ready-file",
      "/ready",
    ]);
  });

  test("a plain-TCP daemon stream is refused (control)", () => {
    expect(() =>
      rolesArgs(
        { ...role, daemonUrl: "ws://10.0.0.5:13370/stream" },
        tls,
        enrolment,
        "127.0.0.1:1",
        "/ready"
      )
    ).toThrow("is not wss://");
  });

  test("the daemon's settings give C1's harness block, its https address and the certificate that daemon.ts mounts", () => {
    const config = daemonSettings(role.issuer, `${harnessHost}:12000`);
    expect(config).toMatchObject({
      daemon_url: "https://agent-staging.legion.svc:13370",
      tls_cert_file: "/etc/legion-harness/daemon.crt",
      tls_key_file: "/etc/legion-harness/daemon.key",
      harness: {
        issuer: "https://127.0.0.1:6443",
        service_account: "system:serviceaccount:legion:central-harness",
        executor_address: "central-harness.legion.svc:12000",
        executor_server_name: "central-harness.legion.svc",
      },
    });
  });

  test("the issue pods mount the CA where executor_ca_file names it", () => {
    const config = daemonSettings(role.issuer, `${harnessHost}:12000`);
    const { volumes, volume_mounts } = config.runtime.kubernetes.pod;
    expect(volume_mounts[0].volume).toBe(volumes[0].name);
    expect(`${volume_mounts[0].mount_path}/ca.crt`).toBe(config.harness.executor_ca_file);
  });

  test("the harness's token is bound to its Pod object, for the broker's audience and one hour", () => {
    expect(
      boundTokenRequest("agent-secrets", { name: "central-harness", uid: "u-1" }).spec
    ).toEqual({
      audiences: ["agent-secrets"],
      expirationSeconds: 3600,
      boundObjectRef: { apiVersion: "v1", kind: "Pod", name: "central-harness", uid: "u-1" },
    });
  });

  test("the enrolment is the one that the ready file names, and it must equal roles' enrolment file", () => {
    const ready = '{"executorListen":"127.0.0.1:1","enrollmentId":"e-42","leaseEnd":"x"}';
    expect(enrolmentId(ready, "e-42\n")).toBe("e-42");
    expect(enrolmentId(ready, undefined)).toBe("e-42");
    expect(enrolmentId('{"executorListen":"127.0.0.1:1"}', "e-42\n")).toBe("e-42");
  });

  test("an enrolment that differs from the file, or that nothing names, is refused (control)", () => {
    expect(() => enrolmentId('{"enrollmentId":"e-42"}', "e-43\n")).toThrow(
      'the ready file names enrolment "e-42" and the enrolment file holds "e-43"'
    );
    expect(() => enrolmentId("{}", undefined)).toThrow(
      "the ready file names enrolment null and the enrolment file holds null"
    );
    expect(() => enrolmentId('{"enrollmentId":"e 42"}', undefined)).toThrow(
      'the ready file names enrolment "e 42"'
    );
  });

  test("the ready file gives the executor listener", () => {
    const ready = '{"executorListen":"127.0.0.1:40123","enrollmentId":"e-1","leaseEnd":"x"}';
    expect(readyListen(ready)).toBe("127.0.0.1:40123");
  });

  test("a ready file with port 0 or a non-loopback address is refused (control)", () => {
    expect(() => readyListen('{"executorListen":"127.0.0.1:0"}')).toThrow(
      "no loopback executor listener"
    );
    expect(() => readyListen('{"executorListen":"0.0.0.0:40123"}')).toThrow(
      "no loopback executor listener"
    );
  });

  test("a ready file cannot name a port outside the TCP range", () => {
    expect(readyListen('{"executorListen":"127.0.0.1:65535"}')).toBe("127.0.0.1:65535");
    expect(() => readyListen('{"executorListen":"127.0.0.1:65536"}')).toThrow(
      "no loopback executor listener"
    );
  });

  const rolesSystem = async (root: string, built: string, here: string) => {
    const asked: { method: string; path: string; body: unknown }[] = [];
    const api = {
      make: async (path: string, object: { metadata: Record<string, string> }) => {
        asked.push({ method: "make", path, body: object });
        return { ...object, metadata: { ...object.metadata, uid: "uid-1" } };
      },
      patch: async (path: string, body: unknown) => {
        asked.push({ method: "patch", path, body });
        return body;
      },
      call: async (method: string, path: string, body?: unknown) => {
        asked.push({ method, path, body });
        const expirationTimestamp = new Date(Date.now() + 3_600_000).toISOString();
        return { status: { token: "token-1", expirationTimestamp } };
      },
    };
    const brokerUrl = "http://127.0.0.1:7002";
    const system: HarnessSystem = {
      ...standalone(root, built, here),
      role: {
        names: ["implementer"],
        daemonUrl: "wss://10.0.0.5:13370/stream",
        api,
        issuer: "https://127.0.0.1:6443",
        namespace: "legion",
        broker: { url: brokerUrl, tokenFile: "/tok", audience: "audience-of-the-broker" },
        tls: await testCertificates(join(root, "tls")),
      },
    };
    return { system, asked, brokerUrl };
  };

  test("roles enrols and renews in its own process: the copy starts no renewer, gives roles the pod token and a private enrolment directory, and takes the enrolment that the ready file names", async () => {
    const root = scratch();
    const { here, built, lines, pids } = stubs(root);
    const { system, asked, brokerUrl } = await rolesSystem(root, built, here);
    const dir = join(root, "harness");
    const started = await begin(system, { graceSeconds: 5 });
    expect(started.daemonConfig?.harness.executor_address).toBe(
      `${harnessHost}:${started.env.LEGION_HARNESS_EXECUTOR_LISTEN.split(":")[1]}`
    );
    expect(started.addresses).toMatchObject({ enrollment: "e-1" });
    const [rolesCall] = lines("calls").map((line) => JSON.parse(line));
    const given = (flag: string) => rolesCall[rolesCall.indexOf(flag) + 1];
    expect(given("--broker-url")).toBe(brokerUrl);
    expect(given("--pod-token-file")).toBe(join(dir, "pod-token"));
    expect(readFileSync(join(dir, "pod-token"), "utf8")).toBe("token-1");
    expect(given("--enrollment-dir")).toBe(join(dir, "enrollment"));
    expect(statSync(join(dir, "enrollment")).mode & 0o777).toBe(0o700);
    const report = await started.stop();
    forget(report);
    expect(report).toMatchObject({ verdict: "clean", database: "dropped", leftovers: [] });
    expect(report.children.map(({ name }) => name)).toEqual(["roles-1"]);
    expect(lines("terms")).toEqual(["roles"]);
    expect(pids().map(({ name }) => name)).toEqual(["roles"]);
    expect(lines("secrets.calls")).toEqual([]);
    for (const { pid } of pids()) expect(alive(pid)).toBe(false);
    const pod = asked.find(({ path }) => path.endsWith("/pods"));
    expect(pod?.path).toBe("/api/v1/namespaces/legion/pods");
    expect(pod?.body).toMatchObject({
      metadata: { name: "central-harness", namespace: "legion" },
      spec: { serviceAccountName: "central-harness" },
    });
    const tokenRequest = asked.find(({ path }) => path.endsWith("/token"));
    expect(tokenRequest?.path).toBe(
      "/api/v1/namespaces/legion/serviceaccounts/central-harness/token"
    );
    expect(tokenRequest?.body).toMatchObject({
      spec: { audiences: ["audience-of-the-broker"], boundObjectRef: { uid: "uid-1" } },
    });
    // Control: an external renewer, as the copy started before, is seen by the same check.
    Bun.spawnSync([join(built, "bin", "agent-secrets"), "renew"], {
      env: { AGENT_SECRETS_URL: brokerUrl },
    });
    expect(lines("secrets.calls")).toEqual([`renew ${brokerUrl}`]);
  });

  test("roles that loses its lease after it was ready, removes its ready file and exits 1, reads UNKNOWN with roles' own line", async () => {
    const root = scratch();
    const { here, built, mark } = stubs(root);
    const { system } = await rolesSystem(root, built, here);
    const dir = join(root, "harness");
    const started = await begin(system, { graceSeconds: 5 });
    mark("lose-lease");
    await change(dir, () => existsSync(join(dir, "roles-1.status")));
    expect(existsSync(join(dir, "ready.json"))).toBe(false);
    const report = await started.stop();
    forget(report);
    expect(report).toMatchObject({ verdict: "UNKNOWN", database: "kept" });
    expect(report.children[0]).toMatchObject({ name: "roles-1", before: "exited", exit: 1 });
    expect(report.notes).toContain(
      "legion-harness roles removed its ready file and ended after it was ready: legion-harness roles: the broker lease is lost: the broker refused the renewal"
    );
  });

  test("roles whose lease ended while it still runs, with its ready file removed, reads UNKNOWN though it stops clean", async () => {
    const root = scratch();
    const { here, built, mark } = stubs(root);
    const { system } = await rolesSystem(root, built, here);
    const dir = join(root, "harness");
    const started = await begin(system, { graceSeconds: 5 });
    mark("lapse-lease");
    await change(dir, () => !existsSync(join(dir, "ready.json")));
    const report = await started.stop();
    forget(report);
    expect(report.children[0]).toMatchObject({ name: "roles-1", before: "running", exit: 0 });
    expect(report).toMatchObject({ verdict: "UNKNOWN", database: "kept" });
    expect(report.notes).toContain(
      "legion-harness roles removed its ready file and still ran after it was ready: legion-harness roles: the lease ended while the broker was unreachable"
    );
  });
});

describe("the copy's broker environment for the harness's login (fixtures read from a stand-in broker, not a running broker)", () => {
  type Party = { namespace: string; account: string };
  const fields = (value: string | undefined) => (value ?? "").split(/\s+/).filter(Boolean);
  const login = (env: Record<string, string>, token: Party & { audience: string }) => {
    const who = subjectOf(token);
    if (!fields(env.BROKER_K8S_OIDC_AUDIENCE).includes(token.audience))
      return `refused: BROKER_K8S_OIDC_AUDIENCE takes no token of the audience ${token.audience}`;
    if (!fields(env.BROKER_SERVICE_LOGINS).includes(`${brokerService}=${who}`))
      return `refused: BROKER_SERVICE_LOGINS logs no ${who} in as ${brokerService}`;
    if (!fields(env.BROKER_HARNESS_ENROLLMENT_VERIFIERS).includes(who))
      return `refused: BROKER_HARNESS_ENROLLMENT_VERIFIERS does not name ${who}`;
    return "admitted";
  };
  const copyBrokerAt = async (
    harness: Party,
    callers: Record<string, Party> = {},
    root = scratch()
  ) => {
    const script = join(root, "broker.ts");
    writeFileSync(
      script,
      `import { writeFileSync } from "node:fs";
writeFileSync("env.json", JSON.stringify(process.env));
const [hostname, port] = (process.env.BROKER_LISTEN_ADDR ?? "").split(":");
const server = Bun.serve({ hostname, port: Number(port), fetch: () => Response.json({ status: "ok" }) });
process.on("SIGTERM", () => {
  server.stop(true);
  process.exit(0);
});
`
    );
    const binary = join(root, "broker");
    program(
      binary,
      `#!/bin/sh\nexec ${JSON.stringify(process.execPath)} ${JSON.stringify(script)}\n`
    );
    const directory = join(root, "broker-dir");
    const broker = await startBroker({
      binary,
      databaseUrl: "postgres://127.0.0.1:9/broker",
      issuer: "https://127.0.0.1:6443",
      issuerCaFile: join(root, "ca.crt"),
      directory,
      project: "AGS",
      person: "ada@example.com",
      daemon: { namespace: "legion", account: "legion-daemon" },
      workers: { namespace: "legion", account: "legion-worker" },
      dispatch: { namespace: "services", account: "dispatch" },
      listener: { namespace: "services", account: "envoy-listener" },
      logins: { [brokerService]: harness },
      ...(Object.keys(callers).length > 0 && { callers: callers as never }),
    });
    const env: Record<string, string> = JSON.parse(
      readFileSync(join(directory, "env.json"), "utf8")
    );
    return { broker, env };
  };
  const copyBroker = async (harness: Party) => {
    const { broker, env } = await copyBrokerAt(harness);
    await broker.stop();
    return { broker, env };
  };
  const callerNames = (env: Record<string, string>) =>
    fields(env.BROKER_API_ACCOUNTS).map((entry) => entry.split("=")[0]);

  test("the broker logs the harness in as legion/central-harness, for the one audience of every token of the copy", async () => {
    const { broker, env } = await copyBroker(account);
    expect(subjectOf(account)).toBe("system:serviceaccount:legion:central-harness");
    expect(fields(env.BROKER_SERVICE_LOGINS)).toEqual([
      "legion-daemon=system:serviceaccount:legion:legion-daemon",
      "legion-harness=system:serviceaccount:legion:central-harness",
    ]);
    expect(fields(env.BROKER_HARNESS_ENROLLMENT_VERIFIERS)).toEqual([
      "system:serviceaccount:legion:legion-daemon",
      "system:serviceaccount:legion:central-harness",
    ]);
    expect(broker.audience).toBe("agent-secrets");
    expect(fields(env.BROKER_K8S_OIDC_AUDIENCE)).toEqual([broker.audience]);
    expect(broker.daemonConfig.runtime.kubernetes.agent_secrets.audience).toBe(broker.audience);
    expect(broker.logins[brokerService]).toMatchObject({
      ...account,
      audience: broker.audience,
      pod: false,
    });
    expect(callerNames(env)).toEqual(["dispatch", "listener"]);
    expect(
      callerNames(env).every((name) => (knownCallers as readonly string[]).includes(name))
    ).toBe(true);
    expect(boundTokenRequest(broker.audience, { name: "n", uid: "u" }).spec.audiences).toEqual(
      fields(env.BROKER_K8S_OIDC_AUDIENCE)
    );
    expect(login(env, { ...account, audience: broker.audience })).toBe("admitted");
  });

  test("a harness token of services/central-harness is refused", async () => {
    const { broker, env } = await copyBroker(account);
    const wrong = { namespace: "services", account: "central-harness" };
    expect(login(env, { ...wrong, audience: broker.audience })).toBe(
      "refused: BROKER_SERVICE_LOGINS logs no system:serviceaccount:services:central-harness in as legion-harness"
    );
  });

  test("the check admits services/central-harness where the broker logs that account in (control)", async () => {
    const old = { namespace: "services", account: "central-harness" };
    const { broker, env } = await copyBroker(old);
    expect(login(env, { ...old, audience: broker.audience })).toBe("admitted");
    expect(login(env, { ...account, audience: broker.audience })).toStartWith("refused:");
  });

  test("a harness token of the audience cipher is refused", async () => {
    const { env } = await copyBroker(account);
    expect(login(env, { ...account, audience: "cipher" })).toBe(
      "refused: BROKER_K8S_OIDC_AUDIENCE takes no token of the audience cipher"
    );
  });

  test("the check admits a cipher token where the broker takes cipher, as the copy's did before (control)", async () => {
    const { env } = await copyBroker(account);
    expect(
      login({ ...env, BROKER_K8S_OIDC_AUDIENCE: "cipher" }, { ...account, audience: "cipher" })
    ).toBe("admitted");
  });

  test("the old config, with the harness as an API caller, fails before any broker starts", async () => {
    const root = scratch();
    await expect(copyBrokerAt(account, { harness: account }, root)).rejects.toThrow(
      'the broker knows no API caller "harness"; its callers are access-review, dispatch, group-sync, legion-daemond, listener, token-reader'
    );
    expect(existsSync(join(root, "broker-dir", "env.json"))).toBe(false);
  });

  test("a caller the broker knows is listed as before (control)", async () => {
    const reader = { namespace: "services", account: "token-reader" };
    const { broker, env } = await copyBrokerAt(account, { "token-reader": reader });
    await broker.stop();
    expect(callerNames(env)).toEqual(["token-reader", "dispatch", "listener"]);
    expect(fields(env.BROKER_API_ACCOUNTS)).toContain(
      "token-reader=system:serviceaccount:services:token-reader"
    );
  });

  test("the harness's login token is minted by the copy, replaced whole at each refresh, and removed when the broker stops", async () => {
    const { broker } = await copyBrokerAt(account);
    const harnessLogin = broker.logins[brokerService];
    try {
      expect(broker.tokens).toContain(harnessLogin);
      const asked: string[] = [];
      let round = 0;
      const ask = async (token: Token) => {
        asked.push(`${token.namespace}/${token.account}:${token.audience}`);
        return `token-${round}-${token.account}`;
      };
      await refreshTokens(broker.tokens, ask, undefined, () => true);
      expect(existsSync(harnessLogin.file)).toBe(false);
      for (round = 1; round <= 2; round++) {
        await refreshTokens(broker.tokens, ask);
        expect(readFileSync(harnessLogin.file, "utf8")).toBe(`token-${round}-central-harness`);
        expect(statSync(harnessLogin.file).mode & 0o777).toBe(0o600);
        expect(existsSync(`${harnessLogin.file}.new`)).toBe(false);
      }
      expect(asked).toContain("legion/central-harness:agent-secrets");
      expect(asked.some((each) => each.endsWith(":legion-broker-exchange"))).toBe(false);
    } finally {
      await broker.stop();
    }
    expect(existsSync(harnessLogin.file)).toBe(false);
  });
});

describe("the CA of a mixed run", () => {
  test("the ordinary workers' bundle, COMMAND's and the readiness check verify the daemon's certificate, and a bundle without the run's CA does not (control)", async () => {
    const root = scratch();
    const settings = { worker_backends: { implementer: "legion", tester: "omp", reviewer: "omp" } };
    expect(legionRoles(settings)).toEqual(["implementer"]);
    const tls = await testCertificates(join(root, "tls"));
    const system = "/etc/ssl/certs/ca-certificates.crt";
    const systemFiles = existsSync(system) ? [system] : [];
    const workers = join(root, "workers.pem");
    writeFileSync(workers, trustBundle([...systemFiles, tls.ca]));
    const without = join(root, "without.pem");
    writeFileSync(without, systemFiles.length ? trustBundle(systemFiles) : "");
    const command = await commandTrust(root, tls.ca, {});
    const daemon = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      tls: { cert: readFileSync(tls.daemonCert, "utf8"), key: readFileSync(tls.daemonKey, "utf8") },
      fetch: () => new Response("ok"),
    });
    try {
      const url = `https://127.0.0.1:${daemon.port}/healthz`;
      expect(await daemonAnswers(url, workers)).toBe(true);
      expect(await daemonAnswers(url, command.SSL_CERT_FILE)).toBe(true);
      expect(await daemonAnswers(url, command.NODE_EXTRA_CA_CERTS)).toBe(true);
      await expect(daemonAnswers(url, without)).rejects.toThrow();
    } finally {
      daemon.stop(true);
    }
  });
});

describe("the end of the copy", () => {
  test("the harness ends first, while the pods and the broker still serve, whatever order the parts came in", async () => {
    const ends = new Ends();
    const up = new Set(["pods", "broker"]);
    const seen: string[] = [];
    ends.add("pods", async () => {
      seen.push("pods");
      up.delete("pods");
    });
    ends.add("broker", async () => {
      seen.push("broker");
      up.delete("broker");
    });
    ends.add("harness", async () => {
      seen.push(`harness with ${[...up].join(" and ")}`);
      throw new Error("the harness stopped UNKNOWN");
    });
    const failed: string[] = [];
    await ends.run((part) => failed.push(part));
    expect(seen).toEqual(["harness with pods and broker", "pods", "broker"]);
    expect(failed).toEqual(["harness"]);
  });

  test("a part cannot be given two ends (control)", () => {
    const ends = new Ends();
    ends.add("pods", async () => {});
    expect(() => ends.add("pods", async () => {})).toThrow("set already");
  });
});

describe("the daemon's legion.yaml", () => {
  const brokerUrl = "http://127.0.0.1:7002";
  const own = (settings: object, harness = true): ConfigSettings => ({
    project: "ACME",
    addresses: {
      dispatch: "http://agent-staging.legion.svc:1",
      envoy: "http://agent-staging.legion.svc:2",
      nats: "nats://envoy-hub.services.svc:3",
      daemon: "http://agent-staging.legion.svc:13370",
      host: "agent-staging.legion.svc",
      daemonOwn: "10.0.0.5",
    },
    backend: "omp",
    image: "agent-system.example/legion-worker",
    model: { url: "http://127.0.0.1:9", name: "m1" },
    broker: {
      url: brokerUrl,
      daemonConfig: {
        dispatch_token_broker: true,
        runtime: {
          kubernetes: {
            agent_secrets: {
              url: brokerUrl,
              token_file: "/t",
              audience: "agent-secrets",
              exchange_audience: "x",
            },
            pod: { service_account: "legion-worker" },
          },
        },
      },
    },
    github: { config: {} },
    settings,
    ...(harness && {
      harness: { config: daemonSettings("https://127.0.0.1:6443", `${harnessHost}:12000`) },
    }),
  });
  const onLegion = { worker_backends: { implementer: "legion" } };
  const caseVolumes = {
    runtime: {
      kubernetes: { pod: { volumes: [{ name: "models", config_map: { name: "mine" } }] } },
    },
  };

  test("without --harness, a case's volumes replace the copy's as before, with no join", () => {
    const config = daemonConfig(own(caseVolumes, false));
    expect(config.runtime.kubernetes.pod.volumes).toEqual([
      { name: "models", config_map: { name: "mine" } },
    ]);
    expect(config.daemon_url).toBe("http://agent-staging.legion.svc:13370");
  });

  test("with --harness, the CA volume and its mount join the lists the case left", () => {
    const config = daemonConfig(own({ ...caseVolumes, ...onLegion }));
    expect(config.runtime.kubernetes.pod.volumes.map(({ name }: { name: string }) => name)).toEqual(
      ["models", "legion-harness-ca"]
    );
    const mounts = config.runtime.kubernetes.pod.volume_mounts;
    expect(mounts.at(-1)).toEqual({
      volume: "legion-harness-ca",
      mount_path: "/etc/legion-harness-ca",
    });
    expect(mounts.length).toBeGreaterThan(1);
    expect(config.daemon_url).toBe("https://agent-staging.legion.svc:13370");
  });

  test("a case volume or mount that takes the harness's name or path is refused (control)", () => {
    const named = {
      runtime: { kubernetes: { pod: { volumes: [{ name: "legion-harness-ca" }] } } },
    };
    expect(() => daemonConfig(own({ ...named, ...onLegion }))).toThrow(
      'runtime.kubernetes.pod.volumes has duplicate name "legion-harness-ca"'
    );
    const mounted = {
      runtime: {
        kubernetes: {
          pod: { volume_mounts: [{ volume: "x", mount_path: "/etc/legion-harness-ca" }] },
        },
      },
    };
    expect(() => daemonConfig(own({ ...mounted, ...onLegion }))).toThrow(
      'runtime.kubernetes.pod.volume_mounts has duplicate mount_path "/etc/legion-harness-ca"'
    );
  });

  test("a case cannot change a setting that the copy generates for the harness", () => {
    for (const [settings, key] of [
      [{ daemon_url: "http://x:13370" }, "daemon_url"],
      [{ daemon_url: "https://x:13370" }, "daemon_url"],
      [{ tls_cert_file: "/mine/daemon.crt" }, "tls_cert_file"],
      [{ tls_key_file: "/mine/daemon.key" }, "tls_key_file"],
      [{ harness: { issuer: "https://elsewhere" } }, "harness.issuer"],
      [{ harness: { executor_address: "elsewhere:1" } }, "harness.executor_address"],
      [{ harness: { executor_ca_file: "/mine/ca.crt" } }, "harness.executor_ca_file"],
      [{ harness: { executor_server_name: "elsewhere" } }, "harness.executor_server_name"],
    ] as const)
      expect(() => daemonConfig(own({ ...onLegion, ...settings }))).toThrow(
        `legion.yaml sets ${key} to`
      );
  });

  test("a case that repeats a generated value, or sets none, is taken (control)", () => {
    const generated = daemonSettings("https://127.0.0.1:6443", `${harnessHost}:12000`);
    const same = daemonConfig(own({ ...onLegion, daemon_url: generated.daemon_url }));
    expect(same.daemon_url).toBe(generated.daemon_url);
    expect(daemonConfig(own(onLegion)).harness).toEqual(generated.harness);
  });

  test("a role on legion that acp_roles does not name is refused", () => {
    expect(() => daemonConfig(own({ ...onLegion, acp_roles: ["planner"] }))).toThrow(
      "implementer on the worker backend legion, but acp_roles does not name it"
    );
    expect(daemonConfig(own({ ...onLegion, acp_roles: ["implementer"] })).acp_roles).toEqual([
      "implementer",
    ]);
  });

  test("the daemon's broker URL must be the harness's to the byte", () => {
    const slash = { runtime: { kubernetes: { agent_secrets: { url: `${brokerUrl}/` } } } };
    expect(() => daemonConfig(own({ ...onLegion, ...slash }))).toThrow(
      "runtime.kubernetes.agent_secrets.url"
    );
    const same = { runtime: { kubernetes: { agent_secrets: { url: brokerUrl } } } };
    expect(daemonConfig(own({ ...onLegion, ...same })).runtime.kubernetes.agent_secrets.url).toBe(
      brokerUrl
    );
  });
});

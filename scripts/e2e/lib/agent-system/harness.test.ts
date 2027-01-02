import { afterAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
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
const begun: Started[] = [];
const begin = async (...args: Parameters<typeof start>) => {
  const started = await start(...args);
  begun.push(started);
  return started;
};
afterAll(async () => {
  for (const started of begun) {
    const report = await started.stop().catch(() => undefined);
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
  "--enrollment-id-file",
  "--enrollment-key-file",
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
    `import { appendFileSync, existsSync, renameSync, writeFileSync } from "node:fs";
const here = ${JSON.stringify(here)};
const [mode, ...args] = process.argv.slice(2);
appendFileSync(\`\${here}/children\`, \`\${mode} \${process.pid}\\n\`);
appendFileSync(\`\${here}/calls\`, \`\${JSON.stringify([mode, ...args])}\\n\`);
const value = (flag: string) => args[args.indexOf(flag) + 1];
const address = mode === "run" ? value("--listen") : value("--executor-listen");
const [hostname, port] = address.split(":");
const flag = (name: string) => existsSync(\`\${here}/\${name}\`);
const quiet = ["ignore", "ignore", "ignore"] as const;
const unmarked = Object.fromEntries(
  Object.entries(process.env).filter(([name]) => name !== "LEGION_HARNESS_OWNER")
);
if (flag("leave-child")) Bun.spawn(["sleep", "60"], { cwd: "/", stdio: quiet, env: unmarked });
if (flag("leave-escaped")) Bun.spawn(["sleep", "60"], { cwd: "/", stdio: quiet, detached: true });
process.on("SIGTERM", () => {
  const code = flag("fail-on-term") ? 1 : 0;
  try {
    appendFileSync(\`\${here}/terms\`, \`\${mode}\\n\`);
  } finally {
    process.exit(code);
  }
});
Bun.listen({ hostname, port: Number(port), socket: { data() {} } });
if (mode === "roles") {
  const ready = value("--ready-file");
  writeFileSync(\`\${ready}.new\`, JSON.stringify({ executorListen: address }));
  renameSync(\`\${ready}.new\`, ready);
}
`
  );
  writeFileSync(
    join(here, "renew.ts"),
    `import { appendFileSync } from "node:fs";
const here = ${JSON.stringify(here)};
appendFileSync(\`\${here}/children\`, \`renew \${process.pid}\\n\`);
process.on("SIGTERM", () => {
  try {
    appendFileSync(\`\${here}/terms\`, "renew\\n");
  } finally {
    process.exit(0);
  }
});
setInterval(() => {}, 1_000_000);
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
  program(
    join(built, "bin", "agent-secrets"),
    `#!/bin/sh
here=${here}
case "$1" in
  enroll)
    echo "enroll $AGENT_SECRETS_URL" >> "$here/secrets.calls"
    out=""; prev=""
    for a in "$@"; do [ "$prev" != --out ] || out=$a; prev=$a; done
    echo e-1 > "$out/enrollment"
    printf -- '-----BEGIN PRIVATE KEY-----\\nx\\n' > "$out/key.pem"
    echo e-1;;
  renew)
    echo "renew $AGENT_SECRETS_URL" >> "$here/secrets.calls"
    exec ${bun} "$here/renew.ts";;
  *) exit 9;;
esac
`
  );
  program(
    join(here, "psql"),
    `#!/bin/sh
printf '%s\\n' "$*" >> ${here}/psql.calls
printf 'PGPASSFILE=%s\\n' "$PGPASSFILE" >> ${here}/psql.calls
[ ! -e ${here}/psql-fails ] || { echo "psql: error: authentication failed with $(cat "$PGPASSFILE")" >&2; exit 2; }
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

  test("a process of the child that left the work directory is found by its session", async () => {
    const root = scratch();
    const { here, built, mark } = stubs(root);
    mark("leave-child");
    const started = await begin(standalone(root, built, here), { graceSeconds: 5 });
    const report = await started.stop();
    forget(report);
    expect(report).toMatchObject({ verdict: "UNKNOWN", database: "kept" });
    expect(report.leftovers).toEqual([{ pid: expect.any(Number), exe: "sleep" }]);
    const [{ pid }] = report.leftovers;
    expect(readFileSync(`/proc/${pid}/environ`, "utf8")).not.toContain("LEGION_HARNESS_OWNER=");
  });

  test("a process that left both the session and the work directory is found by its owner variable", async () => {
    const root = scratch();
    const { here, built, mark } = stubs(root);
    mark("leave-escaped");
    const started = await begin(standalone(root, built, here), { graceSeconds: 5 });
    const report = await started.stop();
    forget(report);
    expect(report).toMatchObject({ verdict: "UNKNOWN", database: "kept" });
    expect(report.leftovers.map(({ exe }) => exe)).toEqual(["sleep"]);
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
  const enrolled = { id: "e1", idFile: "/e/enrollment", keyFile: "/e/key.pem" };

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

  test("roles gets the daemon's TLS stream and its name, the broker, the enrolment files and the listener with its certificate", () => {
    expect(rolesArgs(role, tls, enrolled, "127.0.0.1:12000", "/ready")).toEqual([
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
      "--enrollment-id-file",
      "/e/enrollment",
      "--enrollment-key-file",
      "/e/key.pem",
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
        enrolled,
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

  test("the enrolment id is the one that agent-secrets printed and wrote", () => {
    expect(enrolmentId("e-42\n", "e-42\n")).toBe("e-42");
  });

  test("an id that differs from the file is refused (control)", () => {
    expect(() => enrolmentId("e-42\n", "e-43\n")).toThrow("agent-secrets enroll printed");
    expect(() => enrolmentId("", "")).toThrow("agent-secrets enroll printed");
  });

  test("the ready file gives the executor listener", () => {
    expect(readyListen('{"executorListen":"127.0.0.1:40123","viewerSocket":"/s"}')).toBe(
      "127.0.0.1:40123"
    );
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

  test("roles starts one renewer, gives every client the broker's URL to the byte and its audience, and stops roles before the renewer", async () => {
    const root = scratch();
    const { here, built, lines, pids } = stubs(root);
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
    const started = await begin(
      {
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
      },
      { graceSeconds: 5 }
    );
    expect(started.daemonConfig?.harness.executor_address).toBe(
      `${harnessHost}:${started.env.LEGION_HARNESS_EXECUTOR_LISTEN.split(":")[1]}`
    );
    const report = await started.stop();
    forget(report);
    expect(report).toMatchObject({ verdict: "clean", database: "dropped", leftovers: [] });
    expect(report.children.map(({ name }) => name)).toEqual(["roles-1", "renew"]);
    expect(lines("terms")).toEqual(["roles", "renew"]);
    expect(lines("secrets.calls")).toEqual([`enroll ${brokerUrl}`, `renew ${brokerUrl}`]);
    expect(pids().filter(({ name }) => name === "renew")).toHaveLength(1);
    for (const { pid } of pids()) expect(alive(pid)).toBe(false);
    const [rolesCall] = lines("calls").map((line) => JSON.parse(line));
    expect(rolesCall[rolesCall.indexOf("--broker-url") + 1]).toBe(brokerUrl);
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

  test("an http daemon_url beside the harness's TLS files is refused", () => {
    expect(() => daemonConfig(own({ ...onLegion, daemon_url: "http://x:13370" }))).toThrow(
      "tls_cert_file or tls_key_file"
    );
    expect(daemonConfig(own({ ...onLegion, daemon_url: "https://x:13370" })).daemon_url).toBe(
      "https://x:13370"
    );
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

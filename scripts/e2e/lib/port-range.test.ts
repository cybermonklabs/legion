import { describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const library = join(import.meta.dir, "port-range.sh");
const work = temporaryDirectory("port-range");

// run calls FUNCTION LABEL PORT... in a bash that sources the library, with
// E2E_EPHEMERAL_RANGE_FILE naming a file that holds RANGE (the format of
// /proc/sys/net/ipv4/ip_local_port_range: two numbers, tab-separated), or naming no file when RANGE
// is null.
function run(fn: string, range: string | null, label: string, ...ports: string[]) {
  const file = join(work, `range-${Math.random().toString(16).slice(2)}`);
  if (range !== null) writeFileSync(file, range);
  const ran = Bun.spawnSync(
    ["bash", "-c", '. "$1"; shift; "$@"', "run", library, fn, label, ...ports],
    { env: { PATH: process.env.PATH ?? "/usr/bin:/bin", E2E_EPHEMERAL_RANGE_FILE: file } }
  );
  return { code: ran.exitCode, out: ran.stdout.toString(), err: ran.stderr.toString() };
}

const guard = (range: string | null, label: string, ...ports: string[]) =>
  run("ports_below_ephemeral_range", range, label, ...ports);
const given = (range: string | null, ...ports: string[]) =>
  run("given_ports_problem", range, "a proof", ...ports);

// freePorts takes N ports the kernel reports free, by binding port 0 and closing, so no case
// depends on a fixed port nothing else holds. A range file of "65536 65536", above every port,
// puts them below the ephemeral range whatever port they got.
async function freePorts(n: number): Promise<string[]> {
  const servers = Array.from({ length: n }, () => createServer().listen(0, "127.0.0.1"));
  await Promise.all(
    servers.map((server) => {
      const listening = Promise.withResolvers<void>();
      server.once("listening", () => listening.resolve());
      return listening.promise;
    })
  );
  const ports = servers.map((server) => {
    const address = server.address();
    return String(typeof address === "object" && address !== null ? address.port : 0);
  });
  for (const server of servers) server.close();
  return ports;
}

describe("given_ports_problem", () => {
  const gvisor = "16000\t65535\n";
  const belowAll = "65536\t65536\n";

  test("ports left empty are the run's to hold: nothing to check", () => {
    const ran = given(gvisor, "", "", "");
    expect(ran.code).toBe(0);
    expect(ran.out).toBe("");
  });

  test("distinct free ports below the range pass", async () => {
    const [a, b] = await freePorts(2);
    const ran = given(belowAll, a ?? "", "", b ?? "");
    expect(ran.code).toBe(0);
    expect(ran.out).toBe("");
  });

  test("a word that is no port is the problem printed", () => {
    const ran = given(gvisor, "", "19x71");
    expect(ran.code).toBe(1);
    expect(ran.out).toContain("'19x71' is not a port");
  });

  test("a port something answers on is the problem printed", async () => {
    const server = createServer().listen(0, "127.0.0.1");
    const listening = Promise.withResolvers<void>();
    server.once("listening", () => listening.resolve());
    await listening.promise;
    const address = server.address();
    const port = String(typeof address === "object" && address !== null ? address.port : 0);
    try {
      const ran = given(belowAll, port);
      expect(ran.code).toBe(1);
      expect(ran.out).toContain(`something already answers on 127.0.0.1:${port}`);
    } finally {
      server.close();
    }
  });

  test("a port inside the ephemeral range is the problem printed, the range named on stderr", async () => {
    const [port] = await freePorts(1);
    const ran = given(`1\t65535\n`, port ?? "");
    expect(ran.code).toBe(1);
    expect(ran.out).toContain("ephemeral port range");
    expect(ran.err).toContain("1-65535");
  });

  test("the same port given twice is the problem printed", async () => {
    const [port] = await freePorts(1);
    const ran = given(belowAll, port ?? "", port ?? "");
    expect(ran.code).toBe(1);
    expect(ran.out).toContain("must differ");
  });
});

describe("ports_below_ephemeral_range", () => {
  test("ports below a gVisor pod's range pass silently", () => {
    const run = guard("16000\t65535\n", "github-verified", "15091", "15099");
    expect(run.code).toBe(0);
    expect(run.err).toBe("");
  });

  test("a 19000s port inside a gVisor pod's range fails, naming the port, the range and where it was read", () => {
    const run = guard("16000\t65535\n", "github-verified PostgreSQL", "19091");
    expect(run.code).toBe(1);
    expect(run.err).toContain("github-verified PostgreSQL");
    expect(run.err).toContain("19091");
    expect(run.err).toContain("16000-65535");
    expect(run.err).toContain("range-");
  });

  test("Linux's default range leaves the 19000s outside", () => {
    expect(guard("32768\t60999\n", "two-builds base", "19071").code).toBe(0);
  });

  test("a range set to cover the new port fails it (the control)", () => {
    const run = guard("15000\t65535\n", "github-verified", "15091", "15099");
    expect(run.code).toBe(1);
    expect(run.err).toContain("15091");
    expect(run.err).toContain("15000-65535");
  });

  test("every port is checked, not only the first", () => {
    const run = guard("15095\t65535\n", "github-verified", "15091", "15099");
    expect(run.code).toBe(1);
    expect(run.err).toContain("15099");
    expect(run.err).not.toContain(" 15091 ");
  });

  test("an unreadable range is said, not passed as clean", () => {
    const run = guard(null, "two-builds base", "19071");
    expect(run.code).toBe(0);
    expect(run.err).toContain("could not read");
    expect(run.err).toContain("not checked");
  });

  test("a range file that holds no two numbers is said too", () => {
    const run = guard("garbage\n", "two-builds base", "19071");
    expect(run.code).toBe(0);
    expect(run.err).toContain("not checked");
  });

  test("a word that is no port is refused", () => {
    const run = guard("16000\t65535\n", "two-builds base", "19x71");
    expect(run.code).toBe(2);
    expect(run.err).toContain("19x71");
  });
});

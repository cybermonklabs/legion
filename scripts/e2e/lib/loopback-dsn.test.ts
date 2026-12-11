import { describe, expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// loopback-dsn.py's tests: the helper reads each DSN with the real libpq of this host, so every
// case asserts the answer libpq gave the helper rather than a pattern of the DSN's text. The
// next block drives lib/loopback-dsn.sh's run_database_url, which the proofs call and lib/rig.sh
// sources, and pins the connection string it answers with; the one after it drives
// require_loopback_url as dispatch-served-addresses.sh and dispatch-broker.sh call it, through
// require_loopback_url_env. A host with no python3 fails them, naming it; a host with no libpq
// skips them naming it, and fails them so under GITHUB_ACTIONS. The helper trace block runs
// lib/loopback-dsn.sh's helpers under `set -x` over stand-ins for python3 and psql, and reads
// where the trace holds the DSN.

const root = join(import.meta.dir, "..", "..", "..");
const helper = join(import.meta.dir, "loopback-dsn.py");
const variable = "LOOPBACK_DSN_TEST";
const what = "this run creates and drops databases there";
/** A password no refusal may print. It is in the userinfo of each refused DSN that carries one. */
const password = "hunter2";

/** What the helper answered: its exit status, the host it printed, and its refusal line. */
function guard(dsn: string): { code: number; host: string; refusal: string } {
  const run = Bun.spawnSync(["python3", helper, variable, what], {
    env: { ...process.env, [variable]: dsn },
    stderr: "pipe",
    stdout: "pipe",
  });
  return {
    code: run.exitCode,
    host: run.stdout.toString().trim(),
    refusal: run.stderr.toString().trim(),
  };
}

/** The shell a run_database_url case runs: the rig as a proof sources it, with the note and the
 *  fail every proof defines, and the `|| fail` each caller of the function writes. $1 is the
 *  checkout, and $2 to $5 are the function's own arguments. */
const rig = `set -euo pipefail
note() { :; }
fail() { echo "$*" >&2; exit 1; }
root=$1
evidence=''
work=''
timeout_hook=''
. "$root/scripts/e2e/lib/rig.sh"
run_database_url url "$2" "$3" "$4" "$5" || fail "$url"
printf '%s\\n' "$url"
`;

/** What run_database_url answered for dsn and database: its exit status, the connection string
 *  it assigned, and the line it failed with. */
function rewrite(dsn: string, database: string): { code: number; url: string; refusal: string } {
  const run = Bun.spawnSync(["bash", "-c", rig, "rig", root, variable, dsn, database, what], {
    stderr: "pipe",
    stdout: "pipe",
  });
  return {
    code: run.exitCode,
    url: run.stdout.toString().trim(),
    refusal: run.stderr.toString().trim(),
  };
}

// Every row runs the helper under python3, so a host without it fails each row by name, never
// skipping; the helper refuses every DSN where this host has no libpq, and says so in that
// refusal, which skips the rows outside CI and fails them by name under GITHUB_ACTIONS.
const host = hostGate({
  never: ["python3"],
  reason:
    hostTool("python3") !== null &&
    guard("postgres://127.0.0.1:5433/postgres").refusal.includes("no libpq")
      ? 'The helper reads each DSN with libpq, and ctypes.util.find_library("pq") finds none on this host; install libpq5.'
      : "",
});

host.describe("loopback-dsn.py takes a loopback DSN", () => {
  test("the DSN a run is given prints its host", () => {
    const answer = guard(`postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable`);
    expect(answer).toEqual({ code: 0, host: "127.0.0.1", refusal: "" });
  });

  test("localhost and ::1 are loopback too", () => {
    expect(guard("postgres://localhost:5433/db")).toEqual({
      code: 0,
      host: "localhost",
      refusal: "",
    });
    expect(guard("postgres://[::1]:5433/db")).toEqual({ code: 0, host: "::1", refusal: "" });
  });

  test("a loopback host given as a parameter is the host libpq reads", () => {
    expect(guard("postgres://localhost:5433/db?host=127.0.0.1")).toEqual({
      code: 0,
      host: "127.0.0.1",
      refusal: "",
    });
  });

  // libpq ends the user name at the first `@` and a `?` does not end it, so the user name here
  // is `evil.example?x=` and the host is localhost. pgx v5 reads the same two.
  test("a host name inside the user name is no host", () => {
    expect(guard("postgres://evil.example?x=@localhost")).toEqual({
      code: 0,
      host: "localhost",
      refusal: "",
    });
  });

  test("an empty hostaddr parameter is no hostaddr", () => {
    expect(guard("postgres://localhost:5433/db?hostaddr=")).toEqual({
      code: 0,
      host: "localhost",
      refusal: "",
    });
  });

  // The two DSNs a WHATWG `URL` reads another host from: it ends the user name at the last `@`
  // and starts the query at the first `?`, so it reads the hosts 10.1.2.3 and evil.example.
  // libpq ends the user name at the first `@` and starts no query before it, so the host of
  // both is localhost, and host mode takes them and prints that host. The clients its callers
  // then connect with are libpq's own — psql, and the string run_database_url rebuilds below —
  // so each client agrees with the guard. Measured with psql 18.6: the first names the port
  // `5432@10.1.2.3`, which psql refuses with `invalid integer value "5432@10.1.2.3" for
  // connection option "port"` before it connects anywhere, and the second connects to
  // `localhost (127.0.0.1)` as the user `evil.example?`. Go's net/url reads them as a WHATWG
  // `URL` does, so require_loopback_url, the guard of the two proofs that hand the DSN itself to
  // Go tests, refuses both (its own block below).
  test("a second `@` is part of the port, and no second host", () => {
    expect(guard("postgres://u@localhost:5432@10.1.2.3/db")).toEqual({
      code: 0,
      host: "localhost",
      refusal: "",
    });
  });

  test("a `?` right before the `@` starts no query", () => {
    expect(guard("postgres://evil.example?@localhost/db")).toEqual({
      code: 0,
      host: "localhost",
      refusal: "",
    });
  });

  // Host mode writes no value back, so it takes a password libpq reads as no UTF-8 text: libpq
  // connects with the bytes the DSN gives it, whatever they are. The --dbname mode refuses this
  // DSN, in the last block below.
  test("a password that is no UTF-8 text is still a loopback host", () => {
    expect(guard("postgres://u:p%ffq@localhost/db")).toEqual({
      code: 0,
      host: "localhost",
      refusal: "",
    });
  });
});

host.describe("loopback-dsn.py refuses the host libpq reads", () => {
  // libpq ends the user name at the first `@`, and a `?` does not end it, so the host of each of
  // these two is evil.example while the authority up to the first `?` reads localhost.
  test("a `?` before the `@` does not end the user name", () => {
    const answer = guard(`postgres://localhost?sslmode=disable:${password}@evil.example/postgres`);
    expect(answer.code).toBe(1);
    expect(answer.host).toBe("");
    expect(answer.refusal).toBe(
      `${variable} must name 127.0.0.1, localhost or ::1: libpq reads the host evil.example,` +
        ` and ${what}`
    );
  });

  test("a `?` right before the password does not end the user name", () => {
    const answer = guard(`postgres://localhost?:${password}@evil.example:5432/db`);
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} must name 127.0.0.1, localhost or ::1: libpq reads the host evil.example,` +
        ` and ${what}`
    );
  });

  test("a percent-encoded host key reaches libpq as a host", () => {
    const answer = guard(
      `postgres://legion_test:${password}@localhost:5433/db?%68ost=evil.example`
    );
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} must name 127.0.0.1, localhost or ::1: libpq reads the host evil.example,` +
        ` and ${what}`
    );
  });

  test("a remote host is refused by its own name", () => {
    const answer = guard(`postgres://legion_test:${password}@db.prod.example:5432/postgres`);
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} must name 127.0.0.1, localhost or ::1: libpq reads the host db.prod.example,` +
        ` and ${what}`
    );
  });

  test("a DSN with no host at all is refused", () => {
    const answer = guard("postgres:///postgres");
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} names no host: libpq would read PGHOST or its own default, and ${what}`
    );
  });

  test("a Unix-socket directory is no loopback host", () => {
    const answer = guard("postgres:///db?host=/var/run/postgresql");
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} must name 127.0.0.1, localhost or ::1: libpq reads the host` +
        ` /var/run/postgresql, and ${what}`
    );
  });
});

host.describe("loopback-dsn.py refuses what it cannot read as one host", () => {
  test("a newline hides the `host=` key from a line reader, not from libpq", () => {
    const answer = guard(
      `postgres://legion_test:${password}@localhost:5433/db?application_name=x\n&host=evil.example`
    );
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} holds U+000A, a character that does not print: libpq reads the whole DSN,` +
        " and a reader that stops at the end of a line reads less of it"
    );
  });

  test("two hosts are two servers a drop can reach", () => {
    const answer = guard(`postgres://legion_test:${password}@localhost,evil.example:5432/db`);
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} must name one host: libpq reads 2 (localhost, evil.example), and it connects` +
        " to the next one when the first does not answer"
    );
  });

  test("hostaddr names the server the host name does not", () => {
    const answer = guard(`postgres://legion_test:${password}@localhost:5433/db?hostaddr=10.0.0.1`);
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} must carry no hostaddr parameter: libpq reads hostaddr=10.0.0.1 and connects` +
        " to that address, whatever the host name is"
    );
  });

  test("service reads a host out of ~/.pg_service.conf", () => {
    const answer = guard(`postgres://legion_test:${password}@localhost:5433/db?service=prod`);
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} must carry no service parameter: libpq reads service=prod from` +
        " ~/.pg_service.conf, and that entry can set hostaddr, which sends the connection to" +
        " another address"
    );
  });

  test("a DSN libpq cannot parse is refused, and its text is not printed", () => {
    const answer = guard(`postgres://legion_test:${password}@localhost:5433/db?=x`);
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(`${variable} is no connection string libpq can parse`);
  });

  test("a percent-encoded newline in the host is refused in one line", () => {
    const answer = guard(`postgres://legion_test:${password}@evil%0aFAKE%20LINE/db`);
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} gives host U+000A, a character that does not print: libpq decodes a percent` +
        " sign in the DSN, and this refusal prints no value that holds one"
    );
  });

  test("a percent-encoded escape sequence in the host is never written out", () => {
    const answer = guard(`postgres://legion_test:${password}@%1b%5b2J/db`);
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} gives host U+001B, a character that does not print: libpq decodes a percent` +
        " sign in the DSN, and this refusal prints no value that holds one"
    );
  });

  // U+009B is the 8-bit CSI: one character that begins an escape sequence, which a check for the
  // C0 controls and DEL alone lets through to the refusal line.
  test("a percent-encoded C1 control in the host is never written out", () => {
    const answer = guard(`postgres://legion_test:${password}@evil%c2%9b2J.example/db`);
    expect(answer.code).toBe(1);
    expect(answer.refusal).toBe(
      `${variable} gives host U+009B, a character that does not print: libpq decodes a percent` +
        " sign in the DSN, and this refusal prints no value that holds one"
    );
  });

  test("an unset variable is refused by name", () => {
    const run = Bun.spawnSync(["python3", helper, variable, what], {
      env: { ...process.env, [variable]: undefined },
      stderr: "pipe",
      stdout: "pipe",
    });
    expect(run.exitCode).toBe(1);
    expect(run.stderr.toString().trim()).toBe(`${variable} is not set`);
  });
});

host.describe("lib/loopback-dsn.sh's run_database_url names the run's own database", () => {
  const database = "ppd_7_head_1_1";
  // Each row is a DSN the guard takes, the connection string the function answers with, and the
  // host the DSN names. The first two hold a `?` inside the user name, where libpq starts no
  // query, and the third's text ends in a `?`: a `?dbname=` or `&dbname=` appended to the text
  // of any of the three names another database or parses no more. The helper reads the string
  // back with libpq before it prints it, so a row that passes is a string libpq reads as the
  // DSN's own keywords with this database.
  // The last three are what a text join of the DSN's parts gets wrong. In the fifth a WHATWG
  // `URL` reads the host 10.1.2.3 and in the sixth evil.example, where libpq reads localhost in
  // both; the rebuilt string carries libpq's reading, which is the host the guard printed. The
  // seventh sets dbname twice over, in its path and in its query, and libpq and pgx both take
  // the query's: the rebuild carries one dbname, which is the run's own database.
  const rows: [string, string, string][] = [
    [
      "postgres://u?x:p@localhost:5433/db",
      `dbname='${database}' host='localhost' password='p' port='5433' user='u?x'`,
      "localhost",
    ],
    [
      "postgres://evil.example?x=@localhost",
      `dbname='${database}' host='localhost' user='evil.example?x='`,
      "localhost",
    ],
    ["postgres://localhost/db?", `dbname='${database}' host='localhost'`, "localhost"],
    [
      "postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable",
      `dbname='${database}' host='127.0.0.1' port='5433' sslmode='disable' user='legion_test'`,
      "127.0.0.1",
    ],
    [
      "postgres://u@localhost:5432@10.1.2.3/db",
      `dbname='${database}' host='localhost' port='5432@10.1.2.3' user='u'`,
      "localhost",
    ],
    [
      "postgres://evil.example?@localhost/db",
      `dbname='${database}' host='localhost' user='evil.example?'`,
      "localhost",
    ],
    [
      "postgres://u@127.0.0.1:5433/postgres?dbname=other&sslmode=disable",
      `dbname='${database}' host='127.0.0.1' port='5433' sslmode='disable' user='u'`,
      "127.0.0.1",
    ],
  ];
  for (const [dsn, string, host] of rows) {
    test(`${dsn} is rewritten to that database on ${host}`, () => {
      expect(rewrite(dsn, database)).toEqual({ code: 0, url: string, refusal: "" });
    });
  }

  test("a DSN the guard refuses is refused by name, and no string is printed", () => {
    const answer = rewrite(`postgres://legion_test:${password}@db.prod.example/db`, database);
    expect(answer.code).toBe(1);
    expect(answer.url).toBe("");
    expect(answer.refusal).toBe(
      `${variable} must name 127.0.0.1, localhost or ::1: libpq reads the host db.prod.example,` +
        ` and ${what}`
    );
  });

  // libpq decodes a percent sign, so each of these two reaches the rewrite as a password the
  // rebuilt string cannot carry, and one check refuses both: a character that does not print.
  // The first is the byte 0xFF, which the decode keeps as the surrogate U+DCFF, and a file
  // carries no surrogate back to psql. The second is a line break, which a caller's
  // configuration file reads as the end of the value. Host mode takes the first of the two, in
  // the first block above: it writes no value back.
  test("a password libpq reads as no UTF-8 text is refused by its keyword", () => {
    const answer = rewrite("postgres://u:p%ffq@localhost/db", database);
    expect(answer.code).toBe(1);
    expect(answer.url).toBe("");
    expect(answer.refusal).toBe(
      `${variable} gives password U+DCFF, a character that does not print: it reaches the` +
        " rewritten connection string, where a caller writes that string into a file, and this" +
        " refusal prints no value that holds one"
    );
  });

  test("a percent-encoded newline in the password is refused by its keyword", () => {
    const answer = rewrite("postgres://u:p%0aq@localhost/db", database);
    expect(answer.code).toBe(1);
    expect(answer.url).toBe("");
    expect(answer.refusal).toBe(
      `${variable} gives password U+000A, a character that does not print: it reaches the` +
        " rewritten connection string, where a caller writes that string into a file, and this" +
        " refusal prints no value that holds one"
    );
  });
});

/** The shell a require_loopback_url case runs: lib/loopback-dsn.sh sourced, as
 *  dispatch-served-addresses.sh and dispatch-broker.sh source it, then their call,
 *  require_loopback_url_env, which reads the DSN by its variable's name and hands it to
 *  require_loopback_url, with dispatch-served-addresses.sh's `|| fail`. dispatch-broker.sh ends
 *  the run with `|| refuse`, exit 2. $1 is the checkout, and $2 and $3 are the function's NAME and
 *  WHAT; the DSN is in the environment as NAME. */
const urlRig = `set -euo pipefail
fail() { echo "$*" >&2; exit 1; }
. "$1/scripts/e2e/lib/loopback-dsn.sh"
db_host=''
require_loopback_url_env db_host "$2" "$3" || fail "$db_host"
printf '%s\\n' "$db_host"
`;

/** What require_loopback_url answered for dsn, read through require_loopback_url_env: its exit
 *  status, the host it assigned, and the line it failed with. */
function urlGuard(dsn: string): { code: number; host: string; refusal: string } {
  const run = Bun.spawnSync(["bash", "-c", urlRig, "url", root, variable, what], {
    env: { ...process.env, [variable]: dsn },
    stderr: "pipe",
    stdout: "pipe",
  });
  return {
    code: run.exitCode,
    host: run.stdout.toString().trim(),
    refusal: run.stderr.toString().trim(),
  };
}

// The refusal of a DSN whose user information libpq and Go's net/url end at different `@`s.
const splitRefusal =
  `${variable} must end its user information at the same \`@\` for libpq and for Go's net/url,` +
  " which the run hands the DSN to: libpq ends it at the first `@` before the first `/`, and" +
  " net/url at the last `@` before the first `/` or `?`, so the two read different hosts; write" +
  " an `@` or a `?` of the user name or the password as %40 or %3F";

/** The refusal of a DSN whose authority net/url reads `reads` from, where libpq reads `host`. */
function authorityRefusal(host: string, reads: string): string {
  return (
    `${variable} must name in its authority the host and port libpq reads, where Go's net/url,` +
    ` which the run hands the DSN to, reads them: libpq reads the host ${host}, net/url reads` +
    ` ${reads}, and ${what}`
  );
}

// The refusal of a DSN whose user information holds a character Go's net/url refuses there.
const userinfoRefusal =
  `${variable} must hold in its user name and password only the ASCII letters, the digits and` +
  " -._:~!$&'()*+,;=%, the characters Go's net/url, which the run hands the DSN to, takes there;" +
  " write each other character as its %XX escape";

// dispatch-served-addresses.sh and dispatch-broker.sh hand the DSN itself to Go tests, which
// read it with url.Parse, give it a path and parameters of their own, and open pgx on the URL
// net/url writes back. Each row's net/url reading was measured with url.Parse of Go 1.27.3: for
// `postgres://u@localhost:5432@10.1.2.3/db` it reads the host 10.1.2.3 and writes back a URL of
// that host whose user name is all the text before the last `@`, for
// `postgres://evil.example?@localhost/db` the host evil.example, and for
// `postgres://localhost?host=10.1.2.3&x=@localhost/db` the host localhost, as libpq does, with the
// query `host=10.1.2.3&x=@localhost/db`, which libpq reads as part of the user name. So the guard
// takes a DSN only where the two end the user information at one `@` and net/url's authority names
// the host and port libpq reads.
host.describe("require_loopback_url takes a DSN where Go's net/url reads libpq's host", () => {
  const taken: [string, string][] = [
    ["postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable", "127.0.0.1"],
    ["postgres://localhost:5433?sslmode=disable", "localhost"],
    ["postgres://[::1]:5433/db", "::1"],
    [`postgres://u:${password}%40%3F%23@localhost:5433/db`, "localhost"],
    ["postgres://localhost/db?application_name=a@b", "localhost"],
  ];
  for (const [dsn, host] of taken) {
    test(`${dsn} names ${host} for both`, () => {
      expect(urlGuard(dsn)).toEqual({ code: 0, host, refusal: "" });
    });
  }

  const refused: [string, string, string][] = [
    [
      "a second `@` ends net/url's user information",
      "postgres://u@localhost:5432@10.1.2.3/db",
      splitRefusal,
    ],
    [
      "a `?` before the `@` starts net/url's query",
      "postgres://evil.example?@localhost/db",
      splitRefusal,
    ],
    [
      "a host parameter hidden in libpq's user name reaches net/url's query",
      "postgres://localhost?host=10.1.2.3&x=@localhost/db",
      splitRefusal,
    ],
    [
      "a `?` in the user name hides the password from net/url",
      `postgres://u?x:${password}@localhost:5433/db`,
      splitRefusal,
    ],
    [
      "a `^` in the password, which url.Parse refuses there",
      `postgres://u:p^${password}@localhost:5433/db`,
      userinfoRefusal,
    ],
    [
      "a `|` in the password, which url.Parse refuses there",
      `postgres://u:p|${password}@localhost:5433/db`,
      userinfoRefusal,
    ],
    [
      "a space in the password, which libpq refuses before net/url could",
      `postgres://u:p ${password}@localhost:5433/db`,
      `${variable} is no connection string libpq can parse`,
    ],
    [
      "a host parameter libpq reads over the authority's",
      `postgres://u:${password}@10.1.2.3/db?host=localhost`,
      authorityRefusal("localhost", "the host 10.1.2.3"),
    ],
    [
      "a port parameter libpq reads over the authority's",
      `postgres://u:${password}@localhost:5433/db?port=6543`,
      authorityRefusal("localhost", "the host localhost with another port"),
    ],
    [
      "an empty authority",
      `postgres://u:${password}@/db?host=localhost`,
      authorityRefusal("localhost", "no host"),
    ],
    [
      "a second `:` libpq reads into the port",
      `postgres://u:${password}@localhost:1:5432/db`,
      authorityRefusal("localhost", "the host localhost:1"),
    ],
    [
      "an IPv4 address in brackets, which url.Parse refuses",
      `postgres://u:${password}@[127.0.0.1]:5433/db`,
      authorityRefusal("127.0.0.1", "no host and port it can parse"),
    ],
    [
      "a `#`, where net/url ends the URL",
      `postgres://legion_test:${password}#x@localhost/db`,
      `${variable} must hold no \`#\`: Go's net/url, which the run hands the DSN to, ends the` +
        " URL at the first `#`, where libpq reads on; write a `#` of a user name, a password or" +
        " a parameter as %23",
    ],
    [
      "a keyword/value string, from which net/url reads no host",
      `host=localhost port=5433 user=legion_test password=${password}`,
      `${variable} must be a postgres:// or postgresql:// URL: libpq reads the host localhost` +
        " from it, and Go's net/url, which the run hands the DSN to, reads no host from a" +
        " keyword/value string",
    ],
    [
      "a remote host, which host mode refuses first",
      `postgres://legion_test:${password}@db.prod.example:5432/postgres`,
      `${variable} must name 127.0.0.1, localhost or ::1: libpq reads the host db.prod.example,` +
        ` and ${what}`,
    ],
  ];
  for (const [name, dsn, refusal] of refused) {
    test(`${name} is refused, and no password is printed`, () => {
      const answer = urlGuard(dsn);
      expect(answer).toEqual({ code: 1, host: "", refusal });
      expect(answer.refusal).not.toContain(password);
    });
  }
});

/** The shell a traced case runs: the lib sourced, then the case's CALL under `set -x`, with the
 *  DSN in the environment as `variable` and stand-ins for python3 and psql first on PATH. $1 is
 *  the checkout, and $2 the call. */
const tracedRig = `set -euo pipefail
. "$1/scripts/e2e/lib/loopback-dsn.sh"
set -x
eval "$2"
set +x
printf '%s\\n' "\${answer-}"
`;
const scratch = temporaryDirectories("loopback-dsn-test");

/** Runs call under `set -x` (tracedRig), where python3 prints 127.0.0.1 and psql prints the
 *  connection string it was given and succeeds, with dsn in `variable`: its exit status, the trace
 *  (its stderr) and its stdout, which is what psql printed where the call leaves psql's stdout
 *  alone, then what the call assigned `answer`. */
function traced(call: string, dsn: string): { code: number; trace: string; answer: string } {
  const bin = scratch();
  const standIns: [string, string][] = [
    ["python3", "echo 127.0.0.1"],
    ["psql", `printf '%s\\n' "$1"`],
  ];
  for (const [name, body] of standIns) {
    writeFileSync(join(bin, name), `#!/bin/sh\n${body}\n`);
    chmodSync(join(bin, name), 0o755);
  }
  const run = Bun.spawnSync(["bash", "-c", tracedRig, "traced", root, call], {
    env: { ...process.env, PATH: `${bin}:${process.env.PATH}`, [variable]: dsn },
    stderr: "pipe",
    stdout: "pipe",
  });
  return {
    code: run.exitCode,
    trace: run.stderr.toString(),
    answer: run.stdout.toString().trim(),
  };
}

// Each helper turns the shell's xtrace off for itself, so under `bash -x` the DSN's password is
// on no line of its own trace. A caller's own line that passes the DSN still carries it, which
// require_loopback_env, require_loopback_url_env, run_database_url_env and psql_env avoid by
// taking the variable's name: their calls hold no DSN at all.
describe("lib/loopback-dsn.sh's helpers trace no DSN of their own", () => {
  const dsn = `postgres://legion_test:${password}@127.0.0.1:5433/postgres?sslmode=disable`;

  const byName: [string, string][] = [
    ["require_loopback_env", `require_loopback_env answer ${variable} "${what}"`],
    ["require_loopback_url_env", `require_loopback_url_env answer ${variable} "${what}"`],
    ["run_database_url_env", `run_database_url_env answer ${variable} ppd_1 "${what}"`],
  ];
  for (const [name, call] of byName) {
    test(`${name} reads the DSN by its variable's name, and the trace holds none of it`, () => {
      const run = traced(call, dsn);
      expect(run.trace).toContain(`+ ${name} answer ${variable} `);
      expect(run.trace).not.toContain(password);
      expect(run.code).toBe(0);
      expect(run.answer).toBe("127.0.0.1");
    });
  }

  test("psql_env reads the DSN by its variable's name, and the trace holds none of it", () => {
    const run = traced(`psql_env ${variable} -X -q -c "select 1"`, dsn);
    expect(run.trace).toContain(`+ psql_env ${variable} -X -q -c 'select 1'`);
    expect(run.trace).not.toContain(password);
    expect(run.code).toBe(0);
    // The stand-in psql printed the connection string it was given, which is the DSN itself.
    expect(run.answer).toBe(dsn);
  });

  const callers: [string, string][] = [
    ["require_loopback_dsn", `require_loopback_dsn answer ${variable} "$${variable}" "${what}"`],
    ["require_loopback_url", `require_loopback_url answer ${variable} "$${variable}" "${what}"`],
    ["run_database_url", `run_database_url answer ${variable} "$${variable}" ppd_1 "${what}"`],
    ["empty_public_schema", `empty_public_schema "$${variable}"`],
  ];
  for (const [name, call] of callers) {
    test(`${name} holds the password on its caller's line alone`, () => {
      const run = traced(call, dsn);
      const holding = run.trace.split("\n").filter((line) => line.includes(password));
      expect(holding.length).toBe(1);
      // The case's call runs through eval, which traces it one `+` deeper than eval's own line.
      expect(holding[0]).toMatch(new RegExp(`^\\++ ${name} `));
      expect(run.code).toBe(0);
    });
  }
});

// These cases execute the entrypoints themselves and the real libpq guard. Go, psql, the optional
// bun install and service binaries are stand-ins. The env recorder delegates to the real env.
// The child environment is built from scratch, so no live credential or service is reachable.
const proofTools = [
  "bash",
  "sh",
  "python3",
  "env",
  "dirname",
  "mktemp",
  "mkdir",
  "tee",
  "awk",
  "sed",
  "paste",
  "grep",
  "rm",
];
const proofPrograms = new Map(proofTools.map((name) => [name, hostTool(name)] as const));
const proofHost = hostGate({ programs: proofTools });
const canary = "synthetic_dsn_password_7c314b";
const proofDsn = (hostname: string) =>
  `postgres://legion_test:${canary}@${hostname}/postgres?sslmode=disable`;

const proofs = [
  {
    script: "dispatch-broker.sh",
    databaseVariable: "BROKER_TEST_DATABASE_URL",
  },
  {
    script: "dispatch-served-addresses.sh",
    databaseVariable: "DISPATCH_TEST_DATABASE_URL",
  },
];

type ProofChild = { argv: string[]; dsn: string | null; tmpdir: string };

function tracedProof(
  proof: (typeof proofs)[number],
  dsn: string,
  options: { xtrace?: boolean; childStatus?: number } = {}
) {
  const directory = scratch();
  const bin = join(directory, "bin");
  mkdirSync(bin);
  for (const [name, path] of proofPrograms) {
    if (path !== null && name !== "env") symlinkSync(path, join(bin, name));
  }
  const recorder = join(directory, "record.py");
  writeFileSync(
    recorder,
    `import json
import os
import re
from pathlib import Path
import sys

tool = Path(sys.argv[1]).name
args = sys.argv[2:]
record = {"argv": sys.argv[1:]}
if tool == "go":
    record["dsn"] = os.environ.get(os.environ["PROOF_DATABASE_VARIABLE"])
    record["tmpdir"] = os.environ["TMPDIR"]
Path(os.environ["PROOF_RECORD_DIR"], tool + ".json").write_text(json.dumps(record))
if tool == "env":
    binary = os.environ["PROOF_REAL_ENV"]
    os.execv(binary, [binary, *args])
if "test" not in args or "-run" not in args:
    sys.exit("unexpected Go build or invocation")
pattern = args[args.index("-run") + 1]
names = re.findall(r'Test\\w+', pattern)
if not names:
    sys.exit("Go test pattern contains no literal Test name")
for name in names:
    print("    --- PASS: " + name + "/synthetic (0.00s)")
    print("--- PASS: " + name + " (0.00s)")
sys.exit(int(os.environ["PROOF_CHILD_STATUS"]))
`
  );
  const standIns: [string, string][] = [
    ["go", `exec python3 "$PROOF_RECORDER" "$0" "$@"`],
    ["env", `exec python3 "$PROOF_RECORDER" "$0" "$@"`],
    ["bun", `[ "$#" -eq 1 ] && [ "$1" = install ]`],
    ["psql", `echo "unexpected psql invocation" >&2; exit 91`],
    ["service", `echo "unexpected service invocation" >&2; exit 92`],
  ];
  for (const [name, body] of standIns) {
    writeFileSync(join(bin, name), `#!/bin/sh\n${body}\n`);
    chmodSync(join(bin, name), 0o755);
  }
  const service = join(bin, "service");
  const flagsFile = join(directory, "flags");
  // Keep the entrypoint as $0 so sourcing preserves its root resolution. Record the caller's
  // xtrace bit before EXIT cleanup runs, without depending on any particular traced command.
  const run = Bun.spawnSync(
    [
      join(bin, "bash"),
      ...(options.xtrace === false ? [] : ["-x"]),
      "-c",
      `source "$0"
printf '%s' "$-" > "$PROOF_FLAGS_FILE"`,
      join(root, "scripts/e2e", proof.script),
    ],
    {
      cwd: root,
      env: {
        HOME: directory,
        PATH: bin,
        TMPDIR: directory,
        XDG_CACHE_HOME: join(directory, "cache"),
        LC_ALL: "C",
        LEGION_TEST_PG_DSN: dsn,
        DISPATCH_BIN: service,
        BASE_BIN: service,
        ISSUER_BIN: service,
        PROOF_RECORDER: recorder,
        PROOF_RECORD_DIR: directory,
        PROOF_DATABASE_VARIABLE: proof.databaseVariable,
        PROOF_REAL_ENV: proofPrograms.get("env") ?? undefined,
        PROOF_CHILD_STATUS: String(options.childStatus ?? 0),
        PROOF_FLAGS_FILE: flagsFile,
      },
      stderr: "pipe",
      stdout: "pipe",
    }
  );
  const childFile = join(directory, "go.json");
  const envFile = join(directory, "env.json");
  const child: ProofChild | undefined = existsSync(childFile)
    ? JSON.parse(readFileSync(childFile, "utf8"))
    : undefined;
  const envArgv: string[] = existsSync(envFile)
    ? JSON.parse(readFileSync(envFile, "utf8")).argv
    : [];
  return {
    code: run.exitCode,
    trace: run.stderr.toString(),
    stdout: run.stdout.toString(),
    child,
    envArgv,
    flags: existsSync(flagsFile) ? readFileSync(flagsFile, "utf8") : undefined,
  };
}

function expectNoCanary(run: ReturnType<typeof tracedProof>) {
  expect(run.trace).not.toContain(canary);
  expect(run.stdout).not.toContain(canary);
  expect(run.envArgv.join("\n")).not.toContain(canary);
  if (run.child !== undefined) {
    expect(run.child.argv.join("\n")).not.toContain(canary);
  }
}

host.describe("proof entrypoints keep DSNs out of traces and argv", () => {
  for (const proof of proofs) {
    proofHost.test(`${proof.script} refuses a remote DSN without tracing credentials`, () => {
      const run = tracedProof(proof, proofDsn("db.example.test"));
      expect(run.code).not.toBe(0);
      expectNoCanary(run);
      expect(run.child).toBeUndefined();
    });

    proofHost.test(`${proof.script} passes the DSN through the test child's environment`, () => {
      const dsn = proofDsn("127.0.0.1");
      const run = tracedProof(proof, dsn);
      expectNoCanary(run);
      expect(run.code).toBe(0);
      expect(run.child?.dsn).toBe(dsn);
      expect(run.flags).toBeDefined();
      expect(run.flags).toContain("x");
      if (proof.script === "dispatch-served-addresses.sh") {
        expect(run.stdout).toMatch(/^\++ go -C /m);
        expect(run.child?.tmpdir).toBeDefined();
        expect(existsSync(run.child?.tmpdir ?? "")).toBe(false);
      }
    });

    proofHost.test(`${proof.script} keeps tracing off when its caller left it off`, () => {
      const dsn = proofDsn("127.0.0.1");
      const run = tracedProof(proof, dsn, { xtrace: false });
      expect(run.code).toBe(0);
      expect(run.child?.dsn).toBe(dsn);
      expect(run.flags).toBeDefined();
      expect(run.flags).not.toContain("x");
      expectNoCanary(run);
      if (proof.script === "dispatch-served-addresses.sh") {
        expect(run.stdout).not.toMatch(/^\++ go -C /m);
      }
    });

    proofHost.test(`${proof.script} keeps credentials private when the test child fails`, () => {
      const dsn = proofDsn("127.0.0.1");
      const run = tracedProof(proof, dsn, { childStatus: 7 });
      expect(run.child?.dsn).toBe(dsn);
      expectNoCanary(run);
    });
  }
});

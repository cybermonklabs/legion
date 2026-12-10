import { describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { rowGuard, runBounded } from "./bounds";
import { bash, closedPort, curl } from "./host-fixtures";

const directories = temporaryDirectories("dispatch-request");

function read(file: string): string {
  try {
    return readFileSync(file, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return "";
    throw error;
  }
}

const accepted = { ok: true };
const unauthenticated = { code: "UNAUTHENTICATED" };
const bearer = "fixture-accepted-bearer";
const cookie = "session=fixture-accepted-cookie";
const origin = "https://dispatch.example";
const bearerArgs = ["--bearer-file", "bearer header"];
const cookieArgs = ["--cookie-file", "cookie header", "--origin", origin];
const bearerFile = (token: string) => ({ "bearer header": `Authorization: Bearer ${token}\n` });
const cookieFile = (value: string) => ({ "cookie header": `Cookie: ${value}\n` });

interface Seen {
  readonly method: string;
  readonly path: string;
  readonly headers: Headers;
  readonly body: string;
}

async function withDispatch(
  expected: { authorization?: string; cookie?: string; origin?: string },
  run: (url: string, seen: readonly Seen[]) => Promise<void>
): Promise<void> {
  const seen: Seen[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { method, headers } = request;
      const { pathname, search } = new URL(request.url);
      seen.push({ method, path: pathname + search, headers, body: await request.text() });
      if (
        headers.get("authorization") !== (expected.authorization ?? null) ||
        headers.get("cookie") !== (expected.cookie ?? null) ||
        headers.get("origin") !== (expected.origin ?? null)
      ) {
        return Response.json(unauthenticated, { status: 401 });
      }
      return Response.json(accepted);
    },
  });
  try {
    await run(`${server.url.origin}/api/v1/fixture?view=all`, seen);
  } finally {
    await server.stop(true);
  }
}

// Record exactly the arguments handed to curl, then send the request with the real binary.
const shell = `
. "$1"
real_curl=$2
curl_args=$3
shift 3
curl() {
  printf '%s\\0' "$@" >"$curl_args" || return
  command "$real_curl" "$@"
}
dispatch_request "$@"
`;

async function send(url: string, options: readonly string[], files: Record<string, string> = {}) {
  const dir = directories();
  for (const [name, content] of Object.entries(files)) {
    writeFileSync(join(dir, name), content, { mode: 0o600 });
  }
  const argsFile = join(dir, "curl-argv");
  const out = join(dir, "reply body");
  const err = join(dir, "curl error");
  const result = await runBounded({
    argv: [
      bash,
      "-uc",
      shell,
      "dispatch-request-test",
      join(import.meta.dir, "lib.sh"),
      curl,
      argsFile,
      out,
      url,
      "--max-time",
      "5",
      "--no-proxy",
      ...options,
    ],
    bound: "short",
    cwd: dir,
    from: import.meta.url,
  });
  return {
    ...result,
    argv: read(argsFile).split("\0").slice(0, -1),
    body: read(out),
    curlError: read(err),
  };
}

describe.skipIf(skipWithout("bash", "curl"))("the shell Dispatch request function", () => {
  test(
    "dispatch_request sends the bearer of its header file and no argument holds it",
    () =>
      withDispatch({ authorization: `Bearer ${bearer}` }, async (url, seen) => {
        const run = await send(url, bearerArgs, bearerFile(bearer));
        expect(run).toMatchObject({ code: 0, stdout: "200", stderr: "" });
        expect(seen).toHaveLength(1);
        expect(seen[0]?.headers.get("authorization")).toBe(`Bearer ${bearer}`);
        expect(run.argv.join("\n")).not.toContain(bearer);
        expect(run.argv).toEqual([
          "-q",
          "-sS",
          "-g",
          "-o",
          expect.stringMatching(/\/reply body$/),
          "--max-time",
          "5",
          "--noproxy",
          "*",
          "-H",
          "@bearer header",
          "-w",
          "%{http_code}",
          "--",
          url,
        ]);
      }),
    rowGuard("short")
  );

  test(
    "sends the cookie with the Origin beside it",
    () =>
      withDispatch({ cookie, origin }, async (url, seen) => {
        const run = await send(url, cookieArgs, cookieFile(cookie));
        expect(run).toMatchObject({ code: 0, stdout: "200" });
        expect(seen).toHaveLength(1);
        expect(seen[0]?.headers.get("cookie")).toBe(cookie);
        expect(seen[0]?.headers.get("origin")).toBe(origin);
        expect(run.argv.join("\n")).not.toContain(cookie);
        expect(run.argv).toContain("@cookie header");
      }),
    rowGuard("short")
  );

  test(
    "sends no credential",
    () =>
      withDispatch({}, async (url, seen) => {
        const run = await send(url, ["--no-credential"]);
        expect(run).toMatchObject({ code: 0, stdout: "200" });
        expect(seen).toHaveLength(1);
        expect(seen[0]).toMatchObject({
          method: "GET",
          path: "/api/v1/fixture?view=all",
          body: "",
        });
        expect(seen[0]?.headers.get("authorization")).toBeNull();
        expect(seen[0]?.headers.get("cookie")).toBeNull();
        expect(run.argv).not.toContain("-X");
      }),
    rowGuard("short")
  );

  test(
    "refuses none or two credentials, a cookie without Origin, and Origin without a cookie; exits 2",
    () =>
      withDispatch({}, async (url, seen) => {
        const cases = [
          { options: [], diagnostic: "choose a credential" },
          {
            options: [...bearerArgs, "--no-credential"],
            diagnostic:
              "choose exactly one credential option (got --bearer-file and --no-credential)",
          },
          {
            options: [...bearerArgs, ...cookieArgs],
            diagnostic:
              "choose exactly one credential option (got --bearer-file and --cookie-file)",
          },
          { options: cookieArgs.slice(0, 2), diagnostic: "--cookie-file requires --origin" },
          {
            options: [...bearerArgs, "--origin", origin],
            diagnostic: "--origin goes with --cookie-file",
          },
          {
            options: ["--no-credential", "--origin", origin],
            diagnostic: "--origin goes with --cookie-file",
          },
        ];
        const results = await Promise.all(
          cases.map(async ({ options, diagnostic }) => ({
            run: await send(url, options, { ...bearerFile(bearer), ...cookieFile(cookie) }),
            diagnostic,
          }))
        );
        for (const { run, diagnostic } of results) {
          expect(run).toMatchObject({ code: 2, stdout: "", argv: [], body: "" });
          expect(run.stderr).toContain(diagnostic);
        }
        expect(seen).toEqual([]);
      }),
    rowGuard({ atOnce: ["short", "short", "short", "short", "short", "short"] })
  );

  test(
    "writes the body to OUT and prints the status and time_total its write-out names",
    () =>
      withDispatch({}, async (url, seen) => {
        const run = await send(url, [
          "--no-credential",
          "--write-out",
          "%{http_code} %{time_total}\\n",
        ]);
        expect(run.code).toBe(0);
        expect(run.stdout).toMatch(/^200 [0-9]+\.[0-9]+\n$/);
        expect(run.body).toBe(JSON.stringify(accepted));
        expect(seen).toHaveLength(1);
      }),
    rowGuard("short")
  );

  test(
    "passes the method, the JSON body, compression and the user agent",
    () =>
      withDispatch({}, async (url, seen) => {
        const body = '{"action":"fixture"}\n';
        const run = await send(
          url,
          [
            "--no-credential",
            "--method",
            "PATCH",
            "--json-file",
            "payload.json",
            "--compressed",
            "--user-agent",
            "dispatch-request-test",
          ],
          { "payload.json": body }
        );
        expect(run).toMatchObject({ code: 0, stdout: "200" });
        expect(seen).toHaveLength(1);
        expect(seen[0]).toMatchObject({ method: "PATCH", body });
        expect(seen[0]?.headers.get("content-type")).toBe("application/json");
        expect(seen[0]?.headers.get("accept-encoding")).toContain("gzip");
        expect(seen[0]?.headers.get("user-agent")).toBe("dispatch-request-test");
        expect(run.argv).toContain("@payload.json");
      }),
    rowGuard("short")
  );

  test(
    "passes each --header to curl as one -H argument, and the stand-in receives it as sent",
    () =>
      withDispatch({}, async (url, seen) => {
        const run = await send(url, [
          "--no-credential",
          "--header",
          "Dispatch-Trees: 1",
          "--header",
          "X-Fixture: two words: and a colon",
        ]);
        expect(run).toMatchObject({ code: 0, stdout: "200", stderr: "" });
        expect(seen).toHaveLength(1);
        expect(seen[0]?.headers.get("dispatch-trees")).toBe("1");
        expect(seen[0]?.headers.get("x-fixture")).toBe("two words: and a colon");
        expect(run.argv).toEqual([
          "-q",
          "-sS",
          "-g",
          "-o",
          expect.stringMatching(/\/reply body$/),
          "--max-time",
          "5",
          "--noproxy",
          "*",
          "-H",
          "Dispatch-Trees: 1",
          "-H",
          "X-Fixture: two words: and a colon",
          "-w",
          "%{http_code}",
          "--",
          url,
        ]);
      }),
    rowGuard("short")
  );

  test(
    "refuses a --header with no colon, and one that names Authorization or Cookie in any case; exits 2 and sends nothing",
    () =>
      withDispatch({}, async (url, seen) => {
        const noColon = "--header takes Name: value, and its value holds no colon";
        const cases = [
          { header: "Dispatch-Trees 1", diagnostic: noColon },
          { header: `Bearer ${bearer}`, diagnostic: noColon },
          {
            header: `Authorization: Bearer ${bearer}`,
            diagnostic: "--header takes no Authorization header",
          },
          {
            header: ` aUtHoRiZaTiOn : Bearer ${bearer}`,
            diagnostic: "--header takes no aUtHoRiZaTiOn header",
          },
          { header: `Cookie: ${cookie}`, diagnostic: "--header takes no Cookie header" },
          { header: `COOKIE: ${cookie}`, diagnostic: "--header takes no COOKIE header" },
        ];
        const results = await Promise.all(
          cases.map(async ({ header, diagnostic }) => ({
            run: await send(url, ["--no-credential", "--header", header]),
            diagnostic,
          }))
        );
        for (const { run, diagnostic } of results) {
          expect(run).toMatchObject({ code: 2, stdout: "", argv: [], body: "" });
          expect(run.stderr).toContain(diagnostic);
          expect(run.stderr).not.toContain(bearer);
          expect(run.stderr).not.toContain(cookie);
        }
        expect(seen).toEqual([]);
      }),
    rowGuard({ atOnce: ["short", "short", "short", "short", "short", "short"] })
  );

  test(
    "a wrong bearer in the header file reaches the stand-in as that wrong bearer, and the caller reads 401",
    () =>
      withDispatch({ authorization: `Bearer ${bearer}` }, async (url, seen) => {
        const wrongBearer = "fixture-refused-bearer";
        const run = await send(url, bearerArgs, bearerFile(wrongBearer));
        expect(run).toMatchObject({
          code: 0,
          stdout: "401",
          body: JSON.stringify(unauthenticated),
        });
        expect(seen).toHaveLength(1);
        expect(seen[0]?.headers.get("authorization")).toBe(`Bearer ${wrongBearer}`);
      }),
    rowGuard("short")
  );

  test(
    "a wrong cookie with the right Origin reaches the stand-in as that wrong cookie, and the caller reads 401",
    () =>
      withDispatch({ cookie, origin }, async (url, seen) => {
        const wrongCookie = "session=fixture-refused-cookie";
        const run = await send(url, cookieArgs, cookieFile(wrongCookie));
        expect(run).toMatchObject({
          code: 0,
          stdout: "401",
          body: JSON.stringify(unauthenticated),
        });
        expect(seen).toHaveLength(1);
        expect(seen[0]?.headers.get("cookie")).toBe(wrongCookie);
        expect(seen[0]?.headers.get("origin")).toBe(origin);
      }),
    rowGuard("short")
  );

  test(
    "no credential reads 401 where the stand-in expects one",
    () =>
      withDispatch({ authorization: `Bearer ${bearer}` }, async (url, seen) => {
        const run = await send(url, ["--no-credential"]);
        expect(run).toMatchObject({
          code: 0,
          stdout: "401",
          body: JSON.stringify(unauthenticated),
        });
        expect(seen).toHaveLength(1);
        expect(seen[0]?.headers.get("authorization")).toBeNull();
        expect(seen[0]?.headers.get("cookie")).toBeNull();
      }),
    rowGuard("short")
  );

  test(
    "the right credential reads 200 in the same run",
    () =>
      withDispatch({ authorization: `Bearer ${bearer}` }, async (url, seen) => {
        const refused = await send(url, ["--no-credential"]);
        const allowed = await send(url, bearerArgs, bearerFile(bearer));
        expect([refused.stdout, allowed.stdout]).toEqual(["401", "200"]);
        expect(allowed).toMatchObject({ code: 0, body: JSON.stringify(accepted) });
        expect(seen.map(({ headers }) => headers.get("authorization"))).toEqual([
          null,
          `Bearer ${bearer}`,
        ]);
      }),
    rowGuard("short", "short")
  );

  test(
    "prints 000 and returns curl's status where no answer comes",
    async () => {
      const port = await closedPort();
      const run = await send(`http://127.0.0.1:${port}/healthz`, [
        "--no-credential",
        "--stderr",
        "curl error",
      ]);
      expect(run).toMatchObject({ code: 7, stdout: "000", stderr: "", body: "" });
      expect(run.curlError).toContain("curl: (7)");
    },
    rowGuard("short")
  );

  test(
    "prints 000 and returns curl's status where curl sends nothing: a header file or a JSON body it cannot read",
    () =>
      withDispatch({}, async (url, seen) => {
        const unreadable = [
          ["--bearer-file", "absent bearer header"],
          ["--cookie-file", "absent cookie header", "--origin", origin],
          ["--no-credential", "--method", "POST", "--json-file", "absent body.json"],
        ];
        for (const options of unreadable) {
          const run = await send(url, [...options, "--stderr", "curl error"]);
          expect(run).toMatchObject({ code: 26, stdout: "000", stderr: "", body: "" });
          expect(run.curlError).toContain("curl: option");
        }
        expect(seen).toEqual([]);
      }),
    rowGuard("short", "short", "short")
  );

  test(
    "prints 000 and returns non-zero, sending nothing, where its --stderr file cannot be opened",
    () =>
      withDispatch({}, async (url, seen) => {
        const run = await send(url, [
          "--no-credential",
          "--stderr",
          "no such directory/curl error",
        ]);
        expect(run).toMatchObject({ stdout: "000", argv: [], body: "" });
        expect(run.code).not.toBe(0);
        expect(seen).toEqual([]);
      }),
    rowGuard("short")
  );
});

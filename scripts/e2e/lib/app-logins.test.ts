import { beforeAll, describe, expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { type AppCredentialSource, appLogin, firstInstallationToken } from "./app-logins";
import {
  appPrivateKey,
  holdsNoKey,
  holdsNoToken,
  release,
  standInGitHub,
  tokenOf,
} from "./stand-in-github-fixtures";

function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

// Each row and hook waits on its own processes' exits and on the stand-in GitHub's answers, and on
// no clock of its own. The limit below is a hang guard, not a budget: the slowest row without a
// limit of its own took 3.41 s, and 30 s is about nine times that, so it fires only if a child
// never exits or the stand-in never answers. It is set before `standInGitHub` registers its hooks
// below: in Bun 1.4.4 a hook takes the default timeout of the moment it is registered, so a hook
// registered first keeps 5 s.
setDefaultTimeout(30_000);

// lib/app-logins.ts run as the stage proofs run it, against the stand-in GitHub of
// stand-in-github-fixtures.ts, which answers GraphQL's viewer and GET /apps/<slug> under an
// installation token of one of its Apps, and the two App-JWT routes a key-configured App is
// proved through to a request signed with that App's own key; it refuses every other request,
// GET /app among them.
const { url: standIn, seen, verified, mintBodies, dir } = standInGitHub("app-logins-test");
const script = join(import.meta.dir, "app-logins.ts");
// The home every child of this file runs under, so none of them reads the caller's.
const home = join(dir, "home");
// The PATH every child of this file gets: the caller's, behind this Bun's own directory. A child
// shell runs `bun` by name under `home`, where a `bun` that is a mise shim has no version ("bun is
// not a valid shim").
const childPath = `${dirname(process.execPath)}:${process.env.PATH ?? ""}`;

const releaseIDs = [101, 202, 303, 404, 505];
// The stand-in Apps whose own key a row puts behind a private_key_command.
const keyIDs = [101, 202, 404, 505];
// The home, the releases and the keys this file's children read, staged before the first row:
// `dir` is reserved where `standInGitHub` was called and made by the hook that reservation
// registered, so a run that selects no row of this file stages nothing and leaves nothing behind.
beforeAll(() => {
  mkdirSync(home);
  for (const id of releaseIDs) {
    writeFileSync(join(dir, `release-${id}.json`), release({ sjawhar: tokenOf(id) }));
  }
  for (const id of keyIDs) {
    writeFileSync(join(dir, `key-${id}.pem`), appPrivateKey(id), { mode: 0o600 });
  }
});

let configs = 0;
function config(implement: string, review: string): string {
  const path = join(dir, `legion-${++configs}.yaml`);
  writeFileSync(
    path,
    `project: ACME\ngithub_apps:\n  implement:\n${implement}\n  review:\n${review}\n`
  );
  return path;
}
const app = (id: string, command = `cat ${shellQuote(join(dir, `release-${id}.json`))}`) =>
  `    app_id: "${id}"\n    token_command: ${JSON.stringify(command)}`;
/** The `github_apps` entry of an App proved from its key: its id and a private_key_command that
 * reads that App's PEM out of a file of this test's own, the `cat --` shape
 * lib/github-apps.sh writes under --key-dir. */
const keyApp = (id: string, command = `cat -- ${shellQuote(join(dir, `key-${id}.pem`))}`) =>
  `    app_id: "${id}"\n    private_key_command: ${JSON.stringify(command)}`;

// The run is asynchronous: the stand-in GitHub answers from this test's own event loop. The child
// gets PATH, a home of the test's own and `env`, never the caller's whole environment. The helper
// is given stdin, so a token command that inherited it would read `stdin-leak` where the
// closed-stdin case expects nothing.
async function run(path: string, env: Record<string, string> = {}) {
  const child = Bun.spawn([process.execPath, script, path, standIn], {
    env: { PATH: childPath, HOME: home, ...env },
    stdin: new Blob(["stdin-leak"]),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout: stdout.trim(), stderr: stderr.trim() };
}

// A failure names the App it could not read by its role and app id, on one line of stderr.
const namesApp = (role: string, id: string) => new RegExp(`\\b${role} App\\b.*\\bapp_id ${id}\\b`);

describe("app-logins.ts", () => {
  test("prints each App's bot login from GraphQL's viewer, proved by GET /apps/<slug> under its own token", async () => {
    seen.length = 0;
    const { code, stdout, stderr } = await run(config(app("101"), app("202")));
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual({
      implement: "example-implement[bot]",
      review: "example-review[bot]",
    });
    // No JWT route is asked: the proof holds no key.
    expect(seen).toEqual([
      "POST /graphql",
      "GET /apps/example-implement",
      "POST /graphql",
      "GET /apps/example-review",
    ]);
    holdsNoToken(stdout);
  });

  test("an App whose id is not the configured one is refused, naming both ids and no token", async () => {
    const { code, stdout, stderr } = await run(config(app("101"), app("404")));
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toMatch(namesApp("review", "404"));
    expect(stderr).toContain("answered App id 405, want 404");
    holdsNoToken(stderr);
  });

  test("the implement App can serve the review role when it has pull request write", async () => {
    const source: AppCredentialSource = {
      appId: "101",
      kind: "token_command",
      command: `cat ${shellQuote(join(dir, "release-101.json"))}`,
    };
    expect(await appLogin("review", source, standIn)).toBe("example-implement[bot]");
  });

  test("a review App without pull request write is refused", async () => {
    const { code, stdout, stderr } = await run(
      config(app("202", `cat ${shellQuote(join(dir, "release-202.json"))}`), app("505"))
    );
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toMatch(namesApp("review", "505"));
    expect(stderr).toContain('answered permissions.pull_requests "read", want write');
    holdsNoToken(stderr);
  });

  test("a token command that fails is named by its field, exit code and stderr, its stdout never quoted", async () => {
    const { code, stderr } = await run(
      config(app("101", `echo ${tokenOf(101)}; echo grant denied >&2; exit 3`), app("202"))
    );
    expect(code).toBe(1);
    // The stderr reaches the operator as it is written, then again in the failure.
    expect(stderr).toBe(
      "grant denied\napp-logins: the implement App (app_id 101): github_apps.implement.token_command failed (exit 3): grant denied"
    );
    holdsNoToken(stderr);
  });

  test("a token command runs as the daemon runs it: no NATS seed, stdin closed, owner and read-only set empty, and no inherited LEGION_GITHUB_ value", async () => {
    // An unset variable prints `unset`, so a set-empty owner and read-only flag each print
    // nothing. The third name is any name under the LEGION_GITHUB_ prefix that no mint sets: the
    // runner drops what it inherited there, as the daemon does, so a command never reads a
    // narrowing value no mint gave it. The name this change deleted is one such name, and it is
    // written nowhere in this tree (INFRA-2543 R7), which is why this row writes another.
    const probe =
      // biome-ignore lint/suspicious/noTemplateCurlyInString: a shell parameter expansion, not a template
      'printf "%s|%s|%s|%s|%s|%s|%s" "$NATS_NKEY_SEED" "$NATS_DAEMON_NKEY_SEED" "$NATS_NKEY_SEED_FILE" "${LEGION_GITHUB_OWNER-unset}" "${LEGION_GITHUB_READ_ONLY-unset}" "${LEGION_GITHUB_INHERITED-unset}" "$(cat)" >&2; exit 4';
    const { code, stderr } = await run(config(app("101", probe), app("202")), {
      NATS_NKEY_SEED: "pane-seed",
      NATS_DAEMON_NKEY_SEED: "daemon-seed",
      NATS_NKEY_SEED_FILE: "/seed-file",
      LEGION_GITHUB_OWNER: "leaked-owner",
      LEGION_GITHUB_READ_ONLY: "1",
      LEGION_GITHUB_INHERITED: "leaked-owner/leaked-repo",
    });
    expect(code).toBe(1);
    expect(stderr).toBe(
      "||/seed-file|||unset|app-logins: the implement App (app_id 101): github_apps.implement.token_command failed (exit 4): ||/seed-file|||unset|"
    );
  });

  test("output that is no release, an expired token, or no installation is refused without quoting it", async () => {
    const cases: [string, string][] = [
      [`echo '{"token":"${tokenOf(101)}"'`, "printed no release"],
      [`echo '${release({ sjawhar: tokenOf(101) }, "2000-01-01T00:00:00Z")}'`, "expired at"],
      [`echo '{"installations":{}}'`, "released no installation"],
    ];
    for (const [command, want] of cases) {
      const { code, stderr } = await run(config(app("101", command), app("202")));
      expect(code).toBe(1);
      expect(stderr).toMatch(namesApp("implement", "101"));
      expect(stderr).toContain(want);
      holdsNoToken(stderr);
    }
  });

  // As the daemon's own reader is proved (internal/appauth,
  // TestTokenModeReleaseKeysAreGitHubLogins): a managed user's login, which ends in
  // `_<shortcode>`, is read like any other, up to GitHub's 39 characters, and so is one that merely
  // opens like a token while holding no token form. What no login can be is refused by the one
  // message that names no key, a token form shorter than a real token among them, which the
  // underscore a login holds would otherwise let through, so no refusal quotes what may be a token.
  test("a release keyed by a managed user's login is read, and a key no login can be is refused without naming it", () => {
    const field = "github_apps.implement.token_command";
    const now = new Date("2026-11-16T12:00:00Z");
    for (const owner of ["mona-cat_octo", "Mona-Cat_Octo", "ghs_acme", "a".repeat(39)]) {
      expect(firstInstallationToken(release({ [owner]: tokenOf(101) }), field, now), owner).toBe(
        tokenOf(101)
      );
    }
    for (const owner of [
      "a.b",
      "a/b",
      "-acme",
      "_acme",
      "a".repeat(40),
      "",
      "ghs_0123456789abcdef",
      "github_pat_0123456789abcdef",
    ]) {
      let refusal = "";
      try {
        firstInstallationToken(release({ [owner]: tokenOf(101) }), field, now);
      } catch (error) {
        refusal = (error as Error).message;
      }
      expect(refusal, JSON.stringify(owner)).toBe(
        `${field} released an installation whose account is not a GitHub login`
      );
    }
  });

  test("a token GitHub refuses is named by the App and GitHub's status, its echo of the token masked", async () => {
    const unknown = join(dir, "release-unknown.json");
    writeFileSync(unknown, release({ sjawhar: "ghs_unknown_token" }));
    const { code, stderr } = await run(
      config(app("101", `cat ${shellQuote(unknown)}`), app("202"))
    );
    expect(code).toBe(1);
    expect(stderr).toMatch(namesApp("implement", "101"));
    expect(stderr).toContain("401");
    expect(stderr).not.toContain("ghs_unknown_token");
  });

  test("a token that acts as a person, not an App's bot, is refused", async () => {
    const { code, stderr } = await run(config(app("101"), app("303")));
    expect(code).toBe(1);
    expect(stderr).toMatch(namesApp("review", "303"));
    expect(stderr).toContain("acts as a-person, not an App's bot");
  });

  test("two roles on one App are refused, as the daemon refuses them at boot", async () => {
    const { code, stderr } = await run(config(app("202"), app("202")));
    expect(code).toBe(1);
    expect(stderr).toContain("both github_apps roles are the App example-review[bot]");
  });

  // Both roles can use the same App when the configuration enables that mode.
  test("two roles on one App are taken where github_apps sets one_app_for_both_roles: true, and refused where it does not", async () => {
    const oneApp = (setting: string) => {
      const path = join(dir, `legion-${++configs}.yaml`);
      writeFileSync(
        path,
        `project: ACME\ngithub_apps:\n  implement:\n${app("202")}\n  review:\n${app("202")}\n${setting}`
      );
      return path;
    };
    const taken = await run(oneApp("  one_app_for_both_roles: true\n"));
    expect(taken.stderr).toBe("");
    expect(taken.code).toBe(0);
    expect(JSON.parse(taken.stdout)).toEqual({
      implement: "example-review[bot]",
      review: "example-review[bot]",
    });
    holdsNoToken(taken.stdout);
    for (const setting of ["", "  one_app_for_both_roles: false\n"]) {
      const refused = await run(oneApp(setting));
      expect(refused.code).toBe(1);
      expect(refused.stdout).toBe("");
      expect(refused.stderr).toContain(
        "both github_apps roles are the App example-review[bot]: the workflow needs two, unless github_apps.one_app_for_both_roles is true"
      );
    }
  });

  // The daemon reads a block that turns one_app_for_both_roles on and leaves the review role out
  // as the review role working as the implement App (internal/config, readGitHubApps), so the
  // proof does too: it proves that App for both roles, each against its own role's permission.
  // Without the setting the review role is required, as the daemon requires it.
  test("a block that leaves the review role out under one_app_for_both_roles proves the implement App for both roles", async () => {
    const leftOut = (setting: string) => {
      const path = join(dir, `legion-${++configs}.yaml`);
      writeFileSync(path, `project: ACME\ngithub_apps:\n${setting}  implement:\n${app("202")}\n`);
      return path;
    };
    const taken = await run(leftOut("  one_app_for_both_roles: true\n"));
    expect(taken.stderr).toBe("");
    expect(taken.code).toBe(0);
    expect(JSON.parse(taken.stdout)).toEqual({
      implement: "example-review[bot]",
      review: "example-review[bot]",
    });
    holdsNoToken(taken.stdout);
    const refused = await run(leftOut(""));
    expect(refused.code).toBe(1);
    expect(refused.stdout).toBe("");
    expect(refused.stderr).toContain("github_apps.review.app_id is not set");
  });

  // The key path, which lib/github-apps.sh writes for the review role: the App's own key behind
  // a private_key_command, out of which this mints the App's installation token and then proves
  // exactly what the token path proves.
  test("an App proved from its key prints its bot login, its two JWT routes asked before the viewer", async () => {
    seen.length = 0;
    mintBodies.length = 0;
    const { code, stdout, stderr } = await run(config(app("101"), keyApp("202")));
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual({
      implement: "example-implement[bot]",
      review: "example-review[bot]",
    });
    // The token path's two reads, then the key path's four: the App JWT lists the App's
    // installations and mints that installation's token, each asked once for that role, and the
    // viewer and GET /apps/<slug> follow under the token it minted.
    expect(seen).toEqual([
      "POST /graphql",
      "GET /apps/example-implement",
      "GET /app/installations",
      "POST /app/installations/2020/access_tokens",
      "POST /graphql",
      "GET /apps/example-review",
    ]);
    expect(mintBodies).toEqual([{ permissions: { metadata: "read" } }]);
    holdsNoToken(stdout);
    holdsNoKey(stdout, keyIDs);
  });

  test("an App whose GET /apps/<slug> answers another id is refused from its key too, naming both ids", async () => {
    const { code, stdout, stderr } = await run(config(app("101"), keyApp("404")));
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toMatch(namesApp("review", "404"));
    expect(stderr).toContain("answered App id 405, want 404");
    // The field the credential was read from is the one the message names.
    expect(stderr).toContain(
      "github_apps.review.private_key_command's key minted another App's token"
    );
    holdsNoToken(stderr);
    holdsNoKey(stderr, keyIDs);
  });

  test("an App without its role's write permission is refused from its key", async () => {
    // The review role uses an App without pull request write.
    const { code, stdout, stderr } = await run(config(app("202"), keyApp("505")));
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toMatch(namesApp("review", "505"));
    expect(stderr).toContain('answered permissions.pull_requests "read", want write');
    holdsNoToken(stderr);
    holdsNoKey(stderr, keyIDs);
  });

  test("a key command that fails is named by its field, exit code and stderr, its key never quoted", async () => {
    // It prints the key on stdout before it fails, so the row says what becomes of that too.
    const failing = `cat -- ${shellQuote(join(dir, "key-202.pem"))}; echo 'the key command refused' >&2; exit 5`;
    const { code, stderr } = await run(config(app("101"), keyApp("202", failing)));
    expect(code).toBe(1);
    expect(stderr).toBe(
      "the key command refused\napp-logins: the review App (app_id 202): github_apps.review.private_key_command failed (exit 5): the key command refused"
    );
    holdsNoToken(stderr);
    holdsNoKey(stderr, keyIDs);
  });

  test("a key command that prints nothing is refused", async () => {
    const { code, stderr } = await run(config(app("101"), keyApp("202", "true")));
    expect(code).toBe(1);
    expect(stderr).toBe(
      "app-logins: the review App (app_id 202): github_apps.review.private_key_command produced empty output"
    );
    holdsNoToken(stderr);
    holdsNoKey(stderr, keyIDs);
  });

  test("a key command runs as the daemon runs it: no NATS seed, stdin closed, owner and read-only untouched", async () => {
    // The daemon sets neither narrowing variable for a key command, so each reaches it with the
    // value the caller set, where the token command's row above reads them empty.
    const probe =
      // biome-ignore lint/suspicious/noTemplateCurlyInString: a shell parameter expansion, not a template
      'printf "%s|%s|%s|%s|%s|%s" "$NATS_NKEY_SEED" "$NATS_DAEMON_NKEY_SEED" "$NATS_NKEY_SEED_FILE" "${LEGION_GITHUB_OWNER-unset}" "${LEGION_GITHUB_READ_ONLY-unset}" "$(cat)" >&2; exit 4';
    const { code, stderr } = await run(config(app("101"), keyApp("202", probe)), {
      NATS_NKEY_SEED: "pane-seed",
      NATS_DAEMON_NKEY_SEED: "daemon-seed",
      NATS_NKEY_SEED_FILE: "/seed-file",
      LEGION_GITHUB_OWNER: "kept-owner",
      LEGION_GITHUB_READ_ONLY: "1",
    });
    expect(code).toBe(1);
    expect(stderr).toBe(
      "||/seed-file|kept-owner|1|app-logins: the review App (app_id 202): github_apps.review.private_key_command failed (exit 4): ||/seed-file|kept-owner|1|"
    );
  });

  // The clock the App JWT is signed from is read after the key command returns, not before it:
  // a command may wait 35 minutes on a person where the JWT it signs lives nine, so a reading
  // taken before a slow command would sign a JWT that expired while that command waited, and
  // GitHub's 401 would stand in for the run's real cause. The row drives appLogin directly,
  // since the clock is that function's parameter, and hands it a clock that runs twenty minutes
  // behind until the key command has written its marker: a reading taken before the command is
  // stale by those twenty minutes, and one taken after it is the real time. What it reads back
  // is the `exp` of the JWT the stand-in verified, which the stand-in hands over in `verified`,
  // so the assertion is about what that server accepted rather than about a JWT derived again
  // here.
  test("the App JWT is signed from a clock read after the key command, so a command that waits mints no expired JWT", async () => {
    const marker = join(dir, "key-command-ran");
    rmSync(marker, { force: true });
    const staleBy = 20 * 60 * 1000;
    // The marker is written before the key is printed, so every reading of this clock after the
    // command returns sees it and every reading before the command runs does not.
    const command = `touch -- ${shellQuote(marker)}; cat -- ${shellQuote(join(dir, "key-202.pem"))}`;
    const source: AppCredentialSource = { appId: "202", kind: "private_key_command", command };
    const now = () => new Date(existsSync(marker) ? Date.now() : Date.now() - staleBy);
    verified.length = 0;
    const login = await appLogin("review", source, standIn, now);
    // Every answer the stand-in gave came before this instant, so a JWT still live now was live
    // for each of them.
    const answered = Date.now();
    expect(login).toBe("example-review[bot]");
    expect(existsSync(marker)).toBe(true);
    // The one JWT, verified by both of the App-JWT routes the key path asks.
    expect(verified.length).toBe(2);
    for (const claims of verified) {
      const expires = Number(claims.exp) * 1000;
      const expired = Math.round((answered - expires) / 1000);
      expect(
        expires,
        `the App JWT the stand-in verified carried exp ${claims.exp} with iat ${claims.iat}, which had expired ${expired} seconds before the stand-in answered: its clock was read ${staleBy / 60_000} minutes before the key command rather than after it`
      ).toBeGreaterThan(answered);
    }
  });
});

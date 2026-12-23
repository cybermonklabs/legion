import { beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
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

const { url: standIn, seen, verified, mintBodies, dir } = standInGitHub("app-logins-test");
const script = join(import.meta.dir, "app-logins.ts");
const home = join(dir, "home");

const releaseIDs = [101, 202, 303, 404, 505];
const keyIDs = [101, 202, 404, 505];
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
const keyApp = (id: string, command = `cat -- ${shellQuote(join(dir, `key-${id}.pem`))}`) =>
  `    app_id: "${id}"\n    private_key_command: ${JSON.stringify(command)}`;

async function run(path: string, env: Record<string, string> = {}) {
  const child = Bun.spawn([process.execPath, script, path, standIn], {
    env: { PATH: process.env.PATH ?? "", HOME: home, ...env },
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
    expect(stderr).toBe(
      "grant denied\napp-logins: the implement App (app_id 101): github_apps.implement.token_command failed (exit 3): grant denied"
    );
    holdsNoToken(stderr);
  });

  test("a token command runs as the daemon runs it: no NATS seed, stdin closed, owner and read-only set empty, and no inherited LEGION_GITHUB_ value", async () => {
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
    expect(stderr).toContain(
      "github_apps.review.private_key_command's key minted another App's token"
    );
    holdsNoToken(stderr);
    holdsNoKey(stderr, keyIDs);
  });

  test("an App without its role's write permission is refused from its key", async () => {
    const { code, stdout, stderr } = await run(config(app("202"), keyApp("505")));
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toMatch(namesApp("review", "505"));
    expect(stderr).toContain('answered permissions.pull_requests "read", want write');
    holdsNoToken(stderr);
    holdsNoKey(stderr, keyIDs);
  });

  test("a key command that fails is named by its field, exit code and stderr, its key never quoted", async () => {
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

  test("the App JWT is signed from a clock read after the key command, so a command that waits mints no expired JWT", async () => {
    const marker = join(dir, "key-command-ran");
    rmSync(marker, { force: true });
    const staleBy = 20 * 60 * 1000;
    const command = `touch -- ${shellQuote(marker)}; cat -- ${shellQuote(join(dir, "key-202.pem"))}`;
    const source: AppCredentialSource = { appId: "202", kind: "private_key_command", command };
    const now = () => new Date(existsSync(marker) ? Date.now() : Date.now() - staleBy);
    verified.length = 0;
    const login = await appLogin("review", source, standIn, now);
    const answered = Date.now();
    expect(login).toBe("example-review[bot]");
    expect(existsSync(marker)).toBe(true);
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

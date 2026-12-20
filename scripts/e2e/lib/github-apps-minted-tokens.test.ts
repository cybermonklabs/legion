// lib/github-apps.sh's minted-token route: with LEGION_E2E_TOKEN_DIR set, the rig runs one App on
// installation tokens a workflow minted into that directory, refuses every App key, and asks the
// secrets broker nothing. Driven under the proof's shell options against the stand-in GitHub.
import { beforeAll, describe, expect, test } from "bun:test";
import { createPublicKey } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { appCredentialSources } from "./app-logins";
import { plainPathDirectories } from "./script-functions";
import {
  appPrivateKey,
  holdsNoKey,
  holdsNoToken,
  standInGitHub,
  tokenOf,
} from "./stand-in-github-fixtures";

const { url: standIn, dir } = standInGitHub("github-apps-minted-tokens-test");
const home = join(dir, "home");
// app_token_dir_ok refuses any character in a path the token command carries but letters, digits
// and `_ . / -`, so every token directory and $work sits under a base that holds no other.
const plainDirectory = plainPathDirectories("github-apps-minted-tokens-test");
// A stand-in `agent-secrets` first on PATH that appends its argv to ARGV_LOG and runs nothing: no
// row of this file may call it, and the control row shows a call would be recorded.
const fakeBin = join(dir, "bin");
// The sh the bridge daemon's container runs a token command with is busybox's; where the host has
// none, the host's POSIX sh stands in for it.
const busyboxSh = Bun.which("busybox") === null ? ["sh"] : ["busybox", "sh"];
beforeAll(() => {
  mkdirSync(home);
  mkdirSync(fakeBin);
  writeFileSync(
    join(fakeBin, "agent-secrets"),
    `#!/bin/sh
printf '%s\\n' "$*" >>"\${ARGV_LOG:?}"
exit 3
`,
    { mode: 0o755 }
  );
});

// The rig's own owner and a second owner, and the entry each minted file holds: one installation
// apiece, as a mint step writes it. The implement token is the stand-in App 101's, so
// check_github_apps proves that App from it.
const owner = "acme";
const secondOwner = "acme-labs";
const expires = "2099-01-01T00:00:00Z";
const entry = (id: number, token: string) => ({ installation_id: id, token, expires_at: expires });
const minted = {
  implement: entry(11, tokenOf(101)),
  review: entry(11, "ghs_minted_review_token"),
  read: entry(11, "ghs_minted_read_token"),
  [secondOwner]: entry(22, "ghs_minted_second_owner_token"),
};
const mintedTokens = Object.values(minted).map((held) => held.token);

/** A token directory holding the four minted files, each written as a mint step writes it. */
function tokenDirectory(): string {
  const tokens = plainDirectory("tokens");
  for (const [name, held] of Object.entries(minted)) {
    writeFileSync(join(tokens, `${name}.json`), `${JSON.stringify(held)}\n`, { mode: 0o600 });
  }
  return tokens;
}

function routeInputs(tokens: string, argvLog: string): Record<string, string> {
  return {
    LEGION_E2E_TOKEN_DIR: tokens,
    LEGION_E2E_APP_ID: "101",
    LEGION_E2E_TOKEN_OWNER: owner,
    ARGV_LOG: argvLog,
  };
}

async function githubApps(inputs: Record<string, string | undefined>, then: string) {
  const work = plainDirectory("apps");
  // check_github_apps starts `bun` by name under the home below, where a version manager's shim
  // of bun exits 1, so the running bun's directory goes on PATH right behind the stand-in.
  const env: Record<string, string | undefined> = {
    PATH: `${fakeBin}:${dirname(process.execPath)}:${process.env.PATH}`,
    HOME: home,
    LIB: join(import.meta.dir, "github-apps.sh"),
    work,
    API: standIn,
    ...inputs,
  };
  for (const name of Object.keys(env)) if (env[name] === undefined) delete env[name];
  const shell = `set -Eeuo pipefail
check=prerequisites
note() { printf '   %s\\n' "$*"; }
fail() { printf 'FAIL %s: %s\\n' "$check" "$*" >&2; exit 1; }
bun() { command bun "$@" "$API"; }
. "$LIB"
${then}`;
  const child = Bun.spawn(["bash", "-c", shell], { env, stdout: "pipe", stderr: "pipe" });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout: stdout.trimEnd(), stderr: stderr.trim(), work };
}

const writeBoth = `require_app_inputs implement review
write_github_apps --key-dir "$work/app-key" implement review`;

/** The implement App's token_command of the block the route writes for TOKENS. */
async function tokenCommandFor(tokens: string, argvLog: string): Promise<string> {
  const { code, stderr, work } = await githubApps(routeInputs(tokens, argvLog), writeBoth);
  expect(stderr).toBe("");
  expect(code).toBe(0);
  const command = appCredentialSources(readFileSync(join(work, "github-apps.yaml"), "utf8"))
    .implement?.command;
  expect(command).toBeString();
  return command ?? "";
}

/** One run of COMMAND as the daemon runs it, with the four variables it sets. */
function runAsDaemon(
  command: string,
  asked: { owner?: string; readOnly?: string; role?: string },
  argvLog: string
) {
  const ran = Bun.spawnSync([...busyboxSh, "-c", command], {
    env: {
      PATH: `${fakeBin}:${process.env.PATH}`,
      HOME: "/nonexistent",
      ARGV_LOG: argvLog,
      LEGION_GITHUB_OWNER: asked.owner ?? "",
      LEGION_GITHUB_READ_ONLY: asked.readOnly ?? "",
      LEGION_GITHUB_REPOSITORY: asked.owner ? `${asked.owner}/widgets` : "",
      LEGION_GITHUB_ROLE: asked.role ?? "",
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  return { code: ran.exitCode, stdout: ran.stdout.toString(), stderr: ran.stderr.toString() };
}

const holdsNoMintedToken = (text: string) => {
  for (const token of mintedTokens) expect(text).not.toContain(token);
};

describe("lib/github-apps.sh with LEGION_E2E_TOKEN_DIR", () => {
  test("the rig runs one App, both ids LEGION_E2E_APP_ID, proves it from the minted tokens and writes no key", async () => {
    const argvLog = join(plainDirectory("argv"), "calls");
    const tokens = tokenDirectory();
    const { code, stdout, stderr, work } = await githubApps(
      routeInputs(tokens, argvLog),
      `${writeBoth}
check_github_apps implement review
echo "ids $implement_app_id $review_app_id"
echo "logins $github_app_logins"`
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    const block = Bun.YAML.parse(readFileSync(join(work, "github-apps.yaml"), "utf8")) as {
      github_apps: Record<string, unknown>;
    };
    expect(Object.keys(block.github_apps).sort()).toEqual(["implement", "one_app_for_both_roles"]);
    expect(block.github_apps.one_app_for_both_roles).toBe(true);
    const sources = appCredentialSources(readFileSync(join(work, "github-apps.yaml"), "utf8"));
    expect(sources.implement?.appId).toBe("101");
    expect(sources.implement?.kind).toBe("token_command");
    expect(stdout).toContain("ids 101 101");
    expect(JSON.parse(stdout.split("logins ")[1] ?? "")).toEqual({
      implement: "example-implement[bot]",
      review: "example-implement[bot]",
    });
    expect(existsSync(join(work, "app-key"))).toBe(false);
    // The block names the directory, never a token.
    holdsNoMintedToken(readFileSync(join(work, "github-apps.yaml"), "utf8"));
    holdsNoToken(stdout + stderr);
    expect(existsSync(argvLog)).toBe(false);
  });

  test("each call gets the entry of the file its owner, read-only flag and role choose", async () => {
    const argvLog = join(plainDirectory("argv"), "calls");
    const command = await tokenCommandFor(tokenDirectory(), argvLog);
    const own = (held: (typeof minted)["implement"]) => ({ installations: { [owner]: held } });
    const cases: [string, { owner?: string; readOnly?: string; role?: string }, unknown][] = [
      ["the implementer", { owner, role: "implementer" }, own(minted.implement)],
      ["the merger", { owner, role: "merger" }, own(minted.implement)],
      ["a call of no role", { owner }, own(minted.implement)],
      ["the architect", { owner, role: "architect" }, own(minted.review)],
      ["the planner", { owner, role: "planner" }, own(minted.review)],
      ["the tester", { owner, role: "tester" }, own(minted.review)],
      ["the reviewer", { owner, role: "reviewer" }, own(minted.review)],
      ["the controller", { owner, role: "controller" }, own(minted.review)],
      ["the sub-owner", { owner, role: "sub-owner" }, own(minted.review)],
      ["the acceptance role", { owner, role: "acceptance" }, own(minted.review)],
      ["a read-only call", { owner, readOnly: "1" }, own(minted.read)],
      ["a read-only call of a role", { owner, readOnly: "1", role: "reviewer" }, own(minted.read)],
      ["an owner spelt in capitals", { owner: "ACME", role: "merger" }, own(minted.implement)],
      [
        "the second owner",
        { owner: secondOwner, role: "reviewer" },
        { installations: { [secondOwner]: minted[secondOwner] } },
      ],
      [
        "the second owner, read-only",
        { owner: secondOwner, readOnly: "1" },
        { installations: { [secondOwner]: minted[secondOwner] } },
      ],
      [
        "no owner",
        {},
        { installations: { [owner]: minted.implement, [secondOwner]: minted[secondOwner] } },
      ],
      [
        "no owner, read-only",
        { readOnly: "1" },
        { installations: { [owner]: minted.read, [secondOwner]: minted[secondOwner] } },
      ],
    ];
    for (const [name, asked, want] of cases) {
      const ran = runAsDaemon(command, asked, argvLog);
      expect({ name, stderr: ran.stderr, code: ran.code }).toEqual({ name, stderr: "", code: 0 });
      expect({ name, release: JSON.parse(ran.stdout) }).toEqual({ name, release: want });
    }
    expect(existsSync(argvLog)).toBe(false);
  });

  test("a file rewritten between two calls gives the new token at the second call", async () => {
    const argvLog = join(plainDirectory("argv"), "calls");
    const tokens = tokenDirectory();
    const command = await tokenCommandFor(tokens, argvLog);
    const first = runAsDaemon(command, { owner, role: "tester" }, argvLog);
    expect(first.code).toBe(0);
    expect(JSON.parse(first.stdout).installations[owner].token).toBe(minted.review.token);
    writeFileSync(join(tokens, "review.json"), JSON.stringify(entry(11, "ghs_minted_review_next")));
    const second = runAsDaemon(command, { owner, role: "tester" }, argvLog);
    expect(second.code).toBe(0);
    expect(JSON.parse(second.stdout).installations[owner].token).toBe("ghs_minted_review_next");
  });

  test("a missing or empty file exits non-zero and prints no token", async () => {
    const argvLog = join(plainDirectory("argv"), "calls");
    const cases: [string, string, string, { owner?: string; readOnly?: string; role?: string }][] =
      [
        ["a missing implement.json", "implement.json", "", { owner, role: "implementer" }],
        ["an empty review.json", "review.json", "", { owner, role: "reviewer" }],
        ["a blank read.json", "read.json", " \n", { owner, readOnly: "1" }],
        ["an empty second owner's file", `${secondOwner}.json`, "", { owner: secondOwner }],
        ["a missing second owner's file", `${secondOwner}.json`, "", { owner: secondOwner }],
        [
          "a missing file of an owner no mint named",
          "elsewhere.json",
          "",
          { owner: "elsewhere", role: "implementer" },
        ],
        ["a missing implement.json, asked for every owner", "implement.json", "", {}],
        ["an empty second owner's file, asked for every owner", `${secondOwner}.json`, "", {}],
      ];
    for (const [name, file, content, asked] of cases) {
      const tokens = tokenDirectory();
      const command = await tokenCommandFor(tokens, argvLog);
      if (name.includes("missing")) rmSync(join(tokens, file), { force: true });
      else writeFileSync(join(tokens, file), content);
      const ran = runAsDaemon(command, asked, argvLog);
      expect({ name, failed: ran.code !== 0, stdout: ran.stdout }).toEqual({
        name,
        failed: true,
        stdout: "",
      });
      expect(ran.stderr).toContain(file);
      holdsNoMintedToken(ran.stderr);
    }
  });

  test("a call naming no owner requires the rig owner's file and adds each other owner's file present", async () => {
    const argvLog = join(plainDirectory("argv"), "calls");
    const tokens = tokenDirectory();
    const command = await tokenCommandFor(tokens, argvLog);
    rmSync(join(tokens, `${secondOwner}.json`));
    const ran = runAsDaemon(command, {}, argvLog);
    expect(ran.stderr).toBe("");
    expect(ran.code).toBe(0);
    expect(JSON.parse(ran.stdout)).toEqual({ installations: { [owner]: minted.implement } });
  });

  test("a role the command does not know is refused with no token", async () => {
    const argvLog = join(plainDirectory("argv"), "calls");
    const command = await tokenCommandFor(tokenDirectory(), argvLog);
    for (const asked of [
      { owner, role: "intruder" },
      { owner: secondOwner, role: "Reviewer" },
      { role: "launcher" },
    ]) {
      const ran = runAsDaemon(command, asked, argvLog);
      expect({ asked, failed: ran.code !== 0, stdout: ran.stdout }).toEqual({
        asked,
        failed: true,
        stdout: "",
      });
      expect(ran.stderr).toContain(asked.role);
      holdsNoMintedToken(ran.stderr);
    }
  });

  test("a PEM, a base64 key or a *_KEY_COMMAND variable makes the rig refuse to start", async () => {
    const argvLog = join(plainDirectory("argv"), "calls");
    const tokens = tokenDirectory();
    const pem = appPrivateKey(101);
    const der = pem
      .split("\n")
      .filter((line) => line !== "" && !line.startsWith("-----"))
      .join("");
    // What `openssl pkcs12 -nocerts` prints above the key.
    const bagAttributes =
      "Bag Attributes\n    localKeyID: 01 00 00 00\n    friendlyName: legion\nKey Attributes: <No Attributes>\n";
    const cases: [Record<string, string>, string][] = [
      [{ DEPLOY_SIGNING_TEXT: pem }, "DEPLOY_SIGNING_TEXT holds a PEM"],
      [{ DEPLOY_SIGNING_TEXT: `  "${pem}"` }, "DEPLOY_SIGNING_TEXT holds a PEM"],
      [
        { DEPLOY_SIGNING_B64: Buffer.from(pem).toString("base64") },
        "DEPLOY_SIGNING_B64 holds a base64 private key",
      ],
      [{ DEPLOY_SIGNING_DER: der }, "DEPLOY_SIGNING_DER holds a base64 private key"],
      [{ DEPLOY_SIGNING_DER: `"${der}"` }, "DEPLOY_SIGNING_DER holds a base64 private key"],
      [{ DEPLOY_SIGNING_DER: `'${der}'` }, "DEPLOY_SIGNING_DER holds a base64 private key"],
      [{ DEPLOY_SIGNING_TEXT: `${bagAttributes}${pem}` }, "DEPLOY_SIGNING_TEXT holds a PEM"],
      [{ DEPLOY_SIGNING_TEXT: `"\uFEFF${pem}"` }, "DEPLOY_SIGNING_TEXT holds a PEM"],
      [
        { DEPLOY_SIGNING_B64: Buffer.from(`${bagAttributes}${pem}`).toString("base64") },
        "DEPLOY_SIGNING_B64 holds a base64 private key",
      ],
      [{ LEGION_CI_APP_PRIVATE_KEY: "set" }, "LEGION_CI_APP_PRIVATE_KEY names a private key"],
      [
        { LEGION_E2E_REVIEW_APP_KEY_COMMAND: "cat key.pem" },
        "LEGION_E2E_REVIEW_APP_KEY_COMMAND is set",
      ],
      [{ LEGION_E2E_REVIEW_APP_KEY_COMMAND: "" }, "LEGION_E2E_REVIEW_APP_KEY_COMMAND is set"],
      [{ OPERATOR_KEY_COMMAND: "printf x" }, "OPERATOR_KEY_COMMAND is set"],
    ];
    for (const [inputs, want] of cases) {
      const { code, stdout, stderr, work } = await githubApps(
        { ...routeInputs(tokens, argvLog), ...inputs },
        writeBoth
      );
      expect({ want, code }).toEqual({ want, code: 1 });
      expect(stderr).toContain(want);
      holdsNoKey(stdout + stderr, [101]);
      expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    }
    // The control: a public key's PEM, and its base64, are no App key, and the run takes them.
    const publicPem = createPublicKey(pem).export({ type: "spki", format: "pem" }).toString();
    const taken = await githubApps(
      {
        ...routeInputs(tokens, argvLog),
        DEPLOY_PUBLIC_TEXT: publicPem,
        DEPLOY_PUBLIC_B64: Buffer.from(publicPem).toString("base64"),
      },
      writeBoth
    );
    expect(taken.stderr).toBe("");
    expect(taken.code).toBe(0);
    expect(existsSync(argvLog)).toBe(false);
  });

  test("the route's own inputs are refused by name when they are missing, malformed or contradict it", async () => {
    const argvLog = join(plainDirectory("argv"), "calls");
    const tokens = tokenDirectory();
    const cases: [Record<string, string | undefined>, string, string][] = [
      [{ LEGION_E2E_APP_ID: undefined }, writeBoth, "LEGION_E2E_APP_ID must be"],
      [{ LEGION_E2E_APP_ID: "12a" }, writeBoth, "LEGION_E2E_APP_ID must be"],
      [{ LEGION_E2E_TOKEN_DIR: "" }, writeBoth, "LEGION_E2E_TOKEN_DIR must be"],
      [{ LEGION_E2E_TOKEN_DIR: "relative/tokens" }, writeBoth, "LEGION_E2E_TOKEN_DIR must be"],
      [{ LEGION_E2E_TOKEN_DIR: join(tokens, "absent") }, writeBoth, "LEGION_E2E_TOKEN_DIR must be"],
      [{ LEGION_E2E_TOKEN_OWNER: "not an owner" }, writeBoth, "LEGION_E2E_TOKEN_OWNER must be"],
      [{ LEGION_E2E_REVIEW_APP_ID: "202" }, writeBoth, "LEGION_E2E_REVIEW_APP_ID is 202"],
      [
        { LEGION_E2E_IMPLEMENT_APP_SECRET: "IMPLEMENT_APP" },
        writeBoth,
        "LEGION_E2E_IMPLEMENT_APP_SECRET",
      ],
      [
        {},
        `require_app_inputs implement review
write_github_apps --proxy acme/widgets implement review`,
        "--proxy",
      ],
    ];
    for (const [inputs, then, want] of cases) {
      const { code, stderr, work } = await githubApps(
        { ...routeInputs(tokens, argvLog), ...inputs },
        then
      );
      expect({ want, code }).toEqual({ want, code: 1 });
      expect(stderr).toContain(want);
      expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    }
    // One id given three times over is one App, and is taken.
    const same = await githubApps(
      {
        ...routeInputs(tokens, argvLog),
        LEGION_E2E_IMPLEMENT_APP_ID: "101",
        LEGION_E2E_REVIEW_APP_ID: "101",
      },
      writeBoth
    );
    expect(same.stderr).toBe("");
    expect(same.code).toBe(0);
    expect(existsSync(argvLog)).toBe(false);
  });

  test("no call runs agent-secrets, and the recorder this file reads would have seen one", async () => {
    const argvLog = join(plainDirectory("argv"), "calls");
    const tokens = tokenDirectory();
    const { code, stderr } = await githubApps(
      routeInputs(tokens, argvLog),
      `${writeBoth}
check_github_apps implement review`
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    const command = await tokenCommandFor(tokens, argvLog);
    for (const asked of [
      {},
      { owner },
      { owner, readOnly: "1" },
      { owner, role: "reviewer" },
      { owner: secondOwner },
    ]) {
      expect(runAsDaemon(command, asked, argvLog).code).toBe(0);
    }
    expect(existsSync(argvLog)).toBe(false);
    // The control: the stand-in on the PATH every call above had records a call made to it.
    const control = Bun.spawnSync(["sh", "-c", "agent-secrets GITHUB_WRITE -- true"], {
      env: { PATH: `${fakeBin}:${process.env.PATH}`, ARGV_LOG: argvLog },
    });
    expect(control.exitCode).toBe(3);
    expect(readFileSync(argvLog, "utf8")).toBe("GITHUB_WRITE -- true\n");
  });
});

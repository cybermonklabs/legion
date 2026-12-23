import { beforeAll, describe, expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { appCredentialSources } from "./app-logins";
import { plainPathDirectories, shellQuote } from "./script-functions";
import {
  appPrivateKey,
  holdsNoKey,
  holdsNoToken,
  release,
  standInGitHub,
  tokenOf,
} from "./stand-in-github-fixtures";

const { url: standIn, dir } = standInGitHub("github-apps-test");
const home = join(dir, "home");
const plainDirectory = plainPathDirectories("github-apps-test");

const store = join(dir, "store");
const fakeBin = join(dir, "bin");
const warningAwk = join(dir, "warning-awk");
const hostAwk = Bun.which("awk") ?? "/usr/bin/awk";
const keyIDs = [202];
let reviewKey = "";
const reviewKeyFile = join(dir, "review-key.pem");
const reviewKeyCommand = `cat -- ${shellQuote(reviewKeyFile)}`;
beforeAll(() => {
  mkdirSync(home);
  mkdirSync(store);
  mkdirSync(fakeBin);
  writeFileSync(join(store, "IMPLEMENT_APP"), release({ sjawhar: tokenOf(101) }));
  writeFileSync(join(store, "OTHER_APP"), release({ sjawhar: tokenOf(404) }));
  writeFileSync(join(store, "OTHER_APP_READ"), release({ sjawhar: tokenOf(404) }));
  reviewKey = appPrivateKey(202);
  writeFileSync(reviewKeyFile, reviewKey, { mode: 0o600 });
  writeFileSync(
    join(fakeBin, "agent-secrets"),
    `#!/bin/sh
printf '%s\\n' "$*" >>"\${ARGV_LOG:-/dev/null}"
name=$1
shift
while [ "$1" != -- ]; do shift; done
shift
if [ -n "\${UNKNOWN_SECRETS:-}" ]; then
  case " $UNKNOWN_SECRETS " in
    *" $name "*)
      [ -z "\${UNKNOWN_PREFACE:-}" ] || echo "$UNKNOWN_PREFACE" >&2
      echo "agent-secrets: no agent secret has this name (UNKNOWN_SECRET); asked the broker AGENT_SECRETS_URL names" >&2
      exit 1 ;;
  esac
fi
value=$(cat "${store}/$name") || exit 9
export "$name=$value"
exec "$@"
`,
    { mode: 0o755 }
  );
  mkdirSync(warningAwk);
  writeFileSync(
    join(warningAwk, "awk"),
    `#!/bin/sh
case " $* " in *" -W "*) echo "awk: warning: -W is not a supported option" >&2 ;; esac
exec ${hostAwk} "$@"
`,
    { mode: 0o755 }
  );
});
const appInputs = {
  LEGION_E2E_IMPLEMENT_APP_ID: "101",
  LEGION_E2E_IMPLEMENT_APP_SECRET: "IMPLEMENT_APP",
  LEGION_E2E_REVIEW_APP_ID: "202",
  LEGION_E2E_REVIEW_APP_KEY_COMMAND: reviewKeyCommand,
};
const busyboxSh = Bun.which("busybox") === null ? ["sh"] : ["busybox", "sh"];

function spawnGithubApps(inputs: Record<string, string | undefined>, then: string) {
  const work = plainDirectory("apps");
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
  return { child: Bun.spawn(["bash", "-c", shell], { env, stdout: "pipe", stderr: "pipe" }), work };
}

async function githubApps(inputs: Record<string, string | undefined>, then: string) {
  const { child, work } = spawnGithubApps(inputs, then);
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout: stdout.trimEnd(), stderr: stderr.trim(), work };
}
const line = (stdout: string, prefix: string) =>
  (stdout.split("\n").find((l) => l.startsWith(prefix)) ?? "").slice(prefix.length);
const tokenCommand = (name: string) =>
  `P=${name}\${LEGION_GITHUB_READ_ONLY:+_READ}; agent-secrets "$P" --ttl 12h --reason=legion-live-proof-github-app-token \${LEGION_GITHUB_OWNER:+--target "$LEGION_GITHUB_OWNER"} -- printenv "$P"`;
const keyFileCommand = (dir: string) => `cat -- '${join(dir, "review", "key.pem")}'`;

describe("lib/github-apps.sh", () => {
  const proveBoth = `require_app_inputs implement review
write_github_apps --key-dir "$work/app-key" implement review
check_github_apps implement review
echo "logins $github_app_logins"`;

  test("an input set to an empty value is refused, not read as a choice of the default", async () => {
    const { code, stderr } = await githubApps(
      { ...appInputs, LEGION_E2E_IMPLEMENT_APP_SECRET: "" },
      proveBoth
    );
    expect(code).toBe(1);
    expect(stderr).toContain("LEGION_E2E_IMPLEMENT_APP_SECRET must be");
  });

  test("write_github_apps refuses a role require_app_inputs did not read, and writes nothing", async () => {
    const { code, stdout, stderr, work } = await githubApps(
      appInputs,
      `require_app_inputs implement
write_github_apps implement review
echo "wrote the block"`
    );
    expect(code).toBe(1);
    expect(stdout).not.toContain("wrote the block");
    expect(stderr).toContain(
      "the review App's inputs are unread: require_app_inputs review has not run"
    );
    expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
  });

  test("app_key_unsets strips the implement secret, the lib's default name, the two retired review names, the review App's key command and every PRIVATE_KEY variable", async () => {
    const { code, stdout, stderr } = await githubApps(
      { ...appInputs, SOME_OTHER_APP_PRIVATE_KEY_B64: "irrelevant" },
      `export IMPLEMENT_APP=x
require_app_inputs implement review
export "$default_implement_app_secret=x" LEGION_REVIEW_APP=x GH_REVIEW_APP_PRIVATE_KEY_B64=x
names="IMPLEMENT_APP|SOME_OTHER_APP_PRIVATE_KEY_B64|$default_implement_app_secret|LEGION_REVIEW_APP|GH_REVIEW_APP_PRIVATE_KEY_B64|LEGION_E2E_REVIEW_APP_KEY_COMMAND"
echo "set $(env | grep -c -E "^($names)=")"
env "\${app_key_unsets[@]}" sh -c "echo \\"left \\$(env | grep -c -E '^($names)=' || true)\\""`
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout).toContain("set 6");
    expect(stdout).toContain("left 0");
  });

  test("app_credential_unsets strips each broker secret it is given and its read profile, beside the lib's own list", async () => {
    const { code, stdout, stderr } = await githubApps(
      { ...appInputs, SOME_OTHER_APP_PRIVATE_KEY_B64: "irrelevant" },
      `export IMPLEMENT_APP=x IMPLEMENT_APP_READ=x REVIEW_APP=x REVIEW_APP_READ=x
app_credential_unsets IMPLEMENT_APP REVIEW_APP
names="IMPLEMENT_APP|IMPLEMENT_APP_READ|REVIEW_APP|REVIEW_APP_READ|SOME_OTHER_APP_PRIVATE_KEY_B64|LEGION_E2E_REVIEW_APP_KEY_COMMAND"
echo "set $(env | grep -c -E "^($names)=")"
env "\${app_key_unsets[@]}" sh -c "echo \\"left \\$(env | grep -c -E '^($names)=' || true)\\""`
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout).toContain("set 6");
    expect(stdout).toContain("left 0");
  });

  test("app_credential_unsets accepts an absent review App without keeping the implement credential", async () => {
    const { code, stdout, stderr } = await githubApps(
      appInputs,
      `export IMPLEMENT_APP=x IMPLEMENT_APP_READ=x KEEP_THIS=y
app_credential_unsets IMPLEMENT_APP ""
env "\${app_key_unsets[@]}" sh -c 'test -z "\${IMPLEMENT_APP-}\${IMPLEMENT_APP_READ-}" && printf "%s\\n" "$KEEP_THIS"'`
    );
    expect({ code, stdout, stderr }).toEqual({ code: 0, stdout: "y", stderr: "" });
  });

  test("an id that is not a number, a secret name unsafe in a shell, or one App id for both beside a review key command is refused", async () => {
    const cases: [Record<string, string>, string][] = [
      [{ LEGION_E2E_IMPLEMENT_APP_ID: "12a" }, "LEGION_E2E_IMPLEMENT_APP_ID must be"],
      [{ LEGION_E2E_IMPLEMENT_APP_SECRET: "APP;true" }, "LEGION_E2E_IMPLEMENT_APP_SECRET must be"],
      [
        { LEGION_E2E_REVIEW_APP_ID: "101" },
        "LEGION_E2E_REVIEW_APP_KEY_COMMAND is set, but LEGION_E2E_IMPLEMENT_APP_ID and LEGION_E2E_REVIEW_APP_ID are both 101: one App works both roles and takes no review App key",
      ],
    ];
    for (const [inputs, want] of cases) {
      const { code, stderr, work } = await githubApps({ ...appInputs, ...inputs }, proveBoth);
      expect(code).toBe(1);
      expect(stderr).toContain(want);
      expect(stderr).not.toContain(reviewKeyCommand);
      expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    }
  });

  test("a malformed input is refused without printing its value, a token-shaped one by its length", async () => {
    const pasted = `ghs_${"A1b2C3d4".repeat(10)}`;
    for (const [name, value] of [
      ["LEGION_E2E_IMPLEMENT_APP_SECRET", pasted],
      ["LEGION_E2E_REVIEW_APP_ID", "1234567890123"],
    ]) {
      const { code, stderr } = await githubApps({ ...appInputs, [name]: value }, proveBoth);
      expect(code).toBe(1);
      expect(stderr).toContain(`${name} must be`);
      expect(stderr).not.toContain(value.slice(0, 13));
    }
  });

  test("the review App's key command is required, and an unset, empty or blank one is refused by name", async () => {
    for (const value of [undefined, "", "   "]) {
      const { code, stdout, stderr, work } = await githubApps(
        { ...appInputs, LEGION_E2E_REVIEW_APP_KEY_COMMAND: value },
        proveBoth
      );
      expect(code).toBe(1);
      expect(stderr).toContain(
        "LEGION_E2E_REVIEW_APP_KEY_COMMAND must be set to shell text that prints the review App's PEM private key on stdout"
      );
      expect(stderr).toContain("its value is not printed");
      expect(stdout).not.toContain("logins");
      expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    }
  });

  test("a run that still exports the retired review secret is refused by name, key command or not", async () => {
    for (const inputs of [
      { LEGION_E2E_REVIEW_APP_SECRET: "REVIEW_APP" },
      { LEGION_E2E_REVIEW_APP_SECRET: "REVIEW_APP", LEGION_E2E_REVIEW_APP_KEY_COMMAND: undefined },
    ]) {
      const { code, stdout, stderr, work } = await githubApps(
        { ...appInputs, ...inputs },
        proveBoth
      );
      expect(code).toBe(1);
      expect(stderr).toContain(
        "LEGION_E2E_REVIEW_APP_SECRET is retired: the review App's credential is its key, not a secrets broker release"
      );
      expect(stderr).toContain("LEGION_E2E_REVIEW_APP_KEY_COMMAND");
      expect(stdout).not.toContain("logins");
      expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    }
  });

  test("a key command that is the key itself is refused by name, with no part of the key printed", async () => {
    const { code, stdout, stderr, work } = await githubApps(
      { ...appInputs, LEGION_E2E_REVIEW_APP_KEY_COMMAND: reviewKey },
      proveBoth
    );
    expect(code).toBe(1);
    expect(stderr).toContain(
      "LEGION_E2E_REVIEW_APP_KEY_COMMAND must name a command that prints the review App's private key, not the key itself"
    );
    expect(stdout).not.toContain("logins");
    expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    holdsNoKey(stdout + stderr, keyIDs);
  });

  test("app_token_command prints the broker client's command, its owner and read-only words left to the daemon's sh", async () => {
    const { code, stdout, stderr } = await githubApps(
      appInputs,
      `require_app_inputs implement review
printf 'command %s\\n' "$(app_token_command "$implement_app_secret")"`
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(line(stdout, "command ")).toBe(tokenCommand("IMPLEMENT_APP"));
  });

  test("matching Apps pass through their own credential commands, and the block written is the daemon's", async () => {
    const { code, stdout, stderr, work } = await githubApps(appInputs, proveBoth);
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(line(stdout, "logins "))).toEqual({
      implement: "example-implement[bot]",
      review: "example-review[bot]",
    });
    expect(readFileSync(join(work, "github-apps.yaml"), "utf8")).toBe(
      `github_apps:\n  implement:\n    app_id: "101"\n    token_command: ${JSON.stringify(tokenCommand("IMPLEMENT_APP"))}\n  review:\n    app_id: "202"\n    private_key_command: ${JSON.stringify(keyFileCommand(join(work, "app-key")))}\n`
    );
    const sources = appCredentialSources(readFileSync(join(work, "github-apps.yaml"), "utf8"));
    expect(sources.implement?.kind).toBe("token_command");
    expect(sources.review?.kind).toBe("private_key_command");
    holdsNoToken(stdout);
    holdsNoKey(stdout, keyIDs);
  });

  test("a secret that releases another App's tokens fails the check, naming both ids and no token", async () => {
    const { code, stdout, stderr } = await githubApps(
      {
        ...appInputs,
        LEGION_E2E_IMPLEMENT_APP_ID: "404",
        LEGION_E2E_IMPLEMENT_APP_SECRET: "OTHER_APP",
      },
      proveBoth
    );
    expect(code).toBe(1);
    expect(stdout).not.toContain("logins");
    expect(stderr).toContain("answered App id 405, want 404");
    expect(stderr).toMatch(/^FAIL prerequisites: lib\/app-logins.ts could not prove/m);
    holdsNoToken(stderr);
  });

  const refusal =
    /^app-logins: the implement App \(app_id 101\): the secrets broker serves no github-app secret under the name github_apps\.implement\.token_command gives \(UNKNOWN_SECRET\): set LEGION_E2E_IMPLEMENT_APP_SECRET to the name of a github-app secret this deployment's broker holds for that App$/m;

  test("a secret the broker does not serve fails the check, naming the role and the input", async () => {
    const { code, stdout, stderr } = await githubApps(
      { ...appInputs, UNKNOWN_SECRETS: "IMPLEMENT_APP" },
      proveBoth
    );
    expect(code).toBe(1);
    expect(stdout).not.toContain("logins");
    expect(stderr).toContain("no agent secret has this name (UNKNOWN_SECRET)");
    expect(stderr).toMatch(refusal);
    holdsNoToken(stderr);
  });

  test("a broker refusal below the first line of the command's stderr names the role and the input too", async () => {
    const preface = "agent-secrets: asking the broker AGENT_SECRETS_URL names for IMPLEMENT_APP";
    const { code, stdout, stderr } = await githubApps(
      { ...appInputs, UNKNOWN_SECRETS: "IMPLEMENT_APP", UNKNOWN_PREFACE: preface },
      proveBoth
    );
    expect(code).toBe(1);
    expect(stdout).not.toContain("logins");
    const relayed = stderr.split("\n");
    expect(relayed.indexOf(preface)).toBeLessThan(
      relayed.findIndex((l) => l.includes("no agent secret has this name (UNKNOWN_SECRET)"))
    );
    expect(stderr).toMatch(refusal);
    holdsNoToken(stderr);
  });

  test("one role proves that App alone, as Stage 4a runs it", async () => {
    const { code, stdout, stderr } = await githubApps(
      { LEGION_E2E_IMPLEMENT_APP_ID: "101", LEGION_E2E_IMPLEMENT_APP_SECRET: "IMPLEMENT_APP" },
      `require_app_inputs implement
write_github_apps implement
check_github_apps implement
echo "logins $github_app_logins"`
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout).toContain('logins {"implement":"example-implement[bot]"}');
  });

  test("a key command that fails, or prints nothing, fails the run naming the review App and the file", async () => {
    const cases: [string, RegExp, string][] = [
      [
        `cat -- ${shellQuote(reviewKeyFile)}; echo 'the key command refused' >&2; exit 4`,
        /^FAIL prerequisites: the review App \(App 202, LEGION_E2E_REVIEW_APP_KEY_COMMAND\) gave no private key for .*\/review\/key\.pem: the key command exited 4 \(124 is its 35-minute timeout\); no key is printed$/m,
        "the key command refused",
      ],
      [
        "true",
        /^FAIL prerequisites: the review App \(App 202, LEGION_E2E_REVIEW_APP_KEY_COMMAND\) gave no private key for .*\/review\/key\.pem: the key command printed nothing$/m,
        "",
      ],
    ];
    for (const [command, named, relayed] of cases) {
      const { code, stdout, stderr, work } = await githubApps(
        { ...appInputs, LEGION_E2E_REVIEW_APP_KEY_COMMAND: command },
        `require_app_inputs implement review
write_github_apps --key-dir "$work/app-key" implement review
echo minted`
      );
      expect(code).toBe(1);
      expect(stdout).not.toContain("minted");
      expect(stderr).toMatch(named);
      if (relayed !== "") expect(stderr).toContain(relayed);
      expect(readdirSync(join(work, "app-key", "review"))).toEqual([]);
      holdsNoKey(stdout + stderr, keyIDs);
      holdsNoToken(stdout + stderr);
    }
  });

  test("the review App key reaches its file alone", async () => {
    const argvLog = join(dir, "argv-key-leak");
    rmSync(argvLog, { force: true });
    const { code, stdout, stderr } = await githubApps(
      { ...appInputs, ARGV_LOG: argvLog, KEY_FILE: reviewKeyFile },
      `require_app_inputs implement review
write_github_apps --key-dir "$work/app-key" implement review
check_github_apps implement review
echo "logins $github_app_logins"
# Every variable and function this shell holds, and the environment a child of it would take,
# written where the grep below reads them.
set >"$work/shell-variables"
env >"$work/child-environment"
echo "key file mode $(stat -c %a -- "$work/app-key/review/key.pem")"
cmp -s -- "$work/app-key/review/key.pem" "$KEY_FILE" && echo "the key file holds the key"
# Every file under the run's work directory holding any line of the key, by name alone.
grep -r -l -F -f "$KEY_FILE" -- "$work" |
  sed "s|^$work/|holds the key: |"`
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(line(stdout, "logins "))).toEqual({
      implement: "example-implement[bot]",
      review: "example-review[bot]",
    });
    expect(line(stdout, "key file mode ")).toBe("600");
    expect(stdout).toContain("the key file holds the key");
    expect(stdout.split("\n").filter((l) => l.startsWith("holds the key: "))).toEqual([
      "holds the key: app-key/review/key.pem",
    ]);
    holdsNoKey(stdout, keyIDs);
    holdsNoKey(stderr, keyIDs);
    holdsNoKey(readFileSync(argvLog, "utf8"), keyIDs);
    holdsNoToken(stdout + stderr);
  });

  test("app_key_left names the key directory a teardown left behind, and says nothing once it is gone", async () => {
    const { code, stdout, stderr, work } = await githubApps(
      appInputs,
      `require_app_inputs implement review
write_github_apps --key-dir "$work/app-key" implement review
app_key_left "$work/app-key" && echo "left: returned 0" || echo "left: returned $?"
rm -rf -- "$work/app-key"
app_key_left "$work/app-key" && echo "gone: returned 0"`
    );
    expect(code).toBe(0);
    expect(stdout).toContain("left: returned 1");
    expect(stderr).toBe(
      `FAIL cleanup: the review App's private key remains in ${join(work, "app-key")}`
    );
    expect(stdout).toContain("gone: returned 0");
    holdsNoKey(stdout + stderr, keyIDs);
  });

  test("a key directory the credential command could not carry in its shell text is refused, and nothing is written", async () => {
    for (const name of ["keys 'x", "keys$x", "keys;x"]) {
      const keyDir = join(plainDirectory("keys"), name);
      mkdirSync(keyDir);
      const { code, stdout, stderr, work } = await githubApps(
        { ...appInputs, KEY_DIR: keyDir },
        `require_app_inputs implement review
write_github_apps --key-dir "$KEY_DIR" implement review
echo "wrote"`
      );
      expect(code).toBe(1);
      expect(stdout).not.toContain("wrote");
      expect(stderr).toContain("holds a character other than letters, digits and _ . / -");
      expect(readdirSync(keyDir)).toEqual([]);
      expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    }
  });

  test("write_github_apps --key-dir runs the key command once, here, and writes a block that reads the file it wrote", async () => {
    const counter = join(dir, "key-command-runs");
    rmSync(counter, { force: true });
    const { code, stdout, stderr, work } = await githubApps(
      {
        ...appInputs,
        LEGION_E2E_REVIEW_APP_KEY_COMMAND: `printf r >>${shellQuote(counter)}; cat -- ${shellQuote(reviewKeyFile)}`,
      },
      `require_app_inputs implement review
write_github_apps --key-dir "$work/app-key" implement review
check_github_apps implement review
echo "logins $github_app_logins"`
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    const keyDir = join(work, "app-key");
    expect(readdirSync(join(keyDir, "review"))).toEqual(["key.pem"]);
    expect(statSync(join(keyDir, "review")).mode & 0o777).toBe(0o700);
    expect(statSync(join(keyDir, "review", "key.pem")).mode & 0o777).toBe(0o600);
    expect(readFileSync(join(keyDir, "review", "key.pem"), "utf8")).toBe(reviewKey);
    const sources = appCredentialSources(readFileSync(join(work, "github-apps.yaml"), "utf8"));
    expect(sources.review).toEqual({
      appId: "202",
      kind: "private_key_command",
      command: keyFileCommand(keyDir),
    });
    expect(sources.implement).toEqual({
      appId: "101",
      kind: "token_command",
      command: tokenCommand("IMPLEMENT_APP"),
    });
    expect(readFileSync(counter, "utf8")).toBe("r");
    const ran = Bun.spawnSync([...busyboxSh, "-c", sources.review?.command ?? ""], {
      env: { PATH: process.env.PATH, HOME: "/nonexistent" },
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(ran.stderr.toString()).toBe("");
    expect(ran.exitCode).toBe(0);
    expect(ran.stdout.toString()).toBe(reviewKey);
    expect(JSON.parse(line(stdout, "logins "))).toEqual({
      implement: "example-implement[bot]",
      review: "example-review[bot]",
    });
    holdsNoKey(stdout + stderr, keyIDs);
    holdsNoToken(stdout + stderr);
  });

  test("a call that writes the review role without --key-dir is refused and writes nothing", async () => {
    const counter = join(dir, "key-command-unrun");
    rmSync(counter, { force: true });
    const { code, stdout, stderr, work } = await githubApps(
      {
        ...appInputs,
        LEGION_E2E_REVIEW_APP_KEY_COMMAND: `printf r >>${shellQuote(counter)}; cat -- ${shellQuote(reviewKeyFile)}`,
      },
      `require_app_inputs implement review
write_github_apps implement review
echo "wrote the block"`
    );
    expect(code).toBe(1);
    expect(stdout).not.toContain("wrote the block");
    expect(stderr).toContain(
      "the review App's key must be resolved into a directory the caller's cleanup removes unconditionally, on every exit"
    );
    expect(stderr).toContain("--key-dir");
    expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    expect(existsSync(counter)).toBe(false);
  });

  test("two --key-dir flags are refused before the key or block is written", async () => {
    const { code, stdout, stderr, work } = await githubApps(
      appInputs,
      `require_app_inputs implement review
write_github_apps --key-dir "$work/app-key" --key-dir "$work/other" implement review
echo "wrote the block"`
    );
    expect(code).toBe(1);
    expect(stdout).not.toContain("wrote the block");
    expect(stderr).toContain("pass --key-dir only once");
    expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    expect(existsSync(join(work, "app-key"))).toBe(false);
  });

  test("a stale review_app_secret in the environment asks the broker nothing and reaches no strip list", async () => {
    const argvLog = join(dir, "argv-stale-secret");
    rmSync(argvLog, { force: true });
    const { code, stdout, stderr, work } = await githubApps(
      {
        ...appInputs,
        review_app_secret: "STALE_REVIEW_SECRET",
        ARGV_LOG: argvLog,
      },
      `require_app_inputs implement review
echo "unsets \${app_key_unsets[*]}"
write_github_apps --key-dir "$work/app-key" implement review
check_github_apps implement review
echo wrote`
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout).toContain("wrote");
    const asked = readFileSync(argvLog, "utf8").trim().split("\n");
    expect(asked.map((argv) => argv.split(" ")[0])).toEqual(["IMPLEMENT_APP"]);
    expect(line(stdout, "unsets ")).toContain("-u IMPLEMENT_APP -u IMPLEMENT_APP_READ ");
    expect(line(stdout, "unsets ")).not.toContain("STALE_REVIEW_SECRET");
    const sources = appCredentialSources(readFileSync(join(work, "github-apps.yaml"), "utf8"));
    expect(sources.review).toEqual({
      appId: "202",
      kind: "private_key_command",
      command: keyFileCommand(join(work, "app-key")),
    });
  });

  test("a key command that reads the key between its PEM markers is a command, and is taken", async () => {
    const { code, stdout, stderr, work } = await githubApps(
      {
        ...appInputs,
        LEGION_E2E_REVIEW_APP_KEY_COMMAND: `awk '/-----BEGIN/,/-----END/' ${shellQuote(reviewKeyFile)}`,
      },
      proveBoth
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(line(stdout, "logins "))).toEqual({
      implement: "example-implement[bot]",
      review: "example-review[bot]",
    });
    expect(readFileSync(join(work, "app-key", "review", "key.pem"), "utf8")).toBe(reviewKey);
  });

  test("a key command carrying a long base64 word is a command, and is taken", async () => {
    const version = "QUJDREVGR0hJSg".repeat(25);
    const { code, stdout, stderr, work } = await githubApps(
      {
        ...appInputs,
        LEGION_E2E_REVIEW_APP_KEY_COMMAND: `printf '%s' ${version} >/dev/null; cat -- ${shellQuote(reviewKeyFile)}`,
      },
      proveBoth
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(line(stdout, "logins "))).toEqual({
      implement: "example-implement[bot]",
      review: "example-review[bot]",
    });
    expect(readFileSync(join(work, "app-key", "review", "key.pem"), "utf8")).toBe(reviewKey);
  });

  test("a key pasted as one base64 word is refused by name, with no part of it printed", async () => {
    const pasted = Buffer.from(reviewKey, "utf8").toString("base64");
    const { code, stdout, stderr, work } = await githubApps(
      { ...appInputs, LEGION_E2E_REVIEW_APP_KEY_COMMAND: pasted },
      proveBoth
    );
    expect(code).toBe(1);
    expect(stderr).toContain(
      "LEGION_E2E_REVIEW_APP_KEY_COMMAND is base64 characters and whitespace alone, which is a key pasted where its command goes"
    );
    expect(stderr).toContain("its value is not printed");
    expect(stderr).not.toContain(pasted.slice(0, 40));
    expect(stdout).not.toContain("logins");
    expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    holdsNoKey(stdout + stderr, keyIDs);
  });

  test("a key pasted as the base64 `base64` prints, wrapped at 76 columns, is refused with no line of it printed", async () => {
    const made = Bun.spawnSync(["base64", reviewKeyFile]);
    expect(made.exitCode).toBe(0);
    const pasted = made.stdout.toString();
    const lines = pasted.trimEnd().split("\n");
    expect(lines.length).toBeGreaterThan(20);
    expect(lines[0]?.length).toBe(76);
    const { code, stdout, stderr, work } = await githubApps(
      { ...appInputs, LEGION_E2E_REVIEW_APP_KEY_COMMAND: pasted },
      proveBoth
    );
    expect(code).toBe(1);
    expect(stderr).toContain(
      "LEGION_E2E_REVIEW_APP_KEY_COMMAND is base64 characters and whitespace alone, which is a key pasted where its command goes"
    );
    expect(stderr).toContain("its value is not printed");
    for (const wrapped of lines) expect(stdout + stderr).not.toContain(wrapped.slice(0, 20));
    expect(stdout).not.toContain("logins");
    expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    holdsNoKey(stdout + stderr, keyIDs);
  });

  test("a PEM pasted behind a leading newline or space is refused by name, with no part of it printed", async () => {
    for (const pasted of [`\n${reviewKey}`, `   ${reviewKey}`]) {
      const { code, stdout, stderr, work } = await githubApps(
        { ...appInputs, LEGION_E2E_REVIEW_APP_KEY_COMMAND: pasted },
        proveBoth
      );
      expect(code).toBe(1);
      expect(stderr).toContain(
        "LEGION_E2E_REVIEW_APP_KEY_COMMAND must name a command that prints the review App's private key, not the key itself"
      );
      expect(stderr).toContain("its value is not printed");
      expect(stdout).not.toContain("logins");
      expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
      holdsNoKey(stdout + stderr, keyIDs);
    }
  });
  const pemRefused =
    "LEGION_E2E_REVIEW_APP_KEY_COMMAND must name a command that prints the review App's private key, not the key itself";
  const base64Refused =
    "LEGION_E2E_REVIEW_APP_KEY_COMMAND is base64 characters and whitespace alone, which is a key pasted where its command goes";
  const linesRefused =
    "LEGION_E2E_REVIEW_APP_KEY_COMMAND has three or more lines that are 40 or more base64 characters alone";
  const pastedKeys = (): [string, string, string][] => [
    ["a PEM in quotes", `'${reviewKey}'`, pemRefused],
    ["a PEM after a byte-order mark", `\uFEFF${reviewKey}`, pemRefused],
    [
      "the PEM body and its END line, with no header line",
      reviewKey.trimEnd().split("\n").slice(1).join("\n"),
      linesRefused,
    ],
    [
      "openssl pkcs12 output, which opens with its Bag Attributes",
      `Bag Attributes\n    localKeyID: 54 69 6D 65\nKey Attributes: <No Attributes>\n${reviewKey}`,
      linesRefused,
    ],
    ["a PEM behind an export", `export K='${reviewKey}'`, linesRefused],
    [
      "base64 of the key in one quoted word",
      `'${Buffer.from(reviewKey, "utf8").toString("base64")}'`,
      base64Refused,
    ],
  ];
  const holdsNoKeyLine = (text: string) => {
    const wrapped = Bun.spawnSync(["base64", reviewKeyFile]);
    expect(wrapped.exitCode).toBe(0);
    for (const written of [...reviewKey.split("\n"), ...wrapped.stdout.toString().split("\n")]) {
      if (written.length >= 20) expect(text).not.toContain(written.slice(0, 20));
    }
  };

  test("each shape a pasted key arrives in is refused by name, with no line of it printed", async () => {
    for (const [shape, pasted, refusal] of pastedKeys()) {
      const { code, stdout, stderr, work } = await githubApps(
        { ...appInputs, LEGION_E2E_REVIEW_APP_KEY_COMMAND: pasted },
        proveBoth
      );
      expect(code, shape).toBe(1);
      expect(stderr, shape).toContain(refusal);
      expect(stderr, shape).toContain("its value is not printed");
      expect(stdout, shape).not.toContain("logins");
      expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
      holdsNoKey(stdout + stderr, keyIDs);
      holdsNoKeyLine(stdout + stderr);
    }
  });

  test("a key quoted with `>` before each line is refused, and no line of it is written to the working directory", async () => {
    const quoted = reviewKey
      .trimEnd()
      .split("\n")
      .map((written) => `> ${written}`)
      .join("\n");
    const { code, stdout, stderr, work } = await githubApps(
      { ...appInputs, LEGION_E2E_REVIEW_APP_KEY_COMMAND: quoted },
      `mkdir -p "$work/run-from"
cd "$work/run-from"
require_app_inputs implement review
write_github_apps --key-dir "$work/app-key" implement review
echo taken`
    );
    expect(code).toBe(1);
    expect(stderr).toContain(linesRefused);
    expect(stderr).toContain("its value is not printed");
    expect(stdout).not.toContain("taken");
    expect(readdirSync(join(work, "run-from"))).toEqual([]);
    expect(existsSync(join(work, "github-apps.yaml"))).toBe(false);
    holdsNoKey(stdout + stderr, keyIDs);
    holdsNoKeyLine(stdout + stderr);
  });

  test("the commands operators write are taken, whatever they mention, however many lines they have and whatever they redirect", async () => {
    for (const command of [
      "gcloud secrets versions access latest --secret=legion-review-app-key --project=legion-prod",
      "kubectl -n legion get secret review-app -o jsonpath='{.data.key}' | base64 -d",
      "cat ~/.config/legion/review-key.pem",
      "pass show legion/review-app-key",
      "op read op://legion/review-app/key.pem",
      "awk '/-----BEGIN/,/-----END/' ~/.config/legion/review-key.pem",
      'project=legion-prod\ngcloud secrets versions access latest \\\n  --secret=review-key --project="$project"',
      "gpg --quiet --decrypt ~/.legion/review-key.pem.gpg 2>/dev/null",
      'kubectl -n legion get secret review-app -o jsonpath="{.data.key}" | base64 -d \\\n  > /dev/stdout',
    ]) {
      const { code, stdout, stderr } = await githubApps(
        { ...appInputs, LEGION_E2E_REVIEW_APP_KEY_COMMAND: command },
        "require_app_inputs implement review\necho taken"
      );
      expect(stderr, command).toBe("");
      expect(code, command).toBe(0);
      expect(stdout, command).toContain("taken");
    }
  });

  test("a key left where its command goes has its armour and its long lines masked at the sink, caught by the guard or not", async () => {
    for (const [shape, pasted] of pastedKeys()) {
      const { code, stdout, stderr, work } = await githubApps(
        { ...appInputs, PASTED: pasted },
        `review_app_id=202
review_app_key_command=$PASTED
app_token_mint_key "$work/app-key" || echo "refused: $app_token_mint_failed"
echo done`
      );
      expect(code, shape).toBe(0);
      expect(stdout, shape).toContain("done");
      expect(stdout, shape).toContain("refused: the review App (App 202");
      const keyFile = join(work, "app-key", "review", "key.pem");
      const written = existsSync(keyFile) ? readFileSync(keyFile, "utf8") : "";
      holdsNoKey(stdout + stderr + written, keyIDs);
      holdsNoKeyLine(stdout + stderr + written);
    }
  });

  test("the relay masks the key material of a line and passes the rest of it on", async () => {
    const body = reviewKey.trimEnd().split("\n")[1];
    const armour = reviewKey.split("\n")[0];
    const { code, stdout, stderr } = await githubApps(
      {
        ...appInputs,
        MIXED: `printf 'ERROR: secret legion-review-app-key not found; read %s\\n' '${body}' >&2; printf '%s\\n' '${armour}' >&2; exit 4`,
      },
      `review_app_id=202
review_app_key_command=$MIXED
app_token_mint_key "$work/app-key" || echo "refused: $app_token_mint_failed"
echo done`
    );
    expect(code).toBe(0);
    expect(stdout).toContain("done");
    expect(stderr).toContain("ERROR: secret legion-review-app-key not found; read ");
    expect(stderr).toContain("read [redacted key]");
    expect(stderr.split("\n")).toContain("[redacted key]");
    holdsNoKey(stdout + stderr, keyIDs);
    holdsNoKeyLine(stdout + stderr);
  });

  test("the relay writes nothing of its own: the run's stderr holds the command's line, masked, and nothing else", async () => {
    const body = reviewKey.trimEnd().split("\n")[1];
    const { code, stdout, stderr, work } = await githubApps(
      {
        ...appInputs,
        PATH: `${warningAwk}:${fakeBin}:${process.env.PATH}`,
        LEGION_E2E_REVIEW_APP_KEY_COMMAND: `printf 'reading %s\\n' '${body}' >&2; cat -- ${shellQuote(reviewKeyFile)}`,
      },
      `require_app_inputs implement review
write_github_apps --key-dir "$work/app-key" implement review
echo written`
    );
    expect(code).toBe(0);
    expect(stdout).toContain("written");
    expect(stderr.split("\n")).toEqual(["reading [redacted key]"]);
    expect(readFileSync(join(work, "app-key", "review", "key.pem"), "utf8")).toBe(reviewKey);
    holdsNoKey(stdout + stderr, keyIDs);
    holdsNoKeyLine(stdout + stderr);
  });

  test("a key command whose stderr holds NUL bytes is still bounded at a megabyte and refused", async () => {
    const nulLines = `awk 'BEGIN { s = sprintf("%1022s", ""); gsub(/ /, "a", s); for (i = 0; i < 1024; i++) printf "@%s\\n", s }' | tr '@' '\\000' >&2`;
    const { code, stdout, stderr, work } = await githubApps(
      {
        ...appInputs,
        NUL_STDERR: `${nulLines}; printf 'ghp_%s\\n' ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 >&2; cat -- ${shellQuote(reviewKeyFile)}`,
      },
      `review_app_id=202
review_app_key_command=$NUL_STDERR
set +e
app_token_mint_command "$work/direct-key.pem" "$NUL_STDERR"
printf 'status %s\n' "$?"
set -e
app_token_mint_key "$work/app-key" || echo "refused: $app_token_mint_failed"
echo done`
    );
    expect(code).toBe(0);
    expect(stdout.split("\n")).toContain("status 123");
    expect(stdout).toContain(
      "refused: the review App (App 202, LEGION_E2E_REVIEW_APP_KEY_COMMAND) gave no private key for"
    );
    expect(stdout).toContain("the key command wrote more than 1048576 bytes to stderr");
    expect(stdout).toContain("done");
    expect(existsSync(join(work, "direct-key.pem"))).toBe(false);
    expect(existsSync(join(work, "app-key", "review", "key.pem"))).toBe(false);
    expect(stderr).not.toContain("\0");
    expect(stderr.split("\n")).toContain("?[redacted key]");
    expect(stdout + stderr).not.toContain("ghp_ABCDEFGHIJKLMNO");
    holdsNoToken(stdout + stderr);
    holdsNoKey(stdout + stderr, keyIDs);
  });

  test("the key command's stderr masks a key's body line", async () => {
    const body = reviewKey.trimEnd().split("\n")[1];
    const relayed = await githubApps(
      { ...appInputs, PASTED: `printf '%s\\n' '${body}' >&2; exit 7` },
      `review_app_id=202
review_app_key_command=$PASTED
app_token_mint_key "$work/app-key" || echo "refused: $app_token_mint_failed"
echo done`
    );
    expect(relayed.code).toBe(0);
    expect(relayed.stdout).toContain("done");
    expect(relayed.stderr.split("\n")).toContain("[redacted key]");
    holdsNoKey(relayed.stdout + relayed.stderr, keyIDs);
    holdsNoKeyLine(relayed.stdout + relayed.stderr);
  });
});

import { beforeAll, expect } from "bun:test";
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
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { unrealReader } from "./proc-root";
import { libRowBoundMs, rowWaits } from "./row-waits";
import { plainPathDirectories, shellQuote } from "./script-functions";

const script = join(import.meta.dir, "..", "claude-backend-tmux.sh");
const dir = temporaryDirectory("claude-backend-key-runner-test");
const waits = rowWaits(libRowBoundMs);

const bin = join(dir, "bin");
const scratchDirectory = plainPathDirectories("claude-backend-key-runner-tmp");
const proc = join(dir, "proc");
const asked = join(dir, "secrets-asked");
const keyFile = join(dir, "anthropic-key");
const pinned = readFileSync(join(import.meta.dir, "..", "..", "..", ".bun-version"), "utf8").trim();
const keyCommandPrints = "a stand-in review App key, printed by the key command of this run";
const keyRead = join(dir, "review-key-the-block-reads");
const tokenRead = join(dir, "implement-token-the-block-reads");
function stub(name: string, body: string) {
  writeFileSync(join(bin, name), `#!/bin/sh\n${body}\n`);
  chmodSync(join(bin, name), 0o755);
}
const tools = [
  "bash",
  "sh",
  "jq",
  "awk",
  "sed",
  "tr",
  "cat",
  "mktemp",
  "date",
  "getconf",
  "readlink",
  "realpath",
  "dirname",
  "basename",
  "grep",
  "env",
  "rm",
  "mkdir",
  "chmod",
  "ls",
  "head",
  "tail",
  "cut",
  "sort",
  "uniq",
  "wc",
  "sleep",
  "kill",
  "id",
  "stat",
  "seq",
  "timeout",
  "touch",
  "cp",
  "mv",
  "ln",
  "find",
  "xargs",
  "tee",
  "od",
  "base64",
  "flock",
  "ps",
  "sha256sum",
  "printenv",
];
const found = new Map(tools.map((name) => [name, hostTool(name)] as const));
const host = hostGate({ programs: [...tools, "mkfifo"] });

beforeAll(() => {
  if (host.missing) return;
  mkdirSync(bin);
  mkdirSync(proc);
  const quiet = ["go", "docker", "ss", "tmux", "mise", "gh", "jj", "pgrep", "claude", "python3"];
  for (const name of quiet) stub(name, "exit 0");
  stub("curl", "printf 200");
  stub(
    "secrets",
    `printf '%s\\n' "$*" >> ${shellQuote(asked)}\necho "no secret named $2" >&2\nexit 1`
  );
  stub(
    "agent-secrets",
    'name=$1; shift; while [ "$1" != -- ]; do shift; done; shift; export "$name={}"; exec "$@"'
  );
  stub(
    "bun",
    `case $1 in --version) echo ${pinned}; exit 0 ;; esac
for arg in "$@"; do case $arg in *github-apps.yaml) yaml=$arg ;; esac; done
sh -c "$(sed -n 's/^    private_key_command: //p' "$yaml" | jq -r .)" >${shellQuote(keyRead)}
sh -c "$(sed -n 's/^    token_command: //p' "$yaml" | jq -r .)" >${shellQuote(tokenRead)}
printf '{"implement":"example-implement[bot]","review":"example-review[bot]"}'`
  );
  for (const [name, path] of found) {
    if (path !== null) symlinkSync(path, join(bin, name));
  }
  writeFileSync(keyFile, "sk-test\n", { mode: 0o600 });
});

host.test(
  "the prerequisites reach both Apps' credentials and never ask the box's own secrets store",
  () => {
    const scratch = scratchDirectory();
    const walked = unrealReader(proc);
    const run = Bun.spawnSync(["bash", script], {
      env: {
        HOME: dir,
        PATH: bin,
        TMPDIR: scratch,
        proc_root: proc,
        LEGION_E2E_MODEL_ROUTE: "key-file",
        LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile,
        LEGION_E2E_REVIEW_APP_KEY_COMMAND: `printf %s '${keyCommandPrints}'`,
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: Math.max(1, Math.floor(waits.end() - performance.now())),
      killSignal: "SIGKILL",
    });
    const output = run.stdout.toString() + run.stderr.toString();
    expect(
      walked(),
      `refuse_leftovers read no entry of the proc root it was given:\n${output}`
    ).toBe(true);
    expect(output).toContain(
      "the implement App acts on GitHub as example-implement[bot] and the review App as " +
        "example-review[bot]"
    );
    expect(output).not.toMatch(/^FAIL prerequisites: secrets\b/m);
    expect(readFileSync(keyRead, "utf8")).toBe(keyCommandPrints);
    expect(readFileSync(tokenRead, "utf8")).toBe("{}\n");
    expect(existsSync(asked) ? readFileSync(asked, "utf8") : "").toBe("");
  }
);

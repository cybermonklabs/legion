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
import { callerMiseEnvironment, seedMiseState } from "@legion/test-fixtures/mise-environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { unrealReader } from "./proc-root";
import { libRowBoundMs, rowWaits } from "./row-waits";
import { plainPathDirectories, shellQuote } from "./script-functions";

// claude-backend-tmux.sh's prerequisites on a box whose own `secrets` store holds no App credential
// (the devbox once its local copies of another deployment's keys were removed): the run must reach
// its two role Apps' credentials through the secrets broker's client, `agent-secrets`, and the
// operator's own key command alone, and never ask the local store, or it can never pass there.
// Every tool the prerequisites ask for is a stand-in, so the run touches nothing outside this
// test's own directories, and the stand-ins answer as far as read_app_logins, the last
// prerequisite that reaches an App credential: a run that stopped before it would say nothing
// about where those credentials came from. It stops soon after: `mise` resolves no real binary for
// the run's own PATH, and then the stand-in `gh` acts as no account for the proof human, which
// ends the run.
const script = join(import.meta.dir, "..", "claude-backend-tmux.sh");
const dir = temporaryDirectory("claude-backend-key-runner-test");
// The row's one bound is the directory's (lib/row-waits.ts): the run below is killed at the end of
// the row's waits, 20 s before it, so a run that hangs fails here with its output, and how long the
// prerequisites take on a loaded host decides nothing short of that.
const waits = rowWaits(libRowBoundMs);

const bin = join(dir, "bin");
// The run's TMPDIR, made in the row: claude-backend-tmux.sh makes its work directory there, whose
// app-key it hands write_github_apps as --key-dir, and lib/github-apps.sh's app_token_dir_ok
// refuses any character in that path but letters, digits and `_ . / -`. So it comes from a base
// that holds no other (plainPathDirectories); every other path of this file stays under `dir`.
const scratchDirectory = plainPathDirectories("claude-backend-key-runner-tmp");
// The run's own mise state, seeded with the caller's trust records (seedMiseState). hostTool sees
// through a link to mise alone, so a tool linked into the run's bin below can still be a wrapper
// script that hands the call to mise, which finds the version it runs through the caller's mise
// configuration, and the run's HOME is this directory.
const miseState = join(dir, "mise-state");
// The proc root refuse_leftovers reads in prerequisites (`${proc_root:-/proc}`). Over the host's
// /proc it reads every process the host has, so the host's process count sets the row's time, and
// a process an earlier run of the proof left anywhere on the host, its driver gone, fails the row.
// Every process the run has started by then, such as the transcript's tee, belongs to its live
// driver or names no run, so refuse_leftovers names none of them. No earlier run's process is the
// row's: the root holds one unreal pid whose command line refuse_leftovers reads (unrealReader).
// The teardown's stop_marked_processes reads the same root and finds no process naming this run.
const proc = join(dir, "proc");
// Where the stand-in `secrets` records that it was asked.
const asked = join(dir, "secrets-asked");
const keyFile = join(dir, "anthropic-key");
// The release prerequisites admits: it refuses any other Bun before it runs lib/app-logins.ts, so
// the stand-in `bun` below names the pin out of the file that check reads when the check asks it
// for its release and the binary it runs (pinned_bun, lib/rig.sh).
const pinned = readFileSync(join(import.meta.dir, "..", "..", "..", ".bun-version"), "utf8").trim();
// What the operator's own key command prints here, which is the review App's whole credential:
// prerequisites runs that command once, on the driver, into the run's own 0600 key file, and the
// block it writes carries a `cat` of that file. It holds no apostrophe, since the row below gives
// the command as a single-quoted `printf` argument.
const keyCommandPrints = "a stand-in review App key, printed by the key command of this run";
// Where the stand-in lib/app-logins.ts below leaves each App's credential as the block hands it to
// the daemon: the review App's key from its private_key_command, the implement App's token from
// its token_command.
const keyRead = join(dir, "review-key-the-block-reads");
const tokenRead = join(dir, "implement-token-the-block-reads");
function stub(name: string, body: string) {
  writeFileSync(join(bin, name), `#!/bin/sh\n${body}\n`);
  chmodSync(join(bin, name), 0o755);
}
// The real programs the run needs on the PATH it is given: each is linked into the run's own bin
// below. A host missing one of them would run the script against a PATH without it, which fails
// at whichever line first calls it, so the row is skipped and names what is missing instead.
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
  // The implement App's token command prints the release with printenv, a program and not a
  // shell builtin (lib/github-apps.sh, app_token_command).
  "printenv",
];
// The gate is given every name: it walks each one and names the missing ones in its warning.
// `found` is the run's own walk, whose real binaries the stand-in PATH below is built from.
const found = new Map(tools.map((name) => [name, hostTool(name)] as const));
// mkfifo serves unrealReader only and is not part of the run's PATH.
const host = hostGate({ programs: [...tools, "mkfifo"] });

// Nothing below is read by a run that will not happen, so a host that skips builds none of it;
// and it is built in a hook, below the one the reservation registered, so a run that selects no
// row of this file builds none of it either.
beforeAll(() => {
  if (host.missing) return;
  mkdirSync(bin);
  mkdirSync(proc);
  seedMiseState(miseState);
  // The stand-ins the prerequisites need only find: each prints nothing and exits 0.
  const quiet = ["go", "docker", "ss", "tmux", "mise", "gh", "jj", "pgrep", "claude", "python3"];
  for (const name of quiet) stub(name, "exit 0");
  // Anthropic accepts the model key.
  stub("curl", "printf 200");
  // The box's own store holds no App credential, and records that it was asked.
  stub(
    "secrets",
    `printf '%s\\n' "$*" >> ${shellQuote(asked)}\necho "no secret named $2" >&2\nexit 1`
  );
  // The broker's client the implement App's token comes through: it runs the command after `--`
  // with that secret's release in its environment, under whatever flags the token command gave.
  stub(
    "agent-secrets",
    'name=$1; shift; while [ "$1" != -- ]; do shift; done; shift; export "$name={}"; exec "$@"'
  );
  // The pinned Bun, and lib/app-logins.ts with it: prerequisites holds the release to the pin
  // before it runs that script, and the script runs each App's credential command out of the
  // block the lib wrote, as the daemon runs it. This stand-in does that much, leaves what each
  // command printed where the row below reads it, and answers with the logins its caller parses.
  stub(
    "bun",
    `case $1 in -e) printf '%s\\n%s\\n' ${pinned} "$0"; exit 0 ;; esac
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
        // The caller's mise configuration, for a linked wrapper that hands the call to mise, and
        // none of its [env] (MISE_NO_ENV): mise applies that env over the run's own variables.
        ...callerMiseEnvironment(miseState),
        proc_root: proc,
        LEGION_E2E_MODEL_ROUTE: "key-file",
        LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile,
        // The review App's key command, which prerequisites requires and has no default for
        // (lib/github-apps.sh). It runs once, here on the driver, before the Bun pin check and
        // lib/app-logins.ts, and what it prints is the key the block's `cat` then reads.
        // `printf` is the shell's own builtin, so it answers under this run's stand-in PATH.
        LEGION_E2E_REVIEW_APP_KEY_COMMAND: `printf %s '${keyCommandPrints}'`,
      },
      stdout: "pipe",
      stderr: "pipe",
      // The run ends before the row's bound, so a run that hangs fails here with its output. The
      // end is SIGKILL: the script traps TERM (`trap 'exit 143' TERM`, claude-backend-tmux.sh), and
      // bash runs that trap only once its foreground command ends, so a TERM would wait out a
      // command that hangs. spawnSync takes whole milliseconds, and reads 0 as no bound at all.
      timeout: Math.max(1, Math.floor(waits.end() - performance.now())),
      killSignal: "SIGKILL",
    });
    const output = run.stdout.toString() + run.stderr.toString();
    expect(
      walked(),
      `refuse_leftovers read no entry of the proc root it was given:\n${output}`
    ).toBe(true);
    // read_app_logins passed, so every assertion below is about a run that resolved both App
    // credentials rather than one a stand-in stopped before them.
    expect(output).toContain(
      "the implement App acts on GitHub as example-implement[bot] and the review App as " +
        "example-review[bot]"
    );
    expect(output).not.toMatch(/^FAIL prerequisites: secrets\b/m);
    // Each credential as the block hands it to the daemon: the review App's key is what the
    // operator's command printed, through the run's own key file, and the implement App's token
    // is the broker client's release, which printenv ends with a newline that every reader of a
    // release trims. A prerequisites that reached either through the box's own store would leave
    // another value here and a line in `asked`.
    expect(readFileSync(keyRead, "utf8")).toBe(keyCommandPrints);
    expect(readFileSync(tokenRead, "utf8")).toBe("{}\n");
    expect(existsSync(asked) ? readFileSync(asked, "utf8") : "").toBe("");
  }
);

import { beforeAll } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const fakeDispatch = `#!/usr/bin/env bash
printf '%s\\n' "$*" >>"$FAKE_DISPATCH_LOG"
printf '%s' "$FAKE_DISPATCH_ERR" >&2
answer=FAKE_DISPATCH_OUT_\${1//[^a-z]/_}
previous=
for word in "$@"; do
  if [ "$previous" = --issue ] && [[ $word =~ ^[A-Za-z0-9_-]+$ ]]; then
    keyed=\${answer}_\${word//-/_}
    [ -z "\${!keyed+set}" ] || answer=$keyed
  fi
  previous=$word
done
printf '%s' "\${!answer-$FAKE_DISPATCH_OUT}"
exit "\${FAKE_DISPATCH_EXIT:-0}"
`;

const found = Bun.which("bash", { PATH: "/usr/bin:/bin" });
if (found === null) throw new Error("no bash in /usr/bin or /bin");
const bash: string = found;

export interface ReadRun {
  code: number;
  stdout: string;
  stderr: string;
  calls: string;
}

export function fakeDispatchRead(
  script: string,
  dir: string,
  defaults: string[]
): (
  out: string | Readonly<Record<string, string>>,
  args?: string[],
  exit?: number,
  path?: string,
  err?: string
) => ReadRun {
  beforeAll(() => {
    writeFileSync(join(dir, "dispatch"), fakeDispatch, { mode: 0o755 });
  });
  let runs = 0;
  return (out, args = defaults, exit = 0, path = `${dir}:/usr/bin:/bin`, err = "") => {
    const log = join(dir, `calls-${++runs}`);
    writeFileSync(log, "");
    const answers =
      typeof out === "string"
        ? { FAKE_DISPATCH_OUT: out }
        : Object.fromEntries(
            Object.entries(out).map(([command, answer]) => [`FAKE_DISPATCH_OUT_${command}`, answer])
          );
    const result = Bun.spawnSync([bash, script, ...args], {
      env: {
        PATH: path,
        HOME: dir,
        FAKE_DISPATCH_LOG: log,
        FAKE_DISPATCH_OUT: "",
        ...answers,
        FAKE_DISPATCH_ERR: err,
        FAKE_DISPATCH_EXIT: String(exit),
      },
    });
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
      calls: readFileSync(log, "utf8"),
    };
  };
}

export function changed(
  lines: readonly string[],
  pick: RegExp,
  edit: (line: string) => string
): string {
  return `${lines.map((line) => (pick.test(line) ? edit(line) : line)).join("\n")}\n`;
}

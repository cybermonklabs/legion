import { expect, test } from "bun:test";
import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./lib/script-functions";

const jq = hostTool("jq");
const scratch = temporaryDirectories("single-node-toolchain-homes");
const functions = scriptFunctions(
  join(import.meta.dir, "single-node-acceptance.sh"),
  join(import.meta.dir, "lib", "rig-services.sh")
);

for (const configured of [false, true]) {
  test(`the rig pins ${configured ? "configured" : "default"} Rust homes for the sandbox`, () => {
    const work = scratch();
    if (jq === null) throw new Error("scratch_pane_env needs jq");
    mkdirSync(join(work, "bin"));
    symlinkSync(jq, join(work, "bin", "jq"));
    writeFileSync(join(work, "github-apps.yaml"), "github_apps: {}\n");
    const run = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -euo pipefail
work=$1 state=$1/state model_base_url=
export HOME=/operator
unset RUSTUP_HOME CARGO_HOME
if [[ $2 == yes ]]; then
  export RUSTUP_HOME='/toolchains/rust up' CARGO_HOME='/toolchains/cargo home'
fi
scratch_legion_config() { printf 'project: RIG\\n'; }
${functions("github_uses_airlock")}
${functions("scratch_pane_env")}
${functions("write_legion_config")}
write_legion_config
cat "$work/legion.yaml"`,
        "sandbox-env",
        work,
        configured ? "yes" : "no",
      ],
      { env: { PATH: `${join(work, "bin")}:${process.env.PATH}` } }
    );
    expect(run.stderr.toString()).toBe("");
    expect(run.exitCode).toBe(0);
    const config = Bun.YAML.parse(run.stdout.toString()) as {
      runtime: { tmux: { pane_env: Record<string, string> } };
    };
    expect(config.runtime.tmux.pane_env).toMatchObject({
      RUSTUP_HOME: configured ? "/toolchains/rust up" : "/operator/.rustup",
      CARGO_HOME: configured ? "/toolchains/cargo home" : "/operator/.cargo",
      XDG_CONFIG_HOME: `${work}/state/home/.config`,
    });
  });
}

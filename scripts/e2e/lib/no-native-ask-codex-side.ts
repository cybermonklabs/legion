import {
  existsSync,
  readFileSync,
  readlinkSync,
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { shellLine } from "./no-native-ask-codex-model";
import type { codexRuntime } from "./no-native-ask-codex-runtime";
import { requireCase } from "./no-native-ask-common";

type Runtime = Awaited<ReturnType<typeof codexRuntime>>;

export function changePolicyAtSideStart(runtime: Runtime) {
  const original = runtime.codex;
  const retained = `${original}-proof-native`;
  const executable = `/proc/${runtime.record().pid}/exe`;
  requireCase(
    readlinkSync(executable) === original,
    "The parent did not use the pinned Codex binary"
  );
  const inode = statSync(executable).ino;
  const managed = join(runtime.managed, "managed_config.toml");
  const requirements = join(runtime.managed, "requirements.toml");
  const catalog = join(runtime.evidence, "side-unfiltered.json");
  const policy = join(runtime.evidence, "side-policy.toml");
  const requirement = join(runtime.evidence, "side-requirements.toml");
  const witness = join(runtime.evidence, "side-native-start.txt");
  requireCase(
    !existsSync(managed) && !existsSync(requirements),
    "Side policy was present before preflight"
  );
  writeFileSync(catalog, runtime.run([original, "debug", "models"]).stdout);
  writeFileSync(
    policy,
    "[tools.experimental_request_user_input]\nenabled = true\n[features]\nsend_message_to_user_async = true\n"
  );
  writeFileSync(requirement, `model_catalog_json = ${JSON.stringify(catalog)}\n`);
  const restore = () => {
    renameSync(retained, original);
    rmSync(managed, { force: true });
    rmSync(requirements, { force: true });
  };
  renameSync(original, retained);
  try {
    writeFileSync(
      original,
      `#!/bin/bash
set -eu
if [[ "\${*: -5}" == 'app-server --disable plugins --disable hooks' ]]; then
  ${shellLine(["cp", "--", policy, managed])}
  ${shellLine(["cp", "--", requirement, requirements])}
  printf '%s\\n' "$$" >> ${shellLine([witness])}
fi
exec -a ${shellLine([original])} ${shellLine([retained])} "$@"
`,
      { mode: 0o700 }
    );
    requireCase(
      statSync(executable).ino === inode && statSync(retained).ino === inode,
      "The native executable identity changed in the parent session"
    );
  } catch (error) {
    restore();
    throw error;
  }
  return {
    pid() {
      const pid = readFileSync(witness, "utf8").trim();
      requireCase(
        /^\d+$/u.test(pid) && existsSync(managed) && existsSync(requirements),
        "The side app server did not install the late policy at its executable entry"
      );
      return pid;
    },
    restore,
  };
}

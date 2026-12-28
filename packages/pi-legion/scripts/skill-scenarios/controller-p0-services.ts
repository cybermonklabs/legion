import path from "node:path";

export function controllerP0Services(
  postgres: string | undefined,
  nats: string | undefined,
  jetStream: boolean
): {
  SKILL_SCENARIOS_POSTGRES_URL: string | undefined;
  SKILL_SCENARIOS_NATS_URL: string | undefined;
} {
  const given = jetStream && Boolean(postgres && nats);
  return {
    SKILL_SCENARIOS_POSTGRES_URL: given ? postgres : undefined,
    SKILL_SCENARIOS_NATS_URL: given ? nats : undefined,
  };
}

const PREBUILTS = [
  "SKILL_SCENARIOS_PREBUILT_TEXTS",
  "SKILL_SCENARIOS_PREBUILT_LISTENER",
  "SKILL_SCENARIOS_PREBUILT_DISPATCH",
  "SKILL_SCENARIOS_PREBUILT_FIXTUREBUCKETS",
  "SKILL_SCENARIOS_PREBUILT_CONNECTIONS",
  "SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST",
  "SKILL_SCENARIOS_PREBUILT_PLUGINS",
] as const;

/**
 * Only paths matching Bazel's declared runfiles can acquire this checkout's key.
 * Caller-supplied inputs keep their original provenance and required-prebuilt setting.
 */
export function controllerP0Prebuilts(
  env: Readonly<Record<string, string | undefined>>,
  currentKey: () => string
): Record<string, string | undefined> | undefined {
  const runfiles = env.TEST_SRCDIR;
  const declared =
    runfiles &&
    PREBUILTS.some(
      (name) => env[name.replace("SKILL_SCENARIOS_PREBUILT_", "BUN_RUNNER_RUNFILE_ONLY_")]
    ) &&
    PREBUILTS.every(
      (name) =>
        !env[name] ||
        env[name] === env[name.replace("SKILL_SCENARIOS_PREBUILT_", "BUN_RUNNER_RUNFILE_ONLY_")]
    );
  const programs = Object.fromEntries(
    PREBUILTS.map((name) => {
      const value = env[name];
      return [name, value && runfiles ? path.resolve(runfiles, value) : value];
    })
  );
  if (
    !declared &&
    !Object.values(programs).some(Boolean) &&
    env.SKILL_SCENARIOS_REQUIRE_PREBUILT !== "1"
  )
    return undefined;
  return {
    ...programs,
    SKILL_SCENARIOS_PREBUILT_KEY: declared ? currentKey() : env.SKILL_SCENARIOS_PREBUILT_KEY,
    SKILL_SCENARIOS_REQUIRE_PREBUILT: declared ? "1" : env.SKILL_SCENARIOS_REQUIRE_PREBUILT,
  };
}

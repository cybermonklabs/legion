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
  "SKILL_SCENARIOS_PREBUILT_CIPHERFAKE",
  "SKILL_SCENARIOS_PREBUILT_LEGION",
  "SKILL_SCENARIOS_PREBUILT_PLUGINS",
] as const;

/**
 * The programs and plugin archives Bazel built for the cases, or undefined outside Bazel. A caller's
 * own prebuilts are never read: nothing here can tell which checkout they were built from, and the
 * cases run what they get as this checkout's.
 */
export function controllerP0Prebuilts(
  env: Readonly<Record<string, string | undefined>>
): Record<string, string | undefined> | undefined {
  const runfiles = env.TEST_SRCDIR;
  if (!runfiles) return undefined;
  return Object.fromEntries(
    PREBUILTS.map((name) => {
      const value = env[name];
      return [name, value && path.resolve(runfiles, value)];
    })
  );
}

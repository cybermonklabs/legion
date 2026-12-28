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

interface ControllerP0Prebuilts {
  readonly programs: Readonly<Record<string, string | undefined>>;
  readonly key: string | undefined;
  readonly required: string | undefined;
}

export function controllerP0Prebuilts(
  env: Readonly<Record<string, string | undefined>>,
  currentKey: () => string
): ControllerP0Prebuilts | undefined {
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
    programs,
    key: declared ? currentKey() : env.SKILL_SCENARIOS_PREBUILT_KEY,
    required: declared ? "1" : env.SKILL_SCENARIOS_REQUIRE_PREBUILT,
  };
}

export function controllerP0PrebuiltEnvironment(
  prebuilts: ControllerP0Prebuilts | undefined
): Record<string, string | undefined> {
  if (prebuilts === undefined) return {};
  return {
    ...prebuilts.programs,
    SKILL_SCENARIOS_PREBUILT_KEY: prebuilts.key,
    SKILL_SCENARIOS_REQUIRE_PREBUILT: prebuilts.required,
  };
}

import { holdSecret } from "@legion/contracts/held-secrets";
import { readSecretFile } from "@legion/envoy-client/secret-file";

export type LegionSessionKind = { kind: "controller" } | { kind: "not-legion" };

export function classifySession(env: NodeJS.ProcessEnv): LegionSessionKind {
  return { kind: env.LEGION_CONTROLLER === "1" ? "controller" : "not-legion" };
}

export function requiredEnvironment(env: NodeJS.ProcessEnv, key: string): string {
  const value = env[key];
  if (!value) throw new Error(`${key} is required for Legion`);
  return value;
}

export async function requiredSecret(env: NodeJS.ProcessEnv, key: string): Promise<string> {
  const fileKey = `${key}_FILE`;
  const file = env[fileKey];
  if (file !== undefined) return readSecretFile(fileKey, file);
  return holdSecret(requiredEnvironment(env, key));
}

export async function requiredControllerCapability(env: NodeJS.ProcessEnv): Promise<string> {
  if (env.LEGION_CONTROLLER_SECRET_FILE !== undefined) {
    return readSecretFile("LEGION_CONTROLLER_SECRET_FILE", env.LEGION_CONTROLLER_SECRET_FILE);
  }
  const secret = env.LEGION_CONTROLLER_SECRET;
  if (!secret) {
    throw new Error(
      "LEGION_CONTROLLER_SECRET or LEGION_CONTROLLER_SECRET_FILE is required to claim the controller. " +
        "Launch OMP with one of them in its environment before running /legion-claim-controller."
    );
  }
  return holdSecret(secret);
}

import { isStepRole, type LegionStepRole } from "@legion/contracts";
import { holdSecret } from "@legion/contracts/held-secrets";
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";
import { readSecretFile } from "@legion/envoy-client/secret-file";

export type LegionSessionKind =
  | { kind: "controller" }
  | { kind: "root-architect"; tree: string }
  | {
      kind: "phase-worker";
      role: LegionStepRole;
      tree: string;
      issue: string;
      type?: string;
      generatedRetro?: true;
    }
  | { kind: "not-legion" };

export function classifySession(env: NodeJS.ProcessEnv): LegionSessionKind {
  if (env.LEGION_CONTROLLER !== undefined && env.LEGION_TREE !== undefined) {
    throw new Error("Legion session has both controller and tree launch markers");
  }

  if (env.LEGION_CONTROLLER === "1") return { kind: "controller" };

  if (env.LEGION_ROLE === undefined) return { kind: "not-legion" };

  if (!isStepRole(env.LEGION_ROLE)) {
    throw new Error(`LEGION_ROLE "${env.LEGION_ROLE}" is not an issue role`);
  }
  const tree = requiredEnvironment(env, "LEGION_TREE");
  const issue = requiredEnvironment(env, "LEGION_ISSUE");
  if (env.LEGION_ROLE === "architect" && issue === tree) {
    return { kind: "root-architect", tree };
  }
  const type = env.LEGION_ROLE_TYPE;
  return {
    kind: "phase-worker",
    role: env.LEGION_ROLE,
    tree,
    issue,
    ...(type ? { type } : {}),
    ...(env.LEGION_ROLE === "retro" && type === "review" && env.LEGION_GENERATED_RETRO === "1"
      ? { generatedRetro: true }
      : {}),
  };
}

export function requiredEnvironment(env: NodeJS.ProcessEnv, key: string): string {
  const value = env[key];
  if (!value) throw new Error(`${key} is required for Legion`);
  return value;
}

export function launcherRunsProcess(env: NodeJS.ProcessEnv): boolean {
  return (env[LAUNCHER_SOCKET_VARIABLE]?.trim() ?? "") !== "";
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

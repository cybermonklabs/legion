import type { Kube } from "./api";
import { run } from "./processes";

export const tokenDirectory = "/var/run/operator";
const agentDirectory = "/home/legion/.omp/profiles/legion/agent";
const overlay = "/etc/legion-operator/overlay.yml";

export type Model = {
  /** The base URL of Anthropic's messages API: a gateway, or a scripted model. Codex asks OpenAI's responses API at its /v1. */
  url: string;
  name: string;
  codex: string;
  /** Prints the key of that API; without it the key is a word that no real API takes. */
  tokenCommand?: string;
};

export const tokenOf = async ({ tokenCommand }: Model) =>
  tokenCommand ? (await run(["sh", "-c", tokenCommand])).trim() : "no-key";

/** The files and settings by which every agent reaches the model, as a piece of legion.yaml. */
export function modelSettings({ url, name, codex }: Model, configMap: string, secret: string) {
  const models = {
    providers: {
      anthropic: {
        baseUrl: url,
        auth: "apiKey",
        api: "anthropic-messages",
        apiKey: `!cat ${tokenDirectory}/token`,
        models: [
          {
            id: name,
            name,
            reasoning: true,
            input: ["text", "image"],
            contextWindow: 200000,
            maxTokens: 64000,
            cost: { input: 2, output: 10, cacheRead: 0.1, cacheWrite: 2.5 },
          },
        ],
      },
    },
  };
  const roles = [
    "default",
    "smol",
    "slow",
    "vision",
    "plan",
    "commit",
    "tiny",
    "task",
    "review",
    "deep",
    "oracle",
  ];
  const settings = {
    modelRoles: Object.fromEntries(roles.map((role) => [role, `anthropic/${name}`])),
    defaultThinkingLevel: "low",
  };
  const file = (key: string, path: string) => ({
    volume: "models",
    mount_path: path,
    sub_path: key,
  });
  const config: Kube = {
    model_key_command: `cat ${tokenDirectory}/token`,
    runtime: {
      kubernetes: {
        pod: {
          env: {
            PI_CONFIG_FILES: overlay,
            ANTHROPIC_BASE_URL: url,
            ANTHROPIC_MODEL: name,
            LEGION_CODEX_BASE_URL: `${url.replace(/\/+$/, "")}/v1`,
            LEGION_CODEX_MODEL: codex,
          },
          volumes: [
            { name: "models", config_map: { name: configMap } },
            { name: "model-key", secret: { name: secret } },
          ],
          volume_mounts: [
            file("models.yml", `${agentDirectory}/models.yml`),
            file("overlay.yml", overlay),
            { volume: "model-key", mount_path: tokenDirectory },
          ],
        },
      },
    },
  };
  const text = (value: unknown) => Bun.YAML.stringify(value, null, 2) ?? "";
  return { config, data: { "models.yml": text(models), "overlay.yml": text(settings) } };
}

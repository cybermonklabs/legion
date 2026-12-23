import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";

interface ProviderHost {
  registerProvider(
    name: string,
    config: {
      readonly baseUrl: string;
      readonly api: "anthropic-messages";
      readonly apiKey: string;
      readonly models: readonly {
        readonly id: string;
        readonly name: string;
        readonly reasoning: boolean;
        readonly input: readonly "text"[];
        readonly cost: {
          readonly input: number;
          readonly output: number;
          readonly cacheRead: number;
          readonly cacheWrite: number;
        };
        readonly contextWindow: number;
        readonly maxTokens: number;
      }[];
    }
  ): void;
}

export const NO_WINDOW_MODEL = { provider: "standin-nowindow", modelId: "nowindow" } as const;

export default function noWindowProvider(pi: ProviderHost): void {
  const baseUrl = process.env.NO_WINDOW_PROVIDER_BASE_URL;
  if (baseUrl === undefined) throw new Error("NO_WINDOW_PROVIDER_BASE_URL is unset");
  pi.registerProvider(NO_WINDOW_MODEL.provider, {
    baseUrl,
    api: "anthropic-messages",
    apiKey: fixtureSecret("standin"),
    models: [
      {
        id: NO_WINDOW_MODEL.modelId,
        name: "Stand-in with no context window",
        reasoning: false,
        input: ["text"],
        cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
        contextWindow: 0,
        maxTokens: 8000,
      },
    ],
  });
}

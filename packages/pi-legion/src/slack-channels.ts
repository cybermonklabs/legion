import { SLACK_CHANNEL_ID_PATTERN } from "@legion/contracts";

export function controllerProcess(env: NodeJS.ProcessEnv): boolean {
  return env.LEGION_CONTROLLER === "1" && env.LEGION_TREE === undefined;
}

export function daemonLaunchedController(env: NodeJS.ProcessEnv): boolean {
  return (
    controllerProcess(env) &&
    (env.LEGION_BOOT_TOKEN_FILE !== undefined || env.LEGION_BOOT_TOKEN !== undefined)
  );
}

export function daemonControllerSlackChannels(env: NodeJS.ProcessEnv): readonly string[] {
  const { LEGION_SLACK_CHANNELS: named } = env;
  if (named === undefined) {
    throw new Error(
      "LEGION_SLACK_CHANNELS is required for the controller the daemon launches: the project's slack_channels, comma-separated, empty for none"
    );
  }
  if (named.trim() === "") return [];
  return named.split(",").map((entry) => {
    const channel = entry.trim();
    if (!SLACK_CHANNEL_ID_PATTERN.test(channel)) {
      throw new Error(
        `LEGION_SLACK_CHANNELS entry ${JSON.stringify(channel)} is not a Slack channel id (C or G, then capital letters and digits)`
      );
    }
    return channel;
  });
}

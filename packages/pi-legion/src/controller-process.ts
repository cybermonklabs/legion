export function controllerProcess(env: NodeJS.ProcessEnv): boolean {
  return env.LEGION_CONTROLLER === "1" && env.LEGION_TREE === undefined;
}

export function daemonLaunchedController(env: NodeJS.ProcessEnv): boolean {
  return (
    controllerProcess(env) &&
    (env.LEGION_BOOT_TOKEN_FILE !== undefined || env.LEGION_BOOT_TOKEN !== undefined)
  );
}

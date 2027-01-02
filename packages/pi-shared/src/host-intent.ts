import type { RegisteredTool } from "./pi-types";

function ownFields(parameters: Record<string, unknown>): Record<string, unknown> {
  if (typeof parameters !== "object" || parameters === null || !Object.hasOwn(parameters, "i")) {
    return parameters;
  }
  const { i: _intent, ...own } = parameters;
  return own;
}

export function withoutHostIntent(tool: RegisteredTool): RegisteredTool {
  return {
    ...tool,
    execute: (id, parameters, ...rest) => tool.execute(id, ownFields(parameters), ...rest),
  };
}

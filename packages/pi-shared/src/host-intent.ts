import type { RegisteredTool } from "./pi-types";

export function withoutHostIntent(tool: RegisteredTool): RegisteredTool {
  return {
    ...tool,
    execute: (id, parameters, ...rest) => {
      const { i: _intent, ...own } = parameters;
      return tool.execute(id, own, ...rest);
    },
  };
}

import { captureCommand, type DispatchGet, dispatchApiAnswer } from "./commands.ts";

export const learningDispatchGet: DispatchGet = async (path) => {
  const result = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  return dispatchApiAnswer(result.code, result.stdout, result.stderr);
};

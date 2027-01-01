import { damagedJsonMembers, jsonObject, textFields } from "./dispatch-log-line";

const REQUEST_MESSAGE = "dispatch: request";

export function dispatchRequestLine(line: string): Record<string, unknown> | undefined {
  if (jsonObject(line) !== undefined) return wholeRequestLine(line);
  const left = line.endsWith("}") ? Object.fromEntries(damagedJsonMembers(line)) : {};
  return left.message === REQUEST_MESSAGE ? left : textRequest(line);
}

export function wholeRequestLine(line: string): Readonly<Record<string, unknown>> | undefined {
  if (!line.startsWith("{")) return textRequest(line);
  const json = jsonObject(line);
  return json?.message === REQUEST_MESSAGE ? json : undefined;
}

function textRequest(line: string): Record<string, unknown> | undefined {
  const text = Object.fromEntries(textFields(line));
  return text.msg === REQUEST_MESSAGE ? text : undefined;
}

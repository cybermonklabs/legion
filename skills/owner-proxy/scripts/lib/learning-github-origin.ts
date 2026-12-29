import type { GitHubOwnerDecision } from "./learning-github-answer.ts";

const disclosure =
  /The owner's proxy wrote this\.\n\nOwner proxy act [0-7][0-9A-HJKMNP-TV-Z]{25} \(judge [^\r\n]+\)\.$/;
const reversal = "\n\nThe owner's proxy rejects this superseded deployment.";

export function hasProxyDisclosure(body: string, kind: GitHubOwnerDecision["kind"]): boolean {
  const text = body.replace(/\r\n/g, "\n").trimEnd();
  return disclosure.test(
    kind === "deployments" && text.endsWith(reversal) ? text.slice(0, -reversal.length) : text
  );
}

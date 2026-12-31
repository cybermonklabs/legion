import { ATTRIBUTION } from "./judge-verdict.ts";
import type { GitHubOwnerDecision } from "./learning-github-answer.ts";

const actFooter = /^Owner proxy act [0-7][0-9A-HJKMNP-TV-Z]{25} \(judge [^\r\n]+\)\.$/;
const reversal = "\n\nThe owner's proxy rejects this superseded deployment.";

export function hasProxyDisclosure(body: string, kind: GitHubOwnerDecision["kind"]): boolean {
  const text = body.replace(/\r\n/g, "\n").trimEnd();
  const message =
    kind === "deployments" && text.endsWith(reversal) ? text.slice(0, -reversal.length) : text;
  const separator = message.lastIndexOf("\n\n");
  return (
    separator >= 0 &&
    message.slice(0, separator).endsWith(ATTRIBUTION) &&
    actFooter.test(message.slice(separator + 2))
  );
}

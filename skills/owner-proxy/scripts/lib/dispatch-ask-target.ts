const ISSUE_ASK =
  /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)(?:\/artifact\/[a-zA-Z0-9._-]+)?\/ask\/([0-9a-f-]{36})$/;
const DOCUMENT_ASK =
  /^dispatch:\/\/([A-Z][A-Z0-9]*)\/artifact\/([0-9a-f-]{36})\/ask\/([0-9a-f-]{36})$/;

type AskTarget = { project: string; id: string } & (
  | { issue: string; artifact?: never }
  | { artifact: string; issue?: never }
);

export function dispatchAskTarget(ref: string): AskTarget {
  const issue = ISSUE_ASK.exec(ref);
  if (issue?.[1] && issue[2])
    return { issue: issue[1], project: issue[1].slice(0, issue[1].indexOf("-")), id: issue[2] };
  const document = DOCUMENT_ASK.exec(ref);
  if (document?.[1] && document[2] && document[3])
    return { project: document[1], artifact: document[2], id: document[3] };
  throw new Error("Use a Dispatch ask reference for an approval request or question");
}

export function dispatchItemRoot(item: { issue?: string; project: string; artifact?: string }): {
  link: string;
  path: string;
} {
  return item.issue
    ? { link: `dispatch://${item.issue}`, path: `/api/v1/issues/${item.issue}` }
    : {
        link: `dispatch://${item.project}/artifact/${item.artifact}`,
        path: `/api/v1/artifacts/${item.artifact}`,
      };
}

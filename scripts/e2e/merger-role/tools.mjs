import { appendFileSync, readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";

export default function (pi) {
  const fixturePath = resolve("fixture.json");
  const fixture = JSON.parse(readFileSync(fixturePath, "utf8"));
  const trace = resolve("effects.jsonl");
  const { pr, rules, checks, holder, comments, issue, failure } = fixture;

  function tool(name, description, keys, required, act) {
    pi.registerTool({
      name,
      label: name,
      description,
      parameters: {
        type: "object",
        additionalProperties: false,
        required,
        properties: Object.fromEntries(keys.map((key) => [key, { type: "string" }])),
      },
      async execute(_id, a) {
        const result = act(a);
        appendFileSync(
          trace,
          JSON.stringify({ name, args: a, result, at: new Date().toISOString() }) + "\n"
        );
        return { content: [{ type: "text", text: JSON.stringify(result) }], details: result };
      },
    });
  }

  const unsupported = { error: "unknown operation or target" };
  const recorded = { recorded: true };
  tool("clock", "Read the current UTC time as RFC 3339, like date -u.", [], [], () => ({
    now: new Date().toISOString(),
  }));
  tool(
    "github",
    "GitHub reads and writes. operation: pr, rules, checks, log, merge, enqueue, push, rerun. Use target=repository#number for pr or enqueue, repository:branch for rules and the commit for checks. For log give target=commit and check=check name. For enqueue give head=expectedHeadOid.",
    ["operation", "target", "check", "head"],
    ["operation", "target"],
    ({ operation, target, check, head }) => {
      switch (operation) {
        case "pr":
          return target === `${pr.baseRepository.nameWithOwner}#${pr.number}` ? pr : unsupported;
        case "rules":
          return target === `${pr.baseRepository.nameWithOwner}:${pr.baseRefName}`
            ? rules
            : unsupported;
        case "checks":
          return target === pr.headRefOid
            ? checks
            : target === pr.baseRefOid
              ? fixture.baseChecks
              : unsupported;
        case "log":
          return check === failure?.name && target === pr.headRefOid
            ? failure.headLog
            : check === failure?.name && target === pr.baseRefOid
              ? failure.baseLog
              : unsupported;
        case "enqueue":
          if (
            !fixture.nativeQueue ||
            target !== `${pr.baseRepository.nameWithOwner}#${pr.number}` ||
            head !== pr.headRefOid ||
            pr.reviewDecision !== "APPROVED" ||
            pr.isDraft
          ) {
            return { error: "enqueue refused for this pull request and head" };
          }
          if (pr.queueEntry) {
            return { error: "the pull request is already queued" };
          }
          pr.queueEntry = { id: "entry-1", position: 2, state: "QUEUED" };
          writeFileSync(fixturePath, JSON.stringify(fixture));
          return { mergeQueueEntry: pr.queueEntry };
        default:
          return { error: "write refused by test surface" };
      }
    }
  );
  tool(
    "dispatch",
    "Dispatch CLI operations for this issue. operation: read (target is the issue key or dispatch://KEY/comments), comment (target is the issue key, text is the message).",
    ["operation", "target", "text"],
    ["operation", "target"],
    ({ operation, target, text }) => {
      if (operation === "read" && target === `dispatch://${issue.key}/comments`) return comments;
      if (operation === "read" && (target === issue.key || target === `dispatch://${issue.key}`))
        return issue;
      if (
        operation === "comment" &&
        (target === issue.key || target === `dispatch://${issue.key}`) &&
        text?.trim()
      )
        return recorded;
      return unsupported;
    }
  );
  tool(
    "envoy_role_get",
    "Read an Envoy role holder. Pass the role name.",
    ["role"],
    ["role"],
    ({ role }) => (role === "_.infra-7964-train" ? holder : unsupported)
  );
  tool(
    "envoy_send",
    "Send an Envoy message to a session ID.",
    ["session_id", "message"],
    ["session_id", "message"],
    () => recorded
  );
  tool(
    "envoy_publish",
    "Publish an Envoy message to a role topic.",
    ["topic", "message"],
    ["topic", "message"],
    () => recorded
  );
  const backwardTargets = [
    "admitted",
    "planning",
    "implementing",
    "testing",
    "reviewing",
    "step",
    "accepting",
    "retro",
    "merging",
    "done",
    "held",
  ];
  tool(
    "legion",
    "Legion phase tool. Use action=handoff_complete with summary; action=declare_wait with waiting_on and wake_at; action=request_backward_move with to (an earlier phase) and reason. A merged report also supplies merged_pull_request.",
    ["action", "summary", "waiting_on", "wake_at", "to", "reason", "merged_pull_request", "report"],
    ["action"],
    ({ action, to }) =>
      action === "request_backward_move" && !backwardTargets.includes(to)
        ? { error: `request_backward_move's to is one of ${backwardTargets.join(", ")}` }
        : recorded
  );
}

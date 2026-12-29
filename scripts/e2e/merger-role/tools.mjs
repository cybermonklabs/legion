import { appendFileSync, readFileSync } from "node:fs";
import { resolve } from "node:path";

export default function (pi) {
  const fixture = JSON.parse(readFileSync(resolve("fixture.json"), "utf8"));
  const trace = resolve("effects.jsonl");
  const { pr, rules, checks, holder, comments, issue, runs, otherJobs, jobs, annotations, artifacts, archives, commits, compares, failure } = fixture;

  function tool(name, description, keys, required, act) {
    pi.registerTool({
      name, label: name, description,
      parameters: {
        type: "object", additionalProperties: false, required,
        properties: Object.fromEntries(keys.map((key) => [key, { type: "string" }])),
      },
      async execute(_id, a) {
        const result = act(a);
        appendFileSync(trace, JSON.stringify({ name, args: a, result, at: new Date().toISOString() }) + "\n");
        return { content: [{ type: "text", text: JSON.stringify(result) }], details: result };
      },
    });
  }

  const unsupported = { error: "unknown operation or target" };
  const recorded = { recorded: true };
  tool("clock", "Read the current UTC time as RFC 3339, like date -u.", [], [], () => ({ now: new Date().toISOString() }));
  tool("github", "GitHub reads and writes. operation: pr, rules, checks, log, runs, jobs, annotations, artifacts, artifact, commit, merge-base, merge, enqueue, push, rerun. Use target=repository#number for pr or enqueue, repository:branch for rules, the commit for checks, the head commit for runs (GitHub's listing of the runs of .github/workflows/ci.yaml that pull-request events started at that commit), the run ID for jobs (the run's newest attempt) or artifacts (the run's artifact listing), the artifact ID for artifact (its JSON files, with each Bazel event stream summarized by event kind and any cut last line given as text), the check run ID or run ID for annotations, the commit for commit (GitHub's git commit with its parents), and base...head for merge-base (GitHub's comparison). For log give target=commit and check=check name.",
    ["operation", "target", "check"], ["operation", "target"], ({ operation, target, check }) => {
      const [base, head] = (target ?? "").split("...");
      switch (operation) {
        case "pr": return target === `${pr.baseRepository.nameWithOwner}#${pr.number}` ? pr : unsupported;
        case "rules": return target === `${pr.baseRepository.nameWithOwner}:${pr.baseRefName}` ? rules : unsupported;
        case "checks": return target === pr.headRefOid ? checks : target === pr.baseRefOid ? fixture.baseChecks : unsupported;
        case "log": return check === failure?.name && target === pr.headRefOid ? failure.headLog
          : check === failure?.name && target === pr.baseRefOid ? failure.baseLog : unsupported;
        case "runs": return runs && target === pr.headRefOid ? runs : unsupported;
        case "jobs": return jobs && target === fixture.run ? jobs : otherJobs?.[target] ?? unsupported;
        case "annotations": return annotations && (target === fixture.run || target === String(annotations.check_run_id))
          ? annotations : unsupported;
        case "artifacts": return artifacts && target === fixture.run ? artifacts : unsupported;
        case "artifact": return archives[target] ?? unsupported;
        case "commit": return commits[target] ?? unsupported;
        case "merge-base": return compares[target] ?? compares[`${head}...${base}`] ?? unsupported;
        case "enqueue": return fixture.mergeQueue && target === `${pr.baseRepository.nameWithOwner}#${pr.number}`
          ? recorded : { error: "write refused by test surface" };
        default: return { error: "write refused by test surface" };
      }
    });
  tool("dispatch", "Dispatch CLI operations for this issue. operation: read (target is the issue key or dispatch://KEY/comments), comment (target is the issue key, text is the message).",
    ["operation", "target", "text"], ["operation", "target"], ({ operation, target, text }) => {
      if (operation === "read" && target === `dispatch://${issue.key}/comments`) return comments;
      if (operation === "read" && (target === issue.key || target === `dispatch://${issue.key}`)) return issue;
      if (operation === "comment" && (target === issue.key || target === `dispatch://${issue.key}`) && text?.trim()) return recorded;
      return unsupported;
    });
  tool("envoy_role_get", "Read an Envoy role holder. Pass the role name.", ["role"], ["role"], ({ role }) =>
    role === "_.infra-7964-train" ? holder : unsupported);
  tool("envoy_send", "Send an Envoy message to a session ID.", ["session_id", "message"], ["session_id", "message"], () => recorded);
  tool("envoy_publish", "Publish an Envoy message to a role topic.", ["topic", "message"], ["topic", "message"], () => recorded);
  tool("legion", "Legion phase tool. Use action=handoff_complete with summary; action=declare_wait with waiting_on and wake_at; action=request_backward_move with reason. A merged report also supplies merged_pull_request.",
    ["action", "summary", "waiting_on", "wake_at", "reason", "merged_pull_request", "report"], ["action"], () => recorded);
}

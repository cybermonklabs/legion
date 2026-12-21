import { expect, test } from "bun:test";
import { type LaunchTrialPrompt, TrialPromptLineage } from "./arm-prompt-exposure";

const oldTrial: LaunchTrialPrompt = {
  prompt: "Worker role.\n\nRead the previous instructions.",
  arms: [
    {
      v: 1,
      live: {
        experiment: "prompt-trial",
        issueKey: "DEMO-42",
        arm: "old",
        intendedText: "Read the previous instructions.",
        surface: "system_prompt",
      },
    },
  ],
};
const newTrial: LaunchTrialPrompt = {
  prompt: "Worker role.\n\nRead the revised instructions.",
  arms: [
    {
      v: 1,
      live: {
        experiment: "prompt-trial",
        issueKey: "DEMO-43",
        arm: "new",
        intendedText: "Read the revised instructions.",
        surface: "system_prompt",
      },
    },
  ],
};

function agent(id: string, kind: "main" | "sub", sessionID: string, parentId?: string) {
  return {
    id,
    kind,
    ...(parentId === undefined ? {} : { parentId }),
    session: { sessionManager: { getSessionId: () => sessionID } },
  };
}

test("each Task child resolves only its worker's live trial, including through an intermediate child", () => {
  const lineage = new TrialPromptLineage();
  lineage.register("old-root-session", oldTrial);
  lineage.register("new-root-session", newTrial);
  const roster = [
    agent("old-root", "main", "old-root-session"),
    agent("old-child", "sub", "old-child-session", "old-root"),
    agent("new-root", "main", "new-root-session"),
    agent("new-child", "sub", "new-child-session", "new-root"),
    agent("new-grandchild", "sub", "new-grandchild-session", "new-child"),
  ];

  expect(lineage.child("old-child-session", roster)).toEqual({
    kind: "verified",
    rootSessionID: "old-root-session",
    trial: oldTrial,
  });
  for (const sessionID of ["new-child-session", "new-grandchild-session"]) {
    expect(lineage.child(sessionID, roster)).toEqual({
      kind: "verified",
      rootSessionID: "new-root-session",
      trial: newTrial,
    });
  }
  expect(lineage.child("new-child", roster)).toBeUndefined();
  expect(lineage.child("new-root-session", roster)).toBeUndefined();
});

test("a revived Task resolves its trial through a parked parent's retained roster row", () => {
  const lineage = new TrialPromptLineage();
  lineage.register("new-root-session", newTrial);
  const root = agent("new-root", "main", "new-root-session");
  const parked = {
    id: "new-child",
    kind: "sub",
    parentId: "new-root",
    status: "parked",
    session: null,
  };
  const revived = agent("new-grandchild", "sub", "new-grandchild-session", "new-child");

  expect(lineage.child("new-grandchild-session", [root, revived])).toEqual({
    kind: "unverified",
  });
  expect(lineage.child("new-grandchild-session", [root, parked, revived])).toEqual({
    kind: "verified",
    rootSessionID: "new-root-session",
    trial: newTrial,
  });
});

test("an unverified Task child gets no inherited text, even with a trial path and issue in its environment", () => {
  const lineage = new TrialPromptLineage();
  lineage.register("old-root-session", oldTrial);
  const roster = [
    agent("old-root", "main", "old-root-session"),
    {
      ...agent("detached-child", "sub", "detached-child-session", "missing-parent"),
      sessionFile: "/legion/trial/old-root-session/tasks/detached-child.jsonl",
    },
  ];
  const savedManifest = process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE;
  const savedIssue = process.env.LEGION_ISSUE;
  process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE =
    "/legion/trial/old-root-session/system-prompt.md.arms.json";
  process.env.LEGION_ISSUE = "DEMO-42";
  try {
    expect(lineage.child("detached-child-session", roster)).toEqual({ kind: "unverified" });
  } finally {
    if (savedManifest === undefined) delete process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE;
    else process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = savedManifest;
    if (savedIssue === undefined) delete process.env.LEGION_ISSUE;
    else process.env.LEGION_ISSUE = savedIssue;
  }
});

test("a child with a different root cannot inherit a live trial", () => {
  const lineage = new TrialPromptLineage();
  lineage.register("old-root-session", oldTrial);
  const roster = [
    agent("old-root", "main", "old-root-session"),
    agent("unrelated-root", "main", "unrelated-root-session"),
    agent("unrelated-child", "sub", "unrelated-child-session", "unrelated-root"),
  ];

  expect(lineage.child("unrelated-child-session", roster)).toBeUndefined();
});

test("forgetting a worker removes its Task children's trial while their roster entries still exist", () => {
  const lineage = new TrialPromptLineage();
  lineage.register("old-root-session", oldTrial);
  const roster = [
    agent("old-root", "main", "old-root-session"),
    agent("old-child", "sub", "old-child-session", "old-root"),
  ];

  expect(lineage.child("old-child-session", roster)?.kind).toBe("verified");
  lineage.forget("old-root-session");
  expect(lineage.child("old-child-session", roster)).toBeUndefined();
});

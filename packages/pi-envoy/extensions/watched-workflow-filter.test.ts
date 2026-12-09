import { describe, expect, test } from "bun:test";
import { githubDefaultBranchWorkflowSubject, githubWorkflowSubject } from "@legion/contracts";
import {
  isCompletedGithubDefaultBranchWorkflowSubject,
  shouldSuppressControllerWatchedWorkflowSuccess,
} from "../src/watched-workflow-filter";

const COMPLETED_SUBJECT = githubDefaultBranchWorkflowSubject(
  "acme",
  "widgets",
  "nightly.yaml",
  "completed",
  "schedule"
);

describe("isCompletedGithubDefaultBranchWorkflowSubject", () => {
  test("matches only completed default-branch workflow subjects", () => {
    expect(isCompletedGithubDefaultBranchWorkflowSubject(COMPLETED_SUBJECT)).toBe(true);
    expect(
      isCompletedGithubDefaultBranchWorkflowSubject(
        githubDefaultBranchWorkflowSubject("acme.co", "site.io", "ci.yml", "completed", "push")
      )
    ).toBe(true);

    for (const subject of [
      githubDefaultBranchWorkflowSubject("acme", "widgets", "nightly.yaml", "requested", "schedule"),
      githubDefaultBranchWorkflowSubject(
        "acme",
        "widgets",
        "nightly.yaml",
        "in_progress",
        "schedule"
      ),
      githubWorkflowSubject("acme", "widgets", "nightly.yaml", "completed"),
      "notifications.github.acme.widgets.default_branch.workflow.nightly_yaml.completed",
      "notifications.github.acme.widgets.default_branch.workflow.nightly_yaml.completed.schedule.extra",
      "notifications.slack.T0.C0.mention",
    ]) {
      expect([subject, isCompletedGithubDefaultBranchWorkflowSubject(subject)]).toEqual([
        subject,
        false,
      ]);
    }
  });
});

describe("shouldSuppressControllerWatchedWorkflowSuccess", () => {
  test("returns true only when controller role-owned mode, role-bound completed subject, github source, and explicit success conclusion all hold", () => {
    expect(
      shouldSuppressControllerWatchedWorkflowSuccess({
        watchedWorkflowsRoleOwned: true,
        isRoleBound: true,
        subject: COMPLETED_SUBJECT,
        envelope: {
          source: "github",
          payload: JSON.stringify({ conclusion: "success", event: "schedule", branch: "main" }),
        },
      })
    ).toBe(true);
  });

  test("returns false for every non-success conclusion and malformed or non-object payload", () => {
    const payloads: readonly (string | undefined)[] = [
      JSON.stringify({ conclusion: "failure", event: "schedule" }),
      JSON.stringify({ conclusion: "cancelled", event: "schedule" }),
      JSON.stringify({ conclusion: "timed_out", event: "schedule" }),
      JSON.stringify({ conclusion: "startup_failure", event: "schedule" }),
      JSON.stringify({ conclusion: "neutral", event: "schedule" }),
      JSON.stringify({ conclusion: "skipped", event: "schedule" }),
      JSON.stringify({ conclusion: "action_required", event: "schedule" }),
      JSON.stringify({ conclusion: "unknown_future_conclusion", event: "schedule" }),
      JSON.stringify({ conclusion: "SUCCESS", event: "schedule" }),
      JSON.stringify({ conclusion: "success ", event: "schedule" }),
      JSON.stringify({ conclusion: "", event: "schedule" }),
      JSON.stringify({ conclusion: null, event: "schedule" }),
      JSON.stringify({ conclusion: true, event: "schedule" }),
      JSON.stringify({ conclusion: ["success"], event: "schedule" }),
      JSON.stringify({ event: "schedule", branch: "main" }),
      '{"__proto__":{"conclusion":"success"}}',
      "{not-json",
      "",
      "null",
      JSON.stringify(["success"]),
      JSON.stringify("success"),
      "42",
      undefined,
    ];
    for (const payload of payloads) {
      expect([
        payload,
        shouldSuppressControllerWatchedWorkflowSuccess({
          watchedWorkflowsRoleOwned: true,
          isRoleBound: true,
          subject: COMPLETED_SUBJECT,
          envelope: { source: "github", payload },
        }),
      ]).toEqual([payload, false]);
    }
  });

  test("returns false when controller role-owned mode, role binding, subject action, envelope, or source does not match", () => {
    const successEnvelope = {
      source: "github",
      payload: JSON.stringify({ conclusion: "success", event: "schedule" }),
    };

    expect(
      shouldSuppressControllerWatchedWorkflowSuccess({
        watchedWorkflowsRoleOwned: false,
        isRoleBound: true,
        subject: COMPLETED_SUBJECT,
        envelope: successEnvelope,
      })
    ).toBe(false);

    expect(
      shouldSuppressControllerWatchedWorkflowSuccess({
        watchedWorkflowsRoleOwned: true,
        isRoleBound: false,
        subject: COMPLETED_SUBJECT,
        envelope: successEnvelope,
      })
    ).toBe(false);

    expect(
      shouldSuppressControllerWatchedWorkflowSuccess({
        watchedWorkflowsRoleOwned: true,
        isRoleBound: true,
        subject: githubDefaultBranchWorkflowSubject(
          "acme",
          "widgets",
          "nightly.yaml",
          "in_progress",
          "schedule"
        ),
        envelope: successEnvelope,
      })
    ).toBe(false);

    expect(
      shouldSuppressControllerWatchedWorkflowSuccess({
        watchedWorkflowsRoleOwned: true,
        isRoleBound: true,
        subject: githubWorkflowSubject("acme", "widgets", "nightly.yaml", "completed"),
        envelope: successEnvelope,
      })
    ).toBe(false);

    expect(
      shouldSuppressControllerWatchedWorkflowSuccess({
        watchedWorkflowsRoleOwned: true,
        isRoleBound: true,
        subject: COMPLETED_SUBJECT,
        envelope: undefined,
      })
    ).toBe(false);

    for (const source of ["agent", "dispatch", "envoy", "slack", "unknown"]) {
      expect([
        source,
        shouldSuppressControllerWatchedWorkflowSuccess({
          watchedWorkflowsRoleOwned: true,
          isRoleBound: true,
          subject: COMPLETED_SUBJECT,
          envelope: { source, payload: successEnvelope.payload },
        }),
      ]).toEqual([source, false]);
    }
  });
});

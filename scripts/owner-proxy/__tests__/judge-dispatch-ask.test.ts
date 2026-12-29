import { expect, test } from "bun:test";
import {
  describeDispatchItem,
  dispatchAskTarget,
  dispatchFacts,
} from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";

const project = "EXAMPLE";
const issue = `${project}-12`;
const askId = "843b4aec-2804-42a5-9459-c60603000001";
const artifact = "843b4aec-2804-42a5-9459-c60603000003";
const slug = "notes-md";
const at = "2026-04-01T01:00:00Z";
const askPath = `/api/v1/asks/${askId}`;
const artifactPath = `/api/v1/artifacts/${artifact}`;
const ask = { id: askId, kind: "question", created_at: at };

test("binds an issue ask to the issue and its project", async () => {
  const ref = `dispatch://${issue}/ask/${askId}`;
  const get = async (path: string) => {
    expect(path).toBe(askPath);
    return { ask: { ...ask, issue_key: issue } };
  };
  expect(dispatchAskTarget(ref)).toEqual({ issue, project, id: askId });
  expect(await describeDispatchItem(ref, get)).toMatchObject({ issue, project, item: ref });
  const documentRef = `dispatch://${issue}/artifact/${slug}/ask/${askId}`;
  expect(await describeDispatchItem(documentRef, get)).toMatchObject({
    issue,
    project,
    artifact: slug,
    item: documentRef,
  });
  await expect(describeDispatchItem(`dispatch://${project}-13/ask/${askId}`, get)).rejects.toThrow(
    "Dispatch returned an ask other than the requested item"
  );
});

test("binds a project-document ask to the artifact ID or slug within its project", async () => {
  const get = async (path: string) => {
    switch (path) {
      case askPath:
        return {
          ask: {
            ...ask,
            issue_key: null,
            artifact_id: artifact,
            anchor: { version: 1 },
            question: "Publish these notes?",
          },
        };
      case artifactPath:
        return {
          id: artifact,
          project,
          issue_key: null,
          slug,
          name: "notes.md",
          versions: [{ number: 1 }, { number: 2 }],
        };
      case `${artifactPath}/versions/1`:
        return { number: 1, markdown: "A fact from the anchored document." };
      case `${artifactPath}/comments`:
        return [];
      default:
        throw new Error(`Unexpected read ${path}`);
    }
  };
  const ref = `dispatch://${project}/artifact/${artifact}/ask/${askId}`;
  expect(dispatchAskTarget(ref)).toEqual({ project, artifact, id: askId });
  const described = await describeDispatchItem(ref, get);
  expect(described).toMatchObject({ project, id: askId, item: ref });
  expect(await dispatchFacts(described, "owner", get)).toEqual({
    subject: "Publish these notes?",
    evidence: [
      {
        link: `dispatch://${project}/artifact/${artifact}`,
        text: JSON.stringify({ name: "notes.md", project, slug }),
      },
      {
        link: `dispatch://${project}/artifact/${artifact}@v1`,
        text: "A fact from the anchored document.",
      },
    ],
    options: [],
    multiple: false,
  });
  const slugRef = `dispatch://${project}/artifact/${slug}/ask/${askId}`;
  expect(await describeDispatchItem(slugRef, get)).toMatchObject({
    project,
    artifact,
    item: slugRef,
  });
  for (const [owner, document] of [
    ["OTHER", artifact],
    [project, "wrong-document"],
  ]) {
    await expect(
      describeDispatchItem(`dispatch://${owner}/artifact/${document}/ask/${askId}`, get)
    ).rejects.toThrow("Dispatch returned an ask other than the requested item");
  }
  expect(() => dispatchAskTarget(`dispatch://${project}/ask/${askId}`)).toThrow();
});

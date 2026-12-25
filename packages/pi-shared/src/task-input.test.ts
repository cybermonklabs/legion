import { expect, test } from "bun:test";
import { forgetTaskInputs, takeTaskInput, taskCardDeliveryID } from "./task-input";

const task = {
  topic: "notifications.role.infra-1234-tester",
  source_session: "legion-daemon:infra",
  payload: JSON.stringify({
    claim: "infra-1234-tester",
    delivery_id: "row:17",
    task: "Test the change.",
  }),
};

test("an ordinary role message cannot claim the genuine task's delivery id", () => {
  const session = "ses-task-spoof";
  try {
    const spoof = taskCardDeliveryID({ ...task, source: "agent" });
    if (spoof !== undefined) takeTaskInput(session, spoof, { event_id: "spoof" });
    expect(spoof).toBeUndefined();
    expect(
      taskCardDeliveryID({ ...task, source: "legion-task", source_session: "other" })
    ).toBeUndefined();
    expect(
      taskCardDeliveryID({ ...task, source: "legion-task", topic: "notifications.role.another" })
    ).toBeUndefined();
    const genuine = taskCardDeliveryID({ ...task, source: "legion-task" });
    expect(genuine).toBe("row:17");
    if (genuine === undefined) throw new Error("the listener-stamped task has no delivery id");
    expect(takeTaskInput(session, genuine, { event_id: "first" })).toMatchObject({ first: true });
  } finally {
    forgetTaskInputs(session);
  }
});

test("a later unlinked card cannot start a second turn for an accepted task", () => {
  const session = "ses-task-late";
  try {
    expect(takeTaskInput(session, "row:17", { event_id: "first" })).toMatchObject({ first: true });
    expect(takeTaskInput(session, "row:17", { event_id: "late" })).toBeUndefined();
    expect(takeTaskInput(session, "row:18", { event_id: "next" })).toMatchObject({ first: true });
    expect(takeTaskInput("ses-task-other", "row:17", { event_id: "other" })).toMatchObject({
      first: true,
    });
  } finally {
    forgetTaskInputs(session);
    forgetTaskInputs("ses-task-other");
  }
});

test("a definitive failed hand-off reopens only its own reservation", () => {
  const session = "ses-task-retry";
  try {
    const release = takeTaskInput(session, "row:17", { event_id: "refused" });
    expect(release).toMatchObject({ first: true });
    release?.release();
    expect(takeTaskInput(session, "row:17", { event_id: "retry" })).toMatchObject({ first: true });
    release?.release();
    expect(takeTaskInput(session, "row:17", { event_id: "late" })).toBeUndefined();
  } finally {
    forgetTaskInputs(session);
  }
});
